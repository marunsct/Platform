// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// Approvals (technical specification §20.6): an app asks one named person whether an agent may do something, the
// person answers at Matura, and the app uses the answer once.

const (
	maxApprovalSummary = 200 // characters
	// ApprovalTTL is how long a request waits, and its answer can be used, when the app does not say.
	ApprovalTTL    = 10 * time.Minute
	minApprovalTTL = time.Minute
	maxApprovalTTL = 24 * time.Hour
	// maxPendingApprovals is how many requests may wait for one person in one organisation.
	maxPendingApprovals = 20
	// approvalMailEvery is how often one person is mailed about requests at most.
	approvalMailEvery = time.Minute
	// approvalAnswered is how long a person is shown what they answered, and maxAnswered how much of it.
	approvalAnswered = 7 * 24 * time.Hour
	maxAnswered      = 50
	// ApprovalRetention is how long a request is kept. The answer stays in the audit log.
	ApprovalRetention = 90 * 24 * time.Hour
)

// approvalRequestID is what an app may call a request: the id is a segment of the addresses it is read and used at.
var approvalRequestID = regexp.MustCompile(`\A[A-Za-z0-9][A-Za-z0-9._:-]{0,199}\z`)

// Approval is a request for a person's approval, as that person sees it.
type Approval struct {
	ID         uuid.UUID  `json:"id"`
	RequestID  string     `json:"request_id"` // the app's own id for it
	TenantID   uuid.UUID  `json:"tenant_id"`
	TenantName string     `json:"tenant_name"`
	App        string     `json:"app"`
	AppName    string     `json:"app_name"`
	AgentID    uuid.UUID  `json:"agent_id"`
	AgentName  string     `json:"agent_name"`
	AgentKind  string     `json:"agent_kind"`
	PersonID   uuid.UUID  `json:"person_id"`
	Permission string     `json:"permission"`
	Summary    string     `json:"summary"` // what the app says it wants to do, in its words
	State      string     `json:"state"`   // pending, approved, refused, expired or used
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	DecidedAt  *time.Time `json:"decided_at"` // set on an expired one: it was approved, and not used in time
	UsedAt     *time.Time `json:"used_at"`
}

// NewApproval is what an app asks for.
type NewApproval struct {
	ID         string    `json:"id"`
	PersonID   uuid.UUID `json:"person_id"`
	AgentID    uuid.UUID `json:"agent_id"`
	Permission string    `json:"permission"`
	Summary    string    `json:"summary"`
	ExpiresIn  *int      `json:"expires_in"` // seconds
}

// ApprovalError refuses something about an approval because of how it, or what it rests on, is now. Type is the
// problem type; State is the approval's, "" when there is none to tell.
type ApprovalError struct {
	Type, Msg, State string
}

func (e *ApprovalError) Error() string { return e.Msg }

func (in NewApproval) check() (ttl time.Duration, err error) {
	ttl = ApprovalTTL
	if in.ExpiresIn != nil {
		if *in.ExpiresIn < int(minApprovalTTL.Seconds()) || *in.ExpiresIn > int(maxApprovalTTL.Seconds()) {
			return 0, invalid("expires_in must be 60 to 86400 seconds")
		}
		ttl = time.Duration(*in.ExpiresIn) * time.Second
	}
	switch {
	case !approvalRequestID.MatchString(in.ID):
		return 0, invalid("id is required: at most 200 letters, digits and . _ : -, starting with a letter or digit")
	case in.PersonID == uuid.Nil || in.AgentID == uuid.Nil:
		return 0, invalid("person_id and agent_id are required")
	case in.Permission == "":
		return 0, invalid("permission is required")
	case strings.TrimSpace(in.Summary) == "" || utf8.RuneCountInString(in.Summary) > maxApprovalSummary ||
		!oneLine(in.Summary):
		return 0, invalid("summary is required (at most 200 characters on one line)")
	case strings.ContainsFunc(in.Summary, func(r rune) bool { return unicode.Is(unicode.Bidi_Control, r) }):
		// they would show a person other words than the ones recorded
		return 0, invalid("summary must not hold characters that change the direction of text")
	}
	return ttl, nil
}

// approvalState is the state as everybody reads it: what ran out is expired before housekeeping writes it.
const approvalState = `CASE WHEN p.state IN ('pending','approved') AND p.expires_at <= now() THEN 'expired' ELSE p.state END`

