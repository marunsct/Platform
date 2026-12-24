// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// keptTables are the tables that still hold rows of a tenant once its deletion is done, each with its reason (technical
// specification §5.3). Every other table of tenantTables must be empty for it, so a migration that adds a tenant's
// table fails the test below until the purge deletes its rows or this says why they stay.
var keptTables = map[string]string{
	"tenant":              "its slug is never used again",
	"membership":          "removed: who was a member, for the audit log and erasure",
	"role_grant":          "revoked: what the ended memberships held",
	"workspace":           "what the revoked grants name",
	"tenant_app":          "which apps to tell about the deletion",
	"agent":               "deleted: its client id is never used again; name, description and owner are cleared",
	"agent_oversight":     "the record of people's decisions about agents, by id (EU AI Act Art. 12 and 26)",
	"binding":             "deleted: the evidence of what was removed where",
	"data_run":            "the evidence that apps' data was deleted (its own retention)",
	"email_outbox":        "deleted 30 days after the message was made (PruneEmails)",
	"audit_event":         "the audit log has its own retention",
	"audit_chain":         "the audit log's anchor",
	"audit_retention":     "the audit log's retention",
	"tenant_key":          "destroyed: it keeps a new key from being made",
	"usage_event":         "billing; MATURA_USAGE_RETENTION",
	"usage_counter":       "billing",
	"billing_dead_letter": "usage that is still to be billed",
}

// seedTenants puts a row of each of two tenants in every table (the isolation test's seeds) and returns the tenants
// and their people.
func seedTenants(t *testing.T, su *pgxpool.Pool) (a, b uuid.UUID, person map[uuid.UUID]uuid.UUID) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := su.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	app := ids.New()
	exec(`INSERT INTO app (id, slug, name, client_id, manifest, status, version)
		VALUES ($1, 'devflow', 'D', 'devflow', '{}', 'active', 1)`, app)
	exec(`INSERT INTO app_role (app_id, name, is_default, version) VALUES ($1, 'viewer', true, 1)`, app)
	a, b = ids.New(), ids.New()
	person = map[uuid.UUID]uuid.UUID{a: ids.New(), b: ids.New()}
	for _, u := range person {
		exec(`INSERT INTO app_user (id, kind, status, version) VALUES ($1, 'human', 'active', 1)`, u)
	}
	for _, table := range tenantTables {
		if table.view {
			continue
		}
		for _, tid := range []uuid.UUID{a, b} {
			exec(strings.NewReplacer("{t}", tid.String(), "{u}", person[tid].String(), "{app}", app.String()).Replace(table.seed))
		}
	}
	return a, b, person
}

