// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// TestApplyPersonMarksChange: a manifest update that changes what erasing a person removes says so in the preview (a
// line of its own, effect erasure) and, like every change of the map, removes the map's approval (ADR 0012 §23.1). The
// rules of person marks are 422.
func TestApplyPersonMarksChange(t *testing.T) {
	st, _ := setup(t)
	op := store.Scope{Operator: true}
	first, err := dataManifest(t, ``, notesData)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyManifest(ctx, op, first, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApproveDataMap(ctx, op, "notes", "main", first.Data.Services["main"].Hash(), ids.New()); err != nil {
		t.Fatal(err)
	}
	next, err := dataManifest(t, ``, `{"version": 1, "services": {"main": {"tables": [
		{"name": "notebook", "column": "org_id", "person": {"column": "created_by", "erase": "clear", "clear": ["created_by"]}},
		{"name": "note", "column": "notebook_id", "parent": "notebook", "person": {"column": "author", "erase": "delete"}}]}}}`)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := st.ApplyManifest(ctx, op, next, true)
	if err != nil {
		t.Fatal(err)
	}
	var erasure, deletion *store.ManifestChange
	for i, c := range preview.Changes {
		switch c.Effect {
		case store.EffectErasure:
			erasure = &preview.Changes[i]
		case store.EffectDeletion:
			deletion = &preview.Changes[i]
		}
	}
	if erasure == nil || erasure.Path != "data.services.main.person" || erasure.Action != "added" || deletion == nil {
		t.Fatalf("no erasure line in %+v", preview.Changes)
	}
	if after, _ := json.Marshal(erasure.After); !strings.Contains(string(after), `"public.note"`) ||
		!strings.Contains(string(after), `"public.notebook"`) {
		t.Fatalf("after: %s", after)
	}
	if _, err := st.ApplyManifest(ctx, op, next, false); err != nil {
		t.Fatal(err)
	}
	maps, err := st.AppMaps(ctx, mustApp(t, st, "notes"))
	if err != nil || len(maps) != 1 || maps[0].Approved {
		t.Fatalf("the approval stayed after the marks changed: %v %+v", err, maps)
	}

	// a shared table's rows are never deleted by an erasure
	_, err = dataManifest(t, ``, `{"version": 1, "services": {"main": {"tables": [{"name": "notebook", "column": "org_id"}],
		"shared": [{"name": "app_user", "reason": "people", "person": {"column": "id", "erase": "delete"}}]}}}`)
	var inv *store.InvalidError
	if !errors.As(err, &inv) || !strings.Contains(err.Error(), "never deleted") {
		t.Fatalf("a shared table erased by deleting: %v", err)
	}
}

func mustApp(t *testing.T, st *store.Store, slug string) store.App {
	t.Helper()
	a, err := st.GetApp(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	return a
}
