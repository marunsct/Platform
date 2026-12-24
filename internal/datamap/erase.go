// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Erasing one person inside an app (ADR 0012 §23, package W11). An erasure is the deleting half's machinery aimed at
// one person in one organisation: it takes the organisation's advisory lock, compiles the map again on its own
// connection, counts the person's rows of every table the map marks with `person`, deletes them (erase: delete) or
// clears the listed columns (erase: clear) table by table in batches of their own transactions, counts again, and is
// a success only when nothing of the person is left there and the login was shown to see the rows. Every statement on a
// table of `tables` names the organisation and the person, in the sub-select that picks a batch and in the outer
// WHERE; the person's row of a shared table of people is only ever cleared, and names the person alone.

// Erasing is the caller's statement that the person is erased from the installation and that this organisation's
// rows of them are to be erased: in maturad, that the person's account is deleted, and that the organisation is
// neither being deleted nor deleted. ErasePerson refuses to run without it, and with one made for another
// organisation or another person. The zero value confirms nothing.
type Erasing struct {
	tenant, person uuid.UUID
	// shared: the statement is for the person's rows of the shared tables only (ErasePersonShared)
	shared bool
}

// ConfirmErasing states that the person is erased and their rows of the organisation are to be erased. Call it only
// where that has been established.
func ConfirmErasing(tenant, person uuid.UUID) Erasing { return Erasing{tenant: tenant, person: person} }

// ConfirmErasingShared states that the person is erased from the installation and that their rows of the app's
// shared tables of people are to be cleared, with no organisation of theirs left to erase. Call it only where that has
// been established. It confirms nothing to ErasePerson, and ConfirmErasing nothing to ErasePersonShared.
func ConfirmErasingShared(person uuid.UUID) Erasing { return Erasing{person: person, shared: true} }

// Errors of an erasure. The report says the same in codes.
var (
	ErrErasureNotConfirmed = errors.New("datamap: no confirmation that this person is erased in this organisation")
	// ErrNoPersonMark is a map that marks no person column: there is nothing to erase by it.
	ErrNoPersonMark = errors.New("datamap: the map marks no person column")
)

// PlanErase is one table an erasure changes, as compiled.
type PlanErase struct {
	Name  string `json:"table"`
	Order int    `json:"order"`
	Erase string `json:"erase"` // delete or clear
	// Shared is a table of `shared` (a table of people): its rows are only cleared, and name no organisation.
	Shared bool `json:"shared,omitempty"`
	// Statement counts the person's rows the erasure changes; RunStatement changes one batch of them. Their parameters
	// are the organisation's id, the person's, the map's values and the batch size.
	Statement    string `json:"statement,omitempty"`
	RunStatement string `json:"run_statement,omitempty"`
}

// eraseTable is one table of an erasure with its statements.
type eraseTable struct {
	PlanErase
	count      stmt // the person's rows to change, and the kept ones
	run        stmt // one batch
	rlsSubject bool
	policies   string
}

