// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// statusByName is what http.Status… is worth, for the constants handlers use.
var statusByName = map[string]int{
	"StatusBadRequest": http.StatusBadRequest, "StatusUnauthorized": http.StatusUnauthorized,
	"StatusPaymentRequired": http.StatusPaymentRequired, "StatusForbidden": http.StatusForbidden,
	"StatusNotFound": http.StatusNotFound, "StatusConflict": http.StatusConflict, "StatusGone": http.StatusGone,
	"StatusPreconditionFailed":    http.StatusPreconditionFailed,
	"StatusUnprocessableEntity":   http.StatusUnprocessableEntity,
	"StatusTooManyRequests":       http.StatusTooManyRequests,
	"StatusNotImplemented":        http.StatusNotImplemented,
	"StatusBadGateway":            http.StatusBadGateway,
	"StatusServiceUnavailable":    http.StatusServiceUnavailable,
	"StatusRequestEntityTooLarge": http.StatusRequestEntityTooLarge,
}

// callGraph is which statuses a package's functions name, and what they call. It is read from the source, so it knows
// neither types nor conditions: it follows plain calls and those of a method on s (the Server, the Store).
type callGraph struct {
	statuses map[string]map[int]bool
	calls    map[string]map[string]bool // functions of this package
	store    map[string]map[string]bool // methods of the store called (s.store.X)
}

// sourceFiles parses a package's files, its tests left out.
func sourceFiles(t *testing.T, dir string) []*ast.File {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
	return out
}

// funcName is a function's name, or s.Name for a method whose receiver is called s (the Server's, the Store's).
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv != nil {
		if names := fn.Recv.List[0].Names; len(names) == 1 {
			return names[0].Name + "." + fn.Name.Name
		}
		return "?." + fn.Name.Name
	}
	return fn.Name.Name
}

func add[K, V comparable](m map[K]map[V]bool, k K, v V) {
	if m[k] == nil {
		m[k] = map[V]bool{}
	}
	m[k][v] = true
}

// isSelector says whether e is x.name for one of names.
func isSelector(e ast.Expr, x string, names ...string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == x && slices.Contains(names, sel.Sel.Name)
}

// readCalls reads a package's call graph; errs are the statuses of the errors named in it, which a handler answers with
// when it meets one.
func readCalls(t *testing.T, dir string, errs map[string]int) *callGraph {
	t.Helper()
	g := &callGraph{statuses: map[string]map[int]bool{}, calls: map[string]map[string]bool{},
		store: map[string]map[string]bool{}}
	files := sourceFiles(t, dir)
	known := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok {
				known[funcName(fn)] = true
			}
		}
	}
	for _, f := range files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := funcName(fn)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if isSelector(n.Fun, "errors", "Is", "As") { // looks at an error, does not make it
						return false
					}
					if id, ok := n.Fun.(*ast.Ident); ok && known[id.Name] {
						add(g.calls, name, id.Name)
						if id.Name == "rateLimited" {
							add(g.statuses, name, http.StatusTooManyRequests)
						}
					}
				case *ast.SelectorExpr:
					if id, ok := n.X.(*ast.Ident); ok && id.Name == "http" {
						if code := statusByName[n.Sel.Name]; code != 0 {
							add(g.statuses, name, code)
						}
					}
					if isSelector(n.X, "s", "store") {
						add(g.store, name, "s."+n.Sel.Name)
						return false
					}
					if id, ok := n.X.(*ast.Ident); ok && id.Name == "s" && known["s."+n.Sel.Name] {
						add(g.calls, name, "s."+n.Sel.Name)
					}
					return true
				case *ast.Ident:
					if code := errs[n.Name]; code != 0 {
						add(g.statuses, name, code)
					}
				}
				return true
			})
		}
	}
	return g
}

// reach visits start and everything it calls, not entering the functions in skip.
func (g *callGraph) reach(start []string, skip map[string]bool, visit func(name string)) {
	seen := map[string]bool{}
	var walk func(string)
	walk = func(name string) {
		if seen[name] || skip[name] {
			return
		}
		seen[name] = true
		visit(name)
		for c := range g.calls[name] {
			walk(c)
		}
	}
	for _, s := range start {
		walk(s)
	}
}

// routeHandlers reads which functions serve each route: the names in the expression registered with its pattern.
func routeHandlers(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	note := func(pattern, handler ast.Expr) {
		lit, ok := pattern.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return
		}
		p, err := strconv.Unquote(lit.Value)
		if err != nil || !strings.Contains(p, " /") {
			return
		}
		ast.Inspect(handler, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if id, ok := n.X.(*ast.Ident); ok && id.Name == "s" {
					out[p] = append(out[p], "s."+n.Sel.Name)
				}
				return false
			case *ast.Ident:
				out[p] = append(out[p], n.Name)
			}
			return true
		})
	}
	for _, f := range sourceFiles(t, ".") {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if isSelector(n.Fun, "s", "handle") && len(n.Args) == 3 {
					note(n.Args[1], n.Args[2])
				}
			case *ast.CompositeLit:
				if len(n.Elts) == 2 {
					note(n.Elts[0], n.Elts[1])
				}
			}
			return true
		})
	}
	return out
}

// failStatuses are the errors that Server.fail answers with a status of their own and that only some operations meet.
// store.ErrNotFound, ErrConflict and InvalidError are too common in the store to follow; ErrVersion belongs to If-Match.
var failStatuses = map[string]int{
	"ErrTenantKeysOff": http.StatusNotImplemented, "ErrTenantKeyDestroyed": http.StatusGone,
	"TenantKeyUnavailableError": http.StatusServiceUnavailable, "LimitError": http.StatusPaymentRequired,
	"ErrTooManyRows": http.StatusUnprocessableEntity, "OwnerOnlyError": http.StatusForbidden,
	"ErrSupportAccessOff": http.StatusForbidden, "ErrTenantSuspended": http.StatusConflict,
	"errForbidden": http.StatusForbidden, "errIPNotAllowed": http.StatusForbidden,
}

