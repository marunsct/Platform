// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marunsct/Platform/internal/datamap"
)

// matura data agent: `delete.by: agent` (ADR 0012 §7.3 and the build notes of W8). One process beside the app, with the
// app's own credentials for maturad and a delete login for the app's database. It follows the app's change feed, and
// when an organisation's binding retires it removes the organisation's folders, deletes its rows by the map maturad holds
// and approved, and tells maturad with :deleted. Nothing here is new engine: Plan.Delete and Plan.RemoveFiles do the work.

const agentUsage = `usage: matura data agent [flags]

Runs beside the app, one per app. It follows the app's change feed with the app's own credentials and, when an
organisation's binding of the service retires, deletes the organisation's data by the app's approved data map
(delete.by: agent): its folders first (--root), then its rows, then it tells Matura (:deleted) with the counts. It
catches up with bindings that are already retiring at start and every hour. Run it only where the app has stopped
writing for a retiring organisation: Matura refuses launches for one, and the agent is a second writer.

Settings (the same names the Go SDK uses):
  MATURA_URL                 maturad's address
  MATURA_APP                 the app's slug
  MATURA_CLIENT_ID           the app's client id (default: the slug)
  MATURA_APP_SECRET          the app's own secret (else MATURA_CLIENT_SECRET; or --client-secret-file)
  DATABASE_URL               the delete login's URL (the variable's name: --database-url-env; or --database-url-file).
                             It is never an argument and never logged. One direct connection per run: no pooler.

The map is the one maturad returns for the service (GET /v1/apps/{app}/data); the agent refuses one that is not
approved, whose delete.by is not agent, or whose hash differs from what maturad declares (or from --manifest).

flags:
`

// appSecret is the app's own secret for maturad. The sign-in client's has the older name too, where an app has both.
func appSecret() string {
	return cmp.Or(os.Getenv("MATURA_APP_SECRET"), os.Getenv("MATURA_CLIENT_SECRET"))
}

// agentOpts is what the flags say.
type agentOpts struct {
	base, app, clientID, secret string
	service                     string
	manifest                    string
	roots                       map[string]string
	once, dry                   bool
	interval, catchUp           time.Duration
	stateDir                    string
	listen                      string
	batch                       int
	pause                       time.Duration
	budget                      time.Duration
	statement                   time.Duration
	proveWith                   []uuid.UUID
	login                       string
	dbURL                       func() (string, error)
	localHash                   string // the hash of --manifest's map, "" without it
}