// compileErase finds what erasing a person needs of the catalogue and writes its statements (ADR 0012 §23.3). Its
// findings stop erasing only (Erasing: fails); counting and deleting an organisation are not affected.
func (p *Plan) compileErase(entries map[string]Table) {
	m, cat := p.m, p.cat
	fails := func(code, table, column, detail string) {
		p.find(Finding{Code: code, Table: table, Column: column, Detail: detail, Counting: EffectNoted,
			Deleting: EffectNoted, Erasing: EffectFails})
	}
	rel := func(name string) *relation {
		r := cat.relations[name]
		if r == nil || !r.isTable() {
			return nil
		}
		return r
	}
	super := p.Who.Superuser

	// how a person column names the person: Matura's user id itself, or the app's id of a person in its table of
	// people, whose matura_id column holds Matura's
	ref := personRef{family: TypeUUID}
	want := TypeUUID // the family every person column must have
	peopleOK := true
	if pp := m.People; pp != nil {
		ref.family, want = pp.Type, pp.Type
		if pp.Table != "" {
			r := rel(pp.Table)
			if r == nil {
				peopleOK = false // the shared entry's missing-table says why
			} else {
				id, mid := r.column(pp.Column), r.column(pp.MaturaID)
				for _, c := range []struct {
					col  *column
					name string
					what string
				}{{id, pp.Column, "people.column"}, {mid, pp.MaturaID, "people.matura_id"}} {
					switch {
					case c.col == nil:
						fails(FindMissingColumn, pp.Table, c.name, c.what)
						peopleOK = false
					case !r.uniqueOn(c.col.num):
						fails(FindPeopleNotUnique, pp.Table, c.name, c.what+" carries no primary key or unique index "+
							"of its own: one Matura person must be one person of the app")
						peopleOK = false
					case !super && !c.col.canRead:
						fails(FindNoPrivilege, pp.Table, c.name, "no SELECT on "+c.what+", by which an erasure finds the "+
							"person")
						peopleOK = false
					}
				}
				if mid != nil && mid.family != pp.Type {
					fails(FindWrongType, pp.Table, pp.MaturaID, fmt.Sprintf("is %s; people.type says %s", mid.typ,
						pp.Type))
					peopleOK = false
				}
				if p.subject(r) {
					fails(FindNoPrivilege, pp.Table, "", "row-level security applies to the login on the table of "+
						"people: a person it cannot see there would look like one who holds no rows")
					peopleOK = false
				}
				if id != nil {
					want = id.family
				}
				schema, table, _ := strings.Cut(pp.Table, ".")
				ref.schema, ref.table, ref.id, ref.maturaID = schema, table, pp.Column, pp.MaturaID
			}
		}
	}

	// first says whether the erasure deletes the person's rows of a table, all of them, before it comes to another
	first := func(name, before string) bool {
		t := entries[name]
		at := func(n string) int {
			return slices.IndexFunc(p.Tables, func(pt PlanTable) bool { return pt.Name == n })
		}
		return t.Person != nil && t.Person.Erase == EraseDelete && t.Keep == nil && at(name) < at(before)
	}

	// check finds what stops erasing on one table; true when nothing does
	check := func(name string, r *relation, person *Person, key []int16) bool {
		ok := peopleOK
		col := r.column(person.Column) // a missing one is noteColumns' finding
		switch {
		case col == nil:
			ok = false
		case col.family != want:
			fails(FindWrongType, name, person.Column, fmt.Sprintf("is %s; the person's id it holds is %s", col.typ, want))
			ok = false
		case !super && !col.canRead:
			fails(FindNoPrivilege, name, person.Column, "no SELECT on the person column")
			ok = false
		}
		for _, c := range person.Clear {
			cc := r.column(c)
			if cc == nil {
				ok = false
				continue
			}
			if cc.notNull {
				fails(FindClearNotNull, name, c, "the column is NOT NULL, so it cannot be cleared")
				ok = false
			}
			// a column other rows point at, or one that is unique: clearing it would change those rows through the
			// key's action, or what is unique. A column that points at another row (a created_by) may be cleared: a
			// null reference changes nothing else
			if r.inKey(cc.num) || slices.ContainsFunc(cat.foreignKeys, func(fk foreignKey) bool {
				return fk.to == r.oid && slices.Contains(fk.refCols, cc.num)
			}) {
				fails(FindClearKey, name, c, "the column is part of a key, or other rows point at it: clearing it "+
					"would change those rows, or what is unique")
				ok = false
			}
			if !super && !cc.canUpdate {
				fails(FindNoPrivilege, name, c, "no UPDATE on a column to clear")
				ok = false
			}
			if !super && !cc.canRead {
				fails(FindNoPrivilege, name, c, "no SELECT on a column to clear: the erasure looks whether it still "+
					"holds a value (it never reads the value)")
				ok = false
			}
		}
		if person.Erase == EraseDelete {
			if !super && !r.canDelete {
				fails(FindNoPrivilege, name, "", "no DELETE on the table")
				ok = false
			}
			// a key with an action on delete into the table would change rows the map does not tie to the person,
			// outside row-level security and outside the counts
			actions := map[string]string{"c": "cascades", "n": "sets null", "d": "sets a default"}
			for _, fk := range cat.foreignKeys {
				if action, act := actions[fk.onDelete]; act && fk.to == r.oid {
					fails(FindEraseCascade, joinTable(fk.fromSchema, fk.fromTable), "", fmt.Sprintf("constraint %s "+
						"to %s %s on delete: erasing a person's rows of %s would change rows the map does not tie to "+
						"them", fk.name, name, action, name))
					ok = false
				} else if !act && fk.to == r.oid && !first(joinTable(fk.fromSchema, fk.fromTable), name) {
					fails(FindEraseBlocked, joinTable(fk.fromSchema, fk.fromTable), "", fmt.Sprintf("constraint %s "+
						"to %s has no action on delete, and the erasure does not delete these rows first: they would "+
						"stop the erasure of the rows of %s they point at", fk.name, name, name))
					ok = false
				}
			}
		}
		if !super {
			if key == nil {
				if !r.selectAll {
					fails(FindNoPrivilege, name, "", "no SELECT on the whole table, which an erasure by ctid needs "+
						"(the table has no key)")
					ok = false
				}
			} else {
				for _, n := range key {
					if c := r.byNum[n]; c != nil && !c.canRead {
						fails(FindNoPrivilege, name, c.name, "no SELECT on the key column an erasure picks its "+
							"batches by")
						ok = false
					}
				}
			}
		}
		return ok
	}

	var out []eraseTable
	for _, pt := range p.Tables {
		t := pt.entry
		r := rel(pt.Name)
		if t.Person == nil || r == nil {
			continue
		}
		key := r.key()
		ok := check(pt.Name, r, t.Person, key)
		if !pt.ok || !ok {
			continue // a finding says why
		}
		pr := ref
		pr.column = t.Person.Column
		et := eraseTable{PlanErase: PlanErase{Name: pt.Name, Erase: t.Person.Erase}, rlsSubject: pt.RLSSubject,
			policies: pt.policies}
		if t.Person.Erase == EraseClear {
			et.count = eraseCountStmt(pt.chain[0], pt.chain, m.Tenant.Type, pr, nil, t.Person.Clear)
			et.run = eraseClearStmt(pt.chain[0], pt.chain, m.Tenant.Type, pr, t.Person.Clear, pt.Key)
		} else {
			et.count = eraseCountStmt(pt.chain[0], pt.chain, m.Tenant.Type, pr, t.Keep, nil)
			et.run = eraseDeleteStmt(pt.chain, m.Tenant.Type, pr, t.Keep, pt.Key)
		}
		out = append(out, et)
	}
	shared := slices.Clone(m.Shared)
	slices.SortStableFunc(shared, func(a, b Shared) int { // the table of people last: the others find people by it
		isPeople := func(s Shared) int {
			if m.People != nil && m.People.Table == s.Name {
				return 1
			}
			return 0
		}
		return isPeople(a) - isPeople(b)
	})
	for _, s := range shared {
		r := rel(s.Name)
		if s.Person == nil || r == nil {
			continue
		}
		if p.subject(r) {
			fails(FindNoPrivilege, s.Name, "", "row-level security applies to the login on this shared table: nothing "+
				"could show that a zero there is true")
			continue
		}
		key := r.key()
		if !check(s.Name, r, s.Person, key) {
			continue
		}
		pr := ref
		pr.column = s.Person.Column
		schema, table, _ := strings.Cut(s.Name, ".")
		head := link{schema: schema, table: table, parts: r.spread()}
		out = append(out, eraseTable{PlanErase: PlanErase{Name: s.Name, Erase: EraseClear, Shared: true},
			count: eraseCountStmt(head, nil, "", pr, nil, s.Person.Clear),
			run:   eraseClearStmt(head, nil, "", pr, s.Person.Clear, r.names(key))})
	}
	for i := range out {
		out[i].Order = i + 1
		out[i].Statement, out[i].RunStatement = out[i].count.SQL, out[i].run.SQL
		p.Erase = append(p.Erase, out[i].PlanErase)
	}
	p.erase = out
	if ref.table != "" && peopleOK {
		p.known = personKnownStmt(ref)
	}
	p.unmarkedPeople(entries)
}

