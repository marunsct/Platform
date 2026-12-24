// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Change is one outbox row as an app sees it (contract §5–§7).
type Change struct {
	Seq      int64           `json:"seq"`
	ID       int64           `json:"-"`
	Type     string          `json:"type"`
	Subject  string          `json:"subject"`
	TenantID *uuid.UUID      `json:"tenant_id"`
	Version  int64           `json:"version"`
	Time     time.Time       `json:"time"`
	Payload  json.RawMessage `json:"payload"`
}

// ErrGone is a feed cursor older than the outbox keeps (30 days): the app must take a snapshot.
var ErrGone = errors.New("cursor is older than the change feed keeps; take a snapshot")

const sequencerLock = 7351002

// Sequence gives committed outbox rows their feed position, in the order the sequencer sees them. Only one
// sequencer runs at a time (advisory lock); a caller that finds it busy returns 0 and leaves the work to it.
func (s *Store) Sequence(ctx context.Context) (int, error) {
	var n int
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := s.setLimits(ctx, tx); err != nil {
			return err
		}
		var got bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, sequencerLock).Scan(&got); err != nil || !got {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM outbox WHERE seq IS NULL ORDER BY id LIMIT 5000 FOR UPDATE`)
		if err != nil {
			return err
		}
		idList, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil || len(idList) == 0 {
			return err
		}
		n = len(idList)
		var last int64
		// only the lock holder draws from outbox_seq, so these n values are consecutive
		if err := tx.QueryRow(ctx, `SELECT max(nextval('outbox_seq')) FROM generate_series(1, $1)`, n).Scan(&last); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE outbox o SET seq = $2::bigint - $3::bigint + x.rn
			FROM (SELECT id, row_number() OVER (ORDER BY id) AS rn FROM unnest($1::bigint[]) AS id) x
			WHERE o.id = x.id`, idList, last, n)
		return err
	})
	return n, err
}

// appChangeFilter limits outbox rows to what one app may see (technical specification §8): its own manifest and
// roles, tenants that enabled it, its own grants and placements, and users who belong to those tenants. Of a person
// who left them it still gets the account's deletion, to erase them, and the revocations of their tokens. SCIM group
// membership events are for the OpenFGA syncer only (apps get the grants groups make).
// $1 is the app id, $2 its slug.
const appChangeFilter = `(o.type NOT LIKE 'matura.scim_group.%' AND (
	(o.type LIKE 'matura.app.%' AND (o.subject = 'apps/' || $2 OR o.subject LIKE 'apps/' || $2 || '/%'))
	OR (o.type LIKE 'matura.user.%' AND EXISTS (
		SELECT 1 FROM membership m JOIN tenant_app ta ON ta.tenant_id = m.tenant_id
		WHERE m.user_id = coalesce(o.payload->>'user_id', o.payload->>'id')::uuid AND ta.app_id = $1 AND ta.status = 'enabled'
			AND (m.status <> 'removed' OR o.type = 'matura.user.deleted')))
	OR (o.type = 'matura.revocation.created' AND o.tenant_id IS NULL AND EXISTS (
		SELECT 1 FROM membership m JOIN tenant_app ta ON ta.tenant_id = m.tenant_id
		WHERE m.user_id = coalesce(o.payload->>'user_id', o.payload->>'id')::uuid AND ta.app_id = $1 AND ta.status = 'enabled'))
	OR (o.tenant_id IS NOT NULL
		AND EXISTS (SELECT 1 FROM tenant_app ta WHERE ta.tenant_id = o.tenant_id AND ta.app_id = $1
			AND (ta.status = 'enabled' OR o.type LIKE 'matura.tenant_app.%'))
		AND (NOT o.payload ? 'app_id' OR o.payload->>'app_id' = $1::text))
))`

// feedHead is the position of the newest event the feed has had: pruning every row must not move it back, or a
// reader starting there would be told its cursor expired.
const feedHead = `SELECT greatest(coalesce(max(seq), 0), (SELECT pruned_through FROM outbox_horizon)) FROM outbox`

