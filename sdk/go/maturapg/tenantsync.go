// SPDX-License-Identifier: Apache-2.0

package maturapg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	matura "github.com/marunsct/Platform/sdk/go"
)

// TenantSync keeps the contract tables current in every tenant's storage (technical specification §7.8, contract §7).
//
// In schema and database mode the matura_* tables live in each tenant's storage, so one feed has many destinations.
// TenantSync takes every change, from the feed (CatchUp) or a webhook (Apply, NewTenantWebhookHandler), to the storage
// of the tenant it is about, as the role that owns the tables.
//
//   - Each storage keeps its own place in the feed (matura_sync_cursor, stream "changes"). It moves only when every
//     change up to it is in that storage, so a storage that cannot be written (unreachable, suspended, not migrated, a
//     hook that fails) gets the same changes again later, and holds nobody else back.
//   - A storage without that place, and a tenant a storage has no full copy of (stream "copy:<tenant>", which names
//     where the copy was made, so storage that moved is copied again), gets the tenant's snapshot.
//   - A change is written only to the storage of the tenant it names, and a tenant's own storage that holds another
//     tenant's rows is refused.
//   - Webhooks are acknowledged even when a storage cannot be written: CatchUp brings it up to date. Run it at
//     start-up and at least hourly.
//
// Make one per process. Client, App and Contract are required; the zero value of every other field is its default.
type TenantSync struct {
	Client *matura.Client
	App    string // the app's slug (its client id)
	// Contract carries the app's hooks: they run in the transaction of the storage being written, once for each storage
	// that gets the event (a change of the app's roles reaches every storage).
	Contract    *Contract
	Revocations *matura.Revocations
	// AppManaged gives the database URL of storage the app created itself; "" leaves that tenant out.
	AppManaged func(matura.Placement) (string, error)
	// OnEvent gets every event read, written or not (for TenantPool.HandleEvent). It may see an event again.
	OnEvent func(*matura.Event)
	// Configure adjusts each connection (TLS roots, a tracer). Where it connects, and as whom, is set again afterwards.
	Configure func(*pgx.ConnConfig)

	Concurrency    int           // storages worked on at once (8)
	Timeout        time.Duration // each storage's work in a catch-up (30 s)
	WebhookTimeout time.Duration // the whole of one webhook (5 s; Matura waits 10)
	RetryAfter     time.Duration // webhooks leave a storage that failed to the catch-up for this long (30 s)
	Logger         *slog.Logger

	mu          sync.Mutex
	slots       chan struct{}
	credentials map[string]matura.Credentials // by storage key
	shared      map[string]map[string]bool    // shared storage key -> tenants seen in it
	down        map[string]time.Time

	pruned pruning // when the storages' matura_inbox was last pruned
}

// SyncReport is what TenantSync did. Applied counts writes of new events (one event written to three storages counts
// three times) and Copied the tenants whose storage got a full copy. Waiting and Failed map a tenant to why its storage
// is behind: it cannot be written now (not ready, suspended), or writing it failed. Both are tried again by the next
// catch-up. Retiring lists the tenants being deleted: delete their data and confirm with PlacementDeleted.
type SyncReport struct {
	Applied  int
	Copied   []string
	Waiting  map[string]string
	Failed   map[string]string
	Retiring []string

	mu sync.Mutex
}

// OK reports whether nothing failed (some storages may be waiting).
func (r *SyncReport) OK() bool { return len(r.Failed) == 0 }

func newReport() *SyncReport {
	return &SyncReport{Waiting: map[string]string{}, Failed: map[string]string{}}
}

func (r *SyncReport) update(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn()
}

func (r *SyncReport) wait(tenant, why string) { r.update(func() { r.Waiting[tenant] = why }) }
func (r *SyncReport) fail(tenant, why string) { r.update(func() { r.Failed[tenant] = why }) }
func (r *SyncReport) copied(tenant string)    { r.update(func() { r.Copied = append(r.Copied, tenant) }) }

func (r *SyncReport) tidy() *SyncReport {
	slices.Sort(r.Copied)
	r.Copied = slices.Compact(r.Copied)
	slices.Sort(r.Retiring)
	r.Retiring = slices.Compact(r.Retiring)
	return r
}

// storage is one place the contract tables live, with the state of one run.
type storage struct {
	key     string // where it is; never holds a secret
	shared  bool
	schema  string
	url     string            // app-managed storage
	members map[string]string // tenant -> placement state
	cr      *matura.Credentials

	floor   int64 // changes at or before this are already here
	safe    int64 // every change at or before this is here
	saved   int64
	stopped bool // nothing more is written in this run
	dirty   bool // a tenant failed: the place in the feed no longer moves
	blocked map[string]bool
	lazy    bool // found during the run: its place in the feed is left alone
}

