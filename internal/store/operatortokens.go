// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"crypto/rand"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// Operator API tokens (docs/review/2026-11-29-backend.md E5): scoped, expiring bearer credentials for operator
// automation, made by an operator from their own sign-in. Only a SHA-256 of a token is kept; the token is shown once.

// OperatorScopes are the scopes an operator token may hold. Which routes each reaches is decided in one place, the
// API's route table (internal/api/operatortokens.go).
var OperatorScopes = []string{"apps:write", "evidence:write", "readiness:read", "tenants:read", "tenants:write",
	"service-instances:write", "keys:rewrap", "audit:read", "data:read", "data:write", DataLoginsScope}

// DataLoginsScope reaches the registration, test and removal of an app's check login (review M7).
const DataLoginsScope = "data-logins:write"

// AppConformanceScopePrefix starts the scope that records the conformance kit's runs of one app:
// app-conformance:<slug>. A token holds one per app it may record for; evidence:write records no kit run (review H1).
const AppConformanceScopePrefix = "app-conformance:"

var appConformanceScopeRE = regexp.MustCompile(`^app-conformance:[a-z0-9][a-z0-9-]{0,62}$`)

// validScope says whether a token may hold the scope.
func validScope(s string) bool {
	return slices.Contains(OperatorScopes, s) || appConformanceScopeRE.MatchString(s)
}

const (
	// OperatorTokenPrefix starts every operator token, so that it is told from an access token and found by secret
	// scanners.
	OperatorTokenPrefix = "mop_"
	// MaxOperatorTokenLifetime is the longest an operator token lives, and how long it lives when not told.
	MaxOperatorTokenLifetime = 90 * 24 * time.Hour
	// MaxOperatorTokens is how many live (not revoked, not expired) operator tokens the installation may hold.
	MaxOperatorTokens = 100
	// OperatorActorKind is the audit log's actor kind for what an operator token does; the actor id is the token's.
	OperatorActorKind = "operator-token"
)

// OperatorToken describes an operator token without revealing it; Secret is set only in the response that makes it.
type OperatorToken struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Scopes     []string   `json:"scopes"`
	Secret     string     `json:"secret,omitempty"`
	CreatedBy  uuid.UUID  `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

// Live says whether the token still works at now.
func (t OperatorToken) Live(now time.Time) bool { return t.RevokedAt == nil && now.Before(t.ExpiresAt) }

const operatorTokenCols = `id, name, scopes, created_by, created_at, expires_at, last_used_at, revoked_at`

func scanOperatorToken(row pgx.Row) (OperatorToken, error) {
	var t OperatorToken
	err := row.Scan(&t.ID, &t.Name, &t.Scopes, &t.CreatedBy, &t.CreatedAt, &t.ExpiresAt, &t.LastUsedAt, &t.RevokedAt)
	return t, mapErr(err)
}

func operatorTokenTarget(id uuid.UUID) string { return "installation/operator-tokens/" + id.String() }

// newOperatorToken returns mop_ and 32 random bytes in base 62 (43 characters).
func newOperatorToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	s := new(big.Int).SetBytes(b).Text(62)
	return OperatorTokenPrefix + strings.Repeat("0", 43-len(s)) + s, nil
}

// NewOperatorToken is what an operator asks for.
type NewOperatorToken struct {
	Name      string
	Scopes    []string
	ExpiresAt *time.Time // nil: MaxOperatorTokenLifetime from now
}

// CreateOperatorToken makes a token for createdBy, an operator acting from their own sign-in (the caller checks
// that). sc must be operator scope. The token itself is in the result's Secret only.
func (s *Store) CreateOperatorToken(ctx context.Context, sc Scope, createdBy uuid.UUID, in NewOperatorToken) (OperatorToken, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
		return OperatorToken{}, invalid("name is required: at most 100 characters, on one line")
	}
	if len(in.Scopes) == 0 {
		return OperatorToken{}, invalid("scopes must name at least one of %s", strings.Join(OperatorScopes, ", "))
	}
	var scopes []string
	for _, sco := range in.Scopes {
		if !validScope(sco) {
			return OperatorToken{}, invalid("unknown scope %q: the scopes are %s, and app-conformance:<app slug>", sco,
				strings.Join(OperatorScopes, ", "))
		}
		if !slices.Contains(scopes, sco) {
			scopes = append(scopes, sco)
		}
	}
	now := time.Now()
	expires := now.Add(MaxOperatorTokenLifetime)
	if in.ExpiresAt != nil {
		if !in.ExpiresAt.After(now) {
			return OperatorToken{}, invalid("expires_at must be in the future")
		}
		// a minute's grace, for a client that asked for exactly 90 days a moment ago
		if in.ExpiresAt.After(expires.Add(time.Minute)) {
			return OperatorToken{}, invalid("an operator token lives at most 90 days")
		}
		if in.ExpiresAt.Before(expires) {
			expires = *in.ExpiresAt
		}
	}
	secret, err := newOperatorToken()
	if err != nil {
		return OperatorToken{}, err
	}
	var out OperatorToken
	err = s.tx(ctx, sc, func(tx pgx.Tx) error {
		// one at a time: the count below holds while this one is added
		if _, err := tx.Exec(ctx, `LOCK TABLE operator_token IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		var live int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM operator_token WHERE revoked_at IS NULL
			AND expires_at > now()`).Scan(&live); err != nil {
			return err
		}
		if live >= MaxOperatorTokens {
			return invalid("the installation holds %d live operator tokens; revoke one first", live)
		}
		var err error
		if out, err = scanOperatorToken(tx.QueryRow(ctx, `INSERT INTO operator_token (id, name, token_hash, scopes,
			created_by, expires_at) VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+operatorTokenCols,
			ids.New(), name, hashSecret(secret), scopes, createdBy, expires)); err != nil {
			return err
		}
		return audit(ctx, tx, uuid.Nil, "operator_token.created", operatorTokenTarget(out.ID),
			map[string]any{"id": out.ID, "name": out.Name, "scopes": out.Scopes, "expires_at": out.ExpiresAt})
	})
	out.Secret = secret
	return out, err
}