// checkHorizon is ErrGone when the feed has pruned events after the cursor. Call it in the reader's transaction after
// the rows are read: each statement sees what had committed when it began, so a horizon read first would miss a prune
// that committed between the two, and the page would silently skip what it removed. A prune moves the horizon in the
// transaction that deletes, so one the rows' query saw is seen here too.
func checkHorizon(ctx context.Context, tx pgx.Tx, after int64) error {
	var pruned int64
	if err := tx.QueryRow(ctx, `SELECT pruned_through FROM outbox_horizon`).Scan(&pruned); err != nil {
		return err
	}
	if after < pruned {
		return ErrGone
	}
	return nil
}

// changesWindow is how many feed positions one page looks at: what the app may see is decided row by row, so a page for
// an app that sees little of a long feed would otherwise read all of it and pass the statement timeout.
var changesWindow int64 = 50000

// Changes returns the app's changes after the cursor, in feed order, and the cursor to continue from. A page may be
// short, or empty, before the feed's end; the cursor has moved then (ChangesPage says whether there may be more).
func (s *Store) Changes(ctx context.Context, app App, after int64, limit int) ([]Change, int64, error) {
	out, next, _, err := s.ChangesPage(ctx, app, after, limit)
	return out, next, err
}

// ChangesPage is Changes, and whether asking again at once may give more.
func (s *Store) ChangesPage(ctx context.Context, app App, after int64, limit int) (out []Change, next int64, more bool, err error) {
	if _, err := s.Sequence(ctx); err != nil {
		return nil, 0, false, err
	}
	limit = FeedLimit(limit)
	next = after
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var head int64
		if err := tx.QueryRow(ctx, feedHead).Scan(&head); err != nil {
			return err
		}
		end := head
		if head-after > changesWindow {
			end = after + changesWindow
		}
		rows, err := tx.Query(ctx, `SELECT o.seq, o.id, o.type, o.subject, o.tenant_id, o.version, o.created_at, o.payload
			FROM outbox o WHERE o.seq > $3 AND o.seq <= $4 AND `+appChangeFilter+`
			ORDER BY o.seq LIMIT $5`, app.ID, app.Slug, after, end, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Change, error) {
			var c Change
			err := r.Scan(&c.Seq, &c.ID, &c.Type, &c.Subject, &c.TenantID, &c.Version, &c.Time, &c.Payload)
			return c, err
		})
		if err != nil {
			return err
		}
		if err := checkHorizon(ctx, tx, after); err != nil {
			return err
		}
		// a short page means everything up to end was looked at, including rows this app may not see
		if len(out) == limit {
			next, more = out[len(out)-1].Seq, true
		} else {
			next, more = max(end, after), end < head
		}
		return nil
	})
	if err != nil {
		return nil, after, false, err
	}
	return out, next, more, nil
}

// FeedLimit is the page size used for a requested limit: 500 by default, at most 1000.
func FeedLimit(limit int) int {
	if limit <= 0 || limit > 1000 {
		return 500
	}
	return limit
}

// pruneBatch is how many outbox rows PruneOutbox deletes in one transaction, so that a backlog does not make one
// long one.
var pruneBatch = 10000

// PruneOutbox deletes the oldest sequenced rows, up to the first one younger than keep, and moves the horizon with
// them, so stale cursors get ErrGone. It reads from the oldest row onwards, so its cost follows what there is to
// delete, not how much the feed keeps. A row older than keep behind a younger one waits until that one is due. The
// number deleted is returned with an error too: earlier batches stay deleted.
func (s *Store) PruneOutbox(ctx context.Context, keep time.Duration) (int64, error) {
	ctx = LongWork(ctx)
	var total int64
	for {
		var n int64
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if err := s.setLimits(ctx, tx); err != nil {
				return err
			}
			var through *int64
			if err := tx.QueryRow(ctx, `SELECT max(seq) FROM (
					SELECT seq, bool_and(created_at < now() - $1::interval) OVER (ORDER BY seq) AS due
					FROM (SELECT seq, created_at FROM outbox WHERE seq IS NOT NULL ORDER BY seq LIMIT $2) oldest
				) o WHERE due`, keep.String(), pruneBatch).Scan(&through); err != nil || through == nil {
				return err
			}
			tag, err := tx.Exec(ctx, `DELETE FROM outbox WHERE seq <= $1`, *through)
			if err != nil {
				return err
			}
			n = tag.RowsAffected()
			_, err = tx.Exec(ctx, `UPDATE outbox_horizon SET pruned_through = greatest(pruned_through, $1)`, *through)
			return err
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < int64(pruneBatch) {
			return total, nil
		}
	}
}

