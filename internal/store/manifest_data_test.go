// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/store"
)

// dataManifest is a manifest with storage and a data block, both as JSON text.
func dataManifest(t *testing.T, storage, data string) (store.Manifest, error) {
	t.Helper()
	var m store.Manifest
	raw := `{"slug":"notes","auth":{},"roles":[{"name":"user","permissions":["a.b"]}],"default_role":"user"` +
		storage + `,"data":` + data + `}`
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m, m.Normalize()
}

const notesData = `{"version": 1, "services": {"main": {"tables": [{"name": "notebook", "column": "org_id"},
	{"name": "note", "column": "notebook_id", "parent": "notebook"}]}}}`

func TestManifestData(t *testing.T) {
	m, err := dataManifest(t, ``, notesData)
	if err != nil {
		t.Fatal(err)
	}
	mp := m.Data.Services["main"]
	if mp.Tables[0].Name != "public.note" || mp.Delete.By != "app" {
		t.Fatalf("not normalised: %+v", mp)
	}
	// what maturad stores applies again, says the same, and keeps its hash
	stored, _ := json.Marshal(m)
	var again store.Manifest
	if err := json.Unmarshal(stored, &again); err != nil {
		t.Fatal(err)
	}
	if err := again.Normalize(); err != nil {
		t.Fatal(err)
	}
	if twice, _ := json.Marshal(again); string(twice) != string(stored) {
		t.Fatalf("a stored manifest changed when applied again:\n%s\n%s", stored, twice)
	}
	if again.Data.Services["main"].Hash() != mp.Hash() {
		t.Fatal("the hash changed")
	}
	// a stored manifest without data reads as before
	var plain store.Manifest
	if err := json.Unmarshal([]byte(`{"slug":"notes","tenancy":{"modes":["shared"]}}`), &plain); err != nil ||
		plain.Data != nil {
		t.Fatalf("%v %+v", err, plain.Data)
	}

	for _, c := range []struct{ name, storage, data, want string }{
		{"schema mode only", `,"tenancy":{"modes":["schema"],"managers":["platform"]}`, notesData, "mode shared"},
		{"a map for a cache", `,"services":[{"name":"cache","kind":"valkey"}]`,
			`{"version":1,"services":{"cache":{"tables":[{"name":"a","column":"o"}]}}}`, "postgres services"},
		{"a service the app does not have", ``,
			`{"version":1,"services":{"logs":{"tables":[{"name":"a","column":"o"}]}}}`, "not a storage service"},
		{"a celery service", `,"tenancy":{"modes":["shared"]},"services":[{"name":"jobs","kind":"celery","broker":"q"},
			{"name":"q","kind":"valkey","manager":"platform"}]`,
			`{"version":1,"services":{"jobs":{"tables":[{"name":"a","column":"o"}]}}}`, "not a storage service"},
		{"an unknown field", ``, `{"version":1,"servces":{}}`, "unknown field"},
		{"a parent not listed", ``, `{"version":1,"services":{"main":{"tables":[{"name":"a","column":"o","parent":"b"}]}}}`,
			`parent "public.b" is not an entry of tables`},
	} {
		_, err := dataManifest(t, c.storage, c.data)
		var inv *store.InvalidError
		if !errors.As(err, &inv) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an InvalidError saying %q", c.name, err, c.want)
		}
	}
	// a map on another postgres service that lists shared beside schema, with delete.by matura and manager app
	if _, err := dataManifest(t, `,"services":[{"name":"main","kind":"postgres"},{"name":"audit","kind":"postgres",
		"modes":["schema","shared"],"manager":"app"}]`, `{"version":1,"services":{"audit":{"delete":{"by":"matura"},
		"tables":[{"name":"event","column":"org"}]}}}`); err != nil {
		t.Fatal(err)
	}
}

// TestApplyDataMapChange: the preview names a change of a data map, and an apply records it in the installation's
// audit log.
func TestApplyDataMapChange(t *testing.T) {
	st, _ := setup(t)
	op := store.Scope{Operator: true}
	first, err := dataManifest(t, ``, notesData)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyManifest(ctx, op, first, false); err != nil {
		t.Fatal(err)
	}
	next, err := dataManifest(t, ``, `{"version": 1, "services": {"main": {"delete": {"by": "agent"}, "tables": [
		{"name": "notebook", "column": "org_id"}, {"name": "attachment", "column": "notebook_id", "parent": "notebook"}]}}}`)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := st.ApplyManifest(ctx, op, next, true)
	if err != nil {
		t.Fatal(err)
	}
	var line *store.ManifestChange
	for i, c := range preview.Changes {
		if c.Effect == store.EffectDeletion {
			line = &preview.Changes[i]
		}
	}
	if line == nil || line.Path != "data.services.main" || line.Action != "changed" {
		t.Fatalf("no data map line in %+v", preview.Changes)
	}
	after, _ := json.Marshal(line.After)
	if !strings.Contains(string(after), `"tables_added":["public.attachment"]`) ||
		!strings.Contains(string(after), `"tables_removed":["public.note"]`) ||
		!strings.Contains(string(after), `"delete_by":"agent"`) {
		t.Fatalf("after: %s", after)
	}
	// applying the same manifest again changes nothing and records nothing
	if res, err := st.ApplyManifest(ctx, op, first, false); err != nil || res.Changed {
		t.Fatalf("%v %v", res.Changed, err)
	}
	if _, err := st.ApplyManifest(ctx, op, next, false); err != nil {
		t.Fatal(err)
	}
	items, err := st.ListAudit(ctx, op, store.AuditQuery{Installation: true, Action: "app.data_map.changed"})
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	for _, it := range items {
		var d map[string]any
		_ = json.Unmarshal(it.Data, &d)
		got = append(got, d)
	}
	if len(got) != 2 || got[0]["new_by"] != "agent" || got[0]["action"] != "changed" || got[1]["action"] != "added" ||
		got[1]["app"] != "notes" || got[1]["new_hash"] != first.Data.Services["main"].Hash() {
		t.Fatalf("audit: %v", got)
	}
}