// ListOperatorTokens returns the installation's tokens, revoked and expired ones included, newest first (at most
// 1000). sc must be operator scope.
func (s *Store) ListOperatorTokens(ctx context.Context, sc Scope) ([]OperatorToken, error) {
	var out []OperatorToken
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+operatorTokenCols+` FROM operator_token
			ORDER BY created_at DESC, id LIMIT 1000`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (OperatorToken, error) { return scanOperatorToken(r) })
		return err
	})
	return out, err
}

// RevokeOperatorToken stops a token at once. A token already revoked is not found. sc must be operator scope.
func (s *Store) RevokeOperatorToken(ctx context.Context, sc Scope, id uuid.UUID) error {
	return s.tx(ctx, sc, func(tx pgx.Tx) error {
		t, err := scanOperatorToken(tx.QueryRow(ctx, `UPDATE operator_token SET revoked_at = now()
			WHERE id = $1 AND revoked_at IS NULL RETURNING `+operatorTokenCols, id))
		if err != nil {
			return err
		}
		return audit(ctx, tx, uuid.Nil, "operator_token.revoked", operatorTokenTarget(t.ID),
			map[string]any{"id": t.ID, "name": t.Name})
	})
}

// AuthenticateOperatorToken finds the live token whose SHA-256 is that of token: ErrNotFound when there is none, or
// it is revoked or expired. It records the token's use at most once a minute, and its first use in the installation
// log (operator_token.used_first), done by the token from the address in ctx's actor.
func (s *Store) AuthenticateOperatorToken(ctx context.Context, token string) (OperatorToken, error) {
	var out OperatorToken
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var err error
		out, err = scanOperatorToken(tx.QueryRow(ctx, `SELECT `+operatorTokenCols+` FROM operator_token
			WHERE token_hash = $1 AND revoked_at IS NULL AND expires_at > now()`, hashSecret(token)))
		if err != nil || (out.LastUsedAt != nil && time.Since(*out.LastUsedAt) < time.Minute) {
			return err
		}
		if out.LastUsedAt != nil {
			_, err = tx.Exec(ctx, `UPDATE operator_token SET last_used_at = now() WHERE id = $1`, out.ID)
			return err
		}
		// only one request records the first use, however many come at once: the others wait for its row lock and
		// then find last_used_at set
		tag, err := tx.Exec(ctx, `UPDATE operator_token SET last_used_at = now() WHERE id = $1 AND last_used_at IS NULL`,
			out.ID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		a := ActorFrom(ctx)
		a.Kind, a.ID, a.Email, a.OnBehalfOf = OperatorActorKind, out.ID, "", uuid.Nil
		return audit(WithActor(ctx, a), tx, uuid.Nil, "operator_token.used_first", operatorTokenTarget(out.ID),
			map[string]any{"id": out.ID, "name": out.Name})
	})
	return out, err
}
