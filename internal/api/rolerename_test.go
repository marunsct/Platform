package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// A rename changes the role of every grant, so each gets a new version and an event: a grant event that predates the
// rename and arrives late then loses to it, and a snapshot repairs what an app already stored (contract §5).
func TestRoleRenameVersionsGrantsAndEmitsEvents(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/secrets", map[string]any{"label": "backend"})
	df := appClient{t: t, srv: srv, clientID: "devflow", pass: sec["secret"].(string)}
	op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/roles",
		map[string]any{"name": "auditor", "permissions": []string{"run.start"}})

	// an active grant in one tenant and a revoked one in another
	type held struct {
		tid, id string
		owner   client
		before  float64
	}
	var grants []held
	for _, slug := range []string{"acme", "globex"} {
		owner := client{t: t, srv: srv, user: ids.New()}
		tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": slug})["id"].(string)
		owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/devflow", nil)
		g := owner.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/grants",
			map[string]any{"app": "devflow", "user_id": owner.user, "role": "auditor"})
		grants = append(grants, held{tid, g["id"].(string), owner, g["version"].(float64)})
	}
	grants[1].owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+grants[1].tid+"/grants/"+grants[1].id, nil)
	_, page := df.get("/v1/apps/devflow/changes?limit=1000")
	cursor := page["next_cursor"].(string)

	renamed := op.must(http.StatusOK, "PATCH", "/admin/v1/apps/devflow/roles/auditor", map[string]any{"name": "reviewer"})

	_, page = df.get("/v1/apps/devflow/changes?cursor=" + cursor)
	events := map[string]map[string]any{}
	for _, it := range page["items"].([]any) {
		e := it.(map[string]any)
		if e["type"] == "matura.grant.updated" {
			g := e["data"].(map[string]any)["grant"].(map[string]any)
			if e["data"].(map[string]any)["version"].(float64) != g["version"] || e["tenantid"] != g["tenant_id"] {
				t.Errorf("envelope and grant disagree: %v", e)
			}
			events[g["id"].(string)] = g
		}
	}
	for i, want := range []string{"active", "revoked"} {
		h := grants[i]
		g := events[h.id]
		if g == nil {
			t.Fatalf("no grant.updated for the %s grant: %v", want, feedTypes(page["items"].([]any)))
		}
		if g["role"] != "reviewer" || g["status"] != want || g["version"].(float64) <= renamed["version"].(float64) {
			t.Errorf("%s grant event: %v (rename version %v)", want, g, renamed["version"])
		}
		_, snap := df.get("/v1/apps/devflow/snapshot?tenant=" + h.tid)
		for _, it := range snap["grants"].([]any) {
			if s := it.(map[string]any); s["id"] == h.id && (s["role"] != "reviewer" || s["version"] != g["version"]) {
				t.Errorf("snapshot of the %s grant: %v", want, s)
			}
		}
		if v := h.owner.must(http.StatusOK, "GET", "/v1/tenants/"+h.tid+"/audit:verify", nil); v["ok"] != true {
			t.Errorf("tenant audit chain: %v", v)
		}
		log := h.owner.must(http.StatusOK, "GET", "/v1/tenants/"+h.tid+"/audit?action=grant.updated", nil)
		if n := len(log["items"].([]any)); n != 1 {
			t.Errorf("%d grant.updated audit events", n)
		}
	}

	// a change that is not a rename touches no grant
	cursor = page["next_cursor"].(string)
	op.must(http.StatusOK, "PATCH", "/admin/v1/apps/devflow/roles/reviewer", map[string]any{"description": "Reviews"})
	_, page = df.get("/v1/apps/devflow/changes?cursor=" + cursor)
	if got := feedTypes(page["items"].([]any)); len(got) != 1 || got[0] != "matura.app.role.updated" {
		t.Errorf("after an edit: %v", got)
	}
}

// A revocation that waits for another change of the same grant (a role rename) must take a version newer than that
// change's, or apps keep the older, active row.
func TestRevokeDuringGrantChangeGetsTheNewerVersion(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	owner := client{t: t, srv: srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/devflow", nil)
	g := owner.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/grants",
		map[string]any{"app": "devflow", "user_id": owner.user, "role": "admin"})

	ctx := context.Background()
	other, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback(ctx) }()
	if _, err := other.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(ctx, `SELECT 1 FROM role_grant WHERE id = $1 FOR UPDATE`, g["id"]); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- st.RevokeGrant(ctx, store.Scope{}, uuidOf(t, tid), uuidOf(t, g["id"].(string)))
	}()
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatal("the revocation never waited for the grant")
		}
	}
	var theirs int64
	if err := other.QueryRow(ctx, `UPDATE role_grant SET version = nextval('matura_version_seq') WHERE id = $1
		RETURNING version`, g["id"]).Scan(&theirs); err != nil {
		t.Fatal(err)
	}
	if err := other.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var mine int64
	var status string
	if err := pool.QueryRow(ctx, `SELECT version, payload->>'status' FROM outbox WHERE type = 'matura.grant.revoked'`).
		Scan(&mine, &status); err != nil {
		t.Fatal(err)
	}
	if mine <= theirs || status != "revoked" {
		t.Fatalf("revocation version %d (%s), the change it waited for had %d", mine, status, theirs)
	}
}
