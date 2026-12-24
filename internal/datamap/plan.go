// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Login is what a connection is allowed to be used for, which decides what the plan may hold (ADR 0012 §4.6).
type Login string

// Logins.
const (
	LoginCheck  Login = "check"  // plan, check, isolation: SELECT on key columns only
	LoginDelete Login = "delete" // the above and delete (W5)
	LoginOwner  Login = "owner"  // the owner login Matura holds for shared + platform storage (W7)
	// LoginExport reads every column of the mapped tables that is not marked secret, and nothing else (W10).
	LoginExport Login = "export"
)

// Effect is what a finding does to an operation.
type Effect string

// Effects of a finding.
const (
	EffectFails      Effect = "fails"      // the operation does not run
	EffectIncomplete Effect = "incomplete" // a check cannot be verified
	EffectNoted      Effect = "noted"      // reported only
	EffectWarning    Effect = "warning"    // reported; it costs time
)

// Finding codes (ADR 0012 §4.2, and the build notes for no-privilege, policy-function and wide-grant).
const (
	FindMissingTable      = "missing-table"
	FindMissingColumn     = "missing-column"
	FindWrongType         = "wrong-type"
	FindMissingForeignKey = "missing-foreign-key"
	FindParentNotUnique   = "parent-not-unique"
	FindUnmappedTable     = "unmapped-table"
	FindForeignKeyOutside = "foreign-key-from-outside"
	FindCycle             = "cycle"
	FindNoIndex           = "no-index"
	FindNoPrimaryKey      = "no-primary-key"
	FindNoPrivilege       = "no-privilege"
	FindPolicyFunction    = "policy-function"
	FindWideGrant         = "wide-grant"
	// FindCascade is a foreign key that cascades, or sets null or a default, from a table that is not the
	// organisation's by the declared link: deleting a row could change a row of another organisation (W5).
	FindCascade = "cascade"
	// FindKeepBlocksParent is a foreign key without an action on delete from a table whose map entry has keep, to a
	// table the deletion removes rows of: the kept rows would stop the deletion of the rows they point at.
	FindKeepBlocksParent = "keep-blocks-parent"
	// FindPartsDiffer is a table that inherits from a mapped one and that the map gives another rule (another keep rule,
	// or shared), or does not see: a statement on the mapped table reaches its rows too.
	FindPartsDiffer = "parts-differ"
	// Erasing a person (W11): what stops it, and the rows that name a person and that the map does not mark.
	FindPeopleNotUnique = "people-not-unique"
	FindClearNotNull    = "clear-not-null"
	FindClearKey        = "clear-key"
	FindEraseCascade    = "erase-cascade"
	// FindEraseBlocked is a foreign key without an action on delete into a table erased by deleting, from rows the
	// same erasure does not delete first: they would stop it.
	FindEraseBlocked   = "erase-blocked"
	FindPersonUnmarked = "person-unmarked"
	// FindPersonUnknown is a finding of an erase report, not of a plan: the app's table of people holds no row for the
	// person, so nothing could be looked for by the app's id of them (noted).
	FindPersonUnknown = "person-unknown"
)

