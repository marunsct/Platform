// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// Cross-tenant isolation (technical specification §3), for every table in the database. The tables are read from the
// Postgres catalogue: each must be listed below, either with a row to put in it, which is then attacked from another
// tenant's scope, or as shared with the reason. A migration that adds a table fails this test until it does one.

type tenantTable struct {
	name   string
	column string // the column naming the tenant
	// seed puts one row of a tenant in the table; {t} is the tenant, {u} a person in it, {app} the app.
	seed string
	// operatorOnly: not even the tenant's own scope reads the rows.
	operatorOnly bool
	// anyoneInserts: by design any scope may add a row for any tenant (and still not read it).
	anyoneInserts bool
	// view: a view, which must be security_invoker so that the row-level security of what it reads applies.
	view bool
}

// In an order in which each row's references already exist.
var tenantTables = []tenantTable{
	{name: "tenant", column: "id", seed: `INSERT INTO tenant (id, slug, name, kind, status, version)
		VALUES ('{t}', 't-{t}', 'T', 'company', 'active', 1)`},
	{name: "membership", column: "tenant_id", seed: `INSERT INTO membership (tenant_id, user_id, tenant_role, status, version)
		VALUES ('{t}', '{u}', 'owner', 'active', 1)`},
	{name: "workspace", column: "tenant_id", seed: `INSERT INTO workspace (id, tenant_id, name, status, version)
		VALUES (gen_random_uuid(), '{t}', 'W', 'active', 1)`},
	{name: "tenant_app", column: "tenant_id", seed: `INSERT INTO tenant_app (tenant_id, app_id, status, version)
		VALUES ('{t}', '{app}', 'enabled', 1)`},
	{name: "role_grant", column: "tenant_id", seed: `INSERT INTO role_grant (id, tenant_id, app_id, subject_type, subject_id,
		role, status, version) VALUES (gen_random_uuid(), '{t}', '{app}', 'user', '{u}', 'viewer', 'active', 1)`},
	{name: "invitation", column: "tenant_id", seed: `INSERT INTO invitation (id, tenant_id, email, tenant_role, delivery,
		token_hash, expires_at, state, version) VALUES (gen_random_uuid(), '{t}', 'i@x.test', 'member', 'link',
		decode(md5('{t}'), 'hex'), now() + interval '1 day', 'pending', 1)`},
	{name: "signup_link", column: "tenant_id", seed: `INSERT INTO signup_link (id, tenant_id, label, token_hash,
		sealed_code, max_uses, expires_at, version) VALUES (gen_random_uuid(), '{t}', 'L', decode(md5('s{t}'), 'hex'),
		'\x01', 5, now() + interval '1 day', 1)`},
	{name: "binding", column: "tenant_id", seed: `INSERT INTO binding (id, tenant_id, app_id, mode, manager, state, version)
		VALUES (gen_random_uuid(), '{t}', '{app}', 'shared', 'app', 'requested', 1)`},
	// the runs of the data lifecycle: an organisation reads its own and writes none (ADR 0012 §7.1)
	{name: "data_run", column: "tenant_id", seed: `INSERT INTO data_run (id, tenant_id, app_id, service, kind, runner, actor)
		VALUES (gen_random_uuid(), '{t}', '{app}', 'main', 'plan', 'matura', '{}')`},
	// the view older replicas use, over the binding above; attacked like a table
	{name: "placement", column: "tenant_id", view: true},
	{name: "email_outbox", column: "tenant_id", operatorOnly: true, anyoneInserts: true,
		seed: `INSERT INTO email_outbox (tenant_id, to_address, subject, body_text) VALUES ('{t}', 'e@x.test', 's', 'b')`},
	{name: "audit_event", column: "tenant_id", seed: `INSERT INTO audit_event (tenant_id, seq, time, actor_kind, action,
		prev_hash, hash) VALUES ('{t}', 1, now(), 'system', 'seeded', '\x00', '\x01')`},
	{name: "audit_chain", column: "chain", seed: `INSERT INTO audit_chain (chain, seq, hash) VALUES ('{t}', 1, '\x01')`},
	{name: "audit_sink", column: "tenant_id", seed: `INSERT INTO audit_sink (id, tenant_id, url, secret)
		VALUES (gen_random_uuid(), '{t}', 'https://siem.example.test', '\x01')`},
	{name: "security_policy", column: "tenant_id", seed: `INSERT INTO security_policy (tenant_id, version) VALUES ('{t}', 1)`},
	{name: "support_access", column: "tenant_id", seed: `INSERT INTO support_access (id, tenant_id, operator_id, reason,
		duration_minutes, state) VALUES (gen_random_uuid(), '{t}', '{u}', 'r', 30, 'pending')`},
	{name: "tenant_domain", column: "tenant_id", seed: `INSERT INTO tenant_domain (tenant_id, domain, challenge, version)
		VALUES ('{t}', 'x.example.test', 'c', 1)`},
	{name: "tenant_sso", column: "tenant_id", seed: `INSERT INTO tenant_sso (tenant_id, alias, protocol, display_name, version)
		VALUES ('{t}', 'sso-{t}', 'oidc', 'S', 1)`},
	{name: "tenant_export", column: "tenant_id", seed: `INSERT INTO tenant_export (id, tenant_id, state)
		VALUES (gen_random_uuid(), '{t}', 'queued')`},
	{name: "audit_retention", column: "tenant_id", seed: `INSERT INTO audit_retention (tenant_id, version) VALUES ('{t}', 1)`},
	{name: "scim_token", column: "tenant_id", seed: `INSERT INTO scim_token (id, tenant_id, name, hash, prefix)
		VALUES (gen_random_uuid(), '{t}', 'n', decode(md5('{t}'), 'hex'), 'p')`},
	{name: "scim_user", column: "tenant_id", seed: `INSERT INTO scim_user (tenant_id, user_id, user_name, email, version)
		VALUES ('{t}', '{u}', 'u', 'u@x.test', 1)`},
	{name: "scim_group", column: "tenant_id", seed: `INSERT INTO scim_group (id, tenant_id, display_name, version)
		VALUES (gen_random_uuid(), '{t}', 'G', 1)`},
	{name: "scim_group_member", column: "tenant_id", seed: `INSERT INTO scim_group_member (tenant_id, group_id, user_id)
		SELECT '{t}', id, '{u}' FROM scim_group WHERE tenant_id = '{t}'`},
	{name: "scim_group_mapping", column: "tenant_id", seed: `INSERT INTO scim_group_mapping (id, tenant_id, group_name, app_id,
		role, version) VALUES (gen_random_uuid(), '{t}', 'G', '{app}', 'viewer', 1)`},
	{name: "scim_managed_grant", column: "tenant_id", seed: `INSERT INTO scim_managed_grant (tenant_id, grant_id, user_id)
		VALUES ('{t}', gen_random_uuid(), '{u}')`},
	{name: "sso_group_member", column: "tenant_id", seed: `INSERT INTO sso_group_member (tenant_id, user_id, group_name)
		VALUES ('{t}', '{u}', 'G')`},
	{name: "agent", column: "tenant_id", seed: `WITH a AS (INSERT INTO app_user (id, kind, status, version)
		VALUES (gen_random_uuid(), 'agent', 'active', 1) RETURNING id)
		INSERT INTO agent (id, tenant_id, kind, name, client_id, client_uuid, status, version)
		SELECT id, '{t}', 'agent', 'a', 'agent-{t}', 'c', 'active', 1 FROM a`},
	{name: "token_revocation", column: "tenant_id", seed: `INSERT INTO token_revocation (id, tenant_id, user_id, not_before, reason)
		VALUES (gen_random_uuid(), '{t}', '{u}', now(), 'r')`},
	{name: "agent_consent", column: "tenant_id", seed: `INSERT INTO agent_consent (id, tenant_id, agent_id, user_id, status, version)
		SELECT gen_random_uuid(), '{t}', id, '{u}', 'active', 1 FROM agent WHERE tenant_id = '{t}'`},
	{name: "api_key", column: "tenant_id", seed: `INSERT INTO api_key (id, tenant_id, holder_id, app_id, name, prefix, key_hash,
		permissions, created_by, expires_at) VALUES (gen_random_uuid(), '{t}', '{u}', '{app}', 'K', 'mk_', decode(md5('k{t}'), 'hex'),
		'{}', '{u}', now() + interval '1 day')`},
	{name: "outside_consent", column: "tenant_id", seed: `INSERT INTO outside_consent (id, tenant_id, client_id, client_name,
		user_id, app_id, permissions, expires_at) VALUES (gen_random_uuid(), '{t}', 'https://{t}.example/c.json', 'C', '{u}',
		'{app}', '{}', now() + interval '1 day')`},
	{name: "tenant_key", column: "tenant_id", seed: `INSERT INTO tenant_key (tenant_id, version, wrapped, sealed_by, status)
		VALUES ('{t}', 1, '\x01', 'installation', 'active')`},
	{name: "tenant_key_provider", column: "tenant_id", seed: `INSERT INTO tenant_key_provider (tenant_id, provider, key_ref,
		config, version) VALUES ('{t}', 'transit', 'k', '\x01', 1)`},
	{name: "usage_event", column: "tenant_id", seed: `INSERT INTO usage_event (tenant_id, app_id, meter, quantity, event_id,
		occurred_at) VALUES ('{t}', '{app}', 'devflow.runs', 1, 'e', now())`},
	{name: "usage_counter", column: "tenant_id", seed: `INSERT INTO usage_counter (tenant_id, meter, period, period_start)
		VALUES ('{t}', 'devflow.runs', 'month', date_trunc('month', now()))`},
	{name: "billing_customer", column: "tenant_id", seed: `INSERT INTO billing_customer (tenant_id, provider, customer_id, version)
		VALUES ('{t}', 'stripe', 'c', 1)`},
	{name: "billing_dead_letter", column: "tenant_id", operatorOnly: true, seed: `INSERT INTO billing_dead_letter (provider,
		tenant_id, app_id, event_id, status, error) VALUES ('stripe', '{t}', '{app}', 'e', 400, 'x')`},
	{name: "access_review", column: "tenant_id", seed: `INSERT INTO access_review (id, tenant_id, name, status, due_at, version)
		VALUES (gen_random_uuid(), '{t}', 'r', 'open', now(), 1)`},
	{name: "access_review_item", column: "tenant_id", seed: `INSERT INTO access_review_item (id, review_id, tenant_id, kind,
		user_id, role) SELECT gen_random_uuid(), id, '{t}', 'tenant_role', '{u}', 'owner' FROM access_review
		WHERE tenant_id = '{t}'`},
	{name: "agent_oversight", column: "tenant_id", seed: `INSERT INTO agent_oversight (tenant_id, app_id, event_id, kind,
		agent_id, person_id, action, occurred_at) VALUES ('{t}', '{app}', 'e', 'stop', gen_random_uuid(), '{u}', 'a', now())`},
	{name: "approval", column: "tenant_id", seed: `INSERT INTO approval (id, tenant_id, app_id, request_id, agent_id,
		person_id, permission, summary, state, expires_at) VALUES (gen_random_uuid(), '{t}', '{app}', 'r',
		gen_random_uuid(), '{u}', 'p', 's', 'pending', now())`},
	// the assistant's: the person's own as well as the tenant's (docs/review/2026-11-29-assistant.md §7)
	{name: "assistant_conversation", column: "tenant_id", seed: `INSERT INTO assistant_conversation (id, tenant_id, user_id,
		expires_at) VALUES (gen_random_uuid(), '{t}', '{u}', now() + interval '1 day')`},
	{name: "assistant_message", column: "tenant_id", seed: `INSERT INTO assistant_message (id, tenant_id, user_id,
		conversation_id, seq, role, content_sealed) SELECT gen_random_uuid(), '{t}', '{u}', id, 1, 'user', '\x01'
		FROM assistant_conversation WHERE tenant_id = '{t}'`},
	{name: "assistant_action", column: "tenant_id", seed: `INSERT INTO assistant_action (id, tenant_id, user_id,
		conversation_id, turn_seq, operation_id, class, method, path, call_sha256, card_sealed, expires_at)
		SELECT gen_random_uuid(), '{t}', '{u}', id, 1, 'createWorkspace', 'change', 'POST', '/v1/tenants/{t}/workspaces',
		'\x01', '\x01', now() + interval '10 minutes' FROM assistant_conversation WHERE tenant_id = '{t}'`},
	{name: "assistant_usage", column: "tenant_id", seed: `INSERT INTO assistant_usage (tenant_id, user_id, day, turns)
		VALUES ('{t}', '{u}', current_date, 1)`},
	{name: "assistant_turn_lease", column: "tenant_id", seed: `INSERT INTO assistant_turn_lease (tenant_id, user_id,
		conversation_id, token, until) VALUES ('{t}', '{u}', gen_random_uuid(), gen_random_uuid(), now() + interval '1 minute')`},
	// an organisation's portal and its role collections (docs/review/2026-11-30-portals-roles-linking.md §1.5, §2.4)
	{name: "tenant_portal", column: "tenant_id", seed: `INSERT INTO tenant_portal (tenant_id, accent, version)
		VALUES ('{t}', '#0055aa', 1)`},
	{name: "role_collection", column: "tenant_id", seed: `INSERT INTO role_collection (id, tenant_id, name, version)
		VALUES (gen_random_uuid(), '{t}', 'Analyst', 1)`},
	{name: "role_collection_item", column: "tenant_id", seed: `INSERT INTO role_collection_item (tenant_id, collection_id,
		app_id, role) SELECT '{t}', id, '{app}', 'viewer' FROM role_collection WHERE tenant_id = '{t}'`},
	{name: "role_collection_assignment", column: "tenant_id", seed: `INSERT INTO role_collection_assignment (id, tenant_id,
		collection_id, subject, user_id, source) SELECT gen_random_uuid(), '{t}', id, 'user', '{u}', 'manual'
		FROM role_collection WHERE tenant_id = '{t}'`},
	{name: "role_collection_grant", column: "tenant_id", seed: `INSERT INTO role_collection_grant (tenant_id, grant_id,
		collection_id, user_id) SELECT '{t}', g.id, c.id, '{u}' FROM role_grant g, role_collection c
		WHERE g.tenant_id = '{t}' AND c.tenant_id = '{t}'`},
}