type run struct {
	mu       sync.Mutex
	storages map[string]*storage
	home     map[string]*storage // tenant -> its storage, nil when it has none that may be written
	report   *SyncReport
	// some tenant's storage could not be looked up: it may be any shared one, so none of those moves its place
	unlocated bool
}

func (r *run) lose() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unlocated = true
}

// held: the storage's place in the feed does not move in this run.
func (r *run) held(st *storage) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return st.dirty || (st.shared && r.unlocated)
}

func newRun() *run {
	return &run{storages: map[string]*storage{}, home: map[string]*storage{}, report: newReport()}
}

func (r *run) all(keep func(*storage) bool) []*storage {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*storage
	for _, s := range r.storages {
		if keep(s) {
			out = append(out, s)
		}
	}
	return out
}

// routedEvent is an event with where it belongs: kind "tenant", "user", "app" or "none".
type routedEvent struct {
	e         *matura.Event
	kind, who string
}

// errNotWritable: the storage cannot be written yet (no credentials to ask for, no contract tables).
var errNotWritable = errors.New("the storage cannot be written yet")

// tenantRows are the objects whose rows belong to one tenant.
var tenantRows = []string{"tenant", "workspace", "membership", "grant", "placement"}

func routingError(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{matura.ErrNotRouted}, a...)...)
}

func uuidOf(v any) string {
	s, _ := v.(string)
	id, err := matura.CanonicalTenantID(s)
	if err != nil {
		return ""
	}
	return id
}

// scope says where an event belongs. An event that is malformed, or whose tenant is missing or contradicts itself,
// is an error: it is written nowhere.
func (s *TenantSync) scope(e *matura.Event) (routedEvent, error) {
	out := routedEvent{e: e, kind: "none"}
	if _, err := s.Contract.Statements(e); err != nil {
		return out, fmt.Errorf("event %s: %w", e.ID, err)
	}
	obj := e.Data.Object
	var payload map[string]any
	_ = json.Unmarshal(e.Data.Payload, &payload)
	switch obj {
	case "app_role", "app_manifest":
		out.kind = "app"
		return out, nil
	case "user":
		if id := uuidOf(payload["id"]); id != "" {
			out.kind, out.who = "user", id
		}
		return out, nil
	}
	key := "tenant_id"
	if obj == "tenant" {
		key = "id"
	}
	named, _ := payload[key].(string)
	tenant, outer := uuidOf(payload[key]), uuidOf(e.TenantID)
	if (named != "" && tenant == "") || (tenant != "" && outer != "" && tenant != outer) {
		return out, routingError("event %s: its tenant is unreadable or contradicts the envelope's", e.ID)
	}
	if slices.Contains(tenantRows, obj) && tenant == "" {
		return out, routingError("event %s: the %s names no tenant", e.ID, obj)
	}
	if tenant == "" {
		tenant = outer
	}
	if tenant != "" {
		out.kind, out.who = "tenant", tenant
	}
	return out, nil
}

// checkPage: a page of a tenant's snapshot holds that tenant's rows and nothing else. members collects the users whose
// memberships the pages so far held; a user who is not among them is left out (memberships come before users, so this
// is someone who joined while the pages were read, whom the feed brings).
func checkPage(tenant string, snap *matura.Snapshot, members map[string]bool) error {
	field := func(raw json.RawMessage, key string) (string, bool) {
		var m map[string]any
		if len(raw) == 0 || json.Unmarshal(raw, &m) != nil || m == nil {
			return "", false
		}
		return uuidOf(m[key]), true
	}
	foreign := routingError("the snapshot of tenant %s holds another tenant's rows", tenant)
	if id, ok := field(snap.Tenant, "id"); ok && id != tenant {
		return foreign
	}
	rows := slices.Concat([]json.RawMessage{snap.Placement}, snap.Workspaces, snap.Memberships, snap.Grants)
	for _, row := range rows {
		if id, ok := field(row, "tenant_id"); ok && id != tenant {
			return foreign
		}
	}
	for _, m := range snap.Memberships {
		id, _ := field(m, "user_id")
		members[id] = true
	}
	snap.Users = slices.DeleteFunc(snap.Users, func(u json.RawMessage) bool {
		id, _ := field(u, "id")
		return !members[id]
	})
	return nil
}

func (s *TenantSync) init() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slots != nil {
		return
	}
	n := s.Concurrency
	if n <= 0 {
		n = 8
	}
	s.slots = make(chan struct{}, n)
	s.credentials, s.shared, s.down = map[string]matura.Credentials{}, map[string]map[string]bool{}, map[string]time.Time{}
}

func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

func (s *TenantSync) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// --- finding the storages --------------------------------------------------------------------------------------------

func (s *TenantSync) refused(tenant string, err error, report *SyncReport) {
	var api *matura.APIError
	if errors.As(err, &api) {
		if refusal, _ := matura.ClassifyError(tenant, err); refusal != nil {
			problem := "tenant-not-ready"
			if errors.Is(refusal, matura.ErrTenantSuspended) {
				problem = "tenant-suspended"
			}
			report.wait(tenant, problem+": "+refusal.Detail)
			return
		}
	}
	report.fail(tenant, err.Error())
}

