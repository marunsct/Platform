// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/marunsct/Platform/internal/store"
)

// TestTokenCarriesTheClaimsTheManifestAsksFor (P5): the roles and permissions also arrive under the app's names, and
// the permissions are inline however many there are, where an app without the setting gets perms_ref past 40.
func TestTokenCarriesTheClaimsTheManifestAsksFor(t *testing.T) {
	st, _, _, acme, p := tokenSetup(t)
	var perms []store.PermissionDef
	var names []string
	for i := 0; i < 50; i++ {
		n := fmt.Sprintf("p%02d", i)
		perms, names = append(perms, store.PermissionDef{Name: n}), append(names, n)
	}
	m := devflow
	m.Slug, m.Name = "bigapp", "Big"
	m.Permissions = perms
	m.Roles = []store.RoleDef{{Name: "big", Permissions: names}}
	m.DefaultRole, m.OwnerRole = "big", "big"
	m.Tenancy = store.Tenancy{Modes: []string{"shared"}, Managers: []string{"platform"}}
	apply := func(c *store.AuthClaims) store.TokenContext {
		t.Helper()
		m.Auth.Claims = c
		if _, err := st.ApplyManifest(ctx, store.Scope{Operator: true}, m, false); err != nil {
			t.Fatal(err)
		}
		out, err := st.TokenContextFor(ctx, store.TokenRequest{User: p, ClientID: "bigapp"})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// the tenant enables it once
	if _, err := st.ApplyManifest(ctx, store.Scope{Operator: true}, func() store.Manifest { m.Auth.Claims = nil; return m }(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnableApp(ctx, store.Scope{UserID: p.ID}, acme.ID, "bigapp"); err != nil {
		t.Fatal(err)
	}

	plain := apply(nil)
	if plain.PermsRef != "matura_app_role" || len(plain.Perms) != 0 || plain.Extra != nil {
		t.Fatalf("without the setting: %+v", plain)
	}
	asked := apply(&store.AuthClaims{Roles: "groups", Permissions: "permissions"})
	if asked.PermsRef != "" || len(asked.Perms) != 50 || !slices.Equal(asked.Perms, names) {
		t.Fatalf("perms: %+v", asked)
	}
	if got, ok := asked.Extra["permissions"].([]string); !ok || !slices.Equal(got, names) ||
		!slices.Equal(asked.Extra["groups"].([]string), []string{"big"}) || len(asked.Extra) != 2 {
		t.Fatalf("extra: %+v", asked.Extra)
	}
	onlyRoles := apply(&store.AuthClaims{Roles: "groups"})
	if onlyRoles.PermsRef != "matura_app_role" || len(onlyRoles.Extra) != 1 {
		t.Fatalf("roles only: %+v", onlyRoles)
	}
}
