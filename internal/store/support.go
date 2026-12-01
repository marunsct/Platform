// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// Support access (TS10): an operator asks for time-boxed, read-only access to one tenant's admin views; a tenant
// owner approves or denies it, unless the tenant allows support access without approval. Nothing here issues a
// token or acts as a user: the operator keeps their own identity and every request and use is listed for the tenant.

var supportPolicies = map[string]bool{"approval": true, "allowed": true, "off": true}

// MaxSupportMinutes is the longest a grant may last (8 hours). A request nobody answers within a day lapses.
const MaxSupportMinutes = 8 * 60

var ErrSupportAccessOff = errors.New("this organisation does not allow support access")

type SupportAccess struct {
	ID              uuid.UUID  `json:"id"`
	TenantID        uuid.UUID  `json:"tenant_id"`
	OperatorID      uuid.UUID  `json:"operator_id"`
	OperatorEmail   *string    `json:"operator_email"`
	Reason          string     `json:"reason"`
	DurationMinutes int        `json:"duration_minutes"`
	State           string     `json:"state"` // pending, active, expired, denied, revoked, ended
	AutoApproved    bool       `json:"auto_approved"`
	RequestedAt     time.Time  `json:"requested_at"`
	DecidedBy       *uuid.UUID `json:"decided_by"`
	DecidedAt       *time.Time `json:"decided_at"`
	StartsAt        *time.Time `json:"starts_at"`
	ExpiresAt       *time.Time `json:"expires_at"`
	EndedBy         *uuid.UUID `json:"ended_by"`
	EndedAt         *time.Time `json:"ended_at"`
	LastUsedAt      *time.Time `json:"last_used_at"`
	Uses            int        `json:"uses"`
}

// supportCols reports approved access as active or expired, and pending requests older than a day as expired.
const supportCols = `s.id, s.tenant_id, s.operator_id, u.email, s.reason, s.duration_minutes,
	CASE WHEN s.state = 'approved' AND s.expires_at > now() THEN 'active'
	     WHEN s.state = 'approved' THEN 'expired'
	     WHEN s.state = 'pending' AND s.requested_at <= now() - interval '24 hours' THEN 'expired'
	     ELSE s.state END,
	s.auto_approved, s.requested_at, s.decided_by, s.decided_at, s.starts_at, s.expires_at, s.ended_by, s.ended_at,
	s.last_used_at, s.uses`

const supportFrom = ` FROM support_access s JOIN app_user u ON u.id = s.operator_id`

func scanSupport(row pgx.Row) (SupportAccess, error) {
	var a SupportAccess
	err := row.Scan(&a.ID, &a.TenantID, &a.OperatorID, &a.OperatorEmail, &a.Reason, &a.DurationMinutes, &a.State,
		&a.AutoApproved, &a.RequestedAt, &a.DecidedBy, &a.DecidedAt, &a.StartsAt, &a.ExpiresAt, &a.EndedBy, &a.EndedAt,
		&a.LastUsedAt, &a.Uses)
	return a, mapErr(err)
}

// supportAudited reads the request back and records it in the tenant's audit log as support_access.<what>.
func supportAudited(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID, what string) (SupportAccess, error) {
	a, err := getSupport(ctx, tx, tenantID, id)
	if err != nil {
		return a, err
	}
	return a, audit(ctx, tx, tenantID, "support_access."+what,
		"tenants/"+tenantID.String()+"/support-access/"+id.String(), a)
}

func getSupport(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID) (SupportAccess, error) {
	return scanSupport(tx.QueryRow(ctx, `SELECT `+supportCols+supportFrom+` WHERE s.tenant_id = $1 AND s.id = $2`,
		tenantID, id))
}

func supportByOperator(a SupportAccess) map[string]any {
	return map[string]any{"id": a.ID, "reason": a.Reason, "duration_minutes": a.DurationMinutes}
}

// ComposeSupport writes the email that tells a tenant's owner about a support access request; the API supplies it
// because it knows the public URL. The recipient is filled in by the store.
type ComposeSupport func(Tenant, SupportAccess) Email

// supportInForce is what the tenant's setting (alias t) still allows of a grant or request (alias s): nothing when
// support access is off, and nothing that started without an owner's approval when approval is asked for. Turning the
// setting ends such grants (endDisallowedSupport); this holds however one came to be left.
const supportInForce = `t.support_access <> 'off' AND (t.support_access = 'allowed' OR NOT s.auto_approved)`

