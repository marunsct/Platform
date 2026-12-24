// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// Access reviews (TS11, technical specification §18.4).

// MaxInlineReviewItems is how many items a review may have and still be answered with all of them; a larger one is
// read a page at a time (ListAccessReviewItems).
const MaxInlineReviewItems = 1000

// ReviewBatch is how many grants one transaction of a review's completion decides, with the tenant locked. A variable
// for tests.
var ReviewBatch = 500

// reviewRound is how long one call of CompleteDueAccessReviews starts new transactions; what is left waits for the
// next, so that the worker's other tasks have their turn.
const reviewRound = 2 * time.Minute

// AccessReview is a review. Its status is open, completing (its decisions are being applied, in several transactions),
// completed or cancelled.
type AccessReview struct {
	ID          uuid.UUID  `json:"id"`
	TenantID    uuid.UUID  `json:"tenant_id"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	OnPending   string     `json:"on_pending"`
	DueAt       time.Time  `json:"due_at"`
	CreatedBy   *uuid.UUID `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt *time.Time `json:"completed_at"`
	CompletedBy *uuid.UUID `json:"completed_by"`
	Kept        int        `json:"kept"`
	Revoked     int        `json:"revoked"`
	Version     int64      `json:"version"`
	Pending     int        `json:"pending"`
	ItemCount   int        `json:"item_count"`
	// Items is nil where a list leaves items out, and empty with ItemsTruncated where there are more than
	// MaxInlineReviewItems.
	Items          []AccessReviewItem `json:"items,omitzero"`
	ItemsTruncated bool               `json:"items_truncated,omitempty"`
}

type AccessReviewItem struct {
	ID          uuid.UUID  `json:"id"`
	Kind        string     `json:"kind"`
	GrantID     *uuid.UUID `json:"grant_id"`
	UserID      uuid.UUID  `json:"user_id"`
	UserKind    string     `json:"user_kind"`
	Email       *string    `json:"email"`
	DisplayName *string    `json:"display_name"`
	App         *string    `json:"app"`
	Role        string     `json:"role"`
	WorkspaceID *uuid.UUID `json:"workspace_id"`
	Decision    string     `json:"decision"`
	DecidedBy   *uuid.UUID `json:"decided_by"`
	DecidedAt   *time.Time `json:"decided_at"`
	Note        *string    `json:"note"`
	Outcome     *string    `json:"outcome"`
}

const reviewCols = `r.id, r.tenant_id, r.name, r.status, r.on_pending, r.due_at, r.created_by, r.created_at,
	r.completed_at, r.completed_by, r.kept, r.revoked, r.version,
	(SELECT ARRAY[count(*) FILTER (WHERE i.decision = 'pending'), count(*)] FROM access_review_item i WHERE i.review_id = r.id)`

func scanReview(row pgx.Row) (AccessReview, error) {
	var r AccessReview
	var counts [2]int
	err := row.Scan(&r.ID, &r.TenantID, &r.Name, &r.Status, &r.OnPending, &r.DueAt, &r.CreatedBy, &r.CreatedAt,
		&r.CompletedAt, &r.CompletedBy, &r.Kept, &r.Revoked, &r.Version, &counts)
	r.Pending, r.ItemCount = counts[0], counts[1]
	return r, err
}

const reviewItemCols = `i.id, i.kind, i.grant_id, i.user_id, u.kind, u.email, u.display_name, i.app, i.role,
	i.workspace_id, i.decision, i.decided_by, i.decided_at, i.note, i.outcome`

func reviewItems(ctx context.Context, tx pgx.Tx, reviewID uuid.UUID) ([]AccessReviewItem, error) {
	rows, err := tx.Query(ctx, `SELECT `+reviewItemCols+` FROM access_review_item i JOIN app_user u ON u.id = i.user_id
		WHERE i.review_id = $1 ORDER BY u.email NULLS LAST, i.kind, i.app, i.role`, reviewID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, collectReviewItem)
}

