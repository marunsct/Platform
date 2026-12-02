// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

// Postgres is the driver for Postgres instances:
//
//	shared:   database <app>_shared once per server, owned by <app>_owner; runtime role <app>_app without BYPASSRLS
//	          (the app's row-level security separates tenants)
//	schema:   database <app>_bridge once per server; schema t_<tenant> owned by role <app>_t_<id>, whose
//	          search_path is that schema; the role can connect to the bridge database and use nothing else
//	database: database <app>_t_<tenant> (see databaseName) owned by role <app>_t_<id>; CONNECT revoked from PUBLIC
//
// For a service other than "main", <app> in these names is <app>$<service> (see prefix).
//
// A schema or database tenant's role carries the Postgres limits of the tenant's plan, and cannot log in while the
// tenant is suspended or waiting for deletion; shared mode's roles, common to the app's shared tenants, are left alone.
//
// Every step checks before it creates, so a step that failed halfway is safe to run again.
type Postgres struct {
	Store *store.Store
	Keys  secrets.KeyManager
	// Extensions is the operator's allow-list of Postgres extensions (MATURA_POSTGRES_EXTENSIONS); an app's others
	// are refused.
	Extensions []string
	// StatementTimeout ends a statement on a registered server that takes longer
	// (MATURA_PROVISIONER_STATEMENT_TIMEOUT); default 2 minutes.
	StatementTimeout time.Duration
	anyVersion       bool            // tests only: provision on servers older than the oldest supported
	tracer           pgx.QueryTracer // tests only: sees what is sent to registered servers
}

// Check connects with the admin role and reports whether it can do what provisioning needs.
func (p *Postgres) Check(ctx context.Context, instance uuid.UUID) (store.ServerCheck, error) {
	return p.Store.CheckDBServer(ctx, store.Scope{Operator: true}, p.Keys, instance)
}

// passwordTimeout bounds the statements that change a password: credentials calls wait while they run.
const passwordTimeout = 10 * time.Second

// What a connection to a registered server allows itself, so that a statement behind somebody else's lock, or one
// that does not end, fails and is tried again later instead of holding up every other server. CREATE DATABASE and
// DROP DATABASE may need the whole statement timeout.
const (
	lockTimeout       = 10 * time.Second
	statementTimeout  = 2 * time.Minute
	idleInTransaction = time.Minute
)

// scramIterations is Postgres's own default.
const scramIterations = 4096

// scramVerifier is what Postgres stores for a password under SCRAM-SHA-256 (RFC 5802). A statement that sets a
// password carries this instead of the password, which the server may write to its log; given a verifier the server
// stores it as it is, whatever password_encryption says. The passwords made here are ASCII, which SASLprep leaves
// as it is.
func scramVerifier(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return scramWithSalt(password, salt)
}

func scramWithSalt(password string, salt []byte) (string, error) {
	salted, err := pbkdf2.Key(sha256.New, password, salt, scramIterations, sha256.Size)
	if err != nil {
		return "", fmt.Errorf("hashing a database password: %w", err)
	}
	mac := func(message string) []byte {
		m := hmac.New(sha256.New, salted)
		m.Write([]byte(message))
		return m.Sum(nil)
	}
	stored := sha256.Sum256(mac("Client Key"))
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", scramIterations, b64(salt), b64(stored[:]),
		b64(mac("Server Key"))), nil
}

// passwordClause is "PASSWORD '<verifier>'".
func passwordClause(password string) (string, error) {
	v, err := scramVerifier(password)
	if err != nil {
		return "", err
	}
	return "PASSWORD " + lit(v), nil
}

// Rotate gives a role (shared mode: the app's two roles) a new password in place. Sessions already open are not
// affected.
func (p *Postgres) Rotate(ctx context.Context, server uuid.UUID, change func(SetPasswords) error) error {
	c, err := p.connect(ctx, server, "postgres")
	if err != nil {
		return err
	}
	defer c.Close(context.WithoutCancel(ctx))
	return change(func(role, ownerRole, runtime, owner string) error {
		ctx, cancel := context.WithTimeout(ctx, passwordTimeout)
		defer cancel()
		set := func(tx pgx.Tx, role, password string) error {
			clause, err := passwordClause(password)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "ALTER ROLE "+q(role)+" "+clause)
			return err
		}
		return pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error { // shared mode's two roles change together or not at all
			if err := set(tx, role, runtime); err != nil || ownerRole == "" {
				return err
			}
			return set(tx, ownerRole, owner)
		})
	})
}

