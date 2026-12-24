// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
)

// --- app secrets --------------------------------------------------------------------------------------------------

// AppSecret describes a secret without revealing it; Secret is set only in the response that creates it.
type AppSecret struct {
	ID         uuid.UUID  `json:"id"`
	App        string     `json:"app"`
	ClientID   string     `json:"client_id"`
	Label      string     `json:"label"`
	Secret     string     `json:"secret,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

func randomSecret(prefix string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

func hashSecret(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

// CreateAppSecret issues a secret the app's backend uses with its client id (HTTP Basic) to read its change feed,
// snapshots and placements. Only a hash is kept. sc must be operator scope.
func (s *Store) CreateAppSecret(ctx context.Context, sc Scope, appSlug, label string) (AppSecret, error) {
	secret, err := randomSecret("mts_")
	if err != nil {
		return AppSecret{}, err
	}
	var out AppSecret
	err = s.tx(ctx, sc, func(tx pgx.Tx) error {
		app, err := getAppBySlug(ctx, tx, appSlug)
		if err != nil {
			return err
		}
		out = AppSecret{ID: ids.New(), App: app.Slug, ClientID: app.ClientID, Label: label, Secret: secret}
		if err := tx.QueryRow(ctx, `INSERT INTO app_secret (id, app_id, label, secret_hash) VALUES ($1, $2, $3, $4)
			RETURNING created_at`, out.ID, app.ID, label, hashSecret(secret)).Scan(&out.CreatedAt); err != nil {
			return err
		}
		return audit(ctx, tx, uuid.Nil, "app.secret.created", "apps/"+app.Slug+"/secrets/"+out.ID.String(),
			map[string]any{"id": out.ID, "app": app.Slug, "label": label})
	})
	return out, err
}

func (s *Store) ListAppSecrets(ctx context.Context, sc Scope, appSlug string) ([]AppSecret, error) {
	var out []AppSecret
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		app, err := getAppBySlug(ctx, tx, appSlug)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, label, created_at, last_used_at, revoked_at FROM app_secret
			WHERE app_id = $1 ORDER BY created_at`, app.ID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AppSecret, error) {
			a := AppSecret{App: app.Slug, ClientID: app.ClientID}
			err := r.Scan(&a.ID, &a.Label, &a.CreatedAt, &a.LastUsedAt, &a.RevokedAt)
			return a, err
		})
		return err
	})
	return out, err
}

