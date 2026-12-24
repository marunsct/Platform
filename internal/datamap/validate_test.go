// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
)

var mainShared = []Service{{Name: "main", Kind: "postgres", Modes: []string{"shared"}}}

// decode reads a data block as the manifest does.
func decode(t *testing.T, s string) *Data {
	t.Helper()
	var d Data
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		t.Fatalf("decode: %v\n%s", err, s)
	}
	return &d
}

// one is a data block with one service "main" whose map holds the tables given (JSON array text) and extra fields.
func one(tables, extra string) string {
	if extra != "" {
		extra = ", " + extra
	}
	return `{"version": 1, "services": {"main": {"tables": ` + tables + extra + `}}}`
}

func TestNormalizeRefuses(t *testing.T) {
	long := strings.Repeat("a", 64)
	cases := []struct {
		name, data, want string
		services         []Service
	}{
		{"version 2", `{"version": 2, "services": {"main": {"tables": [{"name": "a", "column": "org"}]}}}`, "version", nil},
		{"no version", `{"services": {"main": {"tables": [{"name": "a", "column": "org"}]}}}`, "version", nil},
		{"no services", `{"version": 1, "services": {}}`, "services", nil},
		{"unknown service", `{"version": 1, "services": {"other": {"tables": [{"name": "a", "column": "org"}]}}}`,
			"not a storage service", nil},
		{"valkey service", `{"version": 1, "services": {"cache": {"tables": [{"name": "a", "column": "org"}]}}}`,
			"valkey", []Service{{Name: "cache", Kind: "valkey", Modes: []string{"shared"}}}},
		{"schema mode only", one(`[{"name": "a", "column": "org"}]`, ""), "mode shared",
			[]Service{{Name: "main", Kind: "postgres", Modes: []string{"schema"}}}},
		{"database mode only", one(`[{"name": "a", "column": "org"}]`, ""), "mode shared",
			[]Service{{Name: "main", Kind: "postgres", Modes: []string{"database", "schema"}}}},
		{"null map", `{"version": 1, "services": {"main": null}}`, "no map", nil},
		{"unknown field in a table", one(`[{"name": "a", "column": "org", "kepp": {}}]`, ""), "unknown field", nil},
		{"unknown field in the map", one(`[{"name": "a", "column": "org"}]`, `"tenants": {}`), "unknown field", nil},
		{"unknown field at the top", `{"version": 1, "services": {"main": {"tables": [{"name": "a", "column": "o"}]}}, "x": 1}`,
			"unknown field", nil},
		{"no tables", one(`[]`, ""), "tables must hold", nil},
		{"delete.by", one(`[{"name": "a", "column": "org"}]`, `"delete": {"by": "everyone"}`), "delete.by", nil},
		{"batch too small", one(`[{"name": "a", "column": "org"}]`, `"delete": {"batch": 99}`), "batch", nil},
		{"batch too large", one(`[{"name": "a", "column": "org"}]`, `"delete": {"batch": 10001}`), "batch", nil},
		{"tenant.type", one(`[{"name": "a", "column": "org"}]`, `"tenant": {"type": "int"}`), "tenant.type", nil},
		{"schema pg_catalog", one(`[{"name": "a", "column": "org"}]`, `"schema": "pg_catalog"`), "Postgres's own", nil},
		{"schema information_schema", one(`[{"name": "a", "column": "org"}]`, `"schema": "information_schema"`),
			"Postgres's own", nil},
		{"schema pg_x", one(`[{"name": "a", "column": "org"}]`, `"schema": "pg_x"`), "Postgres's own", nil},
		{"table in pg_catalog", one(`[{"name": "pg_catalog.pg_class", "column": "org"}]`, ""), "Postgres's own", nil},
		{"session key without dot", one(`[{"name": "a", "column": "org"}]`, `"session": {"role": "x"}`),
			"custom setting", nil},
		{"session key search_path", one(`[{"name": "a", "column": "org"}]`, `"session": {"search_path": "x"}`),
			"custom setting", nil},
		{"session key pg_x.y", one(`[{"name": "a", "column": "org"}]`, `"session": {"pg_x.y": "x"}`),
			"Postgres's own", nil},
		{"session key pg.y", one(`[{"name": "a", "column": "org"}]`, `"session": {"pg.y": "x"}`), "Postgres's own", nil},
		// review L5: an extension's settings need a superuser, or change what the server does
		{"session key pgaudit.log", one(`[{"name": "a", "column": "org"}]`, `"session": {"pgaudit.log": "x"}`),
			"belongs to a Postgres extension", nil},
		{"session key auto_explain.x", one(`[{"name": "a", "column": "org"}]`, `"session": {"auto_explain.log_min_duration": "0"}`),
			"belongs to a Postgres extension", nil},
		// review L4: names that read differently from what they are
		{"right-to-left override in a table", one(`[{"name": "a\u202eb", "column": "org"}]`, ""), "format character", nil},
		{"zero-width space in a column", one(`[{"name": "a", "column": "or\u200bg"}]`, ""), "format character", nil},
		{"line separator in a table", one(`[{"name": "a\u2028b", "column": "org"}]`, ""), "format character", nil},
		{"session key upper case", one(`[{"name": "a", "column": "org"}]`, `"session": {"App.x": "x"}`),
			"custom setting", nil},
		{"session value with quote", one(`[{"name": "a", "column": "org"}]`, `"session": {"app.x": "a'b"}`),
			"session setting", nil},
		{"session value with space", one(`[{"name": "a", "column": "org"}]`, `"session": {"app.x": "a b"}`),
			"session setting", nil},
		{"session value tenant id inside", one(`[{"name": "a", "column": "org"}]`,
			`"session": {"app.x": "org:{tenant_id}"}`), "session setting", nil},
		{"nine session settings", one(`[{"name": "a", "column": "org"}]`, `"session": {"a.a": "", "a.b": "", `+
			`"a.c": "", "a.d": "", "a.e": "", "a.f": "", "a.g": "", "a.h": "", "a.i": ""}`), "at most 8", nil},
		{"protection", one(`[{"name": "a", "column": "org"}]`, `"protection": "trust"`), "protection", nil},
		{"runtime role with quote", one(`[{"name": "a", "column": "org"}]`, `"runtime_role": "a\"b"`), "double quote", nil},
		{"table name with quote", one(`[{"name": "a\"b", "column": "org"}]`, ""), "double quote", nil},
		{"table name two dots", one(`[{"name": "a.b.c", "column": "org"}]`, ""), "more than one dot", nil},
		{"table name 64 bytes", one(`[{"name": "`+long+`", "column": "org"}]`, ""), "longer than 63", nil},
		{"table name 64 bytes of UTF-8", one(`[{"name": "`+strings.Repeat("é", 32)+`", "column": "org"}]`, ""),
			"longer than 63", nil},
		{"table name empty", one(`[{"name": "", "column": "org"}]`, ""), "empty", nil},
		{"table name leading space", one(`[{"name": " a", "column": "org"}]`, ""), "space", nil},
		{"table name trailing space", one(`[{"name": "a ", "column": "org"}]`, ""), "space", nil},
		{"table name NUL", one(`[{"name": "a\u0000b", "column": "org"}]`, ""), "control", nil},
		{"table name newline", one(`[{"name": "a\nb", "column": "org"}]`, ""), "control", nil},
		{"column with dot", one(`[{"name": "a", "column": "o.rg"}]`, ""), "dot", nil},
		{"column empty", one(`[{"name": "a"}]`, ""), "empty", nil},
		{"table listed twice", one(`[{"name": "a", "column": "org"}, {"name": "public.a", "column": "org"}]`, ""),
			"listed twice", nil},
		{"table in tables and shared", one(`[{"name": "a", "column": "org"}]`, `"shared": [{"name": "a", "reason": "r"}]`),
			"listed twice", nil},
		{"contract table", one(`[{"name": "matura_membership", "column": "tenant_id"}]`, ""), "contract", nil},
		{"contract table in shared", one(`[{"name": "a", "column": "org"}]`,
			`"shared": [{"name": "matura_inbox", "reason": "r"}]`), "contract", nil},
		{"parent and starts_with", one(`[{"name": "p", "column": "org"}, {"name": "a", "column": "pid", "parent": "p", `+
			`"starts_with": {"separator": "."}}]`, ""), "not both", nil},
		{"parent not listed", one(`[{"name": "a", "column": "pid", "parent": "p"}]`, ""), "not an entry of tables", nil},
		{"parent in shared", one(`[{"name": "a", "column": "pid", "parent": "p"}]`, `"shared": [{"name": "p", "reason": "r"}]`),
			"not an entry of tables", nil},
		{"own parent", one(`[{"name": "a", "column": "id", "parent": "a"}]`, ""), "own parent", nil},
		{"cycle of parents", one(`[{"name": "a", "column": "b_id", "parent": "b"}, {"name": "b", "column": "a_id", `+
			`"parent": "a"}]`, ""), "circle", nil},
		{"link", one(`[{"name": "p", "column": "org"}, {"name": "a", "column": "pid", "parent": "p", "link": "weak"}]`, ""),
			"link must be", nil},
		{"link without parent", one(`[{"name": "a", "column": "org", "link": "soft"}]`, ""), "belong to an entry with a parent", nil},
		{"parent_column without parent", one(`[{"name": "a", "column": "org", "parent_column": "x"}]`, ""),
			"belong to an entry with a parent", nil},
		{"parent_column with quote", one(`[{"name": "p", "column": "org"}, {"name": "a", "column": "pid", "parent": "p", `+
			`"parent_column": "a\"b"}]`, ""), "parent_column", nil},
		{"separator missing", one(`[{"name": "a", "column": "prefix", "starts_with": {"before": "org:"}}]`, ""),
			"separator", nil},
		{"separator two characters", one(`[{"name": "a", "column": "prefix", "starts_with": {"separator": ".."}}]`, ""),
			"separator", nil},
		{"separator percent", one(`[{"name": "a", "column": "prefix", "starts_with": {"separator": "%"}}]`, ""),
			"separator", nil},
		{"before with percent", one(`[{"name": "a", "column": "prefix", "starts_with": {"before": "org%", "separator": "."}}]`, ""),
			"before", nil},
		{"before too long", one(`[{"name": "a", "column": "prefix", "starts_with": {"before": "`+strings.Repeat("o", 33)+
			`", "separator": "."}}]`, ""), "before", nil},
		{"keep without values", one(`[{"name": "a", "column": "org", "keep": {"column": "action", "in": []}}]`, ""),
			"keep.in", nil},
		{"keep nine values", one(`[{"name": "a", "column": "org", "keep": {"column": "action", "in": ["1","2","3","4",`+
			`"5","6","7","8","9"]}}]`, ""), "keep.in", nil},
		{"keep value too long", one(`[{"name": "a", "column": "org", "keep": {"column": "action", "in": ["`+
			strings.Repeat("x", 65)+`"]}}]`, ""), "keep.in", nil},
		{"keep value twice", one(`[{"name": "a", "column": "org", "keep": {"column": "action", "in": ["x", "x"]}}]`, ""),
			"twice", nil},
		{"keep column with dot", one(`[{"name": "a", "column": "org", "keep": {"column": "a.b", "in": ["x"]}}]`, ""),
			"keep.column", nil},
		{"protection app under rls without reason", one(`[{"name": "a", "column": "org", "protection": "app"}]`,
			`"protection": "rls"`), "needs a reason", nil},
		{"table protection", one(`[{"name": "a", "column": "org", "protection": "none"}]`, ""), "protection", nil},
		{"reason too long", one(`[{"name": "a", "column": "org", "reason": "`+strings.Repeat("r", 201)+`"}]`, ""),
			"reason", nil},
		{"reason on two lines", one(`[{"name": "a", "column": "org", "reason": "a\nb"}]`, ""), "one line", nil},
		{"person erase", one(`[{"name": "a", "column": "org", "person": {"column": "user_id", "erase": "forget"}}]`, ""),
			"erase", nil},
		{"person clear without columns", one(`[{"name": "a", "column": "org", "person": {"column": "user_id", `+
			`"erase": "clear"}}]`, ""), "clear", nil},
		{"person delete with clear", one(`[{"name": "a", "column": "org", "person": {"column": "user_id", `+
			`"erase": "delete", "clear": ["email"]}}]`, ""), "clear", nil},
		{"secret is the organisation column", one(`[{"name": "a", "column": "org", "secret": ["org"]}]`, ""),
			"secret column", nil},
		{"secret is the keep column", one(`[{"name": "a", "column": "org", "secret": ["action"], `+
			`"keep": {"column": "action", "in": ["x"]}}]`, ""), "secret column", nil},
		{"secret is a parent's column", one(`[{"name": "p", "column": "org", "secret": ["id"]}, `+
			`{"name": "a", "column": "pid", "parent": "p"}]`, ""), "secret column", nil},
		{"app_export with matura deleting", `{"version": 1, "services": {"main": {"delete": {"by": "matura"}, ` +
			`"app_export": "https://a.example/export", "tables": [{"name": "a", "column": "org"}]}}}`, "delete.by app", nil},
		{"app_export over http", `{"version": 1, "services": {"main": {"app_export": "http://a.example/export", ` +
			`"tables": [{"name": "a", "column": "org"}]}}}`, "https", nil},
		{"app_export with a sign-in", `{"version": 1, "services": {"main": {"app_export": "https://u:p@a.example/x", ` +
			`"tables": [{"name": "a", "column": "org"}]}}}`, "https", nil},
		{"app_export with a space", `{"version": 1, "services": {"main": {"app_export": "https://a.example/a b", ` +
			`"tables": [{"name": "a", "column": "org"}]}}}`, "without spaces", nil},
		{"secret twice", one(`[{"name": "a", "column": "org", "secret": ["x", "x"]}]`, ""), "twice", nil},
		{"shared without reason", one(`[{"name": "a", "column": "org"}]`, `"shared": [{"name": "s"}]`), "reason", nil},
		{"shared column with quote", one(`[{"name": "a", "column": "org"}]`,
			`"shared": [{"name": "s", "reason": "r", "column": "a\"b"}]`), "column", nil},
		{"files root path", one(`[{"name": "a", "column": "org"}]`,
			`"files": [{"root": "/data", "layout": "folder-per-tenant"}]`), "root", nil},
		{"files layout", one(`[{"name": "a", "column": "org"}]`,
			`"files": [{"root": "w", "layout": "folder-per-project"}]`), "layout", nil},
		{"files per row without table", one(`[{"name": "a", "column": "org"}]`,
			`"files": [{"root": "w", "layout": "folder-per-row", "column": "id"}]`), "table", nil},
		{"files per row unknown table", one(`[{"name": "a", "column": "org"}]`,
			`"files": [{"root": "w", "layout": "folder-per-row", "table": "b", "column": "id"}]`), "not an entry", nil},
		{"files per tenant with table", one(`[{"name": "a", "column": "org"}]`,
			`"files": [{"root": "w", "layout": "folder-per-tenant", "table": "a"}]`), "no table", nil},
		{"objects prefix without id", one(`[{"name": "a", "column": "org"}]`,
			`"objects": [{"store": "uploads", "prefix": "org/"}]`), "prefix", nil},
		{"objects prefix with two ids", one(`[{"name": "a", "column": "org"}]`,
			`"objects": [{"store": "uploads", "prefix": "{tenant_id}/{tenant_id}"}]`), "prefix", nil},
		{"keys prefix with space", one(`[{"name": "a", "column": "org"}]`,
			`"keys": [{"store": "cache", "prefix": "a b:{tenant_id}"}]`), "prefix", nil},
		{"outside who", `{"version": 1, "services": {"main": {"tables": [{"name": "a", "column": "o"}]}}, ` +
			`"outside": [{"what": "x", "who": "nobody"}]}`, "who", nil},
		{"outside empty what", `{"version": 1, "services": {"main": {"tables": [{"name": "a", "column": "o"}]}}, ` +
			`"outside": [{"what": " ", "who": "app"}]}`, "what", nil},
		{"chain of 9 links", one(chainTables(9), ""), "longer than 8", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			services := c.services
			if services == nil {
				services = mainShared
			}
			err := decode(t, c.data).Normalize(services)
			var inv *InvalidError
			if !errors.As(err, &inv) {
				t.Fatalf("want an InvalidError, got %v", err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not say %q", err, c.want)
			}
		})
	}
}

