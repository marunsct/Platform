// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// catalog is what Compile reads of a database: the login, and the tables of the schemas a map names, with their
// columns, keys, foreign keys, indexes and row-level security. The isolation check (V4) reads the same.
type catalog struct {
	login     LoginInfo
	schemas   map[string]bool // schema: the login may use it; absent: no such schema
	relations map[string]*relation
	byOID     map[uint32]*relation
	// foreignKeys from or to the relations read
	foreignKeys []foreignKey
	// policyColumns are columns of other tables that the policies of the relations read
	policyColumns []policyColumn
	// policyFunctions are functions, not Postgres's own, that the policies of the relations call
	policyFunctions []policyFunction
}

// LoginInfo is who the connection is.
type LoginInfo struct {
	Name      string `json:"name"`
	Superuser bool   `json:"superuser"`
	BypassRLS bool   `json:"bypass_rls"`
	Database  string `json:"-"`
}

type relation struct {
	oid        uint32
	schema     string
	name       string
	kind       string // pg_class.relkind
	partition  bool
	temporary  bool
	extension  bool // owned by an extension
	rls        bool // row-level security enabled
	forceRLS   bool
	policies   int
	ownerPrivs bool // the login has the privileges of the table's owner
	selectAll  bool // the login may SELECT every column
	canDelete  bool // the login may DELETE rows
	// policyHash is a fingerprint of the table's row-level security policies: names, commands, roles and conditions
	policyHash string
	parts      []part       // its partitions and the tables that inherit from it, at any depth
	partKeys   []foreignKey // foreign keys with an action on delete that point at one of parts itself
	columns    map[string]*column
	byNum      map[int16]*column
	primaryKey []int16
	uniques    [][]int16 // unique indexes without predicate or expression, and unique constraints
	leading    map[int16]bool
}

// spread says whether the relation's rows lie in several relations, so that a ctid alone names no row.
func (r *relation) spread() bool { return r.kind == "p" || len(r.parts) > 0 }

// part is a partition of a relation, or a table that inherits from it. Its schema may be one the map does not name.
type part struct {
	schema, name string
	partition    bool
}

type column struct {
	num     int16
	name    string
	typ     string // as format_type writes it
	family  string // uuid, text, integer, or the base type's name
	notNull bool
	canRead bool // the login may SELECT it
	// canUpdate: the login may UPDATE it (an erasure clears person.clear columns, W11)
	canUpdate bool
}

type foreignKey struct {
	name       string
	from, to   uint32
	fromSchema string
	fromTable  string
	cols       []int16
	refCols    []int16
	onDelete   string // pg_constraint.confdeltype
}

type policyColumn struct {
	on        uint32 // the table whose policy reads the column
	policy    string
	schema    string
	table     string
	column    string
	canRead   bool
	canUseNsp bool
}

type policyFunction struct {
	on      uint32
	name    string
	definer bool
}

// relKey is the key of a relation in catalog.relations: the map's own "schema.table" form, or, for a schema or table
// whose name holds a dot (which no map can name), the quoted form, so that two such relations never share a key and
// none is taken for a table the map names.
func relKey(schema, name string) string {
	if strings.Contains(schema, ".") || strings.Contains(name, ".") {
		return quote(schema, name)
	}
	return joinTable(schema, name)
}

func (r *relation) isTable() bool { return r.kind == "r" || r.kind == "p" }

func (r *relation) column(name string) *column {
	if r == nil {
		return nil
	}
	return r.columns[name]
}

// uniqueOn says whether the column alone carries a primary key or a unique index.
func (r *relation) uniqueOn(num int16) bool {
	if slices.Equal(r.primaryKey, []int16{num}) {
		return true
	}
	return slices.ContainsFunc(r.uniques, func(u []int16) bool { return slices.Equal(u, []int16{num}) })
}

// key is the primary key, or else the first unique index on columns that are all NOT NULL; nil when there is none.
func (r *relation) key() []int16 {
	if len(r.primaryKey) > 0 {
		return r.primaryKey
	}
	for _, u := range r.uniques {
		if !slices.ContainsFunc(u, func(n int16) bool { c := r.byNum[n]; return c == nil || !c.notNull }) {
			return u
		}
	}
	return nil
}

func (r *relation) names(nums []int16) []string {
	out := make([]string, 0, len(nums))
	for _, n := range nums {
		if c := r.byNum[n]; c != nil {
			out = append(out, c.name)
		}
	}
	return out
}

