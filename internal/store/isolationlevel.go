// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/conformance/evidence"
	"github.com/marunsct/Platform/internal/datamap"
)

// The isolation level of an app (isolation audit §5.4, package V6; docs/guide/isolation-levels.md has the rule in plain
// words). It is computed, never stored, from three things Matura holds: what the manifest declares, the latest result
// of the database check, and the latest result of the conformance kit. It never claims more than a dated record shows:
// evidence that is old, that names another manifest, or that has a failed check does not count, and the level falls
// back to the highest one the rest supports.

// The levels, lowest first.
const (
	LevelNotDeclared = "not_declared"
	LevelDoorOnly    = "door_only"
	LevelProbes      = "verified_by_probes"
	LevelDatabase    = "database_enforced"
	LevelSeparate    = "separate_storage"
)

// levelLabels name the levels. The kit's result is what the installation's operator reports; Matura did not run the
// test (review H1), and the label says so.
var levelLabels = map[string]string{
	LevelNotDeclared: "Not declared",
	LevelDoorOnly:    "Door only",
	LevelProbes:      "Verified by probes (reported)",
	LevelDatabase:    "Database-enforced",
	LevelSeparate:    "Separate storage",
}

// Statuses of a mark's evidence.
const (
	MarkCurrent      = "current"        // counts: recent, passing, for the app as it is now
	MarkOutOfDate    = "out_of_date"    // older than 30 days
	MarkFailed       = "failed"         // the latest run found something
	MarkOtherVersion = "other_version"  // the manifest or the data map changed since
	MarkIncomplete   = "incomplete"     // passed, but did not test what the mark needs
	MarkNone         = "none"           // nothing recorded
	MarkApp          = "app_protected"  // the map says the app's code protects the data, not the database
	MarkNotApplied   = "not_applicable" // the app declares nothing this mark could be about
	// MarkUnchecked is a kit run recorded without what Matura itself checks when it records one: the manifest it was
	// recorded for and who recorded it (review H1).
	MarkUnchecked = "unchecked"
	// MarkLeak is a kit run that found one organisation reaching another's records: the level is capped at Door only
	// while it is the latest run for this manifest (review M1).
	MarkLeak = "leak"
)

// LevelMark is one kind of evidence behind a level: held or not, and why not.
type LevelMark struct {
	Held   bool       `json:"held"`
	Status string     `json:"status"`
	At     *time.Time `json:"at"` // when the evidence was made (the kit's run, the check's end)
	// Reason says in plain words why the mark is not held; empty when it is.
	Reason string `json:"reason,omitempty"`
	// Fix is what the app's maker or the operator does to make a kit run count again, when it left something untested.
	// Operators only.
	Fix string `json:"fix,omitempty"`
	// Kinds is how many kinds of record the kit tested across organisations (probes).
	Kinds int `json:"kinds,omitempty"`
	// Operators only: what the record says it was made with.
	KitVersion string `json:"kit_version,omitempty"`
	Build      string `json:"build,omitempty"`
	// ManifestHash is the hash the kit named, and Matches whether it is this manifest's (probes).
	ManifestHash string `json:"manifest_hash,omitempty"`
	// RecordedBy says who recorded a kit run, as Matura saw it: "token <name>" or "an operator's own sign-in".
	RecordedBy string `json:"recorded_by,omitempty"`
	// DatabaseTables of MapTables are the tables of the data maps the database protects (database).
	DatabaseTables int `json:"database_tables,omitempty"`
	MapTables      int `json:"map_tables,omitempty"`
	// noUpdate and noDelete are the kinds of record a held kit run could not try to change or delete across
	// organisations, because the manifest gives no endpoint for it (probes): the level lists them as not covered.
	noUpdate, noDelete []string
}

