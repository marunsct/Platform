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

// TestNormalizeRefusesErasure: the rules of ADR 0012 §23.1 for person marks, person.clear and people.
func TestNormalizeRefusesErasure(t *testing.T) {
	shared := func(extra string) string {
		return `"shared": [{"name": "app_user", "reason": "people"` + extra + `}]`
	}
	people := `"people": {"table": "app_user", "column": "id", "matura_id": "sub", "type": "text"}`
	tokens := `[{"name": "token", "column": "org", "person": {"column": "user_id", "erase": "delete"}}]`
	cases := []struct{ name, data, want string }{
		{"a shared table's rows deleted", one(tokens, shared(`, "person": {"column": "id", "erase": "delete"}`)),
			"never deleted"},
		{"people without a mark", one(`[{"name": "a", "column": "org"}]`, `"people": {"type": "text"}`),
			"marks a person"},
		{"people type", one(tokens, `"people": {"type": "int"}`), "people.type"},
		{"people table not listed", one(tokens, `"people": {"table": "app_user", "matura_id": "sub"}`),
			"must be an entry of shared"},
		{"people table in tables", one(`[{"name": "app_user", "column": "org"}, {"name": "token", "column": "org", `+
			`"person": {"column": "user_id", "erase": "delete"}}]`, `"people": {"table": "app_user", "matura_id": "sub"}`),
			"must be an entry of shared"},
		{"people without matura_id", one(tokens, shared("")+`, "people": {"table": "app_user"}`), "matura_id is required"},
		{"people column without table", one(tokens, `"people": {"column": "id"}`), "belong to a people table"},
		{"people column is matura_id", one(tokens, shared("")+`, "people": {"table": "app_user", "column": "sub", `+
			`"matura_id": "sub"}`), "two columns"},
		{"clear the organisation column", one(`[{"name": "a", "column": "org", "person": {"column": "u", `+
			`"erase": "clear", "clear": ["org"]}}]`, ""), "organisation column"},
		{"clear the keep column", one(`[{"name": "a", "column": "org", "keep": {"column": "action", "in": ["x"]}, `+
			`"person": {"column": "u", "erase": "clear", "clear": ["action"]}}]`, ""), "keep column"},
		{"clear a column a child links to", one(`[{"name": "p", "column": "org", "person": {"column": "u", `+
			`"erase": "clear", "clear": ["id"]}}, {"name": "c", "column": "pid", "parent": "p"}]`, ""), "links to"},
		{"clear a folder's name", one(`[{"name": "p", "column": "org", "person": {"column": "u", "erase": "clear", `+
			`"clear": ["dir"]}}]`, `"files": [{"root": "w", "layout": "folder-per-row", "table": "p", "column": "dir"}]`),
			"folders"},
		{"clear people.matura_id", one(tokens, shared(`, "person": {"column": "id", "erase": "clear", `+
			`"clear": ["sub", "email"]}`)+", "+people), "people.matura_id"},
		{"clear people.column", one(tokens, shared(`, "person": {"column": "id", "erase": "clear", `+
			`"clear": ["id"]}`)+", "+people), "people.column"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := decode(t, c.data).Normalize(mainShared)
			var inv *InvalidError
			if !errors.As(err, &inv) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an InvalidError saying %q, got %v", c.want, err)
			}
		})
	}
}

// TestErasureChangesTheHash: a person mark, a clear list or people changes the map's hash (so the approval goes),
// and the default people block is no change at all.
func TestErasureChangesTheHash(t *testing.T) {
	hash := func(s string) string {
		t.Helper()
		d := decode(t, s)
		if err := d.Normalize(mainShared); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(s, `"person"`) != d.Services["main"].HasPerson() {
			t.Fatalf("HasPerson: %s", s)
		}
		return d.Services["main"].Hash()
	}
	plain := hash(one(`[{"name": "token", "column": "org"}]`, ""))
	marked := hash(one(`[{"name": "token", "column": "org", "person": {"column": "user_id", "erase": "delete"}}]`, ""))
	cleared := hash(one(`[{"name": "token", "column": "org", "person": {"column": "user_id", "erase": "clear", `+
		`"clear": ["user_id"]}}]`, ""))
	text := hash(one(`[{"name": "token", "column": "org", "person": {"column": "user_id", "erase": "delete"}}]`,
		`"people": {"type": "text"}`))
	uuidDefault := hash(one(`[{"name": "token", "column": "org", "person": {"column": "user_id", "erase": "delete"}}]`,
		`"people": {"type": "uuid"}`))
	if plain == marked || marked == cleared || marked == text || uuidDefault != marked {
		t.Fatalf("hashes: plain %s, marked %s, cleared %s, text %s, uuid %s", plain, marked, cleared, text, uuidDefault)
	}
}

