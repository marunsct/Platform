// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PlacementSource answers where a tenant's data is and how to connect to it: *Client does.
type PlacementSource interface {
	Placement(ctx context.Context, app, tenant string) (*Placement, error)
	Credentials(ctx context.Context, app, tenant, purpose string) (*Credentials, error)
}

// TenantPoolOptions configure a TenantPool. The zero value of every field means its default.
type TenantPoolOptions struct {
	MaxPools       int           // pools kept, least recently used closed first and never one in use (200)
	IdleTimeout    time.Duration // an unused pool, and an idle connection, is closed after this (10 minutes)
	MaxConns       int32         // connections of a schema or database tenant's pool (5)
	SharedMaxConns int32         // connections of the pool all shared tenants use (10)
	MaxAge         time.Duration // credentials are asked for again after this (60 s), or at expires_at if sooner
	// Configure adjusts each new pool's configuration, for example TLS roots or a tracer. Where it connects, and as
	// whom, is set again afterwards.
	Configure func(*pgxpool.Config)
	Logger    *slog.Logger // for refreshes that failed while credentials held are still used (slog.Default)
}

// TenantPool runs transactions routed and scoped to a tenant (technical specification §7.5), for platform-managed
// placements in all three modes: one pool for all shared tenants, one small pool for each schema or database tenant.
// What was fetched for a tenant is only ever used for that tenant. It is safe for concurrent use; make one per process.
type TenantPool struct {
	source PlacementSource
	app    string
	opts   TenantPoolOptions
	now    func() time.Time

	mu         sync.Mutex
	entries    map[string]*cacheEntry
	generation map[string]uint64
	locks      map[string]chan struct{} // one fetch per tenant at a time
	pools      map[poolKey]*tenantDB
	owned      map[string]poolKey // tenant -> the pool that is its alone
	closed     bool
	closing    sync.WaitGroup // one for every pool not yet closed
}

type cacheEntry struct {
	credentials Credentials
	refreshAt   time.Time // ask maturad again after this
	staleUntil  time.Time // while maturad cannot be reached, usable until this
}

type poolKey struct {
	tenant                  string // "" for shared mode, the only pool more than one tenant uses
	mode, host              string
	port                    int
	sslmode, database, user string
	password                [sha256.Size]byte
}

type tenantDB struct {
	pool    *pgxpool.Pool
	leases  int
	usedAt  time.Time
	retired bool
}

const (
	staleRetry  = 5 * time.Second
	staleLimit  = time.Hour // credentials held are used no longer than this while maturad cannot be reached
	cleanupTime = 5 * time.Second
)

// resetSQL is DISCARD ALL without DEALLOCATE ALL, which would pull pgx's prepared statements from under it. It runs
// before a connection of the shared pool is used again: temporary tables, held cursors, session settings and the like
// of one tenant must not be there for the next.
const resetSQL = `RESET SESSION AUTHORIZATION; RESET ALL; CLOSE ALL; UNLISTEN *; SELECT pg_advisory_unlock_all();
	DISCARD TEMP; DISCARD SEQUENCES; DISCARD PLANS`