func (s *Store) RevokeAppSecret(ctx context.Context, sc Scope, appSlug string, id uuid.UUID) error {
	return s.tx(ctx, sc, func(tx pgx.Tx) error {
		app, err := getAppBySlug(ctx, tx, appSlug)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE app_secret SET revoked_at = now() WHERE id = $1 AND app_id = $2
			AND revoked_at IS NULL`, id, app.ID)
		if err == nil && tag.RowsAffected() == 0 {
			err = ErrNotFound
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, uuid.Nil, "app.secret.revoked", "apps/"+app.Slug+"/secrets/"+id.String(),
			map[string]any{"id": id, "app": app.Slug})
	})
}

// AuthenticateApp returns the active app whose client id and secret match. Any mismatch is ErrNotFound.
func (s *Store) AuthenticateApp(ctx context.Context, clientID, secret string) (App, error) {
	var out App
	err := s.tx(ctx, Scope{}, func(tx pgx.Tx) error {
		var sid uuid.UUID
		var used *time.Time
		err := tx.QueryRow(ctx, `SELECT a.id, a.slug, a.name, a.client_id, a.manifest, a.status, a.version, s.id, s.last_used_at
			FROM app_secret s JOIN app a ON a.id = s.app_id
			WHERE s.secret_hash = $1 AND s.revoked_at IS NULL AND a.client_id = $2 AND a.status = 'active'`,
			hashSecret(secret), clientID).Scan(&out.ID, &out.Slug, &out.Name, &out.ClientID, rawManifest{&out.Manifest},
			&out.Status, &out.Version, &sid, &used)
		if err != nil {
			return mapErr(err)
		}
		if used == nil || time.Since(*used) > time.Minute {
			_, err = tx.Exec(ctx, `UPDATE app_secret SET last_used_at = now() WHERE id = $1`, sid)
		}
		return err
	})
	return out, err
}

// --- webhook endpoints --------------------------------------------------------------------------------------------

type Webhook struct {
	ID            uuid.UUID  `json:"id"`
	App           string     `json:"app"`
	URL           string     `json:"url"`
	Secret        string     `json:"secret,omitempty"` // only when created
	Status        string     `json:"status"`
	Cursor        int64      `json:"cursor"`
	Attempts      int        `json:"attempts"`
	FirstFailedAt *time.Time `json:"first_failed_at"`
	NextAttemptAt time.Time  `json:"next_attempt_at"`
	LastStatus    *int       `json:"last_status"`
	LastError     *string    `json:"last_error"`
	FailingSince  *time.Time `json:"failing_since"` // the first failure since the last successful delivery
	FailedAt      *time.Time `json:"failed_at"`     // with status failed: when delivery stopped, and why
	FailedReason  *string    `json:"failed_reason"`
	Delivered     int64      `json:"delivered"`
	Dropped       int64      `json:"dropped"`
	CreatedAt     time.Time  `json:"created_at"`
	// PreviousSecretExpiresAt is, after a rotation, until when the secret it replaced still signs; nil when none does
	PreviousSecretExpiresAt *time.Time `json:"previous_secret_expires_at"`

	appID    uuid.UUID
	sealed   []byte
	previous []byte // the replaced secret while it still signs, sealed as sealed is
}

// webhookCols reads an endpoint. A replaced secret whose time is over is read as none.
const webhookCols = `w.id, a.slug, w.url, w.status, w.cursor, w.attempts, w.first_failed_at, w.next_attempt_at,
	w.last_status, w.last_error, w.failing_since, w.failed_at, w.failed_reason, w.delivered, w.dropped, w.created_at,
	w.app_id, w.secret, CASE WHEN w.previous_secret_expires_at > now() THEN w.previous_secret END,
	CASE WHEN w.previous_secret_expires_at > now() THEN w.previous_secret_expires_at END`

func scanWebhook(row pgx.Row) (Webhook, error) {
	var h Webhook
	err := row.Scan(&h.ID, &h.App, &h.URL, &h.Status, &h.Cursor, &h.Attempts, &h.FirstFailedAt, &h.NextAttemptAt,
		&h.LastStatus, &h.LastError, &h.FailingSince, &h.FailedAt, &h.FailedReason, &h.Delivered, &h.Dropped, &h.CreatedAt,
		&h.appID, &h.sealed, &h.previous, &h.PreviousSecretExpiresAt)
	return h, mapErr(err)
}

func webhookAAD(id uuid.UUID) string { return "webhook:" + id.String() }

func validWebhookURL(raw string, allowHTTP bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(allowHTTP && u.Scheme == "http")) || u.User != nil {
		return invalid("webhook url must be an https:// URL without credentials")
	}
	return nil
}

// AllowHTTPWebhooks lets development installs deliver to http:// URLs (MATURA_ENV=development).
var AllowHTTPWebhooks = false

// CreateWebhook registers an endpoint for an app. It starts at the current end of the feed: history comes from a
// snapshot and the feed, not from a burst of old webhooks. sc must be operator scope.
func (s *Store) CreateWebhook(ctx context.Context, sc Scope, km secrets.KeyManager, appSlug, rawURL string) (Webhook, error) {
	if err := validWebhookURL(rawURL, AllowHTTPWebhooks); err != nil {
		return Webhook{}, err
	}
	if _, err := s.Sequence(ctx); err != nil {
		return Webhook{}, err
	}
	secret, err := randomSecret("whsec_")
	if err != nil {
		return Webhook{}, err
	}
	id := ids.New()
	sealed, err := km.Seal([]byte(secret), webhookAAD(id))
	if err != nil {
		return Webhook{}, err
	}
	var out Webhook
	err = s.tx(ctx, sc, func(tx pgx.Tx) error {
		app, err := getAppBySlug(ctx, tx, appSlug)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO webhook_endpoint (id, app_id, url, secret, cursor)
			VALUES ($1, $2, $3, $4, (`+feedHead+`))`, id, app.ID, rawURL, sealed); err != nil {
			return mapErr(err)
		}
		out, err = scanWebhook(tx.QueryRow(ctx, `SELECT `+webhookCols+` FROM webhook_endpoint w
			JOIN app a ON a.id = w.app_id WHERE w.id = $1`, id))
		if err != nil {
			return err
		}
		return auditWebhook(ctx, tx, "app.webhook.created", out)
	})
	out.Secret = secret
	return out, err
}

