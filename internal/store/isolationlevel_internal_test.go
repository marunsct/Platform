// SPDX-License-Identifier: Apache-2.0

package store

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/conformance/evidence"
	"github.com/marunsct/Platform/internal/datamap"
)

var levelNow = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

func levelApp(shared bool) App {
	modes := []string{"shared"}
	if !shared {
		modes = []string{"schema", "database"}
	}
	manager := "app"
	if !shared {
		manager = "platform"
	}
	return App{Slug: "notes", Manifest: Manifest{Slug: "notes", Name: "Notes",
		Services: []Service{{Name: "main", Kind: "postgres", Modes: modes, Manager: manager}}}}
}

// withMap gives the app a data map whose service protects by the database (rls) or by the app's code.
func withMap(a App, protection string, tables ...datamap.Table) App {
	a.Manifest.Data = &datamap.Data{Version: 1, Services: map[string]*datamap.Map{"main": {Protection: protection, Tables: tables}}}
	return a
}

const mapHash = "sha256:map"

func passedAgo(d time.Duration) IsolationService {
	at := levelNow.Add(-d)
	res, h := datamap.ResultPassed, mapHash
	return IsolationService{Service: "main", Protection: datamap.ProtectionRLS, MapHash: mapHash, Current: true,
		Fresh: d <= IsolationFreshness, Latest: &DataRun{Result: &res, FinishedAt: &at, MapHash: &h},
		DatabaseEnforced: d <= IsolationFreshness}
}

// orgTable is a table the service's protection (the database's, for an rls map) covers.
var orgTable = datamap.Table{Name: "public.notes", Column: "org_id"}

func kit(app App, ago time.Duration, mutate func(*kitRun)) *kitRun {
	h := ManifestHash(app.Manifest)
	k := &kitRun{Passed: true, RecordedAt: levelNow.Add(-ago), Matura: &KitRecorded{ManifestHash: h, RecordedBy: `operator token "ci"`},
		Details: evidence.Details{App: app.Slug, ManifestHash: "sha256:" + strings.Repeat("0", 64),
			RegisteredHash: h, KitVersion: evidence.LevelKitVersion, Build: "v1", Time: levelNow.Add(-ago),
			Checks: []evidence.Check{{ID: "isolation/notes/create", Status: "pass"}, {ID: "isolation/notes/list-other", Status: "pass"},
				{ID: "isolation/tags/list-other", Status: "pass"}, {ID: "auth/notes/id-token", Status: "pass"},
				{ID: "isolation/notes/read-other", Status: "pass"}, {ID: "isolation/tags/read-other", Status: "pass"}}, Passed: 6}}
	if mutate != nil {
		mutate(k)
	}
	return k
}

func level(in levelInput) IsolationLevel {
	in.Now = levelNow
	return computeLevel(in)
}

