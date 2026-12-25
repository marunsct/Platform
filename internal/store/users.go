// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const userCols = `id, email, email_verified, display_name, locale, kind, status, version, updated_at`

func scanUser(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Email, &u.EmailVerified, &u.DisplayName, &u.Locale, &u.Kind, &u.Status, &u.Version,
		&u.UpdatedAt)
	return u, mapErr(err)
}

// UserProfile is what a verified token says about its subject.
type UserProfile struct {
	ID            uuid.UUID
	Email         string
	EmailVerified bool
	DisplayName   string
	Locale        string
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// EmailTakenError refuses to record a sign-in account whose email address another account holds, usually one that was
// deleted in the identity provider and made again under a new id. It is an ErrConflict.
type EmailTakenError struct {
	Holder uuid.UUID // the account that holds the address
}

func (e *EmailTakenError) Error() string {
	return "conflict: the email address belongs to another account"
}

// Is makes errors.Is(err, ErrConflict) true.
func (e *EmailTakenError) Is(target error) bool { return target == ErrConflict }

// UpsertUser records the token's subject on first sight and refreshes the profile when it changed. The version
// moves, and user.updated is emitted, only on a real change, so calling this on every request is cheap.
func (s *Store) UpsertUser(ctx context.Context, p UserProfile) (User, error) {
	out, err := s.upsertUser(ctx, p)
	if errors.Is(err, ErrConflict) {
		// A new subject's first requests arrive together: all find no account, and the ones that lose the race to
		// insert it hit a unique index once the winner commits. A second look finds it. A lasting conflict (the
		// address is another account's) fails again.
		out, err = s.upsertUser(ctx, p)
	}
	if errors.Is(err, ErrConflict) && p.Email != "" {
		if holder, herr := s.emailHolder(ctx, p.Email, p.ID); herr == nil {
			return out, &EmailTakenError{Holder: holder}
		}
	}
	return out, err
}

// emailHolder finds the account other than except that has exactly this address, proven or not.
func (s *Store) emailHolder(ctx context.Context, email string, except uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.tx(ctx, Scope{}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT id FROM app_user WHERE email = $1 AND id <> $2`, email, except).Scan(&id))
	})
	return id, err
}

func (s *Store) upsertUser(ctx context.Context, p UserProfile) (User, error) {
	var out User
	err := s.tx(ctx, Scope{UserID: p.ID}, func(tx pgx.Tx) error {
		// Nearly every call changes nothing, so the row is read without a lock; only a profile that differs locks it,
		// and is compared again with what the row says then.
		const read = `SELECT ` + userCols + ` FROM app_user WHERE id = $1`
		cur, err := scanUser(tx.QueryRow(ctx, read, p.ID))
		if err == nil && !profileCurrent(cur, p) {
			cur, err = scanUser(tx.QueryRow(ctx, read+` FOR UPDATE`, p.ID))
		}
		switch {
		case err == ErrNotFound:
			out, err = insertUser(ctx, tx, p)
			return err
		case err != nil:
			return err
		}
		if profileCurrent(cur, p) {
			out = cur
			return nil
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err = scanUser(tx.QueryRow(ctx, `UPDATE app_user SET email = $2, email_verified = $3, display_name = $4,
			locale = $5, version = $6, updated_at = now() WHERE id = $1 RETURNING `+userCols,
			p.ID, nullable(p.Email), p.EmailVerified, nullable(p.DisplayName), nullable(p.Locale), v))
		if err != nil {
			return err
		}
		return emit(ctx, tx, v, uuid.Nil, "user.updated", "users/"+p.ID.String(), out)
	})
	return out, err
}

// profileCurrent says whether the record needs no change for a token with profile p: it says the same, or it is not
// a token's to change. A deleted account is never brought back by an old token; agents' profiles are managed in
// Matura (their Keycloak service-account users have no name or email).
func profileCurrent(cur User, p UserProfile) bool {
	return cur.Status == "deleted" || cur.Kind != "human" ||
		eq(cur.Email, p.Email) && cur.EmailVerified == p.EmailVerified && eq(cur.DisplayName, p.DisplayName) &&
			eq(cur.Locale, p.Locale)
}

// signedInUser reads, without a lock and in tx, the account a token is being issued to. ready is true when there is
// nothing to write before the token is made: the account is recorded, its profile is current, and no invitation with
// a temporary password waits for this sign-in. tx must be in operator scope, which sees every tenant's invitations.
func signedInUser(ctx context.Context, tx pgx.Tx, p UserProfile) (u User, ready bool, err error) {
	var invited bool
	u, err = scanUser(rowAnd{tx.QueryRow(ctx, `SELECT `+userCols+`, EXISTS (SELECT 1 FROM invitation i
		WHERE i.account_id = app_user.id AND i.state = 'pending' AND i.delivery = 'temp_password')
		FROM app_user WHERE id = $1`, p.ID), []any{&invited}})
	if err == ErrNotFound {
		return u, false, nil
	}
	return u, err == nil && profileCurrent(u, p) && !(invited && u.Status == "active"), err
}

// rowAnd is a row with more columns after those its reader scans.
type rowAnd struct {
	row  pgx.Row
	more []any
}

func (r rowAnd) Scan(dest ...any) error { return r.row.Scan(append(dest, r.more...)...) }

// insertUser records an account Matura has not seen yet, in tx.
func insertUser(ctx context.Context, tx pgx.Tx, p UserProfile) (User, error) {
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return User{}, err
	}
	out, err := scanUser(tx.QueryRow(ctx, `INSERT INTO app_user
		(id, email, email_verified, display_name, locale, status, version)
		VALUES ($1, $2, $3, $4, $5, 'active', $6) RETURNING `+userCols,
		p.ID, nullable(p.Email), p.EmailVerified, nullable(p.DisplayName), nullable(p.Locale), v))
	if err != nil {
		return out, err
	}
	return out, emit(ctx, tx, v, uuid.Nil, "user.created", "users/"+p.ID.String(), out)
}

func eq(p *string, s string) bool {
	if p == nil {
		return s == ""
	}
	return *p == s
}

func (s *Store) GetUser(ctx context.Context, id uuid.UUID) (User, error) {
	var out User
	err := s.tx(ctx, Scope{UserID: id}, func(tx pgx.Tx) error {
		var err error
		out, err = scanUser(tx.QueryRow(ctx, `SELECT `+userCols+` FROM app_user WHERE id = $1`, id))
		return err
	})
	return out, err
}

// UserActive reports whether the user (or agent) exists and is active.
func (s *Store) UserActive(ctx context.Context, id uuid.UUID) (bool, error) {
	u, err := s.GetUser(ctx, id)
	if err == ErrNotFound {
		return false, nil
	}
	return err == nil && u.Status == "active", err
}

// FindUserByEmail finds the account that proved it holds the address: an unverified one is not identified by it.
func (s *Store) FindUserByEmail(ctx context.Context, email string) (User, error) {
	var out User
	err := s.tx(ctx, Scope{}, func(tx pgx.Tx) error {
		var err error
		out, err = scanUser(tx.QueryRow(ctx, `SELECT `+userCols+` FROM app_user WHERE lower(email) = lower($1) AND email_verified`, email))
		return err
	})
	return out, err
}

// --- profile and operator user management -----------------------------------------------------------------------

// MyTenant is a tenant the user belongs to, with their role in it.
type MyTenant struct {
	Tenant
	TenantRole string `json:"tenant_role"`
}

// UserTenant is an organisation an operator is told a user belongs to: the tenant record's own fields, nothing of
// what the user is in it.
type UserTenant struct {
	ID     uuid.UUID `json:"id"`
	Slug   string    `json:"slug"`
	Name   string    `json:"name"`
	Status string    `json:"status"`
}

// TenantsOfUser lists, for operators, the organisations a user is a member of (also deactivated there), by slug,
// without those already purged.
func (s *Store) TenantsOfUser(ctx context.Context, sc Scope, userID uuid.UUID) ([]UserTenant, error) {
	var out []UserTenant
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT t.id, t.slug, t.name, t.status FROM membership m
			JOIN tenant t ON t.id = m.tenant_id
			WHERE m.user_id = $1 AND m.status <> 'removed' AND t.status <> 'deleted' ORDER BY t.slug`, userID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[UserTenant])
		return err
	})
	return out, err
}

