// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// TestDataExportTargetNeedsTheApprovedMap: the target of an export exists for the map an operator approved only; an
// approval of another hash, whatever left it there, counts for nothing. A link to the app's own export needs none.
func TestDataExportTargetNeedsTheApprovedMap(t *testing.T) {
	st, pool := setup(t)
	op, km := store.Scope{Operator: true}, newKM(t)
	if _, _, err := st.ApplyApp(ctx, op, dataApp("notes")); err != nil {
		t.Fatal(err)
	}
	owner := user(t, st, "a@acme.test")
	tn := tenant(t, st, owner, "acme")
	if _, err := st.EnableApp(ctx, store.Scope{UserID: owner}, tn.ID, "notes"); err != nil {
		t.Fatal(err)
	}
	login, err := st.PutDataLogin(ctx, op, km, "notes", "main", store.DataLoginExport, ids.New(), goodLogin())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordDataLoginTest(ctx, op, login.ID, "ok", map[string]any{}, ""); err != nil {
		t.Fatal(err)
	}
	target := func() (store.ExportTarget, error) {
		return st.DataExportTarget(ctx, store.Scope{}, km, tn.ID, "notes", "main")
	}
	if got, err := target(); !errors.Is(err, store.ErrExportUnapproved) || got.Access.Password != "" {
		t.Fatalf("never approved: %v", err)
	}
	hash := mustApp(t, st, "notes").Manifest.Data.Services["main"].Hash()
	if _, err := st.ApproveDataMap(ctx, op, "notes", "main", hash, ids.New()); err != nil {
		t.Fatal(err)
	}
	if got, err := target(); err != nil || got.ApprovedHash != hash || got.Access.Password == "" || got.OwnStorage {
		t.Fatalf("approved: %v", err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE app_data_map_approval SET map_hash = 'sha256:other'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := target(); !errors.Is(err, store.ErrExportMapChanged) || got.Access.Password != "" {
		t.Fatalf("another map approved: %v", err)
	}
	if _, _, err := st.ApplyApp(ctx, op, dataApp("notes", datamap.Table{Name: "notebook", Column: "assigned_org"})); err != nil {
		t.Fatal(err)
	}
	if _, err := target(); !errors.Is(err, store.ErrExportUnapproved) {
		t.Fatalf("a changed map: %v", err)
	}
	linked := dataApp("notes")
	linked.Data.Services["main"].AppExport = "https://notes.example/export"
	if _, _, err := st.ApplyApp(ctx, op, linked); err != nil {
		t.Fatal(err)
	}
	if got, err := target(); err != nil || got.Map.ExportLink() == "" || got.Access.Password != "" {
		t.Fatalf("a link: %v", err)
	}
}