const approvalCols = `p.id, p.request_id, p.tenant_id, t.name, a.slug, a.name, p.agent_id, coalesce(g.name, ''),
	coalesce(g.kind, 'agent'), p.person_id, p.permission, p.summary, ` + approvalState + `, p.created_at, p.expires_at,
	p.decided_at, p.used_at`

const approvalFrom = ` FROM approval p JOIN tenant t ON t.id = p.tenant_id JOIN app a ON a.id = p.app_id
	LEFT JOIN agent g ON g.id = p.agent_id`

func scanApproval(row pgx.Row) (Approval, error) {
	var a Approval
	err := row.Scan(&a.ID, &a.RequestID, &a.TenantID, &a.TenantName, &a.App, &a.AppName, &a.AgentID, &a.AgentName,
		&a.AgentKind, &a.PersonID, &a.Permission, &a.Summary, &a.State, &a.CreatedAt, &a.ExpiresAt, &a.DecidedAt,
		&a.UsedAt)
	return a, mapErr(err)
}

func approvalByRequest(ctx context.Context, tx pgx.Tx, tenantID, appID uuid.UUID, requestID string, lock bool) (Approval, error) {
	q := `SELECT ` + approvalCols + approvalFrom + ` WHERE p.tenant_id = $1 AND p.app_id = $2 AND p.request_id = $3`
	if lock {
		q += ` FOR UPDATE OF p`
	}
	return scanApproval(tx.QueryRow(ctx, q, tenantID, appID, requestID))
}

// same says whether the request is the one the approval was made for.
func (a Approval) same(in NewApproval, ttl time.Duration) bool {
	return a.PersonID == in.PersonID && a.AgentID == in.AgentID && a.Permission == in.Permission &&
		a.Summary == in.Summary && a.ExpiresAt.Sub(a.CreatedAt) == ttl
}

// holdsPermission says whether a member holds the permission in the app now, in the whole organisation: a role in one
// workspace is not enough, as an approval names none.
func holdsPermission(ctx context.Context, tx pgx.Tx, app App, m Membership, permission string) (bool, error) {
	roles, err := rolesFor(ctx, tx, app, m.TenantID, m.UserID, m.TenantRole, uuid.Nil)
	if err != nil {
		return false, err
	}
	perms, err := permsOf(ctx, tx, app.ID, roles)
	return slices.Contains(perms, "*") || slices.Contains(perms, permission), err
}

// personMayApprove says whether a person is an active member of the organisation who holds the permission themselves.
func personMayApprove(ctx context.Context, tx pgx.Tx, app App, tenantID, personID uuid.UUID, permission string) (bool, error) {
	return activeHolder(ctx, tx, app, tenantID, personID, permission, true)
}

// agentMayUse says whether an agent is switched on, has not expired and holds the permission.
func agentMayUse(ctx context.Context, tx pgx.Tx, app App, tenantID, agentID uuid.UUID, permission string) (bool, error) {
	var on bool
	err := tx.QueryRow(ctx, `SELECT status = 'active' AND (expires_at IS NULL OR expires_at > now()) FROM agent
		WHERE id = $1 AND tenant_id = $2`, agentID, tenantID).Scan(&on)
	if err == pgx.ErrNoRows || (err == nil && !on) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return activeHolder(ctx, tx, app, tenantID, agentID, permission, false)
}

func activeHolder(ctx context.Context, tx pgx.Tx, app App, tenantID, userID uuid.UUID, permission string, human bool) (bool, error) {
	m, err := getMember(ctx, tx, tenantID, userID, false)
	if err == ErrNotFound || (err == nil && (m.Status != "active" || (m.Kind == "human") != human)) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var account string
	if err := tx.QueryRow(ctx, `SELECT status FROM app_user WHERE id = $1`, userID).Scan(&account); err != nil {
		return false, err
	}
	if account != "active" {
		return false, nil
	}
	return holdsPermission(ctx, tx, app, m, permission)
}

// appMayAsk refuses an app the organisation does not use, and an organisation that is not open.
func appMayAsk(ctx context.Context, tx pgx.Tx, tenantID, appID uuid.UUID) error {
	if err := tenantUsesApp(ctx, tx, tenantID, appID); err != nil {
		return err
	}
	return tenantOpenToApps(ctx, tx, tenantID)
}

