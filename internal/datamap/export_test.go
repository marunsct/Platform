// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"strings"
	"testing"
)

func TestFileNames(t *testing.T) {
	used := map[string]bool{ExportManifestFile: true}
	for _, tc := range []struct{ in, want string }{
		{"public.note", "public.note.ndjson"},
		{"public.Odd Table/1", "public.Odd_Table_1.ndjson"},
		{"public.Odd_Table_1", "public.Odd_Table_1-2.ndjson"}, // the same name once the odd characters are gone
		{"../x", "_x.ndjson"},
		{"..", "table.ndjson"},
		{"é", "_.ndjson"},
	} {
		if got := fileName(tc.in, used); got != tc.want {
			t.Errorf("fileName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestExportGrantsNeedTheDatabase(t *testing.T) {
	m := mapOf(t, agentMap)
	if _, err := Grants(m, PurposeExport, "r"); err == nil || !strings.Contains(err.Error(), "from-database") {
		t.Fatalf("offline export grants: %v", err)
	}
	if _, err := Grants(m, "nonsense", "r"); err == nil {
		t.Fatal("an unknown purpose")
	}
}

func TestExportLinkOnlyForAnAppThatDeletesItself(t *testing.T) {
	m := mapOf(t, agentMap)
	if m.ExportLink() != "" {
		t.Fatal("a map without app_export has no link")
	}
	m.AppExport = "https://a.example/export"
	if m.ExportLink() != m.AppExport {
		t.Fatal("delete.by app with app_export links")
	}
	m.Delete.By = ByMatura
	if m.ExportLink() != "" {
		t.Fatal("an app Matura deletes for is exported by Matura")
	}
}

// Names with spaces and capitals are quoted in the statements Matura prints, and a table with no policy of its
// own form is never printed.
func TestRLSQuotesNamesAndSettings(t *testing.T) {
	m := mapOf(t, `{"protection": "rls", "session": {"app.tenant_id": "{tenant_id}"}, "tables": [
		{"name": "We ird", "column": "Org Id"},
		{"name": "child t", "column": "p id", "parent": "We ird", "parent_column": "i d"},
		{"name": "app only", "column": "org", "protection": "app", "reason": "its code"}]}`)
	out, err := RLS(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`ALTER TABLE "public"."We ird" FORCE ROW LEVEL SECURITY;`,
		`"public"."We ird"."Org Id" = NULLIF(current_setting('app.tenant_id', true), '')::uuid`,
		`EXISTS (SELECT 1 FROM "public"."We ird" AS t1 WHERE t1."i d" = "public"."child t"."p id" AND`,
		`-- Tables the map says the app's own code separates`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
	if strings.Contains(out, `"app only" ENABLE`) {
		t.Error("a table the app separates itself got a policy")
	}
	if !strings.Contains(quoteLiteral(`a'b\c`), `E'a''b\\c'`) {
		t.Errorf("literal: %s", quoteLiteral(`a'b\c`))
	}
}