// Suspend disables a tenant's own role and ends its sessions.
func (p *Postgres) Suspend(ctx context.Context, j store.RoleJob) error {
	return p.changeRole(ctx, j, true)
}

// Resume lets a tenant's own role log in.
func (p *Postgres) Resume(ctx context.Context, j store.RoleJob) error {
	return p.changeRole(ctx, j, false)
}

func (p *Postgres) changeRole(ctx context.Context, j store.RoleJob, disable bool) error {
	c, err := p.connect(ctx, j.DBServerID, "postgres")
	if err != nil {
		return err
	}
	defer c.Close(context.WithoutCancel(ctx))
	ok, err := exists(ctx, c, `SELECT 1 FROM pg_roles WHERE rolname = $1`, j.Role)
	if err != nil || !ok { // one already dropped has nothing left to change
		return err
	}
	login := "LOGIN"
	if disable {
		login = "NOLOGIN"
	}
	// first, so that no session starts while the others are ended
	if _, err := c.Exec(ctx, "ALTER ROLE "+q(j.Role)+" "+login); err != nil {
		return err
	}
	if disable {
		if err := endSessions(ctx, c, j.Role); err != nil {
			return err
		}
	}
	if j.SetLimits { // after the login: a limit that cannot be set must not hold up a suspension
		return setLimits(ctx, c, j.Role, j.Limits)
	}
	return nil
}

// Admit refuses extensions the operator does not allow, before anything is created.
func (p *Postgres) Admit(j store.PlacementJob) error {
	for _, name := range j.Extensions {
		if !slices.Contains(p.Extensions, name) {
			return fmt.Errorf("extension %q is not on the operator's allow-list (MATURA_POSTGRES_EXTENSIONS)", name)
		}
	}
	return nil
}