// place finds a tenant's storage and adds it to the run; nil when it has none that may be written.
func (s *TenantSync) place(ctx context.Context, tenant string, r *run) *storage {
	p, err := s.Client.Placement(ctx, s.App, tenant)
	if err != nil {
		s.refused(tenant, err, r.report)
		r.lose()
		return nil
	}
	if !strings.EqualFold(p.TenantID, tenant) {
		r.lose()
		r.report.fail(tenant, routingError("maturad answered with another tenant's placement").Error())
		return nil
	}
	managed := p.Manager == "platform"
	switch p.State {
	case "deleted":
		return nil
	case "retiring":
		r.report.update(func() { r.report.Retiring = append(r.report.Retiring, tenant) })
		if managed && p.Mode != "shared" { // Matura drops this storage; there is nothing to keep current
			return nil
		}
	case "provisioned", "migrating", "ready":
	default:
		r.report.wait(tenant, "placement "+p.State)
		return nil
	}
	n := &storage{shared: p.Mode == "shared", members: map[string]string{}, blocked: map[string]bool{}}
	if managed {
		if p.State == "retiring" && p.DatabaseName == "" { // deleted before it had storage: nothing is anywhere
			return nil
		}
		if p.Mode != "shared" && p.Mode != "database" && p.Mode != "schema" || p.DatabaseName == "" ||
			(p.Mode == "schema" && p.SchemaName == "") {
			r.lose()
			r.report.fail(tenant, routingError("the placement does not say where the storage is").Error())
			return nil
		}
		if p.Mode == "schema" {
			n.schema = p.SchemaName
		}
		n.key = "platform/" + p.DBServerID + "/" + p.DatabaseName + "/" + n.schema
	} else {
		if s.AppManaged != nil {
			if n.url, err = s.AppManaged(*p); err != nil {
				r.lose()
				r.report.fail(tenant, err.Error())
				return nil
			}
		}
		if n.url == "" {
			r.report.wait(tenant, "app-managed storage: no AppManaged URL for it")
			return nil
		}
		if p.Mode == "schema" {
			n.schema = p.SchemaName
		}
		cfg, err := pgx.ParseConfig(n.url)
		if err != nil {
			r.lose()
			r.report.fail(tenant, "the AppManaged URL cannot be read")
			return nil
		}
		sum := sha256.Sum256(fmt.Appendf(nil, "%s:%d/%s/%s/%s", cfg.Host, cfg.Port, cfg.Database, cfg.User, n.schema))
		n.key = "app/" + hex.EncodeToString(sum[:])
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.storages[n.key]
	if st == nil {
		st = n
		r.storages[n.key] = st
	} else if !(n.shared && st.shared) {
		if _, same := st.members[tenant]; !same {
			// two tenants whose storage should be their own resolve to one: neither is written
			const why = "two tenants that need storage of their own resolve to the same one"
			for other := range st.members {
				r.report.fail(other, why)
			}
			r.report.fail(tenant, why)
			st.stopped = true
		}
	}
	st.members[tenant] = p.State
	if n.shared {
		s.mu.Lock()
		if s.shared[st.key] == nil {
			s.shared[st.key] = map[string]bool{}
		}
		s.shared[st.key][tenant] = true
		s.mu.Unlock()
	}
	return st
}

func serving(state string) bool {
	return state == "provisioned" || state == "migrating" || state == "ready"
}

// authorise gets the owner credentials of platform-managed storage; held uses those already held while valid.
func (s *TenantSync) authorise(ctx context.Context, st *storage, held bool) error {
	if st.url != "" {
		return nil
	}
	s.mu.Lock()
	kept, ok := s.credentials[st.key]
	ok = ok && kept.ExpiresAt.After(time.Now())
	var others []string
	if st.shared {
		for t := range s.shared[st.key] {
			if _, member := st.members[t]; !member {
				others = append(others, t)
			}
		}
	}
	s.mu.Unlock()
	if held && ok {
		st.cr = &kept
		return nil
	}
	// any tenant of shared storage will do: its roles are common to them. A suspended one gets none.
	var tenants []string
	for t, state := range st.members {
		if serving(state) {
			tenants = append(tenants, t)
		}
	}
	slices.Sort(tenants)
	tenants = append(tenants, others...)
	var failure error
	passing := false
	for _, tenant := range tenants {
		cr, err := s.Client.Credentials(ctx, s.App, tenant, matura.PurposeMigrate)
		if err == nil {
			err = checkCredentials(st, tenant, cr)
		}
		if err != nil {
			failure = err
			_, passing = matura.ClassifyError(tenant, err)
			continue
		}
		s.mu.Lock()
		s.credentials[st.key] = *cr
		s.mu.Unlock()
		st.cr = cr
		return nil
	}
	// shared: the roles stay usable while one tenant is suspended
	if ok && (st.shared || passing) {
		st.cr = &kept
		return nil
	}
	if failure == nil {
		return fmt.Errorf("%w: no tenant of this storage can be asked for its credentials", errNotWritable)
	}
	return failure
}

// checkCredentials: they lead to the storage the placement named, and may have been issued after it moved.
func checkCredentials(st *storage, tenant string, c *matura.Credentials) error {
	if c.Host == "" || c.Port <= 0 || c.Database == "" || c.User == "" || c.Password == "" {
		return routingError("the credentials for tenant %s are incomplete", tenant)
	}
	parts := strings.SplitN(st.key, "/", 4)
	if c.Database != parts[2] || (c.Mode == "shared") != st.shared || c.SearchPath != parts[3] {
		return routingError("the credentials of tenant %s are not for the storage its placement names", tenant)
	}
	return nil
}

// --- one storage -----------------------------------------------------------------------------------------------------

// connect opens a connection to a storage, with the password asked for again when the server refuses the one held.
func (s *TenantSync) connect(ctx context.Context, st *storage) (*pgx.Conn, error) {
	for attempt := 0; ; attempt++ {
		conn, err := s.dial(ctx, st)
		if err == nil || st.url != "" || !refusedLogin(err) || attempt == len(loginDelays) {
			return conn, err
		}
		select {
		case <-time.After(loginDelays[attempt]):
		case <-ctx.Done():
			return nil, err
		}
		s.mu.Lock()
		delete(s.credentials, st.key)
		s.mu.Unlock()
		if err := s.authorise(ctx, st, false); err != nil {
			return nil, err
		}
	}
}

func (s *TenantSync) dial(ctx context.Context, st *storage) (*pgx.Conn, error) {
	address := st.url
	if address == "" {
		sslmode := st.cr.SSLMode
		if sslmode == "" {
			sslmode = "require"
		}
		address = (&url.URL{Scheme: "postgres", User: url.UserPassword(st.cr.User, st.cr.Password),
			Host: net.JoinHostPort(st.cr.Host, strconv.Itoa(st.cr.Port)), Path: "/" + st.cr.Database,
			RawQuery: url.Values{"sslmode": {sslmode}}.Encode()}).String()
	}
	cfg, err := pgx.ParseConfig(address)
	if err != nil {
		return nil, errors.New("the storage's connection settings cannot be read")
	}
	cfg.RuntimeParams["application_name"] = "matura-sync"
	if s.Configure != nil {
		host, port, database, user, password := cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password
		s.Configure(cfg)
		cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password = host, port, database, user, password
	}
	return pgx.ConnectConfig(ctx, cfg)
}

func disconnect(ctx context.Context, conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_ = conn.Close(ctx)
}

// transaction runs fn in a transaction that is sure to be in the storage meant: the tenant's schema, and for storage
// that is one tenant's own, no other tenant's rows.
func (s *TenantSync) transaction(ctx context.Context, conn *pgx.Conn, st *storage, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		// the tenant's role, and so its plan's limits, may be the one writing
		if _, err := tx.Exec(ctx, `SELECT set_config('idle_in_transaction_session_timeout', '0', true)`); err != nil {
			return err
		}
		table := "matura_sync_cursor"
		if st.schema != "" {
			quoted := pgx.Identifier{st.schema}.Sanitize()
			if _, err := tx.Exec(ctx, `SELECT set_config('search_path', $1, true)`, quoted+", public"); err != nil {
				return err
			}
			table = quoted + "." + table
		}
		var found bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&found); err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: the contract tables are not there yet: migrate the storage", errNotWritable)
		}
		if !st.shared {
			for only := range st.members {
				var other bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM matura_tenant WHERE id <> $1)`, only).
					Scan(&other); err != nil {
					return err
				}
				if other {
					return routingError("the storage of tenant %s holds another tenant's rows: nothing is written", only)
				}
			}
		}
		return fn(tx)
	})
}

// errNoCopy stops reading the snapshot of a tenant that turned the app off: there is nothing to copy.
var errNoCopy = errors.New("the tenant has turned the app off")

// snapshotPages reads a tenant's snapshot a page at a time, each checked to be its own (checkPage), and gives each to
// fn; last says it is the last page. A tenant that turned the app off, or never had it, gives nothing and no error.
func (s *TenantSync) snapshotPages(ctx context.Context, tenant string, fn func(p *matura.Snapshot, last bool) error) error {
	members := map[string]bool{}
	err := s.Client.SnapshotPages(ctx, s.App, tenant, 0, func(p *matura.Snapshot) error {
		if p.AppStatus == "disabled" {
			return errNoCopy
		}
		if err := checkPage(tenant, p, members); err != nil {
			return err
		}
		return fn(p, p.NextPage == "")
	})
	var api *matura.APIError
	if errors.Is(err, errNoCopy) || (errors.As(err, &api) && api.Status == http.StatusNotFound) {
		return nil
	}
	return err
}

// copyTenant writes the tenant's full state into the storage, a page per transaction, and notes where with the last
// page. at is the snapshot's place in the feed (its first page's), -1 when there was nothing to copy.
func (s *TenantSync) copyTenant(ctx context.Context, conn *pgx.Conn, st *storage, tenant string,
	report *SyncReport) (at int64, err error) {
	at = -1
	err = s.snapshotPages(ctx, tenant, func(p *matura.Snapshot, last bool) error {
		if at < 0 {
			if at, err = strconv.ParseInt(string(p.Cursor), 10, 64); err != nil {
				at = -1
				return fmt.Errorf("the snapshot's cursor: %w", err)
			}
		}
		return s.transaction(ctx, conn, st, func(tx pgx.Tx) error {
			for _, e := range matura.SnapshotEvents(p) {
				if _, err := s.Contract.Apply(ctx, tx, e); err != nil {
					return err
				}
			}
			if !last {
				return nil
			}
			return s.Contract.SaveCursor(ctx, tx, st.key, "copy:"+tenant)
		})
	})
	if err != nil || at < 0 {
		return -1, err
	}
	report.copied(tenant)
	return at, nil
}

func (s *TenantSync) copyIfMissing(ctx context.Context, conn *pgx.Conn, st *storage, tenant string,
	report *SyncReport) error {
	var done string
	err := s.transaction(ctx, conn, st, func(tx pgx.Tx) (err error) {
		done, err = s.Contract.Cursor(ctx, tx, "copy:"+tenant)
		return err
	})
	if err != nil || done == st.key {
		return err
	}
	_, err = s.copyTenant(ctx, conn, st, tenant, report)
	return err
}

// prepare reads the storage's place in the feed and gives it the full copies it lacks. A storage that starts afresh
// (no place, or one that expired) is then repaired with the index (Contract.ApplyLeft, Contract.Reconcile): roles
// deleted and tenants that left or were purged while it was not kept current.
func (s *TenantSync) prepare(ctx context.Context, st *storage, expired bool, index *matura.SnapshotIndex,
	report *SyncReport) error {
	if err := s.authorise(ctx, st, false); err != nil {
		return err
	}
	conn, err := s.connect(ctx, st)
	if err != nil {
		return err
	}
	defer disconnect(ctx, conn)
	var cursor string
	copies := map[string]string{}
	err = s.transaction(ctx, conn, st, func(tx pgx.Tx) (err error) {
		if !expired {
			if cursor, err = s.Contract.Cursor(ctx, tx, ""); err != nil {
				return err
			}
		}
		for t := range st.members {
			if copies[t], err = s.Contract.Cursor(ctx, tx, "copy:"+t); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	first := int64(-1)
	for tenant, state := range st.members {
		if !serving(state) || (cursor != "" && copies[tenant] == st.key) {
			continue
		}
		at, err := s.copyTenant(ctx, conn, st, tenant, report)
		if err != nil {
			if conn.IsClosed() || ctx.Err() != nil || !st.shared {
				return err
			}
			s.refused(tenant, err, report)
			continue
		}
		if at >= 0 && (first < 0 || at < first) {
			first = at
		}
	}
	if cursor == "" {
		if first < 0 { // nothing to start from
			st.stopped = true
			return nil
		}
		if err := s.transaction(ctx, conn, st, func(tx pgx.Tx) error {
			if index != nil {
				if err := s.Contract.ApplyLeft(ctx, tx, s.App, index.TenantsLeft); err != nil {
					return err
				}
				if err := s.Contract.Reconcile(ctx, tx, index, listedIn(index)); err != nil {
					return err
				}
			}
			return s.Contract.SaveCursor(ctx, tx, strconv.FormatInt(first, 10), "")
		}); err != nil {
			return err
		}
	} else if first, err = strconv.ParseInt(cursor, 10, 64); err != nil {
		return fmt.Errorf("the stored cursor %q is not a position of the feed", cursor)
	}
	st.floor, st.safe, st.saved = first, first, first
	return nil
}

func (s *TenantSync) giveUp(st *storage, err error, report *SyncReport) {
	st.stopped = true
	s.mu.Lock()
	s.down[st.key] = time.Now().Add(orDefault(s.RetryAfter, 30*time.Second))
	s.mu.Unlock()
	for tenant := range st.members {
		if errors.Is(err, errNotWritable) {
			report.wait(tenant, err.Error())
		} else {
			s.refused(tenant, err, report)
		}
		s.log().Warn("matura: cannot write a tenant's storage", "tenant", tenant, "err", err)
	}
}

// each runs work for every storage, at most Concurrency at once, each within timeout.
func (s *TenantSync) each(ctx context.Context, storages []*storage, report *SyncReport, timeout time.Duration,
	work func(context.Context, *storage) error) {
	var wg sync.WaitGroup
	for _, st := range storages {
		select {
		case s.slots <- struct{}{}:
		case <-ctx.Done(): // out of time (a webhook's deadline): the storage is not at fault
			for t := range st.members {
				report.wait(t, "not reached in time")
			}
			st.stopped = true
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-s.slots }()
			wctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			if err := work(wctx, st); err != nil {
				s.giveUp(st, err, report)
			}
		}()
	}
	wg.Wait()
}

// --- writing events --------------------------------------------------------------------------------------------------

// write puts one event into one storage, in a transaction of its own, with the app's hooks.
func (s *TenantSync) write(ctx context.Context, conn *pgx.Conn, st *storage, ev routedEvent,
	report *SyncReport) error {
	e := ev.e
	var fresh bool
	err := s.transaction(ctx, conn, st, func(tx pgx.Tx) (err error) {
		if ev.kind == "user" {
			// a user's profile goes only where the user already is: never into another tenant's storage
			var here bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM matura_user WHERE id = $1)`, ev.who).
				Scan(&here); err != nil || !here {
				return err
			}
		}
		if fresh, err = s.Contract.Apply(ctx, tx, e); err != nil || !fresh || e.Data.Object != "membership" {
			return err
		}
		return s.fillUser(ctx, tx, ev.who, e)
	})
	if err != nil {
		return err
	}
	if fresh {
		report.update(func() { report.Applied++ })
	}
	if e.Type == "matura.tenant_app.enabled" && serving(st.members[ev.who]) {
		// it may have been disabled for a while, and its changes were not sent meanwhile
		_, err = s.copyTenant(ctx, conn, st, ev.who, report)
	}
	return err
}

