// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// planOf is how Postgres would run a statement the store ran, in the scope it ran in.
func planOf(t *testing.T, st *store.Store, sc store.Scope, q pgx.TraceQueryStartData) string {
	t.Helper()
	var plan []string
	if err := st.InTx(ctx, sc, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "EXPLAIN (COSTS OFF) "+q.SQL, append([]any{pgx.QueryExecModeSimpleProtocol}, q.Args...)...)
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

// TestInvitationLookupsUseTheirIndexes: invitations are found by address, and by who accepted them, in every
// organisation without reading the table (migration 0114), as the runtime role under row-level security.
func TestInvitationLookupsUseTheirIndexes(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, _, log := logged(t, urls.Runtime)
	owner := user(t, st, "a@acme.test")
	acme := tenant(t, st, owner, "acme")
	person := ids.New()
	if _, err := st.UpsertUser(ctx, store.UserProfile{ID: person, Email: "User20@Acme.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	superuser(t, urls.Super,
		`SET session_replication_role = replica`, // no foreign keys: most of these rows belong to nobody
		`INSERT INTO invitation (id, tenant_id, email, tenant_role, delivery, token_hash, expires_at, state, version, accepted_by)
			SELECT md5('i' || n)::uuid, CASE WHEN n % 100 = 0 OR n IN (20, 77) THEN '`+acme.ID.String()+`'::uuid ELSE md5('t' || n % 200)::uuid END,
			'uSER' || n || '@acme.test', 'member', 'link', decode(md5('k' || n), 'hex'), now() + interval '1 day',
			CASE WHEN n % 20 = 0 THEN 'pending' ELSE 'accepted' END, 1,
			CASE WHEN n = 77 THEN '`+person.String()+`'::uuid WHEN n % 20 <> 0 THEN md5('u' || n)::uuid END
			FROM generate_series(1, 20000) n`,
		`SET session_replication_role = DEFAULT`,
		`UPDATE invitation SET email = email`, // the triggers did not run for the rows above
		`VACUUM ANALYZE invitation`)
	op := store.Scope{Operator: true}

	if ok, err := st.PendingInvitationFor(ctx, "USER100@acme.TEST"); err != nil || !ok {
		t.Fatalf("a pending invitation: %v %v", ok, err)
	}
	if plan := planOf(t, st, op, log.containing(t, "FROM invitation i")); !strings.Contains(plan, "invitation_email_lower") {
		t.Errorf("a first social sign-in:\n%s", plan)
	}

	out, err := st.ExportUserData(ctx, person)
	if err != nil || len(out.Invitations) != 2 { // the 20th by address, the 77th by who accepted it
		t.Fatalf("the export has %d invitations, %v", len(out.Invitations), err)
	}
	plan := planOf(t, st, op, log.containing(t, "FROM invitation\n"))
	if !strings.Contains(plan, "invitation_email_lower") || !strings.Contains(plan, "invitation_accepted_by") {
		t.Errorf("a person's export:\n%s", plan)
	}

	if err := st.DeleteUser(ctx, op, person); err != nil {
		t.Fatal(err)
	}
	log.mu.Lock()
	var erasing []pgx.TraceQueryStartData
	for _, q := range log.list {
		if strings.Contains(q.SQL, "invitation") && strings.Contains(q.SQL, "lower($1)") {
			erasing = append(erasing, q)
		}
	}
	log.mu.Unlock()
	if len(erasing) != 3 { // taking the open ones, revoking them, replacing the address
		t.Fatalf("%d statements look for the erased address", len(erasing))
	}
	for _, q := range erasing {
		if plan := planOf(t, st, op, q); !strings.Contains(plan, "invitation_email_lower") {
			t.Errorf("an erasure:\n%s", plan)
		}
	}
	var state, email, lower string
	if err := connect(t, urls.Super).QueryRow(ctx, `SELECT state, email, email_lower FROM invitation
		WHERE id = md5('i20')::uuid`).Scan(&state, &email, &lower); err != nil || state != "revoked" ||
		strings.Contains(strings.ToLower(email), "user20") || lower != strings.ToLower(email) {
		t.Errorf("after the erasure: %s %s %s, %v", state, email, lower, err)
	}
}

// TestInvitationAddressInLowerCase: migration 0114 fills the column for the invitations there are, and the database
// keeps it for statements that do not name it, as those of an older maturad. Its statements may have been run before.
func TestInvitationAddressInLowerCase(t *testing.T) {
	for _, beforehand := range []bool{false, true} {
		urls := testdb.NewURLs(t, false)
		const runtimeRole = "matura_test_app"
		owner := connect(t, urls.Owner)
		if err := store.MigrateBefore(ctx, owner, runtimeRole, "0114"); err != nil {
			t.Fatal(err)
		}
		su := connect(t, urls.Super)
		tid := ids.New()
		if _, err := su.Exec(ctx, `INSERT INTO tenant (id, slug, name, kind, status, version)
			VALUES ($1, 'acme', 'Acme', 'company', 'active', 1)`, tid); err != nil {
			t.Fatal(err)
		}
		older := connect(t, urls.Runtime) // stays connected through the upgrade
		run := func(sql string, args ...any) {
			t.Helper()
			if err := pgx.BeginFunc(ctx, older, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, sql, args...)
				return err
			}); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		invite := func(id uuid.UUID, email string) {
			t.Helper()
			run(`INSERT INTO invitation (id, tenant_id, email, tenant_role, delivery, token_hash, expires_at, state, version)
				VALUES ($1, $2, $3, 'member', 'link', $4, now(), 'pending', 1)`, id, tid, email, id[:])
		}
		first, second := ids.New(), ids.New()
		invite(first, "Ann@Acme.TEST")
		if beforehand {
			for _, name := range []string{"0114_invitation_lookup", "0114_invitation_lookup_fill", "0114_invitation_lookup_index"} {
				sql, err := os.ReadFile("migrations/" + name + ".sql")
				if err != nil {
					t.Fatal(err)
				}
				if err := pgx.BeginFunc(ctx, owner, func(tx pgx.Tx) error {
					_, err := tx.Exec(ctx, string(sql))
					return err
				}); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
		}
		if err := store.Migrate(ctx, owner, runtimeRole); err != nil {
			t.Fatal(err)
		}
		lower := func(id uuid.UUID, want string) {
			t.Helper()
			var got *string
			if err := su.QueryRow(ctx, `SELECT email_lower FROM invitation WHERE id = $1`, id).Scan(&got); err != nil || got == nil || *got != want {
				t.Errorf("the address in lower case: %v, %v; want %s", got, err, want)
			}
		}
		lower(first, "ann@acme.test")
		invite(second, "Bo@Acme.TEST")
		lower(second, "bo@acme.test")
		run(`UPDATE invitation SET email = $2, deliver_to = NULL WHERE lower(email) = lower($1)`, "bo@acme.test", "Erased-1")
		lower(second, "erased-1")
		run(`UPDATE invitation SET email_lower = 'other' WHERE id = $1`, first)
		lower(first, "ann@acme.test")
	}
}
