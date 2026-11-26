// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	matura "github.com/marunsct/Platform/sdk/go"
)

// TestMyTenants: the list is asked for with the user's token, never with the app's secret.
func TestMyTenants(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/me/tenants" || r.URL.RawQuery != "" {
			t.Errorf("request: %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer user.token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"invalid access token"}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"t1","slug":"acme","name":"Acme","kind":"company","status":"active",
			"tenant_role":"owner","last_used":true,"app_enabled":true,"selectable":true,"requires_mfa":true},
			{"id":"t2","slug":"globex","name":"Globex","status":"active","tenant_role":"member","app_enabled":false,
			"selectable":false,"reason":"app_not_enabled"}]}`))
	}))
	defer srv.Close()
	c := matura.NewClient(srv.URL+"/", "notes", "secret")
	got, err := c.MyTenants(context.Background(), "user.token")
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	want := matura.MyTenant{ID: "t1", Slug: "acme", Name: "Acme", Kind: "company", Status: "active", TenantRole: "owner",
		LastUsed: true, AppEnabled: true, Selectable: true, RequiresMFA: true}
	if got[0] != want || got[1].Selectable || got[1].Reason != "app_not_enabled" {
		t.Errorf("%+v", got)
	}
	var api *matura.APIError
	if _, err := c.MyTenants(context.Background(), "other"); !errors.As(err, &api) || api.Status != 401 {
		t.Errorf("refused token: %v", err)
	}
	if _, err := c.MyTenants(context.Background(), ""); err == nil {
		t.Error("no token")
	}
}
