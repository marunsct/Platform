// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/secrets"
)

// The passwords of platform-managed database roles change in place on a schedule (technical specification §7.4). The
// next password is stored first (pending), then the server is told it while the placements are locked, and then it
// becomes the current one; a credentials call waits for that, so it never hands out a password already replaced.
// A schema, database or tenant mode binding's login is its own; shared mode's two roles are common to the app's shared tenants on a
// server, whose placements therefore change together.

// SetPasswordRotation sets how often the passwords of platform-managed roles change; zero, the default, never.
func (s *Store) SetPasswordRotation(period time.Duration) { s.passwordRotation = period }

// passwordNotice is the least time ahead that expires_at is: a change that is due happens within the provisioner's
// next round.
const passwordNotice = time.Minute

// credentialsExpiry is when the password handed out is next replaced, as expires_at says it. Without rotation it is
// simply when to ask again.
func (s *Store) credentialsExpiry(now, changed time.Time, pending bool) time.Time {
	if s.passwordRotation <= 0 {
		return now.Add(time.Hour)
	}
	next := changed.Add(s.passwordRotation)
	if soon := now.Add(passwordNotice); pending || next.Before(soon) {
		return soon
	}
	return next
}

// PasswordJob is a role, or shared mode's pair of roles on a server, whose password needs work.
type PasswordJob struct {
	PlacementID uuid.UUID // a binding with a login of its own; zero for shared mode's group
	TenantID    uuid.UUID // that binding's organisation; zero likewise
	AppID       uuid.UUID
	DBServerID  uuid.UUID
	Shared      bool
	Kind        string // the engine
	Service     string // shared mode's group
	Due         bool   // the rotation period has passed
	Pending     bool   // a change was started and not finished
	Attempts    int
}

// members selects a job's bindings ($1: binding id, or zero; $2: app; $3: server; $4: service).
const members = `(($1::uuid <> '00000000-0000-0000-0000-000000000000' AND p.id = $1)
	OR ($1::uuid = '00000000-0000-0000-0000-000000000000' AND p.app_id = $2 AND p.instance_id = $3
		AND p.service = $4 AND p.mode = 'shared' AND p.manager = 'platform' AND p.state <> 'deleted' AND p.role_name IS NOT NULL))`

// NextPasswordJob returns the next password change due, to be finished or to be copied to a placement that lacks it,
// among the engines named (none: all), or ErrNotFound. A suspended tenant's own role waits until it returns, and a tenant being deleted keeps the password
// its app holds: it can ask for no other.
func (s *Store) NextPasswordJob(ctx context.Context, kinds ...string) (PasswordJob, error) {
	return s.NextPasswordJobElsewhere(ctx, nil, kinds...)
}

// NextPasswordJobElsewhere is NextPasswordJob leaving out the instances named, which cannot be reached just now.
func (s *Store) NextPasswordJobElsewhere(ctx context.Context, not []uuid.UUID, kinds ...string) (PasswordJob, error) {
	if not == nil {
		not = []uuid.UUID{} // "<> ALL (NULL)" would select nothing
	}
	var j PasswordJob
	period := fmt.Sprintf("%d seconds", int64(s.passwordRotation.Seconds()))
	rotating := s.passwordRotation > 0
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, nextOwnPassword(rotating), kinds, rotating, period, not).
			Scan(&j.PlacementID, &j.AppID, &j.DBServerID, &j.Due, &j.Pending, &j.Attempts, &j.Kind, &j.Service, &j.TenantID)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		j = PasswordJob{Shared: true}
		return mapErr(tx.QueryRow(ctx, nextSharedPasswords(rotating), kinds, rotating, period, not).
			Scan(&j.AppID, &j.DBServerID, &j.Due, &j.Pending, &j.Attempts, &j.Kind, &j.Service))
	})
	return j, err
}

// The queries for the next password job run on every turn of the provisioner, so each of their parts is found through
// a partial index (migration 0058) and none reads every binding. Both take $1 the engines (null: any), $2 whether
// passwords rotate, $3 the rotation period and $4 the instances to leave out.