func TestIsolationLevelRule(t *testing.T) {
	shared := levelApp(true)
	conf := shared
	conf.Manifest.Conformance = json.RawMessage(`{"resources":[]}`)
	rls := withMap(shared, datamap.ProtectionRLS, orgTable)
	leak := func(k *kitRun) {
		k.Passed, k.Details.Failed, k.Details.Passed = false, 1, 5
		k.Details.Checks[1].Status = "fail"
	}
	verdictThen := func(failedAgo time.Duration) IsolationService {
		s := passedAgo(failedAgo + time.Hour)
		s.LastVerdict = s.Latest
		at, res, h := levelNow.Add(-failedAgo), datamap.ResultFailed, mapHash
		s.Latest = &DataRun{Result: &res, FinishedAt: &at, MapHash: &h}
		return s
	}
	dbIso := func(s ...IsolationService) AppIsolation { return AppIsolation{Declared: true, Services: s} }
	for _, c := range []struct {
		name       string
		in         levelInput
		want       string
		probes, db bool
		note       string // a text one of the notes holds
	}{
		{name: "nothing declared", in: levelInput{App: shared}, want: LevelNotDeclared},
		{name: "a conformance section and nothing else", in: levelInput{App: conf}, want: LevelDoorOnly},
		{name: "a kit run passes", in: levelInput{App: shared, Kit: kit(shared, time.Hour, nil)}, want: LevelProbes, probes: true},
		{name: "a kit run of 29 days counts", in: levelInput{App: shared, Kit: kit(shared, 29*24*time.Hour, nil)}, want: LevelProbes, probes: true},
		{name: "a kit run of 31 days does not", in: levelInput{App: shared, Kit: kit(shared, 31*24*time.Hour, nil)}, want: LevelDoorOnly, note: "more than 30 days"},
		{name: "a failing kit run does not", in: levelInput{App: shared, Kit: kit(shared, time.Hour, func(k *kitRun) {
			k.Passed, k.Details.Failed, k.Details.Passed = false, 1, 5
			k.Details.Checks[3].Status = "fail"
		})}, want: LevelDoorOnly, note: "failed a check"},
		{name: "a kit run for another manifest, as Matura checked when it recorded it", in: levelInput{App: shared, Kit: kit(shared, time.Hour, func(k *kitRun) {
			k.Matura.ManifestHash = "sha256:" + strings.Repeat("a", 64)
		})}, want: LevelDoorOnly, note: "another version"},
		// review H1: what the poster says does not count, only what Matura checked and wrote when it recorded the run
		{name: "a record without Matura's own check does not count", in: levelInput{App: shared, Kit: kit(shared, time.Hour, func(k *kitRun) {
			k.Matura = nil
		})}, want: LevelDoorOnly, note: "run the kit again"},
		{name: "the poster's time is not the record's time", in: levelInput{App: shared, Kit: kit(shared, 40*24*time.Hour, func(k *kitRun) {
			k.Details.Time = levelNow
		})}, want: LevelDoorOnly, note: "more than 30 days"},
		{name: "the poster's registered hash is not what counts", in: levelInput{App: shared, Kit: kit(shared, time.Hour, func(k *kitRun) {
			k.Matura.ManifestHash, k.Details.RegisteredHash = "sha256:"+strings.Repeat("b", 64), ManifestHash(shared.Manifest)
		})}, want: LevelDoorOnly, note: "another version"},
		// review M1: a probe that saw one organisation reach another's records caps the level, whatever else holds
		{name: "a reported leak", in: levelInput{App: shared, Kit: kit(shared, time.Hour, leak)}, want: LevelDoorOnly, note: "reaching another's records"},
		{name: "a reported leak beside a passing database check", in: levelInput{App: rls, Iso: dbIso(passedAgo(time.Hour)), Kit: kit(rls, time.Hour, leak)},
			want: LevelDoorOnly, db: true, note: "reaching another's records"},
		{name: "a reported leak beside separate storage", in: levelInput{App: levelApp(false), Kit: kit(levelApp(false), time.Hour, leak)},
			want: LevelDoorOnly, note: "reaching another's records"},
		{name: "a reported leak for another manifest does not cap", in: levelInput{App: rls, Iso: dbIso(passedAgo(time.Hour)), Kit: kit(rls, time.Hour, func(k *kitRun) {
			leak(k)
			k.Matura.ManifestHash = "sha256:" + strings.Repeat("c", 64)
		})}, want: LevelDatabase, db: true},
		{name: "a skipped probe", in: levelInput{App: shared, Kit: kit(shared, time.Hour, func(k *kitRun) {
			k.Details.Checks[2].Status, k.Details.Passed, k.Details.Skipped = "skipped", 5, 1
		})}, want: LevelDoorOnly, note: "did not test"},
		{name: "no cross-organisation check at all", in: levelInput{App: shared, Kit: kit(shared, time.Hour, func(k *kitRun) {
			k.Details.Checks = k.Details.Checks[3:4]
			k.Details.Passed = 1
		})}, want: LevelDoorOnly, note: "did not test"},
		{name: "the database check passes", in: levelInput{App: rls, Iso: dbIso(passedAgo(time.Hour))}, want: LevelDatabase, db: true},
		{name: "database and kit", in: levelInput{App: rls, Iso: dbIso(passedAgo(time.Hour)), Kit: kit(rls, time.Hour, nil)}, want: LevelDatabase, probes: true, db: true},
		{name: "the database check is 31 days old, the kit is current", in: levelInput{App: rls, Iso: dbIso(passedAgo(31 * 24 * time.Hour)), Kit: kit(rls, time.Hour, nil)},
			want: LevelProbes, probes: true, note: "more than 30 days"},
		{name: "the database check is old, nothing else", in: levelInput{App: rls, Iso: dbIso(passedAgo(40 * 24 * time.Hour))}, want: LevelDoorOnly},
		{name: "the map says the app protects it", in: levelInput{App: withMap(shared, datamap.ProtectionApp), Iso: dbIso(IsolationService{Service: "main", Protection: datamap.ProtectionApp})},
			want: LevelDoorOnly, note: "app's own code"},
		{name: "the map changed since the check", in: levelInput{App: rls, Iso: dbIso(func() IsolationService {
			s := passedAgo(time.Hour)
			old := "sha256:old"
			s.Latest.MapHash, s.Current, s.DatabaseEnforced = &old, false, false
			return s
		}())},
			want: LevelDoorOnly, note: "changed since"},
		{name: "a check that found something", in: levelInput{App: rls, Iso: dbIso(func() IsolationService {
			s := passedAgo(time.Hour)
			r := datamap.ResultFindings
			s.Latest.Result, s.DatabaseEnforced = &r, false
			return s
		}())}, want: LevelDoorOnly, note: "did not pass"},
		{name: "a database service the map does not cover", in: levelInput{App: func() App {
			a := rls
			a.Manifest.Services = append(slices.Clone(a.Manifest.Services), Service{Name: "reports", Kind: "postgres", Modes: []string{"shared"}, Manager: "app"})
			return a
		}(), Iso: dbIso(passedAgo(time.Hour))}, want: LevelDoorOnly},
		// review H2: a service the map marks rls whose tables all say the app protects them is never Database-enforced
		{name: "an rls service whose every table the app protects", in: levelInput{App: withMap(shared, datamap.ProtectionRLS,
			datamap.Table{Name: "public.notes", Column: "org_id", Protection: datamap.ProtectionApp, Reason: "the app's own checks"}),
			Iso: dbIso(passedAgo(time.Hour))}, want: LevelDoorOnly, note: "protects none"},
		// review L7: a check that could not be made leaves the verdict before it for a day, not longer
		{name: "a failed check after a pass, within a day", in: levelInput{App: rls, Iso: dbIso(verdictThen(2 * time.Hour))}, want: LevelDatabase, db: true},
		{name: "a failed check after a pass, two days on", in: levelInput{App: rls, Iso: dbIso(verdictThen(48 * time.Hour))}, want: LevelDoorOnly, note: "did not pass"},
		{name: "storage Matura makes for each organisation", in: levelInput{App: levelApp(false)}, want: LevelSeparate},
		{name: "an app that can share is not separate for the operator", in: levelInput{App: shared}, want: LevelNotDeclared},
		{name: "an organisation's own schema made by Matura", in: levelInput{App: shared, Org: true,
			Binds: []Binding{{Service: "main", Mode: "schema", Manager: "platform", State: "ready"}}}, want: LevelSeparate},
		{name: "an organisation on the shared database", in: levelInput{App: shared, Org: true,
			Binds: []Binding{{Service: "main", Mode: "shared", Manager: "platform", State: "ready"}}}, want: LevelNotDeclared},
		{name: "a schema the app made itself", in: levelInput{App: shared, Org: true,
			Binds: []Binding{{Service: "main", Mode: "schema", Manager: "app", State: "ready"}}}, want: LevelNotDeclared},
		{name: "a schema that is not ready", in: levelInput{App: shared, Org: true,
			Binds: []Binding{{Service: "main", Mode: "schema", Manager: "platform", State: "requested"}}}, want: LevelNotDeclared},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := level(c.in)
			if got.Level != c.want || got.Label != levelLabels[c.want] {
				t.Fatalf("level %s (%s), want %s", got.Level, got.Label, c.want)
			}
			if got.Probes.Held != c.probes || got.Database.Held != c.db {
				t.Fatalf("probes %v database %v, want %v and %v: %+v %+v", got.Probes.Held, got.Database.Held, c.probes, c.db, got.Probes, got.Database)
			}
			if c.note != "" && !strings.Contains(strings.Join(got.Notes, "\n")+got.Probes.Reason+got.Database.Reason, c.note) {
				t.Fatalf("no note with %q: %v %q %q", c.note, got.Notes, got.Probes.Reason, got.Database.Reason)
			}
			if len(got.NotCovered) == 0 || got.Line == "" || got.Short == "" {
				t.Fatalf("an empty line or an empty list of what is not covered: %+v", got)
			}
			if dated := got.Level == LevelProbes || got.Level == LevelDatabase || got.Probes.Status == MarkLeak; dated != (got.CheckedAt != nil) {
				t.Fatalf("checked_at %v at level %s", got.CheckedAt, got.Level)
			}
		})
	}
}