// RequestApproval asks a person for an approval, and says whether the request is new: the same id again answers the
// approval as it is now. compose, unless nil, writes the message to the person, who gets one a minute at most; the
// others wait in the portal alone.
func (s *Store) RequestApproval(ctx context.Context, app App, tenantID uuid.UUID, in NewApproval,
	compose func(Approval) Email) (out Approval, created bool, err error) {
	ttl, err := in.check()
	if err != nil {
		return out, false, err
	}
	mailed := true
	if compose != nil {
		// in every organisation, which the transaction below cannot see
		if mailed, err = s.mailedAboutApproval(ctx, in.PersonID); err != nil {
			return out, false, err
		}
	}
	again := func(a Approval) error {
		if out = a; !a.same(in, ttl) {
			return &ApprovalError{Type: "approval-differs", State: a.State,
				Msg: "this id was used for another request: the person, agent, permission, summary or expires_in differs"}
		}
		return nil
	}
	err = s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		if err := appMayAsk(ctx, tx, tenantID, app.ID); err != nil {
			return err
		}
		// one request to a person at a time: the limits below count
		person, err := getMember(ctx, tx, tenantID, in.PersonID, true)
		if err != nil && err != ErrNotFound {
			return err
		}
		if a, err := approvalByRequest(ctx, tx, tenantID, app.ID, in.ID, false); err == nil {
			return again(a)
		} else if err != ErrNotFound {
			return err
		}
		if !slices.ContainsFunc(app.Manifest.Permissions, func(p PermissionDef) bool { return p.Name == in.Permission }) {
			return invalid("permission must be one of %s's permissions", app.Name)
		}
		if ok, err := personMayApprove(ctx, tx, app, tenantID, in.PersonID, in.Permission); err != nil {
			return err
		} else if !ok {
			return invalid("person_id must be a person who is an active member of this organisation and holds %s in %s",
				in.Permission, app.Name)
		}
		if ok, err := agentMayUse(ctx, tx, app, tenantID, in.AgentID, in.Permission); err != nil {
			return err
		} else if !ok {
			return invalid("agent_id must be an active agent of this organisation that holds %s in %s", in.Permission,
				app.Name)
		}
		var waiting int
		var lately bool
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state = 'pending' AND expires_at > now()),
			coalesce(bool_or(mailed_at > now() - $3 * interval '1 second'), false)
			FROM approval WHERE tenant_id = $1 AND person_id = $2`, tenantID, in.PersonID,
			int64(approvalMailEvery.Seconds())).Scan(&waiting, &lately); err != nil {
			return err
		}
		if waiting >= maxPendingApprovals {
			name := "this person"
			if person.DisplayName != nil && *person.DisplayName != "" {
				name = *person.DisplayName
			}
			return &ApprovalError{Type: "approval-limit", Msg: fmt.Sprintf("%s has %d requests waiting", name, waiting)}
		}
		send := compose != nil && !mailed && !lately && person.Email != nil && *person.Email != ""
		tag, err := tx.Exec(ctx, `INSERT INTO approval (id, tenant_id, app_id, request_id, agent_id, person_id, permission,
			summary, state, expires_at, mailed_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'pending',
			now() + $9 * interval '1 second', CASE WHEN $10 THEN now() END)
			ON CONFLICT (tenant_id, app_id, request_id) DO NOTHING`, ids.New(), tenantID, app.ID, in.ID, in.AgentID,
			in.PersonID, in.Permission, in.Summary, int64(ttl.Seconds()), send)
		if err != nil {
			return mapErr(err)
		}
		a, err := approvalByRequest(ctx, tx, tenantID, app.ID, in.ID, false)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 { // the same id for another person, at the same moment
			return again(a)
		}
		out, created = a, true
		if !send {
			return nil
		}
		mail := compose(a)
		mail.To = *person.Email
		return enqueueEmail(ctx, tx, tenantID, mail)
	})
	if err != nil {
		return Approval{}, false, err
	}
	return out, created, nil
}

func (s *Store) mailedAboutApproval(ctx context.Context, personID uuid.UUID) (bool, error) {
	var lately bool
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM approval WHERE person_id = $1
			AND mailed_at > now() - $2 * interval '1 second')`, personID, int64(approvalMailEvery.Seconds())).Scan(&lately)
	})
	return lately, err
}