// inKey says whether a column is part of the primary key or of a unique index.
func (r *relation) inKey(num int16) bool {
	return slices.Contains(r.primaryKey, num) || slices.ContainsFunc(r.uniques, func(u []int16) bool {
		return slices.Contains(u, num)
	})
}

// unmarkedPeople reports the columns of mapped tables that refer to a person by a foreign key, to the app's table of
// people or to Matura's matura_user, and that the map does not mark: erasing a person leaves those rows as they are
// (ADR 0012 §23.2). Noted, never a stop: the map decides what is a person's.
func (p *Plan) unmarkedPeople(entries map[string]Table) {
	m, cat := p.m, p.cat
	targets := map[uint32]string{} // relation: the table people are named in
	nums := map[uint32]int16{}     // relation: the column they are named by
	addTarget := func(name, column string) {
		if r := cat.relations[name]; r != nil && r.isTable() {
			if c := r.column(column); c != nil {
				targets[r.oid], nums[r.oid] = name, c.num
			}
		}
	}
	if m.People != nil && m.People.Table != "" {
		addTarget(m.People.Table, m.People.Column)
	}
	addTarget(joinTable(m.Schema, "matura_user"), "id")
	marked := map[string]string{}
	for _, t := range m.Tables {
		if t.Person != nil {
			marked[t.Name] = t.Person.Column
		}
	}
	shared := map[string]bool{}
	for _, s := range m.Shared {
		shared[s.Name] = true
		if s.Person != nil {
			marked[s.Name] = s.Person.Column
		}
	}
	for _, fk := range cat.foreignKeys {
		target, ok := targets[fk.to]
		if !ok || len(fk.cols) != 1 || !slices.Equal(fk.refCols, []int16{nums[fk.to]}) {
			continue
		}
		from := cat.byOID[fk.from]
		if from == nil {
			continue
		}
		name := joinTable(from.schema, from.name)
		if _, mapped := entries[name]; !mapped && !shared[name] {
			continue
		}
		col := from.byNum[fk.cols[0]]
		if col == nil || marked[name] == col.name {
			continue
		}
		p.find(Finding{Code: FindPersonUnmarked, Table: name, Column: col.name, Detail: fmt.Sprintf("refers to a "+
			"person in %s (constraint %s) and carries no person mark: erasing a person leaves these rows as they are",
			target, fk.name), Counting: EffectNoted, Deleting: EffectNoted, Erasing: EffectNoted})
	}
}