// sharedTables belong to the installation, not to one tenant. refersToTenant marks the ones that name a tenant all
// the same, each of which needs its reason.
var sharedTables = map[string]struct {
	why            string
	refersToTenant bool
}{
	"app":                   {why: "installation-wide, guarded by the API (§3)"},
	"app_client":            {why: "which Keycloak client maturad made for an app"},
	"app_permission":        {why: "part of an app"},
	"app_role":              {why: "installation-wide, guarded by the API (§3)"},
	"app_secret":            {why: "read to authenticate an app before any scope exists; holds hashes only (§3)"},
	"app_user":              {why: "installation-wide, guarded by the API (§3); last_tenant_id is a preference", refersToTenant: true},
	"assistant_settings":    {why: "the installation's model configuration; operator-only row-level security of its own"},
	"app_data_login":        {why: "the read-only logins an operator registered for an app's own database, sealed; operator-only row-level security of its own (TestDataRowSecurity)"},
	"app_data_map_approval": {why: "an operator's approval of an app's data map; operator-only row-level security of its own (TestDataRowSecurity)"},
	"audit_redaction":       {why: "erased people, as hashes"},
	"billing_export":        {why: "one export cursor per billing provider"},
	"db_server":             {why: "view of service_instance, security_invoker"},
	"directory_deletion":    {why: "erased and discarded sign-in accounts to delete; operator-only row-level security of its own (TestSharedTableRowSecurity)"},
	"fga_app_model":         {why: "OpenFGA bookkeeping per app"},
	"fga_state":             {why: "OpenFGA bookkeeping"},
	"launch_choice":         {why: "the organisation a person launched an app in, per sign-in session and client: ids only, 12 hours; operator-only row-level security of its own (TestLaunchRowSecurity)", refersToTenant: true},
	"launch_key":            {why: "the keys launch tickets are signed with, sealed; operator-only row-level security of its own (TestLaunchRowSecurity)"},
	"launch_ticket":         {why: "launch tickets already used, by nonce; operator-only row-level security of its own (TestLaunchRowSecurity)"},
	"job":                   {why: "operators' long work (import, rewrap) and its results; operator-only row-level security of its own (TestJobRowSecurity)"},
	"installation_default":  {why: "defaults decided when the installation was first migrated; no tenant's data"},
	"idempotency_key":       {why: "per caller, with row-level security of its own (TestSharedTableRowSecurity)"},
	"operator_token":        {why: "operator API tokens, as hashes; operator-only row-level security of its own (TestOperatorTokenRowSecurity)"},
	"outbox":                {why: "the change queue, read across tenants; the feed filters per app (§3, §8)", refersToTenant: true},
	"outbox_horizon":        {why: "one row for the change feed"},
	"plan":                  {why: "installation-wide, guarded by the API (§3)"},
	"service_instance":      {why: "installation-wide, guarded by the API (§3)"},
	"schema_compat":         {why: "migration bookkeeping: which migrations older builds cannot work beside"},
	"schema_migrations":     {why: "migration bookkeeping"},
	"user_identity":         {why: "a person's linked sign-in identities, across organisations; the person's own by row-level security (TestSharedTableRowSecurity)"},
	"webhook_endpoint":      {why: "operator-only row-level security of its own (TestSharedTableRowSecurity)"},
}