// nextOwnPassword selects the next binding with a login of its own whose change is to be finished, or is due.
func nextOwnPassword(rotating bool) string {
	branch := func(condition string) string {
		return `(SELECT p.id, p.app_id, p.instance_id,
				$2::boolean AND p.password_changed_at <= now() - $3::interval AS due,
				p.pending_role_secret IS NOT NULL AS pending, p.rotation_attempts, p.kind, p.service, p.rotation_attempt_at,
				p.tenant_id
			FROM binding p JOIN tenant t ON t.id = p.tenant_id
			WHERE ` + ofKinds + ` AND p.manager = 'platform' AND p.mode IN ('schema', 'database', 'tenant')
			  AND p.role_name IS NOT NULL AND p.instance_id IS NOT NULL
			  AND p.state IN ('provisioned', 'migrating', 'ready')
			  AND p.rotation_attempt_at <= now() AND p.instance_id <> ALL ($4) AND ` + condition + `
			ORDER BY p.rotation_attempt_at, p.id LIMIT 1)`
	}
	parts := branch(`p.pending_role_secret IS NOT NULL`)
	if rotating { // without rotation nothing falls due, and the second part would only be work
		parts += ` UNION ALL ` + branch(`p.password_changed_at <= now() - $3::interval
			  AND NOT p.login_disabled AND NOT p.access_pending AND NOT `+loginDisabled)
	}
	return `SELECT id, app_id, instance_id, due, pending, rotation_attempts, kind, service, tenant_id FROM (` + parts + `) c
		ORDER BY rotation_attempt_at, id LIMIT 1`
}

// nextSharedPasswords selects the next of shared mode's groups (an app's bindings of one service on one instance, which
// hold one pair of passwords) that has a change to finish, a binding without the password, or a change due. Only the
// groups that one of their bindings puts forward are read.
func nextSharedPasswords(rotating bool) string {
	const shared = `p.manager = 'platform' AND p.mode = 'shared' AND p.role_name IS NOT NULL
		AND p.instance_id IS NOT NULL AND p.state <> 'deleted'`
	branch := func(condition string) string {
		return `SELECT p.app_id, p.instance_id, p.service FROM binding p
			WHERE ` + ofKinds + ` AND ` + shared + ` AND p.instance_id <> ALL ($4) AND ` + condition
	}
	candidates := branch(`p.pending_role_secret IS NOT NULL`) + ` UNION ` + branch(`p.role_secret IS NULL`)
	if rotating {
		candidates += ` UNION ` + branch(`p.password_changed_at <= now() - $3::interval`)
	}
	return `WITH candidate AS MATERIALIZED (` + candidates + `)
		SELECT p.app_id, p.instance_id,
			$2::boolean AND min(p.password_changed_at) <= now() - $3::interval,
			bool_or(p.pending_role_secret IS NOT NULL), max(p.rotation_attempts), min(p.kind), p.service
		FROM candidate c JOIN binding p ON p.app_id = c.app_id AND p.instance_id = c.instance_id
			AND p.service = c.service
		WHERE ` + ofKinds + ` AND ` + shared + `
		GROUP BY p.app_id, p.instance_id, p.service
		HAVING max(p.rotation_attempt_at) <= now()
		ORDER BY max(p.rotation_attempt_at), p.app_id, p.service LIMIT 1`
}

type passwordHolder struct {
	id, tenant            uuid.UUID
	app, service          string
	role                  string
	owner                 *string
	secret, ownerSecret   []byte
	pending, ownerPending []byte
}

func passwordHolders(ctx context.Context, tx pgx.Tx, j PasswordJob, lock string) ([]passwordHolder, error) {
	rows, err := tx.Query(ctx, `SELECT p.id, p.tenant_id, a.slug, p.role_name, p.owner_role_name, p.role_secret,
			p.owner_role_secret, p.pending_role_secret, p.pending_owner_secret, p.service
		FROM binding p JOIN app a ON a.id = p.app_id WHERE `+members+` ORDER BY p.id `+lock,
		j.PlacementID, j.AppID, j.DBServerID, j.Service)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (passwordHolder, error) {
		var h passwordHolder
		return h, r.Scan(&h.id, &h.tenant, &h.app, &h.role, &h.owner, &h.secret, &h.ownerSecret, &h.pending,
			&h.ownerPending, &h.service)
	})
}