// fillUser: a member new to this storage had their profile changed before it had them, so it is read now.
func (s *TenantSync) fillUser(ctx context.Context, tx pgx.Tx, tenant string, e *matura.Event) error {
	var m struct {
		UserID string `json:"user_id"`
	}
	if err := e.Decode(&m); err != nil {
		return err
	}
	var version int64
	err := tx.QueryRow(ctx, `SELECT version FROM matura_user WHERE id = $1`, m.UserID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && version != 0) {
		return nil
	}
	if err != nil {
		return err
	}
	found := errors.New("found")
	err = s.snapshotPages(ctx, tenant, func(p *matura.Snapshot, _ bool) error {
		for _, u := range matura.SnapshotEvents(&matura.Snapshot{Users: p.Users}) {
			var id struct {
				ID string `json:"id"`
			}
			if u.Decode(&id) == nil && strings.EqualFold(id.ID, m.UserID) {
				if _, err := s.Contract.Apply(ctx, tx, u); err != nil {
					return err
				}
				return found // the rest of the snapshot is not needed
			}
		}
		return nil
	})
	if errors.Is(err, found) {
		return nil
	}
	return err
}

// deliver writes events into one storage, in order. A tenant whose event fails is left out of the rest of the run.
func (s *TenantSync) deliver(ctx context.Context, conn *pgx.Conn, st *storage, events []routedEvent,
	report *SyncReport) error {
	for _, ev := range events {
		group := ev.kind + ":" + ev.who
		if st.blocked[group] {
			continue
		}
		err := s.write(ctx, conn, st, ev, report)
		if err == nil {
			continue
		}
		if conn.IsClosed() || ctx.Err() != nil || errors.Is(err, errNotWritable) || !st.shared || ev.kind == "app" {
			return err
		}
		st.dirty, st.blocked[group] = true, true
		name := group
		if ev.kind == "tenant" {
			name = ev.who
		}
		report.fail(name, err.Error())
		s.log().Warn("matura: applying an event failed", "event", ev.e.ID, "err", err)
	}
	return nil
}

