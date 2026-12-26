// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// InvitationTTL is how long an invitation link works (UM-2).
const InvitationTTL = 7 * 24 * time.Hour

var (
	// ErrInvitationGone is an invitation that was accepted, revoked or has expired (or a token that never existed).
	ErrInvitationGone = errors.New("this invitation is no longer valid; ask your admin for a new invitation")
	// ErrWrongInvitee is a signed-in user whose email is not the invited one.
	ErrWrongInvitee = errors.New("this invitation was sent to a different email address; sign in with that address")
	// ErrEmailNotVerified is the invited address on an account that has not proved it holds it.
	ErrEmailNotVerified = errors.New("verify your email address first, then open the invitation link again")
)

// InvitedRole is an app role an invitation gives on acceptance. WorkspaceID nil means the whole tenant.
type InvitedRole struct {
	App         string     `json:"app"`
	Role        string     `json:"role"`
	WorkspaceID *uuid.UUID `json:"workspace_id,omitempty"`
}

type Invitation struct {
	ID         uuid.UUID     `json:"id"`
	TenantID   uuid.UUID     `json:"tenant_id"`
	Email      string        `json:"email"`
	TenantRole string        `json:"tenant_role"`
	AppRoles   []InvitedRole `json:"app_roles"`
	// Collections are the role collections it gives at acceptance (docs/review/2026-11-30-portals-roles-linking.md
	// §2.3); one deleted since is skipped.
	Collections []uuid.UUID `json:"collections"`
	Delivery    string      `json:"delivery"`
	DeliverTo   *string     `json:"deliver_to"`
	ExpiresAt   time.Time   `json:"expires_at"`
	State       string      `json:"state"` // pending, accepted, revoked, expired
	InvitedBy   *uuid.UUID  `json:"invited_by"`
	AcceptedBy  *uuid.UUID  `json:"accepted_by"`
	AcceptedAt  *time.Time  `json:"accepted_at"`
	SentCount   int         `json:"sent_count"`
	Version     int64       `json:"version"`
	CreatedAt   time.Time   `json:"created_at"`
}

// Recipient is where the invitation email goes: deliver_to when set, else the invited address.
func (i Invitation) Recipient() string {
	if i.DeliverTo != nil && *i.DeliverTo != "" {
		return *i.DeliverTo
	}
	return i.Email
}

// a pending invitation past its expiry reads as expired without a background job
const invitationCols = `id, tenant_id, email, tenant_role, app_roles, delivery, deliver_to, expires_at,
	` + invitationState + `,
	invited_by, accepted_by, accepted_at, sent_count, version, created_at, collections`

func scanInvitation(row pgx.Row) (Invitation, error) {
	var i Invitation
	var roles, collections []byte
	err := row.Scan(&i.ID, &i.TenantID, &i.Email, &i.TenantRole, &roles, &i.Delivery, &i.DeliverTo, &i.ExpiresAt,
		&i.State, &i.InvitedBy, &i.AcceptedBy, &i.AcceptedAt, &i.SentCount, &i.Version, &i.CreatedAt, &collections)
	if err != nil {
		return i, mapErr(err)
	}
	if err := json.Unmarshal(roles, &i.AppRoles); err != nil {
		return i, err
	}
	if i.AppRoles == nil {
		i.AppRoles = []InvitedRole{}
	}
	if err := json.Unmarshal(collections, &i.Collections); err != nil {
		return i, err
	}
	if i.Collections == nil {
		i.Collections = []uuid.UUID{}
	}
	return i, nil
}

// HashToken is how invitation tokens are stored: only their SHA-256, so a database read does not reveal links.
func HashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

type NewInvitation struct {
	Email      string
	TenantRole string
	AppRoles   []InvitedRole
	// Collections are role collections to give at acceptance, by id; CollectionNames by name (ignoring case, the CSV
	// column), added to them. With neither and no AppRoles the person joins with no access to any app.
	Collections     []uuid.UUID
	CollectionNames []string
	DeliverTo       string
	InvitedBy       uuid.UUID
	Token           string // the secret in the link; only its hash is kept
	// temporary-password invitations (TS6): the account maturad created, accepted at its first sign-in
	Delivery  string        // link (default) or temp_password
	AccountID uuid.UUID     // with temp_password
	TTL       time.Duration // default InvitationTTL
}