func (s *Store) ListWebhooks(ctx context.Context, sc Scope, appSlug string) ([]Webhook, error) {
	var out []Webhook
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+webhookCols+` FROM webhook_endpoint w JOIN app a ON a.id = w.app_id
			WHERE a.slug = $1 ORDER BY w.created_at`, appSlug)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Webhook, error) { return scanWebhook(r) })
		return err
	})
	return out, err
}

type WebhookPatch struct {
	URL    *string
	Status *string // active or disabled; failing and failed are set by delivery
}

// errWebhookExpired refuses to resume an endpoint where it stopped when the feed no longer reaches back that far.
var errWebhookExpired = fmt.Errorf("%w: events this endpoint has not received were pruned from the change feed, so it "+
	"cannot resume; restart it, skipping them (POST /admin/v1/apps/{app}/webhooks/{id}:restart)", ErrConflict)

func (s *Store) UpdateWebhook(ctx context.Context, sc Scope, appSlug string, id uuid.UUID, p WebhookPatch) (Webhook, error) {
	if p.URL != nil {
		if err := validWebhookURL(*p.URL, AllowHTTPWebhooks); err != nil {
			return Webhook{}, err
		}
	}
	if p.Status != nil && *p.Status != "active" && *p.Status != "disabled" {
		return Webhook{}, invalid("status can be active or disabled")
	}
	var out Webhook
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		cur, expired, err := lockWebhook(ctx, tx, appSlug, id)
		if err != nil {
			return err
		}
		if cur.Status == "failed" && expired && p.Status != nil && *p.Status == "active" {
			return errWebhookExpired
		}
		// re-enabling retries at once and gives the endpoint the whole retry period again; a failed endpoint also
		// forgets its failed attempts. Disabling or enabling clears the failed state, a new address alone does not.
		if _, err := tx.Exec(ctx, `UPDATE webhook_endpoint SET url = coalesce($2::text, url),
			status = coalesce($3::text, status),
			next_attempt_at = CASE WHEN $3::text = 'active' THEN now() ELSE next_attempt_at END,
			attempts = CASE WHEN $3::text = 'active' AND status = 'failed' THEN 0 ELSE attempts END,
			first_failed_at = CASE WHEN $3::text = 'active' AND status = 'failed' THEN NULL ELSE first_failed_at END,
			failing_since = CASE WHEN $3::text = 'active' THEN NULL ELSE failing_since END,
			failed_at = CASE WHEN $3::text IS NULL THEN failed_at END,
			failed_reason = CASE WHEN $3::text IS NULL THEN failed_reason END,
			updated_at = now() WHERE id = $1`, id, p.URL, p.Status); err != nil {
			return mapErr(err)
		}
		out, err = scanWebhook(tx.QueryRow(ctx, `SELECT `+webhookCols+` FROM webhook_endpoint w
			JOIN app a ON a.id = w.app_id WHERE w.id = $1`, id))
		if err != nil {
			return err
		}
		return auditWebhook(ctx, tx, "app.webhook.updated", out)
	})
	return out, err
}