// Ensure creates the binding's database, schema and roles, checking for each before creating it.
func (p *Postgres) Ensure(ctx context.Context, server uuid.UUID, j store.PlacementJob,
	login Login) (store.Provisioned, error) {
	out := store.Provisioned{RolePassword: login.Password}
	c, err := p.connect(ctx, server, "postgres")
	if err != nil {
		return out, err
	}
	defer c.Close(context.WithoutCancel(ctx))
	// checked here, where something would be made: what exists on such a server goes on being served
	var version int
	var named string
	if err := c.QueryRow(ctx, `SELECT current_setting('server_version_num')::int, current_setting('server_version')`).
		Scan(&version, &named); err != nil {
		return out, err
	}
	if why := store.UnsupportedPostgres(version); why != "" && !p.anyVersion {
		return out, fmt.Errorf("%s (this server runs %s): upgrade it, or drain it so that placements go elsewhere", why,
			named)
	}
	switch j.Mode {
	case "shared":
		out.Database, out.Owner, out.Role = ident(prefix(j), "shared"), ident(prefix(j), "owner"), ident(prefix(j), "app")
		// tenants in this mode share the roles
		out.OwnerPassword = login.OwnerPassword
		if err := p.ensureSharedRole(ctx, c, server, j, out.Owner, out.OwnerPassword); err != nil {
			return out, err
		}
		if err := p.ensureSharedRole(ctx, c, server, j, out.Role, out.RolePassword); err != nil {
			return out, err
		}
		if err := ensureDatabase(ctx, c, out.Database, out.Owner); err != nil {
			return out, err
		}
		if _, err := c.Exec(ctx, "GRANT CONNECT ON DATABASE "+q(out.Database)+" TO "+q(out.Role)); err != nil {
			return out, err
		}
		if err := actAs(ctx, c, out.Owner); err != nil {
			return out, err
		}
		db, err := p.connect(ctx, server, out.Database)
		if err != nil {
			return out, err
		}
		defer db.Close(context.WithoutCancel(ctx))
		if err := createExtensions(ctx, db, j.Extensions); err != nil {
			return out, err
		}
		// the runtime role reads and writes what the owner creates, never owns or alters it
		for _, stmt := range []string{
			"GRANT USAGE ON SCHEMA public TO " + q(out.Role),
			"ALTER DEFAULT PRIVILEGES FOR ROLE " + q(out.Owner) + " IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO " + q(out.Role),
			"ALTER DEFAULT PRIVILEGES FOR ROLE " + q(out.Owner) + " IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO " + q(out.Role),
			"ALTER SCHEMA public OWNER TO " + q(out.Owner),
		} {
			if _, err := db.Exec(ctx, stmt); err != nil {
				return out, err
			}
		}
		if err := closePublic(ctx, db, out.Role); err != nil {
			return out, err
		}
	case "schema":
		out.Database, out.Role = ident(prefix(j), "bridge"), ident(prefix(j), "t", shortID(j))
		out.Schema = ident("t", j.TenantSlug)
		if err := ensureRole(ctx, c, out.Role, out.RolePassword, ""); err != nil {
			return out, err
		}
		if err := p.ensureBridge(ctx, c, server, j, out.Database); err != nil {
			return out, err
		}
		// the admin must be a member of the role to give it a schema (Postgres 16 rule)
		if _, err := c.Exec(ctx, "GRANT CONNECT ON DATABASE "+q(out.Database)+" TO "+q(out.Role)); err != nil {
			return out, err
		}
		if err := actAs(ctx, c, out.Role); err != nil {
			return out, err
		}
		db, err := p.connect(ctx, server, out.Database)
		if err != nil {
			return out, err
		}
		defer db.Close(context.WithoutCancel(ctx))
		var holder string // a schema of this name that is another role's is somebody else's data
		err = db.QueryRow(ctx, `SELECT pg_get_userbyid(nspowner)::text FROM pg_namespace WHERE nspname = $1`, out.Schema).
			Scan(&holder)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return out, err
		case holder != out.Role:
			return out, fmt.Errorf("schema %q already exists in database %q and belongs to role %q, not %q", out.Schema,
				out.Database, holder, out.Role)
		}
		path := q(out.Schema)
		stmts := []string{
			"REVOKE ALL ON SCHEMA public FROM PUBLIC",
			"CREATE SCHEMA IF NOT EXISTS " + q(out.Schema) + " AUTHORIZATION " + q(out.Role),
		}
		if len(j.Extensions) > 0 { // extensions live in public: the tenant's role may use it, not create in it
			if err := createExtensions(ctx, db, j.Extensions); err != nil {
				return out, err
			}
			stmts = append(stmts, "GRANT USAGE ON SCHEMA public TO "+q(out.Role))
			path += ", public"
		}
		stmts = append(stmts, "ALTER ROLE "+q(out.Role)+" IN DATABASE "+q(out.Database)+" SET search_path = "+path)
		for _, stmt := range stmts {
			if _, err := db.Exec(ctx, stmt); err != nil {
				return out, err
			}
		}
	case "database":
		out.Database, out.Role = databaseName(j), ident(prefix(j), "t", shortID(j))
		if err := ensureRole(ctx, c, out.Role, out.RolePassword, ""); err != nil {
			return out, err
		}
		if err := ensureDatabase(ctx, c, out.Database, out.Role); err != nil {
			return out, err
		}
		if len(j.Extensions) > 0 {
			if err := actAs(ctx, c, out.Role); err != nil { // the database is closed to all but its owner
				return out, err
			}
			db, err := p.connect(ctx, server, out.Database)
			if err != nil {
				return out, err
			}
			defer db.Close(context.WithoutCancel(ctx))
			if err := createExtensions(ctx, db, j.Extensions); err != nil {
				return out, err
			}
		}
	default:
		return out, fmt.Errorf("unknown placement mode %q", j.Mode)
	}
	if j.Mode != "shared" { // shared mode's roles belong to every tenant that shares them
		if err := setLimits(ctx, c, out.Role, j.RoleLimits); err != nil {
			return out, err
		}
		out.RoleLimits = j.RoleLimits
	}
	out.Label = out.Database
	if out.Schema != "" {
		out.Label += "/" + out.Schema
	}
	out.Label = out.Database
	if out.Schema != "" {
		out.Label += "/" + out.Schema
	}
	return out, nil
}

