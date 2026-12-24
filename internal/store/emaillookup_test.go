// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"os"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestErasureFindsMailByAddress: an erasure deletes the mail to a person's address, whatever its case, by an index
// (migration 0115), as the runtime role under row-level security.
func TestErasureFindsMailByAddress(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, _, log := logged(t, urls.Runtime)
	person := ids.New()
	if _, err := st.UpsertUser(ctx, store.UserProfile{ID: person, Email: "User20@Acme.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	superuser(t, urls.Super,
		`INSERT INTO email_outbox (to_address, subject, body_text, state)
			SELECT 'uSER' || n || '@acme.test', 's', '', 'sent' FROM generate_series(1, 30000) n`,
		`VACUUM ANALYZE email_outbox`)
	if err := st.DeleteUser(ctx, store.Scope{Operator: true}, person); err != nil {
		t.Fatal(err)
	}
	plan := planOf(t, st, store.Scope{Operator: true}, log.containing(t, "DELETE FROM email_outbox"))
	if !strings.Contains(plan, "email_outbox_to_lower") {
		t.Errorf("an erasure looks through the mail:\n%s", plan)
	}
	var left, others int
	if err := connect(t, urls.Super).QueryRow(ctx, `SELECT count(*) FILTER (WHERE lower(to_address) = 'user20@acme.test'),
		count(*) FROM email_outbox`).Scan(&left, &others); err != nil || left != 0 || others != 29999 {
		t.Errorf("%d messages to the erased address, %d in all, %v", left, others, err)
	}
}

// TestMailAddressInLowerCase: migration 0115 fills the column for the mail there is, and the database keeps it for
// statements that do not name it, as those of an older maturad. Its statements may have been run before.
func TestMailAddressInLowerCase(t *testing.T) {
	for _, beforehand := range []bool{false, true} {
		urls := testdb.NewURLs(t, false)
		const runtimeRole = "matura_test_app"
		owner := connect(t, urls.Owner)
		if err := store.MigrateBefore(ctx, owner, runtimeRole, "0115"); err != nil {
			t.Fatal(err)
		}
		older := connect(t, urls.Runtime) // stays connected through the upgrade
		insert := func(to string) {
			t.Helper()
			if _, err := older.Exec(ctx, `INSERT INTO email_outbox (to_address, subject, body_text) VALUES ($1, 's', '')`,
				to); err != nil {
				t.Fatal(err)
			}
		}
		insert("Old@Acme.test")
		if beforehand {
			for _, file := range []string{"0115_email_lookup.sql", "0115_email_lookup_fill.sql", "0115_email_lookup_index.sql"} {
				sql, err := os.ReadFile("migrations/" + file)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := owner.Exec(ctx, string(sql)); err != nil {
					t.Fatalf("%s: %v", file, err)
				}
			}
		}
		if err := store.Migrate(ctx, owner, runtimeRole); err != nil {
			t.Fatal(err)
		}
		insert("New@Acme.test")
		var n int
		if err := connect(t, urls.Super).QueryRow(ctx, `SELECT count(*) FROM email_outbox
			WHERE to_lower IN ('old@acme.test', 'new@acme.test')`).Scan(&n); err != nil || n != 2 {
			t.Errorf("run before %v: %d of 2 addresses in lower case, %v", beforehand, n, err)
		}
	}
}
