// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// SnapshotEvents turns a snapshot into events the contract applies with the same version rule (no event ids, so not
// de-duplicated).
func SnapshotEvents(s *Snapshot) []*Event {
	var out []*Event
	add := func(obj, typ string, raw json.RawMessage) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			return
		}
		var v struct {
			Version int64 `json:"version"`
		}
		_ = json.Unmarshal(raw, &v)
		out = append(out, &Event{Type: "matura." + typ, Data: EventData{Object: obj, Version: v.Version, Payload: raw}})
	}
	for _, r := range s.Roles {
		add("app_role", "app.role.updated", r)
	}
	add("tenant", "tenant.updated", s.Tenant)
	for _, w := range s.Workspaces {
		add("workspace", "workspace.updated", w)
	}
	for _, m := range s.Memberships {
		add("membership", "membership.updated", m)
	}
	for _, u := range s.Users {
		add("user", "user.updated", u)
	}
	for _, g := range s.Grants {
		add("grant", "grant.added", g)
	}
	add("placement", "placement.updated", s.Placement)
	return out
}

// What a snapshot cannot carry as rows (contract §7; docs/review/2026-11-29-backend.md D1): a role deleted, and a
// tenant that turned the app off or was deleted, while the app was not reading the feed (its cursor expired). After
// the whole snapshot is applied, the app repairs them: the events a tenant that left missed (LeftEvents), every role
// the index does not name and the grants of it (ReconcileStatements), and every tenant the index names neither way
// (StaleTenants, then GoneEvent).

// LeftEvents are the events a tenant that left implies, built from its row and switch as they are now, with their
// versions, so the version rule keeps them from undoing anything newer. Their ids are made from those versions: the
// inbox runs their hooks once even when a bootstrap is repeated. local is the version the app holds of the tenant's
// row (-1: it holds none); a tenant the app never held needs nothing.
func LeftEvents(app string, l TenantLeft, local int64) []*Event {
	if local < 0 {
		return nil
	}
	var t struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Version int64  `json:"version"`
	}
	if json.Unmarshal(l.Tenant, &t) != nil || t.ID == "" {
		return nil
	}
	var out []*Event
	if (t.Status == "deleting" || t.Status == "deleted") && t.Version > local {
		out = append(out, &Event{ID: snapshotEventID("tenant."+t.Status, t.ID, t.Version), Type: "matura.tenant." + t.Status,
			Subject: "tenants/" + t.ID, TenantID: t.ID, Data: EventData{Object: "tenant", Version: t.Version, Payload: l.Tenant}})
	}
	if l.AppStatus == "disabled" {
		payload, _ := json.Marshal(map[string]any{"tenant_id": t.ID, "app": app, "version": l.AppVersion})
		out = append(out, &Event{ID: snapshotEventID("tenant_app.disabled", t.ID, l.AppVersion),
			Type: "matura.tenant_app.disabled", Subject: "tenants/" + t.ID + "/apps/" + app, TenantID: t.ID,
			Data: EventData{Object: "tenant_app", Version: l.AppVersion, Payload: payload}})
	}
	return out
}

// GoneEvent is matura.tenant.deleted for a tenant the app holds (its row as the app holds it, now deleted) that the
// index names neither as having the app nor as having left: purged while the app was not looking. The caller marks the
// row deleted first; the event runs the hooks.
func GoneEvent(row json.RawMessage, id string, version int64) *Event {
	var m map[string]any
	if json.Unmarshal(row, &m) != nil || m == nil {
		m = map[string]any{"id": id}
	}
	m["status"] = "deleted"
	payload, _ := json.Marshal(m)
	return &Event{ID: snapshotEventID("tenant.deleted", id, version), Type: "matura.tenant.deleted",
		Subject: "tenants/" + id, TenantID: id, Data: EventData{Object: "tenant", Version: version, Payload: payload}}
}

func snapshotEventID(what, id string, version int64) string {
	return "matura-snapshot:" + what + ":" + id + ":" + strconv.FormatInt(version, 10)
}

// RoleNames are the names of a snapshot's roles.
func RoleNames(roles []json.RawMessage) []string {
	names := []string{}
	for _, r := range roles {
		var v struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(r, &v) == nil && v.Name != "" {
			names = append(names, v.Name)
		}
	}
	return names
}

// ReconcileStatements mark deleted every role the index does not name, and revoke the active grants of a deleted
// role, when the row's version is not newer than the index's AsOfVersion (a newer one came from the feed after it).
// The versions stay as they are, so any later change of those rows still applies.
func ReconcileStatements(roleNames []string, asOf int64) []Statement {
	if roleNames == nil {
		roleNames = []string{}
	}
	return []Statement{
		{"UPDATE matura_app_role SET status = 'deleted', updated_at = now() WHERE status <> 'deleted' " +
			"AND version <= $2 AND NOT (name = ANY($1))", []any{roleNames, asOf}},
		{"UPDATE matura_role_grant SET status = 'revoked', updated_at = now() WHERE status = 'active' " +
			"AND version <= $1 AND role IN (SELECT name FROM matura_app_role WHERE status = 'deleted')", []any{asOf}},
	}
}

// StaleTenantsSQL lists the tenants the app holds, not deleted and not newer than the index ($2), that the index
// names neither way ($1, every id it names): id, version and the row as JSON for GoneEvent.
const StaleTenantsSQL = "SELECT id::text, version, row_to_json(t)::text FROM matura_tenant t WHERE status <> 'deleted' " +
	"AND version <= $2 AND NOT (id::text = ANY($1))"

// MarkTenantDeletedSQL marks one of those deleted ($1 its id), keeping its version.
const MarkTenantDeletedSQL = "UPDATE matura_tenant SET status = 'deleted' WHERE id = $1"
