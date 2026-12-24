// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestDeleteStatementForms is the golden file of every statement a deletion writes (ADR 0012 §4.4), and the invariant
// that each DELETE holds the organisation's condition in its outer WHERE as well as in the sub-select that picks the
// batch, with the same parameters, and that no value is in the text.
func TestDeleteStatementForms(t *testing.T) {
	direct := link{schema: "public", table: "project", form: FormDirect, column: "org_id"}
	prefix := link{schema: "public", table: "store", form: FormPrefix, column: "prefix", before: "org_", separator: "."}
	parent := func(schema, table, column string) link {
		return link{schema: schema, table: table, form: FormParent, column: column, parentColumn: "id"}
	}
	keep := &Keep{Column: "action", In: []string{"delete_organization", "purge_organization"}}
	forms := []struct {
		name string
		s    stmt
	}{
		{"direct, uuid, one key column", deleteStmt([]link{direct}, TypeUUID, nil, []string{"id"})},
		{"direct, text, keep", deleteStmt([]link{direct}, TypeText, keep, []string{"id"})},
		{"prefix, two key columns", deleteStmt([]link{prefix}, TypeText, nil, []string{"prefix", "key"})},
		{"no key: ctid", deleteStmt([]link{direct}, TypeUUID, nil, nil)},
		{"no key, partitioned: relation and ctid", deleteStmt([]link{{schema: "public", table: "event", form: FormDirect,
			column: "org_id", parts: true}}, TypeUUID, keep, nil)},
		{"parent, one link", deleteStmt([]link{parent("public", "workflow", "project_id"), direct}, TypeText, nil,
			[]string{"id"})},
		{"parent, three links to a prefix, keep, names that need quoting", deleteStmt([]link{
			parent("My Schema", "Order", "Org Id"), parent("public", "x; DROP TABLE y", `a"b`),
			parent("public", "thread", "workflow_id"), prefix}, TypeText, &Keep{Column: "user", In: []string{"x"}},
			[]string{"select", "Order Id"})},
		{"contract role grants", contractDeleteStmt("public", "matura_role_grant")},
		{"contract workspaces", contractDeleteStmt("public", "matura_workspace")},
		{"contract memberships and people", contractMembersDeleteStmt("public", true)},
		{"contract memberships, no matura_user", contractMembersDeleteStmt("public", false)},
	}
	var b strings.Builder
	for _, f := range forms {
		fmt.Fprintf(&b, "-- %s\n%s\n", f.name, f.s.SQL)
		for i, v := range f.s.bind("6b1f0e1a-0000-4000-8000-00000000000a", 1000) {
			fmt.Fprintf(&b, "--   $%d = %#v\n", i+1, v)
		}
		if f.s.cond == "" || !strings.Contains(f.s.cond, "$1") {
			t.Errorf("%s: the condition does not name the organisation: %q", f.name, f.s.cond)
		}
		// the condition twice: in the sub-select that picks the batch, and in the outer WHERE
		if n := strings.Count(f.s.SQL, f.s.cond); n != 2 {
			t.Errorf("%s: the condition appears %d times", f.name, n)
		}
		outer := f.s.SQL
		if strings.HasPrefix(outer, "WITH gone AS (") {
			outer = outer[:strings.Index(outer, " RETURNING ")]
		}
		if !strings.HasSuffix(outer, ") AND "+f.s.cond) {
			t.Errorf("%s: the outer WHERE does not end with the condition:\n%s", f.name, f.s.SQL)
		}
		if strings.Contains(f.s.SQL, "6b1f0e1a") || strings.Contains(f.s.SQL, "1000") ||
			strings.Contains(f.s.SQL, "delete_organization") {
			t.Errorf("%s: a value in the text", f.name)
		}
		for _, word := range []string{"TRUNCATE", "UPDATE", "INSERT", "DROP ", "CASCADE", "COPY"} {
			if strings.Contains(strings.ReplaceAll(f.s.SQL, `"x; DROP TABLE y"`, ""), word) {
				t.Errorf("%s: %s in a deletion", f.name, word)
			}
		}
	}
	// the cascade guard: reads only, the two chains with their own aliases
	g := crossRefStmt([]link{parent("public", "note", "doc_id"), direct}, []string{"doc_id"},
		[]link{{schema: "public", table: "doc", form: FormDirect, column: "org_id"}}, []string{"id"}, TypeUUID)
	fmt.Fprintf(&b, "-- cascade guard\n%s\n", g.SQL)
	if !strings.HasPrefix(g.SQL, "SELECT count(*) FROM (SELECT 1 FROM ") || strings.Contains(g.SQL, "DELETE") ||
		!strings.Contains(g.SQL, `c1."id" = c0."doc_id"`) || !strings.Contains(g.SQL, `t0."org_id" = $1::uuid`) {
		t.Errorf("cascade guard: %s", g.SQL)
	}
	fmt.Fprintf(&b, "-- lock\n%s\n%s\n", sqlTryLock, sqlUnlock)
	golden(t, "delete-statements.golden", b.String())
}

// TestDeleteNeedsConfirmation: without the caller's statement that this organisation is being deleted, or with one
// made for another organisation, or with a check login, Delete refuses before it touches the connection (nil here).
func TestDeleteNeedsConfirmation(t *testing.T) {
	p := &Plan{Login: LoginDelete, m: Map{Delete: Delete{By: ByMatura, Batch: 1000}}}
	a, b := uuid.New(), uuid.New()
	for name, tc := range map[string]struct {
		tenant  uuid.UUID
		confirm Deleting
		login   Login
		code    string
	}{
		"none":          {a, Deleting{}, LoginDelete, "confirmation"},
		"another":       {a, ConfirmDeleting(b), LoginDelete, "confirmation"},
		"nil tenant":    {uuid.Nil, ConfirmDeleting(uuid.Nil), LoginDelete, "confirmation"},
		"a check login": {a, ConfirmDeleting(a), LoginCheck, "login"},
	} {
		p.Login = tc.login
		r, err := p.Delete(context.Background(), nil, tc.tenant, tc.confirm, Options{})
		if err == nil || r.Result != ResultFailed || r.Error == nil || r.Error.Code != tc.code || r.Kind != KindDelete {
			t.Errorf("%s: %v %s", name, err, jsonText(r))
		}
		if tc.code == "confirmation" && !errors.Is(err, ErrNotConfirmed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
