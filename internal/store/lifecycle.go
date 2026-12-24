// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Tenant lifecycle (TN-3, TS10):
//
//	active ⇄ suspended                     :suspend (reason) / :resume, operators
//	active|suspended → pending_deletion    DELETE, owners and operators; restorable until purge_after
//	pending_deletion → (status before)     :restore, owners and operators
//	pending_deletion → deleting            the purger, after purge_after: apps delete the data, placements retire
//	deleting → deleted                     the purger, once every placement is deleted
//
// Apps see pending_deletion as suspended (Tenant.Contract): no access, data kept.

// TenantAction is a lifecycle change.
type TenantAction struct {
	Do        string        // suspend, resume, delete or restore
	Reason    string        // suspend: required; delete: optional
	Grace     time.Duration // delete: time until the purge
	IfVersion int64
}

// ChangeTenantStatus applies a lifecycle action and emits the tenant's contract event.
func (s *Store) ChangeTenantStatus(ctx context.Context, sc Scope, id uuid.UUID, a TenantAction) (Tenant, error) {
	var out Tenant
	err := s.tx(ctx, sc.InTenant(id), func(tx pgx.Tx) error {
		cur, err := scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if a.IfVersion != 0 && a.IfVersion != cur.Version {
			return ErrVersion
		}
		if cur.Status == "deleted" {
			return ErrNotFound
		}
		conflict := func(want string) error {
			return fmt.Errorf("%w: the tenant is %s; this needs it to be %s", ErrConflict, cur.Status, want)
		}
		var set, event string
		reason := nullable(strings.TrimSpace(a.Reason))
		switch a.Do {
		case "suspend":
			if reason == nil {
				return invalid("a reason is required to suspend a tenant")
			}
			if cur.Status != "active" && cur.Status != "suspended" {
				return conflict("active")
			}
			set, event = `status = 'suspended', status_reason = $3`, "tenant.suspended"
		case "resume":
			if cur.Status == "active" {
				out = cur
				return nil
			}
			if cur.Status != "suspended" {
				return conflict("suspended")
			}
			set, event = `status = 'active', status_reason = NULL`, "tenant.reactivated"
		case "delete":
			if cur.Status == "pending_deletion" {
				out = cur
				return nil
			}
			if cur.Status != "active" && cur.Status != "suspended" {
				return conflict("active or suspended")
			}
			// apps see pending_deletion as suspended: the same event as a suspension
			set = fmt.Sprintf(`status = 'pending_deletion', restore_status = status, restore_reason = status_reason,
				status_reason = coalesce($3, status_reason), purge_after = now() + make_interval(secs => %d)`,
				int64(a.Grace/time.Second))
			event = "tenant.suspended"
			if cur.Status == "suspended" {
				event = "tenant.updated"
			}
		case "restore":
			if cur.Status != "pending_deletion" {
				return conflict("pending deletion")
			}
			set = `status = coalesce(restore_status, 'active'), restore_status = NULL, purge_after = NULL,
				status_reason = CASE WHEN restore_status = 'suspended' THEN coalesce(restore_reason, status_reason) END,
				restore_reason = NULL`
			event = "tenant.updated"
		default:
			return invalid("unknown action %q", a.Do)
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		args := []any{id, v}
		if strings.Contains(set, "$3") {
			args = append(args, reason)
		}
		out, err = scanTenant(tx.QueryRow(ctx, `UPDATE tenant SET `+set+`, version = $2, updated_at = now()
			WHERE id = $1 RETURNING `+tenantCols, args...))
		if err != nil {
			return err
		}
		if a.Do == "restore" && out.Status == "active" {
			event = "tenant.reactivated"
		}
		// the provisioner closes or reopens the tenant's database roles at once
		if err := placementsDue(ctx, tx, id); err != nil {
			return err
		}
		if err := emit(ctx, tx, v, id, event, "tenants/"+id.String(), out.Contract()); err != nil {
			return err
		}
		// the event shows what apps see; the audit log also keeps the action, the real status and the reason
		if err := audit(ctx, tx, id, "tenant.status.changed", "tenants/"+id.String(), map[string]any{"action": a.Do,
			"from": cur.Status, "status": out.Status, "reason": out.StatusReason, "purge_after": out.PurgeAfter}); err != nil {
			return err
		}
		// the reason given with this action only: the stored one may be the tenant's own, for its deletion
		return auditOperator(ctx, tx, sc, id, "tenant.status.changed", map[string]any{"action": a.Do, "from": cur.Status,
			"status": out.Status, "reason": reason, "purge_after": out.PurgeAfter})
	})
	return out, err
}

// PurgeDueTenants moves tenants whose grace period is over to deleting: each app is told to delete their data
// (tenant.deleting) and their placements retire, pending invitations are revoked and support access ends.
// Each tenant has its own transaction: one that fails is skipped and reported in the joined error, and the others
// go on. It returns how many tenants it purged.
func (s *Store) PurgeDueTenants(ctx context.Context) (int, error) {
	var due []uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM tenant WHERE status = 'pending_deletion' AND purge_after <= now()
			ORDER BY purge_after LIMIT 100`)
		if err != nil {
			return err
		}
		due, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, id := range due {
		err := s.tx(ctx, Scope{Operator: true, TenantID: id}, func(tx pgx.Tx) error {
			v, err := nextVersion(ctx, tx)
			if err != nil {
				return err
			}
			t, err := scanTenant(tx.QueryRow(ctx, `UPDATE tenant SET status = 'deleting', restore_status = NULL,
				restore_reason = NULL, version = $2, updated_at = now() WHERE id = $1 AND status = 'pending_deletion' AND purge_after <= now()
				RETURNING `+tenantCols, id, v))
			if err != nil {
				return err
			}
			if err := emit(ctx, tx, v, id, "tenant.deleting", "tenants/"+id.String(), t.Contract()); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE invitation SET state = 'revoked' WHERE tenant_id = $1
				AND state = 'pending'`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE support_access SET state = 'ended', ended_at = now()
				WHERE tenant_id = $1 AND state IN ('pending', 'approved')`, id); err != nil {
				return err
			}
			if err := purgeTenantAssistant(ctx, tx, id); err != nil {
				return err
			}
			return retireBindings(ctx, tx, id)
		})
		switch {
		case errors.Is(err, ErrNotFound): // restored meanwhile
		case err != nil:
			errs = append(errs, fmt.Errorf("purging tenant %s: %w", id, err))
		default:
			n++
		}
	}
	return n, errors.Join(errs...)
}

// FinishDeletedTenants marks deleting tenants deleted once none of their placements holds data any more, and removes
// what identifies the tenant's people or claims a shared name (purgeTenantData). Each tenant has its own
// transaction: one that fails is skipped and reported in the joined error, and the others go on.
func (s *Store) FinishDeletedTenants(ctx context.Context) (int, error) {
	n := 0
	var finished []uuid.UUID
	defer func() {
		if s.tenantKeys != nil {
			for _, id := range finished {
				s.tenantKeys.forget(id)
			}
		}
	}()
	var due []uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM tenant t WHERE status = 'deleting' AND NOT EXISTS
			(SELECT 1 FROM binding p WHERE p.tenant_id = t.id AND p.state <> 'deleted') ORDER BY updated_at LIMIT 100`)
		if err != nil {
			return err
		}
		due, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, id := range due {
		err := s.tx(ctx, Scope{Operator: true, TenantID: id}, func(tx pgx.Tx) error {
			// again under the tenant's lock: a binding may have come back or the tenant changed since the list
			var ready bool
			if err := tx.QueryRow(ctx, `SELECT status = 'deleting' AND NOT EXISTS (SELECT 1 FROM binding p
				WHERE p.tenant_id = t.id AND p.state <> 'deleted') FROM tenant t WHERE id = $1 FOR UPDATE`, id).
				Scan(&ready); err != nil {
				return mapErr(err)
			}
			if !ready {
				return ErrNotFound
			}
			v, err := nextVersion(ctx, tx)
			if err != nil {
				return err
			}
			t, err := scanTenant(tx.QueryRow(ctx, `UPDATE tenant SET status = 'deleted', version = $2,
				updated_at = now() WHERE id = $1 RETURNING `+tenantCols, id, v))
			if err != nil {
				return err
			}
			if err := emit(ctx, tx, v, id, "tenant.deleted", "tenants/"+id.String(), t.Contract()); err != nil {
				return err
			}
			if err := disableAuditSinks(ctx, tx, id); err != nil { // recorded one by one; the purge deletes them
				return err
			}
			if err := purgeTenantData(ctx, tx, id); err != nil {
				return err
			}
			return destroyTenantKeys(ctx, tx, id) // crypto-shred (§9.2)
		})
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			errs = append(errs, fmt.Errorf("finishing the deletion of tenant %s: %w", id, err))
		default:
			finished = append(finished, id)
			n++
		}
	}
	return n, errors.Join(errs...)
}

