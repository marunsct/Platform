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
			has_table_privilege(c.oid, 'SELECT'), has_table_privilege(c.oid, 'DELETE'),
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
			has_column_privilege(a.attrelid, a.attnum, 'SELECT'), has_column_privilege(a.attrelid, a.attnum, 'UPDATE')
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

	// the tables whose rows a statement on one of the relations reaches too, at any depth: its partitions, and the
	// tables that inherit from it, in whatever schema
	sqlParts = `WITH RECURSIVE parts(root, part) AS (
			SELECT i.inhparent, i.inhrelid FROM pg_inherits i WHERE i.inhparent = ANY($1::oid[])
			UNION SELECT p.root, i.inhrelid FROM parts p JOIN pg_inherits i ON i.inhparent = p.part)
		SELECT p.root, p.part, n.nspname::text, c.relname::text, c.relispartition
		FROM parts p JOIN pg_class c ON c.oid = p.part JOIN pg_namespace n ON n.oid = c.relnamespace`

	// foreign keys with an action on delete that point at one of those parts itself, not through a key to the whole
	sqlPartKeys = `SELECT con.confrelid, con.conname::text, con.confdeltype::text, n.nspname::text, c.relname::text
		FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE con.contype = 'f' AND con.conparentid = 0 AND con.confdeltype IN ('c', 'n', 'd')
			AND con.confrelid = ANY($1::oid[])`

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
	argLimit                  // the rows of one batch of a deletion
	argPerson                 // the erased person's Matura user id, canonical lower-case text (W11)
)

// stmt is one statement and how to fill its parameters.
type stmt struct {
	SQL  string
	args []argSpec
	// cond is the organisation's condition of a DELETE, which the statement holds twice: in the sub-select that picks
	// the batch and in the outer WHERE (tests check both).
	cond string
}

type argSpec struct {
	kind      argKind
	before    string
	separator string
	keep      []string
	limit     int64 // argLimit: the statement's own limit; zero takes the size of a batch
}

// values are the statement's parameters for an organisation.
func (s stmt) values(tenant string) []any { return s.bind(tenant, 0) }

// bind is values for a statement that also takes the size of a batch.
func (s stmt) bind(tenant string, limit int64) []any { return s.bindAll(tenant, "", limit) }

// bindAll is values for a statement that also names a person (erasing one, W11). A statement that names a person
// cannot be given none: an empty id is bound as it is, and the cast to the person's type refuses it.
func (s stmt) bindAll(tenant, person string, limit int64) []any {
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
		case argLimit:
			out[i] = limit
			if a.limit > 0 {
				out[i] = a.limit
			}
		case argPerson:
			out[i] = person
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
	// as is the letter of the aliases pred writes: "t" when empty. A statement that names two chains (the cascade
	// guard) writes the second with another letter.
	as string
}