// TestNotDeclaredWords: an organisation is told whom to ask; the operator's line stays.
func TestNotDeclaredWords(t *testing.T) {
	for org, want := range map[bool]string{
		true:  "This app has not told Matura how it keeps organisations apart. Ask its maker if you need to know.",
		false: "We do not know how this app separates organisations.",
	} {
		if l := level(levelInput{App: levelApp(true), Org: org}); l.Level != LevelNotDeclared || l.Line != want || l.Short != "Not declared" {
			t.Errorf("organisation %v: %+v", org, l)
		}
	}
}

// TestIsolationLevelWords: the words never name more than the evidence shows, carry their date, and list the tables
// the map leaves to the app's code.
func TestIsolationLevelWords(t *testing.T) {
	shared := levelApp(true)
	tbl := datamap.Table{Name: "public.shares", Protection: datamap.ProtectionApp, Reason: "public links"}
	a := withMap(shared, datamap.ProtectionRLS, orgTable, tbl)
	a.Manifest.Data.Outside = []datamap.Outside{{What: "uploaded files", Who: "app"}}
	got := level(levelInput{App: a, Iso: AppIsolation{Declared: true, Services: []IsolationService{passedAgo(48 * time.Hour)}}, Kit: kit(a, 72*time.Hour, nil), Org: true})
	if got.Level != LevelDatabase || !strings.Contains(got.Line, "30 Nov 2026") || !strings.Contains(got.Line, "29 Nov 2026") {
		t.Fatalf("%s: %s", got.Level, got.Line)
	}
	all := strings.Join(got.NotCovered, "|")
	for _, want := range []string{"Table shares", "public links", "uploaded files", "Background work", "Public routes"} {
		if !strings.Contains(all, want) {
			t.Errorf("not covered lacks %q: %v", want, got.NotCovered)
		}
	}
	// storage in a schema of a shared database says what a schema leaves visible; a database of its own does not
	sep := level(levelInput{App: shared, Org: true, Binds: []Binding{{Service: "main", Mode: "schema", Manager: "platform", State: "ready"}}})
	own := level(levelInput{App: shared, Org: true, Binds: []Binding{{Service: "main", Mode: "database", Manager: "platform", State: "ready"}}})
	if !strings.Contains(strings.Join(sep.NotCovered, "|"), "notifications and locks") || strings.Contains(strings.Join(own.NotCovered, "|"), "notifications and locks") {
		t.Fatalf("schema: %v; database: %v", sep.NotCovered, own.NotCovered)
	}
	// review H2: the line says in how many of the map's tables the database protects the rows, and for which login
	if !strings.Contains(got.Line, "in 1 of the 2 tables") || !strings.Contains(got.Line, "the database login the app says it uses") {
		t.Fatalf("database line: %s", got.Line)
	}
	probes := level(levelInput{App: shared, Kit: kit(shared, time.Hour, nil)})
	if !strings.Contains(probes.Line, "in 2 kinds of record") || strings.Contains(probes.Line, "search") || strings.Contains(probes.Line, "export") {
		t.Fatalf("a probe line claims more than the kit tests: %s", probes.Line)
	}
	// review H1: a kit run is told as the operator's report, never as a test Matura made
	if !strings.Contains(probes.Line, "The operator of this service reported") || !strings.Contains(probes.Line, "Matura did not run this test itself") ||
		!strings.Contains(probes.Short, "(reported)") || probes.Label != "Verified by probes (reported)" || probes.Probes.RecordedBy != `operator token "ci"` {
		t.Fatalf("probe words: %q %q %q", probes.Label, probes.Line, probes.Short)
	}
	if strings.Contains(got.Line, "Also tested from outside") || !strings.Contains(got.Line, "The operator also reported a test from outside") {
		t.Fatalf("database line with the kit: %s", got.Line)
	}
	if door := level(levelInput{App: shared, Kit: kit(shared, 40*24*time.Hour, nil)}); !strings.Contains(door.Line, "Do not put several organisations' confidential data") {
		t.Fatal(door.Line)
	}
	// what an organisation reads holds neither the build nor the kit's version nor a hash
	raw, _ := json.Marshal(probes.Public())
	for _, banned := range []string{"v1", evidence.LevelKitVersion, "sha256", "build", "kit_version", "fix"} {
		if strings.Contains(string(raw), banned) {
			t.Errorf("the public level holds %q: %s", banned, raw)
		}
	}
}

