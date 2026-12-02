// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run the test with -update to write it)", err)
	}
	if string(want) != got {
		t.Fatalf("%s differs (run with -update after checking):\n%s", name, got)
	}
}

// sqlLiteral finds string literals that are or start SQL statements.
// SQL in this repository is written in upper case; English in messages is not.
var sqlLiteral = regexp.MustCompile(`(?s)^\s*(SELECT|INSERT|UPDATE|DELETE|WITH|GRANT|REVOKE|CREATE|DROP|ALTER|` +
	`TRUNCATE|SET|RESET|COPY|DO|CALL|EXECUTE|PREPARE|LOCK|VACUUM|ANALYZE|BEGIN|COMMIT)\s+\S|\b(FROM|WHERE|INTO)\s+` +
	`["$a-z(]`)

// TestOnlySQLGoHoldsSQL keeps ADR 0012 §3.7: sql.go is the only file of the package that holds SQL text.
func TestOnlySQLGoHoldsSQL(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, f := range files {
		if f == "sql.go" || strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				s = lit.Value
			}
			if sqlLiteral.MatchString(s) {
				t.Errorf("%s: SQL outside sql.go: %q", fset.Position(lit.Pos()), s)
			}
			return true
		})
	}
	if checked < 6 {
		t.Fatalf("only %d files checked", checked)
	}
	// and the check finds what it should
	for _, s := range []string{"SELECT 1", "x FROM \"t\"", " DELETE FROM t", "GRANT USAGE"} {
		if !sqlLiteral.MatchString(s) {
			t.Fatalf("the pattern misses %q", s)
		}
	}
}

// TestStatementForms is the golden file of every statement form the engine writes (ADR 0012 §4.4).
func TestStatementForms(t *testing.T) {
	direct := link{schema: "public", table: "project", form: FormDirect, column: "org_id"}
	prefix := link{schema: "public", table: "store", form: FormPrefix, column: "prefix", before: "org_", separator: "."}
	parent := func(schema, table, column string) link {
		return link{schema: schema, table: table, form: FormParent, column: column, parentColumn: "id"}
	}
	forms := []struct {
		name string
		s    stmt
	}{
		{"direct, uuid", countStmt([]link{direct}, TypeUUID, nil)},
		{"direct, text, keep", countStmt([]link{direct}, TypeText, &Keep{Column: "action", In: []string{"a", "b"}})},
		{"prefix", countStmt([]link{prefix}, TypeText, nil)},
		{"parent, one link", countStmt([]link{parent("public", "workflow", "project_id"), direct}, TypeText, nil)},
		{"parent, three links to a prefix, keep", countStmt([]link{parent("My Schema", "Order", "Org Id"),
			parent("public", "x; DROP TABLE y", `a"b`), parent("public", "thread", "workflow_id"), prefix}, TypeText,
			&Keep{Column: "user", In: []string{"x"}})},
		{"shared", sharedStmt("public", "organization", "id", TypeText)},
		{"contract", contractStmt("public", "matura_membership")},
		{"contract tenant", contractStmt("public", "matura_tenant")},
		{"contract users", contractUsersStmt("public")},
	}
	var b strings.Builder
	for _, f := range forms {
		fmt.Fprintf(&b, "-- %s\n%s\n", f.name, f.s.SQL)
		for i, v := range f.s.values("6b1f0e1a-0000-4000-8000-00000000000a") {
			fmt.Fprintf(&b, "--   $%d = %#v\n", i+1, v)
		}
		if !strings.Contains(f.s.SQL, "$1") {
			t.Errorf("%s: a statement without the organisation's parameter", f.name)
		}
	}
	golden(t, "statements.golden", b.String())
	if fmt.Sprint(sharedStmt("public", "o", "id", TypeText).values("x")) != "[x]" {
		t.Fatal("values")
	}
}

func TestGrantsGolden(t *testing.T) {
	m := mapOf(t, agentMap)
	for _, purpose := range []string{PurposeCheck, PurposeDelete} {
		g, err := Grants(m, purpose, "matura_"+purpose)
		if err != nil {
			t.Fatal(err)
		}
		golden(t, "grants_"+purpose+".golden", g)
		if strings.Contains(g, `"checkpoint"`) {
			t.Fatal("a secret column is granted")
		}
	}
	if _, err := Grants(m, "export", "r"); err == nil {
		t.Fatal("purpose export accepted")
	}
	if _, err := Grants(m, PurposeCheck, `a"b`); err == nil {
		t.Fatal("a role name with a quote accepted")
	}
}

func TestLikeEscape(t *testing.T) {
	for in, want := range map[string]string{"org_a.": "org!_a.", "a%b": "a!%b", "a!b": "a!!b", `a\b`: `a\b`} {
		if got := likeEscape(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{
		"project":         `"project"`,
		"Order":           `"Order"`,
		`a"b`:             `"a""b"`,
		"x; DROP TABLE y": `"x; DROP TABLE y"`,
		"tête":            `"tête"`,
	} {
		if got := quote(in); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
	if got := quote("My Schema", "Order"); got != `"My Schema"."Order"` {
		t.Fatal(got)
	}
}

// TestIsolationStatementForms is the golden file of the statements the isolation check writes (ADR 0012 §8): reads
// only, every identifier quoted, every value a parameter.
func TestIsolationStatementForms(t *testing.T) {
	direct := link{schema: "public", table: "project", form: FormDirect, column: "org_id"}
	prefix := link{schema: "public", table: "store", form: FormPrefix, column: "prefix", before: "org_", separator: "."}
	child := link{schema: "public", table: "workflow", form: FormParent, column: "project_id", parentColumn: "id"}
	forms := []struct {
		name string
		s    stmt
	}{
		{"visible", isoVisibleStmt("public", "project")},
		{"own, direct", isoOwnStmt([]link{direct}, TypeText)},
		{"own, through a parent", isoOwnStmt([]link{child, direct}, TypeUUID)},
		{"other, direct", isoOtherStmt([]link{direct}, TypeText)},
		{"other, through a parent", isoOtherStmt([]link{child, direct}, TypeText)},
		{"other, prefix", isoOtherStmt([]link{prefix}, TypeText)},
		{"null visible", isoNullVisibleStmt(direct)},
		{"null", isoNullStmt(direct)},
		{"unknown", isoUnknownStmt(direct, "public")},
		{"orphans, soft", isoOrphanSoftStmt(child, direct)},
		{"orphans, prefix", isoOrphanPrefixStmt(prefix)},
		{"cross", isoCrossStmt(link{schema: "public", table: "entry", column: "org_id"}, "acct_id", direct, "id")},
	}
	var b strings.Builder
	for _, f := range forms {
		fmt.Fprintf(&b, "-- %s\n%s\n", f.name, f.s.SQL)
		for i, v := range f.s.values("6b1f0e1a-0000-4000-8000-00000000000a") {
			fmt.Fprintf(&b, "--   $%d = %#v\n", i+1, v)
		}
		if strings.Contains(f.s.SQL, "6b1f0e1a") || strings.Contains(strings.ToUpper(f.s.SQL), "INSERT") {
			t.Errorf("%s: a value in the text", f.name)
		}
	}
	golden(t, "isolation-statements.golden", b.String())
}