// alias is the builder's name of the table at a depth of a chain.
func (b *builder) alias(depth int) string {
	if b.as == "" {
		return alias(depth)
	}
	return fmt.Sprintf("%s%d", b.as, depth)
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
	col := b.alias(depth) + "." + quote(l.column)
	switch l.form {
	case FormDirect:
		return col + " = " + b.tenantParam(family)
	case FormPrefix:
		exact := b.param(argSpec{kind: argExact, before: l.before})
		pattern := b.param(argSpec{kind: argPattern, before: l.before, separator: l.separator})
		return "(" + col + " = " + exact + " OR " + col + " LIKE " + pattern + " ESCAPE '!')"
	case FormParent:
		parent := chain[depth+1]
		return "EXISTS (SELECT 1 FROM " + quote(parent.schema, parent.table) + " AS " + b.alias(depth+1) + " WHERE " +
			b.alias(depth+1) + "." + quote(l.parentColumn) + " = " + col + " AND " + b.pred(chain, family, depth+1) + ")"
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

// countToStmt is countStmt for a table without a keep rule that stops at a number of rows.
func countToStmt(chain []link, family string, limit int64) stmt {
	var b builder
	where := b.pred(chain, family, 0)
	return stmt{SQL: "SELECT count(*), 0::bigint FROM (SELECT 1 FROM " + quote(chain[0].schema, chain[0].table) +
		" AS " + alias(0) + " WHERE " + where + " LIMIT " + b.param(argSpec{kind: argLimit, limit: limit}) + ") AS s", args: b.args}
}

// folderStmt lists the distinct values of a column in the organisation's rows that a deletion removes (the rows its keep
// rule keeps are left out), for the agent, which removes the folders and files named by them before the rows go.
func folderStmt(chain []link, family string, keep *Keep, column string) stmt {
	var b builder
	cond := b.pred(chain, family, 0) + b.keepOut(keep)
	col := alias(0) + "." + quote(column)
	return stmt{SQL: "SELECT DISTINCT " + col + "::text FROM " + quote(chain[0].schema, chain[0].table) + " AS " +
		alias(0) + " WHERE " + cond + " AND " + col + " IS NOT NULL", args: b.args}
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

// Deletion (ADR 0012 §4.4 and §4.5, package W5). Every DELETE names the organisation twice: in the sub-select that
// picks the batch and in the outer WHERE, so that a row that does not satisfy the organisation's condition at the
// moment it is deleted is not deleted, whatever the sub-select returned. Nothing relies on ON DELETE CASCADE.

// lockSpace is the first key of the advisory lock a deletion holds for an organisation: (hashtext('matura.data'),
// hashtext(<tenant id>)), so that two engines never delete for one organisation in one database at once.
const lockSpace = "matura.data"

const (
	sqlTryLock = `SELECT pg_try_advisory_lock(hashtext($1), hashtext($2))`
	sqlUnlock  = `SELECT pg_advisory_unlock(hashtext($1), hashtext($2))`
)

// keepOut is the condition that leaves the rows a keep rule keeps: the complement of what countStmt counts as kept.
func (b *builder) keepOut(keep *Keep) string {
	if keep == nil {
		return ""
	}
	k := b.alias(0) + "." + quote(keep.Column)
	return " AND (" + k + " IS NULL OR NOT (" + k + "::text = ANY(" + b.param(argSpec{kind: argKeep, keep: keep.In}) +
		"::text[])))"
}

// deleteStmt deletes one batch of the organisation's rows of a mapped table, leaving what its keep rule keeps. The
// batch is picked by the table's key (its primary key, or a unique key on NOT NULL columns), or by ctid when it has
// none (pickBatch); the condition is written once and appears in the sub-select and in the outer WHERE with the same parameters.
func deleteStmt(chain []link, family string, keep *Keep, key []string) stmt {
	var b builder
	cond := "(" + b.pred(chain, family, 0) + b.keepOut(keep) + ")"
	limit := b.param(argSpec{kind: argLimit})
	t := quote(chain[0].schema, chain[0].table)
	return stmt{SQL: "DELETE FROM " + t + " AS t0 WHERE " + pickBatch(t, chain[0].parts, key, cond, limit) + " AND " +
		cond, args: b.args, cond: cond}
}

// pickBatch is the part of a DELETE or UPDATE that picks at most limit rows that satisfy cond, by key or by ctid. A
// ctid names a row of one relation only: for a table that keeps rows in several (parts), a row is named by its
// relation and its ctid.
func pickBatch(table string, parts bool, key []string, cond, limit string) string {
	if len(key) == 0 && parts {
		return "(t0.tableoid, t0.ctid) IN (SELECT t0.tableoid, t0.ctid FROM " + table + " AS t0 WHERE " + cond +
			" LIMIT " + limit + ")"
	}
	if len(key) == 0 {
		return "t0.ctid = ANY (ARRAY(SELECT t0.ctid FROM " + table + " AS t0 WHERE " + cond + " LIMIT " + limit + "))"
	}
	cols := make([]string, len(key))
	for i, k := range key {
		cols[i] = "t0." + quote(k)
	}
	list := strings.Join(cols, ", ")
	lhs := list
	if len(key) > 1 {
		lhs = "(" + list + ")"
	}
	return lhs + " IN (SELECT " + list + " FROM " + table + " AS t0 WHERE " + cond + " LIMIT " + limit + ")"
}

// contractDeleteStmt deletes one batch of the organisation's rows of matura_role_grant or matura_workspace.
func contractDeleteStmt(schema, table string) stmt {
	var b builder
	cond := "(t0.\"tenant_id\" = " + b.tenantParam(TypeUUID) + ")"
	limit := b.param(argSpec{kind: argLimit})
	t := quote(schema, table)
	return stmt{SQL: "DELETE FROM " + t + " AS t0 WHERE " + pickBatch(t, false, []string{"id"}, cond, limit) + " AND " +
		cond, args: b.args, cond: cond}
}

// contractMembersDeleteStmt deletes one batch of the organisation's memberships and, in the same statement, the people
// they named who are a member of no other organisation (ADR 0012 §4.7): the foreign key from matura_membership to
// matura_user holds at the end of the statement, and the people deleted are only those a membership of this
// organisation named. It answers two numbers: memberships deleted, people deleted. Without matura_user it deletes
// memberships only and answers 0 people.
func contractMembersDeleteStmt(schema string, users bool) stmt {
	var b builder
	id := b.tenantParam(TypeUUID)
	cond := "(t0.\"tenant_id\" = " + id + ")"
	limit := b.param(argSpec{kind: argLimit})
	m := quote(schema, "matura_membership")
	gone := "DELETE FROM " + m + " AS t0 WHERE " + pickBatch(m, false, []string{"tenant_id", "user_id"}, cond,
		limit) + " AND " + cond + " RETURNING t0.\"user_id\""
	if !users {
		return stmt{SQL: "WITH gone AS (" + gone + ") SELECT (SELECT count(*) FROM gone), 0::bigint", args: b.args,
			cond: cond}
	}
	return stmt{SQL: "WITH gone AS (" + gone + "), people AS (DELETE FROM " + quote(schema, "matura_user") +
		" AS t1 WHERE t1.\"id\" IN (SELECT gone.\"user_id\" FROM gone) AND NOT EXISTS (SELECT 1 FROM " + m +
		" AS t2 WHERE t2.\"user_id\" = t1.\"id\" AND t2.\"tenant_id\" <> " + id + ") RETURNING 1) " +
		"SELECT (SELECT count(*) FROM gone), (SELECT count(*) FROM people)", args: b.args, cond: cond}
}

// crossRefStmt is the cascade guard: whether a row of the referencing table (aliases c…) that is not the
// organisation's points, by a foreign key that cascades or sets null or a default, at one of the organisation's rows
// of the referenced table (aliases t…). Deleting that row would change the other row, which may be another
// organisation's, and cascades are not covered by row-level security. 1 or 0, stopping at the first row.
func crossRefStmt(child []link, fkCols []string, parent []link, refCols []string, family string) stmt {
	var b builder
	parentCond := b.pred(parent, family, 0)
	b.as = "c"
	childCond := b.pred(child, family, 0)
	on := make([]string, len(fkCols))
	for i := range fkCols {
		on[i] = "t0." + quote(refCols[i]) + " = c0." + quote(fkCols[i])
	}
	return stmt{SQL: "SELECT count(*) FROM (SELECT 1 FROM " + quote(child[0].schema, child[0].table) +
		" AS c0 WHERE EXISTS (SELECT 1 FROM " + quote(parent[0].schema, parent[0].table) + " AS t0 WHERE " +
		strings.Join(on, " AND ") + " AND " + parentCond + ") AND NOT coalesce(" + childCond + ", false) LIMIT 1) AS s",
		args: b.args}
}

// Erasing a person (ADR 0012 §23, package W11). Every DELETE and UPDATE of a mapped table names the organisation and
// the person twice: in the sub-select that picks the batch and in the outer WHERE. A shared table's row of a person (a
// table of people) is only ever cleared, never deleted, and names the person alone: it is nobody's organisation's.

// personRef is how the statements of one map name a person: the column of the table at depth 0, and either the type
// family Matura's user id is bound as, or the app's table of people through which the column's value is the person's.
type personRef struct {
	column string // the person column of the table erased
	family string // the family Matura's user id is bound as (people.type)
	// the app's table of people, when the person column holds its id: schema and table, its id column and the column
	// that holds Matura's user id
	schema, table, id, maturaID string
}

// personParam is the person's id, cast to the family of the people id: one parameter per statement.
func (b *builder) personParam(family string) string {
	for i, a := range b.args {
		if a.kind == argPerson {
			return fmt.Sprintf("$%d::%s", i+1, family)
		}
	}
	return b.param(argSpec{kind: argPerson}) + "::" + family
}

// personPred is the person's condition on the table at depth 0: its person column names the person, directly or
// through the app's table of people (alias p0).
func (b *builder) personPred(ref personRef) string {
	col := alias(0) + "." + quote(ref.column)
	if ref.table == "" {
		return col + " = " + b.personParam(ref.family)
	}
	return "EXISTS (SELECT 1 FROM " + quote(ref.schema, ref.table) + " AS p0 WHERE p0." + quote(ref.id) + " = " + col +
		" AND p0." + quote(ref.maturaID) + " = " + b.personParam(ref.family) + ")"
}

// personKnownStmt counts the rows of the app's table of people that hold the person's Matura id.
func personKnownStmt(ref personRef) stmt {
	var b builder
	return stmt{SQL: "SELECT count(*) FROM " + quote(ref.schema, ref.table) + " AS p0 WHERE p0." + quote(ref.maturaID) +
		" = " + b.personParam(ref.family), args: b.args}
}

// anyRowStmt counts whether a table holds any row at all (0 or 1): that a login reads a populated database, for an
// erasure of the shared rows only. It reads no value.
func anyRowStmt(name string) stmt {
	schema, table, _ := strings.Cut(name, ".")
	return stmt{SQL: "SELECT count(*) FROM (SELECT 1 FROM " + quote(schema, table) + " LIMIT 1) AS s"}
}

// stillSet is the condition that a row still holds a value in one of the columns to clear.
func stillSet(clear []string) string {
	parts := make([]string, len(clear))
	for i, c := range clear {
		parts[i] = alias(0) + "." + quote(c) + " IS NOT NULL"
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

// eraseCond is the condition of an erasure on one table: the organisation's (when chain is given), the person's, and
// the keep exclusion (erase: delete) or that a column to clear still holds a value (erase: clear).
func (b *builder) eraseCond(chain []link, family string, ref personRef, keep *Keep, clear []string) string {
	parts := []string{}
	if chain != nil {
		parts = append(parts, b.pred(chain, family, 0))
	}
	parts = append(parts, b.personPred(ref))
	if len(clear) > 0 {
		parts = append(parts, stillSet(clear))
	}
	return "(" + strings.Join(parts, " AND ") + b.keepOut(keep) + ")"
}

// eraseCountStmt counts the person's rows an erasure changes on a table, and among them those its keep rule leaves
// (erase: delete); for erase: clear the rows that still hold a value to clear. chain is nil for a shared table, which
// names no organisation; table then names it.
func eraseCountStmt(table link, chain []link, family string, ref personRef, keep *Keep, clear []string) stmt {
	var b builder
	where := b.eraseCond(chain, family, ref, nil, clear)
	kept := "0::bigint"
	if keep != nil && len(clear) == 0 {
		k := alias(0) + "." + quote(keep.Column)
		kept = "count(*) FILTER (WHERE " + k + " IS NOT NULL AND " + k + "::text = ANY(" +
			b.param(argSpec{kind: argKeep, keep: keep.In}) + "::text[]))"
	}
	return stmt{SQL: "SELECT count(*), " + kept + " FROM " + quote(table.schema, table.table) + " AS " + alias(0) +
		" WHERE " + where, args: b.args}
}

// eraseDeleteStmt deletes one batch of the person's rows of the organisation in a mapped table (erase: delete),
// leaving what its keep rule keeps.
func eraseDeleteStmt(chain []link, family string, ref personRef, keep *Keep, key []string) stmt {
	var b builder
	cond := b.eraseCond(chain, family, ref, keep, nil)
	limit := b.param(argSpec{kind: argLimit})
	t := quote(chain[0].schema, chain[0].table)
	return stmt{SQL: "DELETE FROM " + t + " AS t0 WHERE " + pickBatch(t, chain[0].parts, key, cond, limit) + " AND " +
		cond, args: b.args, cond: cond}
}

// eraseClearStmt sets the columns to clear to null in one batch of the person's rows that still hold a value in one of
// them: of the organisation in a mapped table (chain given), or in a shared table (chain nil). A cleared row no longer
// matches, so the batches end and a repeated run changes nothing.
func eraseClearStmt(table link, chain []link, family string, ref personRef, clear, key []string) stmt {
	var b builder
	cond := b.eraseCond(chain, family, ref, nil, clear)
	limit := b.param(argSpec{kind: argLimit})
	t := quote(table.schema, table.table)
	sets := make([]string, len(clear))
	for i, c := range clear {
		sets[i] = quote(c) + " = NULL"
	}
	return stmt{SQL: "UPDATE " + t + " AS t0 SET " + strings.Join(sets, ", ") + " WHERE " + pickBatch(t, table.parts,
		key, cond, limit) + " AND " + cond, args: b.args, cond: cond}
}

func grantUpdateSQL(schema, table string, columns []string, role string) string {
	q := make([]string, len(columns))
	for i, c := range columns {
		q[i] = quote(c)
	}
	return "GRANT UPDATE (" + strings.Join(q, ", ") + ") ON TABLE " + quote(schema, table) + " TO " + quote(role) + ";"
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

// Row-level security statements (ADR 0012 §8, package W12). Matura prints them for the app's own migration and never
// runs them. Names are quoted by quote; the setting's name, the prefix and the separator are written as literals, and
// the setting and the organisation id are never values of this text: the policy reads the setting when it runs.

// rlsPolicyName is the name of the policy Matura prints on each table.
const rlsPolicyName = "matura_tenant_isolation"

// quoteLiteral writes a string as an SQL literal: quotes doubled, and an E string when it holds a backslash, so that
// the text means the same whatever standard_conforming_strings says.
func quoteLiteral(s string) string {
	if strings.ContainsRune(s, '\\') {
		return "E'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// rlsSetting is the organisation the session names: NULL when the setting was never set or is empty, so that a
// session that set nothing sees no row.
func rlsSetting(setting string) string {
	return "NULLIF(current_setting(" + quoteLiteral(setting) + ", true), '')"
}

// rlsCond is the organisation's condition on the table at a depth of a chain, written for a policy. The policy's own
// table is named in full; tables further up the chain get aliases (t1, t2, …).
func rlsCond(chain []link, family, setting string, depth int) string {
	l := chain[depth]
	ref := func(d int, col string) string {
		if d == 0 {
			return quote(chain[0].schema, chain[0].table, col)
		}
		return alias(d) + "." + quote(col)
	}
	col := ref(depth, l.column)
	switch l.form {
	case FormDirect:
		return col + " = " + rlsSetting(setting) + "::" + family
	case FormPrefix:
		id := "(" + quoteLiteral(l.before) + " || " + rlsSetting(setting) + ")"
		return "(" + col + " = " + id + " OR starts_with(" + col + ", " + id + " || " + quoteLiteral(l.separator) + "))"
	case FormParent:
		parent := chain[depth+1]
		return "EXISTS (SELECT 1 FROM " + quote(parent.schema, parent.table) + " AS " + alias(depth+1) + " WHERE " +
			ref(depth+1, l.parentColumn) + " = " + col + " AND " + rlsCond(chain, family, setting, depth+1) + ")"
	}
	panic("datamap: a chain that ends in no organisation condition")
}

// rlsSetExample is the statement an app runs at the start of each transaction, written in the printed comment.
func rlsSetExample(setting string) string {
	return "SELECT set_config(" + quoteLiteral(setting) + ", '<the organisation id>', true);"
}

func rlsPolicySQL(chain []link, family, setting string) string {
	t := quote(chain[0].schema, chain[0].table)
	cond := rlsCond(chain, family, setting, 0)
	return "DROP POLICY IF EXISTS " + quote(rlsPolicyName) + " ON " + t + ";\n" +
		"CREATE POLICY " + quote(rlsPolicyName) + " ON " + t + " AS PERMISSIVE FOR ALL\n  USING (" + cond +
		")\n  WITH CHECK (" + cond + ");"
}

func rlsEnableSQL(schema, table string) string {
	return "ALTER TABLE " + quote(schema, table) + " ENABLE ROW LEVEL SECURITY;"
}

func rlsForceSQL(schema, table string) string {
	return "ALTER TABLE " + quote(schema, table) + " FORCE ROW LEVEL SECURITY;"
}

// Export (ADR 0012 §4.9, package W10): the organisation's rows of a mapped table, one JSON object per row, with the
// columns given (never a secret one), ordered by the key when the login may read it.

// exportRowAlias names the sub-select; a column of that name would hide it, which Compile refuses.
const exportRowAlias = "matura_export_row"

// exportStmt reads the organisation's rows of a mapped table as JSON text: per row its size in bytes and the text, or
// null for the text of a row larger than the statement's last parameter. OFFSET 0 keeps the text from being made more
// than once a row.
func exportStmt(chain []link, family string, columns, order []string) stmt {
	var b builder
	where := b.pred(chain, family, 0)
	cols := make([]string, len(columns))
	for i, c := range columns {
		cols[i] = alias(0) + "." + quote(c)
	}
	sort := ""
	if len(order) > 0 {
		o := make([]string, len(order))
		for i, c := range order {
			o[i] = alias(0) + "." + quote(c)
		}
		sort = " ORDER BY " + strings.Join(o, ", ")
	}
	limit := b.param(argSpec{kind: argLimit}) + "::bigint"
	return stmt{SQL: "SELECT octet_length(j)::bigint, CASE WHEN octet_length(j) <= " + limit + " THEN j END FROM (" +
		"SELECT row_to_json(" + exportRowAlias + ")::text AS j FROM (SELECT " + strings.Join(cols, ", ") +
		" FROM " + quote(chain[0].schema, chain[0].table) + " AS " + alias(0) + " WHERE " + where + sort + ") AS " +
		exportRowAlias + " OFFSET 0) AS s", args: b.args}
}
