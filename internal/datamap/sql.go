// SPDX-License-Identifier: Apache-2.0

package datamap

// This is the only file of the package that holds SQL text (ADR 0012 §3.7; sql_test.go keeps it so). Identifiers
// reach a statement only through quote, and only after Compile found them in the catalogue. Values never reach a
// statement's text: the organisation's id, prefixes, keep lists and settings are bound parameters.

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// quote is the one function that turns names into SQL: each part double-quoted, inner quotes doubled.
func quote(parts ...string) string { return pgx.Identifier(parts).Sanitize() }

// Catalogue queries (ADR 0012 §4.2). Every login can read these catalogues.
const (
	sqlLogin = `SELECT current_user::text, r.rolsuper, r.rolbypassrls, current_database()::text
		FROM pg_roles r WHERE r.rolname = current_user`

	sqlSchemas = `SELECT n.nspname::text, has_schema_privilege(n.oid, 'USAGE')
		FROM pg_namespace n WHERE n.nspname = ANY($1::text[])`

	sqlRelations = `SELECT c.oid, n.nspname::text, c.relname::text, c.relkind::text, c.relispartition,
			c.relpersistence = 't', c.relrowsecurity, c.relforcerowsecurity,
			(SELECT count(*) FROM pg_policy p WHERE p.polrelid = c.oid)::int,
			pg_has_role(current_user, c.relowner, 'USAGE'),
			EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid
				AND d.refclassid = 'pg_extension'::regclass AND d.deptype = 'e'),
			has_table_privilege(c.oid, 'SELECT'),
			coalesce((SELECT md5(string_agg(p.polname || ':' || p.polcmd::text || ':' || p.polpermissive::text || ':' ||
					p.polroles::text || ':' || coalesce(p.polqual::text, '') || ':' ||
					coalesce(p.polwithcheck::text, ''), ';' ORDER BY p.polname))
				FROM pg_policy p WHERE p.polrelid = c.oid), '')
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = ANY($1::text[]) AND c.relkind IN ('r', 'p', 'v', 'm', 'f')`

	sqlColumns = `SELECT a.attrelid, a.attnum, a.attname::text, a.attnotnull, format_type(a.atttypid, a.atttypmod),
			CASE WHEN bt.typname = 'uuid' THEN 'uuid'
				WHEN bt.typcategory = 'S' THEN 'text'
				WHEN bt.typname IN ('int2', 'int4', 'int8') THEN 'integer'
				ELSE bt.typname::text END,
			has_column_privilege(a.attrelid, a.attnum, 'SELECT')
		FROM pg_attribute a
		JOIN pg_type t ON t.oid = a.atttypid
		JOIN pg_type bt ON bt.oid = CASE WHEN t.typtype = 'd' THEN t.typbasetype ELSE t.oid END
		WHERE a.attrelid = ANY($1::oid[]) AND a.attnum > 0 AND NOT a.attisdropped`

	sqlConstraints = `SELECT con.conname::text, con.contype::text, con.conrelid, con.confrelid, con.conkey,
			coalesce(con.confkey, '{}'::int2[]), con.confdeltype::text, n.nspname::text, c.relname::text
		FROM pg_constraint con
		JOIN pg_class c ON c.oid = con.conrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE con.conparentid = 0 AND ((con.contype IN ('p', 'u') AND con.conrelid = ANY($1::oid[]))
			OR (con.contype = 'f' AND (con.conrelid = ANY($1::oid[]) OR con.confrelid = ANY($1::oid[]))))`

	sqlIndexes = `SELECT i.indrelid, i.indisunique, i.indisprimary, i.indpred IS NOT NULL OR i.indexprs IS NOT NULL,
			(i.indkey::int2[])[0:i.indnkeyatts - 1]
		FROM pg_index i WHERE i.indrelid = ANY($1::oid[]) AND i.indisvalid`

	// columns of other tables that the policies of mapped tables read: Postgres checks the counting login's
	// privileges on them (ADR 0012, build notes)
	sqlPolicyColumns = `SELECT p.polrelid, p.polname::text, n.nspname::text, c.relname::text, a.attname::text,
			has_column_privilege(d.refobjid, d.refobjsubid::int2, 'SELECT'), has_schema_privilege(n.oid, 'USAGE')
		FROM pg_policy p
		JOIN pg_depend d ON d.classid = 'pg_policy'::regclass AND d.objid = p.oid
			AND d.refclassid = 'pg_class'::regclass AND d.refobjsubid > 0
		JOIN pg_class c ON c.oid = d.refobjid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = d.refobjid AND a.attnum = d.refobjsubid
		WHERE p.polrelid = ANY($1::oid[]) AND d.refobjid <> p.polrelid`

	// functions the policies of mapped tables call, other than Postgres's own
	sqlPolicyFunctions = `SELECT DISTINCT p.polrelid, pr.proname::text, pr.prosecdef
		FROM pg_policy p
		JOIN pg_depend d ON d.classid = 'pg_policy'::regclass AND d.objid = p.oid
			AND d.refclassid = 'pg_proc'::regclass
		JOIN pg_proc pr ON pr.oid = d.refobjid
		WHERE p.polrelid = ANY($1::oid[]) AND pr.pronamespace <> 'pg_catalog'::regnamespace`
)