func (s *TenantSync) seen(e *matura.Event) {
	if s.Revocations != nil {
		s.Revocations.Apply(e)
	}
	if s.OnEvent != nil {
		s.OnEvent(e)
	}
}

func (s *TenantSync) save(ctx context.Context, conn *pgx.Conn, st *storage) error {
	err := s.transaction(ctx, conn, st, func(tx pgx.Tx) error {
		return s.Contract.SaveCursor(ctx, tx, strconv.FormatInt(st.safe, 10), "")
	})
	if err == nil {
		st.saved = st.safe
	}
	return err
}

// --- the change feed -------------------------------------------------------------------------------------------------

func (s *TenantSync) placeAll(ctx context.Context, tenants []string, r *run) {
	var wg sync.WaitGroup
	for _, raw := range tenants {
		tenant := uuidOf(raw)
		if tenant == "" {
			continue
		}
		select {
		case s.slots <- struct{}{}:
		case <-ctx.Done():
			r.report.wait(tenant, "not reached in time")
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-s.slots }()
			st := s.place(ctx, tenant, r)
			r.mu.Lock()
			r.home[tenant] = st
			r.mu.Unlock()
		}()
	}
	wg.Wait()
}

func running(st *storage) bool { return !st.stopped }

func lowest(storages []*storage) int64 {
	low := storages[0].floor
	for _, st := range storages[1:] {
		low = min(low, st.floor)
	}
	return low
}

