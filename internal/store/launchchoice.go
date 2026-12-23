// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
)

// Launch with the organisation already chosen (docs/review/2026-12-03-launch-with-organisation.md, migration 0102).
// The portal's tile opens GET /v1/launch with a ticket maturad signed for the person, their Keycloak sign-in session
// (sid), the app's client and the organisation. The launch records that organisation for the session and client;
// Keycloak's chooser reads it through tenant-choices at the next authorisation request instead of asking. The record
// grants nothing and is never read when a token is issued or refreshed: token-context decides as always.

// LaunchChoiceTTL is how long a recorded choice counts: a Keycloak sign-in session lives at most 10 hours by default.
const LaunchChoiceTTL = 12 * time.Hour

// Why a launch did not go ahead (LaunchTarget, RecordLaunch). The launch address sends the browser to the portal with
// the reason instead.
const (
	LaunchNotMember      = "not_a_member"    // not an active member, or the account is not active
	LaunchTenantInactive = "tenant_inactive" // the organisation is suspended, pending deletion or deleted
	LaunchUnavailable    = "app_unavailable" // the app is off here, has no launch address, is being set up, or the person holds no role in it
	LaunchUsed           = "used"            // the ticket opened an app before
)

// LaunchTarget is where a launch sends the browser: the app's launch address for the organisation, as the launcher
// gives it. Reason is set, and URL empty, when the person may not open the app there now. App is the app's slug,
// when the client is an active app.
type LaunchTarget struct {
	App    string
	URL    string
	Reason string
}

// LaunchTarget checks a launch the way the launcher lists one app: the account is active, the person an active member
// of an active organisation, the app enabled there, launchable, ready, and the person holds a role in it.
func (s *Store) LaunchTarget(ctx context.Context, userID, tenantID uuid.UUID, clientID string) (LaunchTarget, error) {
	var out LaunchTarget
	var role string
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT slug FROM app WHERE client_id = $1 AND status = 'active'`, clientID).Scan(&out.App)
		if errors.Is(err, pgx.ErrNoRows) {
			out.Reason = LaunchUnavailable
			return nil
		}
		if err != nil {
			return err
		}
		var tenantStatus *string
		var userActive bool
		var memberRole *string
		if err := tx.QueryRow(ctx, `SELECT (SELECT status FROM tenant WHERE id = $2),
				EXISTS (SELECT 1 FROM app_user WHERE id = $1 AND status = 'active'),
				(SELECT tenant_role FROM membership WHERE tenant_id = $2 AND user_id = $1 AND status = 'active')`,
			userID, tenantID).Scan(&tenantStatus, &userActive, &memberRole); err != nil {
			return err
		}
		switch {
		case !userActive || memberRole == nil || tenantStatus == nil:
			out.Reason = LaunchNotMember
		case *tenantStatus != "active":
			out.Reason = LaunchTenantInactive
		default:
			role = *memberRole
		}
		return nil
	})
	if err != nil || out.Reason != "" {
		return out, err
	}
	items, err := s.Launcher(ctx, Scope{Operator: true}, tenantID, userID, role)
	if err != nil {
		return out, err
	}
	for _, it := range items {
		if it.App == out.App && it.Launchable && it.State == "ready" && it.URL != "" {
			out.URL = it.URL
			return out, nil
		}
	}
	out.Reason = LaunchUnavailable
	return out, nil
}

// LaunchRecord is one launch to record.
type LaunchRecord struct {
	UserID    uuid.UUID
	SessionID string
	ClientID  string
	TenantID  uuid.UUID
	// Nonce names the ticket, which opens an app once; Expires is when the ticket expires.
	Nonce   string
	Expires time.Time
}

// RecordLaunch uses the ticket and records the organisation for the person's sign-in session and the client,
// replacing what an earlier launch recorded. A ticket used before records nothing: the answer is LaunchUsed.
func (s *Store) RecordLaunch(ctx context.Context, l LaunchRecord) (reason string, err error) {
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO launch_ticket (nonce, expires_at) VALUES ($1, $2)
			ON CONFLICT (nonce) DO NOTHING`, l.Nonce, l.Expires)
		if err != nil {
			return mapErr(err)
		}
		if tag.RowsAffected() == 0 {
			reason = LaunchUsed
			return nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO launch_choice (user_id, session_id, client_id, tenant_id, chosen_at)
			VALUES ($1, $2, $3, $4, clock_timestamp())
			ON CONFLICT (user_id, session_id, client_id) DO UPDATE SET tenant_id = EXCLUDED.tenant_id,
				chosen_at = clock_timestamp()`, l.UserID, l.SessionID, l.ClientID, l.TenantID)
		return mapErr(err)
	})
	return reason, err
}

// launchChoice is the organisation recorded for the person's sign-in session and client, and when; uuid.Nil when none
// was recorded within LaunchChoiceTTL.
func launchChoice(ctx context.Context, tx pgx.Tx, userID uuid.UUID, sessionID, clientID string) (uuid.UUID, time.Time, error) {
	var tenant uuid.UUID
	var at time.Time
	err := tx.QueryRow(ctx, `SELECT tenant_id, chosen_at FROM launch_choice
		WHERE user_id = $1 AND session_id = $2 AND client_id = $3 AND chosen_at > now() - make_interval(secs => $4)`,
		userID, sessionID, clientID, LaunchChoiceTTL.Seconds()).Scan(&tenant, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, time.Time{}, nil
	}
	return tenant, at, err
}

// ForgetLaunchChoices removes what launches recorded for the person's sign-in session, or every session of theirs
// when sessionID is empty: the session has ended.
func (s *Store) ForgetLaunchChoices(ctx context.Context, userID uuid.UUID, sessionID string) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM launch_choice WHERE user_id = $1 AND ($2 = '' OR session_id = $2)`,
			userID, sessionID)
		return err
	})
}