// readCatalog reads the catalogue for the schemas given, in one read-only transaction.
func readCatalog(ctx context.Context, tx pgx.Tx, schemas []string) (*catalog, error) {
	cat := &catalog{schemas: map[string]bool{}, relations: map[string]*relation{}, byOID: map[uint32]*relation{}}
	if err := tx.QueryRow(ctx, sqlLogin).Scan(&cat.login.Name, &cat.login.Superuser, &cat.login.BypassRLS,
		&cat.login.Database); err != nil {
		return nil, fmt.Errorf("read the login: %w", err)
	}
	rows, _ := tx.Query(ctx, sqlSchemas, schemas)
	var name string
	var usable bool
	if _, err := pgx.ForEachRow(rows, []any{&name, &usable}, func() error {
		cat.schemas[name] = usable
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the schemas: %w", err)
	}
	rows, _ = tx.Query(ctx, sqlRelations, schemas)
	var r relation
	if _, err := pgx.ForEachRow(rows, []any{&r.oid, &r.schema, &r.name, &r.kind, &r.partition, &r.temporary,
		&r.rls, &r.forceRLS, &r.policies, &r.ownerPrivs, &r.extension, &r.selectAll, &r.canDelete, &r.policyHash}, func() error {
		rel := r
		rel.columns, rel.byNum, rel.leading = map[string]*column{}, map[int16]*column{}, map[int16]bool{}
		cat.relations[relKey(rel.schema, rel.name)] = &rel
		cat.byOID[rel.oid] = &rel
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the tables: %w", err)
	}
	oids := make([]uint32, 0, len(cat.byOID))
	for oid := range cat.byOID {
		oids = append(oids, oid)
	}
	slices.Sort(oids)

	rows, _ = tx.Query(ctx, sqlColumns, oids)
	var rel uint32
	var c column
	if _, err := pgx.ForEachRow(rows, []any{&rel, &c.num, &c.name, &c.notNull, &c.typ, &c.family, &c.canRead,
		&c.canUpdate},
		func() error {
			col := c
			if t := cat.byOID[rel]; t != nil {
				t.columns[col.name], t.byNum[col.num] = &col, &col
			}
			return nil
		}); err != nil {
		return nil, fmt.Errorf("read the columns: %w", err)
	}

	rows, _ = tx.Query(ctx, sqlConstraints, oids)
	var fk foreignKey
	var kind string
	if _, err := pgx.ForEachRow(rows, []any{&fk.name, &kind, &fk.from, &fk.to, &fk.cols, &fk.refCols, &fk.onDelete,
		&fk.fromSchema, &fk.fromTable}, func() error {
		switch kind {
		case "p":
			if t := cat.byOID[fk.from]; t != nil {
				t.primaryKey = slices.Clone(fk.cols)
			}
		case "u":
			if t := cat.byOID[fk.from]; t != nil {
				t.uniques = append(t.uniques, slices.Clone(fk.cols))
			}
		case "f":
			f := fk
			f.cols, f.refCols = slices.Clone(fk.cols), slices.Clone(fk.refCols)
			cat.foreignKeys = append(cat.foreignKeys, f)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the keys: %w", err)
	}

	var root, oid uint32
	var pt part
	partOIDs := map[uint32][]*relation{} // part: the relations it is a part of
	rows, _ = tx.Query(ctx, sqlParts, oids)
	if _, err := pgx.ForEachRow(rows, []any{&root, &oid, &pt.schema, &pt.name, &pt.partition}, func() error {
		if t := cat.byOID[root]; t != nil {
			t.parts = append(t.parts, pt)
			partOIDs[oid] = append(partOIDs[oid], t)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the partitions: %w", err)
	}
	if len(partOIDs) > 0 {
		rows, _ = tx.Query(ctx, sqlPartKeys, slices.Sorted(maps.Keys(partOIDs)))
		if _, err := pgx.ForEachRow(rows, []any{&oid, &fk.name, &fk.onDelete, &fk.fromSchema, &fk.fromTable},
			func() error {
				for _, t := range partOIDs[oid] {
					t.partKeys = append(t.partKeys, foreignKey{name: fk.name, to: oid, onDelete: fk.onDelete,
						fromSchema: fk.fromSchema, fromTable: fk.fromTable})
				}
				return nil
			}); err != nil {
			return nil, fmt.Errorf("read the partitions' keys: %w", err)
		}
	}

	rows, _ = tx.Query(ctx, sqlIndexes, oids)
	var unique, primary, partial bool
	var keys []int16
	if _, err := pgx.ForEachRow(rows, []any{&rel, &unique, &primary, &partial, &keys}, func() error {
		t := cat.byOID[rel]
		if t == nil || len(keys) == 0 {
			return nil
		}
		if keys[0] != 0 {
			t.leading[keys[0]] = true
		}
		if unique && !partial && !primary && !slices.Contains(keys, 0) {
			t.uniques = append(t.uniques, slices.Clone(keys))
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the indexes: %w", err)
	}

	rows, _ = tx.Query(ctx, sqlPolicyColumns, oids)
	var pc policyColumn
	if _, err := pgx.ForEachRow(rows, []any{&pc.on, &pc.policy, &pc.schema, &pc.table, &pc.column, &pc.canRead,
		&pc.canUseNsp}, func() error {
		cat.policyColumns = append(cat.policyColumns, pc)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the policies: %w", err)
	}
	rows, _ = tx.Query(ctx, sqlPolicyFunctions, oids)
	var pf policyFunction
	if _, err := pgx.ForEachRow(rows, []any{&pf.on, &pf.name, &pf.definer}, func() error {
		cat.policyFunctions = append(cat.policyFunctions, pf)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the policies' functions: %w", err)
	}
	return cat, nil
}
