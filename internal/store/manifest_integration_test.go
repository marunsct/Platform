// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// integrationManifest is a manifest with the given extra top-level members, as JSON text.
func integrationManifest(t *testing.T, extra string) (store.Manifest, error) {
	t.Helper()
	var m store.Manifest
	raw := `{"slug":"notes","auth":{},"roles":[{"name":"user","permissions":["a.b"]}],"default_role":"user"` + extra + `}`
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m, m.Normalize()
}

func TestManifestIntegrationProfile(t *testing.T) {
	for _, p := range store.Profiles {
		extra := `,"integration":{"profile":"` + p + `"}`
		if p == store.ProfilePlacement {
			extra += `,"tenancy":{"modes":["shared","schema"],"managers":["platform"]}`
		}
		m, err := integrationManifest(t, extra)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		v := m.IntegrationView()
		if v == nil || v.Profile != p || v.Label == "" || v.Line == "" || v.Needs == "" || v.Caveat == "" {
			t.Fatalf("%s: view %+v", p, v)
		}
		if v.DoorOnly != (p != store.ProfilePlacement) || (v.DoorOnly && !strings.Contains(v.Caveat, "door only")) {
			t.Fatalf("%s: door only is %v: %+v", p, v.DoorOnly, v)
		}
		// what maturad stores applies again and says the same
		stored, _ := json.Marshal(m)
		var again store.Manifest
		if err := json.Unmarshal(stored, &again); err != nil || again.Normalize() != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if twice, _ := json.Marshal(again); string(twice) != string(stored) {
			t.Fatalf("%s changed when applied again:\n%s\n%s", p, stored, twice)
		}
	}
}

// TestGatewayProfileIsNotOffered: the gateway is not built, so a manifest cannot newly say an app is behind it. An app
// that already says so keeps it, whatever else its manifest changes, and people are told that Matura does not check it.
func TestGatewayProfileIsNotOffered(t *testing.T) {
	pool := testdb.New(t)
	st := store.New(pool)
	op := store.Scope{Operator: true}
	const says = `,"integration":{"profile":"gateway"}`
	manifest := func(extra string) store.Manifest {
		t.Helper()
		m, err := integrationManifest(t, extra)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	refused := func(when string) {
		t.Helper()
		for _, dryRun := range []bool{true, false} {
			if _, err := st.ApplyManifest(ctx, op, manifest(says), dryRun); err == nil || !isInvalid(err) ||
				!strings.Contains(err.Error(), "the gateway is not available in this release") {
				t.Errorf("%s (dry run %v): %v", when, dryRun, err)
			}
		}
	}
	refused("a new app")
	if _, err := st.ApplyManifest(ctx, op, manifest(`,"integration":{"profile":"oidc"}`), false); err != nil {
		t.Fatal(err)
	}
	refused("an app of another profile")

	// as an earlier build stored it
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE app SET manifest = jsonb_set(manifest, '{integration,profile}', '"gateway"')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{says, says + `,"name":"Notes 2"`} {
		res, err := st.ApplyManifest(ctx, op, manifest(extra), false)
		if err != nil {
			t.Fatalf("%s: %v", extra, err)
		}
		v := res.App.Manifest.IntegrationView()
		if v == nil || v.Profile != store.ProfileGateway ||
			!strings.Contains(v.Line, "Matura does not check this; your own proxy must") {
			t.Errorf("%s: %+v", extra, v)
		}
	}
	if v := manifest(`,"integration":{"profile":"directory"}`).IntegrationView(); strings.Contains(v.Needs, "matura-sync") {
		t.Errorf("directory: %+v", v)
	}
}

func TestManifestWithoutIntegrationLoadsAndSaysNothing(t *testing.T) {
	var m store.Manifest
	if err := json.Unmarshal([]byte(`{"slug":"notes","tenancy":{"modes":["shared"]}}`), &m); err != nil {
		t.Fatal(err)
	}
	if m.Integration != nil || m.Events != nil || m.IntegrationView() != nil || m.WebhookURL() != "" {
		t.Fatalf("%+v", m)
	}
	n, err := integrationManifest(t, ``)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(n); strings.Contains(string(raw), "integration") || strings.Contains(string(raw), "events") {
		t.Fatalf("an undeclared block is written out: %s", raw)
	}
}

func TestManifestIntegrationRefusals(t *testing.T) {
	for _, c := range []struct{ name, extra, want string }{
		{"unknown profile", `,"integration":{"profile":"proxy"}`, "must be one of oidc, directory, placement"},
		{"empty block", `,"integration":{}`, "must be one of"},
		{"placement without separate storage", `,"integration":{"profile":"placement"},"tenancy":{"modes":["shared"]}`,
			"schema or database mode"},
		{"placement without storage", `,"integration":{"profile":"placement"}`, "schema or database mode"},
		{"webhook over http", `,"events":{"webhook_url":"http://app.example.test/hook"}`, "https"},
		{"webhook with credentials", `,"events":{"webhook_url":"https://u:p@app.example.test/hook"}`, "without credentials"},
		{"webhook not a url", `,"events":{"webhook_url":"app.example.test/hook"}`, "https"},
		{"webhook with a fragment", `,"events":{"webhook_url":"https://app.example.test/hook#x"}`, "fragment"},
		{"webhook too long", `,"events":{"webhook_url":"https://app.example.test/` + strings.Repeat("a", 2000) + `"}`, "longer than"},
	} {
		_, err := integrationManifest(t, c.extra)
		if err == nil || !isInvalid(err) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a refusal saying %q", c.name, err, c.want)
		}
	}
	// an events block that says nothing is no block
	if m, err := integrationManifest(t, `,"events":{}`); err != nil || m.Events != nil {
		t.Fatalf("%v %+v", err, m.Events)
	}
}