// IsolationLevel is the answer for one app, as operators read it.
type IsolationLevel struct {
	Level string `json:"level"`
	Label string `json:"label"`
	// Line is the sentence a customer reads; Short fits a tile.
	Line  string `json:"line"`
	Short string `json:"short"`
	// CheckedAt is the date of the evidence the level rests on; nil for the two lowest levels.
	CheckedAt *time.Time `json:"checked_at"`
	// Probes, Database and Separate are the three kinds of evidence. An app can hold the first two together.
	Probes   LevelMark `json:"probes"`
	Database LevelMark `json:"database"`
	Separate LevelMark `json:"separate_storage"`
	// NotCovered is what the level does not cover, always listed. Notes say what fell back and why.
	NotCovered []string `json:"not_covered"`
	Notes      []string `json:"notes"`
	// ManifestHash is Matura's own hash of the manifest the evidence is compared with (ManifestHash).
	ManifestHash string `json:"manifest_hash"`
}

// PublicLevel is what an organisation's people are shown: no build, no kit version, no hash.
type PublicLevel struct {
	Level      string     `json:"level"`
	Label      string     `json:"label"`
	Line       string     `json:"line"`
	Short      string     `json:"short"`
	CheckedAt  *time.Time `json:"checked_at"`
	Probes     bool       `json:"probes"`
	Database   bool       `json:"database"`
	NotCovered []string   `json:"not_covered"`
	Notes      []string   `json:"notes"`
}

// Public is the customer's view of the level.
func (l IsolationLevel) Public() PublicLevel {
	return PublicLevel{Level: l.Level, Label: l.Label, Line: l.Line, Short: l.Short, CheckedAt: l.CheckedAt,
		Probes: l.Probes.Held, Database: l.Database.Held, NotCovered: slices.Clone(l.NotCovered),
		Notes: slices.Clone(l.Notes)}
}

// ManifestHash is Matura's hash of an app's manifest as it keeps it: "sha256:" and the SHA-256 of its JSON with the
// keys sorted and no white space, numbers as written. The kit hashes the file it was given the same way
// (conformance.ParseManifest), and also the file after Matura's own reading of it, so that the two can be compared
// (ADR 0012 §17).
func ManifestHash(m Manifest) string {
	raw, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return CanonicalHash(raw)
}

// CanonicalHash is the hash of a JSON document in the canonical form of ManifestHash.
func CanonicalHash(raw []byte) string {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return ""
	}
	compact, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(compact)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// kitRun is the latest app-conformance evidence of an app.
type kitRun struct {
	Passed     bool
	Details    evidence.Details
	RecordedAt time.Time
	// Matura is what Matura itself checked and wrote when it recorded the run; nil for a record from before that.
	Matura *KitRecorded
}

// KitRecorded is what Matura adds to a kit run it records (review H1): the hash of the app's manifest it held at that
// moment, which the kit's registered hash had to equal, and who recorded it. The time of the record is the audit
// entry's, Matura's own.
type KitRecorded struct {
	ManifestHash string `json:"manifest_hash"`
	RecordedBy   string `json:"recorded_by"`
}

// latestKitRuns reads, for each of these apps, the latest app-conformance evidence recorded in the installation's log.
// The latest one governs even if an older one passed: a newer failing run lowers the level. The conditions on tenant_id
// and action are those of the index audit_event_evidence (migration 0107), which Postgres uses only while they match.
func latestKitRuns(ctx context.Context, tx pgx.Tx, slugs []string) (map[string]*kitRun, error) {
	out := map[string]*kitRun{}
	if len(slugs) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (data #>> '{details,app}') data, time FROM audit_event
		WHERE tenant_id IS NULL AND action = 'evidence.`+evidence.Kind+`' AND data #>> '{details,app}' = ANY($1)
		ORDER BY data #>> '{details,app}', seq DESC`, slugs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw json.RawMessage
		var at time.Time
		if err := rows.Scan(&raw, &at); err != nil {
			return nil, err
		}
		var d struct {
			Passed  bool             `json:"passed"`
			Details evidence.Details `json:"details"`
			Matura  *KitRecorded     `json:"matura"`
		}
		if json.Unmarshal(raw, &d) != nil { // a record this binary cannot read counts for nothing
			continue
		}
		out[d.Details.App] = &kitRun{Passed: d.Passed, Details: d.Details, RecordedAt: at.UTC(), Matura: d.Matura}
	}
	return out, rows.Err()
}

// KitRunMaxAge is how long before it is recorded a kit run may have been made: a run is recorded when it ends, so an
// old result posted today is refused rather than dated today (review H1).
const KitRunMaxAge = 6 * time.Hour

