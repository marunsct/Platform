// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/conformance/evidence"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

func kitDetails(t *testing.T, slug, registered string, ago time.Duration, fail bool) (json.RawMessage, bool) {
	t.Helper()
	status, d := "pass", evidence.Details{App: slug, ManifestHash: "sha256:" + strings.Repeat("1", 64), RegisteredHash: registered,
		KitVersion: evidence.LevelKitVersion, Build: "build-7", Time: time.Now().Add(-ago).UTC().Truncate(time.Second)}
	d.Checks = []evidence.Check{{ID: "isolation/notebook/create", Status: "pass"}, {ID: "isolation/notebook/list-other", Status: status},
		{ID: "isolation/notebook/read-other", Status: "pass"}}
	d.Passed = 3
	if fail {
		d.Checks[1].Status, d.Passed, d.Failed = "fail", 2, 1
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return raw, !fail
}

// The level is read from the evidence in the installation's log: the latest kit run for the app's manifest as it is
// now counts, a newer failing run lowers it, a changed manifest lowers it, and an organisation is shown no build.
func TestIsolationLevelFromEvidence(t *testing.T) {
	st, _ := setup(t)
	op := store.Scope{Operator: true}
	if _, _, err := st.ApplyApp(ctx, op, dataApp("notes")); err != nil {
		t.Fatal(err)
	}
	level := func() store.IsolationLevel {
		t.Helper()
		iso, err := st.AppIsolation(ctx, op, "notes")
		if err != nil || iso.Level == nil {
			t.Fatalf("%v %+v", err, iso)
		}
		return *iso.Level
	}
	if l := level(); l.Level != store.LevelDoorOnly || l.Probes.Status != store.MarkNone {
		t.Fatalf("no evidence: %+v", l)
	}
	app, _ := st.GetApp(ctx, "notes")
	hash := store.ManifestHash(app.Manifest)
	record := func(details json.RawMessage, passed bool) {
		t.Helper()
		var d evidence.Details
		_ = json.Unmarshal(details, &d)
		if _, err := st.RecordKitEvidence(ctx, op, d, passed, details, `operator token "ci"`); err != nil {
			t.Fatal(err)
		}
	}
	d, ok := kitDetails(t, "notes", hash, time.Hour, false)
	record(d, ok)
	l := level()
	if l.Level != store.LevelProbes || !l.Probes.Held || l.Probes.Kinds != 1 || l.Probes.Build != "build-7" ||
		l.ManifestHash != hash || l.Probes.RecordedBy != `operator token "ci"` {
		t.Fatalf("a passing run for this manifest: %+v", l)
	}
	// review H1: Matura checks what it can when it records a run. A run for an app that is not there, for another
	// manifest than the one held, without the registered hash, or made long before it is posted is refused.
	for name, c := range map[string]struct {
		slug, hash string
		ago        time.Duration
	}{"another app": {"other-app", hash, time.Hour}, "another manifest": {"notes", "sha256:" + strings.Repeat("2", 64), time.Hour},
		"no registered hash": {"notes", "", time.Hour}, "an old run posted now": {"notes", hash, 7 * time.Hour}} {
		d, ok := kitDetails(t, c.slug, c.hash, c.ago, false)
		var det evidence.Details
		_ = json.Unmarshal(d, &det)
		if _, err := st.RecordKitEvidence(ctx, op, det, ok, d, "x"); err == nil {
			t.Errorf("%s: recorded", name)
		}
	}
	if l := level(); l.Level != store.LevelProbes {
		t.Fatalf("a refused record changed the level: %+v", l)
	}
	// a newer run that saw one organisation reach another's records governs, and caps the level (review M1)
	d, ok = kitDetails(t, "notes", hash, time.Minute, true)
	record(d, ok)
	if l := level(); l.Level != store.LevelDoorOnly || l.Probes.Status != store.MarkLeak || !strings.Contains(l.Short, "a test found a problem") {
		t.Fatalf("a failing run after a passing one: %+v", l)
	}
	d, ok = kitDetails(t, "notes", hash, time.Second, false)
	record(d, ok)
	if l := level(); l.Level != store.LevelProbes {
		t.Fatalf("a passing run after the failing one: %+v", l)
	}
	// the organisation's view holds no build and no hash
	tid := tenant(t, st, user(t, st, "o@example.test"), "acme").ID
	pub, err := st.PublicLevels(ctx, tid, []string{"notes", "no-such-app"})
	if err != nil || len(pub) != 1 || pub["notes"].Level != store.LevelProbes || !pub["notes"].Probes {
		t.Fatalf("%v %+v", err, pub)
	}
	raw, _ := json.Marshal(pub["notes"])
	if strings.Contains(string(raw), "build-7") || strings.Contains(string(raw), "sha256") || strings.Contains(string(raw), "operator token") {
		t.Fatalf("the organisation is shown the operator's detail: %s", raw)
	}
	// a changed manifest makes the evidence name another version
	changed := dataApp("notes")
	changed.Name = "Notes, renamed"
	if _, _, err := st.ApplyApp(ctx, op, changed); err != nil {
		t.Fatal(err)
	}
	if l := level(); l.Level != store.LevelDoorOnly || l.Probes.Status != store.MarkOtherVersion {
		t.Fatalf("a changed manifest: %+v", l)
	}
	// a record from before Matura checked what it records says so, and counts for nothing
	app, _ = st.GetApp(ctx, "notes")
	d, ok = kitDetails(t, "notes", store.ManifestHash(app.Manifest), time.Minute, false)
	if _, err := st.RecordEvidence(ctx, op, evidence.Kind, ok, d); err != nil {
		t.Fatal(err)
	}
	if l := level(); l.Level != store.LevelDoorOnly || l.Probes.Status != store.MarkUnchecked {
		t.Fatalf("an unchecked record: %+v", l)
	}
}

// kitQuery keeps the query that reads the kit's evidence, as the store sent it.
type kitQuery struct {
	sql  string
	args []any
}

func (q *kitQuery) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, "FROM audit_event") && strings.Contains(d.SQL, "evidence.app-conformance") {
		q.sql, q.args = d.SQL, slices.Clone(d.Args)
	}
	return ctx
}

