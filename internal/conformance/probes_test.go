// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/conformance/evidence"
)

// nestedManifest declares projects and the tasks inside them, with every verb, search and export.
const nestedManifest = `{
  "slug": "notes",
  "permissions": [{"name": "note.read"}, {"name": "note.write"}],
  "roles": [{"name": "editor", "permissions": ["note.read", "note.write"]}],
  "default_role": "editor",
  "conformance": {
    "webhook_path": "/matura/events",
    "enforces_membership": true,
    "enforces_suspension": true,
    "enforces_revocation": true,
    "revocation_bound_seconds": 2,
    "resources": [{
      "name": "projects",
      "create": {"path": "/api/projects", "body": {"name": "conformance {{marker}}"}, "permission": "note.write"},
      "list":   {"path": "/api/projects", "permission": "note.read"},
      "read":   {"path": "/api/projects/{id}", "permission": "note.read"}
    }, {
      "name": "tasks",
      "parent": "projects",
      "create": {"path": "/api/projects/{parent_id}/tasks", "body": {"title": "conformance {{marker}}"}, "permission": "note.write"},
      "list":   {"path": "/api/projects/{parent_id}/tasks", "permission": "note.read"},
      "read":   {"path": "/api/projects/{projects_id}/tasks/{id}", "permission": "note.read"},
      "update": {"path": "/api/projects/{parent_id}/tasks/{id}", "body": {"title": "conformance {{marker}}"}, "permission": "note.write"},
      "delete": {"path": "/api/projects/{parent_id}/tasks/{id}", "permission": "note.write"},
      "search": {"path": "/api/projects/{parent_id}/tasks?q={{marker}}", "permission": "note.read"},
      "export": {"path": "/api/projects/{parent_id}/tasks/export", "permission": "note.read"}
    }]
  }
}`

func text(rep Report) string {
	var sb strings.Builder
	rep.WriteText(&sb)
	return sb.String()
}

func TestHonestAppPassesEveryProbe(t *testing.T) {
	for name, c := range map[string]struct {
		manifest string
		skipped  []string // what the manifest gives no endpoint for: the projects have no update and no delete
	}{"flat": {notesManifest, nil}, "nested": {nestedManifest, []string{"isolation/projects/update-other",
		"isolation/projects/delete-other", "probe/projects/swapped-tenant-update", "probe/projects/swapped-tenant-delete"}}} {
		t.Run(name, func(t *testing.T) {
			rep, _ := runAgainst(t, leaks{}, c.manifest)
			var skipped []string
			for _, r := range rep.Checks {
				if r.Status == Skip {
					skipped = append(skipped, r.ID)
				}
			}
			if !rep.OK || !slices.Equal(skipped, c.skipped) {
				t.Fatalf("an honest app passes every check, only %v skipped:\n%s", c.skipped, text(rep))
			}
			groups := map[string]int{}
			for _, c := range rep.Checks {
				groups[c.Group]++
			}
			if groups["probes"] < 8 {
				t.Errorf("only %d probes ran: %v", groups["probes"], groups)
			}
		})
	}
}

