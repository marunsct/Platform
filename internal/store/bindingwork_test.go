// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// planNode is the part of EXPLAIN's output that says how many rows of a table a step looked at.
type planNode struct {
	Relation string     `json:"Relation Name"`
	Rows     float64    `json:"Actual Rows"`
	Removed  float64    `json:"Rows Removed by Filter"`
	Loops    float64    `json:"Actual Loops"`
	Plans    []planNode `json:"Plans"`
}

func (n planNode) read(table string) (rows float64) {
	if n.Relation == table {
		rows = (n.Rows + n.Removed) * n.Loops
	}
	for _, p := range n.Plans {
		rows += p.read(table)
	}
	return rows
}

// TestTheProvisionersQuestionsReadFewBindings: with thousands of bindings that need nothing, and hundreds of deleted
// organisations whose app has not confirmed, neither ReconcileBindings nor the search for the next storage to make or
// to drop reads them all (migration 0111).
func TestTheProvisionersQuestionsReadFewBindings(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, _, log := logged(t, urls.Runtime)
	st.SetReadyGrace(time.Hour)
	if _, _, err := st.ApplyApp(ctx, operator, devflow); err != nil {
		t.Fatal(err)
	}
	superuser(t, urls.Super,
		`SET session_replication_role = replica`, // no triggers and no foreign keys
		`INSERT INTO tenant (id, slug, name, kind, status, version)
			SELECT md5('t' || n)::uuid, 't' || n, 't', 'company', CASE WHEN n <= 500 THEN 'deleting' ELSE 'active' END, 1
			FROM generate_series(1, 5500) n`,
		`INSERT INTO binding (id, tenant_id, app_id, main_app_id, service, kind, mode, manager, state, version,
				next_attempt_at, data_delete_by)
			SELECT md5('b' || n || s)::uuid, md5('t' || n)::uuid, a.id, CASE WHEN s = 'main' THEN a.id END, s, 'postgres',
				'schema', 'platform', CASE WHEN n <= 500 THEN 'retiring' ELSE 'ready' END, 1, now() - interval '1 day',
				CASE WHEN n <= 500 THEN 'app' END
			FROM generate_series(1, 5500) n, unnest(ARRAY['main', 'other']) s, app a WHERE a.slug = 'devflow'`,
		`VACUUM ANALYZE`)
	for _, c := range []struct {
		name string
		most float64
		run  func() error
	}{
		// the deleting organisations' bindings are looked at, the others are not
		{"reconciling", 2500, func() error { _, err := st.ReconcileBindings(ctx); return err }},
		{"the next storage to make or to drop", 10, func() error {
			if _, err := st.NextPlacementJob(ctx); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("a job where none is due: %v", err)
			}
			return nil
		}},
	} {
		log.mu.Lock()
		log.list = nil
		log.mu.Unlock()
		if err := c.run(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		log.mu.Lock()
		list := log.list
		log.list = nil
		log.mu.Unlock()
		var read float64
		asked := 0
		for _, q := range list {
			if !strings.Contains(q.SQL, "binding") {
				continue
			}
			asked++
			for i, a := range q.Args { // the simple protocol does not write a list of ids by itself
				if ids, ok := a.([]uuid.UUID); ok && len(ids) == 0 {
					q.Args[i] = "{}"
				}
			}
			if err := st.InTx(ctx, store.Scope{Operator: true}, func(tx pgx.Tx) error {
				var raw []byte
				if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, FORMAT JSON) "+q.SQL,
					append([]any{pgx.QueryExecModeSimpleProtocol}, q.Args...)...).Scan(&raw); err != nil {
					return err
				}
				var plans []struct{ Plan planNode }
				if err := json.Unmarshal(raw, &plans); err != nil {
					return err
				}
				n := plans[0].Plan.read("binding")
				if n > c.most {
					t.Logf("%.0f bindings read by\n%s\n%s", n, q.SQL, raw)
				}
				read += n
				return nil
			}); err != nil {
				t.Fatalf("%v\n%s", err, q.SQL)
			}
		}
		if asked == 0 {
			t.Fatalf("%s: no statement about bindings", c.name)
		}
		if read > c.most {
			t.Errorf("%s read %.0f of 11000 bindings, want at most %.0f", c.name, read, c.most)
		}
	}
}