// Snapshot is the current state of one tenant as an app sees it, or without a tenant the index of tenants, and the
// feed cursor to continue from. A snapshot comes a page at a time (contract §7; docs/review/2026-11-29-backend.md A9,
// D1): NextPage continues it, and every page is applied as it comes.
type Snapshot struct {
	Cursor int64 `json:"cursor"`
	// AsOfVersion is the newest version handed out when the snapshot began: a row the app holds with a version up to
	// it that the complete snapshot does not name was deleted (roles) or left (tenants) while the app was not looking.
	AsOfVersion int64        `json:"as_of_version"`
	Tenant      *Tenant      `json:"tenant,omitempty"`
	Workspaces  []Workspace  `json:"workspaces,omitempty"`
	Users       []User       `json:"users,omitempty"`
	Members     []Membership `json:"memberships,omitempty"`
	Grants      []Grant      `json:"grants,omitempty"`
	Placement   *Placement   `json:"placement,omitempty"`
	Roles       []Role       `json:"roles"`             // the app's every live role, on every page
	Tenants     []uuid.UUID  `json:"tenants,omitempty"` // without a tenant: the tenants that have the app enabled
	// TenantsLeft, without a tenant: the tenants that had the app and turned it off, or are being deleted or were
	// deleted, as they are now
	TenantsLeft []TenantLeft `json:"tenants_left,omitempty"`
	// AppStatus, with a tenant: the tenant's switch for the app; a tenant that turned it off answers its row only
	AppStatus string `json:"app_status,omitempty"`
	NextPage  string `json:"next_page,omitempty"`
}

// TenantLeft is a tenant an app should no longer serve, with what it missed: the tenant's row (its status deleting
// or deleted) and the app's switch for it (disabled), each with its version.
type TenantLeft struct {
	Tenant     Tenant `json:"tenant"`
	AppStatus  string `json:"app_status"`
	AppVersion int64  `json:"app_version"`
}

// SnapshotQuery asks for a page of a snapshot: Tenant's (uuid.Nil: the index), Limit rows at most after Page.
type SnapshotQuery struct {
	Tenant uuid.UUID
	Limit  int    // 0: the whole snapshot in one answer, refused with ErrTooManyRows above SnapshotCap rows
	Page   string // the previous page's NextPage
	// Users, with a tenant and without Limit and Page: only the rows of those of these people who are its members
	// (SnapshotUsersCap at most), and no other part. nil: the snapshot.
	Users []uuid.UUID
}

// SnapshotUsersCap is the most people one SnapshotQuery names.
const SnapshotUsersCap = 100

// SnapshotCap is the most rows a snapshot answers without a limit, and the largest limit a page takes (a variable for
// tests).
var SnapshotCap = 5000

// ErrTooManyRows: a snapshot asked for without a limit would hold more than SnapshotCap rows.
var ErrTooManyRows = errors.New("this snapshot holds more rows than one answer carries; ask for it a page at a " +
	"time with limit and page (contract §7)")

// snapshotParts are a snapshot's parts in the order they come: memberships before users, so that a user's row never
// arrives before the membership that lets a tenant's storage hold it.
var snapshotParts = map[bool][]string{true: {"tenants", "left"}, false: {"workspaces", "memberships", "users", "grants"}}

// snapshotPage decodes a snapshot's page token: the part to go on with and the last id given in it.
func snapshotPage(q SnapshotQuery) (part int, after uuid.UUID, err error) {
	if q.Page == "" {
		return 0, uuid.Nil, nil
	}
	keys, err := Page{Cursor: q.Page}.after("snapshot", "sss")
	if err != nil || keys[0] != q.Tenant.String() {
		return 0, uuid.Nil, ErrBadCursor
	}
	part = slices.Index(snapshotParts[q.Tenant == uuid.Nil], keys[1])
	if part < 0 {
		return 0, uuid.Nil, ErrBadCursor
	}
	if keys[2] != "" {
		if after, err = uuid.Parse(keys[2]); err != nil {
			return 0, uuid.Nil, ErrBadCursor
		}
	}
	return part, after, nil
}