func scanReviewItem(row pgx.Row) (AccessReviewItem, error) {
	var it AccessReviewItem
	err := row.Scan(&it.ID, &it.Kind, &it.GrantID, &it.UserID, &it.UserKind, &it.Email, &it.DisplayName, &it.App,
		&it.Role, &it.WorkspaceID, &it.Decision, &it.DecidedBy, &it.DecidedAt, &it.Note, &it.Outcome)
	return it, err
}

func collectReviewItem(r pgx.CollectableRow) (AccessReviewItem, error) { return scanReviewItem(r) }

// answerReview reads a review as a request about one review answers it: with its items, unless they are too many.
func answerReview(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID) (AccessReview, error) {
	r, err := scanReview(tx.QueryRow(ctx, `SELECT `+reviewCols+` FROM access_review r WHERE r.id = $1 AND r.tenant_id = $2`,
		id, tenantID))
	if err != nil {
		return r, mapErr(err)
	}
	if r.ItemCount > MaxInlineReviewItems {
		r.Items, r.ItemsTruncated = []AccessReviewItem{}, true
		return r, nil
	}
	r.Items, err = reviewItems(ctx, tx, id)
	return r, err
}

func reviewSubject(r AccessReview) string {
	return "tenants/" + r.TenantID.String() + "/access-reviews/" + r.ID.String()
}

// NewAccessReview starts a review.
type NewAccessReview struct {
	Name      string
	DueAt     time.Time
	OnPending string   // revoke (default) or keep
	Apps      []string // only these apps' grants; empty: every app
	NoRoles   bool     // leave tenant roles out
}

