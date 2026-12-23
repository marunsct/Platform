// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// InvalidError is a map that breaks a rule of ADR 0012 §3; maturad answers it with 422.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

func invalid(format string, a ...any) error { return &InvalidError{Msg: fmt.Sprintf(format, a...)} }

// Limits of ADR 0012 §3.
const (
	maxServices   = 8
	maxOutside    = 32
	maxSession    = 8
	maxTables     = 500
	maxShared     = 100
	maxHoldings   = 16 // files, objects and keys, each
	maxChain      = 8  // parent links from a table to the one that holds the organisation's column or prefix
	maxKeep       = 8
	maxKeepValue  = 64
	maxText       = 200
	maxSecret     = 32
	maxAppExport  = 300
	maxClear      = 16
	maxDataBytes  = 256 << 10
	minBatch      = 100
	maxBatch      = 10000
	defaultBatch  = 1000
	maxPrefix     = 200
	tenantIDToken = "{tenant_id}"
)

var (
	sessionKeyRE   = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,30}\.[a-z_][a-z0-9_]{0,30}$`)
	sessionValueRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{0,64}$`)
	beforeRE       = regexp.MustCompile(`^[A-Za-z0-9_:./-]{0,32}$`)
	logicalNameRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	prefixRE       = regexp.MustCompile(`^[A-Za-z0-9_./:-]*$`)
	separators     = []string{".", ":", "/", "|", "#"}
	layouts        = []string{"folder-per-row", "file-per-row", "folder-per-tenant"}
)

// Normalize fills the defaults of ADR 0012 §3, writes every table name as schema.table, sorts what has no order,
// and refuses what the rules do not allow. services are the app's storage services, normalised.
func (d *Data) Normalize(services []Service) error {
	if d.raw != nil {
		dec := json.NewDecoder(bytes.NewReader(d.raw))
		dec.DisallowUnknownFields()
		type plain Data
		if err := dec.Decode(new(plain)); err != nil {
			return invalid("data: %s", strings.TrimPrefix(err.Error(), "json: "))
		}
		d.raw = nil
	}
	if d.Version != 1 {
		return invalid("data: version must be 1")
	}
	if len(d.Services) == 0 || len(d.Services) > maxServices {
		return invalid("data: services must name 1 to %d postgres services of the app", maxServices)
	}
	for _, name := range slices.Sorted(maps.Keys(d.Services)) {
		i := slices.IndexFunc(services, func(s Service) bool { return s.Name == name })
		switch {
		case i < 0:
			return invalid("data: service %q is not a storage service of the app", name)
		case services[i].Kind != "postgres":
			return invalid("data: service %q is %s; a map is for postgres services (Matura removes a valkey "+
				"binding's keys itself)", name, services[i].Kind)
		case !slices.Contains(services[i].Modes, "shared"):
			return invalid("data: service %q does not list the mode shared; a map describes shared tables, and "+
				"Matura drops a schema or database of one organisation whole", name)
		case d.Services[name] == nil:
			return invalid("data: service %q has no map", name)
		}
		if err := d.Services[name].normalize(); err != nil {
			return invalid("data: service %q: %s", name, err)
		}
	}
	if len(d.Outside) > maxOutside {
		return invalid("data: outside may hold at most %d entries", maxOutside)
	}
	for i := range d.Outside {
		o := &d.Outside[i]
		if err := plainText(&o.What, true); err != nil {
			return invalid("data: outside %d: what %s", i+1, err)
		}
		if !slices.Contains([]string{"app", "customer", "operator"}, o.Who) {
			return invalid("data: outside %d: who must be app, customer or operator", i+1)
		}
	}
	if len(d.Outside) == 0 {
		d.Outside = nil
	}
	if b, _ := json.Marshal(d); len(b) > maxDataBytes {
		return invalid("data: the block is %d KB; at most %d KB", len(b)>>10, maxDataBytes>>10)
	}
	return nil
}

