// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// TestPortalChecks: one refusal per rule of the branding and of an organisation's own portal's addresses
// (docs/review/2026-11-30-portals-roles-linking.md §1.2, §1.3).
func TestPortalChecks(t *testing.T) {
	png := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("\x89PNG...."))
	big := "data:image/png;base64," + base64.StdEncoding.EncodeToString(make([]byte, store.MaxPortalLogo+1))
	for logo, ok := range map[string]bool{
		png: true,
		"data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte("<svg/>")): true,
		"data:image/webp;base64," + base64.StdEncoding.EncodeToString([]byte("RIFF")):      true,
		big:                                  false,
		"data:image/gif;base64,R0lGOD":       false,
		"data:text/html;base64,PHNjcmlwdD4=": false,
		"data:image/png,rawbytes":            false,
		"data:image/png;base64,***":          false,
		"data:image/png;base64,":             false,
		"https://example.test/logo.png":      false,
		"javascript:alert(1)":                false,
		"DATA:image/png;base64,AAAA":         false,
		"data:image/PNG;base64," + png[len("data:image/png;base64,"):]: false,
	} {
		if err := store.CheckPortalLogo(logo); (err == nil) != ok {
			t.Errorf("logo %.40q: %v, want ok=%v", logo, err, ok)
		}
	}
	for accent, ok := range map[string]bool{
		"#2563eb": true, "#0d7d72": true, "#c2410c": true, "#1d6fd8": true,
		"#0f766e": false, "#be185d": false, // too dark against the dark theme
		"#ffffff": false, "#fafafa": false, "#000000": false, "#111111": false, // too little contrast on one side
		"#2563EB": false, "2563eb": false, "#2563e": false, "#2563ebff": false, "#zzzzzz": false, "red": false,
		"#2563eb;background:url(x)": false, "": false,
	} {
		if err := store.CheckPortalAccent(accent); (err == nil) != ok {
			t.Errorf("accent %q: %v, want ok=%v", accent, err, ok)
		}
	}
	for welcome, ok := range map[string]bool{
		"Welcome to Acme": true, strings.Repeat("é", store.MaxPortalWelcome): true,
		strings.Repeat("a", store.MaxPortalWelcome+1): false, "two\nlines": false, "tab\there": false, "   ": false,
		"bad \xff utf-8": false,
	} {
		if err := store.CheckPortalWelcome(welcome); (err == nil) != ok {
			t.Errorf("welcome %q: %v, want ok=%v", welcome, err, ok)
		}
	}
	for u, ok := range map[string]bool{
		"https://help.acme.test/portal": true, "mailto:help@acme.test": true,
		"http://help.acme.test": false, "javascript:alert(1)": false, "data:text/html,x": false,
		"https://user@help.acme.test": false, "mailto:nobody": false, "https://": false,
		"https://help.acme.test/" + strings.Repeat("a", store.MaxPortalURL): false,
		"https://help.acme.test/\"><script>":                                false, "//help.acme.test": false,
	} {
		if err := store.CheckPortalSupportURL(u); (err == nil) != ok {
			t.Errorf("support_url %q: %v, want ok=%v", u, err, ok)
		}
	}

	good := store.PortalAddresses{ExternalURL: "https://www.acme.test/apps",
		RedirectURIs:   []string{"https://www.acme.test/auth/callback", "https://portal.acme.test:8443/cb"},
		PostLogoutURIs: []string{"https://www.acme.test/"}, ClientKind: store.PortalConfidential}
	origins, err := good.Check()
	if err != nil || strings.Join(origins, " ") != "https://portal.acme.test:8443 https://www.acme.test" {
		t.Fatalf("good addresses: %v %v", origins, err)
	}
	local := store.PortalAddresses{ExternalURL: "http://www.localhost/apps",
		RedirectURIs: []string{"http://localhost:5173/cb", "http://127.0.0.1/cb", "http://[::1]:80/cb"},
		ClientKind:   store.PortalPublic}
	if origins, err := local.Check(); err != nil || strings.Join(origins, " ") !=
		"http://127.0.0.1 http://[::1] http://localhost:5173 http://www.localhost" {
		t.Errorf("local addresses: %v %v", origins, err)
	}
	if origins, err := (store.PortalAddresses{ExternalURL: "https://WWW.Acme.TEST:443/x",
		RedirectURIs: []string{"https://www.acme.test/cb"}, ClientKind: store.PortalPublic}).Check(); err != nil ||
		len(origins) != 1 || origins[0] != "https://www.acme.test" {
		t.Errorf("default port and case: %v %v", origins, err)
	}
	for name, mod := range map[string]func(*store.PortalAddresses){
		"wildcard redirect":       func(a *store.PortalAddresses) { a.RedirectURIs = []string{"https://www.acme.test/*"} },
		"wildcard host":           func(a *store.PortalAddresses) { a.RedirectURIs = []string{"https://*.acme.test/cb"} },
		"http on a public host":   func(a *store.PortalAddresses) { a.ExternalURL = "http://www.acme.test/apps" },
		"http redirect":           func(a *store.PortalAddresses) { a.RedirectURIs = []string{"http://evil.test/cb"} },
		"localhost lookalike":     func(a *store.PortalAddresses) { a.RedirectURIs = []string{"http://localhost.evil.test/cb"} },
		"user name":               func(a *store.PortalAddresses) { a.ExternalURL = "https://me@www.acme.test/apps" },
		"fragment":                func(a *store.PortalAddresses) { a.RedirectURIs = []string{"https://www.acme.test/cb#x"} },
		"relative":                func(a *store.PortalAddresses) { a.ExternalURL = "/apps" },
		"no host":                 func(a *store.PortalAddresses) { a.ExternalURL = "https:///apps" },
		"javascript":              func(a *store.PortalAddresses) { a.ExternalURL = "javascript:alert(1)" },
		"custom scheme":           func(a *store.PortalAddresses) { a.RedirectURIs = []string{"myapp://cb"} },
		"no redirect":             func(a *store.PortalAddresses) { a.RedirectURIs = nil },
		"six redirects":           func(a *store.PortalAddresses) { a.RedirectURIs = make([]string, 6) },
		"six post-logout":         func(a *store.PortalAddresses) { a.PostLogoutURIs = make([]string, 6) },
		"twice":                   func(a *store.PortalAddresses) { a.RedirectURIs = []string{good.RedirectURIs[0], good.RedirectURIs[0]} },
		"separator":               func(a *store.PortalAddresses) { a.PostLogoutURIs = []string{"https://www.acme.test/a##b"} },
		"no client kind":          func(a *store.PortalAddresses) { a.ClientKind = "" },
		"bearer-only client kind": func(a *store.PortalAddresses) { a.ClientKind = "bearer" },
		"too long": func(a *store.PortalAddresses) {
			a.ExternalURL = "https://www.acme.test/" + strings.Repeat("a", store.MaxPortalURL)
		},
		"empty post-logout": func(a *store.PortalAddresses) { a.PostLogoutURIs = []string{""} },
		"plus":              func(a *store.PortalAddresses) { a.PostLogoutURIs = []string{"+"} },
	} {
		a := good
		a.RedirectURIs, a.PostLogoutURIs = append([]string(nil), good.RedirectURIs...), append([]string(nil), good.PostLogoutURIs...)
		mod(&a)
		var inv *store.InvalidError
		if _, err := a.Check(); !errors.As(err, &inv) {
			t.Errorf("%s: %v, want refused", name, err)
		}
	}
}