// securityDefiner are the functions that run with their owner's rights, and so past row-level security; each must
// check the scope itself and be tested below.
var securityDefiner = []string{"matura_audit_purge", "matura_audit_purge_installation"}

// coverageGaps compares the catalogue with the lists above.
func coverageGaps(ctx context.Context, db *pgxpool.Pool) ([]string, error) {
	type relation struct {
		name, kind      string
		rls, forced     bool
		policies        int
		columns, refers []string // refers: tables its foreign keys point at
		invoker         bool     // a view that is security_invoker
	}
	rows, err := db.Query(ctx, `SELECT c.relname::text, c.relkind::text, c.relrowsecurity, c.relforcerowsecurity,
			(SELECT count(*) FROM pg_policy p WHERE p.polrelid = c.oid),
			ARRAY(SELECT a.attname::text FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped),
			ARRAY(SELECT f.relname::text FROM pg_constraint k JOIN pg_class f ON f.oid = k.confrelid
				WHERE k.conrelid = c.oid AND k.contype = 'f'),
			coalesce('security_invoker=true' = ANY (c.reloptions), false)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast') AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
			AND NOT c.relispartition
		ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	relations, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (relation, error) {
		var x relation
		return x, r.Scan(&x.name, &x.kind, &x.rls, &x.forced, &x.policies, &x.columns, &x.refers, &x.invoker)
	})
	if err != nil {
		return nil, err
	}
	listed := map[string]tenantTable{}
	for _, t := range tenantTables {
		listed[t.name] = t
	}
	var gaps []string
	add := func(format string, a ...any) { gaps = append(gaps, fmt.Sprintf(format, a...)) }
	found := map[string]bool{}
	for _, r := range relations {
		found[r.name] = true
		if r.kind != "r" && r.kind != "p" {
			t, owned := listed[r.name]
			_, isShared := sharedTables[r.name]
			if r.kind != "v" || !r.invoker || !(owned && t.view || isShared) {
				add("%s: a view or foreign table reads past row-level security unless built not to; cover it here", r.name)
			}
			continue
		}
		ofTenant := slices.Contains(r.columns, "tenant_id") || slices.ContainsFunc(r.refers, func(f string) bool {
			_, ok := listed[f]
			return ok
		})
		t, owned := listed[r.name]
		shared, isShared := sharedTables[r.name]
		switch {
		case owned && isShared:
			add("%s: listed both as tenant-owned and as shared", r.name)
		case owned:
			if !r.rls || !r.forced {
				add("%s: row-level security is not enabled and forced", r.name)
			}
			if r.policies == 0 {
				add("%s: no row-level security policy", r.name)
			}
			if !slices.Contains(r.columns, t.column) {
				add("%s: no column %s", r.name, t.column)
			}
		case isShared:
			if ofTenant && !shared.refersToTenant {
				add("%s: listed as shared but refers to a tenant", r.name)
			}
		case ofTenant:
			add("%s: a tenant-owned table without isolation coverage: add it to tenantTables", r.name)
		default:
			add("%s: a new table: add it to tenantTables, or to sharedTables with the reason", r.name)
		}
	}
	for name := range listed {
		if !found[name] {
			add("%s: listed but not in the database", name)
		}
	}
	for name := range sharedTables {
		if !found[name] {
			add("%s: listed but not in the database", name)
		}
	}
	rows, err = db.Query(ctx, `SELECT p.proname::text FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE p.prosecdef AND n.nspname NOT IN ('pg_catalog', 'information_schema') ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	definers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, f := range definers {
		if !slices.Contains(securityDefiner, f) {
			add("function %s: SECURITY DEFINER without isolation coverage", f)
		}
	}
	slices.Sort(gaps)
	return gaps, nil
}

var errRollback = errors.New("roll back")

func isForeignKey(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23503"
}

func isolationDB(t *testing.T) (runtime, su *pgxpool.Pool) {
	t.Helper()
	urls := testdb.NewURLs(t, true)
	runtime, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Close)
	su, err = pgxpool.New(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(su.Close)
	return runtime, su
}

func TestCrossTenantIsolation(t *testing.T) {
	db, su := isolationDB(t)
	gaps, err := coverageGaps(ctx, su)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range gaps {
		t.Error(g)
	}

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
	a, b := ids.New(), ids.New()
	person := map[uuid.UUID]uuid.UUID{a: ids.New(), b: ids.New()}
	for _, u := range person {
		exec(`INSERT INTO app_user (id, kind, status, version) VALUES ($1, 'human', 'active', 1)`, u)
	}
	for _, table := range tenantTables {
		if table.view {
			continue // shows rows seeded for its table
		}
		for _, tid := range []uuid.UUID{a, b} {
			exec(strings.NewReplacer("{t}", tid.String(), "{u}", person[tid].String(), "{app}", app.String()).Replace(table.seed))
		}
	}

	// as runs one statement as the runtime role in a scope, committing what it manages to do.
	as := func(tenant, user uuid.UUID, scope string, fn func(pgx.Tx) error) error {
		return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			set := func(id uuid.UUID) string {
				if id == uuid.Nil {
					return ""
				}
				return id.String()
			}
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true), set_config('matura.user_id', $2, true),
				set_config('matura.scope', $3, true)`, set(tenant), set(user), scope); err != nil {
				return err
			}
			return fn(tx)
		})
	}
	count := func(tenant, user uuid.UUID, scope, sql string, args ...any) (n int) {
		t.Helper()
		if err := as(tenant, user, scope, func(tx pgx.Tx) error { return tx.QueryRow(ctx, sql, args...).Scan(&n) }); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
		return n
	}
	denied := func(err error, reason string) bool {
		var pg *pgconn.PgError
		return errors.As(err, &pg) && pg.Code == "42501" && strings.Contains(pg.Message, reason)
	}

	for _, table := range tenantTables {
		t.Run(table.name, func(t *testing.T) {
			name, col := pgx.Identifier{table.name}.Sanitize(), pgx.Identifier{table.column}.Sanitize()
			of := `SELECT count(*) FROM ` + name + ` WHERE ` + col + ` = $1`
			// everything but the installation's own audit chain, which every scope appends to
			all := `SELECT count(*) FROM ` + name + ` WHERE ` + col + ` IS DISTINCT FROM '00000000-0000-0000-0000-000000000000'`
			contents := func(tid uuid.UUID) (s string) {
				t.Helper()
				if err := su.QueryRow(ctx, `SELECT coalesce(string_agg(x::text, ';' ORDER BY x::text), '') FROM `+name+
					` x WHERE `+col+` = $1`, tid).Scan(&s); err != nil {
					t.Fatal(err)
				}
				return s
			}
			wasA, wasB := contents(a), contents(b)
			if wasA == "" || wasB == "" {
				t.Fatal("the seed put no row of each tenant in the table, so nothing is tested")
			}

			// the rows are there to be seen by those who may
			own := count(a, person[a], "tenant", of, a)
			if table.operatorOnly && own != 0 || !table.operatorOnly && own == 0 {
				t.Errorf("the tenant's own scope sees %d rows", own)
			}
			if n := count(uuid.Nil, uuid.Nil, "operator", of, a); n == 0 {
				t.Error("operator scope does not see the row")
			}

			// reads
			if n := count(b, person[b], "tenant", of, a); n != 0 {
				t.Errorf("another tenant sees %d rows", n)
			}
			if n, mine := count(b, person[b], "tenant", all), count(b, person[b], "tenant", of, b); n != mine {
				t.Errorf("another tenant sees %d rows, %d of them its own", n, mine)
			}
			if n := count(uuid.Nil, uuid.Nil, "tenant", all); n != 0 {
				t.Errorf("a scope without a tenant sees %d rows", n)
			}

			// writes: changing, moving, locking or removing the other tenant's rows reaches none (or the role may not
			// at all). The attacker is a stranger to that tenant or its owner (person[a]) acting elsewhere: belonging
			// to a tenant gives no right to write it from another scope. Whatever is reached is rolled back.
			for _, scope := range []uuid.UUID{b, uuid.Nil} {
				for _, who := range []uuid.UUID{person[scope], person[a]} {
					for _, stmt := range []string{`UPDATE ` + name + ` SET ` + col + ` = ` + col + ` WHERE ` + col + ` = $1`,
						`UPDATE ` + name + ` SET ` + col + ` = '` + b.String() + `' WHERE ` + col + ` = $1`,
						`SELECT 1 FROM ` + name + ` WHERE ` + col + ` = $1 FOR UPDATE`,
						`DELETE FROM ` + name + ` WHERE ` + col + ` = $1`} {
						var n int64
						err := as(scope, who, "tenant", func(tx pgx.Tx) error {
							tag, err := tx.Exec(ctx, stmt, a)
							if err != nil {
								return err
							}
							n = tag.RowsAffected()
							return errRollback
						})
						if n != 0 || !errors.Is(err, errRollback) && !denied(err, "permission denied") {
							t.Errorf("scope %s, user %s: %s reached %d rows (%v)", scope, who, stmt, n, err)
						}
					}
				}
			}
			// without a WHERE clause: whatever it does to the attacker's own rows is rolled back, and it may not
			// touch the other tenant's
			// The new value is a constant: reading a column would apply the read policy too.
			for _, attempt := range []struct {
				who  uuid.UUID
				stmt string
			}{
				{person[b], `UPDATE ` + name + ` SET ` + col + ` = '` + b.String() + `'`}, {person[b], `DELETE FROM ` + name},
				{person[a], `UPDATE ` + name + ` SET ` + col + ` = '` + b.String() + `'`}, {person[a], `DELETE FROM ` + name},
			} {
				stmt := attempt.stmt
				var n int64
				err := as(b, attempt.who, "tenant", func(tx pgx.Tx) error {
					tag, err := tx.Exec(ctx, stmt)
					if err != nil {
						return err
					}
					n = tag.RowsAffected()
					return errRollback
				})
				switch {
				case errors.Is(err, errRollback):
					if mine := int64(count(b, person[b], "tenant", of, b)); n > mine {
						t.Errorf("%s reached %d rows, %d of them the attacker's own", stmt, n, mine)
					}
				// audit events are not the role's to change; a tenant's own row is still referred to
				case !denied(err, "permission denied") && !isForeignKey(err):
					t.Errorf("%s: %v", stmt, err)
				}
			}
			// moving its own row into the other tenant
			var moved int64
			err := as(b, person[b], "tenant", func(tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, `UPDATE `+name+` SET `+col+` = $1 WHERE `+col+` = $2`, a, b)
				moved = tag.RowsAffected()
				return err
			})
			if moved != 0 || err != nil && !denied(err, "permission denied") && !denied(err, "row-level security") {
				t.Errorf("moving a row into another tenant: %d rows (%v)", moved, err)
			}
			// adding a row for the other tenant: a copy of one it has, which only row-level security can refuse first
			var columns, row string
			if err := su.QueryRow(ctx, `SELECT string_agg(quote_ident(attname), ', ' ORDER BY attnum) FROM pg_attribute
				WHERE attrelid = $1::regclass AND attnum > 0 AND NOT attisdropped AND attgenerated = ''`, name).
				Scan(&columns); err != nil {
				t.Fatal(err)
			}
			if err := su.QueryRow(ctx, `SELECT to_jsonb(x)::text FROM `+name+` x WHERE `+col+` = $1 LIMIT 1`, a).
				Scan(&row); err != nil {
				t.Fatal(err)
			}
			insert := `INSERT INTO ` + name + ` (` + columns + `) OVERRIDING SYSTEM VALUE SELECT ` + columns +
				` FROM jsonb_populate_record(NULL::` + name + `, $1::jsonb)`
			if table.anyoneInserts {
				// the copy takes a new key, and is removed again
				insert = `INSERT INTO ` + name + ` (tenant_id, to_address, subject, body_text)
					SELECT tenant_id, to_address, subject, body_text FROM jsonb_populate_record(NULL::` + name + `, $1::jsonb)`
			}
			for _, scope := range []uuid.UUID{b, uuid.Nil} {
				err := as(scope, person[scope], "tenant", func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, insert, row); err != nil {
						return err
					}
					return errRollback
				})
				switch {
				case table.anyoneInserts && !errors.Is(err, errRollback):
					t.Errorf("scope %s could not queue: %v (anyoneInserts is out of date)", scope, err)
				case !table.anyoneInserts && !denied(err, "row-level security"):
					t.Errorf("scope %s adding a row for another tenant: %v", scope, err)
				}
			}

			if got := contents(a); got != wasA {
				t.Errorf("the tenant's rows changed:\n%s\n%s", wasA, got)
			}
			if got := contents(b); got != wasB {
				t.Errorf("the attacker's rows changed:\n%s\n%s", wasB, got)
			}
		})
	}

	t.Run("matura_audit_purge", func(t *testing.T) {
		for _, scope := range []uuid.UUID{b, uuid.Nil} {
			err := as(scope, person[scope], "tenant", func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `SELECT * FROM matura_audit_purge($1)`, a)
				return err
			})
			if !denied(err, "transaction's tenant") {
				t.Errorf("scope %s purging another tenant's audit log: %v", scope, err)
			}
		}
	})
	// the installation chain's: operator scope only, and it never reaches a tenant's events, however short the
	// retention it is asked for
	t.Run("matura_audit_purge_installation", func(t *testing.T) {
		for _, scope := range []uuid.UUID{a, b, uuid.Nil} {
			err := as(scope, person[scope], "tenant", func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `SELECT * FROM matura_audit_purge_installation(400, 100)`)
				return err
			})
			if !denied(err, "operator scope only") {
				t.Errorf("scope %s purging the installation's audit log: %v", scope, err)
			}
		}
		var events int
		if err := su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE tenant_id IS NOT NULL`).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if _, err := su.Exec(ctx, `UPDATE audit_event SET time = time - interval '3000 days'`); err != nil {
			t.Fatal(err)
		}
		var purged int64
		if err := as(uuid.Nil, uuid.Nil, "operator", func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT purged FROM matura_audit_purge_installation(400, 100)`).Scan(&purged)
		}); err != nil {
			t.Fatal(err)
		}
		var after int
		if err := su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE tenant_id IS NOT NULL`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if purged != 0 || after != events {
			t.Errorf("purging the installation's log deleted %d events, tenants' %d of %d", purged, events-after, events)
		}
	})
}

