// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/store"
)

const auditSentences = "../../web/portal/src/app/auditActions.json"

// auditElsewhere are the functions whose audited action comes from a value the walk cannot follow, with what it is.
var auditElsewhere = map[string][]string{
	"store.WithAppClient":    {"app.client.created", "app.client.updated"}, // chosen by applyClient's callback
	"store.WithTenantPortal": nil,                                          // read from the PortalAudit literals
	"store.changeBinding": {"binding.provisioned", "binding.ready", "binding.deleted", // what its callers answer
		"placement.provisioned", "placement.ready", "placement.deleted"},
}

// TestAuditActionsHaveSentences: the portal's audit log has a sentence for every action maturad records. It follows
// the action argument of store.audit through every function that passes one on.
func TestAuditActionsHaveSentences(t *testing.T) {
	raw, err := os.ReadFile(auditSentences)
	if err != nil {
		t.Fatal(err)
	}
	var sentences map[string]any
	if err := json.Unmarshal(raw, &sentences); err != nil {
		t.Fatal(err)
	}
	found := auditedActions(t)
	if len(found) < 100 {
		t.Fatalf("the walk found %d actions only", len(found))
	}
	// one of each way an action is written down
	for _, a := range []string{"audit.exported", "grant.added", "tenant.suspended", "operator.tenant.created",
		"placement.requested", "db_server.created", "user.signed_in", "tenant.portal.updated", "evidence.*",
		"scim.mapping_updated", "account.identity.linked", "assistant.action.refused"} {
		if found[a] == "" {
			t.Errorf("the walk did not find %s", a)
		}
	}
	// what apps write is told apart by the start of its action alone: nothing else may have it, and its sentence is
	// not in the file, where a family would be used before auditSentences.ts reads what the app says
	if found["app.event.*.*"] == "" {
		t.Error("the walk did not find what apps write (app.event.<slug>.<name>)")
	}
	missing := []string{}
	for a, where := range found {
		if strings.HasPrefix(a, store.AppActionPrefix) {
			if !strings.Contains(where, "store/appaudit.go:") {
				t.Errorf("%s records %s: only what an app writes starts with %s", where, a, store.AppActionPrefix)
			}
		} else if strings.HasPrefix(a, "*") {
			t.Errorf("%s: cannot tell which action is recorded: name it in auditElsewhere", where)
		} else if !hasSentence(sentences, a) {
			missing = append(missing, fmt.Sprintf("add a sentence for %s to web/portal/src/app/auditActions.json (%s)", a, where))
		}
	}
	for a := range sentences {
		if strings.HasPrefix(a, store.AppActionPrefix) {
			t.Errorf("auditActions.json has %s: appEvent in auditSentences.ts makes the sentences of what apps write", a)
		}
	}
	slices.Sort(missing)
	for _, m := range missing {
		t.Error(m)
	}
}

// hasSentence: the action itself, or a family ("evidence.*"), which an action made at run time needs.
func hasSentence(sentences map[string]any, action string) bool {
	if _, ok := sentences[action]; ok {
		return true
	}
	for key := range sentences {
		if family, ok := strings.CutSuffix(key, "*"); ok && strings.HasPrefix(action, family) {
			return true
		}
	}
	return false
}

// auditFunc is a function that may pass on an action: a declared one, or one held in a variable of another.
type auditFunc struct {
	pkg, name string
	node      ast.Node // *ast.FuncDecl or *ast.FuncLit
	params    []string
	outer     *auditFunc
	inner     map[string]*auditFunc
}

func (f *auditFunc) key() string {
	if f.outer != nil {
		return f.outer.key() + "." + f.name
	}
	return f.pkg + "." + f.name
}

type auditWalk struct {
	funcs  map[string]*auditFunc
	values map[string]ast.Expr // package-level constants and variables
}

// hole stands in a text for the function's parameter of that number.
func hole(n int) string { return "\x00" + strconv.Itoa(n) + "\x00" }