// tenantDataTables are what purgeTenantData deletes of a deleted tenant, in this order (members of groups and
// review items before what they belong to).
var tenantDataTables = []string{"tenant_domain", "scim_token", "scim_group_member", "scim_group_mapping",
	"scim_managed_grant", "scim_group", "scim_user",
	// role collections (collections.go): the links to grants first, the collections last
	"role_collection_grant", "role_collection_assignment", "role_collection_item", "role_collection",
	"invitation", "access_review_item", "access_review",
	"support_access", "agent_consent", "security_policy", "billing_customer", "tenant_export",
	"signup_link", "audit_sink", "token_revocation"}

// purgeTenantData removes, in the caller's transaction, what of a deleted tenant identifies its people or claims a
// name others may want (its verified domains): the rows of tenantDataTables. Memberships become removed, grants
// revoked and agents deleted, with what their rows and accounts say about people cleared, without events (apps had
// tenant.deleting and tenant.deleted). The SSO connection and the agents' clients wait for the purger, which removes
// them from Keycloak. The tenant row (slugs are never used again), bindings, the audit log (its own retention) and
// usage (billing; MATURA_USAGE_RETENTION) stay; keptTables in tenantpurge_test.go names every table that keeps rows,
// and why. It records tenant.data_purged with the counts.
func purgeTenantData(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	counts := map[string]int64{}
	if _, err := tx.Exec(ctx, `UPDATE membership SET signup_link_id = NULL WHERE tenant_id = $1
		AND signup_link_id IS NOT NULL`, tenantID); err != nil {
		return fmt.Errorf("signup_link: %w", err)
	}
	for _, table := range tenantDataTables {
		tag, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE tenant_id = $1`, tenantID)
		if err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
		counts[table] = tag.RowsAffected()
	}
	for _, u := range []struct{ name, sql string }{
		{"membership", `UPDATE membership SET status = 'removed', updated_at = now() WHERE tenant_id = $1
			AND status <> 'removed'`},
		{"role_grant", `UPDATE role_grant SET status = 'revoked', updated_at = now() WHERE tenant_id = $1
			AND status = 'active'`},
		// an agent's account belongs to its tenant alone; people's accounts are never touched here
		{"app_user", `UPDATE app_user u SET status = 'deleted', display_name = NULL, updated_at = now() FROM agent a
			WHERE a.tenant_id = $1 AND u.id = a.id AND u.kind <> 'human'`},
		{"agent", `UPDATE agent SET status = 'deleted', name = client_id, description = NULL, owner_id = NULL,
			created_by = NULL, updated_at = now() WHERE tenant_id = $1`},
		{"tenant_sso", `UPDATE tenant_sso SET remove_idp_at = coalesce(remove_idp_at, now()), sso_only = false
			WHERE tenant_id = $1`},
	} {
		tag, err := tx.Exec(ctx, u.sql, tenantID)
		if err != nil {
			return fmt.Errorf("%s: %w", u.name, err)
		}
		counts[u.name] = tag.RowsAffected()
	}
	return audit(ctx, tx, tenantID, "tenant.data_purged", "tenants/"+tenantID.String(), counts)
}

// PurgeDeletedTenantData purges the data of tenants that were deleted before purgeTenantData existed or removed as
// much, which a migration cannot do because identity providers and agents' clients have to go from Keycloak: deleted
// tenants that still hold a domain, an SSO connection not marked for removal, a sign-up link, an audit destination or
// an agent that is not deleted, up to 100 a call. It returns how many it purged.
func (s *Store) PurgeDeletedTenantData(ctx context.Context) (int, error) {
	var due []uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT t.id FROM tenant t WHERE t.status = 'deleted' AND t.id IN (
				SELECT tenant_id FROM tenant_domain UNION SELECT tenant_id FROM tenant_sso WHERE remove_idp_at IS NULL
				UNION SELECT tenant_id FROM signup_link UNION SELECT tenant_id FROM audit_sink
				UNION SELECT tenant_id FROM agent WHERE status <> 'deleted')
			ORDER BY t.id LIMIT 100`)
		if err != nil {
			return err
		}
		due, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, id := range due {
		err := s.tx(ctx, Scope{Operator: true, TenantID: id}, func(tx pgx.Tx) error {
			var status string
			if err := tx.QueryRow(ctx, `SELECT status FROM tenant WHERE id = $1 FOR UPDATE`, id).Scan(&status); err != nil {
				return mapErr(err)
			}
			if status != "deleted" {
				return ErrNotFound
			}
			return purgeTenantData(ctx, tx, id)
		})
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			errs = append(errs, fmt.Errorf("purging the data of deleted tenant %s: %w", id, err))
		default:
			n++
		}
	}
	return n, errors.Join(errs...)
}

