// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Sign-ins in the audit log (docs/review/2026-11-29-backend.md B6): Keycloak's event listener matura-events reports
// each sign-in, failed sign-in and sign-out to POST /internal/v1/sign-in-events, and they are recorded in the log of
// the organisations they concern.

// CLIClientID is the realm's public client that `matura login` signs people in with. Like the portal's client it is the
// installation's own: a sign-in to it is for every organisation of the person, and no app may use it.
const CLIClientID = "matura-cli"

// SignInEvent is what Keycloak reported.
type SignInEvent struct {
	// Type is Keycloak's event type: LOGIN, LOGIN_ERROR, LOGOUT or CODE_TO_TOKEN_ERROR (a token refused after the
	// sign-in, by Matura's rules for the organisation, say)
	Type     string
	Time     time.Time // when Keycloak saw it
	UserID   uuid.UUID // uuid.Nil: Keycloak knows no such account
	ClientID string    // the client signed in to
	Tenant   string    // the organisation the sign-in was for (its id or slug), when it named one
	IP       string
	Error    string // Keycloak's error code, for a failure
	IDPAlias string // the identity provider signed in through, if any
	// AllTenants: the client is the installation's own portal or command line, which a person signs in to for every
	// organisation they belong to
	AllTenants bool
}

// SignInActions are the audit actions of Keycloak's event types.
var SignInActions = map[string]string{
	"LOGIN":               "user.signed_in",
	"LOGIN_ERROR":         "user.sign_in_failed",
	"CODE_TO_TOKEN_ERROR": "user.sign_in_failed",
	"LOGOUT":              "user.signed_out",
}

// maxSignInTenants bounds how many organisations' logs one event is written to.
const maxSignInTenants = 100

// SignInTargets says whose logs an event goes to: the organisation it was for, when the person is an active member
// there; else each organisation the person is an active member of that has the client's app enabled, or whose own
// portal the client is (or every one, with AllTenants); else, and for an account maturad does not know, the
// installation log (uuid.Nil). known says whether maturad knows the account, and email is its address.
func (s *Store) SignInTargets(ctx context.Context, e SignInEvent) (targets []uuid.UUID, email string, known bool, err error) {
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		targets, email, known = nil, "", false
		if e.UserID == uuid.Nil {
			return nil
		}
		var addr *string
		switch err := tx.QueryRow(ctx, `SELECT email FROM app_user WHERE id = $1 AND status <> 'deleted'`, e.UserID).
			Scan(&addr); {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		known = true
		if addr != nil {
			email = *addr
		}
		const member = `SELECT m.tenant_id FROM membership m JOIN tenant t ON t.id = m.tenant_id
			WHERE m.user_id = $1 AND m.status = 'active' AND t.status IN ('active', 'suspended', 'pending_deletion')`
		if e.Tenant != "" {
			var tid uuid.UUID
			err := tx.QueryRow(ctx, member+` AND (t.id::text = $2 OR t.slug = $2)`, e.UserID, e.Tenant).Scan(&tid)
			if err == nil {
				targets = []uuid.UUID{tid}
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		rows, err := tx.Query(ctx, member+` AND ($3 OR EXISTS (SELECT 1 FROM tenant_app ta JOIN app a ON a.id = ta.app_id
				WHERE ta.tenant_id = m.tenant_id AND ta.status = 'enabled' AND a.client_id = $2)
			OR EXISTS (SELECT 1 FROM tenant_portal p WHERE p.tenant_id = m.tenant_id AND p.client_id = $2))
			ORDER BY m.tenant_id LIMIT $4`, e.UserID, e.ClientID, e.AllTenants, maxSignInTenants)
		if err != nil {
			return err
		}
		targets, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	if err == nil && len(targets) == 0 {
		targets = []uuid.UUID{uuid.Nil}
	}
	return targets, email, known, err
}

// RecordSignIn writes the event into each of targets' logs (SignInTargets), each in a transaction of its own, so that
// one organisation's chain never waits on another's. The actor is the person (or, for an account maturad does not
// know, nobody) from the address Keycloak saw. It returns how many logs it was written to.
func (s *Store) RecordSignIn(ctx context.Context, e SignInEvent, targets []uuid.UUID, email string, known bool) (int, error) {
	action, ok := SignInActions[e.Type]
	if !ok {
		return 0, invalid("unknown sign-in event type %q", e.Type)
	}
	a := Actor{Kind: "user", Email: email, IP: e.IP, RequestID: ActorFrom(ctx).RequestID}
	if known {
		a.ID = e.UserID
	}
	ctx = WithActor(ctx, a)
	data := map[string]any{"client_id": e.ClientID, "time": e.Time.UTC().Format(time.RFC3339Nano)}
	if e.UserID != uuid.Nil {
		data["user_id"] = e.UserID // also for an account maturad does not know (yet): Keycloak's id
	}
	for k, v := range map[string]string{"error": e.Error, "identity_provider": e.IDPAlias, "organisation": e.Tenant} {
		if v != "" {
			data[k] = truncate(v, 200)
		}
	}
	if e.Type == "CODE_TO_TOKEN_ERROR" {
		data["stage"] = "token" // signed in, then refused a token
	}
	target := "users/" + e.UserID.String()
	if e.UserID == uuid.Nil {
		target = "users/unknown"
	}
	written := 0
	for _, tid := range targets {
		sc := Scope{Operator: true}
		if tid != uuid.Nil {
			sc = sc.InTenant(tid)
		}
		if err := s.tx(ctx, sc, func(tx pgx.Tx) error { return audit(ctx, tx, tid, action, target, data) }); err != nil {
			return written, err
		}
		written++
	}
	return written, nil
}

// RecordSignInLoss writes to the installation log that count sign-in events Keycloak saw never reached maturad, so
// that a gap in the organisations' logs can be told from quiet.
func (s *Store) RecordSignInLoss(ctx context.Context, count int64) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return audit(ctx, tx, uuid.Nil, "signin.events_lost", "installation/sign-in-events", map[string]any{"count": count})
	})
}