// AppApproval is an approval of the app, by the app's id for it.
func (s *Store) AppApproval(ctx context.Context, app App, tenantID uuid.UUID, requestID string) (Approval, error) {
	var out Approval
	err := s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		if err := appMayAsk(ctx, tx, tenantID, app.ID); err != nil {
			return err
		}
		var err error
		out, err = approvalByRequest(ctx, tx, tenantID, app.ID, requestID, false)
		return err
	})
	return out, err
}

// UseApproval lets the app go on, once. What the approval rests on must still hold: the person's and the agent's
// membership and permission, so that switching an agent off stops what was approved for it.
func (s *Store) UseApproval(ctx context.Context, app App, tenantID uuid.UUID, requestID string) (Approval, error) {
	var out Approval
	err := s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		if err := appMayAsk(ctx, tx, tenantID, app.ID); err != nil {
			return err
		}
		a, err := approvalByRequest(ctx, tx, tenantID, app.ID, requestID, true)
		if err != nil {
			return err
		}
		refuse := func(msg string) error {
			return &ApprovalError{Type: "approval-not-usable", Msg: msg, State: a.State}
		}
		switch a.State {
		case "approved":
		case "pending":
			return refuse("nobody has answered this request yet")
		case "used":
			return refuse("this approval was used already")
		default:
			return refuse("this request was " + a.State)
		}
		if ok, err := personMayApprove(ctx, tx, app, tenantID, a.PersonID, a.Permission); err != nil {
			return err
		} else if !ok {
			return refuse("the person who approved this no longer holds " + a.Permission)
		}
		if ok, err := agentMayUse(ctx, tx, app, tenantID, a.AgentID, a.Permission); err != nil {
			return err
		} else if !ok {
			return refuse("the agent is not active or no longer holds " + a.Permission)
		}
		tag, err := tx.Exec(ctx, `UPDATE approval SET state = 'used', used_at = now() WHERE id = $1 AND tenant_id = $2
			AND state = 'approved' AND expires_at > now()`, a.ID, tenantID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return refuse("this approval cannot be used")
		}
		out, err = approvalByRequest(ctx, tx, tenantID, app.ID, requestID, false)
		return err
	})
	return out, err
}

// MyApprovals lists what waits for a person's answer, the first to run out first, and unless pendingOnly what they
// answered or let run out in the last days, newest first. Organisations they have left are left out.
func (s *Store) MyApprovals(ctx context.Context, personID uuid.UUID, pendingOnly bool) ([]Approval, error) {
	var out []Approval
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		read := func(rest string, args ...any) error {
			rows, err := tx.Query(ctx, `SELECT `+approvalCols+approvalFrom+` JOIN membership m ON m.tenant_id = p.tenant_id
				AND m.user_id = p.person_id AND m.status = 'active' WHERE p.person_id = $1 `+rest, append([]any{personID}, args...)...)
			if err != nil {
				return err
			}
			some, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Approval, error) { return scanApproval(r) })
			out = append(out, some...)
			return err
		}
		if err := read(`AND p.state = 'pending' AND p.expires_at > now() AND t.status = 'active'
			ORDER BY p.expires_at, p.id`); err != nil || pendingOnly {
			return err
		}
		// a request lives a day at most, so what was answered since was asked for at most a day earlier
		return read(`AND NOT (p.state = 'pending' AND p.expires_at > now())
			AND p.created_at > now() - ($2 + 86400) * interval '1 second'
			AND coalesce(p.decided_at, p.expires_at) > now() - $2 * interval '1 second'
			ORDER BY coalesce(p.decided_at, p.expires_at) DESC, p.id DESC LIMIT $3`,
			int64(approvalAnswered.Seconds()), maxAnswered)
	})
	return nonNilSlice(out), err
}

