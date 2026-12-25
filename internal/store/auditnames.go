// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// maxAuditNames is how many ids of a page are looked up; the events beyond them show ids.
const maxAuditNames = 300

// AuditNames is what the ids in a page of the audit log are called now, by id (an app's by its slug). It is beside the
// events, never in them: no name is part of an event's hash, and the export has none.
type AuditNames struct {
	Users       map[string]string `json:"users"`
	Agents      map[string]string `json:"agents"`
	Apps        map[string]string `json:"apps"`
	Workspaces  map[string]string `json:"workspaces"`
	Collections map[string]string `json:"collections"`
	// Tenants is there for operators only: an organisation's own log is about itself.
	Tenants map[string]string `json:"tenants,omitempty"`
}

// auditIDs are the ids the events name, by what they are ids of, in the order of the events.
type auditIDs struct {
	n                                              int
	seen                                           map[string]bool
	people, workspaces, collections, tenants, apps []string
}

func (a *auditIDs) note(to *[]string, kind, s string) {
	if kind != "app" {
		id, err := uuid.Parse(s)
		if err != nil {
			return
		}
		s = id.String()
	}
	if s == "" || len(s) > 100 || a.n == maxAuditNames || a.seen[kind+s] {
		return
	}
	a.seen[kind+s] = true
	a.n++
	*to = append(*to, s)
}

func auditIDsOf(events []AuditEvent) auditIDs {
	a := auditIDs{seen: map[string]bool{}}
	for _, e := range events {
		for _, id := range []*uuid.UUID{e.Actor.ID, e.Actor.OnBehalfOf} {
			if id != nil {
				a.note(&a.people, "person", id.String())
			}
		}
		segs := strings.Split(e.Target, "/")
		for i := 0; i+1 < len(segs); i++ {
			switch id := segs[i+1]; segs[i] {
			case "members", "users", "agents":
				a.note(&a.people, "person", id)
			case "workspaces":
				a.note(&a.workspaces, "workspace", id)
			case "role-collections":
				a.note(&a.collections, "collection", id)
			case "tenants":
				a.note(&a.tenants, "tenant", id)
			case "apps":
				a.note(&a.apps, "app", id)
			}
		}
		if slug, ok := strings.CutPrefix(e.Action, "app."); ok { // an app's own event: app.<slug>.<name>
			slug, _, _ = strings.Cut(slug, ".")
			a.note(&a.apps, "app", slug)
		}
		var data map[string]any
		if json.Unmarshal(e.Data, &data) != nil {
			continue
		}
		text := func(name string) string { s, _ := data[name].(string); return s }
		for _, f := range []string{"user_id", "subject_id", "owner_id", "person_id", "agent_id", "for"} {
			a.note(&a.people, "person", text(f))
		}
		a.note(&a.workspaces, "workspace", text("workspace_id"))
		a.note(&a.collections, "collection", text("collection_id"))
		a.note(&a.apps, "app", text("app"))
	}
	return a
}

// AuditNames names what the events mention, as far as sc can see it. In an organisation's scope row-level security
// leaves its own members, agents, workspaces and collections, and the apps it has enabled at some time; an id of
// anything else is left out. app_user has no such policy, so people are found through their membership. Someone who
// left is named only while their account is as it was then: what they changed later is not the organisation's to know.
// An erased person is named by the pseudonym the events show. people false leaves people out.
func (s *Store) AuditNames(ctx context.Context, sc Scope, events []AuditEvent, people bool) (AuditNames, error) {
	out := AuditNames{Users: map[string]string{}, Agents: map[string]string{}, Apps: map[string]string{},
		Workspaces: map[string]string{}, Collections: map[string]string{}}
	ids := auditIDsOf(events)
	const mine = ` AND EXISTS (SELECT 1 FROM membership m WHERE m.user_id = u.id
		AND (m.status <> 'removed' OR u.status = 'deleted' OR u.updated_at <= m.updated_at))`
	users := `SELECT u.id::text, CASE WHEN u.status = 'deleted' THEN '' ELSE
			coalesce(nullif(u.display_name, ''), u.email, '') END, u.status = 'deleted'
		FROM app_user u WHERE u.kind = 'human' AND u.id = ANY($1::text[]::uuid[])`
	apps := `SELECT a.slug, a.name, false FROM app a WHERE a.slug = ANY($1::text[])`
	if !sc.Operator {
		users += mine
		apps += ` AND EXISTS (SELECT 1 FROM tenant_app t WHERE t.app_id = a.id)`
		ids.tenants = nil
	} else {
		out.Tenants = map[string]string{}
	}
	if !people {
		users = ""
	}
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		for _, k := range []struct {
			into map[string]string
			ids  []string
			sql  string
		}{
			{out.Users, ids.people, users},
			{out.Agents, ids.people, `SELECT id::text, name, false FROM agent WHERE id = ANY($1::text[]::uuid[])`},
			{out.Apps, ids.apps, apps},
			{out.Workspaces, ids.workspaces, `SELECT id::text, name, false FROM workspace WHERE id = ANY($1::text[]::uuid[])`},
			{out.Collections, ids.collections, `SELECT id::text, name, false FROM role_collection WHERE id = ANY($1::text[]::uuid[])`},
			{out.Tenants, ids.tenants, `SELECT id::text, name, false FROM tenant WHERE id = ANY($1::text[]::uuid[])`},
		} {
			if len(k.ids) == 0 || k.sql == "" {
				continue
			}
			rows, err := tx.Query(ctx, k.sql, k.ids)
			if err != nil {
				return err
			}
			var id, name string
			var erased bool
			if _, err := pgx.ForEachRow(rows, []any{&id, &name, &erased}, func() error {
				if erased {
					name = Pseudonym(uuid.MustParse(id))
				}
				if name != "" {
					k.into[id] = name
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}