// TempPasswordTTL is how long a temporary password may be used for a first sign-in (a variable for tests).
var TempPasswordTTL = 72 * time.Hour

// Compose writes the email for an invitation; the API supplies it because it knows the public URL and the token.
type Compose func(Invitation) Email

// about ties the message with an invitation's link to this sending of it. A temporary password works however often the
// invitation is sent, so its message stands on its own.
func (e Email) about(i Invitation) Email {
	if i.Delivery == "link" {
		e.InvitationID, e.InvitationSend = i.ID, i.SentCount
	}
	return e
}

// InvitationLimits bound the mail an organisation can have the installation send; 0 is no limit.
type InvitationLimits struct {
	PerDay           int // made and resent in a day (UTC), once the organisation has verified a domain
	PerDayUnverified int // the same before that
	// Pending is how many may wait for an answer at once; never less than the organisation may send in a day
	Pending int
}

// DefaultInvitationLimits are the limits unless SetInvitationLimits says otherwise.
var DefaultInvitationLimits = InvitationLimits{PerDay: 200, PerDayUnverified: 50, Pending: 500}

// SetInvitationLimits sets the installation's limits on invitations (MATURA_INVITATIONS_PER_DAY,
// MATURA_INVITATIONS_PER_DAY_UNVERIFIED and MATURA_PENDING_INVITATIONS). A plan's max_invitations_per_day replaces the
// numbers per day. Call it before the store is used. They do not hold for operators.
func (s *Store) SetInvitationLimits(l InvitationLimits) { s.invitationLimits = l }

const verifiedDomain = `EXISTS (SELECT 1 FROM tenant_domain WHERE tenant_id = $1 AND verified_at IS NOT NULL)`

// HasVerifiedDomain reports whether the tenant has proved that it holds an email domain.
func (s *Store) HasVerifiedDomain(ctx context.Context, tenantID uuid.UUID) (bool, error) {
	var ok bool
	err := s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT `+verifiedDomain, tenantID).Scan(&ok)
	})
	return ok, err
}

// chargeInvitation counts one more invitation of today, or refuses it with *LimitError saying what the admin can do.
// newTo is the address of a new invitation, which must also fit among the pending ones; empty for one sent again. It
// locks the tenant row, so invitations made at once are counted one after another.
func (s *Store) chargeInvitation(ctx context.Context, tx pgx.Tx, sc Scope, tenantID uuid.UUID, newTo string) error {
	if sc.Operator {
		return nil
	}
	if err := lockTenant(ctx, tx, tenantID); err != nil {
		return err
	}
	plan, err := effectiveLimits(ctx, tx, tenantID)
	if err != nil {
		return err
	}
	const today = `(now() AT TIME ZONE 'UTC')::date`
	var sent int
	var verified bool
	if err := tx.QueryRow(ctx, `SELECT CASE WHEN invitations_day = `+today+` THEN invitations_sent ELSE 0 END, `+
		verifiedDomain+` FROM tenant WHERE id = $1`, tenantID).Scan(&sent, &verified); err != nil {
		return err
	}
	limits := s.invitationLimits
	perDay := limits.PerDay
	if !verified {
		perDay = limits.PerDayUnverified
	}
	limited, pendingLimited := perDay > 0, limits.Pending > 0
	if plan.MaxInvitationsPerDay != nil {
		perDay = *plan.MaxInvitationsPerDay
		limited, pendingLimited = perDay >= 0, pendingLimited && perDay >= 0
	}
	if limited && sent >= perDay {
		ways := "share a sign-up link instead, or ask the installation's operators for a higher limit"
		if plan.MaxInvitationsPerDay == nil && !verified {
			switch {
			case limits.PerDay == 0:
				ways = "verify your email domain under Single sign-on, which lifts this limit, " + ways
			case limits.PerDay > perDay:
				ways = fmt.Sprintf("verify your email domain under Single sign-on, which allows %d a day, %s",
					limits.PerDay, ways)
			}
		}
		return &LimitError{Limit: "invitations_per_day", Max: &perDay, Used: sent,
			Msg: fmt.Sprintf("this organisation may send %d invitations a day and has sent %d today; to go on now, %s. "+
				"Otherwise go on after 00:00 UTC", perDay, sent, ways)}
	}
	if newTo != "" && pendingLimited {
		most := max(limits.Pending, perDay)
		var pending int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM invitation WHERE tenant_id = $1 AND state = 'pending'
			AND expires_at > now() AND lower(email) <> lower($2)`, tenantID, newTo).Scan(&pending); err != nil {
			return err
		}
		if pending >= most {
			return &LimitError{Limit: "pending_invitations", Max: &most, Used: pending,
				Msg: fmt.Sprintf("%d invitations of this organisation wait for an answer and at most %d may; revoke those "+
					"no longer needed, share a sign-up link instead, or ask the installation's operators for a higher "+
					"limit. Invitations nobody accepts stop counting after 7 days", pending, most)}
		}
	}
	_, err = tx.Exec(ctx, `UPDATE tenant SET invitations_sent = $2, invitations_day = `+today+` WHERE id = $1`,
		tenantID, sent+1)
	return err
}