// NewTenantPool returns a pool for the app's tenants; opts may be nil.
func NewTenantPool(source PlacementSource, app string, opts *TenantPoolOptions) *TenantPool {
	var o TenantPoolOptions
	if opts != nil {
		o = *opts
	}
	if o.MaxPools <= 0 {
		o.MaxPools = 200
	}
	if o.IdleTimeout <= 0 {
		o.IdleTimeout = 10 * time.Minute
	}
	if o.MaxConns <= 0 {
		o.MaxConns = 5
	}
	if o.SharedMaxConns <= 0 {
		o.SharedMaxConns = 10
	}
	if o.MaxAge <= 0 {
		o.MaxAge = time.Minute
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &TenantPool{source: source, app: app, opts: o, now: time.Now, entries: map[string]*cacheEntry{},
		generation: map[string]uint64{}, locks: map[string]chan struct{}{}, pools: map[poolKey]*tenantDB{},
		owned: map[string]poolKey{}}
}

// WithTenant runs fn in a transaction on the tenant's storage, committing when fn returns nil and rolling back
// otherwise. The transaction starts with matura.tenant_id, application_name ("app:tenant") and, in schema mode,
// search_path set; when the context's principal (see Middleware) is of this tenant, also matura.user_id and
// matura.workspace_id. The transaction cannot be used after fn returned.
//
// It returns an error wrapping ErrNoTenant, ErrTenantNotReady or ErrTenantSuspended for a tenant that cannot be
// served (see WriteTenantError).
func (t *TenantPool) WithTenant(ctx context.Context, tenantID string, fn func(pgx.Tx) error) (err error) {
	tid, err := canonicalTenant(tenantID)
	if err != nil {
		return err
	}
	cr, db, conn, err := t.acquire(ctx, tid)
	if err != nil {
		return err
	}
	defer t.release(db)
	var tx pgx.Tx
	done := new(atomic.Bool)
	returned := false // false when fn panicked
	defer func() {
		done.Store(true)
		t.giveBack(ctx, conn, tx, cr.Mode == "shared", returned)
	}()
	if tx, err = conn.Begin(ctx); err != nil {
		returned = true
		return err
	}
	if err = t.scope(ctx, tx, tid, cr); err != nil {
		returned = true
		return err
	}
	err = fn(&scopedTx{tx: tx, done: done})
	returned = true
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// loginDelays are the waits before each further attempt to log in; the first retry is at once.
var loginDelays = []time.Duration{0, 200 * time.Millisecond, time.Second}

// acquire gets a connection for the tenant. When the server refuses the password, which Matura replaces from time to
// time (§7.4), the credentials are asked for again and the connection retried, before fn runs. The caller releases db.
func (t *TenantPool) acquire(ctx context.Context, tid string) (Credentials, *tenantDB, *pgxpool.Conn, error) {
	for attempt := 0; ; attempt++ {
		cr, err := t.credentials(ctx, tid)
		if err != nil {
			return cr, nil, nil, err
		}
		db, err := t.lease(tid, cr)
		if err != nil {
			return cr, nil, nil, err
		}
		conn, err := db.pool.Acquire(ctx)
		if err == nil {
			return cr, db, conn, nil
		}
		t.release(db)
		if !refusedLogin(err) || attempt == len(loginDelays) {
			return cr, nil, nil, fmt.Errorf("matura: connect for tenant %s: %w", tid, err)
		}
		select {
		case <-time.After(loginDelays[attempt]):
		case <-ctx.Done():
			return cr, nil, nil, ctx.Err()
		}
		t.expire(tid, cr.Password)
	}
}

// refusedLogin: the server turned the login away (invalid_password, invalid_authorization_specification).
func refusedLogin(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "28P01" || pg.Code == "28000")
}

// expire has the credentials asked for again when those held are the ones the server refused.
func (t *TenantPool) expire(tid, password string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entries[tid]; e != nil && e.credentials.Password == password {
		e.refreshAt = time.Time{}
	}
}

// WithPrincipalTenant is WithTenant for the tenant of the request's principal (see Middleware).
func (t *TenantPool) WithPrincipalTenant(ctx context.Context, fn func(pgx.Tx) error) error {
	p, ok := PrincipalFrom(ctx)
	if !ok {
		return ErrNoTenant
	}
	return t.WithTenant(ctx, p.TenantID, fn)
}

func (t *TenantPool) scope(ctx context.Context, tx pgx.Tx, tid string, cr Credentials) error {
	var user, workspace string
	if p, ok := PrincipalFrom(ctx); ok && strings.EqualFold(p.TenantID, tid) {
		user, workspace = p.UserID, p.WorkspaceID
	}
	application := t.app + ":" + tid
	if len(application) > 63 {
		application = application[:63]
	}
	sql := `SELECT set_config('matura.tenant_id', $1, true), set_config('matura.workspace_id', $2, true),
		set_config('matura.user_id', $3, true), set_config('application_name', $4, true)`
	args := []any{tid, workspace, user, application}
	if cr.Mode == "schema" {
		sql += `, set_config('search_path', $5, true)`
		// public is where the provisioner puts the app's extensions; the tenant's role cannot create anything there,
		// and without extensions it may not use it at all
		args = append(args, pgx.Identifier{cr.SearchPath}.Sanitize()+", public")
	}
	_, err := tx.Exec(ctx, sql, args...)
	return err
}

// giveBack ends the transaction if it is still open and returns the connection to its pool, closing it instead when
// the context was cancelled, fn panicked, or it cannot be made clean.
func (t *TenantPool) giveBack(ctx context.Context, conn *pgxpool.Conn, tx pgx.Tx, shared, returned bool) {
	defer conn.Release() // the pool destroys a closed connection
	cancelled := ctx.Err() != nil
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTime)
	defer cancel()
	c := conn.Conn()
	keep := returned && !cancelled && !c.IsClosed()
	if keep && tx != nil {
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			keep = false
		}
	}
	if keep {
		keep = !c.IsClosed() && !c.PgConn().IsBusy() && c.PgConn().TxStatus() == 'I'
	}
	if keep && shared {
		_, err := c.PgConn().Exec(ctx, resetSQL).ReadAll()
		keep = err == nil
	}
	if !keep {
		_ = c.Close(ctx)
	}
}