// ListUsers finds users across tenants (operators). q matches a part of the email or name; after pages by id.
func (s *Store) ListUsers(ctx context.Context, sc Scope, q string, after uuid.UUID, limit int) ([]User, error) {
	var out []User
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+userCols+` FROM app_user
			WHERE ($1 = '' OR email ILIKE $4 OR display_name ILIKE $4) AND id > $2
			ORDER BY id LIMIT $3`, q, after, rowLimit(limit), likePattern(q))
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (User, error) { return scanUser(r) })
		return err
	})
	return out, err
}

// SetUserStatus deactivates or reactivates an account everywhere (operators). Deactivated users are refused by
// maturad at once and lose sign-in when Keycloak syncs (TS5).
func (s *Store) SetUserStatus(ctx context.Context, sc Scope, id uuid.UUID, status string) (User, error) {
	if status != "active" && status != "deactivated" {
		return User{}, invalid("status can be active or deactivated; use DELETE to delete a user")
	}
	var out User
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		cur, err := scanUser(tx.QueryRow(ctx, `SELECT `+userCols+` FROM app_user WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if cur.Status == "deleted" {
			return ErrNotFound
		}
		if cur.Status == status {
			out = cur
			return nil
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err = scanUser(tx.QueryRow(ctx, `UPDATE app_user SET status = $2, version = $3, updated_at = now()
			WHERE id = $1 RETURNING `+userCols, id, status, v))
		if err != nil {
			return err
		}
		typ := "user.updated"
		if status == "deactivated" {
			typ = "user.deactivated"
		}
		return emit(ctx, tx, v, uuid.Nil, typ, "users/"+id.String(), out)
	})
	return out, err
}

// LastOwnerError refuses to erase a user who is the only active owner of tenants: each needs another owner, or
// to be deleted, first (UM-4).
type LastOwnerError struct{ Tenants []uuid.UUID }

func (e *LastOwnerError) Error() string {
	return fmt.Sprintf("the user is the only owner of %d tenant(s); make someone else owner of each, or delete it, first",
		len(e.Tenants))
}

// DeleteUser erases a person (operators, or the user themselves; GDPR Art. 17): memberships end and grants are
// revoked (contract events, so apps delete or anonymise the user), their sign-in account is queued for deletion in
// the identity provider (directorydeletion.go), pending invitations to their address are
// revoked, invitations to their address carry the pseudonym instead and mail queued or sent to it is deleted, their email and name are pseudonymised in the audit log as it is read (audit_redaction), and the row
// stays with email and name cleared so apps' foreign keys remain valid (contract §3). Apps whose data map marks person
// columns get an erase run per binding of each organisation the person belonged to (dataerase.go). What organisations' directories
// provisioned about them (SCIM records and group memberships) is deleted, its userName, externalId, addresses and
// names pseudonymised in the audit log like the email; known are values of such records the database no longer
// holds (a record SCIM deleted just before), to be pseudonymised the same way. Nothing changes when the user is the
// only owner of a tenant. sc must be operator scope: the erasure spans tenants.
func (s *Store) DeleteUser(ctx context.Context, sc Scope, id uuid.UUID, known ...string) error {
	return s.tx(ctx, sc, func(tx pgx.Tx) error {
		cur, err := scanUser(tx.QueryRow(ctx, `SELECT `+userCols+` FROM app_user WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if cur.Status == "deleted" {
			return ErrNotFound
		}
		rows, err := tx.Query(ctx, `SELECT tenant_id FROM membership WHERE user_id = $1 AND status <> 'removed'
			ORDER BY tenant_id`, id)
		if err != nil {
			return err
		}
		tenants, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		members := make([]Membership, len(tenants))
		var sole []uuid.UUID
		for i, tid := range tenants {
			if err := lockTenant(ctx, tx, tid); err != nil {
				return err
			}
			if members[i], err = getMember(ctx, tx, tid, id, true); err != nil {
				return err
			}
			if err := checkNotLastOwner(ctx, tx, tid, members[i]); errors.Is(err, errLastOwner) {
				sole = append(sole, tid)
			} else if err != nil {
				return err
			}
		}
		if len(sole) > 0 {
			return &LastOwnerError{Tenants: sole}
		}
		// before any audit chain, as whoever answers one takes them
		if err := eraseUserApprovals(ctx, tx, id); err != nil {
			return err
		}
		if cur.Email != nil && *cur.Email != "" {
			// their open invitations before any audit chain, as whoever revokes one takes them
			if _, err := tx.Exec(ctx, `SELECT 1 FROM invitation WHERE email_lower = lower($1) AND state = 'pending'
				ORDER BY id FOR UPDATE`, *cur.Email); err != nil {
				return err
			}
		}
		for i, tid := range tenants {
			if err := revokeGrantsOf(ctx, tx, tid, id); err != nil {
				return err
			}
			v, err := nextVersion(ctx, tx)
			if err != nil {
				return err
			}
			m := members[i]
			if m.UpdatedAt, err = markRemoved(ctx, tx, tid, id, v); err != nil {
				return err
			}
			m.Status, m.Version, m.Email, m.DisplayName = "removed", v, nil, nil
			if err := emit(ctx, tx, v, tid, "membership.removed", memberSubject(tid, id), m); err != nil {
				return err
			}
		}
		if cur.Email != nil && *cur.Email != "" {
			if err := revokeInvitationsTo(ctx, tx, *cur.Email); err != nil {
				return err
			}
			// invitation rows are not hashed, so the address itself is replaced
			if _, err := tx.Exec(ctx, `UPDATE invitation SET email = $2, deliver_to = NULL WHERE email_lower = lower($1)`,
				*cur.Email, Pseudonym(id)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM email_outbox WHERE to_lower = lower($1)`, *cur.Email); err != nil {
				return err
			}
		}
		directory, err := eraseDirectoryRecords(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := recordErasure(ctx, tx, cur, append(directory, known...)); err != nil {
			return err
		}
		if err := eraseUserAssistant(ctx, tx, id); err != nil { // their conversations with the assistant
			return err
		}
		if err := eraseUserIdentities(ctx, tx, id); err != nil { // the Google and GitHub accounts linked to theirs
			return err
		}
		if err := eraseLaunchChoices(ctx, tx, id); err != nil { // the organisations they last launched apps in
			return err
		}
		// what apps hold about them, by each app's data map (ADR 0012 §23): queued with the erasure, never without it
		if err := queueErasures(ctx, tx, id); err != nil {
			return err
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err := scanUser(tx.QueryRow(ctx, `UPDATE app_user SET email = NULL, display_name = NULL, avatar_url = NULL,
			locale = NULL, status = 'deleted', version = $2, updated_at = now() WHERE id = $1 RETURNING `+userCols, id, v))
		if err != nil {
			return err
		}
		// with the erasure, so that the sign-in account is deleted even if the caller or the identity provider fails now
		if err := queueDirectoryDeletion(ctx, tx, id); err != nil {
			return err
		}
		return emit(ctx, tx, v, uuid.Nil, "user.deleted", "users/"+id.String(), out)
	})
}

func revokeInvitationsTo(ctx context.Context, tx pgx.Tx, email string) error {
	rows, err := tx.Query(ctx, `SELECT `+invitationCols+` FROM invitation
		WHERE email_lower = lower($1) AND state = 'pending' FOR UPDATE`, email)
	if err != nil {
		return err
	}
	pending, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invitation, error) { return scanInvitation(r) })
	if err != nil {
		return err
	}
	for _, inv := range pending {
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE invitation SET state = 'revoked', version = $3 WHERE tenant_id = $1 AND id = $2`,
			inv.TenantID, inv.ID, v); err != nil {
			return err
		}
		inv.State, inv.Version = "revoked", v
		if err := auditInvitation(ctx, tx, "invitation.revoked", inv); err != nil {
			return err
		}
	}
	return nil
}