func validEmail(s string) bool {
	at := strings.IndexByte(s, '@')
	return at > 0 && at < len(s)-1 && !strings.ContainsAny(s, " \t\r\n<>,;")
}

// CreateInvitation invites someone to the tenant (UM-1). An earlier pending invitation to the same address is
// revoked, so only the newest link works. Someone who is already an active member gets ErrConflict.
func (s *Store) CreateInvitation(ctx context.Context, sc Scope, tenantID uuid.UUID, in NewInvitation, compose Compose) (Invitation, error) {
	if err := in.check(); err != nil {
		return Invitation{}, err
	}
	var out Invitation
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		// it makes an owner, or takes the place of an invitation that would have
		owners := in.TenantRole == "owner"
		if !owners {
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM invitation WHERE tenant_id = $1
				AND email_lower = lower($2) AND state = 'pending' AND tenant_role = 'owner')`, tenantID, in.Email).
				Scan(&owners); err != nil {
				return err
			}
		}
		if owners {
			if err := requireOwner(ctx, tx, sc, tenantID, changeOwnerInvitations); err != nil {
				return err
			}
		}
		if err := s.chargeInvitation(ctx, tx, sc, tenantID, in.Email); err != nil {
			return err
		}
		var err error
		out, err = createInvitation(ctx, tx, tenantID, in, compose)
		return err
	})
	return out, err
}

// changeOwnerInvitations is what requireOwner refuses to others than owners about invitations.
const changeOwnerInvitations = "invite owners, or change and withdraw their invitations"

// check validates a new invitation and fills in its defaults.
func (in *NewInvitation) check() error {
	in.Email = strings.TrimSpace(in.Email)
	in.DeliverTo = strings.TrimSpace(in.DeliverTo)
	if !validEmail(in.Email) {
		return invalid("email must be an email address")
	}
	if in.DeliverTo != "" && !validEmail(in.DeliverTo) {
		return invalid("deliver_to must be an email address")
	}
	if in.TenantRole == "" {
		in.TenantRole = "member"
	}
	if !tenantRoles[in.TenantRole] {
		return invalid("tenant role must be owner, admin, billing or member")
	}
	if in.AppRoles == nil {
		in.AppRoles = []InvitedRole{}
	}
	if in.Collections == nil {
		in.Collections = []uuid.UUID{}
	}
	if in.Delivery == "" {
		in.Delivery = "link"
	}
	if in.Delivery == "temp_password" && in.AccountID == uuid.Nil {
		return invalid("a temporary-password invitation needs the account it created")
	}
	if in.TTL <= 0 {
		in.TTL = InvitationTTL
	}
	return nil
}

// createInvitation writes a checked invitation and queues its email, in tx (which is in the tenant's scope).
func createInvitation(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, in NewInvitation, compose Compose) (Invitation, error) {
	var out Invitation
	err := func() error {
		policy, err := getPolicy(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if !policy.AllowsEmail(in.Email) {
			return invalid("this organisation only invites addresses in %s", strings.Join(policy.AllowedEmailDomains, ", "))
		}
		if err := checkInvitedRoles(ctx, tx, tenantID, in.AppRoles); err != nil {
			return err
		}
		collections := in.Collections
		if len(in.CollectionNames) > 0 {
			named, err := collectionIDsByName(ctx, tx, tenantID, in.CollectionNames)
			if err != nil {
				return err
			}
			collections = distinctIDs(append(slices.Clone(collections), named...))
		}
		if err := checkJoinCollections(ctx, tx, tenantID, collections, false); err != nil {
			return err
		}
		var member bool
		// the people with the address first, then their membership by key, so that not every member is compared
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_user u CROSS JOIN LATERAL (SELECT 1 FROM membership
			WHERE tenant_id = $1 AND user_id = u.id AND status = 'active' OFFSET 0) m WHERE lower(u.email) = lower($2))`,
			tenantID, in.Email).Scan(&member); err != nil {
			return err
		}
		if member {
			return fmt.Errorf("%w: %s is already a member", ErrConflict, in.Email)
		}
		if _, err := tx.Exec(ctx, `UPDATE invitation SET state = 'revoked' WHERE tenant_id = $1
			AND email_lower = lower($2) AND state = 'pending'`, tenantID, in.Email); err != nil {
			return err
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		roles, _ := json.Marshal(in.AppRoles)
		named, _ := json.Marshal(collections)
		var deliverTo, invitedBy any
		if in.DeliverTo != "" {
			deliverTo = in.DeliverTo
		}
		if in.InvitedBy != uuid.Nil {
			invitedBy = in.InvitedBy
		}
		var account any
		if in.AccountID != uuid.Nil {
			account = in.AccountID
		}
		if out, err = scanInvitation(tx.QueryRow(ctx, `INSERT INTO invitation (id, tenant_id, email, tenant_role,
			app_roles, delivery, deliver_to, token_hash, expires_at, state, invited_by, sent_count, version, account_id,
			collections)
			VALUES ($1, $2, $3, $4, $5, $11, $6, $7, now() + $8 * interval '1 second', 'pending', $9, 1, $10, $12, $13)
			RETURNING `+invitationCols, ids.New(), tenantID, in.Email, in.TenantRole, roles, deliverTo,
			HashToken(in.Token), int64(in.TTL.Seconds()), invitedBy, v, in.Delivery, account, named)); err != nil {
			return err
		}
		if err := auditInvitation(ctx, tx, "invitation.created", out); err != nil {
			return err
		}
		if compose == nil {
			return nil
		}
		mail := compose(out)
		if mail.To == "" {
			return nil
		}
		return enqueueEmail(ctx, tx, tenantID, mail.about(out))
	}()
	return out, err
}