// eraseLaunchChoices forgets a person's recorded launches (their erasure, users.go).
func eraseLaunchChoices(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	_, err := tx.Exec(ctx, `DELETE FROM launch_choice WHERE user_id = $1`, userID)
	return err
}

// PruneLaunchChoices deletes the recorded launches older than LaunchChoiceTTL and the used tickets an hour past their
// expiry (the lifecycle purger, each round).
func (s *Store) PruneLaunchChoices(ctx context.Context) (int64, error) {
	var n int64
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM launch_choice WHERE chosen_at < now() - make_interval(secs => $1)`,
			LaunchChoiceTTL.Seconds())
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		tag, err = tx.Exec(ctx, `DELETE FROM launch_ticket WHERE expires_at < now() - interval '1 hour'`)
		n += tag.RowsAffected()
		return err
	})
	return n, err
}

// LaunchKey is a key launch tickets are signed with.
type LaunchKey struct {
	ID        uuid.UUID
	Secret    []byte
	CreatedAt time.Time
}

// Launch keys are replaced every LaunchKeyRotation; the one replaced is still accepted for launchKeyOverlap, far longer
// than a ticket lives, so that every replica has seen the new one before it stops being accepted.
const (
	LaunchKeyRotation = 30 * 24 * time.Hour
	launchKeyOverlap  = 24 * time.Hour
)

// LaunchKeys returns the keys that sign launch tickets or are still accepted, newest first; the newest signs. It makes
// a key when there is none or the newest is older than LaunchKeyRotation, and deletes those a newer key replaced more
// than a day ago. Replicas that ask at once wait for each other, so that they agree on the newest key.
func (s *Store) LaunchKeys(ctx context.Context, km secrets.KeyManager) ([]LaunchKey, error) {
	var out []LaunchKey
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('matura.launch_key'))`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM launch_key k WHERE EXISTS (SELECT 1 FROM launch_key n
			WHERE n.created_at > k.created_at AND n.created_at < now() - make_interval(secs => $1))`,
			launchKeyOverlap.Seconds()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, secret, created_at, created_at < now() - make_interval(secs => $1)
			FROM launch_key ORDER BY created_at DESC, id`, LaunchKeyRotation.Seconds())
		if err != nil {
			return err
		}
		type sealed struct {
			key LaunchKey
			old bool
		}
		keys, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (sealed, error) {
			var k sealed
			return k, r.Scan(&k.key.ID, &k.key.Secret, &k.key.CreatedAt, &k.old)
		})
		if err != nil {
			return err
		}
		if len(keys) == 0 || keys[0].old {
			k := LaunchKey{ID: ids.New(), Secret: make([]byte, 32)}
			if _, err := rand.Read(k.Secret); err != nil {
				return err
			}
			ct, err := km.Seal(k.Secret, "launch_key:"+k.ID.String())
			if err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `INSERT INTO launch_key (id, secret) VALUES ($1, $2) RETURNING created_at`,
				k.ID, ct).Scan(&k.CreatedAt); err != nil {
				return err
			}
			out = append(out, k)
		}
		for _, k := range keys {
			plain, err := km.Open(k.key.Secret, "launch_key:"+k.key.ID.String())
			if err != nil {
				return err
			}
			k.key.Secret = plain
			out = append(out, k.key)
		}
		return nil
	})
	return out, err
}
