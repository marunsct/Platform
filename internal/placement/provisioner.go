// SPDX-License-Identifier: Apache-2.0

// Package placement creates and drops the storage of platform-managed data placements (technical specification
// §7, TS7b) on the database servers operators registered.
//
//	shared:   database <app>_shared once per server, owned by <app>_owner; runtime role <app>_app without BYPASSRLS
//	          (the app's row-level security separates tenants)
//	schema:   database <app>_bridge once per server; schema t_<tenant> owned by role <app>_t_<id>, whose
//	          search_path is that schema; the role can connect to the bridge database and use nothing else
//	database: database <app>_t_<tenant> (see databaseName) owned by role <app>_t_<id>; CONNECT revoked from PUBLIC
//
// A schema or database tenant's role carries the Postgres limits of the tenant's plan, and cannot log in while the
// tenant is suspended or waiting for deletion; shared mode's roles, common to the app's shared tenants, are left alone.
//
// Every step checks before it creates, so a step that failed halfway is safe to run again.
package placement

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

const provisionerLock = 7351004

// Provisioner works through placements that need storage created or dropped. Every maturad replica runs one; an
// advisory lock makes exactly one of them active.
type Provisioner struct {
	Store    *store.Store
	Keys     secrets.KeyManager
	Log      *slog.Logger
	Interval time.Duration // between rounds; default 2 s
	// Extensions is the operator's allow-list of Postgres extensions (MATURA_POSTGRES_EXTENSIONS); an app's others
	// are refused.
	Extensions []string
}

