// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
)

// Finding is something Compile found. It holds names and codes only, never a value of a row.
type Finding struct {
	Code   string `json:"code"`
	Table  string `json:"table,omitempty"`
	Column string `json:"column,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Counting is the effect on plan and check; Deleting on delete (W5).
	Counting Effect `json:"counting"`
	Deleting Effect `json:"deleting"`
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

	m   Map
	cat *catalog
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

	entry    Table
	chain    []link
	count    stmt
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

	rlsSubject bool
	count      stmt
}

// link is one table of a chain.
type link struct {
	schema, table     string
	form              Form
	column            string
	parentColumn      string // FormParent: the parent's column that column names
	before, separator string // FormPrefix
}

// Map is the normalised map the plan was compiled from.
func (p *Plan) Map() Map { return p.m }

// CanCount says whether no finding stops counting.
func (p *Plan) CanCount() bool {
	return !slices.ContainsFunc(p.Findings, func(f Finding) bool { return f.Counting == EffectFails })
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
	if who != LoginCheck && who != LoginDelete && who != LoginOwner {
		return nil, fmt.Errorf("datamap: login %q is not check, delete or owner", who)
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
			pt.Statement = pt.count.SQL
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

// noteColumns reports person and secret columns that do not exist; nothing counts by them, so counting goes on.
func (p *Plan) noteColumns(table string, r *relation, person *Person, secret []string) {
	var cols []string
	if person != nil {
		cols = append(append(cols, person.Column), person.Clear...)
	}
	cols = append(cols, secret...)
	for _, c := range cols {
		if r.column(c) == nil {
			p.find(Finding{Code: FindMissingColumn, Table: table, Column: c, Detail: "named by person or secret",
				Counting: EffectNoted, Deleting: EffectNoted})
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
		default:
			pc.count = contractStmt(schema, name)
		}
		pc.Statement = pc.count.SQL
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
	if p.Login == LoginCheck {
		for name := range entries {
			if r := p.cat.relations[name]; r != nil && r.selectAll {
				p.find(Finding{Code: FindWideGrant, Table: name, Detail: "the login may read every column; a check " +
					"login needs the key columns only (matura data grants)", Counting: EffectNoted, Deleting: EffectNoted})
			}
		}
	}
}