// RecordKitEvidence records a run of the conformance kit (app-conformance evidence) for an app, after checking what
// Matura can check itself (review H1): the app exists, the kit's registered hash names the manifest Matura holds now,
// and the run is recent. The record carries Matura's own hash of the manifest and who recorded it, and its time is the
// audit entry's. Who may record is the API's decision (a person, or a token of the scope app-conformance:<slug>).
func (s *Store) RecordKitEvidence(ctx context.Context, sc Scope, d evidence.Details, passed bool,
	details json.RawMessage, recordedBy string) (EvidenceRecord, error) {
	var out EvidenceRecord
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1`, d.App))
		if errors.Is(err, ErrNotFound) {
			return invalid("details.app: there is no app %q", d.App)
		}
		if err != nil {
			return err
		}
		hash := ManifestHash(app.Manifest)
		if d.RegisteredHash == "" || d.RegisteredHash != hash {
			return conflictf("the kit ran with a manifest other than the one Matura holds for %s (its hash is %s): "+
				"run the kit with the manifest that was applied, or apply the one you tested first", d.App, hash)
		}
		if time.Since(d.Time) > KitRunMaxAge {
			return invalid("details.time: the kit ran more than %s ago; record a run when it ends", KitRunMaxAge)
		}
		if err := audit(ctx, tx, uuid.Nil, "evidence."+evidence.Kind, "evidence/"+evidence.Kind,
			map[string]any{"kind": evidence.Kind, "passed": passed, "details": details,
				"matura": KitRecorded{ManifestHash: hash, RecordedBy: recordedBy}}); err != nil {
			return err
		}
		e, err := scanAudit(tx.QueryRow(ctx, `SELECT `+auditCols+` FROM audit_event
			WHERE tenant_id IS NULL ORDER BY seq DESC LIMIT 1`))
		out = evidenceFrom(e)
		return err
	})
	return out, err
}

// levelInput is everything the rule looks at.
type levelInput struct {
	App   App
	Iso   AppIsolation
	Kit   *kitRun
	Binds []Binding // the organisation's bindings of this app, for an organisation's view
	Org   bool      // an organisation's view: its own bindings decide "separate storage"
	Now   time.Time
}

func dayOf(t time.Time) string { return t.UTC().Format("2 Jan 2006") }

// computeLevel is the rule. It reads nothing and writes nothing.
func computeLevel(in levelInput) IsolationLevel {
	m := in.App.Manifest
	l := IsolationLevel{NotCovered: []string{}, Notes: []string{}, ManifestHash: ManifestHash(m)}
	l.Probes = probesMark(in, l.ManifestHash)
	l.Database = databaseMark(in)
	l.Separate = separateMark(in)

	conformance := len(m.Conformance) > 0 && string(bytes.TrimSpace(m.Conformance)) != "null"
	declared := m.Data != nil || conformance || in.Kit != nil
	switch {
	case l.Probes.Status == MarkLeak:
		// a reported test that saw one organisation reach another's records caps the level, whatever else holds: the
		// page never shows a higher level with a footnote (review M1)
		l.Level = LevelDoorOnly
	case l.Separate.Held:
		l.Level = LevelSeparate
	case l.Database.Held:
		l.Level = LevelDatabase
	case l.Probes.Held:
		l.Level = LevelProbes
	case declared:
		l.Level = LevelDoorOnly
	default:
		l.Level = LevelNotDeclared
	}
	l.Label = levelLabels[l.Level]
	for _, mk := range []struct {
		what string
		m    LevelMark
	}{{"The test of the app from outside", l.Probes}, {"The check of the app's database", l.Database}} {
		if !mk.m.Held && mk.m.Reason != "" && mk.m.Status != MarkNone && mk.m.Status != MarkNotApplied {
			l.Notes = append(l.Notes, mk.what+" is not counted: "+mk.m.Reason)
		}
	}
	switch {
	case l.Probes.Status == MarkLeak:
		l.CheckedAt = l.Probes.At
	case l.Level == LevelSeparate:
		l.CheckedAt = l.Separate.At
	case l.Level == LevelDatabase:
		l.CheckedAt = l.Database.At
	case l.Level == LevelProbes:
		l.CheckedAt = l.Probes.At
	}
	l.Line, l.Short = levelWords(l, in.Org)
	l.NotCovered = notCovered(l, in)
	return l
}

// levelWords are the sentences of isolation audit §5.4, with the date and the count filled in. They are a promise to
// customers: an owner reviews them, and docs/guide/isolation-levels.md repeats them. A test from outside is told as
// what it is: the installation's operator reported it; Matura did not run it (review H1).
func levelWords(l IsolationLevel, org bool) (line, short string) {
	date := ""
	if l.CheckedAt != nil {
		date = dayOf(*l.CheckedAt)
	}
	if l.Probes.Status == MarkLeak {
		return "A test from outside, reported by the operator of this service on " + date + ", found that one " +
				"organisation could reach another's records. Until a later test passes, Matura controls only who gets " +
				"in: do not put several organisations' confidential data in this app.",
			"Door only: a test found a problem on " + date
	}
	switch l.Level {
	case LevelSeparate:
		who := "Each organisation's data is"
		if org {
			who = "This organisation's data is"
		}
		return who + " kept in a schema or database that Matura made for it, reached with credentials of its own.",
			"Separate storage"
	case LevelDatabase:
		scope := ""
		if d := l.Database; d.MapTables > d.DatabaseTables && d.DatabaseTables > 0 {
			scope = fmt.Sprintf(", in %d of the %d tables of its data map (the app's own code protects the others)",
				d.DatabaseTables, d.MapTables)
		}
		line = "The database itself refuses another organisation's rows to the database login the app says it uses, " +
			"for signed-in requests" + scope + ". Checked regularly; last on " + date + "."
		if l.Probes.Held {
			line += fmt.Sprintf(" The operator also reported a test from outside on %s.", dayOf(*l.Probes.At))
		}
		return line, "Database-enforced, checked " + date
	case LevelProbes:
		kinds := "kinds of record"
		if l.Probes.Kinds == 1 {
			kinds = "kind of record"
		}
		return fmt.Sprintf("The operator of this service reported a test from outside with Matura's test kit on %s: "+
				"in %d %s, one organisation could not list another's records or read them by id, and could not change "+
				"or delete them where the app declared that to the test. Matura did not run this test itself.", date, l.Probes.Kinds, kinds),
			"Verified by probes (reported), " + date
	case LevelDoorOnly:
		return "Matura controls who gets in. Separation inside the app is the app maker's statement. " +
			"Do not put several organisations' confidential data in it.", "Door only"
	}
	if org {
		return "This app has not told Matura how it keeps organisations apart. Ask its maker if you need to know.",
			"Not declared"
	}
	return "We do not know how this app separates organisations.", "Not declared"
}

// notCovered lists what the level does not cover. The list is never empty: even storage that Matura separates leaves
// the app's other places.
func notCovered(l IsolationLevel, in levelInput) []string {
	var out []string
	add := func(s string) {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if l.Probes.Held && (l.Level == LevelProbes || l.Level == LevelDatabase) {
		if n := l.Probes.noUpdate; len(n) > 0 {
			add("Whether one organisation could change another organisation's records (" + strings.Join(n, ", ") +
				"): the app declared no such route to the test from outside")
		}
		if n := l.Probes.noDelete; len(n) > 0 {
			add("Whether one organisation could delete another organisation's records (" + strings.Join(n, ", ") +
				"): the app declared no such route to the test from outside")
		}
	}
	switch l.Level {
	case LevelNotDeclared, LevelDoorOnly:
		add("Everything inside the app: how it keeps organisations apart is not tested or checked")
	case LevelProbes:
		add("Routes the app did not declare to the test")
		add("Background work")
		add("Files and search indexes")
		add("Public routes that need no sign-in")
		add("The rows in the app's database, which nobody has checked")
	case LevelDatabase:
		add("Public routes that need no sign-in")
		add("Background work, which may use a database login of its own")
		add("Files and search indexes outside the app's data map")
		if !l.Probes.Held {
			add("Whether the app tells the database which organisation a request is for: only a test from outside shows that")
		}
		if d := in.App.Manifest.Data; d != nil {
			for _, name := range sortedKeys(d.Services) {
				for _, t := range d.Services[name].Tables {
					if t.Protection == datamap.ProtectionApp {
						add("Table " + strings.TrimPrefix(t.Name, "public.") + ", which the app's own code protects" + reasonOf(t.Reason))
					}
				}
			}
		}
	case LevelSeparate:
		if usesSchemaMode(in) {
			add("In a schema of a shared database: the names and sizes of other organisations' tables, notifications and locks (technical specification 7.9.6); a database of its own has none of these")
		}
		add("Files, caches and search indexes outside the database")
		add("Whatever the app keeps in memory or sends to other services")
	}
	if d := in.App.Manifest.Data; d != nil && l.Level != LevelNotDeclared && l.Level != LevelDoorOnly {
		for _, o := range d.Outside {
			add(o.What + ", which the app's data map names as outside Matura's reach")
		}
	}
	return out
}

// usesSchemaMode says whether any of the app's storage that counts for "separate storage" is a schema of a shared
// database, whose neighbours' table names, notifications and locks stay visible.
func usesSchemaMode(in levelInput) bool {
	if in.Org {
		for _, b := range in.Binds {
			if b.Mode == "schema" {
				return true
			}
		}
		return false
	}
	_, all := postgresServices(in.App.Manifest)
	for _, s := range all {
		if slices.Contains(s.Modes, "schema") {
			return true
		}
	}
	return false
}

func reasonOf(r string) string {
	if r = strings.TrimSpace(r); r != "" {
		return " (" + r + ")"
	}
	return ""
}

// kitResource is a resource of the manifest's conformance section, as far as the level looks at it.
type kitResource struct {
	Name string `json:"name"`
	List struct {
		Path       string `json:"path"`
		Permission string `json:"permission"`
	} `json:"list"`
	Read   *struct{} `json:"read"`
	Update *struct{} `json:"update"`
	Delete *struct{} `json:"delete"`
}

// kitResources are the resources the manifest gives the kit, by the names the kit uses in its check ids.
func kitResources(m Manifest) map[string]kitResource {
	var conf struct {
		Resources []kitResource `json:"resources"`
	}
	out := map[string]kitResource{}
	if len(m.Conformance) == 0 || json.Unmarshal(m.Conformance, &conf) != nil {
		return out
	}
	for i, r := range conf.Resources {
		if r.Name == "" {
			r.Name = fmt.Sprintf("resource%d", i+1) // as conformance.ParseManifest names it
		}
		out[r.Name] = r
	}
	return out
}

// kitCoverage is what a kit run asked of each kind of record across organisations.
type kitCoverage struct {
	kinds    int      // whose lists were compared
	noRead   []string // never asked for by id: the manifest gives no read endpoint
	untested []string // a check of an endpoint the manifest does give was not made
	noUpdate []string // the manifest gives no update endpoint
	noDelete []string // the manifest gives no delete endpoint
}

// coverageOf compares a run's isolation checks with the manifest's resources. The kit skips the check of an endpoint the
// manifest leaves out; the manifest, not the run, says which those are.
func coverageOf(resources map[string]kitResource, checks []evidence.Check) kitCoverage {
	seen := map[string]map[string]string{}
	for name := range resources {
		seen[name] = map[string]string{}
	}
	for _, c := range checks {
		rest, ok := strings.CutPrefix(c.ID, "isolation/")
		i := strings.LastIndex(rest, "/")
		if !ok || i < 0 {
			continue
		}
		if seen[rest[:i]] == nil {
			seen[rest[:i]] = map[string]string{}
		}
		seen[rest[:i]][rest[i+1:]] = c.Status
	}
	var out kitCoverage
	for _, name := range sortedKeys(seen) {
		run, r := seen[name], resources[name]
		complete := run["list-other"] == "pass"
		if complete {
			out.kinds++
		}
		for _, e := range []struct {
			check    string
			declared bool
			missing  *[]string
		}{{"read-other", r.Read != nil, &out.noRead}, {"update-other", r.Update != nil, &out.noUpdate},
			{"delete-other", r.Delete != nil, &out.noDelete}} {
			switch {
			case run[e.check] == "pass":
			case e.declared:
				complete = false
			default:
				*e.missing = append(*e.missing, name)
			}
			delete(run, e.check)
		}
		for _, status := range run {
			complete = complete && status == "pass"
		}
		if !complete {
			out.untested = append(out.untested, name)
		}
	}
	return out
}

// runTheKit is the last step of every way to make a run count.
const runTheKit = "run the conformance kit (" + evidence.LevelKitVersion + " or later) with that manifest and --report-to"

// declareRead says what to put in the manifest so that the kit asks for these kinds of record by id, with the first one
// written out from its list endpoint.
func declareRead(resources map[string]kitResource, names []string) string {
	path, permission := "/api/"+names[0], ""
	if l := resources[names[0]].List; l.Path != "" {
		path, _, _ = strings.Cut(l.Path, "?")
		permission = l.Permission
	}
	example := `"read": {"path": "` + strings.TrimRight(path, "/") + `/{id}"`
	if permission != "" {
		example += `, "permission": "` + permission + `"`
	}
	return "in the app's manifest, give each of these resources of conformance.resources a read endpoint, the route that " +
		"answers one record by its {id}: " + strings.Join(names, ", ") + ". For " + names[0] + ", for example, " + example +
		"}. Give update and delete too where the app has them. Then apply the manifest and " + runTheKit + "."
}

// probesMark judges the latest kit run: it counts when Matura recorded it at most 30 days ago, for this manifest as
// Matura checked when recording it, passed, and asked for every kind of record of another organisation, in lists and by
// id, with a kit that says what it left out. An update or delete the manifest does not declare is not held against the
// run (some records have none); the level then lists it as not covered. A run that saw one organisation reach another's
// records is a leak (MarkLeak).
func probesMark(in levelInput, hash string) LevelMark {
	k := in.Kit
	if k == nil {
		return LevelMark{Status: MarkNone, Reason: "no test has been recorded."}
	}
	d := k.Details
	// the date is Matura's own: when the record was written, not what the poster says (review H1)
	at := k.RecordedAt.UTC()
	mark := LevelMark{At: &at, KitVersion: d.KitVersion, Build: d.Build, ManifestHash: d.ManifestHash}
	if k.Matura != nil {
		mark.RecordedBy = k.Matura.RecordedBy
	}
	leak := false
	for _, c := range d.Checks {
		if c.Status == "fail" && (strings.HasPrefix(c.ID, "isolation/") || strings.HasPrefix(c.ID, "probe/")) {
			leak = true
		}
	}
	resources := kitResources(in.App.Manifest)
	cover := coverageOf(resources, d.Checks)
	mark.Kinds = cover.kinds
	switch {
	case k.Matura == nil:
		mark.Status, mark.Reason = MarkUnchecked, "it was recorded before Matura checked, when recording a test, the "+
			"manifest it was for and who recorded it; run the kit again."
	case !evidence.Current(at, in.Now):
		mark.Status, mark.Reason = MarkOutOfDate, "it was recorded on "+dayOf(at)+", more than 30 days ago."
	case hash == "" || k.Matura.ManifestHash != hash:
		mark.Status, mark.Reason = MarkOtherVersion, "it was made for another version of the app's manifest than the one Matura holds now."
	case leak:
		mark.Status, mark.Reason = MarkLeak, "the run reported on "+dayOf(at)+" found one organisation reaching another's records."
	case !k.Passed || d.Failed > 0:
		mark.Status, mark.Reason = MarkFailed, "the run reported on "+dayOf(at)+" failed a check."
	case len(cover.noRead) > 0:
		mark.Status, mark.Reason = MarkIncomplete, "the run reported on "+dayOf(at)+" never asked for another "+
			"organisation's records by id ("+strings.Join(cover.noRead, ", ")+")."
		mark.Fix = declareRead(resources, cover.noRead)
	case !evidence.VersionAtLeast(d.KitVersion, evidence.LevelKitVersion):
		mark.Status, mark.Reason = MarkIncomplete, "the run reported on "+dayOf(at)+" was made with an earlier version of "+
			"the test kit, which did not say what it left out."
		mark.Fix = "take the manifest Matura holds and " + runTheKit + "."
	case len(cover.untested) > 0 || cover.kinds == 0:
		mark.Status, mark.Reason = MarkIncomplete, "the run reported on "+dayOf(at)+" did not test every kind of record across organisations"
		if len(cover.untested) > 0 {
			mark.Reason += " (" + strings.Join(cover.untested, ", ") + ")"
		}
		mark.Reason += "."
		mark.Fix = `see "Not tested" at the end of the kit's report for what was left out and why, put it right, take the ` +
			"manifest Matura holds and " + runTheKit + "."
	default:
		mark.noUpdate, mark.noDelete = cover.noUpdate, cover.noDelete
		mark.Held, mark.Status = true, MarkCurrent
	}
	return mark
}