// Observe looks for the binding's roles, database and schema, and at who may connect to them. A missing one is only
// reported: creating it again would hide that its data is gone.
func (p *Postgres) Observe(ctx context.Context, j store.DriftJob) ([]Finding, error) {
	if j.Database == nil {
		return nil, fmt.Errorf("binding %s names no database", j.BindingID)
	}
	db := *j.Database
	c, done, err := p.observer(ctx, j.Instance)
	if err != nil {
		return nil, err
	}
	defer done()
	var found []Finding
	report := func(format string, a ...any) { found = append(found, Finding{What: fmt.Sprintf(format, a...)}) }
	// repair runs a statement in a database of the instance, on a connection of its own
	repair := func(what, database, statement string) {
		found = append(found, Finding{What: what, Repair: func(ctx context.Context) error {
			c, err := p.connect(ctx, j.Instance, database)
			if err != nil {
				return err
			}
			defer c.Close(context.WithoutCancel(ctx))
			_, err = c.Exec(ctx, statement)
			return err
		}})
	}

	roles := []string{j.Role}
	if j.OwnerRole != nil {
		roles = append(roles, *j.OwnerRole)
	}
	var runtime bool // whether the runtime role exists
	for i, role := range roles {
		var login, privileged bool
		err := c.QueryRow(ctx, `SELECT rolcanlogin, rolsuper OR rolbypassrls OR rolcreatedb OR rolcreaterole
			FROM pg_roles WHERE rolname = $1`, role).Scan(&login, &privileged)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			report("role %q is missing", role)
			continue
		case err != nil:
			return nil, err
		}
		runtime = runtime || i == 0
		if privileged {
			report("role %q is a superuser, bypasses row-level security or may create databases or roles", role)
		}
		switch {
		case j.Mode == "shared" && !login:
			report("role %q cannot log in", role)
		case j.Mode != "shared" && login == j.LoginDisabled:
			what := "role %q cannot log in, though its tenant is not suspended"
			if j.LoginDisabled {
				what = "role %q of a suspended tenant can log in"
			}
			found = append(found, Finding{What: fmt.Sprintf(what, role), Access: true})
		}
	}

	var owner, comment, admin string
	var open bool
	err = c.QueryRow(ctx, `SELECT pg_get_userbyid(datdba)::text, has_database_privilege('public', oid, 'CONNECT')
		OR has_database_privilege('public', oid, 'TEMPORARY') OR has_database_privilege('public', oid, 'CREATE'),
		coalesce(shobj_description(oid, 'pg_database'), ''), current_user::text
		FROM pg_database WHERE datname = $1`, db).Scan(&owner, &open, &comment, &admin)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		report("database %q is missing", db)
		return found, nil
	case err != nil:
		return nil, err
	}
	if open {
		repair(fmt.Sprintf("database %q is open to PUBLIC", db), "postgres",
			"REVOKE ALL ON DATABASE "+q(db)+" FROM PUBLIC")
	}
	switch {
	case j.Mode == "shared" && j.OwnerRole != nil && owner != *j.OwnerRole:
		report("database %q belongs to role %q, not %q", db, owner, *j.OwnerRole)
	case j.Mode == "database" && owner != j.Role:
		report("database %q belongs to role %q, not %q", db, owner, j.Role)
	case j.Mode == "schema" && owner != admin &&
		comment != mark("bridge", store.PlacementJob{Placement: store.Placement{AppID: j.AppID}, Service: j.Service}):
		report("database %q, the app's bridge database, belongs to role %q, not to the admin %q: check that it holds no "+
			"other binding's storage", db, owner, admin)
	}
	if j.Mode == "database" {
		holders, err := p.Store.DatabaseHolders(ctx, j.Instance, db, j.BindingID)
		if err != nil {
			return nil, err
		}
		for _, h := range holders {
			if h.Live {
				report("database %q holds the storage of more than one binding: also of app %q (service %q) in %s mode",
					db, h.AppSlug, h.Service, h.Mode)
			}
		}
	}
	if runtime {
		var may bool
		if err := c.QueryRow(ctx, `SELECT has_database_privilege($1::name, $2::text, 'CONNECT')`, j.Role, db).
			Scan(&may); err != nil {
			return nil, err
		}
		if !may {
			repair(fmt.Sprintf("role %q may not connect to database %q", j.Role, db), "postgres",
				"GRANT CONNECT ON DATABASE "+q(db)+" TO "+q(j.Role))
		}
	}
	if j.Mode == "shared" && runtime {
		more, err := p.observeShared(ctx, j, db)
		return append(found, more...), err
	}
	if j.Mode != "schema" || j.Schema == nil {
		return found, nil
	}
	in, err := p.connect(ctx, j.Instance, db)
	if err != nil {
		return nil, err
	}
	defer in.Close(context.WithoutCancel(ctx))
	if err := in.QueryRow(ctx, `SELECT has_schema_privilege('public', 'public', 'USAGE')
		OR has_schema_privilege('public', 'public', 'CREATE')`).Scan(&open); err != nil {
		return nil, err
	}
	if open {
		repair(fmt.Sprintf("schema public of database %q is open to PUBLIC", db), db,
			"REVOKE ALL ON SCHEMA public FROM PUBLIC")
	}
	err = in.QueryRow(ctx, `SELECT pg_get_userbyid(nspowner)::text, has_schema_privilege('public', oid, 'USAGE')
		OR has_schema_privilege('public', oid, 'CREATE') FROM pg_namespace WHERE nspname = $1`, *j.Schema).
		Scan(&owner, &open)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		report("schema %q is missing from database %q", *j.Schema, db)
		return found, nil
	case err != nil:
		return nil, err
	}
	if owner != j.Role {
		report("schema %q belongs to role %q, not %q", *j.Schema, owner, j.Role)
	}
	if open { // the schema's owner, whose privileges the admin has, may revoke
		repair(fmt.Sprintf("schema %q is open to PUBLIC", *j.Schema), db,
			"REVOKE ALL ON SCHEMA "+q(*j.Schema)+" FROM PUBLIC")
	}
	return found, nil
}