// StartAccessReview snapshots the tenant's active app role grants (of the apps asked) and its owner, admin and
// billing tenant roles as items to decide.
func (s *Store) StartAccessReview(ctx context.Context, sc Scope, tenantID uuid.UUID, in NewAccessReview) (AccessReview, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 200 {
		return AccessReview{}, invalid("name is required (at most 200 characters)")
	}
	if in.OnPending == "" {
		in.OnPending = "revoke"
	}
	if in.OnPending != "revoke" && in.OnPending != "keep" {
		return AccessReview{}, invalid("on_pending must be revoke or keep")
	}
	if !in.DueAt.After(time.Now().Add(time.Hour)) {
		return AccessReview{}, invalid("due_at must be at least an hour from now")
	}
	var out AccessReview
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO access_review (id, tenant_id, name, status, on_pending, due_at, created_by, version)
			VALUES ($1, $2, $3, 'open', $4, $5, $6, $7)`, id, tenantID, in.Name, in.OnPending, in.DueAt,
			nilIfZero(ActorFrom(ctx).ID), v); err != nil {
			return mapErr(err)
		}
		var apps any
		if len(in.Apps) > 0 {
			apps = in.Apps
		}
		if _, err := tx.Exec(ctx, `INSERT INTO access_review_item (id, review_id, tenant_id, kind, grant_id, user_id, app, role, workspace_id)
			SELECT gen_random_uuid(), $1, g.tenant_id, 'grant', g.id, g.subject_id, a.slug, g.role, g.workspace_id
			FROM role_grant g JOIN app a ON a.id = g.app_id JOIN membership m ON m.tenant_id = g.tenant_id AND m.user_id = g.subject_id
			WHERE g.tenant_id = $2 AND g.status = 'active' AND g.subject_type = 'user' AND m.status <> 'removed'
			AND ($3::text[] IS NULL OR a.slug = ANY($3))`, id, tenantID, apps); err != nil {
			return err
		}
		if !in.NoRoles {
			if _, err := tx.Exec(ctx, `INSERT INTO access_review_item (id, review_id, tenant_id, kind, user_id, role)
				SELECT gen_random_uuid(), $1, m.tenant_id, 'tenant_role', m.user_id, m.tenant_role FROM membership m
				WHERE m.tenant_id = $2 AND m.status = 'active' AND m.tenant_role IN ('owner','admin','billing')`, id, tenantID); err != nil {
				return err
			}
		}
		if out, err = answerReview(ctx, tx, tenantID, id); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "access_review.started", reviewSubject(out),
			map[string]any{"name": out.Name, "due_at": out.DueAt, "items": out.ItemCount, "on_pending": out.OnPending})
	})
	return out, err
}

// ListAccessReviews lists the tenant's reviews, newest first (without items), a page at a time; next is "" on the
// last page.
func (s *Store) ListAccessReviews(ctx context.Context, sc Scope, tenantID uuid.UUID, p Page) (out []AccessReview, next string, err error) {
	after, err := p.after("access-reviews", "tu")
	if err != nil {
		return nil, "", err
	}
	out = []AccessReview{}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+reviewCols+` FROM access_review r WHERE r.tenant_id = $1
				AND ($2 OR (r.created_at, r.id) < ($3, $4::uuid))
			ORDER BY r.created_at DESC, r.id DESC LIMIT $5`, tenantID, after == nil, timeOr(keyAt(after, 0)),
			uuidOr(keyAt(after, 1)), p.Size()+1)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AccessReview, error) { return scanReview(r) })
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, p, "access-reviews", func(a AccessReview) []string { return []string{timeKey(a.CreatedAt), a.ID.String()} })
	return out, next, nil
}

// ListAccessReviewItems lists a review's items by the person's address (people without one last), a page at a time;
// next is "" on the last page.
func (s *Store) ListAccessReviewItems(ctx context.Context, sc Scope, tenantID, id uuid.UUID, p Page) (out []AccessReviewItem, next string, err error) {
	after, err := p.after("access-review-items", "bsu")
	if err != nil {
		return nil, "", err
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var found bool
		if err := tx.QueryRow(ctx, `SELECT true FROM access_review WHERE id = $1 AND tenant_id = $2`, id, tenantID).
			Scan(&found); err != nil {
			return mapErr(err)
		}
		rows, err := tx.Query(ctx, `SELECT `+reviewItemCols+` FROM access_review_item i JOIN app_user u ON u.id = i.user_id
			WHERE i.review_id = $1 AND ($2 OR (u.email IS NULL, coalesce(u.email, ''), i.id) > ($3, $4, $5::uuid))
			ORDER BY u.email IS NULL, coalesce(u.email, ''), i.id LIMIT $6`, id, after == nil, keyAt(after, 0) == "true",
			keyAt(after, 1), uuidOr(keyAt(after, 2)), p.Size()+1)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, collectReviewItem)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, p, "access-review-items", func(it AccessReviewItem) []string {
		email := ""
		if it.Email != nil {
			email = *it.Email
		}
		return []string{strconv.FormatBool(it.Email == nil), email, it.ID.String()}
	})
	return out, next, nil
}

// GetAccessReview returns a review with its items, when they are at most MaxInlineReviewItems.
func (s *Store) GetAccessReview(ctx context.Context, sc Scope, tenantID, id uuid.UUID) (AccessReview, error) {
	var out AccessReview
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var err error
		out, err = answerReview(ctx, tx, tenantID, id)
		return err
	})
	return out, err
}

// DecideAccessReviewItem records keep or revoke for an item of an open review. Nobody decides on their own access.
func (s *Store) DecideAccessReviewItem(ctx context.Context, sc Scope, tenantID, reviewID, itemID, by uuid.UUID, decision, note string) (AccessReviewItem, error) {
	if decision != "keep" && decision != "revoke" && decision != "pending" {
		return AccessReviewItem{}, invalid("decision must be keep, revoke or pending")
	}
	var out AccessReviewItem
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM access_review WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, reviewID, tenantID).
			Scan(&status); err != nil {
			return mapErr(err)
		}
		if status != "open" {
			return invalid("the review is %s", status)
		}
		var subject uuid.UUID
		var kind, role string
		if err := tx.QueryRow(ctx, `SELECT user_id, kind, role FROM access_review_item WHERE id = $1 AND review_id = $2`,
			itemID, reviewID).Scan(&subject, &kind, &role); err != nil {
			return mapErr(err)
		}
		if subject == by {
			return invalid("someone else must review your own access")
		}
		if isOwnerItem(kind, role) {
			if err := requireOwner(ctx, tx, sc, tenantID, "decide whether someone stays an owner"); err != nil {
				return err
			}
		}
		var decidedBy, decidedAt any
		if decision != "pending" {
			decidedBy, decidedAt = by, time.Now()
		}
		if _, err := tx.Exec(ctx, `UPDATE access_review_item SET decision = $2, decided_by = $3, decided_at = $4, note = nullif($5, '')
			WHERE id = $1`, itemID, decision, decidedBy, decidedAt, note); err != nil {
			return err
		}
		var err error
		out, err = scanReviewItem(tx.QueryRow(ctx, `SELECT `+reviewItemCols+` FROM access_review_item i
			JOIN app_user u ON u.id = i.user_id WHERE i.id = $1`, itemID))
		return err
	})
	return out, err
}

func isOwnerItem(kind, role string) bool { return kind == "tenant_role" && role == "owner" }

// activeOwners are the tenant's active owners.
func activeOwners(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (map[uuid.UUID]bool, error) {
	rows, err := tx.Query(ctx, `SELECT user_id FROM membership WHERE tenant_id = $1 AND tenant_role = 'owner'
		AND status = 'active'`, tenantID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	out := map[uuid.UUID]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, err
}

// CompleteAccessReview applies a review: items marked revoke, and undecided items when on_pending is revoke, lose
// their app role grant (grant.revoked) or have their tenant role lowered to member (membership.updated). An owner is
// lowered only when someone who still is an owner marked the item revoke, never because nobody decided, and the last
// owner never. by is nil when the deadline completes it.
//
// A review with more than ReviewBatch grants is answered as completing: its tenant roles and its first grants are
// done, and CompleteDueAccessReviews does the rest.
func (s *Store) CompleteAccessReview(ctx context.Context, sc Scope, tenantID, reviewID uuid.UUID, by *uuid.UUID) (AccessReview, error) {
	var out AccessReview
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		r, err := lockReview(ctx, tx, tenantID, reviewID)
		if err != nil {
			return err
		}
		if r.Status != "open" {
			return invalid("the review is %s", r.Status)
		}
		if err := startCompleting(ctx, tx, &r, by); err != nil {
			return err
		}
		out, err = answerReview(ctx, tx, tenantID, reviewID)
		return err
	})
	return out, err
}

// lockReview locks the tenant (as reconciling collections and lowering owners need), then the review, and reads it.
func lockReview(ctx context.Context, tx pgx.Tx, tenantID, reviewID uuid.UUID) (AccessReview, error) {
	if err := lockTenant(ctx, tx, tenantID); err != nil {
		return AccessReview{}, err
	}
	r, err := scanReview(tx.QueryRow(ctx, `SELECT `+reviewCols+` FROM access_review r WHERE r.id = $1 AND r.tenant_id = $2 FOR UPDATE`,
		reviewID, tenantID))
	return r, mapErr(err)
}

// startCompleting closes an open review to decisions and applies its tenant roles, all of them in this transaction:
// who may lower an owner depends on who the owners are now, and a role given again afterwards, while the grants are
// still being applied, is not the one that was reviewed. A grant needs no such care: one given again is another grant.
// The first batch of grants follows; when more are left the start is recorded, with who completed the review.
func startCompleting(ctx context.Context, tx pgx.Tx, r *AccessReview, by *uuid.UUID) error {
	items, err := undoneItems(ctx, tx, r.ID, "tenant_role", nil)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE access_review SET status = 'completing', completed_by = $2 WHERE id = $1`,
		r.ID, by); err != nil {
		return err
	}
	r.Status, r.CompletedBy = "completing", by
	if err := applyItems(ctx, tx, r, items); err != nil {
		return err
	}
	if err := completeBatch(ctx, tx, r); err != nil || r.Status != "completing" {
		return err
	}
	return audit(ctx, tx, r.TenantID, "access_review.completing", reviewSubject(*r),
		map[string]any{"name": r.Name, "items": r.ItemCount, "by_deadline": by == nil})
}