// TestIsolationCoverageIsRequired: the check above does fail on a table, view or function it does not cover, and on
// a covered table whose protection is gone.
func TestIsolationCoverageIsRequired(t *testing.T) {
	_, su := isolationDB(t)
	for _, stmt := range []string{
		`CREATE TABLE new_with_tenant (tenant_id uuid NOT NULL)`,
		`CREATE TABLE new_child (workspace_tenant uuid, workspace uuid, FOREIGN KEY (workspace_tenant, workspace)
			REFERENCES workspace (tenant_id, id))`,
		`CREATE TABLE new_plain (id int)`,
		`CREATE VIEW new_view AS SELECT * FROM workspace`,
		`ALTER VIEW placement SET (security_invoker = false)`,
		`CREATE SCHEMA side; CREATE TABLE side.new_elsewhere (tenant_id uuid)`,
		`CREATE FUNCTION new_definer() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'`,
		`ALTER TABLE usage_event NO FORCE ROW LEVEL SECURITY`,
		`ALTER TABLE usage_counter DISABLE ROW LEVEL SECURITY`,
		`DROP POLICY tenant_isolation ON billing_customer`,
		`ALTER TABLE plan ADD COLUMN tenant_id uuid`,
	} {
		if _, err := su.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	gaps, err := coverageGaps(ctx, su)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, g := range gaps {
		got = append(got, g[:strings.Index(g, ":")])
	}
	want := []string{"billing_customer", "function new_definer", "new_child", "new_elsewhere", "new_plain", "new_view",
		"new_with_tenant", "placement", "plan", "usage_counter", "usage_event"}
	if !slices.Equal(got, want) {
		t.Fatalf("reported %v, want %v\n%s", got, want, strings.Join(gaps, "\n"))
	}
}