// AppSnapshot returns a page of the app's snapshot: its roles and, for a tenant that enabled the app, its directory;
// without a tenant, the tenants to snapshot next and those that left. A tenant that had the app and turned it off
// answers its row only. The cursor is taken first, so replaying the feed from the first page's cursor can only repeat
// changes already included, which the version rule ignores.
func (s *Store) AppSnapshot(ctx context.Context, app App, q SnapshotQuery) (Snapshot, error) {
	part, after, err := snapshotPage(q)
	if err != nil {
		return Snapshot{}, err
	}
	size := q.Limit
	if size <= 0 || size > SnapshotCap {
		size = SnapshotCap
	}
	if _, err := s.Sequence(ctx); err != nil {
		return Snapshot{}, err
	}
	var out Snapshot
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, feedHead).Scan(&out.Cursor); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT last_value FROM matura_version_seq`).Scan(&out.AsOfVersion); err != nil {
			return err
		}
		var err error
		if out.Roles, err = listRoles(ctx, tx, app.ID); err != nil {
			return err
		}
		if q.Tenant != uuid.Nil {
			var version int64
			err := tx.QueryRow(ctx, `SELECT status, version FROM tenant_app WHERE tenant_id = $1 AND app_id = $2`,
				q.Tenant, app.ID).Scan(&out.AppStatus, &version)
			if err != nil {
				return mapErr(err)
			}
			t, err := scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE id = $1`, q.Tenant))
			if err != nil {
				return err
			}
			t = t.Contract()
			out.Tenant = &t
			if out.AppStatus != "enabled" {
				return nil
			}
			if q.Users != nil {
				_, _, err := out.readPart(ctx, tx, q, app, "users", uuid.Nil, len(q.Users))
				return err
			}
			p, err := scanPlacement(tx.QueryRow(ctx, `SELECT `+placementCols+` FROM binding WHERE tenant_id = $1
				AND app_id = $2 AND service = 'main'`, q.Tenant, app.ID))
			switch {
			case err == nil:
				out.Placement = &p
			case err != ErrNotFound:
				return err
			}
		}
		parts := snapshotParts[q.Tenant == uuid.Nil]
		left := size
		for ; part < len(parts); part, after = part+1, uuid.Nil {
			n, last, err := out.readPart(ctx, tx, q, app, parts[part], after, left+1)
			if err != nil {
				return err
			}
			if n > left { // more of this part than the page holds: the page ends at its last row kept
				out.trim(parts[part], left)
				out.NextPage = cursorOf("snapshot", q.Tenant.String(), parts[part], last.String())
				return nil
			}
			if left -= n; left == 0 && part+1 < len(parts) {
				out.NextPage = cursorOf("snapshot", q.Tenant.String(), parts[part+1], "")
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return Snapshot{}, err
	}
	if q.Limit <= 0 && out.NextPage != "" {
		return Snapshot{}, ErrTooManyRows
	}
	return out, nil
}

