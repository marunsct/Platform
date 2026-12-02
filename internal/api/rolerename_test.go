// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/fga"
	"github.com/marunsct/Platform/internal/fga/fgatest"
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

// waitThenCommit runs request while a transaction that renames devflow's role is open, and commits the rename once
// the request has had time to read the old name.
func duringRename(t *testing.T, pool *pgxpool.Pool, from, to string, request func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE app_role SET name = $2 WHERE name = $1`, from, to); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		request()
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
}

// SCIM group mappings name roles: they follow a rename, or the next reconciliation revokes the grants they made.
func TestRoleRenameKeepsSCIMMappings(t *testing.T) {
	e := setupSCIM(t)
	op := client{t: t, srv: e.srv, user: ids.New(), op: true}
	roles, mappings := "/admin/v1/apps/devflow/roles", "/v1/tenants/"+e.tid+"/scim/group-mappings"
	mapGroup := func(role string) {
		e.owner.must(http.StatusCreated, "POST", mappings,
			map[string]any{"group": "Auditors", "app": "devflow", "role": role})
	}
	// a mapping left behind by a deleted role, whose name the renamed role then takes
	op.must(http.StatusCreated, "POST", roles, map[string]any{"name": "reviewer", "permissions": []string{"run.start"}})
	mapGroup("reviewer")
	op.must(http.StatusNoContent, "DELETE", roles+"/reviewer", nil)
	op.must(http.StatusCreated, "POST", roles, map[string]any{"name": "auditor", "permissions": []string{"run.start"}})
	mapGroup("auditor")
	uid := e.scim.must(http.StatusCreated, "POST", "/Users", map[string]any{"userName": "ana@acme.test"})["id"].(string)
	group := func(name string) {
		e.scim.must(http.StatusCreated, "POST", "/Groups", map[string]any{"displayName": name,
			"members": []any{map[string]any{"value": uid}}})
	}
	group("Auditors")
	grantID := func(role string) string {
		for _, g := range e.owner.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/grants?user_id="+uid, nil)["items"].([]any) {
			if g := g.(map[string]any); g["role"] == role {
				return g["id"].(string)
			}
		}
		t.Fatalf("no %s grant: %v", role, grantedRoles(t, e.owner, e.tid, uid))
		return ""
	}
	before := grantID("auditor")

	op.must(http.StatusOK, "PATCH", roles+"/auditor", map[string]any{"name": "reviewer"})
	got := e.owner.must(http.StatusOK, "GET", mappings, nil)["items"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["role"] != "reviewer" {
		t.Fatalf("mappings after the rename: %v", got)
	}
	group("Others") // any change of the person's groups reconciles their grants
	if after := grantID("reviewer"); after != before {
		t.Fatalf("the managed grant %s was replaced by %s", before, after)
	}
	log := e.owner.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/audit?action=scim.mapping_updated", nil)
	if len(log["items"].([]any)) != 1 {
		t.Errorf("audit: %v", log)
	}
}

func TestSCIMMappingDuringRename(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	owner := client{t: t, srv: srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/devflow", nil)
	duringRename(t, pool, "operator", "runner", func() {
		code, out := owner.do("POST", "/v1/tenants/"+tid+"/scim/group-mappings",
			map[string]any{"group": "Ops", "app": "devflow", "role": "operator"})
		if code != http.StatusUnprocessableEntity {
			t.Errorf("a mapping to the old name: %d %v", code, out)
		}
	})
}

// Pending invitations name the app roles to grant on acceptance: they follow a rename, or the person joins without
// the role they were invited with.
func TestRoleRenameKeepsInvitedRoles(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	owner := client{t: t, srv: srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	for _, app := range []string{"devflow", "notes"} {
		owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/"+app, nil)
	}
	// a role of the same name in another app stays
	for _, app := range []string{"devflow", "notes"} {
		op.must(http.StatusCreated, "POST", "/admin/v1/apps/"+app+"/roles",
			map[string]any{"name": "auditor", "permissions": []string{}})
	}
	base := "/v1/tenants/" + tid + "/invitations"
	invite := func(c client) (id, token string) {
		inv := owner.must(http.StatusCreated, "POST", base, map[string]any{"email": emailOf(c), "app_roles": []any{
			map[string]any{"app": "devflow", "role": "auditor"}, map[string]any{"app": "notes", "role": "auditor"}}})
		return inv["id"].(string), tokenOf(t, inv["accept_url"].(string))
	}
	roles := func(id string) string {
		for _, it := range owner.must(http.StatusOK, "GET", base, nil)["items"].([]any) {
			if inv := it.(map[string]any); inv["id"] == id {
				var out []string
				for _, r := range inv["app_roles"].([]any) {
					out = append(out, r.(map[string]any)["app"].(string)+":"+r.(map[string]any)["role"].(string))
				}
				return strings.Join(out, " ")
			}
		}
		return "not listed"
	}
	ana := client{t: t, srv: srv, user: ids.New()}
	bo := client{t: t, srv: srv, user: ids.New()}
	cy := client{t: t, srv: srv, user: ids.New()}
	pending, token := invite(ana)
	lapsed, _ := invite(bo)
	expire(t, pool, lapsed)
	revoked, _ := invite(cy)
	owner.must(http.StatusNoContent, "DELETE", base+"/"+revoked, nil)

	op.must(http.StatusOK, "PATCH", "/admin/v1/apps/devflow/roles/auditor", map[string]any{"name": "reviewer"})
	for id, want := range map[string]string{
		pending: "devflow:reviewer notes:auditor",
		lapsed:  "devflow:reviewer notes:auditor", // it can be resent
		revoked: "devflow:auditor notes:auditor",  // history
	} {
		if got := roles(id); got != want {
			t.Errorf("invitation roles %q, want %q", got, want)
		}
	}
	ana.must(http.StatusOK, "POST", "/v1/invitations:accept", map[string]any{"token": token})
	got := grantedRoles(t, owner, tid, ana.user.String())
	if want := []string{"devflow:reviewer", "notes:auditor"}; !slices.Equal(got, want) {
		t.Errorf("grants after acceptance: %v, want %v", got, want)
	}

	duringRename(t, pool, "reviewer", "checker", func() {
		code, out := owner.do("POST", base, map[string]any{"email": "dee@example.test",
			"app_roles": []any{map[string]any{"app": "devflow", "role": "reviewer"}}})
		if code != http.StatusUnprocessableEntity {
			t.Errorf("an invitation to the old name: %d %v", code, out)
		}
	})
}

// The permissions sync reads renames from the outbox, perhaps after later ones happened: after A to B to C only the
// tuple under C may be left.
func TestRoleRenamesLeaveNoTuplesBehind(t *testing.T) {
	// syncAt says after which steps the syncer runs; it always runs at the end.
	for name, syncAt := range map[string]map[string]bool{
		"sync before the renames":    {"granted": true},
		"nothing synced until later": {},
		"sync between the renames":   {"granted": true, "first rename": true},
	} {
		t.Run(name, func(t *testing.T) {
			fake := fgatest.New(t)
			srv, _, syncer := setupAccess(t, fake.URL)
			round := func(step string) {
				if syncAt[step] || step == "end" {
					if err := syncer.Round(context.Background()); err != nil {
						t.Fatalf("sync after %s: %v", step, err)
					}
				}
			}
			op := client{t: t, srv: srv, user: ids.New(), op: true}
			op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
			owner := client{t: t, srv: srv, user: ids.New()}
			tid := owner.must(http.StatusCreated, "POST", "/v1/tenants",
				map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
			owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/devflow", nil)
			roles := "/admin/v1/apps/devflow/roles"
			grants := "/v1/tenants/" + tid + "/grants"
			for _, r := range []string{"alpha", "gone"} {
				op.must(http.StatusCreated, "POST", roles, map[string]any{"name": r, "permissions": []string{"run.start"}})
			}
			if err := syncer.Round(context.Background()); err != nil { // the first run writes current facts
				t.Fatal(err)
			}
			grant := func(role string) string {
				return owner.must(http.StatusCreated, "POST", grants,
					map[string]any{"app": "devflow", "user_id": owner.user, "role": role})["id"].(string)
			}
			grant("alpha")
			revoked := grant("gone")
			round("granted")
			op.must(http.StatusOK, "PATCH", roles+"/alpha", map[string]any{"name": "beta"})
			op.must(http.StatusOK, "PATCH", roles+"/gone", map[string]any{"name": "gone2"})
			round("first rename")
			owner.must(http.StatusNoContent, "DELETE", grants+"/"+revoked, nil)
			op.must(http.StatusOK, "PATCH", roles+"/beta", map[string]any{"name": "gamma"})
			op.must(http.StatusOK, "PATCH", roles+"/gone2", map[string]any{"name": "gone3"})
			round("end")

			tenant := uuid.MustParse(tid)
			for role, want := range map[string]bool{"alpha": false, "beta": false, "gamma": true,
				"gone": false, "gone2": false, "gone3": false} {
				if got := fake.Has(fga.UserSubject(tenant, owner.user), "assignee",
					fga.RoleObject(tenant, "devflow", role, nil)); got != want {
					t.Errorf("tuple under %s: %v, want %v (%v)", role, got, want, fake.Tuples())
				}
			}
		})
	}
}

// A member change locks its tenant (or only the tenant's audit chain) before it reaches the grants. A rename locks
// grants and audit chains, so it must give way: neither side may be refused as a deadlock.
func TestRoleRenameDoesNotDeadlockWithTenantChanges(t *testing.T) {
	const (
		tenantLock = `SELECT 1 FROM tenant WHERE id = $1 FOR UPDATE`
		chainLock  = `SELECT 1 FROM audit_chain WHERE chain = $1 FOR UPDATE`
		grantLock  = `SELECT 1 FROM role_grant WHERE tenant_id = $1 FOR UPDATE`
		inviteLock = `SELECT 1 FROM invitation WHERE tenant_id = $1 FOR UPDATE`
	)
	// each change takes its locks in this order, the rename starting after all but the last
	for name, locks := range map[string][]string{
		"member removal":        {tenantLock, chainLock, grantLock},
		"audited grant change":  {chainLock, grantLock},
		"invitation acceptance": {inviteLock, tenantLock, chainLock},
		"invitation revocation": {inviteLock, chainLock},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _, _, pool := setupPool(t)
			op := client{t: t, srv: srv, user: ids.New(), op: true}
			op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
			owner := client{t: t, srv: srv, user: ids.New()}
			tid := owner.must(http.StatusCreated, "POST", "/v1/tenants",
				map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
			owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/devflow", nil)
			owner.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/grants",
				map[string]any{"app": "devflow", "user_id": owner.user, "role": "admin"})
			owner.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/invitations", map[string]any{
				"email": "dee@example.test", "app_roles": []any{map[string]any{"app": "devflow", "role": "admin"}}})

			ctx := context.Background()
			change, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = change.Rollback(ctx) }()
			if _, err := change.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
				t.Fatal(err)
			}
			lock := func(q string) error { _, err := change.Exec(ctx, q, tid); return err }
			for _, q := range locks[:len(locks)-1] {
				if err := lock(q); err != nil {
					t.Fatal(err)
				}
			}
			type answer struct {
				code int
				body map[string]any
			}
			renamed := make(chan answer, 1)
			go func() {
				code, body := op.do("PATCH", "/admin/v1/apps/devflow/roles/admin", map[string]any{"name": "chief"})
				renamed <- answer{code, body}
			}()
			time.Sleep(500 * time.Millisecond)
			if err := lock(locks[len(locks)-1]); err != nil {
				t.Errorf("the tenant's change: %v", err)
			} else if err := change.Commit(ctx); err != nil {
				t.Errorf("committing the tenant's change: %v", err)
			}
			_ = change.Rollback(ctx)
			if a := <-renamed; a.code != http.StatusOK {
				t.Errorf("the rename: %d %v", a.code, a.body)
			}
		})
	}
}

// A change that never lets go ends the rename with a conflict, and leaves the role as it was.
func TestRoleRenameGivesUpOnBusyGrants(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	ctx := context.Background()
	held, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(ctx) }()
	// the installation's audit chain, which every rename writes
	if _, err := held.Exec(ctx, `SELECT 1 FROM audit_chain WHERE chain = $1 FOR UPDATE`, uuid.Nil); err != nil {
		t.Fatal(err)
	}
	op.must(http.StatusConflict, "PATCH", "/admin/v1/apps/devflow/roles/admin", map[string]any{"name": "chief"})
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	op.must(http.StatusOK, "PATCH", "/admin/v1/apps/devflow/roles/admin", map[string]any{"name": "chief"})
}