func TestManifestAuthClaims(t *testing.T) {
	ok := func(auth string) store.Manifest {
		t.Helper()
		m, err := integrationManifest(t, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(auth), &m.Auth); err != nil {
			t.Fatal(err)
		}
		if err := m.Normalize(); err != nil {
			t.Fatalf("%s: %v", auth, err)
		}
		return m
	}
	refused := func(auth, mention string) {
		t.Helper()
		m, _ := integrationManifest(t, "")
		if err := json.Unmarshal([]byte(auth), &m.Auth); err != nil {
			t.Fatal(err)
		}
		var inv *store.InvalidError
		err := m.Normalize()
		if !errors.As(err, &inv) || !strings.Contains(err.Error(), mention) {
			t.Fatalf("%s: %v", auth, err)
		}
	}
	m := ok(`{"claims":{"roles":" groups ","permissions":"app:perms"}}`)
	if m.Auth.Claims.Roles != "groups" {
		t.Fatalf("%+v", m.Auth.Claims)
	}
	got := m.ExtraClaims([]string{"user"}, []string{"a.b"})
	if !reflect.DeepEqual(got, map[string]any{"groups": []string{"user"}, "app:perms": []string{"a.b"}}) || !m.AsksPermsInline() {
		t.Fatalf("%v", got)
	}
	if m := ok(`{"claims":{}}`); m.Auth.Claims != nil || m.ExtraClaims(nil, nil) != nil || m.AsksPermsInline() {
		t.Fatalf("an empty block asks for nothing: %+v", m.Auth)
	}
	for _, name := range []string{"roles", "perms", "perms_ref", "tid", "SUB", "sid", "iss", "scope", "realm_access", "act"} {
		refused(`{"claims":{"roles":"`+name+`"}}`, "already use")
		refused(`{"claims":{"permissions":"`+name+`"}}`, "already use")
	}
	for _, name := range []string{"a.b", "1x", "has space", "ü", strings.Repeat("a", 41), "x/y"} {
		refused(`{"claims":{"permissions":"`+name+`"}}`, "letters, digits")
	}
	refused(`{"claims":{"roles":"groups","permissions":"Groups"}}`, "different claim names")

	// size: a long list of permissions stays out of a token that is meant to be small
	perms := []string{`{"name":"a.b"}`}
	for i := 0; i < 40; i++ {
		perms = append(perms, `{"name":"workspace.document.permission`+strings.Repeat("x", i%5)+string(rune('a'+i%26))+string(rune('a'+i/26))+`"}`)
	}
	m2, _ := integrationManifest(t, `,"permissions":[`+strings.Join(perms, ",")+`]`)
	m2.Auth.Claims = &store.AuthClaims{Permissions: "perms_all"}
	if err := m2.Normalize(); err == nil || !strings.Contains(err.Error(), "near 2 KB") {
		t.Fatalf("%v", err)
	}
	m2.Auth.Claims = nil // without the claim the list may be long: perms_ref takes over
	if err := m2.Normalize(); err != nil {
		t.Fatal(err)
	}
}

func TestManifestBackchannelLogoutURI(t *testing.T) {
	try := func(uri string) error {
		m, _ := integrationManifest(t, "")
		m.Auth.BackchannelLogoutURI = uri
		return m.Normalize()
	}
	for _, good := range []string{"https://app.example.com/_matura/backchannel-logout", "https://93.184.216.34:8443/out?a=1"} {
		if err := try(good); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	for _, bad := range []string{"http://app.example.com/out", "https://u:p@app.example.com/out", "https://app.example.com/out#f", "app.example.com/out", "https:///out"} {
		var inv *store.InvalidError
		if err := try(bad); !errors.As(err, &inv) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// it is part of the manifest hash, so the kit's recorded runs read as stale when it changes
	a, b := store.Manifest{}, store.Manifest{}
	b.Auth.BackchannelLogoutURI = "https://app.example.com/out"
	if store.ManifestHash(a) == store.ManifestHash(b) {
		t.Fatal("the address is not in the hash")
	}
}