// completeBatch applies the next ReviewBatch grants of a completing review and, when none is left after them,
// completes it. Each item's outcome is saved with what was done about it, and an item that has one is never looked at
// again: a completion that stops between two batches goes on with the items nobody has applied.
func completeBatch(ctx context.Context, tx pgx.Tx, r *AccessReview) error {
	more := ReviewBatch + 1
	items, err := undoneItems(ctx, tx, r.ID, "grant", &more)
	if err != nil {
		return err
	}
	left := len(items) > ReviewBatch
	if left {
		items = items[:ReviewBatch]
	}
	if err := applyItems(ctx, tx, r, items); err != nil {
		return err
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return err
	}
	if left {
		_, err := tx.Exec(ctx, `UPDATE access_review SET kept = $2, revoked = $3, version = $4 WHERE id = $1`,
			r.ID, r.Kept, r.Revoked, v)
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE access_review SET status = 'completed', completed_at = now(), kept = $2,
		revoked = $3, version = $4 WHERE id = $1`, r.ID, r.Kept, r.Revoked, v); err != nil {
		return err
	}
	r.Status = "completed"
	return audit(ctx, tx, r.TenantID, "access_review.completed", reviewSubject(*r), map[string]any{"name": r.Name,
		"kept": r.Kept, "revoked": r.Revoked, "by_deadline": r.CompletedBy == nil, "completed_by": r.CompletedBy})
}

// undoneItems are the items of a kind that have no outcome yet, at most limit of them.
func undoneItems(ctx context.Context, tx pgx.Tx, reviewID uuid.UUID, kind string, limit *int) ([]AccessReviewItem, error) {
	rows, err := tx.Query(ctx, `SELECT `+reviewItemCols+` FROM access_review_item i JOIN app_user u ON u.id = i.user_id
		WHERE i.review_id = $1 AND i.kind = $2 AND i.outcome IS NULL ORDER BY i.id LIMIT $3`, reviewID, kind, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, collectReviewItem)
}

// applyItems does what was decided about items, saves their outcomes and counts them in r.
func applyItems(ctx context.Context, tx pgx.Tx, r *AccessReview, items []AccessReviewItem) error {
	// the owners as the review finds them, before it lowers any
	owners, err := activeOwners(ctx, tx, r.TenantID)
	if err != nil {
		return err
	}
	var kept []uuid.UUID
	for _, it := range items {
		if it.Decision == "keep" || (it.Decision == "pending" && r.OnPending != "revoke") {
			kept = append(kept, it.ID)
			r.Kept++
			continue
		}
		byOwner := it.Decision == "revoke" && it.DecidedBy != nil && owners[*it.DecidedBy]
		outcome, err := applyRevoke(ctx, tx, r.TenantID, it, byOwner)
		if err != nil {
			return err
		}
		if outcome == "revoked" {
			r.Revoked++
		} else {
			r.Kept++
		}
		if _, err := tx.Exec(ctx, `UPDATE access_review_item SET outcome = $2 WHERE id = $1`, it.ID, outcome); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE access_review_item SET outcome = 'kept' WHERE id = ANY($1)`, kept)
	return err
}