// apiProblems adds the package's apiProblem errors to errs.
func apiProblems(t *testing.T, errs map[string]int) {
	t.Helper()
	for _, f := range sourceFiles(t, ".") {
		ast.Inspect(f, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, v := range spec.Values {
				ptr, _ := v.(*ast.UnaryExpr)
				if ptr == nil {
					continue
				}
				lit, _ := ptr.X.(*ast.CompositeLit)
				if lit == nil || len(lit.Elts) == 0 {
					continue
				}
				if id, ok := lit.Type.(*ast.Ident); !ok || id.Name != "apiProblem" {
					continue
				}
				if sel, ok := lit.Elts[0].(*ast.SelectorExpr); ok {
					errs[spec.Names[i].Name] = statusByName[sel.Sel.Name]
				}
			}
			return true
		})
	}
}

// statusNotAnswered are statuses the scan finds behind an operation that it does not answer with.
var statusNotAnswered = map[string]map[int]string{
	"POST /admin/v1/users:import":             {402: "a person's result in the answer"},
	"POST /v1/tenants/{tid}/invitations:bulk": {402: "an address's result in the answer"},
	"POST /internal/v1/sso-login":             {402: "answered as 403 access_denied, plan_limit"},
	"POST /internal/v1/token-context":         {402: "answered as 403 access_denied, plan_limit"},
	"POST /scim/v2/tenants/{tid}/Users":       {402: "answered as 403, a SCIM error"},
	"POST /scim/v2/tenants/{tid}/Bulk": {402: "answered as 403, a SCIM error", 409: "an operation's result in the answer",
		503: "an operation's result in the answer"},
	"DELETE /admin/v1/apps/{slug}/data/{service}/logins/delete": {409: "only the check login is one deletions wait for"},
	"DELETE /admin/v1/apps/{slug}/data/{service}/logins/export": {409: "only the check login is one deletions wait for"},
}

// TestOpenAPIStatuses: every operation declares the error statuses its handler, and what that calls, can answer with,
// and a default for those any request can meet (components/responses/Problem). An action served by a route it shares
// with others (openAPIAliases) passes when one of them declares the status.
func TestOpenAPIStatuses(t *testing.T) {
	errs := maps.Clone(failStatuses)
	apiProblems(t, errs)
	if errs["errTenantSuspended"] != http.StatusForbidden {
		t.Fatal("no apiProblem found: the search is broken")
	}
	handlers, stores, routes := readCalls(t, ".", errs), readCalls(t, "../store", errs), routeHandlers(t)
	// the answers any request can meet; the assistant's and SCIM's own ways to answer, whose statuses are values;
	// isBadRequest reads a status
	skip := map[string]bool{"s.fail": true, "problem": true, "problemWith": true, "bodyRefused": true,
		"rateLimited": true, "scimRateLimited": true, "s.idempotent": true, "s.scimFail": true,
		"s.assistantFail": true, "isBadRequest": true}

	doc := loadOpenAPI(t)
	// pages and probes, which answer no problem but those they list
	noDefault := []string{"GET /", "GET /healthz/live", "GET /healthz/ready", "GET /.well-known/oauth-protected-resource",
		"GET /invitations/accept", "GET /agents/consent", "GET /portal/", "GET /portal/config.json", "GET /o/{slug}"}
	declared := map[string]map[string]bool{} // by route
	for path, item := range doc["paths"].(map[string]any) {
		for _, m := range openAPIMethods {
			op, ok := item.(map[string]any)[m].(map[string]any)
			if !ok {
				continue
			}
			name := strings.ToUpper(m) + " " + path
			route := name
			if r, ok := openAPIAliases[name]; ok {
				route = r
			}
			responses, _ := op["responses"].(map[string]any)
			for status, r := range responses {
				add(declared, route, status)
				res, _ := r.(map[string]any)
				if ref, ok := res["$ref"].(string); ok {
					res, _ = resolveRef(doc, ref).(map[string]any)
				}
				if (status == "default" || status >= "400") && res["content"] == nil && name != "GET /portal/" {
					t.Errorf("%s: %s has no content", name, status)
				}
			}
			if _, has := responses["default"]; has == slices.Contains(noDefault, name) {
				t.Errorf("%s: has a default response: %v", name, has)
			}
		}
	}

	checked := 0
	for route, statuses := range declared {
		start := routes[route]
		if len(start) == 0 {
			if !strings.HasPrefix(route, "GET /portal/") && !strings.HasSuffix(route, "/turns") {
				t.Errorf("no handler found for %s", route)
			}
			continue
		}
		checked++
		found := map[int]string{}
		handlers.reach(start, skip, func(name string) {
			for status := range handlers.statuses[name] {
				found[status] = name
			}
			for method := range handlers.store[name] {
				stores.reach([]string{method}, map[string]bool{"s.tx": true}, func(in string) {
					for status := range stores.statuses[in] {
						found[status] = method + " (" + in + ")"
					}
				})
			}
		})
		for status, by := range found {
			if _, not := statusNotAnswered[route][status]; !not && !statuses[strconv.Itoa(status)] {
				t.Errorf("%s: %d is not declared; see %s", route, status, by)
			}
		}
	}
	if checked < 250 {
		t.Fatalf("only %d routes checked", checked)
	}
}