func auditedActions(t *testing.T) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	w := auditWalk{funcs: map[string]*auditFunc{}, values: map[string]ast.Expr{}}
	out := map[string]string{}
	for _, dir := range []string{"../store", ".", "../assistant", "../reconcile", "../lifecycle", "../privacy", "../../cmd/maturad"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: %v", dir, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			tree, err := parser.ParseFile(fset, file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			pkg := tree.Name.Name
			for _, d := range tree.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					if d.Body != nil {
						f := &auditFunc{pkg: pkg, name: d.Name.Name, node: d, params: paramNames(d.Type)}
						f.findInner(d.Body)
						if had := w.funcs[f.key()]; had == nil || d.Recv == nil { // a method of the same name does not hide a function
							w.funcs[f.key()] = f
						} else {
							w.funcs[f.key()+"@"+fset.Position(d.Pos()).String()] = f
						}
					}
				case *ast.GenDecl:
					for _, s := range d.Specs {
						if v, ok := s.(*ast.ValueSpec); ok {
							for i, n := range v.Names {
								if i < len(v.Values) {
									w.values[pkg+"."+n.Name] = v.Values[i]
								}
							}
						}
					}
				}
			}
			ast.Inspect(tree, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				lits := []ast.Expr{lit}
				name := typeName(lit.Type)
				if list, ok := lit.Type.(*ast.ArrayType); ok { // elements may leave the type out
					name, lits = typeName(list.Elt), lit.Elts
				}
				if name != "PortalAudit" {
					return true
				}
				for _, l := range lits {
					c, ok := l.(*ast.CompositeLit)
					if !ok {
						continue
					}
					for _, e := range c.Elts {
						if kv, ok := e.(*ast.KeyValueExpr); ok && typeName(kv.Key) == "Action" {
							for _, a := range w.eval(&auditFunc{pkg: pkg}, kv.Value, 0) {
								out[a] = fset.Position(kv.Pos()).String()
								out["operator."+a] = out[a] // and what an operator did, in the installation's log
							}
						}
					}
				}
				return true
			})
		}
	}

	// what each function records, in terms of its parameters, until nothing new comes up
	passes := map[*auditFunc][]string{w.funcs["store.audit"]: {hole(3)}}
	var all []*auditFunc
	var add func(f *auditFunc)
	add = func(f *auditFunc) {
		all = append(all, f)
		for _, in := range f.inner {
			add(in)
		}
	}
	for _, f := range w.funcs {
		add(f)
	}
	for changed := true; changed; {
		changed = false
		for _, f := range all {
			f.ownCalls(func(c *ast.CallExpr) {
				callee := w.callee(f, c.Fun)
				for _, text := range passes[callee] {
					for _, a := range w.fill(f, c, text) {
						if names, ok := auditElsewhere[f.key()]; ok && strings.Contains(a, "*") {
							for _, n := range names {
								out[n] = fset.Position(c.Pos()).String()
							}
						} else if !strings.Contains(a, "\x00") {
							out[a] = fset.Position(c.Pos()).String()
						} else if !slices.Contains(passes[f], a) {
							passes[f], changed = append(passes[f], a), true
						}
					}
				}
			})
		}
	}
	return out
}

func paramNames(t *ast.FuncType) []string {
	var out []string
	for _, p := range t.Params.List {
		for _, n := range p.Names {
			out = append(out, n.Name)
		}
	}
	return out
}

func typeName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

// findInner notes the functions held in variables: record := func(action string) error { … }.
func (f *auditFunc) findInner(body ast.Node) {
	f.inner = map[string]*auditFunc{}
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != len(as.Rhs) {
			return true
		}
		for i, r := range as.Rhs {
			if lit, ok := r.(*ast.FuncLit); ok && typeName(as.Lhs[i]) != "" {
				in := &auditFunc{pkg: f.pkg, name: typeName(as.Lhs[i]), node: lit, params: paramNames(lit.Type), outer: f}
				f.inner[in.name] = in
			}
		}
		return true
	})
}

func (f *auditFunc) body() *ast.BlockStmt {
	switch n := f.node.(type) {
	case *ast.FuncDecl:
		return n.Body
	case *ast.FuncLit:
		return n.Body
	}
	return &ast.BlockStmt{}
}

// ownCalls visits the calls in f, but not those of the functions it holds in variables, which are visited themselves.
func (f *auditFunc) ownCalls(visit func(*ast.CallExpr)) {
	ast.Inspect(f.body(), func(n ast.Node) bool {
		for _, in := range f.inner {
			if n == in.node {
				return false
			}
		}
		if c, ok := n.(*ast.CallExpr); ok {
			visit(c)
		}
		return true
	})
}

func (w auditWalk) callee(f *auditFunc, fun ast.Expr) *auditFunc {
	switch e := fun.(type) {
	case *ast.Ident:
		for g := f; g != nil; g = g.outer {
			if in := g.inner[e.Name]; in != nil {
				return in
			}
		}
		return w.funcs[f.pkg+"."+e.Name]
	case *ast.SelectorExpr: // a method, of this package or an exported one of the store
		if g := w.funcs[f.pkg+"."+e.Sel.Name]; g != nil || !e.Sel.IsExported() {
			return g
		}
		return w.funcs["store."+e.Sel.Name]
	}
	return nil
}

