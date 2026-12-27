// SPDX-License-Identifier: Apache-2.0

// Package store is maturad's access to the control-plane database.
//
// Every call runs in a transaction whose first statement sets matura.tenant_id, matura.user_id and matura.scope
// with set_config(..., true), so the row-level security policies in migrations/0001_core.sql decide what the
// query can see. The same statement sets statement_timeout and lock_timeout, for that transaction alone
// (SetDatabaseLimits). This is safe behind PgBouncer in transaction mode (doc 17 §2.8).
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
	ErrVersion  = errors.New("version mismatch")
)

// InvalidError is a request the caller can fix; Msg is safe to show.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

func invalid(format string, a ...any) error { return &InvalidError{Msg: fmt.Sprintf(format, a...)} }

// Scope is who a transaction acts for. A zero TenantID sets no tenant, so tenant-owned tables return nothing
// unless the user is a member (tenant table only) or Operator is set.
type Scope struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	Operator bool
}

func (s Scope) InTenant(id uuid.UUID) Scope { s.TenantID = id; return s }

type Store struct {
	pool        *pgxpool.Pool
	lockPool    *pgxpool.Pool // where leaders hold their locks; nil: pool
	leaderCheck time.Duration // how often a leader checks its lock connection; 0: leaderCheck
	tenantKeys  *TenantKeys   // per-tenant keys (TS17); nil until EnableTenantKeys
	// how often the passwords of platform-managed database roles change (SetPasswordRotation); 0: never
	passwordRotation time.Duration
	// maxTokenLifetime is the longest access token accepted (SetMaxTokenLifetime); zero: the default
	maxTokenLifetime time.Duration
	// readyGrace is how long a binding of legacy shared storage waits for its app before it is assumed ready
	// (SetReadyGrace); 0: never
	readyGrace time.Duration
	// mcpClientHosts are the hosts outside MCP clients may come from (SetMCPClientHosts); none: off
	mcpClientHosts []string
	// limits on the request pool's statements and lock waits (SetDatabaseLimits); 0: none
	statementTimeout, lockTimeout time.Duration
	// self-service organisations (SetSelfServiceTenants): their plan, and how many one account may own (0: any)
	defaultPlan       string
	maxTenantsPerUser int
	invitationLimits  InvitationLimits // SetInvitationLimits
	billingProvider   string           // where usage is exported to (SetBillingProvider), for Backlog
}

func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, invitationLimits: DefaultInvitationLimits}
}

// SetDatabaseLimits sets how long a statement may run (MATURA_DB_STATEMENT_TIMEOUT) and wait for a lock
// (MATURA_DB_LOCK_TIMEOUT); zero is no limit. Call it before the store is used. Every transaction of the store sets
// them for itself, in place of whatever the server, the role or the connection's URL says; LongWork allows longer
// statements. Migrations and the leaders' lock connections run outside these transactions and are not affected.
func (s *Store) SetDatabaseLimits(statement, lock time.Duration) {
	s.statementTimeout, s.lockTimeout = statement, lock
}

// longStatementTimeout is how long a statement of long work may run, unless the configured limit is longer.
const longStatementTimeout = 10 * time.Minute

type longWorkKey struct{}

// LongWork marks ctx as work through many records (a background loop, an export, a purge, a call that rewrites every
// tenant), whose statements may run for longStatementTimeout. How long they wait for a lock stays the same: long work
// that gives up on a lock is tried again, and while it waits others queue behind it.
func LongWork(ctx context.Context) context.Context {
	return context.WithValue(ctx, longWorkKey{}, true)
}

// limits are the statement and lock timeouts of a transaction made under ctx; zero is none.
func (s *Store) limits(ctx context.Context) (statement, lock time.Duration) {
	statement = s.statementTimeout
	if long, _ := ctx.Value(longWorkKey{}).(bool); long && statement > 0 {
		statement = max(statement, longStatementTimeout)
	}
	return statement, s.lockTimeout
}

// milliseconds writes d as a Postgres time setting.
func milliseconds(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) + "ms" }

// LeaderConns is how many connections the background loops can hold at once: each leader keeps its advisory lock
// on a connection of its own for as long as it leads (TryLeader). With UseLockPool they come from that pool.
const LeaderConns = 11

// Open connects a pool sized for maturad. pgx defaults to max(4, CPUs) connections, which the leader loops alone
// can exhaust on a small machine and leave no connection for requests; unless the URL sets pool_max_conns, the
// pool gets LeaderConns more than that default.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(url, "pool_max_conns") {
		cfg.MaxConns += LeaderConns
	}
	return pgxpool.NewWithConfig(ctx, cfg)
}

// conflictf is ErrConflict with what conflicts.
func conflictf(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrConflict}, a...)...)
}

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func uuidSetting(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

func (s *Store) tx(ctx context.Context, sc Scope, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := s.setScope(ctx, tx, sc); err != nil {
			return err
		}
		return fn(tx)
	})
}