// tenantRows is every row of a tenant in a table, as text.
func tenantRows(t *testing.T, su *pgxpool.Pool, table string, tid uuid.UUID) string {
	t.Helper()
	col := "tenant_id"
	for _, tt := range tenantTables {
		if tt.name == table {
			col = tt.column
		}
	}
	var s string
	if err := su.QueryRow(ctx, `SELECT coalesce(string_agg(x::text, ';' ORDER BY x::text), '') FROM `+
		pgx.Identifier{table}.Sanitize()+` x WHERE `+pgx.Identifier{col}.Sanitize()+` = $1`, tid).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestFinishingADeletedTenantPurgesItsDataOnly (C4): when a tenant's deletion finishes, its rows are deleted but for
// keptTables, memberships removed, grants revoked, agents deleted, its SSO connection marked, and what the purger then
// removes from Keycloak (identity provider, portal client, agents' clients) goes from its rows too. Nothing of another
// tenant changes, in any table.
func TestFinishingADeletedTenantPurgesItsDataOnly(t *testing.T) {
	db, su := isolationDB(t)
	st := store.New(db)
	a, b, person := seedTenants(t, su)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := su.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	// both joined through a sign-up link, and both have an agent somebody described
	exec(`UPDATE membership m SET source = 'signup', signup_link_id = l.id FROM signup_link l WHERE l.tenant_id = m.tenant_id`)
	exec(`UPDATE agent g SET name = 'Mia''s helper', description = 'reads Mia''s mail', client_uuid = 'uuid-' || g.tenant_id,
		owner_id = m.user_id FROM membership m WHERE m.tenant_id = g.tenant_id`)
	exec(`UPDATE app_user u SET display_name = g.name FROM agent g WHERE g.id = u.id`)
	users := func(tid uuid.UUID) (s string) {
		t.Helper()
		if err := su.QueryRow(ctx, `SELECT string_agg(u::text, ';' ORDER BY u.id) FROM app_user u WHERE id IN
			(SELECT id FROM agent WHERE tenant_id = $1 UNION SELECT user_id FROM membership WHERE tenant_id = $1)`, tid).
			Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	exec(`UPDATE tenant_domain SET verified_at = now() WHERE tenant_id = $1`, a)
	usersB := users(b)
	before := map[string]string{}
	for _, table := range tenantTables {
		if !table.view {
			before[table.name] = tenantRows(t, su, table.name, b)
		}
	}

	exec(`UPDATE tenant SET status = 'pending_deletion', purge_after = now() - interval '1 hour' WHERE id = $1`, a)
	if n, err := st.PurgeDueTenants(ctx); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	exec(`UPDATE binding SET state = 'deleted' WHERE tenant_id = $1`, a) // its apps confirmed
	if n, err := st.FinishDeletedTenants(ctx); err != nil || n != 1 {
		t.Fatalf("finish: %d %v", n, err)
	}
	var status, members, grants string
	if err := su.QueryRow(ctx, `SELECT (SELECT status FROM tenant WHERE id = $1),
		(SELECT string_agg(status, ',') FROM membership WHERE tenant_id = $1),
		(SELECT string_agg(status, ',') FROM role_grant WHERE tenant_id = $1)`, a).Scan(&status, &members, &grants); err != nil {
		t.Fatal(err)
	}
	if status != "deleted" || members != "removed" || grants != "revoked" {
		t.Fatalf("tenant %s, memberships %s, grants %s", status, members, grants)
	}
	var purged map[string]int64
	if err := su.QueryRow(ctx, `SELECT data FROM audit_event WHERE tenant_id = $1 AND action = 'tenant.data_purged'`, a).
		Scan(&purged); err != nil {
		t.Fatal(err)
	}
	if purged["tenant_domain"] != 1 || purged["scim_user"] != 1 || purged["membership"] != 1 || purged["tenant_sso"] != 1 {
		t.Fatalf("tenant.data_purged: %v", purged)
	}

	// the connection waits for its identity provider to go
	due, err := st.IdentityProvidersToRemove(ctx)
	if err != nil || len(due) != 1 || due[0].TenantID != a || due[0].Alias != "sso-"+a.String() {
		t.Fatalf("to remove: %+v %v", due, err)
	}
	if err := st.IdentityProviderRemoved(ctx, a); err != nil {
		t.Fatal(err)
	}
	if got := tenantRows(t, su, "tenant_sso", a); got != "" {
		t.Fatalf("connection left: %s", got)
	}
	if due, err := st.IdentityProvidersToRemove(ctx); err != nil || len(due) != 0 {
		t.Fatalf("still to remove: %+v %v", due, err)
	}
	if due, err := st.PortalsToRemove(ctx); err != nil || len(due) != 1 || due[0].TenantID != a {
		t.Fatalf("portals to remove: %+v %v", due, err)
	}
	if err := st.PortalRemoved(ctx, a); err != nil {
		t.Fatal(err)
	}

	// and so does its agent for its client; the agent's names and its account's are gone already
	agents, err := st.AgentClientsToRemove(ctx)
	if err != nil || len(agents) != 1 || agents[0].TenantID != a || agents[0].ClientUUID != "uuid-"+a.String() {
		t.Fatalf("agents' clients to remove: %+v %v", agents, err)
	}
	if got := tenantRows(t, su, "agent", a) + users(a); strings.Contains(got, "Mia") ||
		strings.Contains(tenantRows(t, su, "agent", a), person[a].String()) {
		t.Errorf("the agent's row or account still says whose it was: %s", got)
	}
	var agent, account string
	if err := su.QueryRow(ctx, `SELECT g.status, u.status FROM agent g JOIN app_user u ON u.id = g.id WHERE g.tenant_id = $1`,
		a).Scan(&agent, &account); err != nil || agent != "deleted" || account != "deleted" {
		t.Errorf("agent %s, its account %s, %v", agent, account, err)
	}
	if err := st.AgentClientRemoved(ctx, a, agents[0].AgentID); err != nil {
		t.Fatal(err)
	}
	if agents, err := st.AgentClientsToRemove(ctx); err != nil || len(agents) != 0 {
		t.Fatalf("agents' clients still to remove: %+v %v", agents, err)
	}
	// the other tenant's agent is not one to remove, and saying it was removed changes nothing
	var agentB uuid.UUID
	if err := su.QueryRow(ctx, `SELECT id FROM agent WHERE tenant_id = $1`, b).Scan(&agentB); err != nil {
		t.Fatal(err)
	}
	if err := st.AgentClientRemoved(ctx, b, agentB); err != nil {
		t.Fatal(err)
	}

	for _, table := range tenantTables {
		if table.view {
			continue
		}
		got, why := tenantRows(t, su, table.name, a), keptTables[table.name]
		if got != "" && why == "" {
			t.Errorf("%s keeps the deleted tenant's rows, and keptTables does not say why: %s", table.name, got)
		}
		if got == "" && why != "" {
			t.Errorf("%s keeps nothing of the deleted tenant: take it out of keptTables", table.name)
		}
	}
	if got := users(b); got != usersB {
		t.Errorf("the other tenant's people or agents changed:\n%s\n%s", usersB, got)
	}
	for table, was := range before {
		if got := tenantRows(t, su, table, b); got != was && table != "audit_event" && table != "audit_chain" {
			t.Errorf("%s: the other tenant's rows changed:\n%s\n%s", table, was, got)
		}
	}
	// and its verified domain is free: the other tenant, which claimed the same one, verifies it
	d, err := st.RecordDomainCheck(ctx, store.Scope{UserID: person[b]}.InTenant(b), b, "x.example.test", "")
	if err != nil || d.VerifiedAt == nil {
		t.Fatalf("the other tenant verifies the released domain: %+v %v", d, err)
	}
}

// TestDomainOfADeletedTenantIsReleased: a domain verified by a tenant that is then deleted can be verified by another
// tenant once the deletion finishes, and not before.
func TestDomainOfADeletedTenantIsReleased(t *testing.T) {
	st, _ := setup(t)
	alice, gina := user(t, st, "alice@acme.test"), user(t, st, "gina@globex.test")
	acme, globex := tenant(t, st, alice, "acme"), tenant(t, st, gina, "globex")
	as := func(u uuid.UUID, tid uuid.UUID) store.Scope { return store.Scope{UserID: u}.InTenant(tid) }
	verify := func(u uuid.UUID, tid uuid.UUID) error {
		t.Helper()
		if _, err := st.AddDomain(ctx, as(u, tid), tid, "acme.test", "c-"+tid.String()); err != nil &&
			!errors.Is(err, store.ErrConflict) {
			t.Fatal(err)
		}
		_, err := st.RecordDomainCheck(ctx, as(u, tid), tid, "acme.test", "")
		return err
	}
	if err := verify(alice, acme.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ChangeTenantStatus(ctx, as(alice, acme.ID), acme.ID, store.TenantAction{Do: "delete"}); err != nil {
		t.Fatal(err)
	}
	if err := verify(gina, globex.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("while acme is pending deletion: %v", err)
	}
	if n, err := st.PurgeDueTenants(ctx); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if err := verify(gina, globex.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("while acme is deleting: %v", err)
	}
	if n, err := st.FinishDeletedTenants(ctx); err != nil || n != 1 {
		t.Fatalf("finish: %d %v", n, err)
	}
	if err := verify(gina, globex.ID); err != nil {
		t.Fatalf("after acme's deletion: %v", err)
	}
}

// TestTenantsDeletedEarlierArePurged: a tenant that was deleted by an earlier version, and so still holds its domain
// and its connection, is purged by PurgeDeletedTenantData; a second call finds nothing.
func TestTenantsDeletedEarlierArePurged(t *testing.T) {
	db, su := isolationDB(t)
	st := store.New(db)
	a, b, _ := seedTenants(t, su)
	// b was purged by a version that left only links, sinks and agents behind
	left := []string{"signup_link", "audit_sink", "agent"}
	if _, err := su.Exec(ctx, `UPDATE tenant SET status = 'deleted' WHERE id = $1`, a); err != nil {
		t.Fatal(err)
	}
	wasB := tenantRows(t, su, "tenant_domain", b)
	if n, err := st.PurgeDeletedTenantData(ctx); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if got := tenantRows(t, su, "tenant_domain", a); got != "" {
		t.Fatalf("domain left: %s", got)
	}
	if tenantRows(t, su, "tenant_domain", b) != wasB {
		t.Fatal("the active tenant's domain changed")
	}
	if due, err := st.IdentityProvidersToRemove(ctx); err != nil || len(due) != 1 || due[0].TenantID != a {
		t.Fatalf("to remove: %+v %v", due, err)
	}
	if n, err := st.PurgeDeletedTenantData(ctx); err != nil || n != 0 {
		t.Fatalf("second purge: %d %v", n, err)
	}
	if _, err := su.Exec(ctx, `UPDATE tenant SET status = 'deleted' WHERE id = $1`, b); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`DELETE FROM tenant_domain`, `UPDATE tenant_sso SET remove_idp_at = now()`} {
		if _, err := su.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := st.PurgeDeletedTenantData(ctx); err != nil || n != 1 {
		t.Fatalf("purge of what is left: %d %v", n, err)
	}
	for _, table := range left {
		if got := tenantRows(t, su, table, b); got != "" && !strings.Contains(got, ",deleted,") {
			t.Errorf("%s left: %s", table, got)
		}
	}
	if n, err := st.PurgeDeletedTenantData(ctx); err != nil || n != 0 {
		t.Fatalf("purge again: %d %v", n, err)
	}
}

// TestOneFailingTenantDoesNotHoldUpTheOthers (C8): a tenant whose purge or finish fails every time is reported and
// skipped; the tenants after it are still purged and finished.
func TestOneFailingTenantDoesNotHoldUpTheOthers(t *testing.T) {
	db, su := isolationDB(t)
	st := store.New(db)
	owner := user(t, st, "o@acme.test")
	var due, deleting []uuid.UUID
	for i, slug := range []string{"bad-due", "good-due", "bad-deleting", "good-deleting"} {
		tn := tenant(t, st, owner, slug)
		status := "pending_deletion" // the bad one sorts first (i minutes)
		if strings.HasSuffix(slug, "deleting") {
			status = "deleting"
			deleting = append(deleting, tn.ID)
		} else {
			due = append(due, tn.ID)
		}
		if _, err := su.Exec(ctx, `UPDATE tenant SET status = $2, purge_after = now() - interval '1 hour' + make_interval(mins => $3),
			updated_at = now() - interval '1 hour' + make_interval(mins => $3) WHERE id = $1`, tn.ID, status, i); err != nil {
			t.Fatal(err)
		}
	}
	// the first of each fails: a row the code does not expect
	if _, err := su.Exec(ctx, `CREATE FUNCTION fail_for() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.slug LIKE 'bad-%' THEN RAISE EXCEPTION 'refused for %', NEW.slug; END IF; RETURN NEW; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `CREATE TRIGGER fail_for BEFORE UPDATE ON tenant FOR EACH ROW EXECUTE FUNCTION fail_for()`); err != nil {
		t.Fatal(err)
	}
	n, err := st.PurgeDueTenants(ctx)
	if n != 1 || err == nil || !strings.Contains(err.Error(), due[0].String()) {
		t.Fatalf("purge: %d %v", n, err)
	}
	n, err = st.FinishDeletedTenants(ctx) // the one purged just now too: it has no storage
	if n != 2 || err == nil || !strings.Contains(err.Error(), deleting[0].String()) {
		t.Fatalf("finish: %d %v", n, err)
	}
	statuses := map[uuid.UUID]string{}
	rows, err := su.Query(ctx, `SELECT id, status FROM tenant`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id uuid.UUID
		var s string
		if err := rows.Scan(&id, &s); err != nil {
			t.Fatal(err)
		}
		statuses[id] = s
	}
	if statuses[due[0]] != "pending_deletion" || statuses[due[1]] != "deleted" ||
		statuses[deleting[0]] != "deleting" || statuses[deleting[1]] != "deleted" {
		t.Fatalf("statuses: %v", statuses)
	}
}

// TestPruneUsage (C9): usage older than the retention goes, unless it is not exported yet to the configured billing
// provider or is in a dead letter; newer usage stays, a duplicate inside the window is still a duplicate, and day
// counters older than the retention go while month counters stay.
func TestPruneUsage(t *testing.T) {
	m := newMetered(t)
	now := time.Now()
	for _, id := range []string{"old-exported", "old-unexported", "old-dead", "new"} {
		if s := m.record(m.acme, id, "minutes", 1, now); s != "recorded" {
			t.Fatal(id, s)
		}
	}
	op := func(sql string, args ...any) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	op(`UPDATE usage_event SET occurred_at = now() - interval '500 days', export_seq = seq WHERE event_id LIKE 'old-%'`)
	op(`UPDATE usage_event SET export_seq = NULL WHERE event_id = 'old-unexported'`)
	op(`UPDATE usage_counter SET period_start = period_start - interval '500 days' WHERE period = 'day'`)
	op(`INSERT INTO usage_counter (tenant_id, meter, period, period_start, quantity)
		VALUES ($1, 'devflow.minutes', 'month', date_trunc('month', now()) - interval '24 months', 5)`, m.acme)
	op(`INSERT INTO billing_export (provider, cursor) SELECT 'lago', max(export_seq) FROM usage_event`)
	op(`INSERT INTO billing_dead_letter (provider, tenant_id, app_id, event_id, status, error)
		SELECT 'lago', tenant_id, app_id, event_id, 400, 'refused' FROM usage_event WHERE event_id = 'old-dead'`)
	events := func() (ids []string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `SELECT event_id FROM usage_event ORDER BY event_id`)
			if err != nil {
				return err
			}
			ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ids
	}

	if _, err := m.st.PruneUsage(ctx, 34*24*time.Hour, ""); err == nil {
		t.Fatal("a retention shorter than the late-usage window was accepted")
	}
	// with a provider, only what it has had goes
	if n, err := m.st.PruneUsage(ctx, 400*24*time.Hour, "lago"); err != nil || n != 1 {
		t.Fatalf("prune with a provider: %d %v", n, err)
	}
	if got := events(); !slices.Equal(got, []string{"new", "old-dead", "old-unexported"}) {
		t.Fatalf("left: %v", got)
	}
	// without one, unexported usage goes too; a dead letter still holds its event
	if n, err := m.st.PruneUsage(ctx, 400*24*time.Hour, ""); err != nil || n != 1 {
		t.Fatalf("prune without a provider: %d %v", n, err)
	}
	if got := events(); !slices.Equal(got, []string{"new", "old-dead"}) {
		t.Fatalf("left: %v", got)
	}
	if s := m.record(m.acme, "new", "minutes", 1, now); s != "duplicate" {
		t.Fatalf("a retry inside the window: %s", s)
	}
	var day, month int
	if err := pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE period = 'day'), count(*) FILTER (WHERE period = 'month')
			FROM usage_counter WHERE tenant_id = $1`, m.acme).Scan(&day, &month)
	}); err != nil {
		t.Fatal(err)
	}
	// the old day counter is gone (the duplicate counted nothing), the old month stays
	if day != 0 || month != 1 {
		t.Fatalf("%d day and %d month counters", day, month)
	}
}

// TestInstallationAuditRetention (C9, E6): the installation's audit events older than the retention are purged from
// the start of the chain, which still verifies from its new anchor; tenant chains are not touched; less than 400 days
// is refused, here and by the database function.
func TestInstallationAuditRetention(t *testing.T) {
	db, su := isolationDB(t)
	st := store.New(db)
	owner := user(t, st, "o@acme.test")
	acme := tenant(t, st, owner, "acme")
	var before int64 // installation events so far (people's accounts are recorded there)
	if err := su.QueryRow(ctx, `SELECT coalesce(max(seq), 0) FROM audit_event WHERE tenant_id IS NULL`).
		Scan(&before); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := st.RecordAudit(ctx, operator, uuid.Nil, "evidence.restore-test", "evidence",
			map[string]any{"n": i}); err != nil {
			t.Fatal(err)
		}
	}
	tenantEvents := tenantRows(t, su, "audit_event", acme.ID)
	// all but the last installation event are old (their time is part of the hash, so verification starts after them)
	if _, err := su.Exec(ctx, `UPDATE audit_event SET time = time - interval '500 days'
		WHERE tenant_id IS NULL AND seq <= $1`, before+2); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PurgeInstallationAudit(ctx, 399); err == nil {
		t.Fatal("399 days accepted")
	}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`)
		if err == nil {
			_, err = tx.Exec(ctx, `SELECT * FROM matura_audit_purge_installation(30, 10)`)
		}
		return err
	}); err == nil || !strings.Contains(err.Error(), "at least 400 days") {
		t.Fatalf("the function took 30 days: %v", err)
	}
	p, err := st.PurgeInstallationAudit(ctx, 400)
	if err != nil || p.Purged != before+2 || p.AnchorSeq != before+2 {
		t.Fatalf("purge: %+v %v", p, err)
	}
	v, err := st.VerifyAudit(ctx, operator, uuid.Nil)
	if err != nil || !v.OK || v.AnchorSeq != before+2 || v.AnchorHash != p.AnchorHash {
		t.Fatalf("verify after purge: %+v %v", v, err)
	}
	var actions []string
	rows, err := su.Query(ctx, `SELECT action FROM audit_event WHERE tenant_id IS NULL ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	if actions, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(actions, []string{"evidence.restore-test", "audit.purged"}) {
		t.Fatalf("left: %v", actions)
	}
	if got := tenantRows(t, su, "audit_event", acme.ID); got != tenantEvents {
		t.Fatal("a tenant's chain changed")
	}
	if p, err := st.PurgeInstallationAudit(ctx, 400); err != nil || p.Purged != 0 {
		t.Fatalf("second purge: %+v %v", p, err)
	}
}