// Invalidate forgets what is cached for a tenant, so the next transaction asks maturad again. Transactions already
// running finish.
func (t *TenantPool) Invalidate(tenantID string) {
	tid, err := canonicalTenant(tenantID)
	if err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.entries, tid)
	t.generation[tid]++
	t.forgetLocked(tid)
}

// HandleEvent takes every Matura event the app receives (webhook or change feed): a tenant's suspension, a placement
// change or the app being disabled then takes effect at once in this process. Register it with
// Contract.On("*", …) or call it from your receiver.
func (t *TenantPool) HandleEvent(e *Event) {
	switch e.Data.Object {
	case "tenant", "placement", "tenant_app":
	default:
		return
	}
	var p struct {
		ID       string `json:"id"`
		TenantID string `json:"tenant_id"`
	}
	if e.Decode(&p) != nil {
		return
	}
	if e.Data.Object == "tenant" {
		p.TenantID = p.ID
	}
	t.Invalidate(p.TenantID)
}

// Close closes every pool, waiting for the transactions running. Do not call it from inside one.
func (t *TenantPool) Close() {
	t.mu.Lock()
	t.closed = true
	for key := range t.pools {
		t.retireLocked(key)
	}
	clear(t.owned)
	clear(t.entries)
	t.mu.Unlock()
	t.closing.Wait()
}

// canonicalTenant checks that a tenant id is a UUID, in one spelling: it keys the caches and goes into URLs.
func canonicalTenant(id string) (string, error) {
	if id == "" {
		return "", ErrNoTenant
	}
	ok := len(id) == 36
	for i := 0; ok && i < len(id); i++ {
		switch c := id[i]; i {
		case 8, 13, 18, 23:
			ok = c == '-'
		default:
			ok = c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
		}
	}
	if !ok {
		return "", fmt.Errorf("%w: %.64q is not a tenant id", ErrNoTenant, id)
	}
	return strings.ToLower(id), nil
}

// --- credentials -----------------------------------------------------------------------------------------------------

func (t *TenantPool) fresh(tid string) (Credentials, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entries[tid]; e != nil && t.now().Before(e.refreshAt) {
		return e.credentials, true
	}
	return Credentials{}, false
}