// Settings of every transaction (ADR 0012 §4.4, "session" and "limits"). Both name and value are parameters.
const sqlSetConfig = `SELECT set_config($1, $2, true)`

// argKind is what a statement's parameter is filled with when it runs.
type argKind int

const (
	argTenant  argKind = iota // the organisation's id, canonical lower-case text
	argExact                  // starts_with.before + id
	argPattern                // LIKE pattern: escaped(before + id + separator) + '%'
	argKeep                   // the keep values, text[]
	argBefore                 // LIKE pattern: escaped(before) + '%'
)

// stmt is one statement and how to fill its parameters.
type stmt struct {
	SQL  string
	args []argSpec
}

type argSpec struct {
	kind      argKind
	before    string
	separator string
	keep      []string
}

// values are the statement's parameters for an organisation.
func (s stmt) values(tenant string) []any {
	out := make([]any, len(s.args))
	for i, a := range s.args {
		switch a.kind {
		case argTenant:
			out[i] = tenant
		case argExact:
			out[i] = a.before + tenant
		case argPattern:
			out[i] = likeEscape(a.before+tenant+a.separator) + "%"
		case argKeep:
			out[i] = a.keep
		case argBefore:
			out[i] = likeEscape(a.before) + "%"
		}
	}
	return out
}

// likeEscape escapes the LIKE wildcards with '!'. The escape character is '!' and not '\' so that the statement means
// the same whatever standard_conforming_strings says; neither a prefix nor an id can hold '!'.
func likeEscape(s string) string {
	return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(s)
}

// builder writes one statement, numbering its parameters.
type builder struct {
	args []argSpec
}

func (b *builder) param(a argSpec) string {
	b.args = append(b.args, a)
	return fmt.Sprintf("$%d", len(b.args))
}

// tenantParam is the organisation's id, cast to the family of the map's organisation columns. A statement uses it as
// one parameter: Postgres deduces one type per parameter.
func (b *builder) tenantParam(family string) string {
	for i, a := range b.args {
		if a.kind == argTenant {
			return fmt.Sprintf("$%d::%s", i+1, family)
		}
	}
	return b.param(argSpec{kind: argTenant}) + "::" + family
}

// alias is the name of a table at a depth of a chain: t0 is the table counted, t1 its parent, and so on.
func alias(depth int) string { return fmt.Sprintf("t%d", depth) }

// pred is the organisation's condition on the table at depth (ADR 0012 §4.4): direct, prefix, or EXISTS on the
// parent, recursively until a direct or prefix form. Every chain ends in a parameter: Compile refuses one that does
// not, and this function cannot write one that does not.
func (b *builder) pred(chain []link, family string, depth int) string {
	l := chain[depth]
	col := alias(depth) + "." + quote(l.column)
	switch l.form {
	case FormDirect:
		return col + " = " + b.tenantParam(family)
	case FormPrefix:
		exact := b.param(argSpec{kind: argExact, before: l.before})
		pattern := b.param(argSpec{kind: argPattern, before: l.before, separator: l.separator})
		return "(" + col + " = " + exact + " OR " + col + " LIKE " + pattern + " ESCAPE '!')"
	case FormParent:
		parent := chain[depth+1]
		return "EXISTS (SELECT 1 FROM " + quote(parent.schema, parent.table) + " AS " + alias(depth+1) + " WHERE " +
			alias(depth+1) + "." + quote(l.parentColumn) + " = " + col + " AND " + b.pred(chain, family, depth+1) + ")"
	}
	panic("datamap: a chain that ends in no organisation condition")
}

