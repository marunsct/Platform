// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

// Purposes of a registered login (ADR 0012 §4.6).
const (
	PurposeCheck  = "check"
	PurposeDelete = "delete"
	// PurposeExport reads every column of the mapped tables but the secret ones (ADR 0012 §4.9, W10).
	PurposeExport = "export"
)

// grantSet is what a login needs, table by table.
type grantSet struct {
	database string
	columns  map[string]map[string]string // table: column: why (empty: a key column)
	whole    map[string]string            // table: why it needs SELECT on every column
	deletes  []string
	contract []string // contract tables a deletion removes rows of (Plan.Grants, purpose delete)
	// updates are the columns an erasure of a person clears, table by table (person.clear, W11)
	updates map[string][]string
	notes   []string
}

// addErasure adds what erasing a person needs (ADR 0012 §23.5): SELECT on the person columns, on the columns to clear
// (the erasure looks whether they still hold a value, and never reads one) and on the people table's two columns, and
// UPDATE on the columns to clear.
func (g *grantSet) addErasure(m Map) {
	add := func(table string, person *Person) {
		if person == nil {
			return
		}
		g.add(table, person.Column, "the person column an erasure finds a person's rows by")
		for _, c := range person.Clear {
			g.add(table, c, "an erasure clears it, and looks only whether it still holds a value")
		}
		if len(person.Clear) > 0 {
			g.updates[table] = person.Clear
		}
	}
	for _, t := range m.Tables {
		add(t.Name, t.Person)
	}
	for _, s := range m.Shared {
		add(s.Name, s.Person)
	}
	if p := m.People; p != nil && p.Table != "" {
		g.add(p.Table, p.Column, "people.column: an erasure finds the person's id in the app by it")
		g.add(p.Table, p.MaturaID, "people.matura_id: Matura's id of the person")
	}
}

func (g *grantSet) add(table, column, why string) {
	if g.columns[table] == nil {
		g.columns[table] = map[string]string{}
	}
	if _, ok := g.columns[table][column]; !ok || why == "" {
		g.columns[table][column] = why
	}
}

// Grants prints the statements that make a least-privilege login for the map, offline (ADR 0012 §4.6): SELECT on the
// key columns only, and for purpose delete DELETE on the tables of `tables` and, where the map erases a person by
// clearing columns, UPDATE on those columns only (§23.5). Without the database it cannot know the
// primary keys a deletion batches by, nor the columns the app's policies read in other tables: Plan.Grants does.
// Matura never runs these statements.
func Grants(m Map, purpose, role string) (string, error) {
	if purpose == PurposeExport {
		return "", fmt.Errorf("an export login reads every column but the secret ones: the columns come from the " +
			"database, so give --from-database")
	}
	mm, err := cloneMap(m)
	if err != nil {
		return "", err
	}
	if err := mm.normalize(); err != nil {
		return "", &InvalidError{Msg: "data map: " + err.Error()}
	}
	g, err := newGrantSet(purpose, role)
	if err != nil {
		return "", err
	}
	for _, n := range (&Plan{m: mm}).needs() {
		g.add(n.table, n.column, "")
	}
	if purpose == PurposeDelete {
		g.addFolderColumns(mm)
		g.addErasure(mm)
		g.notes = append(g.notes, "Add the primary-key columns of each table to its SELECT list, or run "+
			"`matura data grants --from-database`, which reads them.")
	}
	g.notes = append(g.notes, "Policies of the app that read columns of other tables need those columns too; "+
		"`matura data grants --from-database` adds them.",
		"If the database holds Matura's contract tables (matura_*), `--from-database` adds their key columns.")
	g.deletesFrom(mm)
	return g.write(mm, purpose, role), nil
}

// Grants prints the statements for the plan's database: the key columns, the primary keys a deletion batches by,
// the contract tables found, and the columns the app's policies read in other tables.
func (p *Plan) Grants(purpose, role string) (string, error) {
	g, err := newGrantSet(purpose, role)
	if err != nil {
		return "", err
	}
	g.database = p.Who.Database
	for _, n := range p.needs() {
		g.add(n.table, n.column, "")
	}
	for _, pc := range p.cat.policyColumns {
		on := p.cat.byOID[pc.on]
		if on == nil || !on.rls {
			continue
		}
		onName := joinTable(on.schema, on.name)
		if !slices.ContainsFunc(p.m.Tables, func(t Table) bool { return t.Name == onName }) &&
			!slices.ContainsFunc(p.m.Shared, func(s Shared) bool { return s.Name == onName && s.Column != "" }) {
			continue
		}
		if strings.Contains(pc.schema, ".") || strings.Contains(pc.table, ".") {
			// a name with a dot cannot be written in the "schema.table" form the grants are kept in
			g.notes = append(g.notes, fmt.Sprintf("The policy %s of %s reads %s of the table %s, whose name holds a "+
				"dot: grant SELECT on that column yourself.", pc.policy, onName, pc.column, quote(pc.schema, pc.table)))
			continue
		}
		g.add(joinTable(pc.schema, pc.table), pc.column, "read by the policy "+pc.policy+" of "+onName)
	}
	for _, l := range p.crossLinks() {
		why := "the isolation check compares the organisations of " + l.child.Name + " and " + l.parent.Name
		g.add(l.child.Name, l.fkColumn, why)
		g.add(l.parent.Name, l.refColumn, why)
	}
	if purpose == PurposeExport {
		g.notes = append(g.notes, "Columns marked secret in the map are left out; a column added later needs a new grant.")
		for _, t := range p.Tables {
			r := p.cat.relations[t.Name]
			if r == nil || (t.entry.Export != nil && !*t.entry.Export) {
				continue
			}
			for _, c := range r.byNum {
				if !slices.Contains(t.entry.Secret, c.name) {
					g.add(t.Name, c.name, "")
				}
			}
		}
	}
	if purpose == PurposeDelete {
		g.addFolderColumns(p.m)
		g.addErasure(p.m)
		// a shared table an erasure clears is batched by its key, or by ctid
		for _, e := range p.Erase {
			r := p.cat.relations[e.Name]
			if !e.Shared || r == nil {
				continue
			}
			if key := r.key(); key == nil {
				g.whole[e.Name] = "no primary key: an erasure clears by ctid, which needs SELECT on the whole table"
			} else {
				for _, k := range r.names(key) {
					g.add(e.Name, k, "")
				}
			}
		}
		for _, t := range p.Tables {
			if len(t.Key) == 0 {
				g.whole[t.Name] = "no primary key: a deletion goes by ctid, which needs SELECT on the whole table"
				continue
			}
			for _, k := range t.Key {
				g.add(t.Name, k, "")
			}
		}
		// Matura's contract tables a deletion removes rows of (ADR 0012 §4.7), by their keys
		for _, c := range p.Contract {
			r := p.cat.relations[c.Name]
			if c.Kept || r == nil {
				continue
			}
			for _, k := range r.names(r.key()) {
				g.add(c.Name, k, "")
			}
			g.contract = append(g.contract, c.Name)
		}
	}
	for _, f := range p.Findings {
		if f.Code == FindPolicyFunction {
			g.notes = append(g.notes, fmt.Sprintf("%s: %s.", f.Table, f.Detail))
		}
	}
	g.deletesFrom(p.m)
	return g.write(p.m, purpose, role), nil
}