// TestExpiredIdempotencyKeys (C3): expired keys are deleted by the purger's batch, not by every request, and a key
// that has expired but is still there is replaced by a new claim instead of answering the old request.
func TestExpiredIdempotencyKeys(t *testing.T) {
	st, pool := setup(t)
	caller := ids.New()
	if _, err := st.ClaimIdempotencyKey(ctx, caller, "old", []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteIdempotencyKey(ctx, caller, "old", store.StoredResponse{Status: 201, Body: []byte(`{"a":1}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimIdempotencyKey(ctx, caller, "fresh", []byte("h")); err != nil {
		t.Fatal(err)
	}
	op := func(sql string) (n int64) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, sql)
			n = tag.RowsAffected()
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	op(`UPDATE idempotency_key SET created_at = now() - interval '25 hours' WHERE key = 'old'`)
	// a new claim of the expired key runs the new request, whatever the old one was
	out, err := st.ClaimIdempotencyKey(ctx, caller, "old", []byte("second"))
	if err != nil || out != nil {
		t.Fatalf("claim of an expired key: %+v %v", out, err)
	}
	if _, err := st.ClaimIdempotencyKey(ctx, caller, "old", []byte("second")); !errors.Is(err, store.ErrIdempotencyInFlight) {
		t.Fatalf("the replaced key is a new claim: %v", err)
	}
	// a claim no longer clears the others; the purger's batch does
	op(`UPDATE idempotency_key SET created_at = now() - interval '25 hours' WHERE key = 'fresh'`)
	if _, err := st.ClaimIdempotencyKey(ctx, ids.New(), "other", []byte("h")); err != nil {
		t.Fatal(err)
	}
	if n := op(`SELECT 1 FROM idempotency_key WHERE key = 'fresh'`); n != 1 {
		t.Fatalf("a claim cleared another caller's key: %d", n)
	}
	if n, err := st.PruneIdempotencyKeys(ctx); err != nil || n != 1 {
		t.Fatalf("prune: %d %v", n, err)
	}
	if n := op(`SELECT 1 FROM idempotency_key`); n != 2 {
		t.Fatalf("%d keys left, want the replaced one and the other caller's", n)
	}
}