// countStmt counts the organisation's rows of a mapped table, and among them those its keep rule leaves.
func countStmt(chain []link, family string, keep *Keep) stmt {
	var b builder
	where := b.pred(chain, family, 0)
	kept := "0::bigint"
	if keep != nil {
		k := alias(0) + "." + quote(keep.Column)
		kept = "count(*) FILTER (WHERE " + k + " IS NOT NULL AND " + k + "::text = ANY(" +
			b.param(argSpec{kind: argKeep, keep: keep.In}) + "::text[]))"
	}
	return stmt{SQL: "SELECT count(*), " + kept + " FROM " + quote(chain[0].schema, chain[0].table) + " AS " +
		alias(0) + " WHERE " + where, args: b.args}
}

// proveStmt says whether a session sees at least one row of the organisation in a mapped table: 1 or 0, stopping at
// the first row.
func proveStmt(chain []link, family string) stmt {
	var b builder
	where := b.pred(chain, family, 0)
	return stmt{SQL: "SELECT count(*) FROM (SELECT 1 FROM " + quote(chain[0].schema, chain[0].table) + " AS " +
		alias(0) + " WHERE " + where + " LIMIT 1) AS s", args: b.args}
}

// sharedProveStmt is proveStmt for a shared table that names the organisation.
func sharedProveStmt(schema, table, column, family string) stmt {
	var b builder
	return stmt{SQL: "SELECT count(*) FROM (SELECT 1 FROM " + quote(schema, table) + " AS " + alias(0) + " WHERE " +
		alias(0) + "." + quote(column) + " = " + b.tenantParam(family) + " LIMIT 1) AS s", args: b.args}
}

// sharedStmt counts the rows of a shared table that name the organisation (its tombstone).
func sharedStmt(schema, table, column, family string) stmt {
	var b builder
	return stmt{SQL: "SELECT count(*), count(*) FROM " + quote(schema, table) + " AS " + alias(0) + " WHERE " +
		alias(0) + "." + quote(column) + " = " + b.tenantParam(family), args: b.args}
}

// Contract tables (ADR 0012 §4.7). Their organisation columns are always uuid.

func contractStmt(schema, table string) stmt {
	var b builder
	col := "tenant_id"
	if table == "matura_tenant" {
		col = "id"
	}
	return stmt{SQL: "SELECT count(*) FROM " + quote(schema, table) + " AS " + alias(0) + " WHERE " + alias(0) + "." +
		quote(col) + " = " + b.tenantParam(TypeUUID), args: b.args}
}

// contractUsersStmt counts the people of the organisation that no other organisation has.
func contractUsersStmt(schema string) stmt {
	var b builder
	id := b.tenantParam(TypeUUID)
	m := quote(schema, "matura_membership")
	return stmt{SQL: "SELECT count(*) FROM " + quote(schema, "matura_user") + " AS t0 WHERE EXISTS (SELECT 1 FROM " +
		m + " AS t1 WHERE t1.\"user_id\" = t0.\"id\" AND t1.\"tenant_id\" = " + id + ") AND NOT EXISTS (SELECT 1 FROM " +
		m + " AS t2 WHERE t2.\"user_id\" = t0.\"id\" AND t2.\"tenant_id\" <> " + id + ")", args: b.args}
}

// Grants (ADR 0012 §4.6): statements the engine prints for a person to run, and never runs itself.

func grantRoleSQL(role string) string {
	return "CREATE ROLE " + quote(role) + " LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS " +
		"NOINHERIT CONNECTION LIMIT 2;"
}

func grantPasswordSQL(role string) string {
	return "-- ALTER ROLE " + quote(role) + " PASSWORD '…';  -- set it yourself, and register the login with Matura"
}

func grantConnectSQL(database, role string) string {
	if database == "" {
		return "-- GRANT CONNECT ON DATABASE your_database TO " + quote(role) + ";  -- when PUBLIC may not connect"
	}
	return "GRANT CONNECT ON DATABASE " + quote(database) + " TO " + quote(role) + ";"
}