// connectPortal stores an organisation's own portal as connected, as the API does after making its client.
func connectPortal(t *testing.T, st *store.Store, owner uuid.UUID, tid uuid.UUID) string {
	t.Helper()
	clientID := store.PortalClientID(tid)
	_, err := st.WithTenantPortal(ctx, store.Scope{UserID: owner}, tid, 0,
		func(cur store.TenantPortal, isOwner bool) (store.PortalChange, error) {
			if !isOwner {
				t.Error("the owner is not an owner")
			}
			next := cur
			u, kind, uuid := "https://www.acme.test/apps", store.PortalPublic, "kc-"+tid.String()
			next.Mode, next.ExternalURL, next.ClientKind = store.PortalExternal, &u, &kind
			next.RedirectURIs, next.Origins = []string{"https://www.acme.test/cb"}, []string{"https://www.acme.test"}
			next.ClientID, next.ClientUUID = &clientID, &uuid
			return store.PortalChange{Next: &next}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	return clientID
}

// TestPortalTokenContext: a token of an organisation's own portal client is for that organisation whatever is asked,
// and only for its active members, with no app roles and the client as audience (§1.3).
func TestPortalTokenContext(t *testing.T) {
	st, _ := setup(t)
	a := user(t, st, "a@acme.test")
	b := user(t, st, "b@acme.test")
	c := user(t, st, "c@globex.test")
	acme := tenant(t, st, a, "acme")
	globex := tenant(t, st, c, "globex")
	if _, err := st.AddMember(ctx, store.Scope{UserID: a}, acme.ID, b, "member"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddMember(ctx, store.Scope{UserID: c}, globex.ID, b, "member"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyManifest(ctx, store.Scope{Operator: true}, devflow, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnableApp(ctx, store.Scope{UserID: a}, acme.ID, "devflow"); err != nil {
		t.Fatal(err)
	}
	clientID := store.PortalClientID(acme.ID)
	profile := func(id uuid.UUID) store.UserProfile { return store.UserProfile{ID: id} }
	refused := func(name string, err error, code string) {
		t.Helper()
		var r *store.TokenRefusal
		if !errors.As(err, &r) || r.Code != code {
			t.Errorf("%s: %v, want %s", name, err, code)
		}
	}
	// before it is connected the client id is nobody's: the app path says so
	_, err := st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: clientID})
	refused("not registered", err, "unknown_client")

	connectPortal(t, st, a, acme.ID)
	for _, asked := range []string{"", "globex", globex.ID.String(), store.TenantChoose} {
		out, err := st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: clientID, Tenant: asked})
		if err != nil {
			t.Fatalf("member, asking %q: %v", asked, err)
		}
		if out.TenantID == nil || *out.TenantID != acme.ID || out.TenantSlug != "acme" || out.Audience != clientID ||
			len(out.Roles) != 0 || len(out.Perms) != 0 || out.PermsRef != "" || out.Kind != "human" ||
			strings.Join(out.TenantRoles, ",") != "member" || out.Versions["t"] == 0 || out.Versions["m"] == 0 {
			t.Errorf("member, asking %q: %+v", asked, out)
		}
	}
	// the owner holds the app's owner role, and still has no app role in a portal's token
	if out, err := st.TokenContextFor(ctx, store.TokenRequest{User: profile(a), ClientID: clientID}); err != nil ||
		len(out.Roles) != 0 || strings.Join(out.TenantRoles, ",") != "owner" {
		t.Errorf("owner: %+v %v", out, err)
	}
	// not a member, someone Matura has never seen, an unknown client with the prefix
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(c), ClientID: clientID})
	refused("non-member", err, "not_a_member")
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(uuid.New()), ClientID: clientID})
	refused("unknown person", err, "not_a_member")
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: store.PortalClientID(globex.ID)})
	refused("another organisation's portal, not registered", err, "unknown_client")

	// second factor and session limits
	if _, err := st.PutSecurityPolicy(ctx, store.Scope{UserID: a}, acme.ID, store.SecurityPolicy{RequireMFA: true,
		SessionMaxAge: ptr(3600)}, 0); err != nil {
		t.Fatal(err)
	}
	one, two := 1, 2
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: clientID, ACRLevel: &one})
	refused("no second factor", err, "mfa_required")
	if _, err := st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: clientID, ACRLevel: &two}); err != nil {
		t.Errorf("second factor: %v", err)
	}
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: clientID, ACRLevel: &two,
		SessionStarted: time.Now().Add(-2 * time.Hour)})
	refused("old session", err, "session_expired")
	if _, err := st.PutSecurityPolicy(ctx, store.Scope{UserID: a}, acme.ID, store.SecurityPolicy{}, 0); err != nil {
		t.Fatal(err)
	}

	// a deactivated member, then a deactivated account
	deactivated, active := "deactivated", "active"
	if _, err := st.UpdateMember(ctx, store.Scope{UserID: a}, acme.ID, b, store.MemberPatch{Status: &deactivated}); err != nil {
		t.Fatal(err)
	}
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: clientID})
	refused("deactivated member", err, "not_a_member")
	if _, err := st.UpdateMember(ctx, store.Scope{UserID: a}, acme.ID, b, store.MemberPatch{Status: &active}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetUserStatus(ctx, store.Scope{Operator: true}, b, "deactivated"); err != nil {
		t.Fatal(err)
	}
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: clientID})
	refused("deactivated account", err, "user_inactive")
	if _, err := st.SetUserStatus(ctx, store.Scope{Operator: true}, b, "active"); err != nil {
		t.Fatal(err)
	}

	// the plan, the installation, a suspended organisation
	if _, err := st.SetTenantPlan(ctx, store.Scope{Operator: true}, acme.ID, "",
		json.RawMessage(`{"features":{"external_portal":false}}`)); err != nil {
		t.Fatal(err)
	}
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: clientID})
	refused("plan without it", err, "portal_disconnected")
	if _, err := st.SetTenantPlan(ctx, store.Scope{Operator: true}, acme.ID, "", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	st.SetExternalPortals(false)
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: clientID})
	refused("installation without them", err, "portal_disconnected")
	st.SetExternalPortals(true)
	if _, err := st.ChangeTenantStatus(ctx, store.Scope{Operator: true}, acme.ID,
		store.TenantAction{Do: "suspend", Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: clientID})
	refused("suspended", err, "tenant_suspended")
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(c), ClientID: clientID})
	refused("non-member of a suspended organisation", err, "not_a_member")
	if _, err := st.ChangeTenantStatus(ctx, store.Scope{Operator: true}, acme.ID, store.TenantAction{Do: "resume"}); err != nil {
		t.Fatal(err)
	}

	// disconnected
	if _, err := st.WithTenantPortal(ctx, store.Scope{UserID: a}, acme.ID, 0,
		func(cur store.TenantPortal, _ bool) (store.PortalChange, error) {
			next := cur
			next.Mode = store.PortalBuiltin
			return store.PortalChange{Next: &next}, nil
		}); err != nil {
		t.Fatal(err)
	}
	_, err = st.TokenContextFor(ctx, store.TokenRequest{User: profile(b), ClientID: clientID})
	refused("disconnected", err, "portal_disconnected")
}