// readPart appends up to limit rows of one part after an id and returns how many it read and, when it read limit,
// the id of the last row a page cut before the extra one keeps.
func (out *Snapshot) readPart(ctx context.Context, tx pgx.Tx, q SnapshotQuery, app App, part string, after uuid.UUID,
	limit int) (int, uuid.UUID, error) {
	tenantID := q.Tenant
	var keys []uuid.UUID
	var err error
	switch part {
	case "tenants":
		rows, qerr := tx.Query(ctx, `SELECT tenant_id FROM tenant_app WHERE app_id = $1 AND status = 'enabled'
			AND tenant_id > $2 ORDER BY tenant_id LIMIT $3`, app.ID, after, limit)
		if qerr != nil {
			return 0, uuid.Nil, qerr
		}
		var got []uuid.UUID
		if got, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err == nil {
			out.Tenants = append(out.Tenants, got...)
			keys = got
		}
	case "left":
		rows, qerr := tx.Query(ctx, `SELECT `+tenantColsOf("t")+`, ta.status, ta.version
			FROM tenant_app ta JOIN tenant t ON t.id = ta.tenant_id
			WHERE ta.app_id = $1 AND (ta.status <> 'enabled' OR t.status IN ('deleting', 'deleted'))
				AND ta.tenant_id > $2 ORDER BY ta.tenant_id LIMIT $3`, app.ID, after, limit)
		if qerr != nil {
			return 0, uuid.Nil, qerr
		}
		var got []TenantLeft
		if got, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (TenantLeft, error) {
			var l TenantLeft
			err := r.Scan(append(tenantDest(&l.Tenant), &l.AppStatus, &l.AppVersion)...)
			l.Tenant = l.Tenant.Contract()
			return l, err
		}); err == nil {
			out.TenantsLeft = append(out.TenantsLeft, got...)
			for _, l := range got {
				keys = append(keys, l.Tenant.ID)
			}
		}
	case "workspaces":
		rows, qerr := tx.Query(ctx, `SELECT `+workspaceCols+` FROM workspace WHERE tenant_id = $1 AND id > $2
			ORDER BY id LIMIT $3`, tenantID, after, limit)
		if qerr != nil {
			return 0, uuid.Nil, qerr
		}
		var got []Workspace
		if got, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Workspace, error) { return scanWorkspace(r) }); err == nil {
			out.Workspaces = append(out.Workspaces, got...)
			for _, w := range got {
				keys = append(keys, w.ID)
			}
		}
	case "users":
		rows, qerr := tx.Query(ctx, `SELECT `+userCols+` FROM app_user WHERE id IN
			(SELECT user_id FROM membership WHERE tenant_id = $1 AND status <> 'removed') AND id > $2
			AND ($4::uuid[] IS NULL OR id = ANY($4)) ORDER BY id LIMIT $3`, tenantID, after, limit, q.Users)
		if qerr != nil {
			return 0, uuid.Nil, qerr
		}
		var got []User
		if got, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (User, error) { return scanUser(r) }); err == nil {
			out.Users = append(out.Users, got...)
			for _, u := range got {
				keys = append(keys, u.ID)
			}
		}
	case "memberships":
		rows, qerr := tx.Query(ctx, `SELECT `+memberCols+` FROM membership m JOIN app_user u ON u.id = m.user_id
			WHERE m.tenant_id = $1 AND m.user_id > $2 ORDER BY m.user_id LIMIT $3`, tenantID, after, limit)
		if qerr != nil {
			return 0, uuid.Nil, qerr
		}
		var got []Membership
		if got, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Membership, error) { return scanMember(r) }); err == nil {
			out.Members = append(out.Members, got...)
			for _, m := range got {
				keys = append(keys, m.UserID)
			}
		}
	case "grants":
		rows, qerr := tx.Query(ctx, `SELECT `+grantCols+` FROM role_grant g JOIN app a ON a.id = g.app_id
			WHERE g.tenant_id = $1 AND g.app_id = $2 AND g.id > $3 ORDER BY g.id LIMIT $4`, tenantID, app.ID, after, limit)
		if qerr != nil {
			return 0, uuid.Nil, qerr
		}
		var got []Grant
		if got, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Grant, error) { return scanGrant(r) }); err == nil {
			out.Grants = append(out.Grants, got...)
			for _, g := range got {
				keys = append(keys, g.ID)
			}
		}
	}
	if err != nil {
		return 0, uuid.Nil, err
	}
	last := uuid.Nil
	if len(keys) == limit && limit > 1 {
		last = keys[limit-2]
	}
	return len(keys), last, nil
}

// trim keeps the first n rows of a part: a page reads each part once, so its slice holds that read alone.
func (out *Snapshot) trim(part string, n int) {
	switch part {
	case "tenants":
		out.Tenants = out.Tenants[:n]
	case "left":
		out.TenantsLeft = out.TenantsLeft[:n]
	case "workspaces":
		out.Workspaces = out.Workspaces[:n]
	case "users":
		out.Users = out.Users[:n]
	case "memberships":
		out.Members = out.Members[:n]
	case "grants":
		out.Grants = out.Grants[:n]
	}
}