// chainTables is a map of tables t0 (direct) to tn, each the child of the one before.
func chainTables(n int) string {
	var b strings.Builder
	b.WriteString(`[{"name": "t0", "column": "org"}`)
	for i := 1; i <= n; i++ {
		b.WriteString(`, {"name": "t` + strconv.Itoa(i) + `", "column": "pid", "parent": "t` + strconv.Itoa(i-1) + `"}`)
	}
	b.WriteString("]")
	return b.String()
}

func TestNormalizeAccepts(t *testing.T) {
	cases := map[string]string{
		"names that need quoting": one(`[{"name": "Order", "column": "user"}, {"name": "my table", "column": "Org Id"},`+
			` {"name": "tête", "column": "select"}, {"name": "My Schema.x; DROP TABLE y", "column": "org"}]`, ""),
		"chain of 8 links":        one(chainTables(8), ""),
		"a prefix":                one(`[{"name": "store", "column": "prefix", "starts_with": {"before": "org:", "separator": "."}}]`, ""),
		"a prefix without before": one(`[{"name": "store", "column": "prefix", "starts_with": {"separator": "#"}}]`, ""),
		"rls with a table on app": one(`[{"name": "a", "column": "org", "protection": "app", "reason": "why"}]`,
			`"protection": "rls"`),
		"a table on rls under app": one(`[{"name": "a", "column": "org", "protection": "rls"}]`, ""),
		"63 bytes":                 one(`[{"name": "`+strings.Repeat("a", 63)+`", "column": "org"}]`, ""),
		"session":                  one(`[{"name": "a", "column": "org"}]`, `"session": {"app.tenant": "{tenant_id}", "app.all": "off", "a_b.c_d": ""}`),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if err := decode(t, data).Normalize(mainShared); err != nil {
				t.Fatal(err)
			}
		})
	}
	// several services, one of them with two modes
	d := decode(t, `{"version": 1, "services": {"main": {"tables": [{"name": "a", "column": "org"}]}, "audit": {"tables": [{"name": "e", "column": "org"}], "delete": {"by": "matura"}}}}`)
	if err := d.Normalize([]Service{{Name: "main", Kind: "postgres", Modes: []string{"shared"}},
		{Name: "audit", Kind: "postgres", Modes: []string{"schema", "shared"}}}); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeFillsDefaults(t *testing.T) {
	d := decode(t, one(`[{"name": "b", "column": "pid", "parent": "a", "export": true}, {"name": "a", "column": "org",
		"secret": ["z", "y"], "export": false, "keep": {"column": "k", "in": ["b", "a"]}}]`,
		`"shared": [{"name": "z", "reason": " r "}, {"name": "other.y", "reason": "r"}], "files": [], "objects": []`))
	if err := d.Normalize(mainShared); err != nil {
		t.Fatal(err)
	}
	m := d.Services["main"]
	if m.Delete != (Delete{By: ByApp, Batch: 1000}) || m.Tenant.Type != TypeUUID || m.Schema != "public" ||
		m.Protection != ProtectionApp {
		t.Fatalf("defaults: %+v", m)
	}
	if m.Tables[0].Name != "public.a" || m.Tables[1].Name != "public.b" || m.Tables[1].Parent != "public.a" ||
		m.Tables[1].ParentColumn != "id" || m.Tables[1].Link != LinkFK {
		t.Fatalf("tables: %+v", m.Tables)
	}
	if m.Tables[1].Export != nil || m.Tables[0].Export == nil || *m.Tables[0].Export {
		t.Fatalf("export: %+v", m.Tables)
	}
	if strings.Join(m.Tables[0].Secret, ",") != "y,z" || strings.Join(m.Tables[0].Keep.In, ",") != "a,b" {
		t.Fatalf("sorting: %+v", m.Tables[0])
	}
	if m.Shared[0].Name != "other.y" || m.Shared[1].Name != "public.z" || m.Shared[1].Reason != "r" {
		t.Fatalf("shared: %+v", m.Shared)
	}
	if m.Files != nil || m.Objects != nil {
		t.Fatalf("empty arrays stay: %+v", m)
	}
}

