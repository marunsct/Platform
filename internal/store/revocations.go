// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// Revocation makes tokens issued at or before NotBefore unusable (technical specification §21): tokens whose sub,
// or act.sub, is UserID; only those for TenantID when set (tid claim); only those of SessionID when set (sid claim).
type Revocation struct {
	ID        uuid.UUID  `json:"id"`
	TenantID  *uuid.UUID `json:"tenant_id"`
	UserID    uuid.UUID  `json:"user_id"`
	ActorID   *uuid.UUID `json:"actor_id"` // only tokens an agent got for UserID (sub = user, act.sub = actor)
	SessionID *string    `json:"session_id"`
	NotBefore time.Time  `json:"not_before"`
	Reason    string     `json:"reason"`
	CreatedAt time.Time  `json:"created_at"`
}

// RevocationWindow is how long a revocation matters at least, and what the SDKs keep one for: an access-token
// lifetime of 10 minutes plus clock skew and leeway, with margin. An installation that accepts longer tokens keeps
// them longer (RevocationRetention).
const RevocationWindow = 15 * time.Minute

// DefaultMaxTokenLifetime is the longest access token maturad accepts unless MATURA_MAX_TOKEN_LIFETIME says
// otherwise. Keycloak's lifespan in the shipped realm is 5 minutes.
const DefaultMaxTokenLifetime = 10 * time.Minute

// revocationMargin covers the leeway tokens are accepted with after they expire and the difference between clocks.
const revocationMargin = 5 * time.Minute

// RevocationSkew is how far Keycloak's clock, which sets a token's iat, may be ahead of the database's, which sets a
// revocation's not_before, for the revocation to cover every token issued before it. A token issued within it after a
// revocation is refused too.
const RevocationSkew = 5 * time.Second

// SetMaxTokenLifetime tells the store the longest access token this installation accepts. Call it before serving.
func (s *Store) SetMaxTokenLifetime(d time.Duration) { s.maxTokenLifetime = d }

// RevocationRetention is how long maturad applies and lists a revocation: until no token it covers can still be
// accepted.
func (s *Store) RevocationRetention() time.Duration {
	return max(RevocationWindow, s.maxTokenLifetime+revocationMargin)
}

// Revocation reasons.
const (
	RevokeRequested         = "requested"
	RevokeSessionEnded      = "session_ended"
	RevokeSignedOut         = "signed_out"
	RevokeMFAReset          = "mfa_reset"
	RevokeMembershipRemoved = "membership_removed"
	RevokeMembershipStatus  = "membership_deactivated"
	RevokeUserDeactivated   = "user_deactivated"
	RevokeUserDeleted       = "user_deleted"
	RevokeAgentDeactivated  = "agent_deactivated"
	RevokeAgentDeleted      = "agent_deleted"
	RevokeAgentSecret       = "agent_secret_rotated"
	RevokeConsentWithdrawn  = "consent_withdrawn"
)

const revocationCols = `id, tenant_id, user_id, actor_id, session_id, not_before, reason, created_at`

func scanRevocation(row pgx.Row) (Revocation, error) {
	var r Revocation
	err := row.Scan(&r.ID, &r.TenantID, &r.UserID, &r.ActorID, &r.SessionID, &r.NotBefore, &r.Reason, &r.CreatedAt)
	return r, err
}

// revokeTokens records a revocation in tx and emits matura.revocation.created (to apps by webhook and feed: those
// the tenant enabled, or for a revocation everywhere, those of every tenant the user belongs to).
func revokeTokens(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, sessionID, reason string) (Revocation, error) {
	return revokeTokensOf(ctx, tx, tenantID, userID, uuid.Nil, sessionID, reason)
}

// revokeTokensOf is revokeTokens limited, when actorID is set, to tokens that agent got for userID.
func revokeTokensOf(ctx context.Context, tx pgx.Tx, tenantID, userID, actorID uuid.UUID, sessionID, reason string) (Revocation, error) {
	var actor *uuid.UUID
	if actorID != uuid.Nil {
		actor = &actorID
	}
	var tid *uuid.UUID
	if tenantID != uuid.Nil {
		tid = &tenantID
	}
	var sid *string
	if sessionID != "" {
		sid = &sessionID
	}
	r, err := scanRevocation(tx.QueryRow(ctx, `INSERT INTO token_revocation
		(id, tenant_id, user_id, actor_id, session_id, not_before, reason) VALUES ($1, $2, $3, $4, $5, now(), $6)
		RETURNING `+revocationCols, ids.New(), tid, userID, actor, sid, reason))
	if err != nil {
		return r, mapErr(err)
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return r, err
	}
	return r, emit(ctx, tx, v, tenantID, "revocation.created", "users/"+userID.String()+"/revocations/"+r.ID.String(), r)
}