// IdentityProviderRemoval is the SSO connection of a deleted tenant whose identity provider is to be removed.
type IdentityProviderRemoval struct {
	TenantID uuid.UUID
	Alias    string
}

// IdentityProvidersToRemove lists the connections purgeTenantData marked, oldest first, up to 100.
func (s *Store) IdentityProvidersToRemove(ctx context.Context) ([]IdentityProviderRemoval, error) {
	var out []IdentityProviderRemoval
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT tenant_id, alias FROM tenant_sso WHERE remove_idp_at IS NOT NULL
			ORDER BY remove_idp_at LIMIT 100`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (IdentityProviderRemoval, error) {
			var x IdentityProviderRemoval
			return x, r.Scan(&x.TenantID, &x.Alias)
		})
		return err
	})
	return out, err
}

// IdentityProviderRemoved deletes a marked connection once its identity provider is gone from Keycloak, and records
// sso.deleted in the tenant's audit log.
func (s *Store) IdentityProviderRemoved(ctx context.Context, tenantID uuid.UUID) error {
	return s.tx(ctx, Scope{Operator: true, TenantID: tenantID}, func(tx pgx.Tx) error {
		var alias string
		err := tx.QueryRow(ctx, `DELETE FROM tenant_sso WHERE tenant_id = $1 AND remove_idp_at IS NOT NULL
			RETURNING alias`, tenantID).Scan(&alias)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "sso.deleted", ssoTarget(tenantID), map[string]any{"alias": alias,
			"reason": "the tenant was deleted"})
	})
}

// AgentClientRemoval is an agent of a deleted tenant whose client is to be removed from Keycloak.
type AgentClientRemoval struct {
	TenantID   uuid.UUID
	AgentID    uuid.UUID
	ClientUUID string // Keycloak's own id of the client
}

// AgentClientsToRemove lists the agents of deleted tenants whose clients may still be in Keycloak, oldest first, up to
// 100.
func (s *Store) AgentClientsToRemove(ctx context.Context) ([]AgentClientRemoval, error) {
	var out []AgentClientRemoval
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT a.tenant_id, a.id, a.client_uuid FROM agent a JOIN tenant t ON t.id = a.tenant_id
			WHERE t.status = 'deleted' AND a.status = 'deleted' AND a.client_uuid <> '' ORDER BY a.updated_at, a.id LIMIT 100`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AgentClientRemoval, error) {
			var x AgentClientRemoval
			return x, r.Scan(&x.TenantID, &x.AgentID, &x.ClientUUID)
		})
		return err
	})
	return out, err
}