// ApprovalTenant is the organisation of a request made to this person; ErrNotFound for anybody else's.
func (s *Store) ApprovalTenant(ctx context.Context, personID, approvalID uuid.UUID) (uuid.UUID, error) {
	var tid uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT tenant_id FROM approval WHERE id = $1 AND person_id = $2`, approvalID,
			personID).Scan(&tid))
	})
	return tid, err
}

// DecideApproval records the answer of the person a request names: its state, the oversight record in the
// organisation's audit log, and the event for the app. Refusing needs no permission; approving needs what is approved.
func (s *Store) DecideApproval(ctx context.Context, sc Scope, tenantID, personID, approvalID uuid.UUID, approve bool) (Approval, error) {
	var out Approval
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		a, err := scanApproval(tx.QueryRow(ctx, `SELECT `+approvalCols+approvalFrom+` WHERE p.id = $1 AND p.tenant_id = $2
			AND p.person_id = $3 FOR UPDATE OF p`, approvalID, tenantID, personID))
		if err != nil {
			return err
		}
		if a.State != "pending" {
			msg := "this request was answered already"
			if a.State == "expired" && a.DecidedAt == nil {
				msg = "this request ran out"
			}
			return &ApprovalError{Type: "approval-not-pending", Msg: msg, State: a.State}
		}
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1`, a.App))
		if err != nil {
			return err
		}
		state, kind := "refused", "rejection"
		if approve {
			state, kind = "approved", "approval"
			if err := tenantUsesApp(ctx, tx, tenantID, app.ID); err == ErrNotFound || (err == nil && app.Status != "active") {
				return &ApprovalError{Type: "approval-not-yours-to-give", State: a.State,
					Msg: a.TenantName + " no longer uses " + a.AppName + "."}
			} else if err != nil {
				return err
			}
			if ok, err := personMayApprove(ctx, tx, app, tenantID, personID, a.Permission); err != nil {
				return err
			} else if !ok {
				return &ApprovalError{Type: "approval-not-yours-to-give", State: a.State,
					Msg: "You no longer hold " + a.Permission + " in " + a.AppName + "."}
			}
			if ok, err := agentMayUse(ctx, tx, app, tenantID, a.AgentID, a.Permission); err != nil {
				return err
			} else if !ok {
				return &ApprovalError{Type: "approval-not-yours-to-give", State: a.State,
					Msg: "The agent is switched off or no longer holds " + a.Permission + " in " + a.AppName + "."}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE approval SET state = $3, decided_at = now() WHERE id = $1 AND tenant_id = $2`,
			a.ID, tenantID, state); err != nil {
			return err
		}
		if out, err = approvalByRequest(ctx, tx, tenantID, app.ID, a.RequestID, false); err != nil {
			return err
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := queueEvent(ctx, tx, v, tenantID, "approval.decided",
			"tenants/"+tenantID.String()+"/approvals/"+a.ID.String(), map[string]any{"id": a.ID, "request_id": a.RequestID,
				"state": state, "tenant_id": tenantID, "app_id": app.ID, "person_id": personID, "agent_id": a.AgentID,
				"decided_at": out.DecidedAt}); err != nil {
			return err
		}
		// an id nobody could have sent before: an app chooses the ids of its own records, and one that is taken is
		// not recorded again
		recorded, err := recordOversight(ctx, tx, app, tenantID, a.AgentName, true, OversightEvent{ID: uuid.NewString(),
			Kind: kind, AgentID: a.AgentID, PersonID: personID, Action: a.Summary, Time: *out.DecidedAt,
			Details: map[string]any{"permission": a.Permission, "approval_id": a.ID, "request_id": a.RequestID}})
		if err == nil && !recorded {
			err = fmt.Errorf("the answer to approval %s was not recorded", a.ID)
		}
		return err
	})
	if err != nil {
		return Approval{}, err
	}
	return out, nil
}

// PruneApprovals writes the state of what ran out and deletes requests older than ApprovalRetention.
func (s *Store) PruneApprovals(ctx context.Context) (deleted int64, err error) {
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE approval SET state = 'expired' WHERE state IN ('pending','approved')
			AND expires_at <= now()`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM approval WHERE created_at < now() - $1 * interval '1 second'`,
			int64(ApprovalRetention.Seconds()))
		deleted = tag.RowsAffected()
		return err
	})
	return deleted, err
}

// exportUserApprovals is what apps asked the person, for their own export.
func exportUserApprovals(ctx context.Context, tx pgx.Tx, personID uuid.UUID) ([]Approval, error) {
	rows, err := tx.Query(ctx, `SELECT `+approvalCols+approvalFrom+` WHERE p.person_id = $1 ORDER BY p.created_at, p.id`, personID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Approval, error) { return scanApproval(r) })
}

// eraseUserApprovals deletes what apps asked a person who is erased. Their answers stay in the audit log, by id.
func eraseUserApprovals(ctx context.Context, tx pgx.Tx, personID uuid.UUID) error {
	_, err := tx.Exec(ctx, `DELETE FROM approval WHERE person_id = $1`, personID)
	return err
}