// postgresServices are the app's database services and whether each can be shared between organisations.
func postgresServices(m Manifest) (shared, all []Service) {
	for _, s := range m.Services {
		if s.Kind != "postgres" {
			continue
		}
		all = append(all, s)
		if len(s.Modes) == 0 || slices.Contains(s.Modes, "shared") {
			shared = append(shared, s)
		}
	}
	return shared, all
}

// databaseMark holds when the database check passes, today and for the current map, for every database service that
// may be shared, every such service says the database protects it, and its map names at least one table the database
// protects (review H2): a service whose tables all say the app's own code protects them is never Database-enforced.
// The check itself passes only when every table the database is to protect was shown (datamap.isoRun.finish).
func databaseMark(in levelInput) LevelMark {
	d := in.App.Manifest.Data
	if d == nil || len(d.Services) == 0 {
		return LevelMark{Status: MarkNone, Reason: "the app has not declared a data map."}
	}
	shared, _ := postgresServices(in.App.Manifest)
	for _, s := range shared {
		if d.Services[s.Name] == nil {
			return LevelMark{Status: MarkNone, Reason: "the data map does not cover the database service " + s.Name + "."}
		}
	}
	var oldest *time.Time
	mark := LevelMark{Status: MarkCurrent, Held: true}
	worse := func(status, reason string) {
		if rank(status) > rank(mark.Status) || mark.Status == MarkCurrent {
			mark.Status, mark.Reason = status, reason
		}
		mark.Held = false
	}
	for _, svc := range in.Iso.Services {
		m := d.Services[svc.Service]
		dbTables := 0
		if m != nil {
			for _, t := range m.Tables {
				if t.Protection == datamap.ProtectionRLS || (t.Protection == "" && m.Protection == datamap.ProtectionRLS) {
					dbTables++
				}
			}
			mark.MapTables += len(m.Tables)
		}
		mark.DatabaseTables += dbTables
		// a check that could not be made (the database was restarting) does not take the level away at once: the
		// verdict before it stands for a day (review L7)
		run := svc.Latest
		if run != nil && run.Result != nil && *run.Result == datamap.ResultFailed && svc.LastVerdict != nil &&
			run.FinishedAt != nil && in.Now.Sub(*run.FinishedAt) <= verdictGrace {
			run = svc.LastVerdict
		}
		switch {
		case svc.Protection != datamap.ProtectionRLS:
			worse(MarkApp, "the data map says the app's own code, not the database, protects service "+svc.Service+".")
		case dbTables == 0:
			worse(MarkApp, "the data map of service "+svc.Service+" says the app's own code protects every one of "+
				"its tables; the database protects none.")
		case run == nil || run.FinishedAt == nil:
			worse(MarkNone, "the check has not run for service "+svc.Service+" yet.")
		case run.Result == nil || *run.Result != datamap.ResultPassed:
			worse(MarkFailed, "the latest check of service "+svc.Service+" did not pass.")
		case run.MapHash == nil || *run.MapHash != svc.MapHash:
			worse(MarkOtherVersion, "the data map of service "+svc.Service+" changed since the last check.")
		case in.Now.Sub(*run.FinishedAt) > IsolationFreshness:
			worse(MarkOutOfDate, "the last check of service "+svc.Service+" was on "+dayOf(*run.FinishedAt)+", more than 30 days ago.")
		}
		if run != nil && run.FinishedAt != nil && (oldest == nil || run.FinishedAt.Before(*oldest)) {
			t := run.FinishedAt.UTC()
			oldest = &t
		}
	}
	mark.At = oldest
	if len(in.Iso.Services) == 0 {
		mark.Held, mark.Status, mark.Reason = false, MarkNone, "the app has not declared a data map."
	}
	return mark
}

