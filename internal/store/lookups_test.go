// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// statements notes every statement a store runs.
type statements struct {
	mu   sync.Mutex
	list []pgx.TraceQueryStartData
}

func (l *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, q)
	return ctx
}

func (l *statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// containing returns the first statement since the last call that has part in it, and forgets them all.
func (l *statements) containing(t *testing.T, part string) pgx.TraceQueryStartData {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.list
	l.list = nil
	for _, q := range list {
		if strings.Contains(q.SQL, part) {
			return q
		}
	}
	t.Fatalf("no statement has %q", part)
	return pgx.TraceQueryStartData{}
}

func logged(t *testing.T, url string) (*store.Store, *pgxpool.Pool, *statements) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	log := &statements{}
	cfg.ConnConfig.Tracer = log
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return store.New(pool), pool, log
}

// TestLookupsUseTheirIndexes: the statements that look something up without a tenant to start from, or list and sum up
// one tenant's part of a table, find it by an index (migration 0108), as the runtime role under row-level security.
func TestLookupsUseTheirIndexes(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, _, log := logged(t, urls.Runtime)
	if _, _, err := st.ApplyApp(ctx, operator, devflow); err != nil {
		t.Fatal(err)
	}
	owner := user(t, st, "a@acme.test")
	acme := tenant(t, st, owner, "acme")
	id := acme.ID.String()
	superuser(t, urls.Super,
		`SET session_replication_role = replica`, // no foreign keys: most of these rows belong to nobody
		`INSERT INTO app_user (id, email, email_verified, status, version)
			SELECT md5('u' || n)::uuid, 'User' || n || '@acme.test', true, 'active', 1 FROM generate_series(1, 20000) n`,
		`INSERT INTO membership (tenant_id, user_id, tenant_role, status, version)
			SELECT '`+id+`', md5('u' || n)::uuid, 'member', 'active', 1 FROM generate_series(1, 5000) n`,
		`INSERT INTO audit_event (tenant_id, seq, time, actor_kind, actor_id, action, prev_hash, hash)
			SELECT md5('t' || n % 200)::uuid, n, now(), 'user', md5('u' || n % 5000)::uuid, 'x', '\x00', '\x00'
			FROM generate_series(1, 40000) n`,
		`INSERT INTO audit_event (tenant_id, seq, time, actor_kind, action, prev_hash, hash)
			SELECT NULL, 1000 + n, now(), 'system', 'x', '\x00', '\x00' FROM generate_series(1, 20000) n`,
		`UPDATE audit_chain SET seq = 21000 WHERE chain = '00000000-0000-0000-0000-000000000000'`,
		`INSERT INTO role_grant (id, tenant_id, app_id, subject_type, subject_id, role, status, version)
			SELECT md5('g' || n)::uuid, md5('t' || n % 200)::uuid, md5('a' || n % 5)::uuid, 'user', md5('u' || n)::uuid,
			'role' || n % 7, 'revoked', 1 FROM generate_series(1, 40000) n`,
		`INSERT INTO role_collection_grant (tenant_id, grant_id, collection_id, user_id)
			SELECT tenant_id, id, id, subject_id FROM role_grant`,
		`INSERT INTO role_collection (id, tenant_id, name, version)
			SELECT md5('c' || n)::uuid, md5('t' || n % 200)::uuid, 'c' || n, 1 FROM generate_series(1, 10000) n`,
		`INSERT INTO access_review (id, tenant_id, name, status, due_at, version, created_at)
			SELECT md5('r' || n)::uuid, CASE WHEN n % 20 = 0 THEN '`+id+`'::uuid ELSE md5('t' || n % 200)::uuid END, 'r',
			'completed', now(), 1, now() - make_interval(mins => n) FROM generate_series(1, 20000) n`,
		`INSERT INTO assistant_usage (tenant_id, user_id, day, input_tokens, output_tokens)
			SELECT CASE WHEN u % 100 = 0 THEN '`+id+`'::uuid ELSE md5('t' || u % 100)::uuid END, md5('u' || u)::uuid,
			current_date - d, 1, 1 FROM generate_series(300, 0, -1) d, generate_series(1, 300) u`,
		`INSERT INTO email_outbox (to_address, subject, body_text, state)
			SELECT 'x@acme.test', 's', 'b', CASE WHEN n % 1000 = 0 THEN 'failed' ELSE 'sent' END
			FROM generate_series(1, 30000) n`,
		`INSERT INTO scim_user (tenant_id, user_id, user_name, email, version, created_at)
			SELECT '`+id+`', md5('u' || n)::uuid, 'n' || n, 'n' || n || '@acme.test', 1,
			now() - make_interval(mins => n * 7919 % 10007) FROM generate_series(1, 20000) n`,
		`INSERT INTO scim_group (id, tenant_id, display_name, version, created_at)
			SELECT md5('s' || n)::uuid, '`+id+`', 'g' || n, 1, now() - make_interval(mins => n * 7919 % 10007)
			FROM generate_series(1, 20000) n`,
		`INSERT INTO data_run (id, tenant_id, app_id, service, kind, state, result, runner, actor, subject_id, finished_at)
			SELECT md5('d' || n)::uuid, md5('t' || n % 200)::uuid, md5('a')::uuid, 'db', 'erase', 'succeeded', 'erased',
			'matura', '{}', md5('u' || n)::uuid, now() FROM generate_series(1, 20000) n`,
		`INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, version) VALUES ('`+id+`', 'acme.test', 'c',
			now(), 1)`,
		`INSERT INTO tenant_sso (tenant_id, alias, protocol, display_name, version, jit) VALUES ('`+id+`', 'acme-idp', 'oidc',
			'Acme', 1, false)`,
		`VACUUM ANALYZE`)
	op := store.Scope{Operator: true}
	in := store.Scope{TenantID: acme.ID, UserID: owner}
	explain := func(sc store.Scope, q pgx.TraceQueryStartData) string {
		t.Helper()
		var plan []string
		if err := st.InTx(ctx, sc, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, "EXPLAIN (COSTS OFF) "+q.SQL,
				append([]any{pgx.QueryExecModeSimpleProtocol}, q.Args...)...)
			if err != nil {
				return err
			}
			plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}); err != nil {
			t.Fatalf("%v\n%s", err, q.SQL)
		}
		return strings.Join(plan, "\n")
	}
	person := func(n int) uuid.UUID {
		var u uuid.UUID
		if err := connect(t, urls.Super).QueryRow(ctx, `SELECT md5($1)::uuid`, fmt.Sprintf("u%d", n)).Scan(&u); err != nil {
			t.Fatal(err)
		}
		return u
	}
	seven := person(7)
	page := store.SCIMQuery{Limit: 100}
	for _, c := range []struct {
		name, part, index string
		scope             store.Scope
		run               func() error
	}{
		{"a person's export: their events", "FROM audit_event WHERE actor_id = $1", "audit_event_actor_all", op,
			func() error { _, err := st.ExportUserData(ctx, seven); return err }},
		{"a person's export: their grants", "FROM role_grant g JOIN app a", "role_grant_subject_all", op,
			func() error { _, err := st.ExportUserData(ctx, seven); return err }},
		{"an account by its address", "FROM app_user WHERE lower(email)", "app_user_email_lower", store.Scope{},
			func() error { _, err := st.FindUserByEmail(ctx, "uSER7@acme.test"); return err }},
		{"a member at a first sign-in by SSO", "lower(u.email) = lower($2)", "app_user_email_lower", op,
			func() error {
				_, err := st.SSOLogin(ctx, "acme-idp", store.UserProfile{Email: "uSER7@acme.test"})
				return err
			}},
		{"the grants of a role", "DELETE FROM role_grant WHERE app_id", "role_grant_role", op, func() error {
			role := store.NewRole{Name: "gone", Permissions: []string{"run.read"}}
			if _, err := st.CreateRole(ctx, op, "devflow", role); err != nil {
				return err
			}
			return st.DeleteRole(ctx, op, "devflow", "gone")
		}},
		{"an organisation's access reviews", "FROM access_review r WHERE r.tenant_id = $1", "access_review_tenant", in,
			func() error { _, _, err := st.ListAccessReviews(ctx, in, acme.ID, store.Page{}); return err }},
		{"an organisation's assistant use this month", "coalesce(sum(input_tokens + output_tokens), 0) FROM assistant_usage",
			"assistant_usage_tenant_day", in,
			func() error { _, err := st.AssistantGate(ctx, in, acme.ID, owner, time.Now()); return err }},
		{"collections to apply", "FROM role_collection WHERE state = 'applying'", "role_collection_applying", op,
			func() error { _, err := st.ApplyRoleCollections(ctx); return err }},
		{"mail given up", "FROM email_outbox WHERE state = 'failed'", "email_outbox_failed", op,
			func() error { _, err := st.Backlog(ctx); return err }},
		{"a page of the directory's people", "ORDER BY u.created_at, u.user_id", "scim_user_created", in,
			func() error { _, _, err := st.ListSCIMUsers(ctx, acme.ID, page); return err }},
		{"a page of the directory's groups", "ORDER BY g.created_at, g.id", "scim_group_created", in,
			func() error { _, _, err := st.ListSCIMGroups(ctx, acme.ID, page, false); return err }},
		{"one of the directory's people", "SELECT count(*) FROM scim_user", "scim_user_", in, func() error {
			list, n, err := st.ListSCIMUsers(ctx, acme.ID, store.SCIMQuery{Limit: 10,
				Conds: []store.SCIMCond{{Attr: "id", Value: strings.ToUpper(seven.String())}}})
			if err == nil && (n != 1 || len(list) != 1 || list[0].UserID != seven) {
				return fmt.Errorf("found %d: %+v", n, list)
			}
			return err
		}},
		{"evidence just recorded", "FROM audit_event\n\t\t\tWHERE tenant_id IS NULL", "audit_event_tenant", op, func() error {
			e, err := st.RecordEvidence(ctx, op, "scan", true, nil)
			if err == nil && e.Kind != "scan" {
				return fmt.Errorf("another event: %+v", e)
			}
			return err
		}},
	} {
		log.mu.Lock()
		log.list = nil
		log.mu.Unlock()
		if err := c.run(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if plan := explain(c.scope, log.containing(t, c.part)); !strings.Contains(plan, c.index) {
			t.Errorf("%s does not use %s:\n%s", c.name, c.index, plan)
		}
	}

	// the provisioner's two repairs, which find nothing nearly always
	if _, err := st.NextEraseJob(ctx, nil, time.Minute); err != nil && err != store.ErrNotFound {
		t.Fatal(err)
	}
	log.mu.Lock()
	var repairs []pgx.TraceQueryStartData
	for _, q := range log.list {
		if strings.Contains(q.SQL, "UPDATE data_run") && (strings.Contains(q.SQL, "state = 'failed' AND") ||
			strings.Contains(q.SQL, "result = 'superseded'")) {
			repairs = append(repairs, q)
		}
	}
	log.mu.Unlock()
	if len(repairs) != 2 {
		t.Fatalf("%d repairs", len(repairs))
	}
	for _, q := range repairs {
		if plan := explain(op, q); !strings.Contains(plan, "data_run_erase_repair") {
			t.Errorf("a repair of erase runs:\n%s", plan)
		}
	}
	// what the foreign key from what collections made to their grants asks for each grant that is deleted
	if plan := explain(op, pgx.TraceQueryStartData{SQL: `DELETE FROM ONLY role_collection_grant WHERE $1 = grant_id`,
		Args: []any{seven}}); !strings.Contains(plan, "role_collection_grant_grant") {
		t.Errorf("a grant's collections:\n%s", plan)
	}
}