// checkInvitedRoles refuses roles that could not be granted now: an unknown or disabled app, a role the app does
// not have, or a workspace of another tenant.
func checkInvitedRoles(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, roles []InvitedRole) error {
	for _, r := range roles {
		var appID uuid.UUID
		err := tx.QueryRow(ctx, `SELECT a.id FROM app a
			JOIN tenant_app ta ON ta.app_id = a.id AND ta.tenant_id = $1 AND ta.status = 'enabled'
			WHERE a.slug = $2`, tenantID, r.App).Scan(&appID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		ok := err == nil
		if ok {
			if ok, err = holdRole(ctx, tx, appID, r.Role); err != nil {
				return err
			}
		}
		if !ok {
			return invalid("%s is not an enabled app with a role %q", r.App, r.Role)
		}
		if r.WorkspaceID != nil {
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace WHERE tenant_id = $1 AND id = $2)`,
				tenantID, *r.WorkspaceID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return invalid("workspace %s is not in this organisation", r.WorkspaceID)
			}
		}
	}
	return nil
}

// renameRoleInInvitations moves the app roles of invitations that can still be accepted (pending, or expired and
// resendable) to a role's new name, so that acceptance grants it. Accepted and revoked invitations are history.
func renameRoleInInvitations(ctx context.Context, tx pgx.Tx, appSlug, from, to string, v int64) error {
	rows, err := tx.Query(ctx, `WITH changed AS (
			UPDATE invitation i SET version = $4, app_roles = (
				SELECT jsonb_agg(CASE WHEN r->>'app' = $1 AND r->>'role' = $2
					THEN jsonb_set(r, '{role}', to_jsonb($3::text)) ELSE r END ORDER BY n)
				FROM jsonb_array_elements(i.app_roles) WITH ORDINALITY AS x(r, n))
			WHERE `+invitationNames+` AND `+liveTenant("i")+`
			RETURNING i.*)
		SELECT `+invitationCols+` FROM changed ORDER BY tenant_id, id`, appSlug, from, to, v)
	if err != nil {
		return err
	}
	invitations, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invitation, error) { return scanInvitation(r) })
	if err != nil {
		return err
	}
	for _, inv := range invitations {
		if err := auditInvitation(ctx, tx, "invitation.updated", inv); err != nil {
			return err
		}
	}
	return nil
}

// invitationNames matches the invitations (alias i) that can still be accepted and name role $2 of app $1.
const invitationNames = `i.state IN ('pending', 'expired')
	AND i.app_roles @> jsonb_build_array(jsonb_build_object('app', $1::text, 'role', $2::text))`

// invitationState is an invitation's state as it reads: a pending one past its expiry is expired.
const invitationState = `CASE WHEN state = 'pending' AND expires_at <= now() THEN 'expired' ELSE state END`

// InvitationQuery is a page of the invitation list, narrowed by every filter that is set.
type InvitationQuery struct {
	Page
	Q             string // part of the address, in any case
	State         string // pending, accepted, revoked or expired
	ExpiresBefore time.Time
	Count         bool // also answer how many the filters match
}

// InvitationCounts is how many invitations a query's filters match, and how many of each state its other filters match.
type InvitationCounts struct {
	Count  int            `json:"count"`
	States map[string]int `json:"states"`
}

// ListInvitations lists the tenant's invitations, the newest first, a page at a time; next is "" on the last page.
// counts is nil unless q.Count asks for them.
func (s *Store) ListInvitations(ctx context.Context, sc Scope, tenantID uuid.UUID, q InvitationQuery) (out []Invitation, next string, counts *InvitationCounts, err error) {
	after, err := q.after("invitations", "tu")
	if err != nil {
		return nil, "", nil, err
	}
	const filter = `tenant_id = $1 AND ($2 = '' OR email ILIKE $3) AND ($4::timestamptz IS NULL OR expires_at < $4)`
	var before *time.Time
	if !q.ExpiresBefore.IsZero() {
		before = &q.ExpiresBefore
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if q.Count {
			rows, err := tx.Query(ctx, `SELECT `+invitationState+`, count(*) FROM invitation WHERE `+filter+` GROUP BY 1`,
				tenantID, q.Q, likePattern(q.Q), before)
			if err != nil {
				return err
			}
			counts = &InvitationCounts{States: map[string]int{"pending": 0, "accepted": 0, "expired": 0, "revoked": 0}}
			var state string
			var n int
			if _, err := pgx.ForEachRow(rows, []any{&state, &n}, func() error {
				counts.States[state] = n
				if q.State == "" || q.State == state {
					counts.Count += n
				}
				return nil
			}); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT `+invitationCols+` FROM invitation WHERE `+filter+`
				AND ($5 = '' OR `+invitationState+` = $5) AND ($6 OR (created_at, id) < ($7, $8::uuid))
			ORDER BY created_at DESC, id DESC LIMIT $9`, tenantID, q.Q, likePattern(q.Q), before, q.State,
			after == nil, timeOr(keyAt(after, 0)), uuidOr(keyAt(after, 1)), q.Size()+1)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invitation, error) { return scanInvitation(r) })
		return err
	})
	if err != nil {
		return nil, "", nil, err
	}
	out, next = cut(out, q.Page, "invitations", func(i Invitation) []string { return []string{timeKey(i.CreatedAt), i.ID.String()} })
	return out, next, counts, nil
}