type sealedPair struct{ role, owner []byte }

// sealFor seals a password pair for each placement, under its tenant's key. A tenant whose key is unavailable is left
// out; it is an error when that leaves nobody.
func (s *Store) sealFor(km secrets.KeyManager, holders []passwordHolder, runtime, owner string) (map[uuid.UUID]sealedPair, error) {
	out := map[uuid.UUID]sealedPair{}
	var failure error
	for _, h := range holders {
		tk := s.forTenant(km, h.tenant)
		var p sealedPair
		var err error
		if p.role, err = tk.Seal([]byte(runtime), placementAAD(h.id, "runtime")); err == nil && h.owner != nil {
			p.owner, err = tk.Seal([]byte(owner), placementAAD(h.id, "owner"))
		}
		if err != nil {
			failure = err
			continue
		}
		out[h.id] = p
	}
	if len(out) == 0 && failure != nil {
		return nil, fmt.Errorf("the new password cannot be sealed: %w", failure)
	}
	return out, nil
}

// openAny opens the pair that pick selects from the first placement whose copy opens.
func openAny(km secrets.KeyManager, holders []passwordHolder, pick func(passwordHolder) ([]byte, []byte)) (runtime,
	owner string, err error) {
	err = errors.New("no placement holds the password")
	for _, h := range holders {
		r, o := pick(h)
		if r == nil || (h.owner != nil && o == nil) {
			continue
		}
		var a, b []byte
		if a, err = km.Open(r, placementAAD(h.id, "runtime")); err != nil {
			continue
		}
		if h.owner != nil {
			if b, err = km.Open(o, placementAAD(h.id, "owner")); err != nil {
				continue
			}
		}
		return string(a), string(b), nil
	}
	return "", "", fmt.Errorf("the password cannot be opened: %w", err)
}

// PreparePasswords stores the next password of a job's roles, before the server hears of it. owner is used by shared
// mode only. A change already pending is kept.
func (s *Store) PreparePasswords(ctx context.Context, km secrets.KeyManager, j PasswordJob, runtime, owner string) error {
	var holders []passwordHolder
	if err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) (err error) {
		holders, err = passwordHolders(ctx, tx, j, "")
		return err
	}); err != nil {
		return err
	}
	// sealed outside the transaction: it may call a key service
	sealed, err := s.sealFor(km, holders, runtime, owner)
	if err != nil {
		return err
	}
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		locked, err := passwordHolders(ctx, tx, j, "FOR UPDATE OF p")
		if err != nil {
			return err
		}
		for _, h := range locked {
			if h.pending != nil {
				return nil
			}
		}
		for id, p := range sealed {
			if _, err := tx.Exec(ctx, `UPDATE binding SET pending_role_secret = $2, pending_owner_secret = $3
				WHERE id = $1 AND state <> 'deleted'`, id, p.role, p.owner); err != nil {
				return err
			}
		}
		return nil
	})
}