// failingErase names the findings that stop erasing.
func (p *Plan) failingErase() string {
	var out []string
	for _, f := range p.Findings {
		if f.Erasing == EffectFails || f.Counting == EffectFails {
			s := f.Code
			if where := strings.Trim(f.Table+"."+f.Column, "."); where != "" {
				s += " (" + where + ")"
			}
			out = append(out, s)
		}
	}
	return strings.Join(slices.Compact(out), ", ")
}

// ErasePerson erases a person's rows of the organisation by the map (ADR 0012 §23, kind erase): in every table whose
// entry marks a person column, it deletes the organisation's rows that name the person (erase: delete, leaving what
// keep keeps) or clears the columns person.clear lists in them (erase: clear); in a shared table of people it clears
// the person's own row. It returns a nil error only when the result is erased: every marked table counts nothing of the
// person beyond the kept rows afterwards, and the login was shown to see the rows (Options.Before, Options.Sample and
// Options.Proven as for a deletion). Any other end is an error with a report of how far it went: running (the budget
// ended, ErrUnfinished), rows_remain, unproven or failed. What was erased stays erased; running it again counts and
// goes on.
//
// The plan's login must be delete or owner. The plan is compiled again on c before anything else.
func (p *Plan) ErasePerson(ctx context.Context, c *pgx.Conn, tenant, person uuid.UUID, confirm Erasing,
	o Options) (Report, error) {
	r := p.newReport(KindErase, tenant, o)
	switch {
	case tenant == uuid.Nil || person == uuid.Nil || confirm.shared || confirm.tenant != tenant ||
		confirm.person != person:
		return refuse(&r, &RunError{Code: "confirmation"}, ErrErasureNotConfirmed)
	case p.Login != LoginDelete && p.Login != LoginOwner:
		return refuse(&r, &RunError{Code: "login"}, fmt.Errorf("datamap: a %q login does not erase", p.Login))
	}
	return p.eraseRun(ctx, c, tenant, person, o, false, false)
}