func (s *Store) DeleteWebhook(ctx context.Context, sc Scope, appSlug string, id uuid.UUID) error {
	return s.tx(ctx, sc, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM webhook_endpoint w USING app a WHERE a.id = w.app_id AND a.slug = $1
			AND w.id = $2`, appSlug, id)
		if err == nil && tag.RowsAffected() == 0 {
			err = ErrNotFound
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, uuid.Nil, "app.webhook.deleted", "apps/"+appSlug+"/webhooks/"+id.String(),
			map[string]any{"id": id, "app": appSlug})
	})
}

// lockWebhook reads the app's endpoint for update, and says whether the feed has pruned past its position.
func lockWebhook(ctx context.Context, tx pgx.Tx, appSlug string, id uuid.UUID) (Webhook, bool, error) {
	h, err := scanWebhook(tx.QueryRow(ctx, `SELECT `+webhookCols+` FROM webhook_endpoint w
		JOIN app a ON a.id = w.app_id WHERE a.slug = $1 AND w.id = $2 FOR UPDATE OF w`, appSlug, id))
	if err != nil {
		return h, false, err
	}
	var pruned int64
	if err := tx.QueryRow(ctx, `SELECT pruned_through FROM outbox_horizon`).Scan(&pruned); err != nil {
		return h, false, err
	}
	return h, h.Cursor < pruned, nil
}

// MaxWebhookSecretOverlap is the longest a replaced webhook signing secret goes on signing.
const MaxWebhookSecretOverlap = 7 * 24 * time.Hour

// RotateWebhookSecret gives an endpoint a new signing secret. The one it replaces goes on signing beside it for
// overlap (zero: not at all), so that the receiver can change over without refusing an event; a secret replaced
// earlier and still signing stops at once. The result holds the new secret in Secret. sc must be operator scope.
func (s *Store) RotateWebhookSecret(ctx context.Context, sc Scope, km secrets.KeyManager, appSlug string, id uuid.UUID,
	overlap time.Duration) (Webhook, error) {
	if overlap < 0 || overlap > MaxWebhookSecretOverlap {
		return Webhook{}, invalid("overlap_seconds must be from 0 to %d (7 days)", int(MaxWebhookSecretOverlap.Seconds()))
	}
	secret, err := randomSecret("whsec_")
	if err != nil {
		return Webhook{}, err
	}
	sealed, err := km.Seal([]byte(secret), webhookAAD(id))
	if err != nil {
		return Webhook{}, err
	}
	var out Webhook
	err = s.tx(ctx, sc, func(tx pgx.Tx) error {
		if _, _, err := lockWebhook(ctx, tx, appSlug, id); err != nil {
			return err
		}
		// the current secret moves as it is: sealed under the same associated data, it opens as the previous one
		if _, err := tx.Exec(ctx, `UPDATE webhook_endpoint SET
			previous_secret = CASE WHEN $3::bigint > 0 THEN secret END,
			previous_secret_expires_at = CASE WHEN $3::bigint > 0 THEN now() + make_interval(secs => $3::bigint) END,
			secret = $2, updated_at = now() WHERE id = $1`, id, sealed, int64(overlap/time.Second)); err != nil {
			return err
		}
		var err error
		if out, err = scanWebhook(tx.QueryRow(ctx, `SELECT `+webhookCols+` FROM webhook_endpoint w
			JOIN app a ON a.id = w.app_id WHERE w.id = $1`, id)); err != nil {
			return err
		}
		return audit(ctx, tx, uuid.Nil, "app.webhook.secret_rotated", "apps/"+out.App+"/webhooks/"+id.String(),
			map[string]any{"id": id, "app": out.App, "url": out.URL, "overlap_seconds": int64(overlap / time.Second),
				"previous_secret_expires_at": out.PreviousSecretExpiresAt})
	})
	out.Secret = secret
	return out, err
}

// ForgetReplacedWebhookSecrets clears the replaced signing secrets whose time is over, so that they are neither kept
// nor counted by key rotation. Only the relay leader calls it.
func (s *Store) ForgetReplacedWebhookSecrets(ctx context.Context) (int64, error) {
	var n int64
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE webhook_endpoint SET previous_secret = NULL, previous_secret_expires_at = NULL
			WHERE previous_secret_expires_at <= now()`)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// WebhookSkip says how far a restart moved an endpoint past what it had not received.
type WebhookSkip struct {
	FromCursor int64 `json:"from_cursor"` // the last position it had passed
	ToCursor   int64 `json:"to_cursor"`   // the end of the feed, where it continues
	Positions  int64 `json:"positions"`   // feed positions passed over, those of all apps
	// RetainedEvents is how many of the app's events among them are still in its feed. When HistoryPruned, events
	// before PrunedThrough are gone too, and how many were the app's is not known: it needs a snapshot.
	RetainedEvents int64 `json:"retained_events"`
	HistoryPruned  bool  `json:"history_pruned"`
	PrunedThrough  int64 `json:"pruned_through"`
}

// RestartWebhook makes a failed endpoint (or one the feed has pruned past) active again from the current end of the
// feed. Everything between is never sent to it. sc must be operator scope.
func (s *Store) RestartWebhook(ctx context.Context, sc Scope, appSlug string, id uuid.UUID) (Webhook, WebhookSkip, error) {
	var out Webhook
	var skip WebhookSkip
	if _, err := s.Sequence(ctx); err != nil {
		return out, skip, err
	}
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		cur, expired, err := lockWebhook(ctx, tx, appSlug, id)
		if err != nil {
			return err
		}
		if cur.Status != "failed" && !expired {
			return fmt.Errorf("%w: the endpoint is %s and can still resume where it is; only a failed endpoint is "+
				"restarted, since that skips events", ErrConflict, cur.Status)
		}
		skip = WebhookSkip{FromCursor: cur.Cursor}
		if err := tx.QueryRow(ctx, feedHead).Scan(&skip.ToCursor); err != nil {
			return err
		}
		skip.ToCursor = max(skip.ToCursor, cur.Cursor)
		skip.Positions = skip.ToCursor - cur.Cursor
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM outbox o WHERE o.seq > $3 AND o.seq <= $4 AND `+appChangeFilter,
			cur.appID, cur.App, cur.Cursor, skip.ToCursor).Scan(&skip.RetainedEvents); err != nil {
			return err
		}
		// read after the count, so a prune that committed meanwhile is reported (see checkHorizon)
		if err := tx.QueryRow(ctx, `SELECT pruned_through FROM outbox_horizon`).Scan(&skip.PrunedThrough); err != nil {
			return err
		}
		skip.HistoryPruned = cur.Cursor < skip.PrunedThrough
		if _, err := tx.Exec(ctx, `UPDATE webhook_endpoint SET status = 'active', cursor = $2, attempts = 0,
			first_failed_at = NULL, failing_since = NULL, failed_at = NULL, failed_reason = NULL, last_status = NULL,
			last_error = NULL, next_attempt_at = now(), updated_at = now() WHERE id = $1`, id, skip.ToCursor); err != nil {
			return err
		}
		if out, _, err = lockWebhook(ctx, tx, appSlug, id); err != nil {
			return err
		}
		return audit(ctx, tx, uuid.Nil, "app.webhook.restarted", "apps/"+out.App+"/webhooks/"+id.String(),
			map[string]any{"id": id, "app": out.App, "url": out.URL, "was": cur.Status,
				"failed_reason": cur.FailedReason, "skipped": skip})
	})
	return out, skip, err
}

// lostWebhookReason is why an endpoint the feed pruned past is failed.
const lostWebhookReason = "events it had not received are older than the change feed keeps and were pruned: " +
	"restart it, skipping them, and have the app take a snapshot"

// FailLostWebhooks marks failed every endpoint, delivering or retrying, whose position the feed has pruned past: it
// can never be sent its next event. Endpoints in skip (a delivery is in flight) are left for the next round. It
// returns those it marked. Only the relay leader calls it.
func (s *Store) FailLostWebhooks(ctx context.Context, skip []uuid.UUID) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE webhook_endpoint SET status = 'failed', failed_at = now(), failed_reason = $2,
			updated_at = now() WHERE status IN ('active','failing') AND id <> ALL(coalesce($1::uuid[], '{}'))
			AND cursor < (SELECT pruned_through FROM outbox_horizon) RETURNING id`, skip, lostWebhookReason)
		if err != nil {
			return err
		}
		if out, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err != nil {
			return err
		}
		for _, id := range out {
			if err := auditWebhookFailed(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func auditWebhookFailed(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	h, err := scanWebhook(tx.QueryRow(ctx, `SELECT `+webhookCols+` FROM webhook_endpoint w
		JOIN app a ON a.id = w.app_id WHERE w.id = $1`, id))
	if err != nil {
		return err
	}
	return audit(ctx, tx, uuid.Nil, "app.webhook.failed", "apps/"+h.App+"/webhooks/"+id.String(),
		map[string]any{"id": id, "app": h.App, "url": h.URL, "status": h.Status, "cursor": h.Cursor,
			"failed_reason": h.FailedReason})
}

// DueWebhook is an endpoint ready for its next delivery.
type DueWebhook struct {
	Webhook
	AppRef App
}

// DueWebhooks returns endpoints whose next attempt is due, without those in skip (their delivery is in flight). An
// endpoint that has passed the end of the feed is not due, however long ago it was last looked at: an idle endpoint
// costs nothing (docs/review/2026-11-29-backend.md C11). Only the relay leader calls it.
func (s *Store) DueWebhooks(ctx context.Context, skip []uuid.UUID, limit int) ([]DueWebhook, error) {
	var hooks []Webhook
	var apps = map[uuid.UUID]App{}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+webhookCols+` FROM webhook_endpoint w JOIN app a ON a.id = w.app_id
			WHERE w.status IN ('active','failing') AND w.next_attempt_at <= now() AND a.status = 'active'
			AND w.id <> ALL(coalesce($2::uuid[], '{}')) AND w.cursor < (`+feedHead+`)
			ORDER BY w.next_attempt_at LIMIT $1`, limit, skip)
		if err != nil {
			return err
		}
		if hooks, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Webhook, error) { return scanWebhook(r) }); err != nil {
			return err
		}
		for _, h := range hooks {
			if _, ok := apps[h.appID]; ok {
				continue
			}
			a, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE id = $1`, h.appID))
			if err != nil {
				return err
			}
			apps[h.appID] = a
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]DueWebhook, 0, len(hooks))
	for _, h := range hooks {
		out = append(out, DueWebhook{Webhook: h, AppRef: apps[h.appID]})
	}
	return out, nil
}

// webhookKeys opens the secrets an endpoint signs with: its own, then the one it replaced while that still signs.
func webhookKeys(km secrets.KeyManager, h Webhook) ([][]byte, error) {
	key, err := km.Open(h.sealed, webhookAAD(h.ID))
	if err != nil {
		return nil, err
	}
	keys := [][]byte{key}
	if h.previous != nil {
		old, err := km.Open(h.previous, webhookAAD(h.ID))
		if err != nil {
			return nil, err
		}
		keys = append(keys, old)
	}
	return keys, nil
}

// SignsWithKeyUnavailable says whether the endpoint's last attempt stopped because its signing secret did not open.
func (h Webhook) SignsWithKeyUnavailable() bool {
	return h.LastError != nil && *h.LastError == webhookKeyUnavailable
}

const webhookKeyUnavailable = "signing secret unavailable"

// DueWebhookKeys opens the secrets a due endpoint signs with: its own, and after a rotation the one it replaced until
// that expires. When they do not open, the endpoint is marked failing and tried again later; no event is dropped for
// it. When that has gone on, with nothing delivered, for longer than horizon, the endpoint is marked failed.
func (s *Store) DueWebhookKeys(ctx context.Context, km secrets.KeyManager, h DueWebhook,
	horizon time.Duration) ([][]byte, error) {
	keys, err := webhookKeys(km, h.Webhook)
	if err == nil {
		return keys, nil
	}
	ctx = context.WithoutCancel(ctx)
	rerr := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `UPDATE webhook_endpoint SET attempts = attempts + 1,
			status = CASE WHEN failing_since < now() - $3::interval THEN 'failed' ELSE 'failing' END,
			failed_at = CASE WHEN failing_since < now() - $3::interval THEN now() END,
			failed_reason = CASE WHEN failing_since < now() - $3::interval
				THEN 'its signing secret has not opened since ' || `+sqlSince+` END,
			failing_since = coalesce(failing_since, now()), last_status = NULL,
			last_error = 'signing secret unavailable', next_attempt_at = now() + $2::interval, updated_at = now()
			WHERE id = $1 AND status IN ('active','failing') RETURNING status`,
			h.ID, Backoff(h.Attempts+1).String(), horizon.String()).Scan(&status)
		switch {
		case errors.Is(err, pgx.ErrNoRows): // disabled, failed or deleted meanwhile
			return nil
		case err != nil || status != "failed":
			return err
		}
		return auditWebhookFailed(ctx, tx, h.ID)
	})
	return nil, errors.Join(err, rerr)
}

// sqlSince writes failing_since as a time in UTC, for a failed endpoint's reason.
const sqlSince = `to_char(failing_since AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI "UTC"')`

// WebhookDelivered moves the endpoint's cursor past delivered events (and past events it may not see). Only a
// delivery, or a signing secret that opens again, ends the failing state: passing over other apps' events says
// nothing about the receiver.
func (s *Store) WebhookDelivered(ctx context.Context, id uuid.UUID, cursor int64, delivered int, next time.Time) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE webhook_endpoint SET cursor = greatest(cursor, $2), delivered = delivered + $3,
			attempts = 0, first_failed_at = NULL,
			status = CASE WHEN status = 'failing' AND ($3::bigint > 0 OR last_error = 'signing secret unavailable')
				THEN 'active' ELSE status END,
			failing_since = CASE WHEN $3::bigint > 0 OR status = 'active' OR last_error = 'signing secret unavailable'
				THEN NULL ELSE failing_since END,
			next_attempt_at = $4, updated_at = now() WHERE id = $1`, id, cursor, delivered, next)
		return err
	})
}

const (
	// webhookFailingAfter is how long nothing has gone through when an endpoint counts as failing.
	webhookFailingAfter = 5 * time.Minute
	// webhookRefusedGiveUp is how long an event is retried that the receiver refuses for good (refusedForGood).
	webhookRefusedGiveUp = time.Hour
)

// refusedForGood says whether a receiver's answer to an event is one that waiting does not change.
func refusedForGood(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

// WebhookFailed records a failed attempt for the event after the cursor. An endpoint to which nothing has gone
// through for webhookFailingAfter is marked failing. After giveUp of failures, or webhookRefusedGiveUp when this
// answer and the one before it refuse the event for good, the event is skipped (the app's feed reader still gets it).
// If by then nothing has been delivered for longer than horizon, the endpoint is marked failed instead, and keeps its
// position.
func (s *Store) WebhookFailed(ctx context.Context, id uuid.UUID, failedSeq int64, status int, msg string,
	giveUp, horizon time.Duration) error {
	if len(msg) > 500 {
		msg = msg[:500]
	}
	msg = strings.ToValidUTF8(msg, "?")
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var attempts int
		var last *int
		var first, since *time.Time
		var state string
		var cursor int64
		if err := tx.QueryRow(ctx, `SELECT attempts, last_status, first_failed_at, failing_since, status, cursor
			FROM webhook_endpoint WHERE id = $1 FOR UPDATE`, id).
			Scan(&attempts, &last, &first, &since, &state, &cursor); err != nil {
			return mapErr(err)
		}
		if state == "failed" || failedSeq <= cursor { // marked failed or restarted while the delivery was in flight
			return nil
		}
		var st *int
		if status != 0 {
			st = &status
		}
		if refusedForGood(status) && last != nil && refusedForGood(*last) {
			giveUp = min(giveUp, webhookRefusedGiveUp)
		}
		if first != nil && time.Since(*first) > giveUp {
			if since == nil {
				since = first
			}
			if state != "disabled" && time.Since(*since) > horizon {
				if _, err := tx.Exec(ctx, `UPDATE webhook_endpoint SET attempts = attempts + 1, status = 'failed',
					failing_since = $4, failed_at = now(), last_status = $2, last_error = $3,
					failed_reason = $5, updated_at = now() WHERE id = $1`, id, st, msg, *since,
					"nothing has been delivered since "+since.UTC().Format("2006-01-02 15:04 UTC")+
						": fix the receiver, then resume or restart it"); err != nil {
					return err
				}
				return auditWebhookFailed(ctx, tx, id)
			}
			_, err := tx.Exec(ctx, `UPDATE webhook_endpoint SET cursor = greatest(cursor, $2), dropped = dropped + 1,
				attempts = 0, first_failed_at = NULL, failing_since = $5,
				status = CASE WHEN status = 'disabled' THEN status ELSE 'failing' END, last_status = $3, last_error = $4,
				next_attempt_at = now(), updated_at = now() WHERE id = $1`, id, failedSeq, st, msg, *since)
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE webhook_endpoint SET attempts = attempts + 1,
			first_failed_at = coalesce(first_failed_at, now()), failing_since = coalesce(failing_since, now()),
			status = CASE WHEN status = 'active' AND failing_since < now() - $5::interval THEN 'failing' ELSE status END,
			last_status = $2, last_error = $3, next_attempt_at = now() + $4::interval, updated_at = now() WHERE id = $1`,
			id, st, msg, Backoff(attempts+1).String(), webhookFailingAfter.String())
		return err
	})
}