func getInvitation(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID) (Invitation, error) {
	return scanInvitation(tx.QueryRow(ctx, `SELECT `+invitationCols+` FROM invitation
		WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, id))
}

// ResendInvitation gives a pending or expired invitation a new link and expiry and sends it again; the old link
// stops working.
func (s *Store) ResendInvitation(ctx context.Context, sc Scope, tenantID, id uuid.UUID, token string, compose Compose) (Invitation, error) {
	var out Invitation
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		// the tenant's lock, which chargeInvitation takes, before the invitation's row (as an acceptance takes them)
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		cur, err := getInvitation(ctx, tx, tenantID, id)
		if err != nil {
			return err
		}
		if cur.State != "pending" && cur.State != "expired" {
			return invalid("this invitation was %s; send a new one instead", cur.State)
		}
		if cur.TenantRole == "owner" {
			if err := requireOwner(ctx, tx, sc, tenantID, changeOwnerInvitations); err != nil {
				return err
			}
		}
		if err := s.chargeInvitation(ctx, tx, sc, tenantID, ""); err != nil {
			return err
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if out, err = scanInvitation(tx.QueryRow(ctx, `UPDATE invitation SET token_hash = $3, state = 'pending',
			expires_at = now() + $4 * interval '1 second', sent_count = sent_count + 1, version = $5
			WHERE tenant_id = $1 AND id = $2 RETURNING `+invitationCols,
			tenantID, id, HashToken(token), int64(InvitationTTL.Seconds()), v)); err != nil {
			return err
		}
		if err := auditInvitation(ctx, tx, "invitation.resent", out); err != nil {
			return err
		}
		return enqueueEmail(ctx, tx, tenantID, compose(out).about(out))
	})
	return out, err
}

// RevokeInvitation stops a pending invitation's link from working.
func (s *Store) RevokeInvitation(ctx context.Context, sc Scope, tenantID, id uuid.UUID) error {
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		cur, err := getInvitation(ctx, tx, tenantID, id)
		if err != nil {
			return err
		}
		if cur.State == "accepted" {
			return invalid("this invitation was already accepted; remove the member instead")
		}
		if cur.TenantRole == "owner" {
			if err := requireOwner(ctx, tx, sc, tenantID, changeOwnerInvitations); err != nil {
				return err
			}
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE invitation SET state = 'revoked', version = $3 WHERE tenant_id = $1 AND id = $2`,
			tenantID, id, v); err != nil {
			return err
		}
		cur.State = "revoked"
		return auditInvitation(ctx, tx, "invitation.revoked", cur)
	})
}