func (t *TenantPool) credentials(ctx context.Context, tid string) (Credentials, error) {
	if cr, ok := t.fresh(tid); ok {
		return cr, nil
	}
	t.mu.Lock()
	lock := t.locks[tid]
	if lock == nil {
		lock = make(chan struct{}, 1)
		t.locks[tid] = lock
	}
	t.mu.Unlock()
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return Credentials{}, ctx.Err()
	}
	for range 3 {
		if cr, ok := t.fresh(tid); ok {
			return cr, nil
		}
		t.mu.Lock()
		generation := t.generation[tid]
		t.mu.Unlock()
		cr, err := t.fetch(ctx, tid)
		if err != nil {
			if ctx.Err() != nil { // this caller gave up: that says nothing about the tenant
				return Credentials{}, err
			}
			return t.failed(tid, err)
		}
		if t.keep(tid, cr, generation) {
			return cr, nil
		}
	}
	return Credentials{}, notReady(tid, "", "the organisation's data placement is changing; try again", nil)
}

func (t *TenantPool) fetch(ctx context.Context, tid string) (Credentials, error) {
	p, err := t.source.Placement(ctx, t.app, tid)
	if err != nil {
		return Credentials{}, err
	}
	switch {
	case !strings.EqualFold(p.TenantID, tid):
		return Credentials{}, fmt.Errorf("%w: maturad answered with another tenant's placement when asked for %s",
			ErrNotRouted, tid)
	case p.State != "ready":
		return Credentials{}, notReady(tid, p.State, "placement "+p.State, nil)
	case p.Manager != "platform":
		return Credentials{}, fmt.Errorf("%w: the app manages tenant %s's storage itself", ErrNotRouted, tid)
	}
	cr, err := t.source.Credentials(ctx, t.app, tid, PurposeRuntime)
	if err != nil {
		return Credentials{}, err
	}
	// an empty field would make pgx fall back to the process's own PG* settings: refuse instead
	if cr.Host == "" || cr.Port <= 0 || cr.Database == "" || cr.User == "" || cr.Password == "" {
		return Credentials{}, fmt.Errorf("%w: the credentials for tenant %s are incomplete", ErrNotRouted, tid)
	}
	switch {
	case cr.Mode == "shared", cr.Mode == "database", cr.Mode == "schema" && cr.SearchPath != "":
		return *cr, nil
	}
	return Credentials{}, fmt.Errorf("%w: the credentials for tenant %s have mode %q and no usable schema",
		ErrNotRouted, tid, cr.Mode)
}

// keep caches an answer, unless the tenant was invalidated since generation was read: the answer may predate it.
func (t *TenantPool) keep(tid string, cr Credentials, generation uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.generation[tid] != generation {
		return false
	}
	now := t.now()
	left := max(cr.ExpiresAt.Sub(now), 0)
	t.entries[tid] = &cacheEntry{credentials: cr, refreshAt: now.Add(min(t.opts.MaxAge, left)),
		staleUntil: now.Add(min(left, staleLimit))}
	return true
}

// failed decides what a failed refresh leaves: the credentials held, when the failure may pass and they have not
// expired, else the error, with nothing of the tenant kept.
func (t *TenantPool) failed(tid string, err error) (Credentials, error) {
	refusal, passing := classify(tid, err)
	t.mu.Lock()
	defer t.mu.Unlock()
	if passing {
		now := t.now()
		if e := t.entries[tid]; e != nil && now.Before(e.staleUntil) {
			e.refreshAt = now.Add(min(staleRetry, e.staleUntil.Sub(now)))
			t.opts.Logger.Warn("matura: cannot refresh credentials, using those held", "tenant", tid, "err", err)
			return e.credentials, nil
		}
	}
	delete(t.entries, tid)
	var te *TenantError
	if refusal != nil {
		t.forgetLocked(tid)
		return Credentials{}, refusal
	}
	if errors.As(err, &te) {
		t.forgetLocked(tid)
	}
	return Credentials{}, err
}