// observeShared looks inside a shared database: its runtime role creates nothing in schema public, which is where the
// owner's statements look for functions and operators, and owns nothing anywhere.
func (p *Postgres) observeShared(ctx context.Context, j store.DriftJob, database string) ([]Finding, error) {
	c, err := p.connect(ctx, j.Instance, database)
	if err != nil {
		return nil, err
	}
	defer c.Close(context.WithoutCancel(ctx))
	var found []Finding
	var creates bool
	if err := c.QueryRow(ctx, `SELECT has_schema_privilege($1::name, 'public', 'CREATE')`, j.Role).Scan(&creates); err != nil {
		return nil, err
	}
	if creates {
		found = append(found, Finding{What: fmt.Sprintf("role %q may create in schema public of database %q", j.Role,
			database), Repair: func(ctx context.Context) error {
			c, err := p.connect(ctx, j.Instance, database)
			if err != nil {
				return err
			}
			defer c.Close(context.WithoutCancel(ctx))
			return closePublic(ctx, c, j.Role)
		}})
	}
	rows, err := c.Query(ctx, `SELECT n.nspname || '.' || o.name FROM (
			SELECT pronamespace AS namespace, proname::text AS name, proowner AS owner FROM pg_proc
			UNION ALL SELECT relnamespace, relname::text, relowner FROM pg_class WHERE relkind NOT IN ('i', 'I', 't')
			UNION ALL SELECT oprnamespace, oprname::text, oprowner FROM pg_operator) o
		JOIN pg_namespace n ON n.oid = o.namespace JOIN pg_roles r ON r.oid = o.owner
		WHERE r.rolname = $1 AND n.nspname NOT LIKE 'pg\_%' ORDER BY 1`, j.Role)
	if err != nil {
		return nil, err
	}
	owned, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if n := len(owned); n > 0 {
		found = append(found, Finding{What: fmt.Sprintf("the runtime role %q owns %d objects in database %q (%s): it "+
			"should own none, and the owner may run what it planted; inspect them and drop them", j.Role, n, database,
			strings.Join(owned[:min(n, 5)], ", "))})
	}
	return found, nil
}

