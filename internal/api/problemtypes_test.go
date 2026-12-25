// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// problemTypesInCode reads the problem types maturad's code answers with: the type of every problem and problemWith
// call and apiProblem value of internal/api, and the codes of the assistant's problems (internal/assistant). A type
// made at run time from a variable is not found here; keep such code to the constants.
func problemTypesInCode(t *testing.T) map[string]string {
	t.Helper()
	found := map[string]string{} // type → where it was first seen
	note := func(fset *token.FileSet, e ast.Expr) {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return
		}
		v, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatal(err)
		}
		if _, seen := found[v]; !seen {
			found[v] = fset.Position(lit.Pos()).String()
		}
	}
	read := func(dir string, inspect func(*token.FileSet, ast.Node)) {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			src, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			f, err := parser.ParseFile(fset, name, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool { inspect(fset, n); return true })
		}
	}
	read(".", func(fset *token.FileSet, n ast.Node) {
		switch n := n.(type) {
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok && (id.Name == "problem" || id.Name == "problemWith") && len(n.Args) > 2 {
				note(fset, n.Args[2])
			}
		case *ast.CompositeLit:
			if id, ok := n.Type.(*ast.Ident); ok && id.Name == "apiProblem" && len(n.Elts) > 1 {
				note(fset, n.Elts[1])
			}
		}
	})
	read("../assistant", func(fset *token.FileSet, n ast.Node) {
		switch n := n.(type) {
		case *ast.ValueSpec:
			for i, name := range n.Names {
				if strings.HasPrefix(name.Name, "Code") && i < len(n.Values) {
					note(fset, n.Values[i])
				}
			}
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "problem" && len(n.Args) > 1 {
				note(fset, n.Args[1])
			}
		}
	})
	read("../store", func(fset *token.FileSet, n ast.Node) { // approvals.go writes these through failApproval
		if n, ok := n.(*ast.CompositeLit); ok {
			if id, ok := n.Type.(*ast.Ident); ok && id.Name == "ApprovalError" {
				for _, e := range n.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok && kv.Key.(*ast.Ident).Name == "Type" {
						note(fset, kv.Value)
					}
				}
			}
		}
	})
	return found
}

// TestOpenAPIProblemTypes: the ProblemType schema of api/openapi.yaml lists every problem type maturad answers with,
// and nothing else, so that clients generated from it know them all (docs/review/2026-11-29-backend.md D10).
func TestOpenAPIProblemTypes(t *testing.T) {
	inCode := problemTypesInCode(t)
	if len(inCode) < 50 {
		t.Fatalf("found only %d problem types in the code: the search is broken", len(inCode))
	}
	doc := loadOpenAPI(t)
	schema, _ := resolveRef(doc, "#/components/schemas/ProblemType").(map[string]any)
	values, _ := schema["enum"].([]any)
	documented := map[string]bool{}
	for _, v := range values {
		s, _ := v.(string)
		if documented[s] {
			t.Errorf("ProblemType lists %q twice", s)
		}
		documented[s] = true
	}
	var missing []string
	for typ, at := range inCode {
		if !documented[typ] {
			missing = append(missing, typ+" ("+at+")")
		}
	}
	slices.Sort(missing)
	for _, m := range missing {
		t.Errorf("problem type %s is answered but not in the ProblemType schema of api/openapi.yaml", m)
	}
	for typ := range documented {
		if _, ok := inCode[typ]; !ok {
			t.Errorf("ProblemType lists %q, which nothing answers with", typ)
		}
	}
	// the enum is kept sorted, so that a type is easy to find and a merge easy to read
	var listed []string
	for _, v := range values {
		s, _ := v.(string)
		listed = append(listed, s)
	}
	if !slices.IsSorted(listed) {
		t.Error("the ProblemType enum is not in alphabetical order")
	}
}

// TestOpenAPIStability: every operation says whether it is frozen at 1.0 (x-stability: stable) or may still change
// (preview), as the contract's compatibility section (docs/spec/03-app-integration-contract.md §12) relies on.
func TestOpenAPIStability(t *testing.T) {
	doc := loadOpenAPI(t)
	paths, _ := doc["paths"].(map[string]any)
	for path, item := range paths {
		pi, _ := item.(map[string]any)
		for _, m := range openAPIMethods {
			raw, ok := pi[m]
			if !ok {
				continue
			}
			op, _ := raw.(map[string]any)
			switch s, _ := op["x-stability"].(string); s {
			case "stable", "preview":
			default:
				t.Errorf("%s %s: x-stability is %q, want stable or preview", strings.ToUpper(m), path, s)
			}
		}
	}
}