// endDisallowedSupport revokes, in tx, the pending and active support access the tenant's new setting no longer
// allows: all of it when the setting is "off", and what started without approval when it is "approval". by is the
// owner who changed the setting.
func endDisallowedSupport(ctx context.Context, tx pgx.Tx, tenantID, by uuid.UUID, setting string) error {
	if setting == "allowed" {
		return nil
	}
	rows, err := tx.Query(ctx, `UPDATE support_access SET state = 'revoked', ended_by = $2, ended_at = now(),
		expires_at = CASE WHEN expires_at > now() THEN now() ELSE expires_at END
		WHERE tenant_id = $1 AND ($3 = 'off' OR auto_approved)
			AND (state = 'approved' AND expires_at > now()
				OR state = 'pending' AND requested_at > now() - interval '24 hours')
		RETURNING id`, tenantID, uuidOrNil(by), setting)
	if err != nil {
		return err
	}
	ended, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range ended {
		if _, err := supportAudited(ctx, tx, tenantID, id, "revoked"); err != nil {
			return err
		}
	}
	return nil
}

// RequestSupportAccess records an operator's request. With the tenant's support_access "allowed" it starts at
// once; with "approval" it waits for an owner; with "off" it is refused. With compose, each active owner of the
// tenant is emailed, in the same transaction.
func (s *Store) RequestSupportAccess(ctx context.Context, sc Scope, tenantID, operatorID uuid.UUID, reason string,
	minutes int, compose ComposeSupport) (SupportAccess, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 500 {
		return SupportAccess{}, invalid("a reason is required (at most 500 characters); the tenant sees it")
	}
	if minutes < 1 || minutes > MaxSupportMinutes {
		return SupportAccess{}, invalid("duration_minutes must be between 1 and %d (8 hours)", MaxSupportMinutes)
	}
	var out SupportAccess
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		// locked, so that the setting does not change (UpdateTenant) before the request is recorded under it
		tenant, err := scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE id = $1 FOR SHARE`,
			tenantID))
		if err != nil {
			return err
		}
		policy := tenant.SupportAccess
		switch {
		case tenant.Status == "deleting" || tenant.Status == "deleted":
			return ErrNotFound
		case policy == "off":
			return ErrSupportAccessOff
		}
		id := ids.New()
		q := `INSERT INTO support_access (id, tenant_id, operator_id, reason, duration_minutes, state)
			VALUES ($1, $2, $3, $4, $5, 'pending')`
		if policy == "allowed" {
			q = `INSERT INTO support_access (id, tenant_id, operator_id, reason, duration_minutes, state, auto_approved,
				decided_at, starts_at, expires_at)
				VALUES ($1, $2, $3, $4, $5, 'approved', true, now(), now(), now() + make_interval(mins => $5))`
		}
		if _, err := tx.Exec(ctx, q, id, tenantID, operatorID, reason, minutes); err != nil {
			return mapErr(err)
		}
		what := "requested"
		if policy == "allowed" {
			what = "auto_approved"
		}
		if out, err = supportAudited(ctx, tx, tenantID, id, what); err != nil {
			return err
		}
		if compose != nil {
			if err := emailOwners(ctx, tx, tenantID, compose(tenant, out)); err != nil {
				return err
			}
		}
		return auditOperator(ctx, tx, sc, tenantID, "support_access."+what, supportByOperator(out))
	})
	return out, err
}

// emailOwners queues mail for every active owner of the tenant who has an address.
func emailOwners(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, mail Email) error {
	rows, err := tx.Query(ctx, `SELECT u.email FROM membership m JOIN app_user u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.tenant_role = 'owner' AND m.status = 'active' AND u.status = 'active'
			AND u.kind = 'human' AND u.email <> ''
		ORDER BY u.email`, tenantID)
	if err != nil {
		return err
	}
	owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, to := range owners {
		mail.To = to
		if err := enqueueEmail(ctx, tx, tenantID, mail); err != nil {
			return err
		}
	}
	return nil
}

// ListSupportAccess lists the tenant's support access requests, the newest first, a page at a time; next is "" on
// the last page.
func (s *Store) ListSupportAccess(ctx context.Context, sc Scope, tenantID uuid.UUID, p Page) (out []SupportAccess, next string, err error) {
	after, err := p.after("support-access", "tu")
	if err != nil {
		return nil, "", err
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+supportCols+supportFrom+` WHERE s.tenant_id = $1
				AND ($2 OR (s.requested_at, s.id) < ($3, $4::uuid))
			ORDER BY s.requested_at DESC, s.id DESC LIMIT $5`, tenantID, after == nil, timeOr(keyAt(after, 0)),
			uuidOr(keyAt(after, 1)), p.Size()+1)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (SupportAccess, error) { return scanSupport(r) })
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, p, "support-access", func(a SupportAccess) []string {
		return []string{timeKey(a.RequestedAt), a.ID.String()}
	})
	return out, next, nil
}

// DecideSupportAccess approves (the window starts now) or denies a pending request (tenant owners).
func (s *Store) DecideSupportAccess(ctx context.Context, sc Scope, tenantID, id, by uuid.UUID, approve bool) (SupportAccess, error) {
	var out SupportAccess
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var setting string // the tenant before the request, the order UpdateTenant locks them in
		if err := tx.QueryRow(ctx, `SELECT support_access FROM tenant WHERE id = $1 FOR SHARE`, tenantID).
			Scan(&setting); err != nil {
			return mapErr(err)
		}
		cur, err := scanSupport(tx.QueryRow(ctx, `SELECT `+supportCols+supportFrom+` WHERE s.tenant_id = $1
			AND s.id = $2 FOR UPDATE OF s`, tenantID, id))
		if err != nil {
			return err
		}
		if cur.State != "pending" {
			return fmt.Errorf("%w: the request is %s; only a pending request can be approved or denied", ErrConflict, cur.State)
		}
		if approve && setting == "off" {
			return ErrSupportAccessOff
		}
		set := `state = 'denied'`
		if approve {
			set = `state = 'approved', starts_at = now(), expires_at = now() + make_interval(mins => duration_minutes)`
		}
		if _, err := tx.Exec(ctx, `UPDATE support_access SET `+set+`, decided_by = $3, decided_at = now()
			WHERE tenant_id = $1 AND id = $2`, tenantID, id, by); err != nil {
			return mapErr(err)
		}
		what := "denied"
		if approve {
			what = "approved"
		}
		out, err = supportAudited(ctx, tx, tenantID, id, what)
		return err
	})
	return out, err
}

// EndSupportAccess stops a pending or active grant early: revoked by the tenant, or ended by its operator.
func (s *Store) EndSupportAccess(ctx context.Context, sc Scope, tenantID, id, by uuid.UUID, byTenant bool) (SupportAccess, error) {
	var out SupportAccess
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		cur, err := scanSupport(tx.QueryRow(ctx, `SELECT `+supportCols+supportFrom+` WHERE s.tenant_id = $1
			AND s.id = $2 FOR UPDATE OF s`, tenantID, id))
		if err != nil {
			return err
		}
		if !byTenant && cur.OperatorID != by {
			return ErrNotFound
		}
		if cur.State != "pending" && cur.State != "active" {
			return fmt.Errorf("%w: the request is %s", ErrConflict, cur.State)
		}
		state := "ended"
		if byTenant {
			state = "revoked"
		}
		if _, err := tx.Exec(ctx, `UPDATE support_access SET state = $3, ended_by = $4, ended_at = now(),
			expires_at = CASE WHEN expires_at > now() THEN now() ELSE expires_at END
			WHERE tenant_id = $1 AND id = $2`, tenantID, id, state, by); err != nil {
			return mapErr(err)
		}
		if out, err = supportAudited(ctx, tx, tenantID, id, state); err != nil || byTenant {
			return err
		}
		return auditOperator(ctx, tx, sc, tenantID, "support_access."+state, supportByOperator(out))
	})
	return out, err
}

// UseSupportAccess finds the operator's active grant for the tenant and counts the use, so the tenant sees when
// it was last used. ErrNotFound when there is none.
func (s *Store) UseSupportAccess(ctx context.Context, tenantID, operatorID uuid.UUID) (SupportAccess, error) {
	var out SupportAccess
	err := s.tx(ctx, Scope{TenantID: tenantID, UserID: operatorID}, func(tx pgx.Tx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `UPDATE support_access SET uses = uses + 1, last_used_at = now()
			WHERE id = (SELECT s.id FROM support_access s JOIN tenant t ON t.id = s.tenant_id
				WHERE s.tenant_id = $1 AND s.operator_id = $2 AND s.state = 'approved' AND s.starts_at <= now()
				AND s.expires_at > now() AND `+supportInForce+` ORDER BY s.expires_at DESC LIMIT 1)
			RETURNING id`, tenantID, operatorID).Scan(&id)
		if err != nil {
			return mapErr(err)
		}
		out, err = getSupport(ctx, tx, tenantID, id)
		return err
	})
	return out, err
}