func ptr[T any](v T) *T { return &v }

// TestTenantPortalStore: settings are read per tenant, versioned, owner-checked, exported without the client's
// internal id, and the portal of a deleted organisation is removed.
func TestTenantPortalStore(t *testing.T) {
	st, _ := setup(t)
	a := user(t, st, "a@acme.test")
	b := user(t, st, "b@acme.test")
	c := user(t, st, "c@globex.test")
	acme := tenant(t, st, a, "acme")
	globex := tenant(t, st, c, "globex")
	if _, err := st.AddMember(ctx, store.Scope{UserID: a}, acme.ID, b, "admin"); err != nil {
		t.Fatal(err)
	}
	p, err := st.GetTenantPortal(ctx, store.Scope{UserID: b}, acme.ID)
	if err != nil || p.Mode != store.PortalBuiltin || p.Version != 0 || p.Address != "/portal/o/acme" || !p.PlanAllows ||
		p.UpdatedAt != nil || p.RedirectURIs == nil {
		t.Fatalf("never changed: %+v %v", p, err)
	}
	// (whether the caller may read or change a tenant's portal at all is the API's tenantAccess, as for every
	// tenant setting; the API's tests cover another organisation's people)
	// the admin is not an owner; a stale version is refused before anything is decided
	accent := "#2563eb"
	out, err := st.WithTenantPortal(ctx, store.Scope{UserID: b}, acme.ID, 0,
		func(cur store.TenantPortal, owner bool) (store.PortalChange, error) {
			if owner {
				t.Error("an admin counted as owner")
			}
			next := cur
			next.Accent = &accent
			return store.PortalChange{Next: &next, Audit: []store.PortalAudit{{Action: "tenant.portal.updated",
				Data: map[string]any{"changed": []string{"accent"}}}}}, nil
		})
	if err != nil || out.Version == 0 || out.Accent == nil || *out.Accent != accent {
		t.Fatalf("branding: %+v %v", out, err)
	}
	if _, err := st.WithTenantPortal(ctx, store.Scope{UserID: a}, acme.ID, out.Version+1,
		func(store.TenantPortal, bool) (store.PortalChange, error) {
			t.Error("keep ran with a stale version")
			return store.PortalChange{}, nil
		}); !errors.Is(err, store.ErrVersion) {
		t.Errorf("stale version: %v", err)
	}
	// globex's owner is no owner of acme
	if _, err := st.WithTenantPortal(ctx, store.Scope{UserID: c}, acme.ID, 0,
		func(_ store.TenantPortal, owner bool) (store.PortalChange, error) {
			if owner {
				t.Error("globex's owner counted as acme's owner")
			}
			return store.PortalChange{}, nil
		}); err != nil {
		t.Error(err)
	}
	// a keep that fails stores nothing
	if _, err := st.WithTenantPortal(ctx, store.Scope{UserID: a}, acme.ID, 0,
		func(cur store.TenantPortal, _ bool) (store.PortalChange, error) {
			return store.PortalChange{}, errors.New("keycloak said no")
		}); err == nil {
		t.Error("the failing keep's error was lost")
	}
	clientID := connectPortal(t, st, a, acme.ID)

	// the lookups by client id, by origin and for the lists of organisations
	pc, err := st.PortalOfClient(ctx, clientID)
	if err != nil || pc.TenantID != acme.ID || pc.Slug != "acme" || !pc.Connected || !pc.PlanAllows ||
		strings.Join(pc.Origins, " ") != "https://www.acme.test" {
		t.Errorf("by client id: %+v %v", pc, err)
	}
	for _, id := range []string{"matura-portal-nope", store.PortalClientID(globex.ID), "devflow", ""} {
		if _, err := st.PortalOfClient(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("by client id %q: %v", id, err)
		}
	}
	if origins, err := st.PortalOrigins(ctx); err != nil || strings.Join(origins, " ") != "https://www.acme.test" {
		t.Errorf("origins: %v %v", origins, err)
	}
	if places, err := st.ExternalPortalPlaces(ctx, []uuid.UUID{acme.ID, globex.ID}); err != nil || len(places) != 0 {
		t.Errorf("places before send_members: %v %v", places, err)
	}
	if _, err := st.WithTenantPortal(ctx, store.Scope{UserID: a}, acme.ID, 0,
		func(cur store.TenantPortal, _ bool) (store.PortalChange, error) {
			next := cur
			next.SendMembers = true
			return store.PortalChange{Next: &next}, nil
		}); err != nil {
		t.Fatal(err)
	}
	if places, err := st.ExternalPortalPlaces(ctx, []uuid.UUID{acme.ID, globex.ID}); err != nil || len(places) != 1 ||
		places[acme.ID] != "https://www.acme.test/apps" {
		t.Errorf("places: %v %v", places, err)
	}
	if org, err := st.PortalOrganisation(ctx, "acme"); err != nil || org.ID != acme.ID {
		t.Errorf("by name: %v %v", org, err)
	}
	if org, err := st.PortalOrganisation(ctx, acme.ID.String()); err != nil || org.ID != acme.ID {
		t.Errorf("by id: %v %v", org, err)
	}
	if _, err := st.PortalOrganisation(ctx, "nothing"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown name: %v", err)
	}
	// a suspended organisation's origins are not answered
	if _, err := st.ChangeTenantStatus(ctx, store.Scope{Operator: true}, acme.ID,
		store.TenantAction{Do: "suspend", Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	if origins, err := st.PortalOrigins(ctx); err != nil || len(origins) != 0 {
		t.Errorf("origins of a suspended organisation: %v %v", origins, err)
	}
	if _, err := st.ChangeTenantStatus(ctx, store.Scope{Operator: true}, acme.ID, store.TenantAction{Do: "resume"}); err != nil {
		t.Fatal(err)
	}

	// the export, without the client's internal id
	bundle, err := st.BuildTenantBundle(ctx, acme.ID, uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	checkPortalExport(t, bundle)
	if bundle, err := st.BuildTenantBundle(ctx, globex.ID, uuid.New()); err != nil ||
		strings.Contains(string(bundle), `"portal"`) {
		t.Errorf("an organisation that never changed its portal exports one: %v", err)
	}

	// nothing to remove until the organisation is deleted
	if due, err := st.PortalsToRemove(ctx); err != nil || len(due) != 0 {
		t.Errorf("removals before deletion: %v %v", due, err)
	}
}

func checkPortalExport(t *testing.T, bundle []byte) {
	t.Helper()
	var b struct {
		Portal map[string]any `json:"portal"`
	}
	if err := json.Unmarshal(bundle, &b); err != nil {
		t.Fatal(err)
	}
	if b.Portal == nil || b.Portal["address"] != "/portal/o/acme" || b.Portal["client_id"] == nil {
		t.Errorf("export: %v", b.Portal)
	}
	if strings.Contains(string(bundle), "kc-") {
		t.Error("the export holds the client's internal id")
	}
}

// TestPortalOfADeletedTenantIsRemoved: once an organisation is deleted, its portal is listed for the purger, which
// removes its client and then the row; nothing of another organisation's portal changes.
func TestPortalOfADeletedTenantIsRemoved(t *testing.T) {
	db, su := isolationDB(t)
	st := store.New(db)
	a := user(t, st, "a@acme.test")
	c := user(t, st, "c@globex.test")
	acme := tenant(t, st, a, "acme")
	globex := tenant(t, st, c, "globex")
	connectPortal(t, st, a, acme.ID)
	connectPortal(t, st, c, globex.ID)
	if _, err := su.Exec(ctx, `UPDATE tenant SET status = 'deleted' WHERE id = $1`, acme.ID); err != nil {
		t.Fatal(err)
	}
	due, err := st.PortalsToRemove(ctx)
	if err != nil || len(due) != 1 || due[0].TenantID != acme.ID || due[0].ClientUUID != "kc-"+acme.ID.String() {
		t.Fatalf("to remove: %+v %v", due, err)
	}
	// a deleted organisation's portal answers nothing
	if _, err := st.PortalOfClient(ctx, store.PortalClientID(acme.ID)); err != nil {
		t.Fatal(err) // still found by client id: the API and the token context refuse it by the tenant's status
	}
	if origins, err := st.PortalOrigins(ctx); err != nil || strings.Join(origins, " ") != "https://www.acme.test" {
		t.Errorf("origins: %v %v", origins, err) // globex's: both portals were registered with the same address
	}
	if err := st.PortalRemoved(ctx, acme.ID); err != nil {
		t.Fatal(err)
	}
	// globex is not deleted: removing it does nothing
	if err := st.PortalRemoved(ctx, globex.ID); err != nil {
		t.Fatal(err)
	}
	var left []uuid.UUID
	rows, err := su.Query(ctx, `SELECT tenant_id FROM tenant_portal`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id uuid.UUID
		_ = rows.Scan(&id)
		left = append(left, id)
	}
	rows.Close()
	if len(left) != 1 || left[0] != globex.ID {
		t.Errorf("portals left: %v", left)
	}
	var n int
	if err := su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE tenant_id = $1
		AND action = 'tenant.portal.external.removed'`, acme.ID).Scan(&n); err != nil || n != 1 {
		t.Errorf("removal recorded %d times: %v", n, err)
	}
	if due, err := st.PortalsToRemove(ctx); err != nil || len(due) != 0 {
		t.Errorf("still to remove: %v %v", due, err)
	}
}