// AcceptInvitation adds the signed-in user to the invitation's tenant with its tenant role, app roles and role
// collections, and the collections given to everyone who joins (grantOnJoin); no app's default role once the
// organisation has moved to access only through roles. The user's verified email must be the invited one. A user who
// is already a member keeps their tenant role and gains the invitation's app roles and collections. An app role that
// can no longer be granted (the app was disabled or the role deleted since), or a collection deleted since, is skipped.
func (s *Store) AcceptInvitation(ctx context.Context, userID uuid.UUID, email string, emailVerified bool,
	token string) (Invitation, Membership, error) {
	var tenantID uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT tenant_id FROM invitation WHERE token_hash = $1`, HashToken(token)).Scan(&tenantID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Invitation{}, Membership{}, ErrInvitationGone
	}
	if err != nil {
		return Invitation{}, Membership{}, err
	}
	var inv Invitation
	var m Membership
	err = s.tx(ctx, Scope{TenantID: tenantID, UserID: userID}, func(tx pgx.Tx) error {
		// the tenant's lock, which acceptPending takes, before the invitation's row (as the access change takes them)
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		var err error
		if inv, err = scanInvitation(tx.QueryRow(ctx, `SELECT `+invitationCols+` FROM invitation
			WHERE tenant_id = $1 AND token_hash = $2 FOR UPDATE`, tenantID, HashToken(token))); err != nil {
			return ErrInvitationGone
		}
		var tenantStatus string
		if err := tx.QueryRow(ctx, `SELECT status FROM tenant WHERE id = $1`, tenantID).Scan(&tenantStatus); err != nil {
			return mapErr(err)
		}
		if inv.State != "pending" || tenantStatus != "active" {
			return ErrInvitationGone
		}
		if !strings.EqualFold(strings.TrimSpace(email), inv.Email) {
			return ErrWrongInvitee
		}
		if !emailVerified {
			return ErrEmailNotVerified
		}
		if inv, err = acceptPending(ctx, tx, tenantID, inv, userID); err != nil {
			return err
		}
		m, err = getMember(ctx, tx, tenantID, userID, false)
		return err
	})
	return inv, m, err
}

// InvitationPreview is what the accept page shows to whoever holds the link, before they sign in.
type InvitationPreview struct {
	TenantName string    `json:"tenant_name"`
	Email      string    `json:"email"`
	State      string    `json:"state"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// PreviewInvitation looks an invitation up by its token; ErrInvitationGone when the token is unknown.
func (s *Store) PreviewInvitation(ctx context.Context, token string) (InvitationPreview, error) {
	var out InvitationPreview
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT t.name, i.email,
			CASE WHEN i.state = 'pending' AND (i.expires_at <= now() OR t.status <> 'active') THEN 'expired'
			     ELSE i.state END, i.expires_at
			FROM invitation i JOIN tenant t ON t.id = i.tenant_id WHERE i.token_hash = $1`,
			HashToken(token)).Scan(&out.TenantName, &out.Email, &out.State, &out.ExpiresAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrInvitationGone
	}
	return out, err
}

func auditInvitation(ctx context.Context, tx pgx.Tx, action string, inv Invitation) error {
	return audit(ctx, tx, inv.TenantID, action, "tenants/"+inv.TenantID.String()+"/invitations/"+inv.ID.String(),
		map[string]any{"id": inv.ID, "email": inv.Email, "tenant_role": inv.TenantRole, "app_roles": inv.AppRoles,
			"collections": inv.Collections, "deliver_to": inv.DeliverTo, "state": inv.State, "expires_at": inv.ExpiresAt,
			"sent_count": inv.SentCount})
}

// acceptPending makes the user a member with the invitation's roles and marks it accepted, in tx.
func acceptPending(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, inv Invitation, userID uuid.UUID) (Invitation, error) {
	if err := lockTenant(ctx, tx, tenantID); err != nil {
		return inv, err
	}
	// the first owner of a tenant an operator created: like an owner it is created with, not counted against the plan
	first := false
	if inv.TenantRole == "owner" {
		var err error
		if first, err = awaitingOwner(ctx, tx, tenantID); err != nil {
			return inv, err
		}
	}
	// ErrConflict: already a member, who keeps the role they have, unless the tenant waits for them to own it
	existing := false
	switch _, err := addMember(ctx, tx, tenantID, userID, inv.TenantRole, !first); {
	case errors.Is(err, ErrConflict):
		existing = true
		if !first {
			break
		}
		cur, err := getMember(ctx, tx, tenantID, userID, true)
		if err != nil {
			return inv, err
		}
		if err := recoverOwner(ctx, tx, tenantID, userID, cur, true); err != nil {
			return inv, err
		}
	case err != nil && !errors.Is(err, ErrConflict):
		return inv, err
	}
	// the organisation just joined is the one the person's next sign-in opens, or preselects (TS5)
	if _, err := tx.Exec(ctx, `UPDATE app_user SET last_tenant_id = $2 WHERE id = $1`, userID, tenantID); err != nil {
		return inv, err
	}
	named := map[string]bool{}
	for _, r := range inv.AppRoles {
		named[r.App] = true
		// a savepoint, so a grant that fails (say it already exists) does not abort the acceptance
		err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			_, err := createGrant(ctx, sp, tenantID, NewGrant{App: r.App, UserID: userID, Role: r.Role,
				WorkspaceID: r.WorkspaceID})
			return err
		})
		var bad *InvalidError
		if err != nil && !errors.Is(err, ErrConflict) && !errors.As(err, &bad) {
			return inv, err
		}
	}
	// the collections it names, those given to everyone who joins (not to a member already), the directory's
	if err := grantOnJoin(ctx, tx, tenantID, userID, Join{Source: "invitation", Collections: inv.Collections,
		By: inv.InvitedBy, Named: named, Member: existing}); err != nil {
		return inv, err
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return inv, err
	}
	if inv, err = scanInvitation(tx.QueryRow(ctx, `UPDATE invitation SET state = 'accepted', accepted_by = $3,
		accepted_at = now(), version = $4 WHERE tenant_id = $1 AND id = $2 RETURNING `+invitationCols,
		tenantID, inv.ID, userID, v)); err != nil {
		return inv, err
	}
	return inv, auditInvitation(ctx, tx, "invitation.accepted", inv)
}

// AcceptTempPasswordInvitations joins an account maturad created for a temporary-password invitation to its
// tenant at the account's first sign-in (token issuance). An invitation past its expiry refuses the sign-in
// (temporary_password_expired) while the account belongs to no tenant yet, and so does a tenant whose plan has no room
// (plan_limit).
func (s *Store) AcceptTempPasswordInvitations(ctx context.Context, userID uuid.UUID) error {
	type pending struct {
		tenant  uuid.UUID
		id      uuid.UUID
		expired bool
	}
	var list []pending
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT tenant_id, id, expires_at <= now() FROM invitation
			WHERE account_id = $1 AND state = 'pending' AND delivery = 'temp_password' ORDER BY created_at`, userID)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (pending, error) {
			var p pending
			return p, r.Scan(&p.tenant, &p.id, &p.expired)
		})
		return err
	})
	if err != nil || len(list) == 0 {
		return err
	}
	accepted, expired, full := 0, 0, 0
	for _, p := range list {
		if p.expired {
			expired++
			continue
		}
		err := s.tx(ctx, Scope{TenantID: p.tenant, UserID: userID}, func(tx pgx.Tx) error {
			if err := lockTenant(ctx, tx, p.tenant); err != nil { // before the invitation's row, as above
				return err
			}
			inv, err := getInvitation(ctx, tx, p.tenant, p.id)
			if err != nil || inv.State != "pending" {
				return err
			}
			var tenantStatus string
			if err := tx.QueryRow(ctx, `SELECT status FROM tenant WHERE id = $1`, p.tenant).Scan(&tenantStatus); err != nil {
				return mapErr(err)
			}
			if tenantStatus != "active" {
				return nil
			}
			_, err = acceptPending(ctx, tx, p.tenant, inv, userID)
			return err
		})
		var limit *LimitError
		if errors.As(err, &limit) { // the invitation waits for room
			full++
			continue
		}
		if err != nil {
			return err
		}
		accepted++
	}
	if accepted == 0 && expired+full > 0 {
		var member bool
		if err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM membership WHERE user_id = $1 AND status = 'active')`,
				userID).Scan(&member)
		}); err != nil {
			return err
		}
		if !member && full > 0 {
			return refuse("plan_limit", "this organisation has no room for more members; ask its admin")
		}
		if !member {
			return refuse("temporary_password_expired", "this temporary password expired; ask your administrator to invite you again")
		}
	}
	return nil
}