// TestEraseStatementForms is the golden file of every statement an erasure writes (ADR 0012 §23.3), and its
// invariants: every DELETE and UPDATE holds its condition in the sub-select that picks the batch and in the outer WHERE;
// on a table of `tables` the condition names the organisation and the person; on a shared table the person, and the
// statement only clears; no value is in the text; a deletion never updates and a clearing never deletes.
func TestEraseStatementForms(t *testing.T) {
	direct := link{schema: "public", table: "token", form: FormDirect, column: "org_id"}
	project := link{schema: "public", table: "project", form: FormDirect, column: "org_id"}
	conv := link{schema: "public", table: "conversation", form: FormParent, column: "project_id", parentColumn: "id"}
	user := link{schema: "public", table: "app_user"}
	event := link{schema: "public", table: "event", form: FormDirect, column: "org_id", parts: true}
	matura := personRef{column: "user_id", family: TypeUUID}
	people := personRef{column: "author", family: TypeText, schema: "public", table: "app_user", id: "id",
		maturaID: "matura sub"}
	keep := &Keep{Column: "action", In: []string{"delete_organization"}}
	forms := []struct {
		name   string
		count  stmt
		run    stmt
		shared bool
		clear  bool
	}{
		{"delete, direct, Matura's id", eraseCountStmt(direct, []link{direct}, TypeText, matura, nil, nil),
			eraseDeleteStmt([]link{direct}, TypeText, matura, nil, []string{"id"}), false, false},
		{"delete, direct, keep, no key", eraseCountStmt(direct, []link{direct}, TypeUUID, matura, keep, nil),
			eraseDeleteStmt([]link{direct}, TypeUUID, matura, keep, nil), false, false},
		{"delete, parent, the app's people", eraseCountStmt(conv, []link{conv, project}, TypeText, people, nil, nil),
			eraseDeleteStmt([]link{conv, project}, TypeText, people, nil, []string{"id"}), false, false},
		{"clear, parent, two columns", eraseCountStmt(conv, []link{conv, project}, TypeText, people, nil,
			[]string{"author", "author name"}), eraseClearStmt(conv, []link{conv, project}, TypeText, people,
			[]string{"author", "author name"}, []string{"id"}), false, true},
		{"clear, shared table of people", eraseCountStmt(user, nil, "", personRef{column: "id", family: TypeText,
			schema: "public", table: "app_user", id: "id", maturaID: "sub"}, nil, []string{"display_name", "email"}),
			eraseClearStmt(user, nil, "", personRef{column: "id", family: TypeText, schema: "public",
				table: "app_user", id: "id", maturaID: "sub"}, []string{"display_name", "email"}, nil), true, true},
		{"delete, no key, partitioned", eraseCountStmt(event, []link{event}, TypeText, matura, nil, nil),
			eraseDeleteStmt([]link{event}, TypeText, matura, nil, nil), false, false},
		{"clear, no key, partitioned", eraseCountStmt(event, []link{event}, TypeText, matura, nil, []string{"name"}),
			eraseClearStmt(event, []link{event}, TypeText, matura, []string{"name"}, nil), false, true},
	}
	const org, person = "6b1f0e1a-0000-4000-8000-00000000000a", "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d11"
	var b strings.Builder
	for _, f := range forms {
		for _, s := range []stmt{f.count, f.run} {
			fmt.Fprintf(&b, "-- %s\n%s\n", f.name, s.SQL)
			for i, v := range s.bindAll(org, person, 1000) {
				fmt.Fprintf(&b, "--   $%d = %#v\n", i+1, v)
			}
			if strings.Contains(s.SQL, org) || strings.Contains(s.SQL, person) || strings.Contains(s.SQL, "1000") ||
				strings.Contains(s.SQL, "delete_organization") {
				t.Errorf("%s: a value in the text", f.name)
			}
		}
		s := f.run
		named := false
		for i, a := range s.args {
			if a.kind == argPerson {
				named = strings.Contains(s.cond, fmt.Sprintf("$%d::", i+1))
			}
		}
		if !named {
			t.Errorf("%s: the condition does not name the person: %q", f.name, s.cond)
		}
		if !f.shared && !strings.Contains(s.cond, `t0."org_id"`) && !strings.Contains(s.cond, `t1."org_id"`) {
			t.Errorf("%s: the condition does not name the organisation: %q", f.name, s.cond)
		}
		if f.shared && (strings.Contains(s.cond, "org_id") || !strings.HasPrefix(s.SQL, "UPDATE ")) {
			t.Errorf("%s: a shared table's statement: %s", f.name, s.SQL)
		}
		if n := strings.Count(s.SQL, s.cond); n != 2 || !strings.HasSuffix(s.SQL, ") AND "+s.cond) {
			t.Errorf("%s: the condition appears %d times, and the outer WHERE must end with it:\n%s", f.name, n, s.SQL)
		}
		switch {
		case f.clear && (strings.Contains(s.SQL, "DELETE") || !strings.Contains(s.cond, "IS NOT NULL")):
			t.Errorf("%s: a clearing that deletes, or clears rows already cleared: %s", f.name, s.SQL)
		case !f.clear && (strings.Contains(s.SQL, "UPDATE") || !strings.HasPrefix(s.SQL, "DELETE FROM ")):
			t.Errorf("%s: a deletion that updates: %s", f.name, s.SQL)
		}
		for _, word := range []string{"TRUNCATE", "INSERT", "DROP ", "CASCADE", "COPY"} {
			if strings.Contains(s.SQL, word) {
				t.Errorf("%s: %s in an erasure", f.name, word)
			}
		}
	}
	golden(t, "erase-statements.golden", b.String())
}