// TestManifestHashIsStable: the hash does not depend on key order or on a round trip through JSON, and a change of the
// manifest changes it.
func TestManifestHashIsStable(t *testing.T) {
	a := levelApp(true).Manifest
	a.Conformance = json.RawMessage(`{"z":1,"a":{"y":2.50,"b":[3,1]}}`)
	h := ManifestHash(a)
	var back Manifest
	raw, _ := json.Marshal(a)
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if ManifestHash(back) != h || !strings.HasPrefix(h, "sha256:") || len(h) != 71 {
		t.Fatalf("%s after a round trip %s", h, ManifestHash(back))
	}
	if CanonicalHash([]byte(`{"b":1,"a":[1,2]}`)) != CanonicalHash([]byte(` { "a" : [1, 2], "b": 1 } `)) {
		t.Fatal("key order or white space changes the hash")
	}
	a.Name = "Other"
	if ManifestHash(a) == h {
		t.Fatal("a changed manifest has the same hash")
	}
}

// kitApp is an app whose manifest gives the kit these resources (the text of conformance.resources).
func kitApp(resources string) App {
	a := levelApp(true)
	a.Manifest.Conformance = json.RawMessage(`{"resources":[` + resources + `]}`)
	return a
}

const (
	epCreateList = `"create":{"path":"/api/x"},"list":{"path":"/api/x?limit=100","permission":"x.read"}`
	epRead       = `,"read":{"path":"/api/x/{id}"}`
	epWrites     = `,"update":{"path":"/api/x/{id}"},"delete":{"path":"/api/x/{id}"}`
)