// TestTheMarkForReconciling: an app that changed, or an organisation that begins to be deleted, changes the mark, and
// nothing else has to.
func TestTheMarkForReconciling(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, _, _ := logged(t, urls.Runtime)
	mark := func() string {
		t.Helper()
		m, err := st.BindingWorkMark(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	last := mark()
	changed := func(what string) {
		t.Helper()
		m := mark()
		if m == last {
			t.Fatalf("the mark did not change: %s", what)
		}
		last = m
	}
	if _, _, err := st.ApplyApp(ctx, operator, devflow); err != nil {
		t.Fatal(err)
	}
	changed("an app was registered")
	acme := tenant(t, st, user(t, st, "a@acme.test"), "acme")
	if m := mark(); m != last {
		t.Fatal("a new organisation changed the mark")
	}
	if _, err := st.ChangeTenantStatus(ctx, operator, acme.ID, store.TenantAction{Do: "delete",
		Grace: time.Nanosecond}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PurgeDueTenants(ctx); err != nil {
		t.Fatal(err)
	}
	changed("an organisation is being deleted")
}

// TestTheAgeOfASuspensionNotApplied: Backlog says how long an organisation's own login has not been what its status
// asks for, also while the change fails and waits for its next attempt; shared logins are not the organisation's.
func TestTheAgeOfASuspensionNotApplied(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, _, _ := logged(t, urls.Runtime)
	if _, _, err := st.ApplyApp(ctx, operator, devflow); err != nil {
		t.Fatal(err)
	}
	acme := tenant(t, st, user(t, st, "a@acme.test"), "acme")
	superuser(t, urls.Super, `INSERT INTO service_instance (id, kind, name, host, admin_user, admin_secret, status, version)
			VALUES (md5('i')::uuid, 'postgres', 'i', 'nowhere.invalid', 'x', '\x01', 'active', 1)`,
		`INSERT INTO binding (id, tenant_id, app_id, service, mode, manager, state, version, role_name, instance_id)
			SELECT md5(m)::uuid, '`+acme.ID.String()+`', a.id, m, m, 'platform', 'ready', 1, 'r-' || m, md5('i')::uuid
			FROM unnest(ARRAY['schema', 'shared']) m, app a WHERE a.slug = 'devflow'`)
	age := func() float64 {
		t.Helper()
		b, err := st.Backlog(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return b.OldestRoleChangeAge
	}
	if a := age(); a != 0 {
		t.Fatalf("with nothing to change: %v", a)
	}
	if _, err := st.ChangeTenantStatus(ctx, operator, acme.ID, store.TenantAction{Do: "suspend",
		Reason: "unpaid"}); err != nil {
		t.Fatal(err)
	}
	superuser(t, urls.Super, `SET session_replication_role = replica`,
		`UPDATE tenant SET updated_at = now() - interval '10 minutes'`,
		`UPDATE binding SET updated_at = now() - interval '1 day'`)
	j, err := st.NextRoleJob(ctx)
	if err != nil || !j.Disabled {
		t.Fatalf("the job: %+v %v", j, err)
	}
	if err := st.RoleFailed(ctx, j, errors.New("the server is down")); err != nil {
		t.Fatal(err)
	}
	if a := age(); a < 599 || a > 700 {
		t.Fatalf("a suspension not applied for ten minutes: %v", a)
	}
	if err := st.RoleApplied(ctx, j); err != nil {
		t.Fatal(err)
	}
	if a := age(); a != 0 {
		t.Fatalf("once applied: %v", a)
	}
}