// verdictGrace is how long a check that could not be made leaves the verdict before it standing.
const verdictGrace = 24 * time.Hour

// rank orders the reasons a mark is not held, so that the plainest one is told: a check that never ran is told before
// one that is old.
func rank(status string) int {
	switch status {
	case MarkLeak:
		return 6
	case MarkApp:
		return 5
	case MarkFailed:
		return 4
	case MarkNone:
		return 3
	case MarkOtherVersion:
		return 2
	case MarkOutOfDate:
		return 1
	}
	return 0
}

// separateMark holds when Matura makes the storage of each organisation: every database service of the app is managed
// by the platform in a schema or a database of its own. For an organisation's view, its own bindings decide.
func separateMark(in levelInput) LevelMark {
	_, all := postgresServices(in.App.Manifest)
	if len(all) == 0 {
		return LevelMark{Status: MarkNotApplied, Reason: "the app declares no database service."}
	}
	if in.Org {
		for _, s := range all {
			var b *Binding
			for i := range in.Binds {
				if in.Binds[i].Service == s.Name {
					b = &in.Binds[i]
				}
			}
			if b == nil || b.Manager != "platform" || b.State != "ready" || (b.Mode != "schema" && b.Mode != "database") {
				return LevelMark{Status: MarkNone, Reason: "the organisation's storage for " + s.Name + " is not made by Matura in a schema or database of its own."}
			}
		}
		return LevelMark{Held: true, Status: MarkCurrent}
	}
	for _, s := range all {
		if s.Manager != "platform" || len(s.Modes) == 0 || slices.Contains(s.Modes, "shared") {
			return LevelMark{Status: MarkNone, Reason: "the app can keep organisations in a shared database, or makes its own storage."}
		}
	}
	return LevelMark{Held: true, Status: MarkCurrent}
}