// AgentClientRemoved records that the client of a deleted tenant's agent is gone from Keycloak. The row keeps the
// client id, which is never used again.
func (s *Store) AgentClientRemoved(ctx context.Context, tenantID, agentID uuid.UUID) error {
	return s.tx(ctx, Scope{Operator: true, TenantID: tenantID}, func(tx pgx.Tx) error {
		var clientID string
		err := tx.QueryRow(ctx, `UPDATE agent a SET client_uuid = '', updated_at = now() FROM tenant t
			WHERE a.tenant_id = $1 AND a.id = $2 AND t.id = a.tenant_id AND t.status = 'deleted' AND a.status = 'deleted'
			AND a.client_uuid <> '' RETURNING a.client_id`, tenantID, agentID).Scan(&clientID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "agent.client_removed", "tenants/"+tenantID.String()+"/agents/"+agentID.String(),
			map[string]any{"client_id": clientID, "reason": "the tenant was deleted"})
	})
}

// TenantAccessOf returns the user's active membership in a tenant and the tenant's status, in one transaction.
// ErrNotFound when the user is not an active member.
func (s *Store) TenantAccessOf(ctx context.Context, tenantID, userID uuid.UUID) (Membership, string, error) {
	var m Membership
	var status string
	err := s.tx(ctx, Scope{TenantID: tenantID, UserID: userID}, func(tx pgx.Tx) error {
		var err error
		m, err = getMember(ctx, tx, tenantID, userID, false)
		if err == nil && m.Status != "active" {
			err = ErrNotFound
		}
		if err != nil {
			return err
		}
		return mapErr(tx.QueryRow(ctx, `SELECT status FROM tenant WHERE id = $1`, tenantID).Scan(&status))
	})
	return m, status, err
}