// closePublic takes CREATE on schema public away from PUBLIC and the role, and fails if the role keeps it.
func closePublic(ctx context.Context, db *pgx.Conn, role string) error {
	if _, err := db.Exec(ctx, "REVOKE CREATE ON SCHEMA public FROM PUBLIC, "+q(role)); err != nil {
		return err
	}
	var creates bool
	if err := db.QueryRow(ctx, `SELECT has_schema_privilege($1::name, 'public', 'CREATE')`, role).Scan(&creates); err != nil {
		return err
	}
	if creates { // granted by a role the admin does not act as, or through a membership
		return fmt.Errorf("role %q can still create in schema public: revoke that grant", role)
	}
	return nil
}

// Drop removes a retired tenant's schema or database and role. Shared mode keeps the shared database: the app
// already deleted the tenant's rows.
func (p *Postgres) Drop(ctx context.Context, j store.PlacementJob) error {
	if j.DBServerID == nil || j.DatabaseName == nil || j.Mode == "shared" {
		return nil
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
		// never a database that holds other bindings' storage, whatever its name and owner
		holders, err := p.Store.DatabaseHolders(ctx, *j.DBServerID, *j.DatabaseName, j.ID)
		if err != nil {
			return err
		}
		switch {
		case !slices.ContainsFunc(holders, func(h store.Holder) bool { return h.Live }):
			if _, err := c.Exec(ctx, "DROP DATABASE IF EXISTS "+q(*j.DatabaseName)+" WITH (FORCE)"); err != nil {
				return err
			}
		case j.RoleName != nil:
			if err := p.keepSharedDatabase(ctx, c, j, *j.DatabaseName); err != nil {
				return err
			}
		}
	}
	if j.RoleName != nil {
		if _, err := c.Exec(ctx, "DROP ROLE IF EXISTS "+q(*j.RoleName)); err != nil {
			return err
		}
	}
	return nil
}

// nonName is what a slug may hold that an identifier made here does not. "$" is kept: only prefix writes it.
var nonName = regexp.MustCompile(`[^a-z0-9_$]+`)

// maxPrefix leaves a prefix, "_t_" and a tenant's short id within 63 bytes with room to spare.
const maxPrefix = 30

// prefix is what the names of a binding's databases and roles start with: the app's slug, and for a service other
// than "main" also the service, after a "$", which no slug or service name can hold, so that no two services of any
// apps share a name. A long one is cut and marked "$$" and a hash of the whole.
func prefix(j store.PlacementJob) string {
	if j.Service == store.MainService || j.Service == "" {
		return j.AppSlug
	}
	p := j.AppSlug + "$" + j.Service
	if len(p) > maxPrefix {
		sum := sha256.Sum256([]byte(p))
		p = p[:maxPrefix-14] + "$$" + hex.EncodeToString(sum[:6])
	}
	return p
}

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

// databaseName is a database-mode tenant's database, <app>_t_<tenant>. It ends in the tenant's short id instead when
// that is longer than Postgres keeps, so that tenants whose slugs start alike do not get the same database; and after
// the name when it could also be read as something else: a bridge or shared database ("…_bridge", "…_shared"), or
// another app's tenant (a slug that holds "_t_" once "-" is "_", or starts "t_").
func databaseName(j store.PlacementJob) string {
	name := ident(prefix(j), "t", j.TenantSlug)
	cut := len(prefix(j))+len("_t_")+len(j.TenantSlug) > len(name)
	ambiguous := strings.Contains("_"+ident(j.TenantSlug), "_t_") || strings.HasSuffix(name, "_bridge") ||
		strings.HasSuffix(name, "_shared")
	if !cut && !ambiguous {
		return name
	}
	id := shortID(j)
	if keep := 63 - len(id) - 1; cut || len(name) > keep {
		name = name[:min(len(name), keep)]
	}
	return name + "_" + id
}

func q(name string) string { return pgx.Identifier{name}.Sanitize() }