func (q *kitQuery) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The kit's evidence is found by its own index (migration 0107), under row-level security as maturad runs it, however
// long the installation's log is.
func TestKitEvidenceUsesItsIndex(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	cfg, err := pgxpool.ParseConfig(urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	rec := &kitQuery{}
	cfg.ConnConfig.Tracer = rec
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	op := store.Scope{Operator: true}
	if _, _, err := st.ApplyApp(ctx, op, dataApp("notes")); err != nil {
		t.Fatal(err)
	}
	app, _ := st.GetApp(ctx, "notes")
	raw, ok := kitDetails(t, "notes", store.ManifestHash(app.Manifest), time.Minute, false)
	var d evidence.Details
	_ = json.Unmarshal(raw, &d)
	if _, err := st.RecordKitEvidence(ctx, op, d, ok, raw, "ci"); err != nil {
		t.Fatal(err)
	}
	superuser(t, urls.Super,
		`INSERT INTO audit_event (tenant_id, seq, time, actor_kind, action, prev_hash, hash)
		 SELECT NULL, 100000 + n, now(), 'system', 'user.updated', '\x00', '\x00' FROM generate_series(1, 10000) n`,
		`ANALYZE audit_event`)
	iso, err := st.AppIsolation(ctx, op, "notes")
	if err != nil || iso.Level == nil || iso.Level.Probes.At == nil {
		t.Fatalf("%v %+v", err, iso)
	}
	if rec.sql == "" {
		t.Fatal("the query was not seen")
	}
	var plan []string
	if err := st.InTx(ctx, op, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "EXPLAIN (COSTS OFF) "+rec.sql, append([]any{pgx.QueryExecModeSimpleProtocol}, rec.args...)...)
		if err != nil {
			return err
		}
		plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if text := strings.Join(plan, "\n"); !strings.Contains(text, "audit_event_evidence") {
		t.Errorf("the kit's evidence is not read by its index:\n%s", text)
	}
}