// ErasePersonShared clears a person's rows of the shared entries the map marks with `person` (the person's own row of
// the app's table of people), and nothing else: no row of `tables`, so no organisation's rows, and no organisation's
// condition (ADR 0012 §23.7). It is for a person erased from the installation when no organisation of theirs is left
// to run ErasePerson for (every one is being deleted, or deleted): an organisation's deletion removes its own rows, and
// leaves the shared ones. The same guarantees hold as for ErasePerson: the key is the person's Matura id, through
// unique columns only; the rows are cleared, never deleted; counts before and after, the count guard, batches and the
// budget. It takes an advisory lock of the person rather than of an organisation, so that one engine at a time clears
// them. Its report names no organisation (tenant_id is empty). A nil error means erased.
func (p *Plan) ErasePersonShared(ctx context.Context, c *pgx.Conn, person uuid.UUID, confirm Erasing,
	o Options) (Report, error) {
	r := p.newReport(KindErase, uuid.Nil, o)
	r.TenantID = ""
	switch {
	case person == uuid.Nil || !confirm.shared || confirm.person != person || confirm.tenant != uuid.Nil:
		return refuse(&r, &RunError{Code: "confirmation"}, ErrErasureNotConfirmed)
	case p.Login != LoginDelete && p.Login != LoginOwner:
		return refuse(&r, &RunError{Code: "login"}, fmt.Errorf("datamap: a %q login does not erase", p.Login))
	}
	return p.eraseRun(ctx, c, uuid.Nil, person, o, false, true)
}

// EraseSharedDryRun is ErasePersonShared that writes nothing: a count of the person's rows of the marked shared
// entries, in read-only transactions, with no lock and no confirmation.
func (p *Plan) EraseSharedDryRun(ctx context.Context, c *pgx.Conn, person uuid.UUID, o Options) (Report, error) {
	return p.eraseRun(ctx, c, uuid.Nil, person, o, true, true)
}

// EraseDryRun is an erasure that writes nothing: the same compilation and refusals, and a count of the person's rows of
// the organisation in every marked table, in the order the erasure would take, each in a read-only transaction. Its
// report is of kind erase with dry_run set and the result counted; when an erasure would be refused it is failed, with
// the counts, and an error. It needs no confirmation and no lock.
func (p *Plan) EraseDryRun(ctx context.Context, c *pgx.Conn, tenant, person uuid.UUID, o Options) (Report, error) {
	return p.eraseRun(ctx, c, tenant, person, o, true, false)
}