// plainText trims s and checks it is 1 to 200 characters on one line (or empty, when not required).
func plainText(s *string, required bool) error {
	*s = strings.TrimSpace(*s)
	switch {
	case *s == "" && required:
		return fmt.Errorf("is required")
	case utf8.RuneCountInString(*s) > maxText:
		return fmt.Errorf("must be at most %d characters", maxText)
	case strings.ContainsFunc(*s, unicode.IsControl):
		return fmt.Errorf("must be plain text on one line")
	}
	return nil
}

// extensionSettings are the namespaces of settings that well-known extensions and Postgres's own modules read: most
// need a superuser to set, so a check that tried would fail and hold the deletion, and some change what the server
// logs or does.
var extensionSettings = []string{"auto_explain", "citus", "timescaledb", "pgaudit", "plpgsql", "pglogical", "anon",
	"pgsodium", "postgis", "pgrouting", "plv8", "plperl", "plpython3u", "pltcl", "bdr", "orafce",
	"babelfishpg_tsql", "pgml", "vectors", "sepgsql", "session_preload", "cron", "repmgr"}

func (m *Map) normalize() error {
	if m.Delete.By == "" {
		m.Delete.By = ByApp
	}
	if !slices.Contains([]string{ByApp, ByMatura, ByAgent}, m.Delete.By) {
		return fmt.Errorf("delete.by must be app, matura or agent")
	}
	if m.Delete.Batch == 0 {
		m.Delete.Batch = defaultBatch
	}
	if m.Delete.Batch < minBatch || m.Delete.Batch > maxBatch {
		return fmt.Errorf("delete.batch must be %d to %d", minBatch, maxBatch)
	}
	if m.Tenant.Type == "" {
		m.Tenant.Type = TypeUUID
	}
	if m.Tenant.Type != TypeUUID && m.Tenant.Type != TypeText {
		return fmt.Errorf("tenant.type must be uuid or text")
	}
	if m.Schema == "" {
		m.Schema = "public"
	}
	if err := checkSchema(m.Schema); err != nil {
		return fmt.Errorf("schema: %s", err)
	}
	if len(m.Session) > maxSession {
		return fmt.Errorf("session may hold at most %d settings", maxSession)
	}
	for _, k := range slices.Sorted(maps.Keys(m.Session)) {
		if !sessionKeyRE.MatchString(k) {
			return fmt.Errorf("session setting %q must be a custom setting such as app.tenant_id (lower case, one dot)", k)
		}
		if ns, _, _ := strings.Cut(k, "."); ns == "pg" || strings.HasPrefix(ns, "pg_") {
			return fmt.Errorf("session setting %q is Postgres's own", k)
		} else if slices.Contains(extensionSettings, ns) {
			return fmt.Errorf("session setting %q belongs to a Postgres extension; name a setting of the app's own", k)
		}
		if v := m.Session[k]; v != tenantIDToken && !sessionValueRE.MatchString(v) {
			return fmt.Errorf("session setting %q must be {tenant_id} or up to 64 letters, digits and _ . : -", k)
		}
	}
	if len(m.Session) == 0 {
		m.Session = nil
	}
	if m.RuntimeRole != "" {
		if err := checkIdent(m.RuntimeRole); err != nil {
			return fmt.Errorf("runtime_role: %s", err)
		}
	}
	if m.Protection == "" {
		m.Protection = ProtectionApp
	}
	if m.Protection != ProtectionRLS && m.Protection != ProtectionApp {
		return fmt.Errorf("protection must be rls or app")
	}
	if m.AppExport != "" {
		if err := m.checkAppExport(); err != nil {
			return fmt.Errorf("app_export: %s", err)
		}
	}
	if len(m.Tables) == 0 || len(m.Tables) > maxTables {
		return fmt.Errorf("tables must hold 1 to %d entries", maxTables)
	}
	if len(m.Shared) > maxShared {
		return fmt.Errorf("shared may hold at most %d entries", maxShared)
	}

	// names first, so that parents can be looked up whatever the order
	listed := map[string]string{} // normalised name: "tables" or "shared"
	name := func(raw, list string) (string, error) {
		schema, table, err := splitTable(raw, m.Schema)
		if err != nil {
			return "", fmt.Errorf("%s entry %q: %s", list, raw, err)
		}
		if slices.Contains(contractTables, table) {
			return "", fmt.Errorf("%s entry %q: Matura's contract tables are built in; do not list them", list, raw)
		}
		full := joinTable(schema, table)
		if was, ok := listed[full]; ok {
			return "", fmt.Errorf("table %q is listed twice (in %s and %s)", full, was, list)
		}
		listed[full] = list
		return full, nil
	}
	for i := range m.Tables {
		n, err := name(m.Tables[i].Name, "tables")
		if err != nil {
			return err
		}
		m.Tables[i].Name = n
	}
	for i := range m.Shared {
		n, err := name(m.Shared[i].Name, "shared")
		if err != nil {
			return err
		}
		m.Shared[i].Name = n
	}
	for i := range m.Tables {
		if err := m.normalizeTable(&m.Tables[i], listed); err != nil {
			return fmt.Errorf("table %q: %s", m.Tables[i].Name, err)
		}
	}
	if err := m.checkChains(); err != nil {
		return err
	}
	if err := m.checkSecrets(); err != nil {
		return err
	}
	for i := range m.Shared {
		s := &m.Shared[i]
		if err := plainText(&s.Reason, true); err != nil {
			return fmt.Errorf("shared table %q: reason %s", s.Name, err)
		}
		if s.Column != "" {
			if err := checkIdent(s.Column); err != nil {
				return fmt.Errorf("shared table %q: column: %s", s.Name, err)
			}
		}
		if err := s.Person.normalize(); err != nil {
			return fmt.Errorf("shared table %q: person: %s", s.Name, err)
		}
		if s.Person != nil && s.Person.Erase != EraseClear {
			// a shared row is used by several organisations or people: erasing one person never deletes it (ADR 0012
			// §23.1)
			return fmt.Errorf("shared table %q: person: a shared table's rows are never deleted when a person is "+
				"erased; write erase: clear with the columns to clear", s.Name)
		}
	}

	slices.SortFunc(m.Tables, func(a, b Table) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(m.Shared, func(a, b Shared) int { return strings.Compare(a.Name, b.Name) })
	if len(m.Shared) == 0 {
		m.Shared = nil
	}
	if err := m.normalizeHoldings(listed); err != nil {
		return err
	}
	if err := m.normalizePeople(listed); err != nil {
		return err
	}
	return m.checkClears()
}

func (m *Map) normalizeTable(t *Table, listed map[string]string) error {
	if err := checkIdent(t.Column); err != nil {
		return fmt.Errorf("column: %s", err)
	}
	switch {
	case t.Parent != "" && t.StartsWith != nil:
		return fmt.Errorf("give parent or starts_with, not both")
	case t.Parent != "":
		schema, table, err := splitTable(t.Parent, m.Schema)
		if err != nil {
			return fmt.Errorf("parent: %s", err)
		}
		t.Parent = joinTable(schema, table)
		switch {
		case t.Parent == t.Name:
			return fmt.Errorf("a table cannot be its own parent")
		case listed[t.Parent] != "tables":
			return fmt.Errorf("parent %q is not an entry of tables", t.Parent)
		}
		if t.ParentColumn == "" {
			t.ParentColumn = "id"
		}
		if err := checkIdent(t.ParentColumn); err != nil {
			return fmt.Errorf("parent_column: %s", err)
		}
		if t.Link == "" {
			t.Link = LinkFK
		}
		if t.Link != LinkFK && t.Link != LinkSoft {
			return fmt.Errorf("link must be fk or soft")
		}
	case t.ParentColumn != "" || t.Link != "":
		return fmt.Errorf("parent_column and link belong to an entry with a parent")
	case t.StartsWith != nil:
		if !beforeRE.MatchString(t.StartsWith.Before) {
			return fmt.Errorf("starts_with.before must be up to 32 letters, digits and _ : . / -")
		}
		if !slices.Contains(separators, t.StartsWith.Separator) {
			return fmt.Errorf("starts_with.separator must be one of . : / | # (it keeps one id from matching the " +
				"start of another)")
		}
	}
	if k := t.Keep; k != nil {
		if err := checkIdent(k.Column); err != nil {
			return fmt.Errorf("keep.column: %s", err)
		}
		if len(k.In) == 0 || len(k.In) > maxKeep {
			return fmt.Errorf("keep.in must hold 1 to %d values", maxKeep)
		}
		for _, v := range k.In {
			if v == "" || utf8.RuneCountInString(v) > maxKeepValue || !utf8.ValidString(v) ||
				strings.ContainsFunc(v, unicode.IsControl) {
				return fmt.Errorf("keep.in values must be 1 to %d characters of plain text", maxKeepValue)
			}
		}
		slices.Sort(k.In)
		if len(slices.Compact(slices.Clone(k.In))) != len(k.In) {
			return fmt.Errorf("keep.in lists a value twice")
		}
	}
	if err := plainText(&t.Reason, false); err != nil {
		return fmt.Errorf("reason %s", err)
	}
	switch t.Protection {
	case "", m.Protection:
		t.Protection = ""
	case ProtectionApp:
		if t.Reason == "" {
			return fmt.Errorf("protection app under a service that says rls needs a reason")
		}
	case ProtectionRLS:
	default:
		return fmt.Errorf("protection must be rls or app")
	}
	if err := t.Person.normalize(); err != nil {
		return fmt.Errorf("person: %s", err)
	}
	if t.Export != nil && *t.Export {
		t.Export = nil
	}
	if len(t.Secret) > maxSecret {
		return fmt.Errorf("secret may name at most %d columns", maxSecret)
	}
	for _, c := range t.Secret {
		if err := checkIdent(c); err != nil {
			return fmt.Errorf("secret: %s", err)
		}
	}
	slices.Sort(t.Secret)
	if len(slices.Compact(slices.Clone(t.Secret))) != len(t.Secret) {
		return fmt.Errorf("secret names a column twice")
	}
	if len(t.Secret) == 0 {
		t.Secret = nil
	}
	return nil
}

func (p *Person) normalize() error {
	if p == nil {
		return nil
	}
	if err := checkIdent(p.Column); err != nil {
		return fmt.Errorf("column: %s", err)
	}
	switch p.Erase {
	case "delete":
		if len(p.Clear) > 0 {
			return fmt.Errorf("clear belongs to erase: clear")
		}
	case "clear":
		if len(p.Clear) == 0 || len(p.Clear) > maxClear {
			return fmt.Errorf("erase: clear needs clear, 1 to %d columns", maxClear)
		}
		for _, c := range p.Clear {
			if err := checkIdent(c); err != nil {
				return fmt.Errorf("clear: %s", err)
			}
		}
		slices.Sort(p.Clear)
		if len(slices.Compact(slices.Clone(p.Clear))) != len(p.Clear) {
			return fmt.Errorf("clear names a column twice")
		}
	default:
		return fmt.Errorf("erase must be delete or clear")
	}
	return nil
}

// normalizePeople fills the defaults of `people` and checks it (ADR 0012 §23.1): without a table the person columns
// hold Matura's user id; with one, its column is the app's id of a person and matura_id Matura's.
func (m *Map) normalizePeople(listed map[string]string) error {
	p := m.People
	if p == nil {
		return nil
	}
	if !m.HasPerson() {
		return fmt.Errorf("people: no table or shared entry marks a person column, so nothing would use it")
	}
	if p.Type == "" {
		p.Type = TypeUUID
	}
	if p.Type != TypeUUID && p.Type != TypeText {
		return fmt.Errorf("people.type must be uuid or text")
	}
	if p.Table == "" {
		if p.Column != "" || p.MaturaID != "" {
			return fmt.Errorf("people: column and matura_id belong to a people table; name it with table")
		}
		if p.Type == TypeUUID {
			m.People = nil // the default: one normal form, one hash
		}
		return nil
	}
	schema, table, err := splitTable(p.Table, m.Schema)
	if err != nil {
		return fmt.Errorf("people.table: %s", err)
	}
	p.Table = joinTable(schema, table)
	if listed[p.Table] != "shared" {
		return fmt.Errorf("people.table %q must be an entry of shared: a table of people is used by every "+
			"organisation, and one of tables would be deleted with an organisation", p.Table)
	}
	if p.Column == "" {
		p.Column = "id"
	}
	if err := checkIdent(p.Column); err != nil {
		return fmt.Errorf("people.column: %s", err)
	}
	if p.MaturaID == "" {
		return fmt.Errorf("people.matura_id is required with people.table: the column that holds Matura's user id")
	}
	if err := checkIdent(p.MaturaID); err != nil {
		return fmt.Errorf("people.matura_id: %s", err)
	}
	if p.MaturaID == p.Column {
		return fmt.Errorf("people.column and people.matura_id must be two columns; without a table of its own " +
			"the person columns hold Matura's user id")
	}
	return nil
}

// checkClears refuses a person.clear column whose clearing would move a row out of its organisation, unlink a child,
// lose a folder's name, or lose the way to find the person on the next turn (ADR 0012 §23.1).
func (m *Map) checkClears() error {
	keep := map[string]map[string]string{} // table: column: why it may not be cleared
	note := func(table, column, why string) {
		if keep[table] == nil {
			keep[table] = map[string]string{}
		}
		if _, ok := keep[table][column]; !ok {
			keep[table][column] = why
		}
	}
	for _, t := range m.Tables {
		note(t.Name, t.Column, "the entry's organisation column")
		if t.Keep != nil {
			note(t.Name, t.Keep.Column, "the keep column")
		}
		if t.Parent != "" {
			note(t.Parent, t.ParentColumn, "the column "+t.Name+" links to")
		}
	}
	for _, f := range m.Files {
		if f.Table != "" {
			note(f.Table, f.Column, "the column that names the folders of "+f.Root)
		}
	}
	if p := m.People; p != nil && p.Table != "" {
		note(p.Table, p.Column, "people.column")
		note(p.Table, p.MaturaID, "people.matura_id")
	}
	check := func(table string, person *Person) error {
		if person == nil {
			return nil
		}
		for _, c := range person.Clear {
			if why, ok := keep[table][c]; ok {
				return fmt.Errorf("table %q: person.clear names %q, which is %s; clearing it would change more "+
					"than the person's own values", table, c, why)
			}
		}
		return nil
	}
	for _, t := range m.Tables {
		if err := check(t.Name, t.Person); err != nil {
			return err
		}
	}
	for _, s := range m.Shared {
		if err := check(s.Name, s.Person); err != nil {
			return err
		}
	}
	return nil
}

// checkChains refuses parent links that go round in a circle or are longer than maxChain: every chain must end in a
// table with the organisation's column or a prefix, so that every statement ends in a bound parameter.
func (m *Map) checkChains() error {
	byName := map[string]*Table{}
	for i := range m.Tables {
		byName[m.Tables[i].Name] = &m.Tables[i]
	}
	for _, t := range m.Tables {
		seen := []string{t.Name}
		for cur := t; cur.Parent != ""; {
			if slices.Contains(seen, cur.Parent) {
				return fmt.Errorf("table %q: the parents go round in a circle (%s → %s)", t.Name,
					strings.Join(seen, " → "), cur.Parent)
			}
			seen = append(seen, cur.Parent)
			if len(seen)-1 > maxChain {
				return fmt.Errorf("table %q: the chain of parents is longer than %d links", t.Name, maxChain)
			}
			cur = *byName[cur.Parent]
		}
	}
	return nil
}

// checkSecrets refuses a secret column that the engine needs to read: an entry's column, its keep column, or a
// parent's column that a child links to. The check login is never granted a secret column.
func (m *Map) checkSecrets() error {
	needed := map[string][]string{}
	for _, t := range m.Tables {
		needed[t.Name] = append(needed[t.Name], t.Column)
		if t.Keep != nil {
			needed[t.Name] = append(needed[t.Name], t.Keep.Column)
		}
		if t.Parent != "" {
			needed[t.Parent] = append(needed[t.Parent], t.ParentColumn)
		}
	}
	for _, t := range m.Tables {
		for _, c := range t.Secret {
			if slices.Contains(needed[t.Name], c) {
				return fmt.Errorf("table %q: secret column %q is one the engine reads to find the organisation's rows",
					t.Name, c)
			}
		}
	}
	return nil
}

func (m *Map) normalizeHoldings(listed map[string]string) error {
	if len(m.Files) > maxHoldings || len(m.Objects) > maxHoldings || len(m.Keys) > maxHoldings {
		return fmt.Errorf("files, objects and keys may hold at most %d entries each", maxHoldings)
	}
	for i := range m.Files {
		f := &m.Files[i]
		if !logicalNameRE.MatchString(f.Root) {
			return fmt.Errorf("files %d: root must be a name such as workspaces (never a path)", i+1)
		}
		switch {
		case !slices.Contains(layouts, f.Layout):
			return fmt.Errorf("files %d: layout must be folder-per-row, file-per-row or folder-per-tenant", i+1)
		case f.Layout == "folder-per-tenant":
			if f.Table != "" || f.Column != "" {
				return fmt.Errorf("files %d: folder-per-tenant takes no table or column", i+1)
			}
		default:
			schema, table, err := splitTable(f.Table, m.Schema)
			if err != nil {
				return fmt.Errorf("files %d: table: %s", i+1, err)
			}
			f.Table = joinTable(schema, table)
			if listed[f.Table] != "tables" {
				return fmt.Errorf("files %d: table %q is not an entry of tables", i+1, f.Table)
			}
			if err := checkIdent(f.Column); err != nil {
				return fmt.Errorf("files %d: column: %s", i+1, err)
			}
		}
	}
	for _, list := range []struct {
		name  string
		items []Holding
	}{{"objects", m.Objects}, {"keys", m.Keys}} {
		for i, h := range list.items {
			if !logicalNameRE.MatchString(h.Store) {
				return fmt.Errorf("%s %d: store must be a name such as uploads", list.name, i+1)
			}
			if len(h.Prefix) > maxPrefix || strings.Count(h.Prefix, tenantIDToken) != 1 ||
				!prefixRE.MatchString(strings.Replace(h.Prefix, tenantIDToken, "", 1)) {
				return fmt.Errorf("%s %d: prefix must hold {tenant_id} once, and otherwise up to %d letters, digits "+
					"and _ . / : -", list.name, i+1, maxPrefix)
			}
		}
	}
	if len(m.Files) == 0 {
		m.Files = nil
	}
	if len(m.Objects) == 0 {
		m.Objects = nil
	}
	if len(m.Keys) == 0 {
		m.Keys = nil
	}
	return nil
}

// checkAppExport accepts the address of the app's own export: an https address with a host, no sign-in in the address,
// on one line. It is shown to people as a link, so nothing else is let through.
func (m *Map) checkAppExport() error {
	if m.Delete.By != ByApp {
		return fmt.Errorf("only an app that deletes its own data (delete.by app) can link to its own export")
	}
	u, err := url.Parse(m.AppExport)
	switch {
	case len(m.AppExport) > maxAppExport:
		return fmt.Errorf("must be at most %d characters", maxAppExport)
	case strings.ContainsFunc(m.AppExport, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }):
		return fmt.Errorf("must be one address without spaces")
	case err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "":
		return fmt.Errorf("must be an https address with a host, without a sign-in or a fragment")
	}
	return nil
}