// fill replaces the holes of text by what the call gives for them.
func (w auditWalk) fill(f *auditFunc, c *ast.CallExpr, text string) []string {
	out := []string{""}
	for i, part := range strings.Split(text, "\x00") {
		with := []string{part}
		if i%2 == 1 {
			n, _ := strconv.Atoi(part)
			if with = []string{"*"}; n < len(c.Args) {
				with = w.eval(f, c.Args[n], 0)
			}
		}
		out = cross(out, with)
	}
	return out
}

func cross(a, b []string) []string {
	var out []string
	for _, x := range a {
		for _, y := range b {
			if s := x + y; !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// eval is every text the expression can have in f: with holes for its parameters, and * for what it cannot tell.
func (w auditWalk) eval(f *auditFunc, e ast.Expr, depth int) []string {
	unknown := []string{"*"}
	if depth > 8 {
		return unknown
	}
	switch e := e.(type) {
	case *ast.BasicLit:
		if s, err := strconv.Unquote(e.Value); err == nil && e.Kind == token.STRING {
			return []string{s}
		}
	case *ast.ParenExpr:
		return w.eval(f, e.X, depth+1)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return cross(w.eval(f, e.X, depth+1), w.eval(f, e.Y, depth+1))
		}
	case *ast.SelectorExpr:
		if v := w.values[typeName(e.X)+"."+e.Sel.Name]; v != nil {
			return w.eval(&auditFunc{pkg: typeName(e.X)}, v, depth+1)
		}
	case *ast.IndexExpr: // one of a map's values
		m := e.X
		if v := w.values[f.pkg+"."+typeName(m)]; v != nil {
			m = v
		}
		if lit, ok := m.(*ast.CompositeLit); ok {
			var out []string
			for _, el := range lit.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					out = append(out, w.eval(f, kv.Value, depth+1)...)
				}
			}
			return out
		}
	case *ast.Ident:
		for g := f; g != nil; g = g.outer {
			if out := w.assigned(g, e.Name, depth); len(out) > 0 {
				return out
			}
			if i := slices.Index(g.params, e.Name); i >= 0 {
				if g != f {
					return unknown
				}
				return []string{hole(i)}
			}
		}
		if v := w.values[f.pkg+"."+e.Name]; v != nil {
			return w.eval(&auditFunc{pkg: f.pkg}, v, depth+1)
		}
	}
	return unknown
}

// assigned is every text f gives the variable.
func (w auditWalk) assigned(f *auditFunc, name string, depth int) []string {
	if f.node == nil {
		return nil
	}
	var out []string
	give := func(lhs, rhs []ast.Expr) {
		for i, l := range lhs {
			if id, ok := l.(*ast.Ident); !ok || id.Name != name {
				continue
			}
			if len(rhs) == len(lhs) {
				out = append(out, w.eval(f, rhs[i], depth+1)...)
			} else if len(rhs) == 1 {
				out = append(out, w.returned(f, rhs[0], i, depth)...)
			}
		}
	}
	ast.Inspect(f.body(), func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			for _, in := range f.inner {
				if n == in.node {
					return false
				}
			}
		case *ast.AssignStmt:
			give(n.Lhs, n.Rhs)
		case *ast.ValueSpec:
			lhs := make([]ast.Expr, len(n.Names))
			for i, id := range n.Names {
				lhs[i] = id
			}
			give(lhs, n.Values)
		}
		return true
	})
	return out
}

// returned is what the i-th result of a call, or a map's value, can be.
func (w auditWalk) returned(f *auditFunc, e ast.Expr, i, depth int) []string {
	c, ok := e.(*ast.CallExpr)
	if !ok {
		return w.eval(f, e, depth+1)
	}
	g := w.callee(f, c.Fun)
	if g == nil {
		return []string{"*"}
	}
	var out []string
	ast.Inspect(g.body(), func(n ast.Node) bool {
		if r, ok := n.(*ast.ReturnStmt); ok && i < len(r.Results) {
			for _, s := range w.eval(g, r.Results[i], depth+1) {
				if strings.Contains(s, "\x00") {
					s = "*"
				}
				out = append(out, s)
			}
		}
		return true
	})
	return out
}