func grantUsageSQL(schema, role string) string {
	return "GRANT USAGE ON SCHEMA " + quote(schema) + " TO " + quote(role) + ";"
}

func grantSelectSQL(schema, table string, columns []string, role string) string {
	if columns == nil {
		return "GRANT SELECT ON TABLE " + quote(schema, table) + " TO " + quote(role) + ";"
	}
	q := make([]string, len(columns))
	for i, c := range columns {
		q[i] = quote(c)
	}
	return "GRANT SELECT (" + strings.Join(q, ", ") + ") ON TABLE " + quote(schema, table) + " TO " + quote(role) + ";"
}

func grantDeleteSQL(schema, table, role string) string {
	return "GRANT DELETE ON TABLE " + quote(schema, table) + " TO " + quote(role) + ";"
}

// Isolation checks (ADR 0012 §8, package V4). Everything here reads: catalogue questions about a named role, and
// counts that name the organisation's column and the links the map declares. A count that looks for rows of other
// organisations stops at isolationCap rows: the answer is "none" or "at least that many", never a list.

// isolationCap is how many rows a leak count looks at before it stops.
const isolationCap = 1000

const (
	// sqlRuntimeRole says what the runtime role is: its own attributes and those of roles it belongs to. The
	// attributes themselves are not inherited, but a member can SET ROLE to a role that has them.
	sqlRuntimeRole = `SELECT r.oid, r.rolsuper, r.rolbypassrls,
			EXISTS (SELECT 1 FROM pg_roles s WHERE s.rolsuper AND s.oid <> r.oid AND pg_has_role(r.oid, s.oid, 'MEMBER')),
			EXISTS (SELECT 1 FROM pg_roles s WHERE s.rolbypassrls AND s.oid <> r.oid
				AND pg_has_role(r.oid, s.oid, 'MEMBER'))
		FROM pg_roles r WHERE r.rolname = $1`

	// sqlRuntimePolicies lists the policies of the tables the database is to protect that govern reading (commands
	// SELECT and ALL): whether each lets rows be read (permissive) or narrows them (restrictive), whether it applies to
	// the runtime role and to the check login (PUBLIC, or a role whose privileges the role has, as Postgres decides),
	// and whether its condition looks at the role itself, which no check from another login can show.
	sqlRuntimePolicies = `SELECT p.polrelid, p.polname::text, p.polpermissive,
			EXISTS (SELECT 1 FROM unnest(p.polroles) r WHERE r = 0 OR pg_has_role($1::oid, r, 'USAGE')),
			EXISTS (SELECT 1 FROM unnest(p.polroles) r WHERE r = 0 OR pg_has_role(current_user, r, 'USAGE')),
			coalesce(pg_get_expr(p.polqual, p.polrelid), '') ~* $3
		FROM pg_policy p WHERE p.polrelid = ANY($2::oid[]) AND p.polcmd IN ('r', '*')
		ORDER BY p.polrelid, p.polname`

	// roleCondition finds a policy condition that reads who the session is.
	roleCondition = `\m(current_user|session_user|current_role|pg_has_role|has_[a-z_]*privilege)\M|current_setting\(\s*'role'`

	// sqlRuntimeOwns lists the tables the runtime role owns, or is a member of the owner of.
	sqlRuntimeOwns = `SELECT c.oid FROM pg_class c
		WHERE c.oid = ANY($2::oid[]) AND pg_has_role($1::oid, c.relowner, 'MEMBER')`
)

// isoVisibleStmt counts the rows a session sees in a table, up to the cap.
func isoVisibleStmt(schema, table string) stmt {
	return stmt{SQL: "SELECT count(*) FROM (SELECT 1 FROM " + quote(schema, table) + " AS t0 LIMIT " +
		fmt.Sprint(isolationCap) + ") AS s"}
}

// isoOwnStmt counts the rows of the organisation that a session sees, up to the cap.
func isoOwnStmt(chain []link, family string) stmt {
	var b builder
	where := b.pred(chain, family, 0)
	return stmt{SQL: "SELECT count(*) FROM (SELECT 1 FROM " + quote(chain[0].schema, chain[0].table) + " AS t0 WHERE " +
		where + " LIMIT " + fmt.Sprint(isolationCap) + ") AS s", args: b.args}
}