// applyRevoke takes the item's access away, unless there is a reason to keep it, and returns the item's outcome.
// byOwner says that an owner decided to revoke it.
func applyRevoke(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, it AccessReviewItem, byOwner bool) (string, error) {
	switch it.Kind {
	case "grant":
		g, err := getGrant(ctx, tx, tenantID, *it.GrantID)
		if err == ErrNotFound || (err == nil && g.Status != "active") {
			return "already_gone", nil
		}
		if err != nil {
			return "", err
		}
		// a grant a role collection made stays while the collection wants it: the collection is what to change
		var ce *CollectionGrantError
		if err := refuseCollectionGrant(ctx, tx, g); errors.As(err, &ce) {
			return "collection_kept", nil
		} else if err != nil {
			return "", err
		}
		if err := revokeGrant(ctx, tx, g); err != nil {
			return "", err
		}
		// a collection the person holds may want the role this grant gave by hand (lockReview took the
		// tenant's lock, as reconciling needs)
		return "revoked", reconcileCollections(ctx, tx, tenantID, []uuid.UUID{g.SubjectID})
	default: // tenant_role
		m, err := getMember(ctx, tx, tenantID, it.UserID, true)
		if err == ErrNotFound || (err == nil && (m.Status == "removed" || m.TenantRole != it.Role)) {
			return "already_gone", nil
		}
		if err != nil {
			return "", err
		}
		if isOwnerItem(it.Kind, it.Role) && !byOwner {
			return "owner_kept", nil
		}
		if err := checkNotLastOwner(ctx, tx, tenantID, m); errors.Is(err, errLastOwner) {
			return "last_owner_kept", nil
		} else if err != nil {
			return "", err
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return "", err
		}
		if _, err := tx.Exec(ctx, `UPDATE membership SET tenant_role = 'member', version = $3, updated_at = now()
			WHERE tenant_id = $1 AND user_id = $2`, tenantID, it.UserID, v); err != nil {
			return "", err
		}
		m, err = getMember(ctx, tx, tenantID, it.UserID, false)
		if err != nil {
			return "", err
		}
		return "revoked", emit(ctx, tx, v, tenantID, "membership.updated", memberSubject(tenantID, it.UserID), m)
	}
}

