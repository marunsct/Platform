// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

func TestIdent(t *testing.T) {
	cases := map[string][]string{
		"devflow_t_acme_corp": {"devflow", "t", "acme-corp"},
		"my_app_shared":       {"My-App", "shared"},
		"a_b_c":               {"a;b", "c"},
	}
	for want, parts := range cases {
		if got := ident(parts...); got != want {
			t.Errorf("ident(%v) = %q, want %q", parts, got, want)
		}
	}
	long := ident("app", "t", strings.Repeat("x", 80))
	if len(long) != 63 {
		t.Errorf("long name is %d bytes, want 63", len(long))
	}
}

// TestDatabaseNamesDoNotCollide: a database-mode name that could be read as a bridge or shared database, or as
// another app's tenant, ends in the tenant's id.
func TestDatabaseNamesDoNotCollide(t *testing.T) {
	name := func(app, tenant string) string {
		j := store.PlacementJob{AppSlug: app, Service: store.MainService, TenantSlug: tenant}
		j.TenantID = uuid.MustParse("019283a4-0000-7000-8000-0123456789ab")
		return databaseName(j)
	}
	for app, tenant := range map[string]string{"crm": "acme-corp", "my-app": "bridges", "a": "tee-t", "b": "shared-x"} {
		if got, want := name(app, tenant), ident(app, "t", tenant); got != want {
			t.Errorf("%s/%s: %q, want %q", app, tenant, got, want)
		}
	}
	for _, c := range [][2]string{{"crm", "eu-bridge"}, {"crm", "bridge"}, {"crm", "eu-shared"}, {"crm", "shared"},
		{"crm", "x-t-y"}, {"crm", "t-y"}, {"crm", strings.Repeat("x", 30) + "-t-yyyyyy"}} {
		got := name(c[0], c[1])
		if !strings.HasSuffix(got, "_0123456789ab") || len(got) > 63 {
			t.Errorf("%s/%s: %q", c[0], c[1], got)
		}
	}
}