// eraseRun is an erasure or its dry run. shared: only the marked shared entries, with no organisation (tenant is nil).
func (p *Plan) eraseRun(ctx context.Context, c *pgx.Conn, tenant, person uuid.UUID, o Options, dry, shared bool) (Report,
	error) {
	r := p.newReport(KindErase, tenant, o)
	r.DryRun = dry
	if shared {
		r.TenantID = ""
	}
	if c.Config().DefaultQueryExecMode == pgx.QueryExecModeSimpleProtocol {
		return refuse(&r, runError(errSimpleProtocol, ""), errSimpleProtocol)
	}
	if person == uuid.Nil || (tenant == uuid.Nil) != shared {
		return refuse(&r, &RunError{Code: "confirmation"}, ErrErasureNotConfirmed)
	}
	if !p.m.HasPerson() || (shared && !p.m.HasSharedPerson()) {
		return refuse(&r, &RunError{Code: "no-person-mark"}, ErrNoPersonMark)
	}
	size := o.Batch
	if size == 0 {
		size = p.m.Delete.Batch
	}
	if size < 1 || size > maxBatch {
		return refuse(&r, &RunError{Code: "plan"}, fmt.Errorf("datamap: a batch of %d rows; it must be 1 to %d",
			size, maxBatch))
	}
	fresh, err := Compile(ctx, c, p.m, p.Login)
	if err != nil {
		return refuse(&r, runError(err, ""), err)
	}
	fresh.App, fresh.Service = p.App, p.Service
	r = fresh.newReport(KindErase, tenant, o)
	r.DryRun = dry
	// the tables this erasure changes: every marked one, or, for the shared rows only, the marked shared entries
	tables := fresh.erase
	id, pid := tenant.String(), person.String()
	lockID := id
	if shared {
		r.TenantID = ""
		tables = slices.DeleteFunc(slices.Clone(tables), func(et eraseTable) bool { return !et.Shared })
		// no organisation is named: the session's organisation setting is empty (no shared entry is under row-level
		// security for the login; the plan refuses one that is), and the lock is the person's, in a key no
		// organisation's id takes
		id, lockID = "", "person:"+pid
	}
	if fresh.Hash != p.Hash {
		return refuse(&r, &RunError{Code: "plan"}, errors.New("datamap: the map changed while compiling"))
	}
	var stop *RunError // a dry run goes on counting where an erasure would stop, and says why at the end
	var stopErr error
	if !fresh.CanErase() {
		stop = &RunError{Code: "plan"}
		stopErr = fmt.Errorf("datamap: the plan has findings that stop erasing: %s", fresh.failingErase())
		if !dry || !fresh.CanCount() {
			return refuse(&r, stop, stopErr)
		}
	}
	if !dry {
		got, err := fresh.lock(ctx, c, lockID)
		if err != nil {
			return refuse(&r, runError(err, ""), err)
		}
		if !got {
			return refuse(&r, &RunError{Code: "busy"}, ErrBusy)
		}
		defer fresh.unlock(ctx, c, lockID)
	}
	limits := Options{StatementTimeout: o.StatementTimeout, LockTimeout: o.LockTimeout}

	// the count before: the dry run's answer, the count guard's measure, and part of the proof afterwards
	for _, et := range tables {
		tr := TableReport{Table: et.Name, Order: et.Order, Erase: et.Erase}
		if et.rlsSubject {
			tr.Policies = et.policies
		}
		var n, kept int64
		if err := fresh.eraseOne(ctx, c, id, pid, limits, et.count, &n, &kept); err != nil {
			r.Tables = append(r.Tables, tr)
			return refuse(&r, runError(err, et.Name), err)
		}
		tr.Counted, tr.Kept, tr.Remaining = n, kept, n-kept
		if n > 0 && et.rlsSubject {
			tr.Proof = ProofRows
		}
		r.Tables = append(r.Tables, tr)
	}
	retotal(&r)
	// Person columns that hold the app's own id of a person find them only through the app's table of people. When
	// that table has no row for the person (they never used the app, or the app removed the row itself when it heard
	// user.deleted), every count is zero whatever the tables hold under the app's id: the report says so, so that
	// "erased" with nothing counted is not read as more than it is.
	if fresh.known.SQL != "" && r.Totals.Counted == 0 {
		var n int64
		if err := fresh.eraseOne(ctx, c, id, pid, limits, fresh.known, &n); err != nil {
			return refuse(&r, runError(err, ""), err)
		}
		if n == 0 {
			r.Findings = append(slices.Clone(r.Findings), Finding{Code: FindPersonUnknown, Table: fresh.m.People.Table,
				Column: fresh.m.People.MaturaID, Detail: "the table of people holds no row for this person: rows that " +
					"name them by the app's own id, if any are left, could not be found", Counting: EffectNoted,
				Deleting: EffectNoted, Erasing: EffectNoted})
		}
	}
	if dry {
		if stop != nil {
			return refuse(&r, stop, stopErr)
		}
		r.Result = ResultCounted
		finish(&r)
		return r, nil
	}

	d := drainer{p: fresh, c: c, id: id, person: pid, o: o, size: size, b: newBudget(o), r: &r}
	for i, et := range tables {
		tr := &r.Tables[i]
		start := time.Now()
		done := &tr.Deleted
		if et.Erase == EraseClear {
			done = &tr.Cleared
		}
		// a table where the count before found nothing of the person is not written to at all: the count after
		// catches a row written since. The guard's measure is what the count before found to change: the kept rows
		// are not part of it
		var err error
		if tr.Counted-tr.Kept > 0 {
			err = d.drain(ctx, et.run, false, tr.Counted-tr.Kept, done, nil, &tr.Batches)
		}
		tr.MS = time.Since(start).Milliseconds()
		if err != nil {
			return d.stopped(ctx, tr.Table, err)
		}
	}

	// the count after: nothing of the person is left beyond the kept rows
	for i, et := range tables {
		tr := &r.Tables[i]
		var n, kept int64
		if err := fresh.eraseOne(ctx, c, id, pid, limits, et.count, &n, &kept); err != nil {
			estimate(&r)
			return refuse(&r, runError(err, et.Name), err)
		}
		tr.Kept, tr.Remaining = kept, n-kept
	}
	proof := fresh.eraseProof
	if shared {
		proof = func(ctx context.Context, c *pgx.Conn, _ uuid.UUID, limits, o Options, r *Report) error {
			return fresh.eraseSharedProof(ctx, c, tables, limits, o, r)
		}
	}
	if err := proof(ctx, c, tenant, limits, o, &r); err != nil {
		retotal(&r)
		return refuse(&r, runError(err, ""), err)
	}
	retotal(&r)
	r.Error = nil
	switch {
	case r.Totals.Remaining > 0:
		r.Result, r.Error = ResultRowsRemain, &RunError{Code: "rows-remain"}
		finish(&r)
		return r, fmt.Errorf("%w: %s", ErrRowsRemain, remainingTables(r))
	case !r.Runner.Proven:
		r.Result, r.Error = ResultUnproven, &RunError{Code: "unproven"}
		finish(&r)
		return r, fmt.Errorf("%w of %s; give other live organisations to look at (Options.Sample)", ErrUnproven,
			strings.Join(r.Runner.Unproven, ", "))
	}
	r.Result = ResultErased
	finish(&r)
	return r, nil
}

