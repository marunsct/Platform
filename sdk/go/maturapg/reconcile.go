// SPDX-License-Identifier: Apache-2.0

package maturapg

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	matura "github.com/marunsct/Platform/sdk/go"
)

// ApplyLeft gives the tenants that left (entries of the index's TenantsLeft) the events they missed, with their hooks,
// in the caller's transaction (matura.LeftEvents). A tenant the app does not hold needs nothing.
func (c *Contract) ApplyLeft(ctx context.Context, tx pgx.Tx, app string, left []matura.TenantLeft) error {
	if len(left) == 0 {
		return nil
	}
	ids := make([]string, 0, len(left))
	for _, l := range left {
		if id := leftID(l); id != "" {
			ids = append(ids, id)
		}
	}
	rows, err := tx.Query(ctx, `SELECT id::text, version FROM matura_tenant WHERE id::text = ANY($1)`, ids)
	if err != nil {
		return err
	}
	held := map[string]int64{}
	for rows.Next() {
		var id string
		var v int64
		if err := rows.Scan(&id, &v); err != nil {
			rows.Close()
			return err
		}
		held[id] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, l := range left {
		local, ok := held[leftID(l)]
		if !ok {
			continue
		}
		for _, e := range matura.LeftEvents(app, l, local) {
			if _, err := c.Apply(ctx, tx, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func leftID(l matura.TenantLeft) string {
	var t struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(l.Tenant, &t) != nil {
		return ""
	}
	return uuidOf(t.ID)
}

// Reconcile repairs, after a whole snapshot was applied, what it cannot carry as rows (contract §7): every role the
// index does not name is deleted, with its grants revoked, and every tenant the app holds that the index names neither
// as having the app (tenants) nor as having left (listed holds both) is marked deleted and its matura.tenant.deleted
// hooks run. Only rows not newer than the index's AsOfVersion are touched (an index without one changes nothing).
// Run it in one transaction.
func (c *Contract) Reconcile(ctx context.Context, tx pgx.Tx, index *matura.SnapshotIndex, listed []string) error {
	if index.AsOfVersion <= 0 {
		return nil // a maturad from before as_of_version: nothing to compare with
	}
	for _, st := range matura.ReconcileStatements(matura.RoleNames(index.Roles), index.AsOfVersion) {
		if _, err := tx.Exec(ctx, st.SQL, st.Args...); err != nil {
			return err
		}
	}
	if listed == nil {
		listed = []string{}
	}
	rows, err := tx.Query(ctx, matura.StaleTenantsSQL, listed, index.AsOfVersion)
	if err != nil {
		return err
	}
	type stale struct {
		id      string
		version int64
		row     string
	}
	var gone []stale
	for rows.Next() {
		var s stale
		if err := rows.Scan(&s.id, &s.version, &s.row); err != nil {
			rows.Close()
			return err
		}
		gone = append(gone, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, s := range gone {
		if _, err := tx.Exec(ctx, matura.MarkTenantDeletedSQL, s.id); err != nil {
			return err
		}
		if _, err := c.Apply(ctx, tx, matura.GoneEvent(json.RawMessage(s.row), s.id, s.version)); err != nil {
			return err
		}
	}
	return nil
}

// listedIn is every tenant id an index names: those that have the app and those that left.
func listedIn(index *matura.SnapshotIndex) []string {
	out := make([]string, 0, len(index.Tenants)+len(index.TenantsLeft))
	for _, t := range index.Tenants {
		if id := uuidOf(t); id != "" {
			out = append(out, id)
		}
	}
	for _, l := range index.TenantsLeft {
		if id := leftID(l); id != "" {
			out = append(out, id)
		}
	}
	return out
}