func (p *Provisioner) defaults() {
	if p.Interval == 0 {
		p.Interval = 2 * time.Second
	}
	if p.Log == nil {
		p.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
}

// Run loops until ctx ends, taking over when the active replica goes away.
func (p *Provisioner) Run(ctx context.Context) {
	p.defaults()
	for ctx.Err() == nil {
		lctx, release, ok, err := p.Store.TryLeader(ctx, provisionerLock)
		if err != nil && ctx.Err() == nil {
			p.Log.Warn("provisioner: leader check failed", "err", err)
		}
		if ok {
			for lctx.Err() == nil {
				if _, err := p.Round(lctx); err != nil && lctx.Err() == nil {
					p.Log.Warn("provisioner round failed", "err", err)
				}
				select {
				case <-lctx.Done():
				case <-time.After(p.Interval):
				}
			}
			release()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// Round handles every role, password and placement that is due and returns how many it handled (tests call it
// directly). Roles come first each time: a suspension does not wait behind storage being created. Passwords come
// next, so that shared mode's next tenant is given the password its roles have.
func (p *Provisioner) Round(ctx context.Context) (int, error) {
	p.defaults()
	done := 0
	for done < 100 {
		r, err := p.Store.NextRoleJob(ctx)
		if err == nil {
			if err := p.changeRole(ctx, r); err != nil {
				p.Log.Warn("changing a placement's role failed", "placement", r.PlacementID, "disable", r.Disabled, "err", err)
				if ferr := p.Store.RoleFailed(ctx, r, err); ferr != nil {
					return done, ferr
				}
			}
			done++
			continue
		}
		if !errors.Is(err, store.ErrNotFound) {
			return done, err
		}
		w, err := p.Store.NextPasswordJob(ctx)
		if err == nil {
			if err := p.changePassword(ctx, w); err != nil {
				p.Log.Warn("changing a database password failed", "app", w.AppID, "server", w.DBServerID,
					"shared", w.Shared, "err", err)
				if ferr := p.Store.PasswordFailed(ctx, w, err); ferr != nil {
					return done, ferr
				}
			}
			done++
			continue
		}
		if !errors.Is(err, store.ErrNotFound) {
			return done, err
		}
		j, err := p.Store.NextPlacementJob(ctx)
		if errors.Is(err, store.ErrNotFound) {
			return done, nil
		}
		if err != nil {
			return done, err
		}
		if j.Retire {
			err = p.drop(ctx, j)
		} else {
			err = p.provision(ctx, j)
		}
		if err != nil {
			p.Log.Warn("placement step failed", "placement", j.ID, "mode", j.Mode, "retire", j.Retire, "err", err)
			if ferr := p.Store.PlacementFailed(ctx, j, err); ferr != nil {
				return done, ferr
			}
		}
		done++
	}
	return done, nil
}

var nonName = regexp.MustCompile(`[^a-z0-9_]+`)

// ident turns slugs into a Postgres identifier: lower case, [a-z0-9_], at most 63 bytes.
func ident(parts ...string) string {
	s := nonName.ReplaceAllString(strings.ToLower(strings.Join(parts, "_")), "_")
	if len(s) > 63 {
		s = s[:63]
	}
	return s
}

func shortID(j store.PlacementJob) string {
	h := strings.ReplaceAll(j.TenantID.String(), "-", "")
	return h[len(h)-12:] // the random end of a UUIDv7
}

// databaseName is a database-mode tenant's database, <app>_t_<tenant>. When that is longer than Postgres keeps, its
// end is replaced by the tenant's short id, so tenants whose slugs start alike do not get the same database.
func databaseName(j store.PlacementJob) string {
	name := ident(j.AppSlug, "t", j.TenantSlug)
	if len(j.AppSlug)+len("_t_")+len(j.TenantSlug) > len(name) {
		id := shortID(j)
		name = name[:len(name)-len(id)-1] + "_" + id
	}
	return name
}

func password() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func q(name string) string { return pgx.Identifier{name}.Sanitize() }

// lit quotes a string literal for statements that take no parameters (CREATE ROLE … PASSWORD).
func lit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func (p *Provisioner) connect(ctx context.Context, server uuid.UUID, db string) (*pgx.Conn, error) {
	dsn, err := p.Store.DBServerAdminURL(ctx, store.Scope{Operator: true}, p.Keys, server)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return nil, err
	}
	u.Path = "/" + db
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(cctx, u.String())
	if err != nil {
		return nil, fmt.Errorf("connect to database server as admin (%s): %w", db, err)
	}
	return conn, nil
}

func exists(ctx context.Context, c *pgx.Conn, sql string, args ...any) (bool, error) {
	var ok bool
	err := c.QueryRow(ctx, `SELECT EXISTS (`+sql+`)`, args...).Scan(&ok)
	return ok, err
}

// ensureRole creates a login role or, when it exists, sets its password to the one that will be stored. Altering a
// role names no SUPERUSER or BYPASSRLS attribute, not even to deny it: Postgres lets only a superuser do that, and a
// managed server's admin is none. A role that has either is refused instead.
//
// The roles are INHERIT because some own a database: on Postgres 15 a NOINHERIT owner does not get the privileges of
// pg_database_owner, which owns the database's public schema. Matura makes them members of no other role.
func ensureRole(ctx context.Context, c *pgx.Conn, role, pw string) error {
	var privileged bool
	err := c.QueryRow(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = $1`, role).Scan(&privileged)
	stmt := "ALTER ROLE " + q(role) + " LOGIN NOCREATEDB NOCREATEROLE INHERIT PASSWORD " + lit(pw)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		stmt = "CREATE ROLE " + q(role) + " LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS INHERIT PASSWORD " +
			lit(pw)
	case err != nil:
		return err
	case privileged:
		return fmt.Errorf("role %q already exists and is a superuser or bypasses row-level security", role)
	}
	_, err = c.Exec(ctx, stmt)
	return err
}

// passwordTimeout bounds the statements that change a password: credentials calls wait while they run.
const passwordTimeout = 10 * time.Second

// changePassword gives a role (shared mode: the app's two roles) a new password in place. Sessions already open are
// not affected.
func (p *Provisioner) changePassword(ctx context.Context, j store.PasswordJob) error {
	if !j.Due && !j.Pending {
		return p.Store.RepairPasswords(ctx, p.Keys, j)
	}
	// connected first: the placements are locked only while the server is told
	c, err := p.connect(ctx, j.DBServerID, "postgres")
	if err != nil {
		return err
	}
	defer c.Close(context.WithoutCancel(ctx))
	if !j.Pending {
		if err := p.Store.PreparePasswords(ctx, p.Keys, j, password(), password()); err != nil {
			return err
		}
	}
	return p.Store.ApplyPasswords(ctx, p.Keys, j, func(role, ownerRole, runtime, owner string) error {
		ctx, cancel := context.WithTimeout(ctx, passwordTimeout)
		defer cancel()
		return pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error { // shared mode's two roles change together or not at all
			if _, err := tx.Exec(ctx, "ALTER ROLE "+q(role)+" PASSWORD "+lit(runtime)); err != nil {
				return err
			}
			if ownerRole == "" {
				return nil
			}
			_, err := tx.Exec(ctx, "ALTER ROLE "+q(ownerRole)+" PASSWORD "+lit(owner))
			return err
		})
	})
}

// changeRole disables a tenant's own role and ends its sessions, or enables it again.
func (p *Provisioner) changeRole(ctx context.Context, j store.RoleJob) error {
	if err := p.Store.RoleChanging(ctx, j); err != nil {
		return err
	}
	c, err := p.connect(ctx, j.DBServerID, "postgres")
	if err != nil {
		return err
	}
	defer c.Close(context.WithoutCancel(ctx))
	ok, err := exists(ctx, c, `SELECT 1 FROM pg_roles WHERE rolname = $1`, j.Role)
	if err != nil {
		return err
	}
	if ok { // one already dropped has nothing left to change
		login := "LOGIN"
		if j.Disabled {
			login = "NOLOGIN"
		}
		// first, so that no session starts while the others are ended
		if _, err := c.Exec(ctx, "ALTER ROLE "+q(j.Role)+" "+login); err != nil {
			return err
		}
		if j.Disabled {
			if err := endSessions(ctx, c, j.Role); err != nil {
				return err
			}
		}
		if j.SetLimits { // after the login: a limit that cannot be set must not hold up a suspension
			if err := setLimits(ctx, c, j.Role, j.Limits); err != nil {
				return err
			}
		}
	}
	return p.Store.RoleApplied(ctx, j)
}

// setLimits puts a plan's limits on a tenant's role and takes off those it no longer has. The connection limit is
// enforced by the server; the timeouts are the role's defaults, which its own sessions can change.
func setLimits(ctx context.Context, c *pgx.Conn, role string, raw json.RawMessage) error {
	var l store.PostgresLimits
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &l); err != nil {
			return fmt.Errorf("the plan's postgres limits: %w", err)
		}
	}
	connections := -1
	if n := l.ConnectionLimit; n != nil && *n > 0 {
		connections = *n
	}
	stmts := []string{fmt.Sprintf("ALTER ROLE %s CONNECTION LIMIT %d", q(role), connections)}
	for _, t := range []struct {
		name string
		ms   *int
	}{{"statement_timeout", l.StatementTimeoutMS},
		{"idle_in_transaction_session_timeout", l.IdleInTransactionSessionTimeout}} {
		if t.ms != nil && *t.ms > 0 {
			stmts = append(stmts, fmt.Sprintf("ALTER ROLE %s SET %s = %d", q(role), t.name, *t.ms))
		} else {
			stmts = append(stmts, fmt.Sprintf("ALTER ROLE %s RESET %s", q(role), t.name))
		}
	}
	for _, stmt := range stmts {
		if _, err := c.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// createExtensions creates the app's extensions in a database, in its public schema unless the extension names its
// own. What an extension depends on must be listed too, before it.
func createExtensions(ctx context.Context, db *pgx.Conn, names []string) error {
	if len(names) == 0 {
		return nil
	}
	if _, err := db.Exec(ctx, "SET search_path = public"); err != nil {
		return err
	}
	for _, name := range names {
		if _, err := db.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS "+q(name)); err != nil {
			return fmt.Errorf("create extension %q: %w", name, err)
		}
	}
	return nil
}

// actAs gives the admin a role's privileges, which creating the role does not (Postgres 16).
func actAs(ctx context.Context, c *pgx.Conn, role string) error {
	var version int
	if err := c.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&version); err != nil {
		return err
	}
	stmt := "GRANT " + q(role) + " TO CURRENT_USER"
	if version >= 160000 {
		stmt += " WITH INHERIT TRUE, SET TRUE"
	}
	_, err := c.Exec(ctx, stmt)
	return err
}

// endSessions ends every session of a role and fails while one is left.
func endSessions(ctx context.Context, c *pgx.Conn, role string) error {
	// signalling another role's session needs that role's privileges (or pg_signal_backend)
	if err := actAs(ctx, c, role); err != nil {
		return err
	}
	if _, err := c.Exec(ctx, `SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity
		WHERE usename = $1 AND pid <> pg_backend_pid()`, role); err != nil {
		return fmt.Errorf("end the sessions of role %q: %w", role, err)
	}
	var left int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE usename = $1 AND pid <> pg_backend_pid()`,
		role).Scan(&left); err != nil {
		return err
	}
	if left > 0 {
		return fmt.Errorf("%d sessions of role %q have not ended yet", left, role)
	}
	return nil
}

// ensureDatabase creates db, owned by owner when given, and closes it to PUBLIC. One that exists is taken over, as
// left by an earlier attempt, only when owner owns it: another role's database is another tenant's or app's.
func ensureDatabase(ctx context.Context, c *pgx.Conn, db, owner string) error {
	var current string
	err := c.QueryRow(ctx, `SELECT pg_get_userbyid(datdba)::text FROM pg_database WHERE datname = $1`, db).Scan(&current)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		stmt := "CREATE DATABASE " + q(db)
		if owner != "" {
			// the admin must be a member of the owner role to give it a database (Postgres 16 rule)
			if err := actAs(ctx, c, owner); err != nil {
				return err
			}
			stmt += " OWNER " + q(owner)
		}
		if _, err := c.Exec(ctx, stmt); err != nil {
			return err
		}
	case err != nil:
		return err
	case owner != "" && current != owner:
		return fmt.Errorf("database %q already exists and belongs to role %q, not %q", db, current, owner)
	}
	// every time: an earlier attempt may have stopped between creating the database and this
	_, err = c.Exec(ctx, "REVOKE ALL ON DATABASE "+q(db)+" FROM PUBLIC")
	return err
}

func (p *Provisioner) provision(ctx context.Context, j store.PlacementJob) error {
	for _, name := range j.Extensions { // before anything is created
		if !slices.Contains(p.Extensions, name) {
			return fmt.Errorf("extension %q is not on the operator's allow-list (MATURA_POSTGRES_EXTENSIONS)", name)
		}
	}
	server, err := p.Store.PlacementServer(ctx, j)
	if err != nil {
		return err
	}
	c, err := p.connect(ctx, server, "postgres")
	if err != nil {
		return err
	}
	defer c.Close(context.WithoutCancel(ctx))
	out := store.Provisioned{DBServerID: server, RolePassword: password()}
	switch j.Mode {
	case "shared":
		out.Database, out.Owner, out.Role = ident(j.AppSlug, "shared"), ident(j.AppSlug, "owner"), ident(j.AppSlug, "app")
		// tenants in this mode share the roles: keep the passwords the others were given
		runtime, owner, found, err := p.Store.SharedRolePasswords(ctx, p.Keys, j.AppID, server)
		if err != nil {
			return err
		}
		if found {
			out.RolePassword, out.OwnerPassword = runtime, owner
		} else {
			out.OwnerPassword = password()
		}
		if err := ensureRole(ctx, c, out.Owner, out.OwnerPassword); err != nil {
			return err
		}
		if err := ensureRole(ctx, c, out.Role, out.RolePassword); err != nil {
			return err
		}
		if err := ensureDatabase(ctx, c, out.Database, out.Owner); err != nil {
			return err
		}
		if _, err := c.Exec(ctx, "GRANT CONNECT ON DATABASE "+q(out.Database)+" TO "+q(out.Role)); err != nil {
			return err
		}
		if err := actAs(ctx, c, out.Owner); err != nil {
			return err
		}
		db, err := p.connect(ctx, server, out.Database)
		if err != nil {
			return err
		}
		defer db.Close(context.WithoutCancel(ctx))
		if err := createExtensions(ctx, db, j.Extensions); err != nil {
			return err
		}
		// the runtime role reads and writes what the owner creates, never owns or alters it
		for _, stmt := range []string{
			"GRANT USAGE ON SCHEMA public TO " + q(out.Role),
			"ALTER DEFAULT PRIVILEGES FOR ROLE " + q(out.Owner) + " IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO " + q(out.Role),
			"ALTER DEFAULT PRIVILEGES FOR ROLE " + q(out.Owner) + " IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO " + q(out.Role),
			"ALTER SCHEMA public OWNER TO " + q(out.Owner),
		} {
			if _, err := db.Exec(ctx, stmt); err != nil {
				return err
			}
		}
	case "schema":
		out.Database, out.Role = ident(j.AppSlug, "bridge"), ident(j.AppSlug, "t", shortID(j))
		out.Schema = ident("t", j.TenantSlug)
		if err := ensureRole(ctx, c, out.Role, out.RolePassword); err != nil {
			return err
		}
		if err := ensureDatabase(ctx, c, out.Database, ""); err != nil {
			return err
		}
		// the admin must be a member of the role to give it a schema (Postgres 16 rule)
		if _, err := c.Exec(ctx, "GRANT CONNECT ON DATABASE "+q(out.Database)+" TO "+q(out.Role)); err != nil {
			return err
		}
		if err := actAs(ctx, c, out.Role); err != nil {
			return err
		}
		db, err := p.connect(ctx, server, out.Database)
		if err != nil {
			return err
		}
		defer db.Close(context.WithoutCancel(ctx))
		path := q(out.Schema)
		stmts := []string{
			"REVOKE ALL ON SCHEMA public FROM PUBLIC",
			"CREATE SCHEMA IF NOT EXISTS " + q(out.Schema) + " AUTHORIZATION " + q(out.Role),
		}
		if len(j.Extensions) > 0 { // extensions live in public: the tenant's role may use it, not create in it
			if err := createExtensions(ctx, db, j.Extensions); err != nil {
				return err
			}
			stmts = append(stmts, "GRANT USAGE ON SCHEMA public TO "+q(out.Role))
			path += ", public"
		}
		stmts = append(stmts, "ALTER ROLE "+q(out.Role)+" IN DATABASE "+q(out.Database)+" SET search_path = "+path)
		for _, stmt := range stmts {
			if _, err := db.Exec(ctx, stmt); err != nil {
				return err
			}
		}
	case "database":
		out.Database, out.Role = databaseName(j), ident(j.AppSlug, "t", shortID(j))
		if err := ensureRole(ctx, c, out.Role, out.RolePassword); err != nil {
			return err
		}
		if err := ensureDatabase(ctx, c, out.Database, out.Role); err != nil {
			return err
		}
		if len(j.Extensions) > 0 {
			if err := actAs(ctx, c, out.Role); err != nil { // the database is closed to all but its owner
				return err
			}
			db, err := p.connect(ctx, server, out.Database)
			if err != nil {
				return err
			}
			defer db.Close(context.WithoutCancel(ctx))
			if err := createExtensions(ctx, db, j.Extensions); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unknown placement mode %q", j.Mode)
	}
	if j.Mode != "shared" { // shared mode's roles belong to every tenant that shares them
		if err := setLimits(ctx, c, out.Role, j.RoleLimits); err != nil {
			return err
		}
		out.RoleLimits = j.RoleLimits
	}
	out.Label = out.Database
	if out.Schema != "" {
		out.Label += "/" + out.Schema
	}
	return p.Store.PlacementProvisioned(ctx, p.Keys, j, out)
}

// drop removes a retired tenant's schema or database and role. Shared mode keeps the shared database: the app
// already deleted the tenant's rows.
func (p *Provisioner) drop(ctx context.Context, j store.PlacementJob) error {
	if j.DBServerID == nil || j.DatabaseName == nil || j.Mode == "shared" {
		return p.Store.PlacementDropped(ctx, j)
	}
	c, err := p.connect(ctx, *j.DBServerID, "postgres")
	if err != nil {
		return err
	}
	defer c.Close(context.WithoutCancel(ctx))
	switch j.Mode {
	case "schema":
		ok, err := exists(ctx, c, `SELECT 1 FROM pg_database WHERE datname = $1`, *j.DatabaseName)
		if err != nil {
			return err
		}
		if ok {
			db, err := p.connect(ctx, *j.DBServerID, *j.DatabaseName)
			if err != nil {
				return err
			}
			defer db.Close(context.WithoutCancel(ctx))
			if j.SchemaName != nil {
				if _, err := db.Exec(ctx, "DROP SCHEMA IF EXISTS "+q(*j.SchemaName)+" CASCADE"); err != nil {
					return err
				}
			}
			if j.RoleName != nil {
				if ok, err := exists(ctx, db, `SELECT 1 FROM pg_roles WHERE rolname = $1`, *j.RoleName); err != nil {
					return err
				} else if ok {
					if _, err := db.Exec(ctx, "DROP OWNED BY "+q(*j.RoleName)); err != nil {
						return err
					}
				}
			}
		}
	case "database":
		if _, err := c.Exec(ctx, "DROP DATABASE IF EXISTS "+q(*j.DatabaseName)+" WITH (FORCE)"); err != nil {
			return err
		}
	}
	if j.RoleName != nil {
		if _, err := c.Exec(ctx, "DROP ROLE IF EXISTS "+q(*j.RoleName)); err != nil {
			return err
		}
	}
	return p.Store.PlacementDropped(ctx, j)
}