func dataAgent(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura data agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	o := agentOpts{roots: map[string]string{}}
	fs.StringVar(&o.base, "url", envOr("MATURA_URL", "http://localhost:6001"), "maturad's address")
	fs.StringVar(&o.app, "app", os.Getenv("MATURA_APP"), "the app's slug (MATURA_APP)")
	fs.StringVar(&o.clientID, "client-id", os.Getenv("MATURA_CLIENT_ID"), "the app's client id (MATURA_CLIENT_ID; default: the slug)")
	secretFile := fs.String("client-secret-file", "", "a file that holds the app's own secret (instead of MATURA_APP_SECRET)")
	fs.StringVar(&o.service, "service", "", "the service whose bindings to delete (default: main, or the only service whose map is delete.by: agent)")
	fs.StringVar(&o.manifest, "manifest", "", "optional: the app's manifest; the agent refuses a map whose hash differs from its own")
	fs.Func("root", "NAME=PATH: where the files root NAME of the map is on this disk (repeatable; PATH is absolute)",
		func(s string) error {
			name, path, ok := strings.Cut(s, "=")
			if !ok || name == "" || path == "" {
				return errors.New("--root takes NAME=PATH")
			}
			o.roots[name] = path
			return nil
		})
	fs.BoolVar(&o.once, "once", false, "catch up once, handle what is retiring, and exit (0 when nothing is left to do)")
	fs.BoolVar(&o.dry, "dry-run", false, "count what would be removed and deleted, in the order it would go; remove, delete and confirm nothing")
	fs.DurationVar(&o.interval, "interval", 30*time.Second, "how often the change feed is read")
	fs.DurationVar(&o.catchUp, "catch-up", time.Hour, "how often the retiring bindings are listed, to catch up with events that were missed")
	fs.StringVar(&o.stateDir, "state-dir", "", "a directory for the feed cursor and the last counts of a deletion (keeps a restart cheap; optional)")
	fs.StringVar(&o.listen, "listen", "", "an address such as 127.0.0.1:9181 for /healthz, /readyz and /metrics (default: serve nothing)")
	fs.IntVar(&o.batch, "batch", 0, "rows per transaction, 1 to 10000 (default: the map's delete.batch)")
	fs.DurationVar(&o.pause, "pause", datamap.DefaultPause, "the wait between two batches")
	fs.DurationVar(&o.budget, "budget", 15*time.Minute, "the length of one turn of the engine; it goes on in the next turn")
	fs.DurationVar(&o.statement, "statement-timeout", datamap.DefaultStatementTimeout, "how long one statement may take")
	fs.StringVar(&o.login, "login", "delete", "what the database login is for: delete or owner")
	var proveWith []string
	fs.Func("prove-with", "the id of another live organisation, to show that the login sees rows (repeatable; the agent also reads some from the feed's index)",
		func(s string) error { proveWith = append(proveWith, s); return nil })
	urlEnv := fs.String("database-url-env", "DATABASE_URL", "the environment variable that holds the database URL")
	urlFile := fs.String("database-url-file", "", "a file that holds the database URL (instead of the variable)")
	fs.Usage = func() { fmt.Fprint(stderr, agentUsage); fs.PrintDefaults() }
	if err := fs.Parse(args); err != nil {
		return parseStatus(err)
	}
	if fs.NArg() > 0 {
		return dataFail(stderr, "agent", 2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	if o.app == "" {
		return dataFail(stderr, "agent", 2, errors.New("the app's slug is required: MATURA_APP or --app"))
	}
	if o.clientID == "" {
		o.clientID = o.app
	}
	o.secret = appSecret()
	if *secretFile != "" {
		b, err := os.ReadFile(*secretFile)
		if err != nil {
			return dataFail(stderr, "agent", 2, fmt.Errorf("cannot read the client secret file: %w", err))
		}
		o.secret = strings.TrimSpace(string(b))
	}
	if o.secret == "" {
		return dataFail(stderr, "agent", 2, errors.New("the app's own secret is required: MATURA_APP_SECRET or --client-secret-file"))
	}
	if o.login != "delete" && o.login != "owner" {
		return dataFail(stderr, "agent", 2, errors.New("--login is delete or owner"))
	}
	for _, s := range proveWith {
		id, err := uuid.Parse(s)
		if err != nil {
			return dataFail(stderr, "agent", 2, errors.New("--prove-with must be an organisation's id (a UUID)"))
		}
		o.proveWith = append(o.proveWith, id)
	}
	o.dbURL = func() (string, error) { return readDatabaseURL(*urlEnv, *urlFile) }
	if o.manifest != "" {
		m, err := loadManifest(o.manifest, stdin)
		if err != nil {
			return dataFail(stderr, "agent", manifestStatus(err), err)
		}
		_, mp, err := pickMap(m, o.service)
		if err != nil {
			return dataFail(stderr, "agent", manifestStatus(err), err)
		}
		o.localHash = mp.Hash()
	}
	// the database address must exist before the agent starts, not at the first deletion
	if _, err := o.dbURL(); err != nil {
		return dataFail(stderr, "agent", 2, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	a, err := newAgent(o, log)
	if err != nil {
		return dataFail(stderr, "agent", 2, err)
	}
	return a.run(ctx, stdout)
}

// readDatabaseURL reads the database URL from a file or an environment variable.
func readDatabaseURL(env, file string) (string, error) {
	var raw string
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("cannot read the database URL file: %w", err)
		}
		raw = strings.TrimSpace(string(b))
	} else {
		raw = os.Getenv(env)
	}
	if raw == "" {
		return "", fmt.Errorf("no database URL: set %s or give --database-url-file", env)
	}
	return raw, nil
}

// --- maturad, with the app's credentials ---------------------------------------------------------------------------

// agentClient makes the calls of the Go SDK's Client that the agent needs: the change feed, the data maps, the
// bindings and :deleted. cmd/matura does not depend on the SDK's module, so the few calls are written here.
type agentClient struct {
	base, app, id, secret string
	http                  *http.Client
}

// agentCallTimeout is how long one call to maturad may take.
const agentCallTimeout = 30 * time.Second

var errCursorExpired = errors.New("the change-feed cursor expired")

func newAgentClient(base, app, id, secret string) *agentClient {
	return &agentClient{base: strings.TrimRight(base, "/"), app: app, id: id, secret: secret,
		// a redirect would carry the app's secret elsewhere
		http: &http.Client{Timeout: agentCallTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (c *agentClient) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	u := c.base + "/v1/apps/" + url.PathEscape(c.app) + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.id, c.secret)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", uuid.NewString())
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		var p struct {
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(raw, &p)
		if res.StatusCode == http.StatusGone && strings.HasSuffix(path, "/changes") {
			return errCursorExpired
		}
		return &apiError{Status: res.StatusCode, Detail: p.Detail}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

type agentBinding struct {
	TenantID string `json:"tenant_id"`
	Service  string `json:"service"`
	State    string `json:"state"`
}

type agentMap struct {
	Service  string          `json:"service"`
	Hash     string          `json:"hash"`
	DeleteBy string          `json:"delete_by"`
	Approved bool            `json:"approved"`
	Map      json.RawMessage `json:"map"`
}

type agentEvent struct {
	Type     string `json:"type"`
	TenantID string `json:"tenantid"`
}

func (c *agentClient) changes(ctx context.Context, cursor string) (items []agentEvent, next string, more bool, err error) {
	q := url.Values{"limit": {"500"}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var page struct {
		Items      []agentEvent    `json:"items"`
		NextCursor json.RawMessage `json:"next_cursor"`
		HasMore    bool            `json:"has_more"`
	}
	if err := c.do(ctx, http.MethodGet, "/changes", q, nil, &page); err != nil {
		return nil, "", false, err
	}
	return page.Items, cursorText(page.NextCursor), page.HasMore, nil
}

// cursorText reads a cursor that maturad may send as a number or a string.
func cursorText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	if t := strings.TrimSpace(string(raw)); t != "null" {
		return t
	}
	return ""
}

// indexSnapshot is the feed's position now and the tenants that have the app: where to start without reading 30 days,
// and organisations to look at to show that the login sees rows.
func (c *agentClient) indexSnapshot(ctx context.Context) (cursor string, tenants []string, err error) {
	var snap struct {
		Cursor  json.RawMessage `json:"cursor"`
		Tenants []string        `json:"tenants"`
	}
	if err := c.do(ctx, http.MethodGet, "/snapshot", url.Values{"limit": {"200"}}, nil, &snap); err != nil {
		return "", nil, err
	}
	return cursorText(snap.Cursor), snap.Tenants, nil
}

func (c *agentClient) retiring(ctx context.Context) ([]agentBinding, error) {
	var out struct {
		Items []agentBinding `json:"items"`
	}
	err := c.do(ctx, http.MethodGet, "/bindings", url.Values{"state": {"retiring"}}, nil, &out)
	return out.Items, err
}

func (c *agentClient) binding(ctx context.Context, tenant, service string) (agentBinding, error) {
	var b agentBinding
	err := c.do(ctx, http.MethodGet, "/bindings/"+url.PathEscape(service), url.Values{"tenant": {tenant}}, nil, &b)
	return b, err
}

func (c *agentClient) maps(ctx context.Context) ([]agentMap, error) {
	var out struct {
		Services []agentMap `json:"services"`
	}
	err := c.do(ctx, http.MethodGet, "/data", nil, nil, &out)
	return out.Services, err
}

type deletedReport struct {
	Counts  map[string]int64 `json:"counts"`
	MapHash string           `json:"map_hash"`
	Runner  string           `json:"runner"`
}

func (c *agentClient) deleted(ctx context.Context, tenant, service string, r deletedReport) error {
	return c.do(ctx, http.MethodPost, "/bindings/"+url.PathEscape(service)+":deleted", nil,
		struct {
			Tenant string        `json:"tenant"`
			Report deletedReport `json:"report"`
		}{tenant, r}, nil)
}

// --- the agent -----------------------------------------------------------------------------------------------------

type agent struct {
	o   agentOpts
	api *agentClient
	log *slog.Logger
	now func() time.Time

	// connect opens the one direct connection of a run; tests give another
	connect func(ctx context.Context) (*pgx.Conn, error)

	mu        sync.Mutex
	pending   map[uuid.UUID]*work // organisations to handle, with their back-off
	confirmed map[uuid.UUID]time.Time
	// before are the counts of deletions under way, kept here when there is no --state-dir: a deletion longer than
	// one turn of the engine is proven by its earlier turns' counts, with or without one
	before map[uuid.UUID]beforeFile
	stats  agentStats
}

type work struct {
	next     time.Time
	failures int
	reason   string // a code, for the log and the metrics
}

type agentStats struct {
	runs          map[string]int64 // by result
	lastSuccess   time.Time
	lastAlive     time.Time // the agent's work went on (alive)
	lastFeed      time.Time
	lastFeedOK    bool
	lastCatchUp   time.Time
	feedEvents    int64
	removedFiles  int64
	deletedRows   int64
	pendingGauge  int
	confirmedRuns int64
}

func newAgent(o agentOpts, log *slog.Logger) (*agent, error) {
	if o.stateDir != "" {
		if err := os.MkdirAll(o.stateDir, 0o700); err != nil {
			return nil, fmt.Errorf("cannot make the state directory: %w", err)
		}
	}
	a := &agent{o: o, api: newAgentClient(o.base, o.app, o.clientID, o.secret), log: log, now: time.Now,
		pending: map[uuid.UUID]*work{}, confirmed: map[uuid.UUID]time.Time{}, before: map[uuid.UUID]beforeFile{}}
	a.stats.runs = map[string]int64{}
	a.connect = a.connectDB
	return a, nil
}

// connectDB opens a direct connection with the extended protocol, from the address in the environment or a file. Nothing
// of the address, nor the driver's error text (which quotes the host), is ever logged.
func (a *agent) connectDB(ctx context.Context) (*pgx.Conn, error) {
	raw, err := a.o.dbURL()
	if err != nil {
		return nil, err
	}
	cfg, err := pgx.ParseConfig(raw)
	if err != nil {
		return nil, errors.New("the database URL cannot be read")
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	cfg.RuntimeParams["application_name"] = "matura data agent"
	cfg.Tracer = statementsAlive{a}
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, connectError{code: errorCode(err)}
	}
	return c, nil
}

type connectError struct{ code string }

func (e connectError) Error() string { return "cannot connect to the database (" + e.code + ")" }

// errorCode names an error by a code and nothing the database said.
func errorCode(err error) string {
	var pg *pgconn.PgError
	var refusedBy *apiError
	switch {
	case errors.As(err, &refusedBy): // 401: the app's client id or secret, 404: its slug
		return fmt.Sprintf("maturad-%d", refusedBy.Status)
	case errors.As(err, &pg):
		switch pg.Code {
		case "28P01", "28000":
			return "login-refused"
		}
		return "sqlstate-" + pg.Code
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "interrupted"
	}
	return "unreachable"
}

// run is the agent's loop. It returns the exit status.
func (a *agent) run(ctx context.Context, stdout io.Writer) int {
	a.alive()
	if a.o.listen != "" {
		if err := a.serve(ctx); err != nil {
			a.log.Error("cannot serve the health and metrics address", "error", errorCode(err))
			return 2
		}
	}
	a.log.Info("matura data agent started", "app", a.o.app, "dry_run", a.o.dry, "once", a.o.once)
	cursor := a.loadCursor()
	// catch up now: the feed's cursor is where the agent resumes reading, the listing is what it missed before
	nextCatchUp := time.Time{}
	if cursor == "" && !a.o.once {
		c, _, err := a.api.indexSnapshot(ctx)
		if err != nil {
			a.log.Error("cannot read the feed's position", "error", errorCode(err))
		} else {
			cursor = c
			a.saveCursor(cursor)
		}
	}
	for ctx.Err() == nil {
		a.alive()
		if !a.o.once {
			cursor = a.readFeed(ctx, cursor)
		}
		if !a.now().Before(nextCatchUp) {
			a.catchUpNow(ctx)
			nextCatchUp = a.now().Add(a.o.catchUp)
		}
		failed := a.processDue(ctx, stdout)
		// and the people erased since: their rows in the app, by the map (ADR 0012 §23)
		failed += a.eraseDue(ctx, stdout)
		if a.o.once {
			if failed > 0 || a.pendingCount() > 0 {
				return 1
			}
			return 0
		}
		select {
		case <-ctx.Done():
		case <-time.After(a.o.interval):
		}
	}
	a.log.Info("matura data agent stopped")
	return 0
}

// readFeed reads the pages of the change feed after cursor and queues the organisations whose binding retires.
func (a *agent) readFeed(ctx context.Context, cursor string) string {
	for ctx.Err() == nil {
		items, next, more, err := a.api.changes(ctx, cursor)
		a.alive()
		a.mu.Lock()
		a.stats.lastFeed, a.stats.lastFeedOK = a.now(), err == nil
		a.mu.Unlock()
		switch {
		case errors.Is(err, errCursorExpired):
			a.log.Warn("the feed's cursor expired; starting from its present position and catching up by listing")
			c, _, ierr := a.api.indexSnapshot(ctx)
			if ierr != nil {
				a.log.Error("cannot read the feed's position", "error", errorCode(ierr))
				return cursor
			}
			cursor = c
			a.saveCursor(cursor)
			a.catchUpNow(ctx)
			return cursor
		case err != nil:
			a.log.Error("cannot read the change feed", "error", errorCode(err))
			return cursor
		}
		for _, ev := range items {
			if !retiringEvent(ev.Type) {
				continue
			}
			if id, err := uuid.Parse(ev.TenantID); err == nil && id != uuid.Nil {
				a.mu.Lock()
				a.stats.feedEvents++
				a.mu.Unlock()
				a.enqueue(id, "event")
			}
		}
		if next != "" {
			cursor = next
			a.saveCursor(cursor)
		}
		if !more {
			break
		}
	}
	return cursor
}

// retiringEvent says whether a feed event may mean that an organisation's data is to be deleted: the organisation is
// deleting, or one of its bindings retires. What is to be done is read from maturad again, never taken from the event.
func retiringEvent(t string) bool {
	switch t {
	case "matura.tenant.deleting", "matura.binding.retiring", "matura.placement.retiring":
		return true
	}
	return false
}

// catchUpNow lists the retiring bindings of the service and queues their organisations.
func (a *agent) catchUpNow(ctx context.Context) {
	bs, err := a.api.retiring(ctx)
	a.mu.Lock()
	a.stats.lastCatchUp = a.now()
	a.mu.Unlock()
	if err != nil {
		a.log.Error("cannot list the retiring bindings", "error", errorCode(err))
		return
	}
	n := 0
	for _, b := range bs {
		if a.o.service != "" && b.Service != a.o.service {
			continue
		}
		if id, err := uuid.Parse(b.TenantID); err == nil && id != uuid.Nil {
			a.enqueue(id, "catch-up")
			n++
		}
	}
	a.log.Info("caught up with the retiring bindings", "organisations", n)
}

func (a *agent) enqueue(id uuid.UUID, why string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.pending[id]; ok {
		return
	}
	// an organisation this process confirmed a moment ago is not run again by every event it caused (Matura counts next)
	if at, ok := a.confirmed[id]; ok && a.now().Sub(at) < a.o.catchUp && why == "event" {
		return
	}
	a.pending[id] = &work{next: a.now(), reason: why}
}

func (a *agent) pendingCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.pending)
}

// processDue handles the organisations whose turn has come, one after the other: never two runs at once, since each holds
// a connection and the engine's lock. It returns how many turns failed.
func (a *agent) processDue(ctx context.Context, stdout io.Writer) int {
	failed := 0
	for ctx.Err() == nil {
		id, ok := a.nextDue()
		if !ok {
			break
		}
		a.alive()
		done, err := a.handle(ctx, id, stdout)
		a.mu.Lock()
		w := a.pending[id]
		switch {
		case err == nil: // done, or nothing for this agent to do now (not retiring, not its service)
			_ = done
			delete(a.pending, id)
		default:
			failed++
			if w != nil {
				w.failures++
				w.reason = errorReason(err)
				// 1 minute, doubling, up to an hour; the hourly catch-up queues it again if it was dropped
				w.next = a.now().Add(min(time.Minute<<min(w.failures-1, 6), time.Hour))
				if a.o.once || a.o.dry {
					delete(a.pending, id)
				}
			}
		}
		a.stats.pendingGauge = len(a.pending)
		a.mu.Unlock()
	}
	return failed
}

func (a *agent) nextDue() (uuid.UUID, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var best uuid.UUID
	var bestAt time.Time
	found := false
	for id, w := range a.pending {
		if a.now().Before(w.next) && !a.o.once {
			continue
		}
		if !found || w.next.Before(bestAt) || (w.next.Equal(bestAt) && id.String() < best.String()) {
			best, bestAt, found = id, w.next, true
		}
	}
	return best, found
}

// stepError is a failure of one step of a run, by code only.
type stepError struct {
	step, code string
}

func (e stepError) Error() string { return e.step + ": " + e.code }

func errorReason(err error) string {
	var se stepError
	if errors.As(err, &se) {
		return se.step + ": " + se.code
	}
	return "error"
}

func (a *agent) count(result string) {
	a.mu.Lock()
	a.stats.runs[result]++
	a.mu.Unlock()
}

// handle is one run for one organisation. done is true when the data is deleted and Matura was told (or, in a dry run,
// counted). A nil error with done false means there was nothing for this agent to do.
func (a *agent) handle(ctx context.Context, tenant uuid.UUID, stdout io.Writer) (done bool, err error) {
	log := a.log.With("organisation", tenant.String())
	fail := func(step, code string) (bool, error) {
		log.Error("the deletion did not finish; it is tried again", "step", step, "code", code)
		a.count("failed")
		return false, stepError{step, code}
	}
	service := a.o.service
	// the map: the one maturad holds, approved, for this agent, and the hash it declares
	views, err := a.api.maps(ctx)
	if err != nil {
		return fail("map", errorCode(err))
	}
	mv, code := pickAgentMap(views, &service)
	if code != "" {
		log.Warn("this service is not the agent's to delete", "reason", code)
		a.count("refused")
		return false, stepError{"map", code}
	}
	var mp datamap.Map
	if err := json.Unmarshal(mv.Map, &mp); err != nil {
		return fail("map", "unreadable")
	}
	if mp.Hash() != mv.Hash || (a.o.localHash != "" && a.o.localHash != mv.Hash) {
		log.Error("the map's hash differs from what Matura declares or from the manifest; nothing was touched",
			"declared", mv.Hash, "computed", mp.Hash(), "manifest", a.o.localHash)
		a.count("refused")
		return false, stepError{"map", "hash-mismatch"}
	}
	// the organisation: its binding of the service must be retiring now (read again, never taken from an event)
	b, err := a.api.binding(ctx, tenant.String(), service)
	var ae *apiError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		log.Info("no binding of this service; nothing to do")
		return false, nil
	case err != nil:
		return fail("binding", errorCode(err))
	case b.TenantID != tenant.String() || b.Service != service:
		// maturad answered for another organisation or service than the one asked about: nothing is touched
		return fail("binding", "mismatch")
	case b.State != "retiring":
		log.Info("the binding is not retiring; nothing to do", "state", b.State)
		return false, nil
	}
	// the folders' places, before anything connects or is removed
	roots := map[string]*datamap.FilesRoot{}
	defer func() {
		for _, r := range roots {
			_ = r.Close()
		}
	}()
	for _, f := range mp.Files {
		if roots[f.Root] != nil {
			continue
		}
		dir, ok := a.o.roots[f.Root]
		if !ok {
			return fail("files", "root-missing")
		}
		r, err := datamap.OpenFilesRoot(f.Root, dir)
		if err != nil {
			return fail("files", "root-unusable")
		}
		roots[f.Root] = r
	}
	// one direct connection for this run, closed after it
	conn, err := a.connect(ctx)
	if err != nil {
		var ce connectError
		if errors.As(err, &ce) {
			return fail("database", ce.code)
		}
		return fail("database", "no-address")
	}
	defer conn.Close(context.WithoutCancel(ctx))
	// a session of the database server itself: through a connection pooler the engine's lock, which belongs to a
	// session, could be taken on one server connection and given back on another. The server's process for this
	// session must be the one it named when the connection was opened; a pooler answers the opening with a number of
	// its own
	var pid int32
	if err := conn.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		return fail("database", errorCode(err))
	}
	if uint32(pid) != conn.PgConn().PID() {
		log.Error("the database URL leads through a connection pooler; give the database's own address")
		a.count("refused")
		return false, stepError{"database", "pooler"}
	}
	plan, err := datamap.Compile(ctx, conn, mp, datamap.Login(a.o.login))
	if err != nil {
		return fail("plan", errorCode(err))
	}
	plan.App, plan.Service = a.o.app, service
	if code := loginTooPowerful(plan); code != "" {
		log.Error("the database login is not held to row-level security; give the agent a delete login", "code", code)
		a.count("refused")
		return false, stepError{"database", code}
	}
	if !plan.CanDelete() {
		var codes []string
		for _, f := range plan.Findings {
			if f.Deleting == datamap.EffectFails || f.Counting == datamap.EffectFails {
				codes = append(codes, f.Code)
			}
		}
		log.Error("the plan cannot delete", "findings", strings.Join(slices.Compact(slices.Sorted(slices.Values(codes))), ","))
		a.count("failed")
		return false, stepError{"plan", "findings"}
	}
	opts := datamap.Options{Runner: "agent", StatementTimeout: a.o.statement, Batch: a.o.batch, Pause: a.o.pause,
		Budget: a.o.budget, Sample: a.sample(ctx, tenant)}
	if a.o.pause == 0 {
		opts.Pause = -1
	}
	// earlier counts are evidence only for the same map and the same database role
	key := mv.Hash + " " + plan.Who.Name
	opts.Before = a.loadBefore(tenant, key)
	opts.Progress = func(r datamap.Report) error { a.alive(); a.saveBefore(tenant, key, r); return nil }

	if a.o.dry {
		return a.dryRun(ctx, plan, conn, tenant, opts, stdout, log)
	}

	// read the binding once more: the folders go first, and a removed folder is not given back
	if b, err = a.api.binding(ctx, tenant.String(), service); err != nil || b.State != "retiring" ||
		b.TenantID != tenant.String() || b.Service != service {
		return fail("binding", "changed")
	}
	log.Info("deleting the organisation's data", "map", mv.Hash)
	reports, err := plan.RemoveFiles(aliveContext{ctx, a}, conn, tenant, roots, false, opts)
	if err != nil {
		for _, r := range reports {
			log.Error("files", "root", r.Root, "found", r.Found, "removed", r.Deleted, "skipped", r.Skipped, "failed", r.Failed)
		}
		switch {
		case errors.Is(err, datamap.ErrFilesColumn):
			// nothing was removed: a column of names that is not unique could name another organisation's folder
			return fail("files", "column-not-unique")
		case errors.Is(err, datamap.ErrFilesFailed):
			return fail("files", "remove-failed")
		case errors.Is(err, datamap.ErrRootMissing):
			return fail("files", "root-missing")
		}
		return fail("files", errorCode(err))
	}
	for _, r := range reports {
		log.Info("files", "root", r.Root, "found", r.Found, "removed", r.Deleted, "skipped", r.Skipped)
		a.mu.Lock()
		a.stats.removedFiles += int64(r.Deleted)
		a.mu.Unlock()
	}
	var rep datamap.Report
	for ctx.Err() == nil {
		rep, err = plan.Delete(ctx, conn, tenant, datamap.ConfirmDeleting(tenant), opts)
		a.saveBefore(tenant, key, rep)
		if errors.Is(err, datamap.ErrUnfinished) {
			log.Info("a turn of the engine ended; going on", "deleted", rep.Totals.Deleted)
			// the next turn finds the tables this one emptied empty: this turn's counts are what proves them
			opts.Before = a.loadBefore(tenant, key)
			continue
		}
		break
	}
	if err != nil {
		code, detail := "unfinished", ""
		if rep.Error != nil {
			code = rep.Error.Code
			detail = strings.Trim(rep.Error.SQLState+" "+rep.Error.Table+" "+rep.Error.Constraint, " ")
		}
		if rep.Result == datamap.ResultRowsRemain || rep.Result == datamap.ResultUnproven || rep.Result == datamap.ResultIncomplete {
			code = rep.Result
		}
		log.Error("the engine did not finish", "result", rep.Result, "code", code, "where", detail,
			"deleted", rep.Totals.Deleted, "remaining", rep.Totals.Remaining)
		a.count("failed")
		return false, stepError{"delete", code}
	}
	rep.Files = reports
	a.mu.Lock()
	a.stats.deletedRows += rep.Totals.Deleted
	a.mu.Unlock()
	body := deletedReport{Counts: reportCounts(rep), MapHash: mv.Hash, Runner: "agent"}
	if err := a.api.deleted(ctx, tenant.String(), service, body); err != nil {
		// a binding that is not retiring any more is done: a repeat of an earlier confirmation
		if b, gerr := a.api.binding(ctx, tenant.String(), service); gerr == nil && b.State != "retiring" {
			log.Info("the binding is no longer retiring; nothing more to tell Matura", "state", b.State)
		} else {
			return fail("confirm", errorCode(err))
		}
	}
	a.dropBefore(tenant)
	a.mu.Lock()
	a.confirmed[tenant] = a.now()
	a.stats.lastSuccess = a.now()
	a.stats.confirmedRuns++
	a.mu.Unlock()
	a.count("deleted")
	log.Info("deleted and confirmed", "rows", rep.Totals.Deleted, "kept", rep.Totals.Kept, "map", mv.Hash)
	return true, nil
}

// dryRun counts what would be removed and deleted.
func (a *agent) dryRun(ctx context.Context, plan *datamap.Plan, conn *pgx.Conn, tenant uuid.UUID,
	opts datamap.Options, stdout io.Writer, log *slog.Logger) (bool, error) {
	roots := map[string]*datamap.FilesRoot{}
	defer func() {
		for _, r := range roots {
			_ = r.Close()
		}
	}()
	for _, f := range plan.Map().Files {
		if roots[f.Root] == nil {
			r, err := datamap.OpenFilesRoot(f.Root, a.o.roots[f.Root])
			if err != nil {
				a.count("failed")
				return false, stepError{"files", "root-unusable"}
			}
			roots[f.Root] = r
		}
	}
	files, ferr := plan.RemoveFiles(aliveContext{ctx, a}, conn, tenant, roots, true, opts)
	rep, err := plan.DryRun(ctx, conn, tenant, opts)
	rep.Files = files
	printReport(stdout, rep)
	for _, f := range files {
		fmt.Fprintf(stdout, "files %s: %d would be removed, %d skipped by rule\n", f.Root, f.Found-f.Skipped, f.Skipped)
	}
	a.count("dry-run")
	if err != nil || ferr != nil {
		log.Error("a deletion would not run", "result", rep.Result)
		return false, stepError{"dry-run", rep.Result}
	}
	return true, nil
}

// loginTooPowerful says, as the code of maturad's own test of a login, why the agent does not use the one it was given:
// a superuser, or a role that bypasses row-level security, would not be stopped by the database at another
// organisation's rows. "" when it is neither.
func loginTooPowerful(p *datamap.Plan) string {
	switch {
	case p.Who.Superuser:
		return "superuser"
	case p.Who.BypassRLS:
		return "bypassrls"
	}
	return ""
}

// pickAgentMap chooses the service whose map this agent runs and says, as a code, why it will not.
func pickAgentMap(maps []agentMap, service *string) (agentMap, string) {
	if *service == "" {
		var agents []string
		for _, m := range maps {
			if m.DeleteBy == "agent" {
				agents = append(agents, m.Service)
			}
		}
		switch {
		case slices.Contains(agents, "main"):
			*service = "main"
		case len(agents) == 1:
			*service = agents[0]
		default:
			return agentMap{}, "no-agent-service"
		}
	}
	i := slices.IndexFunc(maps, func(m agentMap) bool { return m.Service == *service })
	switch {
	case i < 0:
		return agentMap{}, "no-map"
	case maps[i].DeleteBy != "agent":
		return agentMap{}, "not-agent"
	case !maps[i].Approved:
		return agentMap{}, "unapproved"
	}
	return maps[i], ""
}

var countKeyBad = regexp.MustCompile(`[^a-z0-9_.-]`)

// countKey writes a name as a key of :deleted's report (1 to 64 characters of a-z, 0-9, _, . and -).
func countKey(s string) string {
	s = countKeyBad.ReplaceAllString(strings.ToLower(s), "_")
	if len(s) > 64 {
		s = s[:64]
	}
	if s == "" {
		s = "_"
	}
	return s
}

// reportCounts are the rows deleted per table and the entries removed per files root, at most 200 entries.
func reportCounts(r datamap.Report) map[string]int64 {
	counts := map[string]int64{}
	for _, t := range r.Tables {
		counts[countKey(t.Table)] += t.Deleted
	}
	for _, t := range r.Contract {
		counts[countKey(t.Table)] += t.Deleted
	}
	for _, f := range r.Files {
		counts[countKey("files."+f.Root)] += int64(f.Deleted)
	}
	if len(counts) > 200 {
		keys := slices.Sorted(maps.Keys(counts))
		var rest int64
		for _, k := range keys[199:] {
			rest += counts[k]
			delete(counts, k)
		}
		counts["other"] = rest
	}
	return counts
}

// sample are other organisations of the app, from the feed's index, to look at when the login must be shown to see rows.
func (a *agent) sample(ctx context.Context, not uuid.UUID) []uuid.UUID {
	out := slices.Clone(a.o.proveWith)
	if _, tenants, err := a.api.indexSnapshot(ctx); err == nil {
		for _, s := range tenants {
			if id, err := uuid.Parse(s); err == nil && id != not && len(out) < 8 && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return slices.DeleteFunc(out, func(id uuid.UUID) bool { return id == not })
}

// --- state kept between runs ---------------------------------------------------------------------------------------

func (a *agent) statePath(name string) string {
	if a.o.stateDir == "" {
		return ""
	}
	return filepath.Join(a.o.stateDir, name)
}

func (a *agent) loadCursor() string {
	p := a.statePath("cursor")
	if p == "" {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (a *agent) saveCursor(c string) {
	if p := a.statePath("cursor"); p != "" && c != "" {
		if err := writeFileAtomic(p, []byte(c+"\n")); err != nil {
			a.log.Warn("cannot save the feed's cursor", "error", errorCode(err))
		}
	}
}

// beforeFile is what a deletion that goes on over several turns or runs keeps: the tables as counted before, which show
// that the login sees their rows, under the same map and the same database role (MapHash holds both). Counts only, no
// row. It is kept in memory, and in --state-dir as well when there is one, so that it outlasts a restart.
type beforeFile struct {
	MapHash string                         `json:"map_hash"`
	Tables  map[string]datamap.TableReport `json:"tables"`
}

func (a *agent) beforePath(t uuid.UUID) string {
	if a.o.stateDir == "" {
		return ""
	}
	return a.statePath("before-" + t.String() + ".json")
}

func (a *agent) loadBefore(t uuid.UUID, key string) map[string]datamap.TableReport {
	a.mu.Lock()
	f, ok := a.before[t]
	a.mu.Unlock()
	if !ok {
		p := a.beforePath(t)
		if p == "" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil || json.Unmarshal(b, &f) != nil {
			return nil
		}
	}
	if f.MapHash != key {
		return nil
	}
	return maps.Clone(f.Tables)
}

func (a *agent) saveBefore(t uuid.UUID, key string, r datamap.Report) {
	f := beforeFile{MapHash: key, Tables: a.loadBefore(t, key)}
	if f.Tables == nil {
		f.Tables = map[string]datamap.TableReport{}
	}
	for _, tr := range r.Tables {
		if prev, ok := f.Tables[tr.Table]; !ok || tr.Counted > 0 || prev.Policies != tr.Policies {
			f.Tables[tr.Table] = tr
		}
	}
	a.mu.Lock()
	a.before[t] = f
	a.mu.Unlock()
	p := a.beforePath(t)
	if p == "" {
		return
	}
	if b, err := json.Marshal(f); err == nil {
		if err := writeFileAtomic(p, b); err != nil {
			a.log.Warn("cannot save the counts of the deletion", "error", errorCode(err))
		}
	}
}

func (a *agent) dropBefore(t uuid.UUID) {
	a.mu.Lock()
	delete(a.before, t)
	a.mu.Unlock()
	if p := a.beforePath(t); p != "" {
		_ = os.Remove(p)
	}
}

func writeFileAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// --- health and metrics --------------------------------------------------------------------------------------------

// alive notes that the agent's work goes on: its loop, a page of the feed, a statement in the app's database, a batch
// of a deletion, a folder. A long deletion is alive for as long as it moves.
func (a *agent) alive() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stats.lastAlive = a.now()
}

// aliveLimit is how long the agent may go without a sign of life: three times the longest single thing it waits for.
func (a *agent) aliveLimit() time.Duration {
	return 3 * max(a.o.interval, a.o.statement, a.o.pause, agentCallTimeout)
}

// statementsAlive notes each statement of the agent's database connection as a sign of life: a count of many tables
// is many statements without a batch between them.
type statementsAlive struct{ a *agent }

func (s statementsAlive) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.a.alive()
	return ctx
}

func (s statementsAlive) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
	s.a.alive()
}

// aliveContext notes a sign of life whenever it is asked whether to go on, as RemoveFiles does before each folder.
type aliveContext struct {
	context.Context
	a *agent
}

func (c aliveContext) Err() error {
	c.a.alive()
	return c.Context.Err()
}

// serve answers /healthz, /readyz and /metrics on the address given (--listen), until the context ends.
func (a *agent) serve(ctx context.Context) error {
	ln, err := net.Listen("tcp", a.o.listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: a.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	go func() { _ = srv.Serve(ln) }()
	return nil
}

func (a *agent) handler() http.Handler {
	mux := http.NewServeMux()
	// is the agent itself at work? A restart helps when it is not; it does not bring maturad back
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		ok := a.now().Sub(a.stats.lastAlive) <= a.aliveLimit()
		a.mu.Unlock()
		if !ok {
			http.Error(w, "the agent's loop has stopped", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})
	// could the change feed be read when it was last asked? With --once it is never asked
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		ok := a.o.once || a.stats.lastFeedOK
		a.mu.Unlock()
		if !ok {
			http.Error(w, "the change feed cannot be read", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprintln(w, "# TYPE matura_agent_runs_total counter")
		for _, k := range slices.Sorted(maps.Keys(a.stats.runs)) {
			fmt.Fprintf(w, "matura_agent_runs_total{result=%q} %d\n", k, a.stats.runs[k])
		}
		fmt.Fprintf(w, "# TYPE matura_agent_pending gauge\nmatura_agent_pending %d\n", len(a.pending))
		if !a.stats.lastFeed.IsZero() {
			ok := 0
			if a.stats.lastFeedOK {
				ok = 1
			}
			fmt.Fprintf(w, "# TYPE matura_agent_feed_ok gauge\nmatura_agent_feed_ok %d\n", ok)
		}
		fmt.Fprintf(w, "# TYPE matura_agent_feed_events_total counter\nmatura_agent_feed_events_total %d\n", a.stats.feedEvents)
		fmt.Fprintf(w, "# TYPE matura_agent_rows_deleted_total counter\nmatura_agent_rows_deleted_total %d\n", a.stats.deletedRows)
		fmt.Fprintf(w, "# TYPE matura_agent_files_removed_total counter\nmatura_agent_files_removed_total %d\n", a.stats.removedFiles)
		for name, t := range map[string]time.Time{"last_success": a.stats.lastSuccess, "last_feed": a.stats.lastFeed,
			"last_catch_up": a.stats.lastCatchUp} {
			if !t.IsZero() {
				fmt.Fprintf(w, "# TYPE matura_agent_%s_timestamp_seconds gauge\nmatura_agent_%s_timestamp_seconds %s\n", name, name,
					strconv.FormatInt(t.Unix(), 10))
			}
		}
	})
	return mux
}
