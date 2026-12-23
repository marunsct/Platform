// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TestLargeTable counts a table of a million rows (MATURA_DATAMAP_ROWS to change it), a tenth of them organisation
// A's, with and without an index on the organisation column, and with a statement time-out too short to finish.
func TestLargeTable(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	rows := 1_000_000
	if v, err := strconv.Atoi(os.Getenv("MATURA_DATAMAP_ROWS")); err == nil && v > 0 {
		rows = v
	}
	d := newTestDB(t)
	ctx := context.Background()
	start := time.Now()
	d.exec(t, `CREATE TABLE big (id bigint PRIMARY KEY, org_id uuid NOT NULL, payload text);
CREATE TABLE big_child (id bigint PRIMARY KEY, big_id bigint NOT NULL REFERENCES big(id));
INSERT INTO big SELECT g, CASE WHEN g % 10 = 0 THEN '`+orgA.String()+`'::uuid
	ELSE ('6b1f0e1a-0000-4000-8000-' || lpad((g % 10)::text, 12, '0'))::uuid END, repeat('x', 40)
	FROM generate_series(1, `+strconv.Itoa(rows)+`) g;
INSERT INTO big_child SELECT g, g FROM generate_series(1, `+strconv.Itoa(rows)+`) g;
CREATE INDEX big_child_big ON big_child (big_id);
ANALYZE big; ANALYZE big_child;`)
	t.Logf("%d rows written in %s", rows, time.Since(start).Round(time.Millisecond))
	m := mapOf(t, `{"tables": [{"name": "big", "column": "org_id"},
		{"name": "big_child", "column": "big_id", "parent": "big"}]}`)
	g, _ := Grants(m, PurposeCheck, "ROLE")
	role := d.role(t, "")
	d.grantRole(t, strings.ReplaceAll(g, `"ROLE"`, role))
	c := d.connect(t, role, "pw")

	run := func(label string) Report {
		p := compile(t, c, m, LoginCheck)
		r, err := p.Count(ctx, c, orgA, Options{})
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		for _, tr := range r.Tables {
			if tr.Counted != int64(rows/10) {
				t.Fatalf("%s: %s counted %d", label, tr.Table, tr.Counted)
			}
			t.Logf("%s: %s %d rows in %d ms", label, tr.Table, tr.Counted, tr.MS)
		}
		if strings.Contains(label, "without") != (len(findings(p, FindNoIndex)) > 0) {
			t.Fatalf("%s: no-index findings %s", label, jsonText(p.Findings))
		}
		return r
	}
	without := run("without an index")
	d.exec(t, "CREATE INDEX big_org ON big (org_id); ANALYZE big;")
	with := run("with an index")
	t.Logf("total: %d ms without the index, %d ms with it", without.DurationMS, with.DurationMS)

	// a time-out too short ends the run with the SQLSTATE, and no text of Postgres's
	p := compile(t, c, m, LoginCheck)
	r, err := p.Count(ctx, c, orgA, Options{StatementTimeout: time.Millisecond})
	if err == nil || r.Result != ResultFailed || r.Error == nil || r.Error.SQLState != "57014" ||
		r.Error.Table == "" {
		t.Fatalf("time-out: %v %s", err, jsonText(r))
	}
	if strings.Contains(jsonText(r), "cancel") {
		t.Fatalf("Postgres's message is in the report: %s", jsonText(r))
	}
	// the connection is usable after the failed run
	if _, err := p.Count(ctx, c, orgB, Options{}); err != nil {
		t.Fatal(err)
	}
}

// TestConcurrentRuns runs checks of two organisations from eight connections at once while a writer adds rows of a
// third: every run counts what its snapshot holds and nothing of the others.
func TestConcurrentRuns(t *testing.T) {
	d, m, role := setupAgent(t)
	ctx := context.Background()
	orgC := uuid.New()
	d.exec(t, "INSERT INTO organization VALUES ('"+orgC.String()+"', 'c')")
	stop := make(chan struct{})
	var writer sync.WaitGroup
	writer.Add(1)
	go func() {
		defer writer.Done()
		w, err := pgx.Connect(ctx, d.url("", ""))
		if err != nil {
			t.Error(err)
			return
		}
		defer w.Close(ctx)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := w.Exec(ctx, "INSERT INTO project VALUES (gen_random_uuid(), $1, 'c')", orgC.String()); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := pgx.Connect(ctx, d.url(role, "pw"))
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close(ctx)
			org, want := orgA, wantA
			if i%2 == 1 {
				org, want = orgB, map[string]int64{"project": 3, "workflow": 6, "thread": 12, "checkpoints": 36}
			}
			for range 5 {
				p, err := Compile(ctx, c, m, LoginCheck)
				if err != nil {
					t.Error(err)
					return
				}
				r, err := p.Check(ctx, c, org, Options{})
				if err != nil {
					t.Error(err)
					return
				}
				got := counts(r)
				for table, n := range want {
					if got[table] != n {
						t.Errorf("%s %s: %d, want %d", org, table, got[table], n)
					}
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	writer.Wait()
}

// TestLockTimeout: a writer holding a lock that blocks reading makes the run fail with lock-timeout, quickly, and
// the next run after it finishes.
func TestLockTimeout(t *testing.T) {
	d, m, role := setupAgent(t)
	ctx := context.Background()
	locker, err := pgx.Connect(ctx, d.url("", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(ctx)
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE workflow IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	c := d.connect(t, role, "pw")
	p := compile(t, d.super, m, LoginCheck) // the catalogue does not need the lock
	start := time.Now()
	r, err := p.Count(ctx, c, orgA, Options{LockTimeout: 200 * time.Millisecond})
	if err == nil || r.Error == nil || r.Error.Code != "lock-timeout" || time.Since(start) > 5*time.Second {
		t.Fatalf("%v %s after %s", err, jsonText(r.Error), time.Since(start))
	}
	_ = tx.Rollback(ctx)
	if _, err := p.Count(ctx, c, orgA, Options{}); err != nil {
		t.Fatal(err)
	}
}

// TestGrantsCommentsHoldNoStatement: names read from the catalogue go into comments of the printed grants; a line
// break in one must not start a statement.
func TestGrantsCommentsHoldNoStatement(t *testing.T) {
	d := newTestDB(t)
	d.exec(t, `CREATE TABLE parent (id uuid PRIMARY KEY, org_id uuid NOT NULL, state text);
CREATE TABLE child (id uuid PRIMARY KEY, parent_id uuid NOT NULL REFERENCES parent(id));
ALTER TABLE child ENABLE ROW LEVEL SECURITY;
CREATE POLICY "x
DROP TABLE parent; --" ON child USING (EXISTS (SELECT 1 FROM parent p WHERE p.id = child.parent_id AND p.state = 'a'));`)
	m := mapOf(t, `{"tables": [{"name": "parent", "column": "org_id"},
		{"name": "child", "column": "parent_id", "parent": "parent"}]}`)
	g, err := compile(t, d.super, m, LoginOwner).Grants(PurposeCheck, "r")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(g, "\n") {
		if strings.HasPrefix(l, "DROP") {
			t.Fatalf("a statement from a name:\n%s", g)
		}
	}
	if !strings.Contains(g, "read by the policy x?DROP TABLE parent; -- of public.child") {
		t.Fatalf("%s", g)
	}
}
