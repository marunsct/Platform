// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/conformance/evidence"
)

// createAndList is the notes manifest with the smallest resource a manifest may declare.
const createAndList = `{
  "slug": "notes",
  "permissions": [{"name": "note.read"}, {"name": "note.write"}],
  "roles": [{"name": "editor", "permissions": ["note.read", "note.write"]}],
  "default_role": "editor",
  "conformance": {
    "webhook_path": "/matura/events",
    "resources": [{
      "name": "notes",
      "create": {"path": "/api/notes", "body": {"title": "conformance {{marker}}"}, "permission": "note.write"},
      "list":   {"path": "/api/notes", "permission": "note.read"}
    }]
  }
}`

func find(rep Report, id string) (Result, bool) {
	i := slices.IndexFunc(rep.Checks, func(c Result) bool { return c.ID == id })
	if i < 0 {
		return Result{}, false
	}
	return rep.Checks[i], true
}

// What the kit had no endpoint for is in the report as a skipped check that says what to declare, never left out.
func TestUndeclaredEndpointsAreReportedAsNotTested(t *testing.T) {
	rep, _ := runAgainst(t, leaks{readIgnoresTenant: true}, createAndList)
	if !rep.OK {
		t.Fatalf("failures: %v", rep.Failures())
	}
	for id, key := range map[string]string{
		"isolation/notes/read-other": "read", "isolation/notes/update-other": "update", "isolation/notes/delete-other": "delete",
		"probe/notes/swapped-tenant-read": "read", "probe/notes/swapped-tenant-update": "update",
		"probe/notes/swapped-tenant-delete": "delete"} {
		c, ok := find(rep, id)
		if !ok || c.Status != Skip || !strings.Contains(c.Reason, "not declared in the manifest") ||
			!strings.Contains(c.Reason, `"`+key+`"`) || c.Wanted {
			t.Errorf("%s: listed %v, %+v", id, ok, c)
		}
	}
	out := text(rep)
	if !strings.Contains(out, "PASSED, NOT TESTED: ") || !strings.Contains(out, "\nNot tested:\n") ||
		!strings.Contains(out[strings.Index(out, "\nNot tested:\n"):], "isolation/notes/read-other: not declared") {
		t.Errorf("the text report:\n%s", out)
	}
	if full, _ := runAgainst(t, leaks{}, notesManifest); strings.Contains(text(full), "NOT TESTED") ||
		strings.Contains(text(full), "Not tested") {
		t.Errorf("a run that tested everything says it did not:\n%s", text(full))
	}
}

// A record that cannot be made leaves every by-id check in the report, with the reason that applies.
func TestByIDChecksAreListedWhenNoRecordIsMade(t *testing.T) {
	manifest := strings.Replace(createAndList, `"create": {"path": "/api/notes"`, `"create": {"path": "/api/nothing"`, 1)
	manifest = strings.Replace(manifest, `"list":   {`, `"read": {"path": "/api/notes/{id}"}, "list": {`, 1)
	rep, _ := runAgainst(t, leaks{}, manifest)
	for id, wanted := range map[string]bool{"isolation/notes/read-other": true, "isolation/notes/update-other": false,
		"probe/notes/swapped-tenant-read": true, "probe/notes/swapped-tenant-delete": false} {
		if c, ok := find(rep, id); !ok || c.Status != Skip || c.Wanted != wanted {
			t.Errorf("%s: listed %v, %+v, want wanted %v", id, ok, c, wanted)
		}
	}
}

// A child resource with no by-id endpoint is not said to be refused under another parent: nothing was asked.
func TestForeignParentByIDNeedsAnEndpoint(t *testing.T) {
	var m map[string]any
	if err := json.Unmarshal([]byte(nestedManifest), &m); err != nil {
		t.Fatal(err)
	}
	child := m["conformance"].(map[string]any)["resources"].([]any)[1].(map[string]any)
	for _, k := range []string{"read", "update", "delete"} {
		delete(child, k)
	}
	raw, _ := json.Marshal(m)
	rep, _ := runAgainst(t, leaks{}, string(raw))
	if c, ok := find(rep, "probe/tasks/foreign-parent-id"); !ok || c.Status != Skip || c.Wanted {
		t.Fatalf("listed %v, %+v", ok, c)
	}
}

func TestStrictExitCode(t *testing.T) {
	for _, c := range []struct {
		name          string
		leak          leaks
		manifest      string
		plain, strict int
	}{
		{"everything tested", leaks{}, notesManifest, 0, 0},
		{"what the manifest does not ask for", leaks{}, createAndList, 0, 0},
		{"cache and tasks declared, no server given", leaks{}, jobsManifest, 0, 3},
		{"a failed check", leaks{listIgnoresTenant: true}, jobsManifest, 1, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			rep, _ := runAgainst(t, c.leak, c.manifest)
			if got := rep.ExitCode(false); got != c.plain {
				t.Errorf("exit code %d, want %d\n%s", got, c.plain, text(rep))
			}
			if got := rep.ExitCode(true); got != c.strict {
				t.Errorf("strict exit code %d, want %d\n%s", got, c.strict, text(rep))
			}
		})
	}
}

// The evidence says, group by group, how much was tested, and the server accepts it.
func TestEvidenceCoverage(t *testing.T) {
	rep, _ := runAgainst(t, leaks{}, createAndList)
	m, _ := ParseManifest([]byte(createAndList))
	at := time.Now()
	ev := rep.Evidence(m, "", at)
	if got := ev.Details.Coverage["isolation"]; got != (evidence.Count{Passed: 3, Skipped: 3}) {
		t.Errorf("isolation coverage = %+v", got)
	}
	var sum evidence.Count
	for _, c := range ev.Details.Coverage {
		sum.Passed, sum.Failed, sum.Skipped = sum.Passed+c.Passed, sum.Failed+c.Failed, sum.Skipped+c.Skipped
	}
	if sum != (evidence.Count{Passed: rep.Passed, Failed: rep.Failed, Skipped: rep.Skipped}) {
		t.Errorf("coverage sums to %+v, report %d %d %d", sum, rep.Passed, rep.Failed, rep.Skipped)
	}
	raw, _ := json.Marshal(ev.Details)
	if _, err := evidence.Parse(raw, ev.Passed, at); err != nil {
		t.Fatalf("the server would refuse it: %v", err)
	}
	if !evidence.VersionAtLeast(KitVersion, evidence.LevelKitVersion) {
		t.Errorf("kit %s is older than the %s the level asks for", KitVersion, evidence.LevelKitVersion)
	}
}
