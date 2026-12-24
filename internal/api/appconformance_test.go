// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/conformance/evidence"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/readiness"
)

// kitDetails is what the conformance kit posts (internal/conformance/evidence), for the app registered as notes.
func kitDetails(failed bool, registered string) map[string]any {
	checks := []map[string]string{{"id": "auth/projects/valid-token", "status": "pass"},
		{"id": "probe/projects/swapped-tenant-list", "status": "pass"}, {"id": "revocation/refused", "status": "skipped"}}
	passed, fail := 2, 0
	if failed {
		checks[1]["status"] = "fail"
		passed, fail = 1, 1
	}
	return map[string]any{"app": "notes", "manifest_hash": "sha256:" + strings.Repeat("ab", 32), "kit_version": "1.1.0",
		"registered_hash": registered, "build": "sha256:0123abcd", "time": time.Now().UTC().Add(-time.Minute).Format(time.RFC3339),
		"checks": checks, "passed": passed, "failed": fail, "skipped": 1}
}

func TestAppConformanceEvidence(t *testing.T) {
	srv := setupInstall(t, prodInstall)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	user := client{t: t, srv: srv, user: ids.New()}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	hash := op.must(http.StatusOK, "GET", "/admin/v1/apps/notes/isolation", nil)["level"].(map[string]any)["manifest_hash"].(string)

	post := func(code int, passed bool, details any) map[string]any {
		t.Helper()
		body := map[string]any{"kind": "app-conformance", "passed": passed}
		if details != nil {
			body["details"] = details
		}
		return op.must(code, "POST", "/admin/v1/evidence", body)
	}
	user.must(http.StatusForbidden, "POST", "/admin/v1/evidence", map[string]any{"kind": "app-conformance", "passed": true,
		"details": kitDetails(false, hash)})

	// the details are validated: what the kit sends is taken, anything else is not
	post(http.StatusUnprocessableEntity, true, nil)
	post(http.StatusUnprocessableEntity, true, map[string]any{"app": "notes"})
	post(http.StatusUnprocessableEntity, true, kitDetails(true, hash))   // failed checks, passed true
	post(http.StatusUnprocessableEntity, false, kitDetails(false, hash)) // no failed check, passed false
	bad := kitDetails(false, hash)
	bad["app"] = "Not A Slug"
	post(http.StatusUnprocessableEntity, true, bad)
	bad = kitDetails(false, hash)
	bad["data"] = map[string]any{"rows": []int{1}}
	post(http.StatusUnprocessableEntity, true, bad)
	bad = kitDetails(false, hash)
	bad["checks"].([]map[string]string)[0]["reason"] = "got 200 and a customer's name"
	post(http.StatusUnprocessableEntity, true, bad)
	bad = kitDetails(false, hash)
	bad["time"] = time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	post(http.StatusUnprocessableEntity, true, bad)
	// review H1: what Matura can check itself is checked: the app exists, the run is for the manifest Matura holds, and
	// it is not an old result posted now
	bad = kitDetails(false, hash)
	bad["app"] = "other-app"
	post(http.StatusUnprocessableEntity, true, bad)
	post(http.StatusConflict, true, kitDetails(false, "sha256:"+strings.Repeat("cd", 32)))
	post(http.StatusConflict, true, kitDetails(false, ""))
	bad = kitDetails(false, hash)
	bad["time"] = time.Now().Add(-7 * time.Hour).UTC().Format(time.RFC3339)
	post(http.StatusUnprocessableEntity, true, bad)

	// a failed run and a passed one are both recorded, newest first, in the installation audit chain
	failed := post(http.StatusCreated, false, kitDetails(true, hash))
	if failed["passed"] != false || failed["kind"] != "app-conformance" || failed["hash"] == "" ||
		failed["details"].(map[string]any)["app"] != "notes" {
		t.Fatalf("recorded: %v", failed)
	}
	post(http.StatusCreated, true, kitDetails(false, hash))
	items := op.must(http.StatusOK, "GET", "/admin/v1/evidence?kind=app-conformance", nil)["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["passed"] != true || items[1].(map[string]any)["passed"] != false {
		t.Fatalf("list newest first: %v", items)
	}
	ev := op.must(http.StatusOK, "GET", "/admin/v1/audit?tenant=installation&action=evidence.app-conformance", nil)["items"].([]any)
	if len(ev) != 2 {
		t.Fatalf("audit events of evidence.app-conformance: %d", len(ev))
	}
	// its own kind does not stand for another: no control reads it
	if got := statuses(t, op.must(http.StatusOK, "GET", "/admin/v1/readiness", nil))["install-restore-test"]; got != "fail" {
		t.Fatalf("install-restore-test after kit evidence: %s", got)
	}

	// the limit of the kind is larger than the others', which stay at 16 KiB
	long := kitDetails(false, hash)
	var many []map[string]string
	for i := 0; i < 1500; i++ {
		many = append(many, map[string]string{"id": fmt.Sprintf("probe/projects/check-%s-%04d", strings.Repeat("x", 20), i),
			"status": "pass"})
	}
	long["checks"], long["passed"], long["skipped"] = many, len(many), 0
	post(http.StatusCreated, true, long)
	op.must(http.StatusUnprocessableEntity, "POST", "/admin/v1/evidence", map[string]any{"kind": "restore-test", "passed": true,
		"details": map[string]any{"text": strings.Repeat("x", 17<<10)}})
}