func TestHashStable(t *testing.T) {
	a := decode(t, one(`[{"name": "a", "column": "org"}, {"name": "b", "column": "pid", "parent": "a"}]`,
		`"shared": [{"name": "y", "reason": "r"}, {"name": "x", "reason": "r"}]`))
	b := decode(t, one(`[{"name": "public.b", "column": "pid", "parent": "public.a", "parent_column": "id", "link": "fk"},`+
		` {"name": "a", "column": "org"}]`, `"shared": [{"name": "x", "reason": "r"}, {"name": "y", "reason": "r"}],`+
		` "delete": {"by": "app", "batch": 1000}, "schema": "public"`))
	for _, d := range []*Data{a, b} {
		if err := d.Normalize(mainShared); err != nil {
			t.Fatal(err)
		}
	}
	h := a.Services["main"].Hash()
	if !strings.HasPrefix(h, "sha256:") || len(h) != 71 {
		t.Fatalf("hash %q", h)
	}
	if b.Services["main"].Hash() != h {
		t.Fatal("the same map written in another order or with its defaults has another hash")
	}
	// normalising twice, and through a stored round trip, changes nothing
	raw, _ := json.Marshal(a)
	again := decode(t, string(raw))
	if err := again.Normalize(mainShared); err != nil {
		t.Fatal(err)
	}
	if again.Services["main"].Hash() != h {
		t.Fatal("the hash changed through a round trip")
	}
	raw2, _ := json.Marshal(again)
	if string(raw) != string(raw2) {
		t.Fatalf("a round trip changed the block:\n%s\n%s", raw, raw2)
	}
	// a change of meaning changes the hash
	c := decode(t, one(`[{"name": "a", "column": "org"}, {"name": "b", "column": "pid", "parent": "a"}]`,
		`"shared": [{"name": "y", "reason": "r"}, {"name": "x", "reason": "r"}], "delete": {"by": "matura"}`))
	if err := c.Normalize(mainShared); err != nil {
		t.Fatal(err)
	}
	if c.Services["main"].Hash() == h {
		t.Fatal("delete.by does not change the hash")
	}
}