// --- pools -----------------------------------------------------------------------------------------------------------

func (t *TenantPool) lease(tid string, cr Credentials) (*tenantDB, error) {
	key := poolKey{mode: cr.Mode, host: cr.Host, port: cr.Port, sslmode: cr.SSLMode, database: cr.Database,
		user: cr.User, password: sha256.Sum256([]byte(cr.Password))}
	if cr.Mode != "shared" {
		key.tenant = tid
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, errors.New("matura: the tenant pool is closed")
	}
	if old, ok := t.owned[tid]; ok && old != key { // new password, server or mode: the old pool goes
		t.forgetLocked(tid)
	}
	db := t.pools[key]
	if db == nil {
		pool, err := t.open(cr)
		if err != nil {
			return nil, fmt.Errorf("matura: pool for tenant %s: %w", tid, err)
		}
		db = &tenantDB{pool: pool}
		t.pools[key] = db
		t.closing.Add(1)
	}
	if key.tenant != "" {
		t.owned[tid] = key
	}
	db.leases++
	db.usedAt = t.now()
	t.sweepLocked()
	return db, nil
}

func (t *TenantPool) open(cr Credentials) (*pgxpool.Pool, error) {
	sslmode := cr.SSLMode
	if sslmode == "" {
		sslmode = "require"
	}
	address := url.URL{Scheme: "postgres", User: url.UserPassword(cr.User, cr.Password),
		Host: net.JoinHostPort(cr.Host, strconv.Itoa(cr.Port)), Path: "/" + cr.Database,
		RawQuery: url.Values{"sslmode": {sslmode}}.Encode()}
	cfg, err := pgxpool.ParseConfig(address.String())
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = t.opts.MaxConns
	if cr.Mode == "shared" {
		cfg.MaxConns = t.opts.SharedMaxConns
	}
	cfg.MaxConnIdleTime = t.opts.IdleTimeout
	cfg.ConnConfig.RuntimeParams["application_name"] = t.app
	if t.opts.Configure != nil {
		t.opts.Configure(cfg)
		cc := cfg.ConnConfig
		cc.Host, cc.Port, cc.Database = cr.Host, uint16(cr.Port), cr.Database
		cc.User, cc.Password = cr.User, cr.Password
	}
	return pgxpool.NewWithConfig(context.Background(), cfg) // connects on first use
}

func (t *TenantPool) release(db *tenantDB) {
	t.mu.Lock()
	defer t.mu.Unlock()
	db.leases--
	db.usedAt = t.now()
	if db.retired && db.leases == 0 {
		t.closePool(db)
	}
	t.sweepLocked()
}

func (t *TenantPool) forgetLocked(tid string) {
	if key, ok := t.owned[tid]; ok {
		delete(t.owned, tid)
		t.retireLocked(key)
	}
}

// retireLocked takes a pool out of use; it is closed once nobody holds it.
func (t *TenantPool) retireLocked(key poolKey) {
	db := t.pools[key]
	if db == nil {
		return
	}
	delete(t.pools, key)
	db.retired = true
	if db.leases == 0 {
		t.closePool(db)
	}
}

func (t *TenantPool) closePool(db *tenantDB) {
	go func() {
		defer t.closing.Done()
		db.pool.Close()
	}()
}

// sweepLocked closes pools unused for IdleTimeout, and the least recently used ones above MaxPools.
func (t *TenantPool) sweepLocked() {
	now := t.now()
	drop := func(key poolKey) {
		if key.tenant != "" && t.owned[key.tenant] == key {
			delete(t.owned, key.tenant)
		}
		t.retireLocked(key)
	}
	for key, db := range t.pools {
		if db.leases == 0 && now.Sub(db.usedAt) >= t.opts.IdleTimeout {
			drop(key)
		}
	}
	for len(t.pools) > t.opts.MaxPools {
		var oldest *poolKey
		for key, db := range t.pools {
			if db.leases == 0 && (oldest == nil || db.usedAt.Before(t.pools[*oldest].usedAt)) {
				oldest = &key
			}
		}
		if oldest == nil { // all in use
			return
		}
		drop(*oldest)
	}
}