// ApplyPasswords has change tell the server the pending password and makes it the current one, with the job's
// placements locked throughout: a credentials call made meanwhile waits and gets the new one. When change fails, or
// this does not commit, the password stays pending and the job is applied again. A placement whose tenant's key is
// unavailable is left without a password until its key returns (RepairPasswords).
func (s *Store) ApplyPasswords(ctx context.Context, km secrets.KeyManager, j PasswordJob,
	change func(role, ownerRole, runtime, owner string) error) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		holders, err := passwordHolders(ctx, tx, j, "FOR UPDATE OF p")
		if err != nil || len(holders) == 0 {
			return err
		}
		runtime, owner, err := openAny(km, holders,
			func(h passwordHolder) ([]byte, []byte) { return h.pending, h.ownerPending })
		if err != nil {
			return err
		}
		var late []passwordHolder // joined since the password was prepared
		for _, h := range holders {
			if h.pending == nil {
				late = append(late, h)
			}
		}
		sealed := map[uuid.UUID]sealedPair{}
		if len(late) > 0 {
			if sealed, err = s.sealFor(km, late, runtime, owner); err != nil {
				sealed = map[uuid.UUID]sealedPair{} // the others have it
			}
		}
		ownerRole := ""
		if holders[0].owner != nil {
			ownerRole = *holders[0].owner
		}
		if err := change(holders[0].role, ownerRole, runtime, owner); err != nil {
			return err
		}
		for _, h := range holders {
			p := sealedPair{h.pending, h.ownerPending}
			if h.pending == nil {
				p = sealed[h.id]
			}
			if _, err := tx.Exec(ctx, `UPDATE binding SET role_secret = $2, owner_role_secret = $3,
					pending_role_secret = NULL, pending_owner_secret = NULL, password_changed_at = now(),
					rotation_attempts = 0, rotation_attempt_at = now(),
					-- a held deletion (W7) says why until its next turn; a password changed meanwhile does not end it
					error = CASE WHEN state = 'retiring' AND error LIKE 'data held%' THEN error END, updated_at = now()
				WHERE id = $1`, h.id, p.role, p.owner); err != nil {
				return err
			}
			if err := setTenant(ctx, tx, h.tenant); err != nil {
				return err
			}
			prefix, subject := auditNames(h.tenant, h.app, h.service)
			if err := audit(ctx, tx, h.tenant, prefix+".password.rotated", subject,
				map[string]any{"role": h.role}); err != nil {
				return err
			}
		}
		return nil
	})
}

// RepairPasswords gives shared-mode placements that lack the current password (their tenant's key was unavailable when
// it changed) a copy sealed under their own key.
func (s *Store) RepairPasswords(ctx context.Context, km secrets.KeyManager, j PasswordJob) error {
	var holders []passwordHolder
	if err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) (err error) {
		holders, err = passwordHolders(ctx, tx, j, "")
		return err
	}); err != nil {
		return err
	}
	var lacking []passwordHolder
	for _, h := range holders {
		if h.secret == nil {
			lacking = append(lacking, h)
		}
	}
	if len(lacking) == 0 {
		return nil
	}
	runtime, owner, err := openAny(km, holders,
		func(h passwordHolder) ([]byte, []byte) { return h.secret, h.ownerSecret })
	if err != nil {
		return err
	}
	sealed, err := s.sealFor(km, lacking, runtime, owner)
	if err != nil {
		return err
	}
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		locked, err := passwordHolders(ctx, tx, j, "FOR UPDATE OF p")
		if err != nil {
			return err
		}
		// a change since the copy was read makes it the wrong password
		for _, h := range locked {
			for _, was := range holders {
				if h.id == was.id && string(h.secret) != string(was.secret) {
					return nil
				}
			}
		}
		for id, p := range sealed {
			if _, err := tx.Exec(ctx, `UPDATE binding SET role_secret = $2, owner_role_secret = $3, error = NULL,
				rotation_attempts = 0 WHERE id = $1 AND state <> 'deleted'`, id, p.role, p.owner); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && len(sealed) < len(lacking) {
		return errors.New("a tenant's key is still unavailable: its placement has no password")
	}
	return err
}

// PasswordFailed records a failed password job and when to try it again: 5 seconds doubling to 5 minutes, soon at
// first because the server may already have the new password.
func (s *Store) PasswordFailed(ctx context.Context, j PasswordJob, cause error) error {
	wait := min(5*time.Second<<min(j.Attempts, 6), 5*time.Minute)
	msg := storable(cause.Error(), 500)
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE binding p SET error = $5, rotation_attempts = rotation_attempts + 1,
			rotation_attempt_at = now() + $6::interval WHERE `+members, j.PlacementID, j.AppID, j.DBServerID, j.Service, msg,
			fmt.Sprintf("%d seconds", int(wait.Seconds())))
		return err
	})
}
