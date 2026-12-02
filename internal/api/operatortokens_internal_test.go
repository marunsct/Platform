// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/store"
)

// requestFor makes a request that the route pattern matches, its wildcards filled in.
func requestFor(pattern string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	return method, regexp.MustCompile(`\{[a-z]+\}`).ReplaceAllString(path, "0f5c3c2e-6a52-4d58-9a43-d1d1a1c0b7aa")
}

// TestOperatorTokenScopesCoverEveryOperatorRoute: every operator route is given a scope or refused to tokens with a
// reason, so a new operator route cannot be reached by a token before someone decides which scope it needs; every
// listed route exists; and each scope reaches exactly its own routes.
func TestOperatorTokenScopesCoverEveryOperatorRoute(t *testing.T) {
	served := map[string]bool{}
	for _, p := range New(nil, nil, nil, nil).Routes() {
		served[p] = true
		_, path, _ := strings.Cut(p, " ")
		if !strings.HasPrefix(path, "/admin/") {
			continue
		}
		_, scoped := operatorTokenRoutes[p]
		_, never := operatorTokenNever[p]
		switch {
		case scoped && never:
			t.Errorf("%s is both scoped and never reachable by a token", p)
		case !scoped && !never:
			t.Errorf("%s: give it a scope in operatorTokenRoutes, or a reason in operatorTokenNever", p)
		}
	}
	for _, list := range []map[string]string{operatorTokenRoutes, operatorTokenNever} {
		for p := range list {
			if !served[p] {
				t.Errorf("%s is listed but is not a route", p)
			}
		}
	}
	// the routes outside /admin/v1 a token may call are those where operators act with operator scope
	for p := range operatorTokenRoutes {
		if !strings.Contains(p, " /admin/") && !operatorTenantRoutes[p] {
			t.Errorf("%s: outside /admin/v1 a token reaches only operatorTenantRoutes", p)
		}
	}
	used := map[string]bool{}
	for p, scope := range operatorTokenRoutes {
		used[scope] = true
		if !slices.Contains(store.OperatorScopes, scope) {
			t.Errorf("%s needs %q, which is not a scope", p, scope)
		}
		method, path := requestFor(p)
		got, ok := operatorTokenScope(httptest.NewRequest(method, path, nil))
		if !ok || got != scope {
			t.Errorf("%s %s: scope %q %t, want %q", method, path, got, ok, scope)
		}
	}
	for _, scope := range store.OperatorScopes {
		if !used[scope] {
			t.Errorf("scope %s reaches no route", scope)
		}
	}
	for p := range operatorTokenNever {
		method, path := requestFor(p)
		if scope, ok := operatorTokenScope(httptest.NewRequest(method, path, nil)); ok {
			t.Errorf("%s is never for tokens, but %s %s needs %q", p, method, path, scope)
		}
	}
	// and nothing else: a person's own routes, apps' routes and paths that do not exist
	for _, r := range [][2]string{{"GET", "/v1/me"}, {"GET", "/v1/tenants"}, {"POST", "/v1/tenants"},
		{"GET", "/v1/tenants/0f5c3c2e-6a52-4d58-9a43-d1d1a1c0b7aa/members"}, {"GET", "/v1/apps/x/changes"},
		{"GET", "/admin/v1/nothing"}, {"POST", "/admin/v1/readiness"}} {
		if scope, ok := operatorTokenScope(httptest.NewRequest(r[0], r[1], nil)); ok {
			t.Errorf("%s %s: reachable with %q", r[0], r[1], scope)
		}
	}
}