// CancelAccessReview closes an open review without changing anything.
func (s *Store) CancelAccessReview(ctx context.Context, sc Scope, tenantID, reviewID uuid.UUID) error {
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE access_review SET status = 'cancelled', completed_at = now(), completed_by = $3
			WHERE id = $1 AND tenant_id = $2 AND status = 'open'`, reviewID, tenantID, nilIfZero(ActorFrom(ctx).ID))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit(ctx, tx, tenantID, "access_review.cancelled", "tenants/"+tenantID.String()+"/access-reviews/"+reviewID.String(), nil)
	})
}

// CompleteDueAccessReviews completes open reviews past their deadline and goes on with those being completed (the
// lifecycle worker), the most overdue first and a batch of each in turn, so that a large one does not hold up the
// others. One that fails is left for the next call and reported in the joined error; the others go on. It returns how
// many are done.
func (s *Store) CompleteDueAccessReviews(ctx context.Context) (int, error) {
	type due struct{ id, tenant uuid.UUID }
	var list []due
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `(SELECT id, tenant_id, due_at FROM access_review WHERE status = 'completing' ORDER BY due_at LIMIT 100)
			UNION ALL (SELECT id, tenant_id, due_at FROM access_review WHERE status = 'open' AND due_at <= now()
				ORDER BY due_at LIMIT 100)
			ORDER BY due_at`)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
			var d due
			var at time.Time
			return d, r.Scan(&d.id, &d.tenant, &at)
		})
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for start := time.Now(); len(list) > 0 && time.Since(start) < reviewRound; {
		var left []due
		for _, d := range list {
			status, err := s.continueReview(ctx, d.tenant, d.id)
			switch {
			case errors.Is(err, ErrNotFound): // deleted meanwhile, with its tenant
			case err != nil:
				errs = append(errs, fmt.Errorf("access review %s of tenant %s: %w", d.id, d.tenant, err))
			case status == "completing":
				left = append(left, d)
			case status == "completed":
				n++
			}
		}
		list = left
	}
	return n, errors.Join(errs...)
}

// continueReview applies the next batch of a review that is past its deadline or already being completed, and returns
// its state after it; "" when there was nothing to do.
func (s *Store) continueReview(ctx context.Context, tenantID, reviewID uuid.UUID) (status string, err error) {
	err = s.tx(ctx, Scope{Operator: true}.InTenant(tenantID), func(tx pgx.Tx) error {
		r, err := lockReview(ctx, tx, tenantID, reviewID)
		if err != nil {
			return err
		}
		if r.Status != "open" && r.Status != "completing" { // done meanwhile
			return nil
		}
		actor := Actor{Kind: "system", Email: "access-review-deadline"}
		if r.CompletedBy != nil {
			actor.Email = "access-review" // the rest of what a person started
		}
		ctx := WithActor(ctx, actor)
		if r.Status == "open" {
			err = startCompleting(ctx, tx, &r, nil)
		} else {
			err = completeBatch(ctx, tx, &r)
		}
		status = r.Status
		return err
	})
	return status, err
}