// CatchUp brings every tenant's storage up to date: full copies where one is lacking, then every change since each
// storage's place in the feed; at most once an hour it then prunes each storage's matura_inbox (Contract.PruneInbox). maxPages 0 means 1000. The error is non-nil only when maturad cannot be asked for the
// tenants or the feed; what went wrong with one tenant is in the report.
func (s *TenantSync) CatchUp(ctx context.Context, maxPages int) (*SyncReport, error) {
	s.init()
	if maxPages <= 0 {
		maxPages = 1000
	}
	r := newRun()
	timeout := orDefault(s.Timeout, 30*time.Second)
	index, err := s.Client.Index(ctx, s.App, 0)
	if err != nil {
		return r.report, err
	}
	s.placeAll(ctx, index.Tenants, r)
	prepare := func(expired bool) func(context.Context, *storage) error {
		return func(ctx context.Context, st *storage) error { return s.prepare(ctx, st, expired, index, r.report) }
	}
	s.each(ctx, r.all(running), r.report, timeout, prepare(false))
	reading := r.all(running)
	if len(reading) == 0 {
		return r.report.tidy(), ctx.Err()
	}
	position := lowest(reading)
	for range maxPages {
		page, err := s.Client.Changes(ctx, s.App, strconv.FormatInt(position, 10), 0)
		if errors.Is(err, matura.ErrCursorExpired) {
			listed := func(st *storage) bool { return !st.stopped && !st.lazy }
			behind := r.all(func(st *storage) bool { return listed(st) && st.floor <= position })
			s.each(ctx, behind, r.report, timeout, prepare(true))
			reading = r.all(listed)
			if len(reading) == 0 || lowest(reading) <= position {
				break
			}
			position = lowest(reading)
			continue
		}
		if err != nil {
			return r.report.tidy(), err
		}
		following, err := strconv.ParseInt(page.NextCursor, 10, 64)
		if err != nil {
			return r.report.tidy(), fmt.Errorf("matura: the feed's cursor %q: %w", page.NextCursor, err)
		}
		s.page(ctx, page.Items, following, r)
		position = following
		if !page.HasMore {
			break
		}
	}
	unsaved := r.all(func(st *storage) bool { return !st.stopped && !st.lazy && st.safe > st.saved })
	s.each(ctx, unsaved, r.report, timeout, func(ctx context.Context, st *storage) error {
		conn, err := s.connect(ctx, st)
		if err != nil {
			return err
		}
		defer disconnect(ctx, conn)
		return s.save(ctx, conn, st)
	})
	if ctx.Err() == nil && s.pruned.due() {
		s.prune(ctx, r.all(running), timeout)
	}
	return r.report.tidy(), ctx.Err()
}