// --- the transaction handed to fn ------------------------------------------------------------------------------------

// scopedTx is the transaction fn gets. Once WithTenant returns, it and the savepoints made from it refuse everything,
// so a reference kept by mistake cannot reach a connection that then serves another tenant. Conn is the exception: do
// not keep what it returns.
type scopedTx struct {
	tx   pgx.Tx
	done *atomic.Bool
}

func (s *scopedTx) Begin(ctx context.Context) (pgx.Tx, error) {
	if s.done.Load() {
		return nil, pgx.ErrTxClosed
	}
	tx, err := s.tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &scopedTx{tx: tx, done: s.done}, nil
}

func (s *scopedTx) Commit(ctx context.Context) error {
	if s.done.Load() {
		return pgx.ErrTxClosed
	}
	return s.tx.Commit(ctx)
}

func (s *scopedTx) Rollback(ctx context.Context) error {
	if s.done.Load() {
		return pgx.ErrTxClosed
	}
	return s.tx.Rollback(ctx)
}

func (s *scopedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if s.done.Load() {
		return pgconn.CommandTag{}, pgx.ErrTxClosed
	}
	return s.tx.Exec(ctx, sql, args...)
}

func (s *scopedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if s.done.Load() {
		return closedRows{}, pgx.ErrTxClosed
	}
	return s.tx.Query(ctx, sql, args...)
}

func (s *scopedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if s.done.Load() {
		return closedRows{}
	}
	return s.tx.QueryRow(ctx, sql, args...)
}

func (s *scopedTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string,
	src pgx.CopyFromSource) (int64, error) {
	if s.done.Load() {
		return 0, pgx.ErrTxClosed
	}
	return s.tx.CopyFrom(ctx, table, columns, src)
}

func (s *scopedTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	if s.done.Load() {
		return closedBatch{}
	}
	return s.tx.SendBatch(ctx, b)
}

func (s *scopedTx) Prepare(ctx context.Context, name, sql string) (*pgconn.StatementDescription, error) {
	if s.done.Load() {
		return nil, pgx.ErrTxClosed
	}
	return s.tx.Prepare(ctx, name, sql)
}

// LargeObjects of a transaction that has ended refuses every call itself.
func (s *scopedTx) LargeObjects() pgx.LargeObjects { return s.tx.LargeObjects() }

// Conn is nil once the transaction has ended.
func (s *scopedTx) Conn() *pgx.Conn {
	if s.done.Load() {
		return nil
	}
	return s.tx.Conn()
}

type closedRows struct{}

func (closedRows) Close()                                       {}
func (closedRows) Err() error                                   { return pgx.ErrTxClosed }
func (closedRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (closedRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (closedRows) Next() bool                                   { return false }
func (closedRows) Scan(...any) error                            { return pgx.ErrTxClosed }
func (closedRows) Values() ([]any, error)                       { return nil, pgx.ErrTxClosed }
func (closedRows) RawValues() [][]byte                          { return nil }
func (closedRows) Conn() *pgx.Conn                              { return nil }

type closedBatch struct{}

func (closedBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, pgx.ErrTxClosed }
func (closedBatch) Query() (pgx.Rows, error)         { return closedRows{}, pgx.ErrTxClosed }
func (closedBatch) QueryRow() pgx.Row                { return closedRows{} }
func (closedBatch) Close() error                     { return pgx.ErrTxClosed }

func (closedRows) TypeMap() *pgtype.Map { return nil }
func (closedBatch) Tx() pgx.Tx          { return nil }