// addFolderColumns adds the columns that name the app's folders and files (`files`): the agent reads them before it
// deletes the rows, and a login that cannot is refused when it is about to remove them.
func (g *grantSet) addFolderColumns(m Map) {
	for _, f := range m.Files {
		if f.Layout != "folder-per-tenant" {
			g.add(f.Table, f.Column, "names the folders or files of "+f.Root+" (the agent removes them before the rows)")
		}
	}
}

func newGrantSet(purpose, role string) (*grantSet, error) {
	if purpose != PurposeCheck && purpose != PurposeDelete && purpose != PurposeExport {
		return nil, fmt.Errorf("purpose must be check, delete or export")
	}
	if err := checkIdent(role); err != nil {
		return nil, fmt.Errorf("role: %s", err)
	}
	return &grantSet{columns: map[string]map[string]string{}, whole: map[string]string{},
		updates: map[string][]string{}}, nil
}

func (g *grantSet) deletesFrom(m Map) {
	for _, t := range m.Tables {
		g.deletes = append(g.deletes, t.Name)
	}
	g.deletes = append(g.deletes, g.contract...)
}

func (g *grantSet) write(m Map, purpose, role string) string {
	var b strings.Builder
	line := func(s string) { b.WriteString(s + "\n") }
	// comments hold names read from the catalogue, which may hold any character: a line break in one must not end
	// the comment and start a statement
	comment := func(s string) {
		line("-- " + strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return '?'
			}
			return r
		}, s))
	}
	line(fmt.Sprintf("-- A %s login for Matura, for the data map %s (ADR 0012 §4.6).", purpose, m.Hash()))
	line("-- Run as the owner of the tables. Matura never runs these statements.")
	switch purpose {
	case PurposeCheck:
		line("-- It can read the key columns of the mapped tables and nothing else: no content, no secret column.")
	case PurposeExport:
		line("-- It can read every column of the mapped tables but the secret ones, and nothing else. It cannot write.")
	default:
		if len(g.updates) > 0 {
			line("-- It can read the key columns and delete rows of the mapped tables, and set to null the columns an " +
				"erasure of a person clears; nothing else.")
		} else {
			line("-- It can read the key columns and delete rows of the mapped tables; nothing else.")
		}
	}
	for _, n := range g.notes {
		comment(n)
	}
	line(grantRoleSQL(role))
	line(grantPasswordSQL(role))
	line(grantConnectSQL(g.database, role))
	tables := slices.Sorted(maps.Keys(g.columns))
	for t := range g.whole {
		if !slices.Contains(tables, t) {
			tables = append(tables, t)
		}
	}
	slices.Sort(tables)
	var schemas []string
	for _, t := range tables {
		s, _, _ := strings.Cut(t, ".")
		if !slices.Contains(schemas, s) {
			schemas = append(schemas, s)
		}
	}
	for _, s := range schemas {
		line(grantUsageSQL(s, role))
	}
	for _, t := range tables {
		schema, table, _ := strings.Cut(t, ".")
		if why, ok := g.whole[t]; ok {
			comment(t + ": " + why)
			line(grantSelectSQL(schema, table, nil, role))
			continue
		}
		cols := slices.Sorted(maps.Keys(g.columns[t]))
		for _, c := range cols {
			if why := g.columns[t][c]; why != "" {
				comment(t + "." + c + ": " + why)
			}
		}
		line(grantSelectSQL(schema, table, cols, role))
	}
	if purpose == PurposeDelete {
		for _, t := range g.deletes {
			schema, table, _ := strings.Cut(t, ".")
			line(grantDeleteSQL(schema, table, role))
		}
		for _, t := range slices.Sorted(maps.Keys(g.updates)) {
			schema, table, _ := strings.Cut(t, ".")
			comment(t + ": erasing a person sets these columns to null (person.clear); nothing else is updated")
			line(grantUpdateSQL(schema, table, g.updates[t], role))
		}
	}
	return b.String()
}