func TestAgentCanvasDraft(t *testing.T) {
	raw, err := os.ReadFile("testdata/agentcanvas.json")
	if err != nil {
		t.Fatal(err)
	}
	d := decode(t, string(raw))
	if err := d.Normalize(mainShared); err != nil {
		t.Fatal(err)
	}
	m := d.Services["main"]
	if len(m.Tables) != 67 || len(m.Shared) != 7 || len(d.Outside) != 8 {
		t.Fatalf("%d tables, %d shared, %d outside", len(m.Tables), len(m.Shared), len(d.Outside))
	}
}

// TestHashGolden pins the hash of a map: approvals, the evidence of deletions under way and `matura data agent` compare
// it with a hash another release computed. When this test fails, the change breaks them; see CONTRIBUTING.md.
func TestHashGolden(t *testing.T) {
	raw, err := os.ReadFile("testdata/agentcanvas.json")
	if err != nil {
		t.Fatal(err)
	}
	d := decode(t, string(raw))
	if err := d.Normalize(mainShared); err != nil {
		t.Fatal(err)
	}
	const want = "sha256:f9007b9396ca33ea68ae2d075de686e525de4b08416263e86f79cd74fa3595f9"
	if got := d.Services["main"].Hash(); got != want {
		t.Fatalf("the hash of testdata/agentcanvas.json is %s, was %s", got, want)
	}
}

func TestStoredBlockToleratesUnknownFields(t *testing.T) {
	// a manifest stored by a newer binary still reads; only Normalize, which input goes through, refuses
	var d Data
	if err := json.Unmarshal([]byte(`{"version": 1, "future": true, "services": {}}`), &d); err != nil {
		t.Fatal(err)
	}
	if err := d.Normalize(mainShared); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("Normalize: %v", err)
	}
}