// RevokeTokens records a revocation on its own (session ends, sign-outs, explicit requests). sc must allow writing
// the tenant's rows, or be operator scope for a revocation everywhere.
func (s *Store) RevokeTokens(ctx context.Context, sc Scope, tenantID, userID uuid.UUID, sessionID, reason string) (Revocation, error) {
	var out Revocation
	if tenantID != uuid.Nil {
		sc = sc.InTenant(tenantID)
	}
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		var err error
		out, err = revokeTokens(ctx, tx, tenantID, userID, sessionID, reason)
		return err
	})
	return out, err
}

// RecentRevocations lists every revocation newer than RevocationRetention, oldest first (maturad's own check).
func (s *Store) RecentRevocations(ctx context.Context) ([]Revocation, error) {
	var out []Revocation
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+revocationCols+` FROM token_revocation
			WHERE not_before > now() - $1::interval ORDER BY created_at, id`, s.RevocationRetention().String())
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Revocation, error) { return scanRevocation(r) })
		return err
	})
	return out, err
}

// AppRevocations lists the recent revocations an app needs: those in tenants that enabled it, and revocations
// everywhere of users who belong to such a tenant (the same rule as the change feed).
func (s *Store) AppRevocations(ctx context.Context, app App) ([]Revocation, error) {
	var out []Revocation
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+revocationCols+` FROM token_revocation r
			WHERE r.not_before > now() - $2::interval AND (
				(r.tenant_id IS NOT NULL AND EXISTS (SELECT 1 FROM tenant_app ta
					WHERE ta.tenant_id = r.tenant_id AND ta.app_id = $1 AND ta.status = 'enabled'))
				OR (r.tenant_id IS NULL AND EXISTS (SELECT 1 FROM membership m
					JOIN tenant_app ta ON ta.tenant_id = m.tenant_id
					WHERE m.user_id = r.user_id AND ta.app_id = $1 AND ta.status = 'enabled')))
			ORDER BY r.created_at, r.id`, app.ID, s.RevocationRetention().String())
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Revocation, error) { return scanRevocation(r) })
		return err
	})
	return out, err
}

// PruneRevocations deletes revocations an hour past their not_before, or later where tokens may live that long.
func (s *Store) PruneRevocations(ctx context.Context) (int64, error) {
	var n int64
	keep := max(time.Hour, s.RevocationRetention()+45*time.Minute)
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM token_revocation WHERE not_before < now() - $1::interval`, keep.String())
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// Revokes says whether r makes a token unusable: the token's subject (or the agent acting, actor) is r's user — or,
// when r names an actor, the subject is r's user and that agent acts — it is for r's tenant when r names one, of r's
// session when r names one, and was issued at or before NotBefore, or within RevocationSkew after it.
func (r Revocation) Revokes(subject, actor, tenant uuid.UUID, session string, issuedAt time.Time) bool {
	if r.ActorID != nil {
		if r.UserID != subject || actor != *r.ActorID {
			return false
		}
	} else if r.UserID != subject && (actor == uuid.Nil || r.UserID != actor) {
		return false
	}
	if r.TenantID != nil && *r.TenantID != tenant {
		return false
	}
	if r.SessionID != nil && *r.SessionID != session {
		return false
	}
	return !issuedAt.After(r.NotBefore.Add(RevocationSkew))
}

// RevokesInTenant says whether r makes a person's token unusable on the tenant's own routes, whatever tenant the token
// names: a revocation of every token subject has for that tenant.
func (r Revocation) RevokesInTenant(subject, tenant uuid.UUID, issuedAt time.Time) bool {
	return r.TenantID != nil && *r.TenantID == tenant && r.UserID == subject && r.ActorID == nil && r.SessionID == nil &&
		!issuedAt.After(r.NotBefore.Add(RevocationSkew))
}