// Backoff is the wait before attempt n+1: 1 s doubling to at most 1 h (technical specification §8).
func Backoff(n int) time.Duration {
	if n > 12 {
		return time.Hour
	}
	return min(time.Second<<(n-1), time.Hour)
}

// WebhookKeys opens the secrets an endpoint signs with, as DueWebhookKeys does, for the test delivery.
func (s *Store) WebhookKeys(ctx context.Context, km secrets.KeyManager, id uuid.UUID) ([][]byte, error) {
	var h Webhook
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var err error
		h, err = scanWebhook(tx.QueryRow(ctx, `SELECT `+webhookCols+` FROM webhook_endpoint w
			JOIN app a ON a.id = w.app_id WHERE w.id = $1`, id))
		return err
	})
	if err != nil {
		return nil, err
	}
	return webhookKeys(km, h)
}

// WebhookKey opens an endpoint's own signing secret.
func (s *Store) WebhookKey(ctx context.Context, km secrets.KeyManager, id uuid.UUID) ([]byte, error) {
	var sealed []byte
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT secret FROM webhook_endpoint WHERE id = $1`, id).Scan(&sealed))
	})
	if err != nil {
		return nil, err
	}
	return km.Open(sealed, webhookAAD(id))
}

func auditWebhook(ctx context.Context, tx pgx.Tx, action string, h Webhook) error {
	return audit(ctx, tx, uuid.Nil, action, "apps/"+h.App+"/webhooks/"+h.ID.String(),
		map[string]any{"id": h.ID, "app": h.App, "url": h.URL, "status": h.Status})
}