// Review H1: a kit run sets what customers are told, so a token records one only for the app its scope names. The
// backup script's evidence:write token records restore tests and nothing about an app; a token of the scope
// app-conformance:notes records runs of notes and of no other app; the record says which token recorded it.
func TestAppConformanceEvidenceNeedsTheAppsScope(t *testing.T) {
	srv := setupInstall(t, prodInstall)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	other := map[string]any{}
	for k, v := range notesManifest {
		other[k] = v
	}
	other["slug"], other["client_id"] = "rival", "rival"
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/rival", other)
	hash := op.must(http.StatusOK, "GET", "/admin/v1/apps/notes/isolation", nil)["level"].(map[string]any)["manifest_hash"].(string)
	tokenOf := func(name string, scopes ...string) string {
		out := op.must(http.StatusCreated, "POST", "/admin/v1/operator-tokens", map[string]any{"name": name, "scopes": scopes})
		return out["secret"].(string)
	}
	backup := tokenOf("backup", "evidence:write")
	kit := tokenOf("kit-ci", "app-conformance:notes")
	op.must(http.StatusUnprocessableEntity, "POST", "/admin/v1/operator-tokens", map[string]any{"name": "x",
		"scopes": []string{"app-conformance:Not A Slug"}})

	passing := kitDetails(false, hash)
	passing["kit_version"] = evidence.LevelKitVersion
	passing["checks"], passing["passed"], passing["skipped"] = []map[string]string{{"id": "isolation/note/list-other",
		"status": "pass"}, {"id": "isolation/note/read-other", "status": "pass"}}, 2, 0
	run := map[string]any{"kind": "app-conformance", "passed": true, "details": passing}
	if code, out := withToken(t, srv, backup, "POST", "/admin/v1/evidence", run); code != http.StatusForbidden ||
		out["type"] != "urn:matura:problem:operator-token-scope" {
		t.Fatalf("the backup token recorded a kit run: %d %v", code, out)
	}
	rivalRun := map[string]any{"kind": "app-conformance", "passed": true, "details": func() map[string]any {
		d := kitDetails(false, hash)
		d["app"] = "rival"
		return d
	}()}
	if code, _ := withToken(t, srv, kit, "POST", "/admin/v1/evidence", rivalRun); code != http.StatusForbidden {
		t.Fatalf("the kit token of notes recorded a run of another app: %d", code)
	}
	if code, _ := withToken(t, srv, kit, "POST", "/admin/v1/evidence", map[string]any{"kind": "restore-test",
		"passed": true}); code != http.StatusForbidden {
		t.Fatalf("the kit token recorded a restore test: %d", code)
	}
	if code, out := withToken(t, srv, kit, "POST", "/admin/v1/evidence", run); code != http.StatusCreated {
		t.Fatalf("the kit token of notes: %d %v", code, out)
	}
	if code, _ := withToken(t, srv, backup, "POST", "/admin/v1/evidence", map[string]any{"kind": "restore-test",
		"passed": true}); code != http.StatusCreated {
		t.Fatalf("the backup token: %d", code)
	}
	level := op.must(http.StatusOK, "GET", "/admin/v1/apps/notes/isolation", nil)["level"].(map[string]any)
	probes := level["probes"].(map[string]any)
	if probes["recorded_by"] != `operator token "kit-ci"` || level["label"] != "Verified by probes (reported)" ||
		!strings.Contains(level["line"].(string), "reported") {
		t.Fatalf("level: %v", level)
	}
}

// The kind stays current for 30 days, the window the portal's levels use.
func TestAppConformanceWindow(t *testing.T) {
	if got := readiness.EvidenceKinds["app-conformance"]; got != 30*24*time.Hour {
		t.Fatalf("window = %v", got)
	}
}