// eraseOne runs one statement that names the organisation and the person, in a read-only transaction of its own.
func (p *Plan) eraseOne(ctx context.Context, c *pgx.Conn, tenant, person string, o Options, s stmt,
	dest ...any) error {
	tx, err := p.begin(ctx, c, tenant, o, pgx.ReadOnly)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read only
	return tx.QueryRow(ctx, s.SQL, s.bindAll(tenant, person, 0)...).Scan(dest...)
}

// eraseProof judges whether the erasure's zeros mean anything (ADR 0012 §23.3). Per marked table where row-level
// security applies to the login: the person's rows counted before, or a row of the organisation seen there now
// (rows); an earlier run's count of the person's rows with the same login, map and policies (before, Options.Before);
// another live organisation's row (other, Options.Sample); else none. And for the run as a whole: the login reads the
// app's live data (a row of the organisation, or of a sampled one, in some mapped table).
func (p *Plan) eraseProof(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, limits, o Options, r *Report) error {
	byName := map[string]PlanTable{}
	for _, t := range p.Tables {
		if t.ok {
			byName[t.Name] = t
		}
	}
	exists := func(org uuid.UUID, t PlanTable) (bool, error) {
		var n int64
		err := p.one(ctx, c, org.String(), limits, t.exists, &n)
		return n > 0, err
	}
	sawLive := r.Totals.Counted > 0
	r.Runner.Unproven = nil
	want := map[string]bool{}
	for i := range r.Tables {
		tr := &r.Tables[i]
		t, mapped := byName[tr.Table]
		if !mapped || !t.RLSSubject {
			tr.Proof = "" // a shared table is never subject (the plan refuses it), and a table without policies needs no proof
			continue
		}
		r.Runner.SawRows = r.Runner.SawRows || tr.Counted > 0
		if tr.Counted > 0 {
			tr.Proof = ProofRows
			continue
		}
		found, err := exists(tenant, t)
		if err != nil {
			return err
		}
		if found {
			tr.Proof, sawLive = ProofRows, true
			r.Runner.SawRows = true
			continue
		}
		if b, ok := o.Before[tr.Table]; ok && b.Counted > 0 && b.Policies == tr.Policies {
			tr.Proof, sawLive = ProofBefore, true
			continue
		}
		tr.Proof = ProofNone
		want[tr.Table] = true
	}
	if !sawLive { // a row of the organisation in any mapped table: the login reads the live database
		for _, t := range p.Tables {
			if !t.ok {
				continue
			}
			found, err := exists(tenant, t)
			if err != nil {
				return err
			}
			if found {
				sawLive = true
				break
			}
		}
	}
	for _, org := range o.Sample {
		if org == tenant || (len(want) == 0 && sawLive) {
			continue
		}
		for _, t := range p.Tables {
			if !t.ok || !(want[t.Name] || !sawLive) {
				continue
			}
			found, err := exists(org, t)
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			sawLive = true
			if want[t.Name] {
				delete(want, t.Name)
				for i := range r.Tables {
					if r.Tables[i].Table == t.Name {
						r.Tables[i].Proof = ProofOther
					}
				}
			}
		}
	}
	for i := range r.Tables {
		tr := &r.Tables[i]
		if tr.Proof == ProofNone && o.Proven {
			tr.Proof = ProofRows // the caller's own word (CLI)
		}
		if tr.Proof == ProofNone {
			r.Runner.Unproven = append(r.Runner.Unproven, tr.Table)
		}
	}
	r.Runner.SawLive = sawLive || o.Proven
	r.Runner.Proven = r.Runner.SawLive && len(r.Runner.Unproven) == 0
	return nil
}

// eraseSharedProof judges the zeros of an erasure of the shared rows only (ADR 0012 §23.7). A shared entry under
// row-level security for the login stops the plan, so a count there is of every row; what is left to show is that the
// login reads the app's live database: the person's rows were counted, or a marked shared table holds any row at all.
func (p *Plan) eraseSharedProof(ctx context.Context, c *pgx.Conn, tables []eraseTable, limits, o Options,
	r *Report) error {
	r.Runner.Unproven = nil
	sawLive := r.Totals.Counted > 0 || o.Proven
	for _, et := range tables {
		if sawLive {
			break
		}
		var n int64
		if err := p.eraseOne(ctx, c, "", "", limits, anyRowStmt(et.Name), &n); err != nil {
			return err
		}
		sawLive = n > 0
	}
	for i := range r.Tables {
		r.Tables[i].Proof = ""
	}
	r.Runner.SawLive = sawLive
	r.Runner.Proven = sawLive
	if !sawLive {
		for _, et := range tables {
			r.Runner.Unproven = append(r.Runner.Unproven, et.Name)
		}
	}
	return nil
}