// Finding is something Compile found. It holds names and codes only, never a value of a row.
type Finding struct {
	Code   string `json:"code"`
	Table  string `json:"table,omitempty"`
	Column string `json:"column,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Counting is the effect on plan and check; Deleting on delete (W5); Erasing on erasing a person (W11), only for a
	// map that marks a person: empty is no effect of its own (a finding that stops counting stops erasing too).
	Counting Effect `json:"counting"`
	Deleting Effect `json:"deleting"`
	Erasing  Effect `json:"erasing,omitempty"`
}

// Plan is a map compiled against a database's catalogue at one moment. It is never stored: the catalogue is the
// truth of that moment, and every run compiles its own.
type Plan struct {
	// App and Service name the map in reports; the caller sets them.
	App     string `json:"app,omitempty"`
	Service string `json:"service,omitempty"`
	Hash    string `json:"hash"`
	Login   Login  `json:"login"`
	// Who is the connection's role as the catalogue says.
	Who LoginInfo `json:"who"`
	// Tables are the entries of `tables` in the order a deletion takes: children before parents (ADR 0012 §4.3).
	Tables   []PlanTable    `json:"tables"`
	Shared   []PlanShared   `json:"shared,omitempty"`
	Contract []PlanContract `json:"contract,omitempty"`
	Findings []Finding      `json:"findings"`
	// Erase are the tables an erasure of a person changes, in its order (W11): the marked entries of tables in the
	// plan's order, then the marked shared ones, the app's table of people last.
	Erase []PlanErase `json:"erase,omitempty"`

	m   Map
	cat *catalog
	// guards are the cascade guards a deletion runs before it deletes anything (FindCascade)
	guards []guard
	// erase are the compiled statements of Erase
	erase []eraseTable
	// known counts the rows of the app's table of people that hold the person's Matura id (0 or 1); empty when the
	// person columns hold Matura's id themselves
	known stmt
}

// guard is one cascade guard: a foreign key that would cascade from the organisation's rows.
type guard struct {
	table, constraint string
	s                 stmt
}

// PlanTable is one entry of `tables` as compiled.
type PlanTable struct {
	Name  string `json:"table"`
	Order int    `json:"order"`
	Form  Form   `json:"form"`
	// Chain is the tables from this one to the one that holds the organisation's column or prefix.
	Chain []string `json:"chain,omitempty"`
	// Key is the primary key, or a unique key on columns that are all NOT NULL; empty when the table has none, and
	// a deletion then goes by ctid (W5).
	Key        []string `json:"key,omitempty"`
	RLS        bool     `json:"rls"`
	ForceRLS   bool     `json:"force_rls"`
	Policies   int      `json:"policies"`
	RLSSubject bool     `json:"rls_subject"`
	Indexed    bool     `json:"indexed"`
	// Statement is the count, for operators to read; its parameters are the organisation's id and the map's values.
	Statement string `json:"statement,omitempty"`
	// DeleteStatement is one batch of the deletion, for operators to read; its last parameter is the batch size.
	DeleteStatement string `json:"delete_statement,omitempty"`

	entry    Table
	chain    []link
	count    stmt
	del      stmt
	exists   stmt   // one of the organisation's rows, or none (proveStmt)
	policies string // the fingerprint of the table's policies when the plan was compiled
	ok       bool   // compiled without a finding that fails counting
}

// PlanShared is an entry of `shared` that names the organisation's row (a tombstone).
type PlanShared struct {
	Name       string `json:"table"`
	Column     string `json:"column"`
	RLSSubject bool   `json:"rls_subject"`
	Statement  string `json:"statement,omitempty"`

	count  stmt
	exists stmt
}

// PlanContract is one of Matura's contract tables found in the database (ADR 0012 §4.7).
type PlanContract struct {
	Name      string `json:"table"`
	Kept      bool   `json:"kept"` // matura_tenant: the row stays, and is reported as kept
	Statement string `json:"statement,omitempty"`
	// DeleteStatement deletes one batch (matura_role_grant, matura_workspace; matura_membership with the people no
	// other organisation has). matura_user has none of its own and matura_tenant is kept.
	DeleteStatement string `json:"delete_statement,omitempty"`

	rlsSubject bool
	count      stmt
	del        stmt
}

// link is one table of a chain.
type link struct {
	schema, table     string
	form              Form
	column            string
	parentColumn      string // FormParent: the parent's column that column names
	before, separator string // FormPrefix
	parts             bool   // the table's rows lie in several relations (relation.spread)
}

// Map is the normalised map the plan was compiled from.
func (p *Plan) Map() Map { return p.m }

// CanCount says whether no finding stops counting.
func (p *Plan) CanCount() bool {
	return !slices.ContainsFunc(p.Findings, func(f Finding) bool { return f.Counting == EffectFails })
}

// CanErase says whether no finding stops erasing a person: none that stops counting, none that stops erasing, and the
// map marks a person somewhere.
func (p *Plan) CanErase() bool {
	return p.CanCount() && len(p.erase) > 0 &&
		!slices.ContainsFunc(p.Findings, func(f Finding) bool { return f.Erasing == EffectFails })
}

// CanDelete says whether no finding stops deleting.
func (p *Plan) CanDelete() bool {
	return !slices.ContainsFunc(p.Findings, func(f Finding) bool { return f.Deleting == EffectFails })
}

// RLSSubject says whether row-level security applies to the login on any table the plan counts.
func (p *Plan) RLSSubject() bool {
	return slices.ContainsFunc(p.Tables, func(t PlanTable) bool { return t.RLSSubject }) ||
		slices.ContainsFunc(p.Shared, func(s PlanShared) bool { return s.RLSSubject }) ||
		slices.ContainsFunc(p.Contract, func(c PlanContract) bool { return c.rlsSubject })
}

// errSimpleProtocol refuses a connection that would send statements as text: the extended protocol sends one
// statement per message, so no string can carry a second one.
var errSimpleProtocol = errors.New("datamap: the connection uses the simple protocol; the engine needs the extended one")

// Compile reads the catalogue and compiles the map for the login (ADR 0012 §4.2). It reads catalogues only, in a
// read-only transaction. The map is normalised again here, so that a map that skipped Normalize cannot compile. An
// error means the catalogue could not be read; what is wrong with the map is in the plan's findings.
func Compile(ctx context.Context, c *pgx.Conn, m Map, who Login) (*Plan, error) {
	if c.Config().DefaultQueryExecMode == pgx.QueryExecModeSimpleProtocol {
		return nil, errSimpleProtocol
	}
	if who != LoginCheck && who != LoginDelete && who != LoginOwner && who != LoginExport {
		return nil, fmt.Errorf("datamap: login %q is not check, delete, owner or export", who)
	}
	mm, err := cloneMap(m)
	if err != nil {
		return nil, err
	}
	if err := mm.normalize(); err != nil {
		return nil, &InvalidError{Msg: "data map: " + err.Error()}
	}
	tx, err := c.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read only
	if err := setLimits(ctx, tx, Options{}); err != nil {
		return nil, err
	}
	cat, err := readCatalog(ctx, tx, mm.schemas())
	if err != nil {
		return nil, err
	}
	p := &Plan{Hash: mm.Hash(), Login: who, Who: cat.login, m: mm, cat: cat}
	p.compile()
	return p, nil
}

func cloneMap(m Map) (Map, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return Map{}, err
	}
	var out Map
	return out, json.Unmarshal(b, &out)
}

// schemas are the schemas the map names: its own, and those of its table names.
func (m Map) schemas() []string {
	out := []string{m.Schema}
	add := func(name string) {
		if s, _, ok := strings.Cut(name, "."); ok && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, t := range m.Tables {
		add(t.Name)
	}
	for _, s := range m.Shared {
		add(s.Name)
	}
	slices.Sort(out)
	return out
}

func (p *Plan) find(f Finding) { p.Findings = append(p.Findings, f) }

// fail records a finding that stops counting and deleting.
func (p *Plan) fail(code, table, column, detail string) {
	p.find(Finding{Code: code, Table: table, Column: column, Detail: detail, Counting: EffectFails,
		Deleting: EffectFails})
}

func (p *Plan) compile() {
	m, cat := p.m, p.cat
	entries := map[string]Table{}
	for _, t := range m.Tables {
		entries[t.Name] = t
	}
	bad := map[string]bool{} // tables with a finding that fails counting
	rel := func(name string) *relation {
		r := cat.relations[name]
		if r == nil || !r.isTable() {
			return nil
		}
		return r
	}
	needColumn := func(table string, r *relation, name, why string) *column {
		col := r.column(name)
		if col == nil {
			p.fail(FindMissingColumn, table, name, why)
			bad[table] = true
		}
		return col
	}

	for _, t := range m.Tables {
		r := rel(t.Name)
		if r == nil {
			detail := ""
			if cat.relations[t.Name] != nil {
				detail = "it is a view or another kind of relation, not a table"
			}
			p.fail(FindMissingTable, t.Name, "", detail)
			bad[t.Name] = true
			continue
		}
		col := needColumn(t.Name, r, t.Column, "the entry's column")
		if col != nil {
			switch t.Form() {
			case FormDirect:
				if col.family != m.Tenant.Type {
					p.fail(FindWrongType, t.Name, t.Column, fmt.Sprintf("is %s; tenant.type says %s", col.typ,
						m.Tenant.Type))
					bad[t.Name] = true
				}
			case FormPrefix:
				if col.family != TypeText {
					p.fail(FindWrongType, t.Name, t.Column, fmt.Sprintf("is %s; starts_with needs a text type", col.typ))
					bad[t.Name] = true
				}
			case FormParent:
				p.checkLink(t, r, col, rel(t.Parent), bad)
			}
			if !r.leading[col.num] {
				p.find(Finding{Code: FindNoIndex, Table: t.Name, Column: t.Column,
					Detail:   "no index starts with this column: each count reads the whole table",
					Counting: EffectWarning, Deleting: EffectWarning})
			}
		}
		if t.Keep != nil {
			needColumn(t.Name, r, t.Keep.Column, "keep.column")
		}
		p.noteColumns(t.Name, r, t.Person, t.Secret)
		if r.key() == nil {
			p.find(Finding{Code: FindNoPrimaryKey, Table: t.Name,
				Detail: "no primary key and no unique key on NOT NULL columns: a deletion goes by ctid, and the " +
					"delete login needs SELECT on the whole table", Counting: EffectNoted, Deleting: EffectNoted})
		}
	}

	for _, s := range m.Shared {
		r := rel(s.Name)
		if r == nil {
			p.fail(FindMissingTable, s.Name, "", "listed in shared")
			continue
		}
		if s.Column != "" {
			if col := needColumn(s.Name, r, s.Column, "the shared entry's column"); col != nil &&
				col.family != m.Tenant.Type {
				p.fail(FindWrongType, s.Name, s.Column, fmt.Sprintf("is %s; tenant.type says %s", col.typ,
					m.Tenant.Type))
			}
		}
		p.noteColumns(s.Name, r, s.Person, nil)
	}

	p.coverage(entries)
	order := p.order(entries)
	p.contract()
	p.privileges(entries)

	for i, name := range order {
		t := entries[name]
		pt := PlanTable{Name: name, Order: i + 1, Form: t.Form(), entry: t}
		chain, chainOK := p.chain(t, entries, bad)
		if r := rel(name); r != nil {
			pt.Key = r.names(r.key())
			pt.RLS, pt.ForceRLS, pt.Policies = r.rls, r.forceRLS, r.policies
			pt.RLSSubject = p.subject(r)
			pt.policies = r.policyHash
			if col := r.column(t.Column); col != nil {
				pt.Indexed = r.leading[col.num]
			}
		}
		if chainOK {
			pt.chain = chain
			for _, l := range chain[1:] {
				pt.Chain = append(pt.Chain, joinTable(l.schema, l.table))
			}
			pt.count = countStmt(chain, m.Tenant.Type, t.Keep)
			pt.exists = proveStmt(chain, m.Tenant.Type)
			pt.del = deleteStmt(chain, m.Tenant.Type, t.Keep, pt.Key)
			pt.Statement = pt.count.SQL
			pt.DeleteStatement = pt.del.SQL
			pt.ok = true
		}
		p.Tables = append(p.Tables, pt)
	}
	for _, s := range m.Shared {
		r := rel(s.Name)
		if s.Column == "" || r == nil || r.column(s.Column) == nil {
			continue
		}
		schema, table, _ := strings.Cut(s.Name, ".")
		st := sharedStmt(schema, table, s.Column, m.Tenant.Type)
		p.Shared = append(p.Shared, PlanShared{Name: s.Name, Column: s.Column, RLSSubject: p.subject(r),
			Statement: st.SQL, count: st, exists: sharedProveStmt(schema, table, s.Column, m.Tenant.Type)})
	}
	p.cascades(entries)
	p.parts(entries)
	if m.HasPerson() {
		p.compileErase(entries)
	}
	slices.SortStableFunc(p.Findings, func(a, b Finding) int {
		return strings.Compare(a.Code+"\x00"+a.Table+"\x00"+a.Column, b.Code+"\x00"+b.Table+"\x00"+b.Column)
	})
	p.Findings = slices.CompactFunc(p.Findings, func(a, b Finding) bool { return a == b })
	if p.Findings == nil {
		p.Findings = []Finding{}
	}
}

// checkLink checks a parent link: the parent's column, its uniqueness, and the foreign key or the soft link's types.
func (p *Plan) checkLink(t Table, r *relation, col *column, parent *relation, bad map[string]bool) {
	if parent == nil {
		bad[t.Name] = true // the parent's own finding says why
		return
	}
	pcol := parent.column(t.ParentColumn)
	if pcol == nil {
		p.fail(FindMissingColumn, t.Parent, t.ParentColumn, "parent_column of "+t.Name)
		bad[t.Name] = true
		return
	}
	if !parent.uniqueOn(pcol.num) {
		p.fail(FindParentNotUnique, t.Name, t.Column, fmt.Sprintf("%s(%s) carries no primary key or unique index "+
			"of its own, so one row could have several parents", t.Parent, t.ParentColumn))
		bad[t.Name] = true
	}
	switch t.Link {
	case LinkFK:
		if !slices.ContainsFunc(p.cat.foreignKeys, func(fk foreignKey) bool {
			return fk.from == r.oid && fk.to == parent.oid && slices.Equal(fk.cols, []int16{col.num}) &&
				slices.Equal(fk.refCols, []int16{pcol.num})
		}) {
			p.fail(FindMissingForeignKey, t.Name, t.Column, fmt.Sprintf("no foreign key to %s(%s); write link: soft "+
				"if there is none on purpose", t.Parent, t.ParentColumn))
			bad[t.Name] = true
		}
	case LinkSoft:
		if col.family != pcol.family {
			p.fail(FindWrongType, t.Name, t.Column, fmt.Sprintf("is %s and %s(%s) is %s: a soft link needs "+
				"comparable types", col.typ, t.Parent, t.ParentColumn, pcol.typ))
			bad[t.Name] = true
		}
	}
}

// noteColumns reports person and secret columns that do not exist; nothing counts or deletes by them, so counting
// and deleting go on. A missing person column stops erasing a person (W11).
func (p *Plan) noteColumns(table string, r *relation, person *Person, secret []string) {
	var cols []string
	if person != nil {
		cols = append(append(cols, person.Column), person.Clear...)
	}
	for i, c := range append(cols, secret...) {
		if r.column(c) == nil {
			f := Finding{Code: FindMissingColumn, Table: table, Column: c, Detail: "named by person or secret",
				Counting: EffectNoted, Deleting: EffectNoted}
			if i < len(cols) {
				f.Detail, f.Erasing = "named by person", EffectFails
			}
			p.find(f)
		}
	}
}

// coverage reports tables of the map's schemas that the map does not name, and foreign keys from outside `tables`
// into it.
func (p *Plan) coverage(entries map[string]Table) {
	listed := map[string]bool{}
	for _, s := range p.m.Shared {
		listed[s.Name] = true
	}
	schemas := p.m.schemas()
	for name, r := range p.cat.relations {
		if !r.isTable() || r.partition || r.temporary || r.extension || !slices.Contains(schemas, r.schema) ||
			slices.Contains(contractTables, r.name) {
			continue
		}
		if _, ok := entries[name]; ok || listed[name] {
			continue
		}
		p.find(Finding{Code: FindUnmappedTable, Table: name, Detail: "in neither tables nor shared",
			Counting: EffectIncomplete, Deleting: EffectFails})
	}
	for _, fk := range p.cat.foreignKeys {
		to := p.cat.byOID[fk.to]
		if to == nil {
			continue
		}
		toName := joinTable(to.schema, to.name)
		from := joinTable(fk.fromSchema, fk.fromTable)
		if _, mapped := entries[toName]; !mapped {
			continue
		}
		if _, mapped := entries[from]; mapped {
			continue
		}
		p.find(Finding{Code: FindForeignKeyOutside, Table: from, Detail: fmt.Sprintf("constraint %s references %s",
			fk.name, toName), Counting: EffectNoted, Deleting: EffectFails})
	}
}

// order sorts `tables` children first (ADR 0012 §4.3): for every declared parent link, and every foreign key between
// two mapped tables, the referencing table goes before the referenced one; ties go by name. A cycle is reported, and
// its tables follow in name order.
func (p *Plan) order(entries map[string]Table) []string {
	parents := map[string]map[string]bool{} // table: the tables that must come after it
	children := map[string]int{}            // table: how many tables must come before it
	edge := func(child, parent string) {
		if parents[child] == nil {
			parents[child] = map[string]bool{}
		}
		if !parents[child][parent] {
			parents[child][parent] = true
			children[parent]++
		}
	}
	for _, t := range p.m.Tables {
		if t.Parent != "" {
			edge(t.Name, t.Parent)
		}
	}
	var selfCycles []string
	for _, fk := range p.cat.foreignKeys {
		from, to := p.cat.byOID[fk.from], p.cat.byOID[fk.to]
		if from == nil || to == nil {
			continue
		}
		f, t := joinTable(from.schema, from.name), joinTable(to.schema, to.name)
		if _, ok := entries[f]; !ok {
			continue
		}
		if _, ok := entries[t]; !ok {
			continue
		}
		if f == t {
			if fk.onDelete != "c" && fk.onDelete != "n" {
				selfCycles = append(selfCycles, f)
			}
			continue
		}
		edge(f, t)
	}
	var out []string
	done := map[string]bool{}
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	slices.Sort(names)
	for len(out) < len(names) {
		next := ""
		for _, n := range names {
			if !done[n] && children[n] == 0 {
				next = n
				break
			}
		}
		if next == "" {
			var cyc []string
			for _, n := range names {
				if !done[n] {
					cyc = append(cyc, n)
					out = append(out, n)
				}
			}
			p.find(Finding{Code: FindCycle, Detail: "the links between " + strings.Join(cyc, ", ") +
				" go round in a circle", Counting: EffectNoted, Deleting: EffectFails})
			break
		}
		done[next] = true
		out = append(out, next)
		for parent := range parents[next] {
			children[parent]--
		}
	}
	for _, t := range slices.Compact(slices.Sorted(slices.Values(selfCycles))) {
		p.find(Finding{Code: FindCycle, Table: t, Detail: "a foreign key from the table to itself that neither " +
			"cascades nor sets null", Counting: EffectNoted, Deleting: EffectFails})
	}
	return out
}

// chain follows a table's parents to the one that holds the organisation's column or prefix. It is false when a
// table on the way did not compile.
func (p *Plan) chain(t Table, entries map[string]Table, bad map[string]bool) ([]link, bool) {
	var out []link
	for cur := t; ; cur = entries[cur.Parent] {
		if bad[cur.Name] {
			return nil, false
		}
		schema, table, _ := strings.Cut(cur.Name, ".")
		l := link{schema: schema, table: table, form: cur.Form(), column: cur.Column, parentColumn: cur.ParentColumn}
		if cur.StartsWith != nil {
			l.before, l.separator = cur.StartsWith.Before, cur.StartsWith.Separator
		}
		if p.cat != nil && p.cat.relations[cur.Name] != nil { // RLS writes its statements without a database
			l.parts = p.cat.relations[cur.Name].spread()
		}
		out = append(out, l)
		if cur.Parent == "" {
			return out, true
		}
		if len(out) > maxChain { // Normalize refused it already
			return nil, false
		}
	}
}

// subject says whether row-level security applies to the login on a table.
func (p *Plan) subject(r *relation) bool {
	return r.rls && !p.Who.Superuser && !p.Who.BypassRLS && (r.forceRLS || !r.ownerPrivs)
}

// contractColumns are the columns of each contract table that the engine reads.
var contractColumns = map[string][]string{
	"matura_tenant":     {"id"},
	"matura_workspace":  {"tenant_id"},
	"matura_membership": {"tenant_id", "user_id"},
	"matura_role_grant": {"tenant_id"},
	"matura_user":       {"id"},
}

// contract finds Matura's contract tables in the map's schema (ADR 0012 §4.7).
func (p *Plan) contract() {
	schema := p.m.Schema
	present := map[string]bool{}
	for _, name := range contractTables[:5] {
		r := p.cat.relations[joinTable(schema, name)]
		if r == nil || !r.isTable() {
			continue
		}
		ok := true
		for _, c := range contractColumns[name] {
			if r.column(c) == nil {
				p.fail(FindMissingColumn, joinTable(schema, name), c, "a column of Matura's contract table")
				ok = false
			}
		}
		present[name] = ok
	}
	for _, name := range contractTables[:5] {
		if !present[name] {
			continue
		}
		r := p.cat.relations[joinTable(schema, name)]
		pc := PlanContract{Name: joinTable(schema, name), rlsSubject: p.subject(r)}
		switch name {
		case "matura_user":
			if !present["matura_membership"] {
				continue // the people of an organisation are known by their memberships only
			}
			pc.count = contractUsersStmt(schema)
		case "matura_tenant":
			pc.Kept = true
			pc.count = contractStmt(schema, name)
		case "matura_membership":
			pc.count = contractStmt(schema, name)
			pc.del = contractMembersDeleteStmt(schema, present["matura_user"])
		default:
			pc.count = contractStmt(schema, name)
			pc.del = contractDeleteStmt(schema, name)
		}
		pc.Statement, pc.DeleteStatement = pc.count.SQL, pc.del.SQL
		p.Contract = append(p.Contract, pc)
	}
}

// columnNeed is a column a counting statement reads, and why.
type columnNeed struct {
	table, column, why string
}

// needs are the columns the counting statements read: the key columns of ADR 0012 §4.6. Delete adds the keys.
func (p *Plan) needs() []columnNeed {
	var out []columnNeed
	for _, t := range p.m.Tables {
		out = append(out, columnNeed{t.Name, t.Column, "the entry's column"})
		if t.Parent != "" {
			out = append(out, columnNeed{t.Parent, t.ParentColumn, "the parent column of " + t.Name})
		}
		if t.Keep != nil {
			out = append(out, columnNeed{t.Name, t.Keep.Column, "keep.column"})
		}
	}
	for _, s := range p.m.Shared {
		if s.Column != "" {
			out = append(out, columnNeed{s.Name, s.Column, "the shared entry's column"})
		}
	}
	for _, c := range p.Contract {
		_, name, _ := strings.Cut(c.Name, ".")
		for _, col := range contractColumns[name] {
			out = append(out, columnNeed{c.Name, col, "Matura's contract table"})
		}
		if name == "matura_user" {
			for _, col := range contractColumns["matura_membership"] {
				out = append(out, columnNeed{joinTable(p.m.Schema, "matura_membership"), col, "Matura's contract table"})
			}
		}
	}
	return out
}

// privileges reports what the login lacks to count, and more than it needs (ADR 0012 §4.6 and build notes).
func (p *Plan) privileges(entries map[string]Table) {
	if p.Who.Superuser {
		return
	}
	for _, s := range p.m.schemas() {
		usable, exists := p.cat.schemas[s]
		if exists && !usable {
			p.fail(FindNoPrivilege, "", "", fmt.Sprintf("no USAGE on schema %s", s))
		}
	}
	for _, n := range p.needs() {
		r := p.cat.relations[n.table]
		if r == nil {
			continue
		}
		if c := r.column(n.column); c != nil && !c.canRead {
			p.fail(FindNoPrivilege, n.table, n.column, "no SELECT on "+n.why)
		}
	}
	for _, pc := range p.cat.policyColumns {
		on := p.cat.byOID[pc.on]
		if on == nil || !on.rls || !p.subject(on) {
			continue
		}
		onName := joinTable(on.schema, on.name)
		if _, mapped := entries[onName]; !mapped && !slices.ContainsFunc(p.m.Shared, func(s Shared) bool {
			return s.Name == onName && s.Column != ""
		}) {
			continue
		}
		if !pc.canRead || !pc.canUseNsp {
			p.fail(FindNoPrivilege, joinTable(pc.schema, pc.table), pc.column, fmt.Sprintf("the policy %s of %s "+
				"reads it, and Postgres checks the login's privileges on what a policy reads in other tables",
				pc.policy, onName))
		}
	}
	for _, pf := range p.cat.policyFunctions {
		on := p.cat.byOID[pf.on]
		if on == nil || pf.definer || !on.rls {
			continue
		}
		p.find(Finding{Code: FindPolicyFunction, Table: joinTable(on.schema, on.name), Detail: "a policy calls " +
			pf.name + "(); if it reads other tables, the login needs SELECT on what it reads",
			Counting: EffectNoted, Deleting: EffectNoted})
	}
	if p.Login == LoginDelete || p.Login == LoginOwner {
		p.deletePrivileges(entries)
	}
	if p.Login == LoginCheck {
		for name := range entries {
			if r := p.cat.relations[name]; r != nil && r.selectAll {
				p.find(Finding{Code: FindWideGrant, Table: name, Detail: "the login may read every column; a check " +
					"login needs the key columns only (matura data grants)", Counting: EffectNoted, Deleting: EffectNoted})
			}
		}
	}
}

// deletePrivileges reports what a delete or owner login lacks to delete (W5): DELETE on every mapped table and on the
// contract tables a deletion removes rows of, and SELECT on the key a batch is picked by (the whole table when a table
// has no key, for ctid). They stop deleting, not counting.
func (p *Plan) deletePrivileges(entries map[string]Table) {
	lack := func(table, column, detail string) {
		p.find(Finding{Code: FindNoPrivilege, Table: table, Column: column, Detail: detail, Counting: EffectNoted,
			Deleting: EffectFails})
	}
	check := func(name string, key []int16) {
		r := p.cat.relations[name]
		if r == nil || !r.isTable() {
			return
		}
		if !r.canDelete {
			lack(name, "", "no DELETE on the table")
		}
		if key == nil {
			if !r.selectAll {
				lack(name, "", "no SELECT on the whole table, which a deletion by ctid needs (the table has no key)")
			}
			return
		}
		for _, n := range key {
			if c := r.byNum[n]; c != nil && !c.canRead {
				lack(name, c.name, "no SELECT on the key column a deletion picks its batches by")
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		if r := p.cat.relations[name]; r != nil {
			check(name, r.key())
		}
	}
	for _, c := range p.Contract {
		_, name, _ := strings.Cut(c.Name, ".")
		if r := p.cat.relations[c.Name]; r != nil && name != "matura_tenant" {
			check(c.Name, r.key())
		}
	}
	// the people a deletion removes are those no other organisation has a membership of: a login that row-level
	// security hides other organisations' memberships from cannot tell, and would take every member for one (W5
	// review)
	members := joinTable(p.m.Schema, "matura_membership")
	if r := p.cat.relations[members]; r != nil && p.subject(r) && slices.ContainsFunc(p.Contract,
		func(c PlanContract) bool { return c.Name == joinTable(p.m.Schema, "matura_user") }) {
		lack(members, "", "row-level security applies to the login on this table, so it cannot see whether another "+
			"organisation has a person: a deletion could remove people other organisations share")
	}
	// the other contract tables a deletion removes rows of are no part of the proof that the login sees rows (W5
	// review, finding 6): under row-level security a zero there could mean only that the session's settings do not
	// satisfy the policy, and the deletion would end deleted while the rows stay. Counting is not affected.
	for _, name := range []string{"matura_workspace", "matura_role_grant"} {
		name = joinTable(p.m.Schema, name)
		if r := p.cat.relations[name]; r != nil && r.isTable() && p.subject(r) && slices.ContainsFunc(p.Contract,
			func(c PlanContract) bool { return c.Name == name && !c.Kept }) {
			lack(name, "", "row-level security applies to the login on this Matura contract table, and nothing in a "+
				"deletion shows that the login sees its rows: a count of zero there would prove nothing")
		}
	}
}

// parts finds what a statement on a mapped table, or on a marked shared one, reaches in its partitions and in the
// tables that inherit from it beyond what the map says of that table: a foreign key with an action on delete that
// points at one part alone, which the catalogue shows for the part and not for the table; and a part that the map gives
// a rule of its own (another entry, or shared), or an inheriting table in a schema the map does not name. They stop
// deleting, and erasing a person where the table is marked.
func (p *Plan) parts(entries map[string]Table) {
	shared := map[string]Shared{}
	for _, s := range p.m.Shared {
		shared[s.Name] = s
	}
	actions := map[string]string{"c": "cascades", "n": "sets null", "d": "sets a default"}
	find := func(code, table, detail string, deleting, erasing bool) {
		f := Finding{Code: code, Table: table, Detail: detail, Counting: EffectNoted, Deleting: EffectNoted}
		if deleting {
			f.Deleting = EffectFails
		}
		if erasing {
			f.Erasing = EffectFails
		}
		if deleting || erasing {
			p.find(f)
		}
	}
	for name, r := range p.cat.relations {
		t, mapped := entries[name]
		person := t.Person
		if !mapped {
			person = shared[name].Person // nil for a table the map does not mark, or does not list
		}
		if !r.isTable() || (!mapped && person == nil) {
			continue
		}
		for _, fk := range r.partKeys {
			find(FindCascade, joinTable(fk.fromSchema, fk.fromTable), fmt.Sprintf("constraint %s to a part of %s %s on "+
				"delete: it could change rows the map does not tie to the organisation", fk.name, name,
				actions[fk.onDelete]), mapped, person != nil)
		}
		for _, pt := range r.parts {
			partName := joinTable(pt.schema, pt.name)
			own, isMapped := entries[partName]
			_, isShared := shared[partName]
			detail := fmt.Sprintf("its rows are rows of %s too, and the map does not give both the same rule", name)
			switch {
			case isMapped && mapped:
				same := own.Column == t.Column && own.Parent == t.Parent && own.ParentColumn == t.ParentColumn &&
					reflect.DeepEqual(own.StartsWith, t.StartsWith) && reflect.DeepEqual(own.Keep, t.Keep)
				find(FindPartsDiffer, partName, detail, !same,
					person != nil && (!same || !reflect.DeepEqual(own.Person, person)))
			case isMapped || isShared:
				find(FindPartsDiffer, partName, detail, mapped, person != nil)
			case !pt.partition && p.cat.relations[partName] == nil:
				find(FindPartsDiffer, partName, fmt.Sprintf("it inherits from %s, in a schema the map does not name", name),
					mapped, person != nil)
			}
		}
	}
}

// deletedContract are the contract tables a deletion removes rows of.
func (p *Plan) deletedContract() map[string]bool {
	out := map[string]bool{}
	for _, c := range p.Contract {
		if !c.Kept {
			out[c.Name] = true
		}
	}
	return out
}

// cascades finds the foreign keys a deletion could follow from the organisation's rows to rows the map does not tie to
// the organisation (W5): between two mapped tables other than the declared link of the referencing one, or from any
// other table into a contract table the deletion removes rows of, whose action cascades or sets null or a default.
// Postgres runs those actions as the referencing table's owner, outside row-level security, and the deletion's counts
// do not see them. A key of any action from a table whose entry has keep stops deleting: the kept rows would stop the
// deletion, or be deleted or changed by it. Between two mapped tables a guard is kept, which a deletion runs before it
// deletes anything; where row-level security hides the referencing table's rows from the login, no guard could see them
// and deleting fails.
func (p *Plan) cascades(entries map[string]Table) {
	chains := map[string][]link{}
	for _, t := range p.Tables {
		if t.ok {
			chains[t.Name] = t.chain
		}
	}
	contract := p.deletedContract()
	actions := map[string]string{"c": "cascades", "n": "sets null", "d": "sets a default"}
	for _, fk := range p.cat.foreignKeys {
		from, to := p.cat.byOID[fk.from], p.cat.byOID[fk.to]
		if to == nil {
			continue
		}
		toName, fromName := joinTable(to.schema, to.name), joinTable(fk.fromSchema, fk.fromTable)
		action, ok := actions[fk.onDelete]
		if !ok {
			if _, mappedTo := entries[toName]; mappedTo && entries[fromName].Keep != nil {
				p.find(Finding{Code: FindKeepBlocksParent, Table: fromName, Detail: fmt.Sprintf("constraint %s to %s has "+
					"no action on delete: the rows keep leaves in this table would stop the deletion of the rows they "+
					"point at", fk.name, toName), Counting: EffectNoted, Deleting: EffectFails})
			}
			continue
		}
		detail := fmt.Sprintf("constraint %s to %s %s on delete", fk.name, toName, action)
		if contract[toName] {
			fromContract := from != nil && from.schema == p.m.Schema && slices.Contains(contractTables, from.name)
			if fromContract && toName == joinTable(p.m.Schema, "matura_user") {
				// a person is deleted when no other organisation has a membership of them at the statement's
				// snapshot; a membership or grant another organisation writes while the statement waits, or one
				// row-level security hides, would be removed with the person by this key (W5 review)
				p.find(Finding{Code: FindCascade, Table: fromName, Detail: detail + ": deleting a person could " +
					"remove another organisation's rows of this table", Counting: EffectNoted, Deleting: EffectFails})
				continue
			}
			if fromContract {
				continue
			}
			p.find(Finding{Code: FindCascade, Table: fromName, Detail: detail + ": deleting Matura's contract rows " +
				"would change rows of this table", Counting: EffectNoted, Deleting: EffectFails})
			continue
		}
		child, mappedFrom := entries[fromName]
		if _, mappedTo := entries[toName]; !mappedTo || !mappedFrom || from == nil {
			continue // a key from outside the map is foreign-key-from-outside
		}
		if child.Keep != nil {
			// whatever the link: the rows keep leaves would be deleted by the database with the rows they point at, or
			// changed, and the count after would call that deleted (W5 review)
			what := "changed when the rows they point at are deleted"
			if fk.onDelete == "c" {
				what = "deleted with the rows they point at"
			}
			p.find(Finding{Code: FindCascade, Table: fromName, Detail: detail + ": the rows keep leaves in this table " +
				"would be " + what, Counting: EffectNoted, Deleting: EffectFails})
			continue
		}
		if child.Parent == toName {
			col, pcol := from.column(child.Column), to.column(child.ParentColumn)
			if col != nil && pcol != nil && slices.Equal(fk.cols, []int16{col.num}) &&
				slices.Equal(fk.refCols, []int16{pcol.num}) {
				continue // the declared link: every row it reaches is the organisation's, and is deleted first
			}
		}
		if p.subject(from) {
			p.find(Finding{Code: FindCascade, Table: fromName, Detail: detail + "; row-level security hides from the " +
				"login rows of this table the action could reach", Counting: EffectNoted, Deleting: EffectFails})
			continue
		}
		cc, okc := chains[fromName]
		pc, okp := chains[toName]
		if !okc || !okp {
			continue // the tables' own findings say why
		}
		p.find(Finding{Code: FindCascade, Table: fromName, Detail: detail + "; a deletion first makes sure that no " +
			"row of another organisation points at the organisation's rows", Counting: EffectNoted,
			Deleting: EffectNoted})
		p.guards = append(p.guards, guard{table: fromName, constraint: fk.name,
			s: crossRefStmt(cc, from.names(fk.cols), pc, to.names(fk.refCols), p.m.Tenant.Type)})
	}
}