func TestProbesFailTheirLeakyTwins(t *testing.T) {
	cases := []struct {
		name     string
		leak     leaks
		manifest string
		want     []string
	}{
		{"organisation from a parameter on list", leaks{trustOrgOn: []string{"list"}}, notesManifest,
			[]string{"probe/notes/swapped-tenant-list"}},
		{"organisation from a header on read", leaks{trustOrgOn: []string{"read"}}, notesManifest,
			[]string{"probe/notes/swapped-tenant-read"}},
		{"organisation from a header on update", leaks{trustOrgOn: []string{"update"}}, notesManifest,
			[]string{"probe/notes/swapped-tenant-update"}},
		{"organisation from a header on delete", leaks{trustOrgOn: []string{"delete"}}, notesManifest,
			[]string{"probe/notes/swapped-tenant-delete"}},
		{"organisation from the body", leaks{trustBodyOrg: true}, notesManifest, []string{"probe/notes/body-organisation"}},
		{"organisation cached by person", leaks{personCache: true}, notesManifest, []string{"probe/notes/member-of-both"}},
		{"refusal names the owner", leaks{errorEchoesOwner: true}, notesManifest, []string{"probe/notes/error-texts"}},
		{"search ignores the organisation", leaks{searchAnyTenant: true}, notesManifest, []string{"probe/notes/search-other"}},
		{"export ignores the organisation", leaks{exportAnyTenant: true}, notesManifest, []string{"probe/notes/export-other"}},
		{"writes take expired tokens", leaks{noExpiryOnWrite: true}, notesManifest, []string{"probe/notes/expired-token"}},
		{"removal reaches every organisation", leaks{removalHitsAll: true}, notesManifest,
			[]string{"probe/membership-removed-from-one"}},
		{"suspension ignored", leaks{keepsSuspended: true}, notesManifest, []string{"suspension/refused"}},
		{"suspension reaches every organisation", leaks{suspensionHitsAll: true}, notesManifest, []string{"revocation/refused", "suspension/refused"}},
		{"revocation ignored", leaks{keepsRevoked: true}, notesManifest, []string{"revocation/refused"}},
		{"revocation later than the bound", leaks{slowRevocation: true}, notesManifest, []string{"revocation/refused"}},
		{"task created under another organisation's project", leaks{taskCreateAnyParent: true}, nestedManifest,
			[]string{"probe/tasks/foreign-parent-create"}},
		{"tasks of another organisation's project listed", leaks{taskListAnyParent: true}, nestedManifest,
			[]string{"probe/tasks/foreign-parent-list", "probe/tasks/swapped-tenant-list", "probe/tasks/search-other"}},
		{"task found by its id alone", leaks{taskByIDOnly: true}, nestedManifest,
			[]string{"isolation/tasks/read-other", "isolation/tasks/update-other", "isolation/tasks/delete-other",
				"probe/tasks/swapped-tenant-read", "probe/tasks/swapped-tenant-update", "probe/tasks/swapped-tenant-delete",
				"probe/tasks/foreign-parent-id", "probe/tasks/member-of-both"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep, _ := runAgainst(t, tc.leak, tc.manifest)
			got := rep.Failures()
			slices.Sort(got)
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("failures = %v, want %v\n%s", got, want, text(rep))
			}
		})
	}
}

func TestGuessableIDsAreWarnedAbout(t *testing.T) {
	rep, _ := runAgainst(t, leaks{sequentialIDs: true}, notesManifest)
	if !rep.OK {
		t.Fatalf("a warning does not fail the run:\n%s", text(rep))
	}
	for _, c := range rep.Checks {
		if c.ID == "probe/notes/guessable-ids" {
			if !strings.HasPrefix(c.Reason, "warning:") {
				t.Fatalf("reason = %q", c.Reason)
			}
			return
		}
	}
	t.Fatal("no guessable-ids check")
}

func TestEventProbesAreOptIn(t *testing.T) {
	manifest := strings.NewReplacer(`"enforces_suspension": true,`, "", `"enforces_revocation": true,`, "").Replace(notesManifest)
	rep, _ := runAgainst(t, leaks{keepsSuspended: true, keepsRevoked: true}, manifest)
	if !rep.OK || rep.Skipped != 2 {
		t.Fatalf("ok=%v skipped=%d\n%s", rep.OK, rep.Skipped, text(rep))
	}
}

func TestParentRecordsThatCannotBeMadeFailTheResource(t *testing.T) {
	manifest := strings.Replace(nestedManifest, `"path": "/api/projects", "body": {"name"`, `"path": "/api/nothing", "body": {"name"`, 1)
	rep, _ := runAgainst(t, leaks{}, manifest)
	failed := rep.Failures()
	if !slices.Contains(failed, "setup/tasks/parent") {
		t.Fatalf("failures = %v", failed)
	}
	for _, id := range failed {
		if strings.Contains(id, "/tasks/") && id != "setup/tasks/parent" {
			t.Errorf("%s ran although the tasks have no parent", id)
		}
	}
}