// --- operator views -----------------------------------------------------------------------------------------------

// TenantSummary is a row of the operator's tenant list.
type TenantSummary struct {
	Tenant
	MemberCount int `json:"member_count"`
}

type TenantQuery struct {
	Q        string   // matches slug or name
	Statuses []string // empty: every status but deleted
	App      string   // an app's slug: only the tenants that have it enabled
	Cursor   string   // from the previous page
	Limit    int
}

var tenantStatuses = map[string]bool{"provisioning": true, "active": true, "suspended": true,
	"pending_deletion": true, "deleting": true, "deleted": true}

// ListTenantsAdmin pages through every tenant by slug (operators), with active member counts. next is empty on
// the last page.
func (s *Store) ListTenantsAdmin(ctx context.Context, sc Scope, q TenantQuery) (items []TenantSummary, next string, err error) {
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 50
	}
	for _, st := range q.Statuses {
		if !tenantStatuses[st] {
			return nil, "", invalid("status %q is not a tenant status", st)
		}
	}
	after := ""
	if q.Cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil {
			return nil, "", invalid("cursor is not one this API returned")
		}
		after = string(b)
	}
	if q.Statuses == nil {
		q.Statuses = []string{}
	}
	err = s.tx(ctx, sc, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+tenantColsOf("t")+`,
				(SELECT count(*) FROM membership m WHERE m.tenant_id = t.id AND m.status = 'active')
			FROM tenant t
			WHERE ($1 = '' OR t.slug ILIKE '%' || $1 || '%' OR t.name ILIKE '%' || $1 || '%')
				AND (CASE WHEN cardinality($2::text[]) = 0 THEN t.status <> 'deleted' ELSE t.status = ANY($2) END)
				AND t.slug > $3
				AND ($5 = '' OR EXISTS (SELECT 1 FROM tenant_app ta JOIN app a ON a.id = ta.app_id
					WHERE ta.tenant_id = t.id AND ta.status = 'enabled' AND a.slug = $5))
			ORDER BY t.slug LIMIT $4`, q.Q, q.Statuses, after, q.Limit+1, q.App)
		if err != nil {
			return err
		}
		items, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (TenantSummary, error) {
			var ts TenantSummary
			err := r.Scan(append(tenantDest(&ts.Tenant), &ts.MemberCount)...)
			return ts, err
		})
		return err
	})
	if len(items) > q.Limit {
		items = items[:q.Limit]
		next = base64.RawURLEncoding.EncodeToString([]byte(items[len(items)-1].Slug))
	}
	return items, next, err
}

// Stats is the operator dashboard's count of tenants, users and apps.
type Stats struct {
	Tenants map[string]int `json:"tenants"` // by status, plus "total"
	Users   map[string]int `json:"users"`   // by status, plus "total"
	Apps    AppStats       `json:"apps"`
}

type AppStats struct {
	Total int           `json:"total"`
	Items []AppTenantCt `json:"items"`
}

type AppTenantCt struct {
	App     string `json:"app"`
	Status  string `json:"status"`
	Tenants int    `json:"tenants"` // tenants that enabled it
}

func (s *Store) Stats(ctx context.Context, sc Scope) (Stats, error) {
	out := Stats{Tenants: map[string]int{"total": 0}, Users: map[string]int{"total": 0}, Apps: AppStats{Items: []AppTenantCt{}}}
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		for _, c := range []struct {
			q string
			m map[string]int
		}{
			{`SELECT status, count(*) FROM tenant GROUP BY status`, out.Tenants},
			{`SELECT status, count(*) FROM app_user GROUP BY status`, out.Users},
		} {
			rows, err := tx.Query(ctx, c.q)
			if err != nil {
				return err
			}
			var st string
			var n int
			if _, err := pgx.ForEachRow(rows, []any{&st, &n}, func() error {
				c.m[st] = n
				c.m["total"] += n
				return nil
			}); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT a.slug, a.status, count(ta.tenant_id) FILTER (WHERE ta.status = 'enabled')
			FROM app a LEFT JOIN tenant_app ta ON ta.app_id = a.id GROUP BY a.slug, a.status ORDER BY a.slug`)
		if err != nil {
			return err
		}
		out.Apps.Items, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AppTenantCt, error) {
			var a AppTenantCt
			err := r.Scan(&a.App, &a.Status, &a.Tenants)
			return a, err
		})
		out.Apps.Total = len(out.Apps.Items)
		return err
	})
	return out, err
}