// levelOf reads what the rule needs inside tx and computes the level of an app. tenantID is set for an organisation's
// view. Evidence of the kit is in the installation's log, so tx must be an operator's.
func levelOf(ctx context.Context, tx pgx.Tx, app App, iso AppIsolation, tenantID *uuid.UUID, now time.Time) (IsolationLevel, error) {
	kits, err := latestKitRuns(ctx, tx, []string{app.Slug})
	if err != nil {
		return IsolationLevel{}, err
	}
	in := levelInput{App: app, Iso: iso, Kit: kits[app.Slug], Now: now}
	if tenantID != nil {
		in.Org = true
		if in.Binds, err = tenantBindings(ctx, tx, *tenantID, app.ID); err != nil {
			return IsolationLevel{}, err
		}
	}
	return computeLevel(in), nil
}

func tenantBindings(ctx context.Context, tx pgx.Tx, tenantID, appID uuid.UUID) ([]Binding, error) {
	rows, err := tx.Query(ctx, `SELECT `+bindingCols+` FROM binding WHERE tenant_id = $1 AND app_id = $2`, tenantID, appID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Binding, error) { return scanBinding(r) })
}

// PublicLevels is the level of each of these apps as one organisation is shown it. It reads the installation's evidence,
// so the caller must already have checked that the organisation may see the apps. An app that does not exist is left out.
func (s *Store) PublicLevels(ctx context.Context, tenantID uuid.UUID, slugs []string) (map[string]PublicLevel, error) {
	out := map[string]PublicLevel{}
	if len(slugs) == 0 {
		return out, nil
	}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		kits, err := latestKitRuns(ctx, tx, slugs)
		if err != nil {
			return err
		}
		now := time.Now()
		for _, slug := range slugs {
			app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1`, slug))
			if err != nil {
				if err == ErrNotFound {
					continue
				}
				return err
			}
			iso, err := appIsolation(ctx, tx, app)
			if err != nil {
				return err
			}
			binds, err := tenantBindings(ctx, tx, tenantID, app.ID)
			if err != nil {
				return err
			}
			out[slug] = computeLevel(levelInput{App: app, Iso: iso, Kit: kits[slug], Binds: binds, Org: true, Now: now}).Public()
		}
		return nil
	})
	return out, err
}