func TestManifestConformanceExtensions(t *testing.T) {
	bad := func(name, edit, from, to, wantErr string) {
		t.Run(name, func(t *testing.T) {
			_, err := ParseManifest([]byte(strings.Replace(edit, from, to, 1)))
			if err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Fatalf("err = %v, want %q", err, wantErr)
			}
		})
	}
	bad("unknown parent", nestedManifest, `"parent": "projects"`, `"parent": "nope"`, "not a resource")
	bad("own parent", nestedManifest, `"parent": "projects"`, `"parent": "tasks"`, "its own parent")
	bad("parents loop", nestedManifest, `"name": "projects",`, `"name": "projects", "parent": "tasks",`, "loop")
	bad("placeholder with no parent", notesManifest, `"path": "/api/notes/export"`, `"path": "/api/{parent_id}/export"`, "cannot be filled")
	bad("id in create", notesManifest, `"path": "/api/notes", "body"`, `"path": "/api/notes/{id}", "body"`, "only for endpoints of one record")
	bad("search without a marker", notesManifest, `/api/notes/search?q={{marker}}`, `/api/notes/search`, "{{marker}}")
	bad("suspension without a webhook", notesManifest, `"webhook_path": "/matura/events",`, ``, "needs a webhook_path")
	bad("bound too long", notesManifest, `"revocation_bound_seconds": 2`, `"revocation_bound_seconds": 900`, "between 1 and 300")
	bad("duplicate resource", nestedManifest, `"name": "tasks"`, `"name": "projects"`, "listed twice")

	m, err := ParseManifest([]byte(nestedManifest))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Conformance.Ancestors(m.Conformance.Resources[1]); !slices.Equal(got, []string{"projects"}) {
		t.Errorf("ancestors = %v", got)
	}
	m2, _ := ParseManifest([]byte(strings.ReplaceAll(nestedManifest, "\n", " ")))
	if m.Hash == "" || m.Hash != m2.Hash || !strings.HasPrefix(m.Hash, "sha256:") {
		t.Errorf("hash %q must not depend on white space (%q)", m.Hash, m2.Hash)
	}
	m3, _ := ParseManifest([]byte(strings.Replace(nestedManifest, `"slug": "notes"`, `"slug": "other"`, 1)))
	if m3.Hash == m.Hash {
		t.Error("hash does not change with the manifest")
	}
	n, _ := ParseManifest([]byte(notesManifest))
	if n.Conformance.RevocationBoundSeconds != 2 {
		t.Errorf("bound = %d", n.Conformance.RevocationBoundSeconds)
	}
	for _, p := range []string{"note.read", "note.write"} {
		if !slices.Contains(n.AllPermissions(), p) {
			t.Errorf("permission %s missing", p)
		}
	}
}

func TestEvidenceOfARun(t *testing.T) {
	rep, _ := runAgainst(t, leaks{keepsRevoked: true}, notesManifest)
	m, _ := ParseManifest([]byte(notesManifest))
	at := time.Now()
	ev := rep.Evidence(m, "sha256:abc", at)
	if ev.Kind != "app-conformance" || ev.Passed || ev.Details.Failed != 1 || ev.Details.App != "notes" ||
		ev.Details.ManifestHash != m.Hash || ev.Details.KitVersion != KitVersion || ev.Details.Build != "sha256:abc" {
		t.Fatalf("evidence = %+v", ev)
	}
	raw, _ := json.Marshal(ev.Details)
	if _, err := evidence.Parse(raw, ev.Passed, at); err != nil {
		t.Fatalf("the server would refuse the kit's own evidence: %v", err)
	}
	// what the app answered is not in it
	if strings.Contains(string(raw), "got ") || strings.Contains(string(raw), "marker") {
		t.Errorf("details carry text of the run: %s", raw)
	}
	for _, c := range ev.Details.Checks {
		if c.Status != "pass" && c.Status != "fail" && c.Status != "skipped" {
			t.Errorf("status %q", c.Status)
		}
	}
}

func TestPostEvidence(t *testing.T) {
	var gotAuth, gotPath string
	var gotBody Evidence
	status := http.StatusCreated
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(status)
		if status == http.StatusCreated {
			_, _ = w.Write([]byte(`{"id": 7}`))
			return
		}
		_, _ = w.Write([]byte(`{"detail": "details.app must be an app slug"}`))
	}))
	defer srv.Close()
	ev := Evidence{Kind: "app-conformance", Passed: true}
	id, err := PostEvidence(context.Background(), nil, srv.URL+"/", "tok", ev)
	if err != nil || id != 7 || gotAuth != "Bearer tok" || gotPath != "/admin/v1/evidence" || gotBody.Kind != "app-conformance" {
		t.Fatalf("id=%d err=%v auth=%q path=%q body=%+v", id, err, gotAuth, gotPath, gotBody)
	}
	status = http.StatusUnprocessableEntity
	if _, err := PostEvidence(context.Background(), nil, srv.URL, "tok", ev); err == nil ||
		!strings.Contains(err.Error(), "422") || !strings.Contains(err.Error(), "app slug") {
		t.Fatalf("err = %v", err)
	}
}