// setScope is the first statement of tx, so row-level security sees who acts and every later statement is bounded.
func (s *Store) setScope(ctx context.Context, tx pgx.Tx, sc Scope) error {
	scope := "tenant"
	if sc.Operator {
		scope = "operator"
	}
	statement, lock := s.limits(ctx)
	_, err := tx.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true), set_config('matura.user_id', $2, true),
		set_config('matura.scope', $3, true), set_config('statement_timeout', $4, true),
		set_config('lock_timeout', $5, true)`, uuidSetting(sc.TenantID), uuidSetting(sc.UserID), scope,
		milliseconds(statement), milliseconds(lock))
	return err
}

// setLimits bounds the statements of a transaction that acts for nobody, and so has no setScope.
func (s *Store) setLimits(ctx context.Context, tx pgx.Tx) error {
	statement, lock := s.limits(ctx)
	_, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true), set_config('lock_timeout', $2, true)`,
		milliseconds(statement), milliseconds(lock))
	return err
}

// setTenant switches the tenant setting inside a transaction, used when the tenant is created in it.
func setTenant(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true)`, id.String())
	return err
}

// VersionUnsaved is the ifVersion of a change made from settings that were never saved, which are served with version
// 0: 0 itself skips the check.
const VersionUnsaved int64 = -1

// VersionChanged says whether a change made from version ifVersion no longer applies to a record at version cur (0:
// never saved). ifVersion 0 skips the check.
func VersionChanged(ifVersion, cur int64) bool {
	if ifVersion == VersionUnsaved {
		return cur != 0
	}
	return ifVersion != 0 && ifVersion != cur
}

func nextVersion(ctx context.Context, tx pgx.Tx) (int64, error) {
	var v int64
	err := tx.QueryRow(ctx, `SELECT nextval('matura_version_seq')`).Scan(&v)
	return v, err
}

// emit records a change in the outbox and the audit log, in the same transaction as the change (technical
// specification §8, §13).
func emit(ctx context.Context, tx pgx.Tx, version int64, tenantID uuid.UUID, typ, subject string, payload any) error {
	body, err := queueEvent(ctx, tx, version, tenantID, typ, subject, payload)
	if err != nil {
		return err
	}
	if err := audit(ctx, tx, tenantID, typ, subject, body); err != nil {
		return err
	}
	return revokeOnChange(ctx, tx, tenantID, typ, payload)
}

// queueEvent puts a change into the outbox and returns its payload as stored.
func queueEvent(ctx context.Context, tx pgx.Tx, version int64, tenantID uuid.UUID, typ, subject string,
	payload any) (json.RawMessage, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var tid any
	if tenantID != uuid.Nil {
		tid = tenantID
	}
	_, err = tx.Exec(ctx, `INSERT INTO outbox (version, tenant_id, type, subject, payload) VALUES ($1, $2, $3, $4, $5)`,
		version, tid, "matura."+typ, subject, body)
	return body, err
}

// revokeOnChange revokes the tokens a change makes wrong at once (technical specification §21): a membership removed
// or deactivated (in that tenant), a user (or agent) deactivated or deleted (everywhere).
func revokeOnChange(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, typ string, payload any) error {
	var err error
	switch typ {
	case "membership.removed", "membership.updated":
		m, ok := payload.(Membership)
		if !ok || (typ == "membership.updated" && m.Status == "active") {
			return nil
		}
		reason := RevokeMembershipRemoved
		if typ == "membership.updated" {
			reason = RevokeMembershipStatus
		}
		_, err = revokeTokens(ctx, tx, tenantID, m.UserID, "", reason)
	case "user.deactivated", "user.deleted":
		u, ok := payload.(User)
		if !ok {
			return nil
		}
		reason := RevokeUserDeactivated
		if typ == "user.deleted" {
			reason = RevokeUserDeleted
		}
		// Everywhere in operator scope (an operator or the user acting on the account); in a tenant's scope (an agent,
		// which belongs to one tenant) only there, as row-level security allows.
		var scope, tid string
		if err := tx.QueryRow(ctx, `SELECT current_setting('matura.scope', true), current_setting('matura.tenant_id', true)`).
			Scan(&scope, &tid); err != nil {
			return err
		}
		in := uuid.Nil
		if scope != "operator" && tid != "" {
			if in, err = uuid.Parse(tid); err != nil {
				return err
			}
		}
		_, err = revokeTokens(ctx, tx, in, u.ID, "", reason)
	}
	return err
}

// taken says in words what a unique constraint a person can run into stands for.
var taken = map[string]string{
	"role_grant_unique_active": "this role was already granted there",
	"tenant_domain_pkey":       "this domain was already added",
	"app_role_pkey":            "the app already has a role with this name",
}

// alreadyThere explains a refused duplicate: in words when the constraint is one of taken, else with its name.
func alreadyThere(constraint string) string {
	if words, ok := taken[constraint]; ok {
		return words
	}
	return strings.TrimSuffix(constraint, "_key")
}

// mapErr turns driver errors into the package's errors.
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "23505":
			return conflictf("%s", alreadyThere(pg.ConstraintName))
		case "23503":
			return invalid("refers to something that does not exist (%s)", pg.ConstraintName)
		case "23514":
			return invalid("a value is not allowed (%s)", pg.ConstraintName)
		case "42501":
			// row-level security refused a write: the caller is outside the tenant
			return ErrNotFound
		}
	}
	return err
}