// TestEraseNeedsConfirmation: without the caller's statement that this person is erased in this organisation, with
// one for another organisation or person, or with a check login, ErasePerson refuses before it touches the
// connection (nil here).
func TestEraseNeedsConfirmation(t *testing.T) {
	p := &Plan{Login: LoginDelete, m: Map{Delete: Delete{By: ByMatura, Batch: 1000}}}
	a, b, pa, pb := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for name, tc := range map[string]struct {
		tenant, person uuid.UUID
		confirm        Erasing
		login          Login
		code           string
	}{
		"none":            {a, pa, Erasing{}, LoginDelete, "confirmation"},
		"another org":     {a, pa, ConfirmErasing(b, pa), LoginDelete, "confirmation"},
		"another person":  {a, pa, ConfirmErasing(a, pb), LoginDelete, "confirmation"},
		"nil tenant":      {uuid.Nil, pa, ConfirmErasing(uuid.Nil, pa), LoginDelete, "confirmation"},
		"nil person":      {a, uuid.Nil, ConfirmErasing(a, uuid.Nil), LoginDelete, "confirmation"},
		"a check login":   {a, pa, ConfirmErasing(a, pa), LoginCheck, "login"},
		"an export login": {a, pa, ConfirmErasing(a, pa), LoginExport, "login"},
		"the shared rows": {a, pa, ConfirmErasingShared(pa), LoginDelete, "confirmation"},
	} {
		p.Login = tc.login
		r, err := p.ErasePerson(context.Background(), nil, tc.tenant, tc.person, tc.confirm, Options{})
		if err == nil || r.Result != ResultFailed || r.Error == nil || r.Error.Code != tc.code || r.Kind != KindErase {
			t.Errorf("%s: %v %s", name, err, jsonText(r))
		}
		if tc.code == "confirmation" && !errors.Is(err, ErrErasureNotConfirmed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestEraseSharedNeedsConfirmation: an erasure of the shared rows only (ADR 0012 §23.7) refuses, before it touches the
// connection (nil here), without the statement that this person is erased, with an organisation's statement or one for
// another person, and with a login that does not erase.
func TestEraseSharedNeedsConfirmation(t *testing.T) {
	p := &Plan{Login: LoginDelete, m: Map{Delete: Delete{By: ByMatura, Batch: 1000}}}
	a, pa, pb := uuid.New(), uuid.New(), uuid.New()
	for name, tc := range map[string]struct {
		person  uuid.UUID
		confirm Erasing
		login   Login
		code    string
	}{
		"none":            {pa, Erasing{}, LoginDelete, "confirmation"},
		"an organisation": {pa, ConfirmErasing(a, pa), LoginDelete, "confirmation"},
		"another person":  {pa, ConfirmErasingShared(pb), LoginDelete, "confirmation"},
		"the nil person":  {uuid.Nil, ConfirmErasingShared(uuid.Nil), LoginDelete, "confirmation"},
		"a check login":   {pa, ConfirmErasingShared(pa), LoginCheck, "login"},
		"an export login": {pa, ConfirmErasingShared(pa), LoginExport, "login"},
	} {
		p.Login = tc.login
		r, err := p.ErasePersonShared(context.Background(), nil, tc.person, tc.confirm, Options{})
		if err == nil || r.Result != ResultFailed || r.Error == nil || r.Error.Code != tc.code || r.TenantID != "" {
			t.Errorf("%s: %v %s", name, err, jsonText(r))
		}
	}
}

// TestGrantsForErasure: a delete login may update exactly the columns person.clear lists, and reads the person columns
// and the people table's two columns; without person marks nothing is updatable.
func TestGrantsForErasure(t *testing.T) {
	m := mapOf(t, eraseMap)
	g, err := Grants(m, PurposeDelete, "matura_delete")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`GRANT UPDATE ("created_by") ON TABLE "public"."project" TO "matura_delete";`,
		`GRANT UPDATE ("author_name") ON TABLE "public"."comment" TO "matura_delete";`,
		`GRANT UPDATE ("display_name", "email") ON TABLE "public"."app_user" TO "matura_delete";`,
		`GRANT SELECT ("display_name", "email", "id", "matura_sub") ON TABLE "public"."app_user" TO "matura_delete";`,
	} {
		if !strings.Contains(g, want) {
			t.Errorf("missing: %s\n%s", want, g)
		}
	}
	if n := strings.Count(g, "GRANT UPDATE"); n != 3 {
		t.Errorf("%d UPDATE grants:\n%s", n, g)
	}
	if c, _ := Grants(m, PurposeCheck, "matura_check"); strings.Contains(c, "UPDATE") || strings.Contains(c, "email") {
		t.Errorf("a check login is given more than keys:\n%s", c)
	}
	plain, _ := Grants(mapOf(t, agentMap), PurposeDelete, "r")
	if strings.Contains(plain, "UPDATE") {
		t.Errorf("an update without person marks:\n%s", plain)
	}
}