// eventsRead runs fn and returns how many rows of audit_event the database looked at for it.
func eventsRead(t *testing.T, pool *pgxpool.Pool, su *pgx.Conn, fn func()) int64 {
	t.Helper()
	read := func() (n int64) {
		t.Helper()
		for range 4 { // whichever connection of the pool ran it
			if _, err := pool.Exec(ctx, `SELECT pg_stat_force_next_flush()`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := su.Exec(ctx, `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatal(err)
		}
		if err := su.QueryRow(ctx, `SELECT coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0) +
				(SELECT coalesce(sum(idx_tup_read), 0) FROM pg_stat_user_indexes WHERE relname = 'audit_event')
			FROM pg_stat_user_tables WHERE relname = 'audit_event'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := read()
	fn()
	return read() - before
}

// TestAuditRetentionReadsWhatIsDue: a retention run with nothing due reads the oldest event and not the log, and one
// with something due deletes exactly that, for an organisation's chain and for the installation's (migration 0109).
func TestAuditRetentionReadsWhatIsDue(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, pool, _ := logged(t, urls.Runtime)
	owner := user(t, st, "a@acme.test")
	acme, globex := tenant(t, st, owner, "acme"), tenant(t, st, owner, "globex")
	id := acme.ID.String()
	superuser(t, urls.Super,
		`DELETE FROM audit_event`,
		`INSERT INTO audit_event (tenant_id, seq, time, actor_kind, action, prev_hash, hash)
			SELECT '`+globex.ID.String()+`', n, now(), 'user', 'x', '\x00', decode(md5(n::text), 'hex')
			FROM generate_series(1, 20000) n`,
		`INSERT INTO audit_event (tenant_id, seq, time, actor_kind, action, prev_hash, hash)
			SELECT '`+id+`', n, now() - make_interval(mins => 50000 - n), 'user', 'x', '\x00', decode(md5(n::text), 'hex')
			FROM generate_series(1, 50000) n`,
		`INSERT INTO audit_event (tenant_id, seq, time, actor_kind, action, prev_hash, hash)
			SELECT NULL, n, now() - make_interval(mins => 20000 - n), 'system', 'x', '\x00', decode(md5(n::text), 'hex')
			FROM generate_series(1, 20000) n`,
		`UPDATE audit_chain SET seq = CASE WHEN chain = '`+id+`' THEN 50000 ELSE 20000 END`,
		`VACUUM ANALYZE audit_event`)
	su := connect(t, urls.Super)
	tenantRun := func(want int64) {
		t.Helper()
		p, err := st.PurgeAudit(ctx, acme.ID)
		if err != nil || p.Purged != want || p.AnchorSeq != want {
			t.Fatalf("an organisation's log: %+v, %v; want %d", p, err, want)
		}
	}
	installationRun := func(want int64) {
		t.Helper()
		p, err := st.PurgeInstallationAudit(ctx, 400)
		if err != nil || p.Purged != want || p.AnchorSeq != want {
			t.Fatalf("the installation's log: %+v, %v; want %d", p, err, want)
		}
	}
	if n := eventsRead(t, pool, su, func() { tenantRun(0) }); n > 20 {
		t.Errorf("an organisation's run with nothing due read %d of 50000 events", n)
	}
	if n := eventsRead(t, pool, su, func() { installationRun(0) }); n > 20 {
		t.Errorf("the installation's run with nothing due read %d of 20000 events", n)
	}

	superuser(t, urls.Super, `UPDATE audit_event SET time = time - interval '500 days'
		WHERE (tenant_id = '`+id+`' AND seq <= 300) OR (tenant_id IS NULL AND seq <= 500)`,
		// a later event with an old time (a replica's clock) stays: only what comes before every kept event goes
		`UPDATE audit_event SET time = time - interval '500 days' WHERE tenant_id = '`+id+`' AND seq = 400`)
	if n := eventsRead(t, pool, su, func() { tenantRun(300) }); n > 5000 {
		t.Errorf("deleting 300 events read %d", n)
	}
	// a batch smaller than what is due ends where it should, and the next goes on from there
	for _, c := range []struct {
		limit        int
		purged, last int64
	}{{200, 200, 200}, {200, 200, 400}, {200, 100, 500}} {
		var purged, anchor int64
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT purged, anchor_seq FROM matura_audit_purge_installation(400, $1)`, c.limit).
				Scan(&purged, &anchor)
		}); err != nil || purged != c.purged || anchor != c.last {
			t.Fatalf("a batch: %d up to %d, %v; want %+v", purged, anchor, err, c)
		}
	}
	p, err := st.PurgeInstallationAudit(ctx, 400)
	if err != nil || p.Purged != 0 {
		t.Fatalf("a run after the last batch: %+v, %v", p, err)
	}
	for q, want := range map[string]int64{
		`SELECT min(seq) FROM audit_event WHERE tenant_id = '` + id + `'`:                 301,
		`SELECT min(seq) FROM audit_event WHERE tenant_id IS NULL`:                        501,
		`SELECT count(*) FROM audit_event WHERE tenant_id = '` + globex.ID.String() + `'`: 20000,
	} {
		var n int64
		if err := su.QueryRow(ctx, q).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d, %v; want %d", q, n, err, want)
		}
	}
	// the whole of a chain may be due, with the record of the first run at its end
	superuser(t, urls.Super, `UPDATE audit_event SET time = now() - interval '500 days' WHERE tenant_id = '`+id+`'`)
	if p, err := st.PurgeAudit(ctx, acme.ID); err != nil || p.Purged != 49701 || p.AnchorSeq != 50001 {
		t.Errorf("a chain that is all due: %+v, %v", p, err)
	}
}

// TestAFarBehindAppCatchesUp: a page of the feed looks at a bounded part of it, and its cursor moves past what the app
// may not see, so an app that is far behind reaches the end in a few calls.
func TestAFarBehindAppCatchesUp(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, _, _ := logged(t, urls.Runtime)
	app, _, err := st.ApplyApp(ctx, operator, devflow)
	if err != nil {
		t.Fatal(err)
	}
	owner := user(t, st, "a@acme.test")
	other := tenant(t, st, owner, "other") // devflow is off here
	if _, err := st.Sequence(ctx); err != nil {
		t.Fatal(err)
	}
	superuser(t, urls.Super,
		`INSERT INTO outbox (version, tenant_id, type, subject, payload)
			SELECT 1, '`+other.ID.String()+`', 'matura.workspace.updated', 'x', '{}' FROM generate_series(1, 120000)`,
		`UPDATE outbox SET seq = nextval('outbox_seq') WHERE seq IS NULL`)
	acme := tenant(t, st, owner, "acme")
	if _, err := st.EnableApp(ctx, operator, acme.ID, "devflow"); err != nil {
		t.Fatal(err)
	}
	var cursor, last int64
	var seen []string
	calls := 0
	for more := true; more; calls++ {
		if calls == 10 {
			t.Fatalf("not at the end after %d calls: cursor %d", calls, cursor)
		}
		var page []store.Change
		last = cursor
		if page, cursor, more, err = st.ChangesPage(ctx, app, cursor, 10); err != nil {
			t.Fatal(err)
		}
		if cursor-last > 50000 || more && cursor == last {
			t.Fatalf("call %d went from %d to %d", calls, last, cursor)
		}
		for _, c := range page {
			seen = append(seen, c.Type)
		}
	}
	if !strings.Contains(strings.Join(seen, " "), "matura.tenant_app.") || cursor < 120000 {
		t.Errorf("at %d, seen %v", cursor, seen)
	}
}

// TestUsageReportsDoNotDeadlock: reports that name the same meters in opposite order lock the counters in one order.
func TestUsageReportsDoNotDeadlock(t *testing.T) {
	m := newMetered(t)
	const rounds = 200
	var wg sync.WaitGroup
	for _, meters := range [][]string{{"runs", "minutes", "seats"}, {"seats", "minutes", "runs"}} {
		wg.Go(func() {
			for range rounds {
				var events []store.UsageEvent
				for _, meter := range meters {
					events = append(events, store.UsageEvent{ID: ids.New().String(), Meter: meter, Quantity: 1})
				}
				got, err := m.st.RecordUsage(ctx, m.app, m.acme, events)
				if err != nil {
					t.Errorf("%v: %v", meters, err)
					return
				}
				for i, r := range got { // the answer keeps the report's order
					if r.ID != events[i].ID || r.Status != "recorded" {
						t.Errorf("answer %d: %+v", i, r)
					}
				}
			}
		})
	}
	wg.Wait()
	if n := m.used(m.acme, "devflow.runs"); n != 2*rounds {
		t.Errorf("counted %d runs, want %d", n, 2*rounds)
	}
}

// TestMemberAccessReadsTheirGrantsOnly: showing one member's access does not read what collections and the directory
// made for everybody else.
func TestMemberAccessReadsTheirGrantsOnly(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, _, log := logged(t, urls.Runtime)
	if _, _, err := st.ApplyApp(ctx, operator, devflow); err != nil {
		t.Fatal(err)
	}
	owner := user(t, st, "a@acme.test")
	acme := tenant(t, st, owner, "acme")
	sc := store.Scope{UserID: owner, TenantID: acme.ID}
	log.mu.Lock()
	log.list = nil
	log.mu.Unlock()
	if _, err := st.GetMemberAccess(ctx, sc, acme.ID, owner); err != nil {
		t.Fatal(err)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	n := 0
	for _, q := range log.list {
		if strings.Contains(q.SQL, "FROM role_collection_grant r") || strings.Contains(q.SQL, "FROM scim_managed_grant mg") {
			n++
			if ids, ok := q.Args[1].([]uuid.UUID); !ok || ids == nil {
				t.Errorf("asks for every grant of the organisation: %v", q.Args)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d statements, want 2", n)
	}
}

// TestOperatorSearchTakesTextAsItIs: % and _ in what an operator searches for are characters, not wildcards.
func TestOperatorSearchTakesTextAsItIs(t *testing.T) {
	st, _ := setup(t)
	a, b := user(t, st, "a_100%@acme.test"), user(t, st, "ab1000@acme.test")
	op := store.Scope{UserID: a, Operator: true}
	tenant(t, st, b, "plain")
	for q, want := range map[string]int{"%": 1, "_": 1, `\`: 0, "ACME": 2, "": 2} {
		got, err := st.ListUsers(ctx, op, q, uuid.Nil, 10)
		if err != nil || len(got) != want {
			t.Errorf("people with %q: %d, %v; want %d", q, len(got), err, want)
		}
	}
	for q, want := range map[string]int{"%": 0, "_": 0, "LAI": 1, "": 1} {
		got, _, err := st.ListTenantsAdmin(ctx, op, store.TenantQuery{Q: q, Limit: 10})
		if err != nil || len(got) != want {
			t.Errorf("organisations with %q: %d, %v; want %d", q, len(got), err, want)
		}
	}
}