// prune forgets old event ids in each storage. A storage where that fails is logged, not reported and not left alone:
// it is tried again next time.
func (s *TenantSync) prune(ctx context.Context, storages []*storage, timeout time.Duration) {
	s.each(ctx, storages, newReport(), timeout, func(ctx context.Context, st *storage) error {
		conn, err := s.connect(ctx, st)
		if err == nil {
			defer disconnect(ctx, conn)
			err = prune(ctx, s.Contract, func(fn func(pgx.Tx) error) error { return s.transaction(ctx, conn, st, fn) })
		}
		if err != nil {
			for tenant := range st.members {
				s.log().Warn("matura: pruning matura_inbox failed", "tenant", tenant, "err", err)
			}
		}
		return nil
	})
}

// page routes one page of the feed and writes it.
func (s *TenantSync) page(ctx context.Context, items []*matura.Event, following int64, r *run) {
	timeout := orDefault(s.Timeout, 30*time.Second)
	batches := map[string][]routedEvent{}
	for _, e := range items {
		if e == nil {
			continue
		}
		s.seen(e)
		ev, err := s.scope(e)
		if err != nil {
			r.report.fail("event:"+e.ID, err.Error())
			s.log().Error("matura: an event is written nowhere", "event", e.ID, "err", err)
			continue
		}
		var targets []*storage
		switch ev.kind {
		case "none":
			continue
		case "tenant":
			if _, ok := r.home[ev.who]; !ok { // enabled during this run, or disabled and so not listed
				s.found(ctx, ev.who, r)
			}
			if st := r.home[ev.who]; st != nil {
				targets = []*storage{st}
			}
		default:
			targets = r.all(running)
		}
		sequence, err := strconv.ParseInt(e.Sequence, 10, 64)
		if err != nil {
			sequence = following
		}
		for _, st := range targets {
			if !st.stopped && sequence > st.floor {
				batches[st.key] = append(batches[st.key], ev)
			}
		}
	}
	var busy []*storage
	for _, st := range r.all(running) {
		if len(batches[st.key]) > 0 {
			busy = append(busy, st)
		} else if !r.held(st) {
			st.safe = max(st.safe, following)
		}
	}
	s.each(ctx, busy, r.report, timeout, func(ctx context.Context, st *storage) error {
		conn, err := s.connect(ctx, st)
		if err != nil {
			return err
		}
		defer disconnect(ctx, conn)
		if err := s.deliver(ctx, conn, st, batches[st.key], r.report); err != nil || r.held(st) {
			return err
		}
		st.safe = max(st.safe, following)
		if st.lazy {
			return nil
		}
		return s.save(ctx, conn, st)
	})
}