// lit quotes a string literal for statements that take no parameters (CREATE ROLE … PASSWORD).
func lit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// connect opens a connection of the admin role to a database of a registered server, bounded by the lock, statement
// and idle-transaction timeouts above. They are set once connected rather than as start-up parameters, which a
// connection pooler in front of the server may refuse.
func (p *Postgres) connect(ctx context.Context, server uuid.UUID, db string) (*pgx.Conn, error) {
	dsn, err := p.Store.DBServerAdminURL(ctx, store.Scope{Operator: true}, p.Keys, server)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return nil, err
	}
	u.Path = "/" + db
	config, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, fmt.Errorf("connect to database server as admin (%s): %w", db, err)
	}
	config.Tracer = p.tracer
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(cctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect to database server as admin (%s): %w", db, err)
	}
	statement := p.StatementTimeout
	if statement <= 0 {
		statement = statementTimeout
	}
	if _, err := conn.Exec(cctx, fmt.Sprintf(
		"SET lock_timeout = %d; SET statement_timeout = %d; SET idle_in_transaction_session_timeout = %d",
		lockTimeout.Milliseconds(), statement.Milliseconds(), idleInTransaction.Milliseconds())); err != nil {
		conn.Close(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("set the timeouts of the connection to database server (%s): %w", db, err)
	}
	return conn, nil
}

// driftConns are the admin connections a round's drift checks share, one per instance.
type driftConns map[uuid.UUID]*pgx.Conn

type driftConnsKey struct{}

// sharingDriftConns has the drift checks made with the context it returns connect once to each instance; close ends
// those connections.
func sharingDriftConns(ctx context.Context) (shared context.Context, close func()) {
	conns := driftConns{}
	return context.WithValue(ctx, driftConnsKey{}, conns), func() {
		for _, c := range conns {
			c.Close(context.WithoutCancel(ctx))
		}
		clear(conns)
	}
}

// observer is the admin connection to an instance that a drift check looks through, and what to call when done.
func (p *Postgres) observer(ctx context.Context, instance uuid.UUID) (*pgx.Conn, func(), error) {
	conns, shared := ctx.Value(driftConnsKey{}).(driftConns)
	if c := conns[instance]; c != nil {
		if !c.IsClosed() && c.Ping(ctx) == nil {
			return c, func() {}, nil
		}
		c.Close(context.WithoutCancel(ctx))
		delete(conns, instance)
	}
	c, err := p.connect(ctx, instance, "postgres")
	if err != nil {
		return nil, nil, err
	}
	if shared {
		conns[instance] = c
		return c, func() {}, nil
	}
	return c, func() { c.Close(context.WithoutCancel(ctx)) }, nil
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
// pg_database_owner, which owns the database's public schema. Matura makes them members of no other role. A role made
// here gets comment, when given, in the same transaction.
func ensureRole(ctx context.Context, c *pgx.Conn, role, pw, comment string) error {
	clause, err := passwordClause(pw)
	if err != nil {
		return err
	}
	var privileged bool
	err = c.QueryRow(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = $1`, role).Scan(&privileged)
	stmt := "ALTER ROLE " + q(role) + " LOGIN NOCREATEDB NOCREATEROLE INHERIT " + clause
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		stmt = "CREATE ROLE " + q(role) + " LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS INHERIT " + clause
		if comment != "" {
			return pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, stmt); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, "COMMENT ON ROLE "+q(role)+" IS "+lit(comment))
				return err
			})
		}
	case err != nil:
		return err
	case privileged:
		return fmt.Errorf("role %q already exists and is a superuser or bypasses row-level security", role)
	}
	_, err = c.Exec(ctx, stmt)
	return err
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

// ensureDatabase creates db, owned by owner, and closes it to PUBLIC. One that exists is taken over, as left by an
// earlier attempt, only when owner owns it: another role's database is another tenant's or app's. (The bridge database,
// which the admin owns, has ensureBridge.)
func ensureDatabase(ctx context.Context, c *pgx.Conn, db, owner string) error {
	var current string
	err := c.QueryRow(ctx, `SELECT pg_get_userbyid(datdba)::text FROM pg_database WHERE datname = $1`, db).Scan(&current)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// the admin must be a member of the owner role to give it a database (Postgres 16 rule)
		if err := actAs(ctx, c, owner); err != nil {
			return err
		}
		if _, err := c.Exec(ctx, "CREATE DATABASE "+q(db)+" OWNER "+q(owner)); err != nil {
			return err
		}
	case err != nil:
		return err
	case current != owner:
		return fmt.Errorf("database %q already exists and belongs to role %q, not %q", db, current, owner)
	}
	// every time: an earlier attempt may have stopped between creating the database and this
	_, err = c.Exec(ctx, "REVOKE ALL ON DATABASE "+q(db)+" FROM PUBLIC")
	return err
}