// isoOtherStmt counts the rows a session sees that are another organisation's, up to the cap. A direct table's row
// with no organisation is not counted here (isoNullVisibleStmt does); in the other forms a row that the chain does not
// tie to the organisation counts.
func isoOtherStmt(chain []link, family string) stmt {
	var b builder
	var where string
	if chain[0].form == FormDirect {
		col := alias(0) + "." + quote(chain[0].column)
		where = col + " IS NOT NULL AND " + col + " <> " + b.tenantParam(family)
	} else {
		where = "NOT coalesce(" + b.pred(chain, family, 0) + ", false)"
	}
	return stmt{SQL: "SELECT count(*) FROM (SELECT 1 FROM " + quote(chain[0].schema, chain[0].table) + " AS t0 WHERE " +
		where + " LIMIT " + fmt.Sprint(isolationCap) + ") AS s", args: b.args}
}

// isoNullVisibleStmt counts rows with no organisation that a session sees.
func isoNullVisibleStmt(l link) stmt {
	return stmt{SQL: "SELECT count(*) FROM (SELECT 1 FROM " + quote(l.schema, l.table) + " AS t0 WHERE t0." +
		quote(l.column) + " IS NULL LIMIT " + fmt.Sprint(isolationCap) + ") AS s"}
}

// capped counts the rows a SELECT 1 … finds, up to the cap: the quality counts stop there, as the leak counts do, so
// that a large table costs one bounded scan and not a full count.
func capped(from string) string {
	return "SELECT count(*) FROM (SELECT 1 FROM " + from + " LIMIT " + fmt.Sprint(isolationCap) + ") AS s"
}

// isoNullStmt counts the rows whose organisation (or link) column is null, up to the cap.
func isoNullStmt(l link) stmt {
	return stmt{SQL: capped(quote(l.schema, l.table) + " AS t0 WHERE t0." + quote(l.column) + " IS NULL")}
}

// isoUnknownStmt counts rows whose organisation is not one of Matura's contract table matura_tenant, up to the cap.
func isoUnknownStmt(l link, contractSchema string) stmt {
	return stmt{SQL: capped(quote(l.schema, l.table) + " AS t0 WHERE t0." + quote(l.column) +
		" IS NOT NULL AND NOT EXISTS (SELECT 1 FROM " + quote(contractSchema, "matura_tenant") +
		" AS t1 WHERE t1.\"id\"::text = t0." + quote(l.column) + "::text)")}
}

// isoOrphanSoftStmt counts rows of a soft-linked table whose parent is missing, up to the cap.
func isoOrphanSoftStmt(child, parent link) stmt {
	return stmt{SQL: capped(quote(child.schema, child.table) + " AS t0 WHERE t0." +
		quote(child.column) + " IS NOT NULL AND NOT EXISTS (SELECT 1 FROM " + quote(parent.schema, parent.table) +
		" AS t1 WHERE t1." + quote(child.parentColumn) + " = t0." + quote(child.column) + ")")}
}

// isoOrphanPrefixStmt counts rows of a prefix table whose value does not start with the form's fixed part, up to the
// cap.
func isoOrphanPrefixStmt(l link) stmt {
	var b builder
	pattern := b.param(argSpec{kind: argBefore, before: l.before})
	return stmt{SQL: capped(quote(l.schema, l.table) + " AS t0 WHERE t0." + quote(l.column) +
		" IS NOT NULL AND NOT (t0." + quote(l.column) + " LIKE " + pattern + " ESCAPE '!')"), args: b.args}
}

// isoCrossStmt counts the rows of a table that has its own organisation column and a foreign key to another such
// table, where the two name different organisations, up to the cap.
func isoCrossStmt(child link, fkColumn string, parent link, parentColumn string) stmt {
	return stmt{SQL: capped(quote(child.schema, child.table) + " AS t0 WHERE t0." + quote(child.column) +
		" IS NOT NULL AND EXISTS (SELECT 1 FROM " + quote(parent.schema, parent.table) + " AS t1 WHERE t1." +
		quote(parentColumn) + " = t0." + quote(fkColumn) + " AND t1." + quote(parent.column) + " IS NOT NULL AND t1." +
		quote(parent.column) + " <> t0." + quote(child.column) + ")")}
}