// found places a tenant the run did not list.
func (s *TenantSync) found(ctx context.Context, tenant string, r *run) {
	known := map[string]bool{}
	for _, st := range r.all(func(*storage) bool { return true }) {
		known[st.key] = true
	}
	st := s.place(ctx, tenant, r)
	r.home[tenant] = st
	if st == nil || st.stopped {
		return
	}
	isNew := !known[st.key]
	st.lazy = st.lazy || isNew
	s.each(ctx, []*storage{st}, r.report, orDefault(s.Timeout, 30*time.Second),
		func(ctx context.Context, st *storage) error {
			if isNew {
				return s.authorise(ctx, st, false)
			}
			if !serving(st.members[tenant]) {
				return nil
			}
			conn, err := s.connect(ctx, st)
			if err != nil {
				return err
			}
			defer disconnect(ctx, conn)
			return s.copyIfMissing(ctx, conn, st, tenant, r.report)
		})
}

// --- one event, from a webhook ---------------------------------------------------------------------------------------

// Apply writes one event, as a webhook brings it, where it belongs now. A storage that cannot be written within
// WebhookTimeout is reported, not returned as an error: acknowledge the webhook, and the next CatchUp delivers the
// change, since no storage's place in the feed moves here. The error wraps ErrNotRouted or ErrInvalidEvent for an
// event that is malformed or whose tenant is missing or contradictory.
func (s *TenantSync) Apply(ctx context.Context, e *matura.Event) (*SyncReport, error) {
	s.init()
	r := newRun()
	ev, err := s.scope(e)
	if err != nil {
		return r.report, err
	}
	s.seen(e)
	if ev.kind == "none" {
		return r.report, nil
	}
	timeout := orDefault(s.WebhookTimeout, 5*time.Second)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if ev.kind == "tenant" {
		s.place(ctx, ev.who, r)
	} else if index, err := s.Client.Index(ctx, s.App, 0); err != nil {
		r.report.fail("app", err.Error())
	} else {
		s.placeAll(ctx, index.Tenants, r)
	}
	var due []*storage
	for _, st := range r.all(running) {
		s.mu.Lock()
		down := s.down[st.key].After(time.Now())
		s.mu.Unlock()
		if !down {
			due = append(due, st)
			continue
		}
		for t := range st.members {
			r.report.wait(t, "its storage failed a moment ago")
		}
	}
	s.each(ctx, due, r.report, timeout, func(ctx context.Context, st *storage) error {
		if err := s.authorise(ctx, st, true); err != nil {
			return err
		}
		conn, err := s.connect(ctx, st)
		if err != nil {
			return err
		}
		defer disconnect(ctx, conn)
		if err := s.deliver(ctx, conn, st, []routedEvent{ev}, r.report); err != nil {
			return err
		}
		if (e.Type == "matura.placement.provisioned" || e.Type == "matura.placement.ready") &&
			serving(st.members[ev.who]) {
			return s.copyIfMissing(ctx, conn, st, ev.who, r.report)
		}
		return nil
	})
	return r.report.tidy(), nil
}

// Refresh gives one tenant's storage a full copy now, for example right after migrating storage the app moved.
func (s *TenantSync) Refresh(ctx context.Context, tenantID string) (*SyncReport, error) {
	s.init()
	r := newRun()
	tenant, err := matura.CanonicalTenantID(tenantID)
	if err != nil {
		return r.report, err
	}
	st := s.place(ctx, tenant, r)
	if st == nil || !serving(st.members[tenant]) {
		return r.report.tidy(), nil
	}
	s.each(ctx, []*storage{st}, r.report, orDefault(s.Timeout, 30*time.Second),
		func(ctx context.Context, st *storage) error {
			if err := s.authorise(ctx, st, false); err != nil {
				return err
			}
			conn, err := s.connect(ctx, st)
			if err != nil {
				return err
			}
			defer disconnect(ctx, conn)
			_, err = s.copyTenant(ctx, conn, st, tenant, r.report)
			return err
		})
	return r.report.tidy(), nil
}