func statuses(m map[string]string) func(*kitRun) {
	return func(k *kitRun) {
		k.Details.Checks, k.Details.Passed, k.Details.Skipped = nil, 0, 0
		for id, s := range m {
			k.Details.Checks = append(k.Details.Checks, evidence.Check{ID: id, Status: s})
			if s == "pass" {
				k.Details.Passed++
			} else {
				k.Details.Skipped++
			}
		}
	}
}

// A run counts only when another organisation asked for a record of every kind by id, with a kit that says what it left
// out; what the manifest gives no endpoint to change or delete with is listed as not covered.
func TestProbesNeedRecordsAskedForByID(t *testing.T) {
	res := func(name, eps string) string { return `{"name":"` + name + `",` + epCreateList + eps + `}` }
	for _, c := range []struct {
		name       string
		resources  string
		checks     map[string]string
		kitVersion string
		held       bool
		reason     []string // texts of the reason
		fix        []string // texts of what to do
		uncovered  []string // texts of what the level does not cover
	}{
		{name: "create and list only", resources: res("notes", ""),
			checks: map[string]string{"isolation/notes/list-other": "pass", "isolation/notes/read-other": "skipped",
				"isolation/notes/update-other": "skipped", "isolation/notes/delete-other": "skipped"},
			reason: []string{"by id", "notes"},
			fix: []string{"conformance.resources", `"read": {"path": "/api/x/{id}", "permission": "x.read"}`, "notes",
				"apply the manifest", evidence.LevelKitVersion, "--report-to"}},
		{name: "one kind of two is not asked for by id", resources: res("notes", epRead+epWrites) + "," + res("tags", ""),
			checks: map[string]string{"isolation/notes/list-other": "pass", "isolation/notes/read-other": "pass",
				"isolation/notes/update-other": "pass", "isolation/notes/delete-other": "pass",
				"isolation/tags/list-other": "pass", "isolation/tags/read-other": "skipped"},
			reason: []string{"by id (tags)"}, fix: []string{"tags"}},
		{name: "a kit from before it listed what it left out", resources: res("notes", ""), kitVersion: "1.2.0",
			checks: map[string]string{"isolation/notes/list-other": "pass"},
			reason: []string{"by id (notes)"}, fix: []string{evidence.LevelKitVersion}},
		{name: "an older kit that did ask by id", resources: res("notes", epRead), kitVersion: "1.2.0",
			checks: map[string]string{"isolation/notes/list-other": "pass", "isolation/notes/read-other": "pass"},
			reason: []string{"earlier version of the test kit"}, fix: []string{evidence.LevelKitVersion, "--report-to"}},
		{name: "everything asked for", resources: res("notes", epRead+epWrites), held: true,
			checks: map[string]string{"isolation/notes/list-other": "pass", "isolation/notes/read-other": "pass",
				"isolation/notes/update-other": "pass", "isolation/notes/delete-other": "pass"}},
		{name: "no endpoint to change or delete with", resources: res("entries", epRead) + "," + res("notes", epRead+`,"update":{"path":"/api/x/{id}"}`),
			held: true, checks: map[string]string{"isolation/entries/list-other": "pass", "isolation/entries/read-other": "pass",
				"isolation/entries/update-other": "skipped", "isolation/entries/delete-other": "skipped",
				"isolation/notes/list-other": "pass", "isolation/notes/read-other": "pass",
				"isolation/notes/update-other": "pass", "isolation/notes/delete-other": "skipped"},
			uncovered: []string{"change another organisation's records (entries)", "delete another organisation's records (entries, notes)"}},
		{name: "an update the manifest declares was not tried", resources: res("notes", epRead+epWrites),
			checks: map[string]string{"isolation/notes/list-other": "pass", "isolation/notes/read-other": "pass",
				"isolation/notes/update-other": "skipped", "isolation/notes/delete-other": "pass"},
			reason: []string{"did not test every kind", "notes"}, fix: []string{"Not tested"}},
		{name: "a read the manifest declares was not tried", resources: res("notes", epRead),
			checks: map[string]string{"isolation/notes/list-other": "pass", "isolation/notes/read-other": "skipped"},
			reason: []string{"did not test every kind", "notes"}, fix: []string{"Not tested"}},
		{name: "a kind the manifest declares is missing from the run", resources: res("notes", epRead) + "," + res("tags", epRead),
			checks: map[string]string{"isolation/notes/list-other": "pass", "isolation/notes/read-other": "pass"},
			reason: []string{"did not test every kind", "tags"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			app := kitApp(c.resources)
			got := level(levelInput{App: app, Kit: kit(app, time.Hour, func(k *kitRun) {
				statuses(c.checks)(k)
				if c.kitVersion != "" {
					k.Details.KitVersion = c.kitVersion
				}
			})})
			if got.Probes.Held != c.held || (got.Level == LevelProbes) != c.held {
				t.Fatalf("held %v at level %s, want %v: %+v", got.Probes.Held, got.Level, c.held, got.Probes)
			}
			if !c.held && got.Probes.Status != MarkIncomplete {
				t.Fatalf("status %s", got.Probes.Status)
			}
			if c.held != (got.Probes.Reason == "") || c.held != (got.Probes.Fix == "") {
				t.Fatalf("reason %q, fix %q", got.Probes.Reason, got.Probes.Fix)
			}
			for text, wants := range map[string][]string{got.Probes.Reason: c.reason, got.Probes.Fix: c.fix,
				strings.Join(got.NotCovered, "\n"): c.uncovered} {
				for _, w := range wants {
					if !strings.Contains(text, w) {
						t.Errorf("no %q in %q", w, text)
					}
				}
			}
			if len(c.uncovered) == 0 && c.held && strings.Contains(strings.Join(got.NotCovered, "\n"), "another organisation's records") {
				t.Errorf("not covered: %v", got.NotCovered)
			}
			// customers read why it does not count, not what the app's maker is to write
			if raw, _ := json.Marshal(got.Public()); strings.Contains(string(raw), "conformance.resources") || strings.Contains(string(raw), "report-to") {
				t.Errorf("the public level tells how to write a manifest: %s", raw)
			}
		})
	}
}
