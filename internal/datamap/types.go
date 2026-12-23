// SPDX-License-Identifier: Apache-2.0

// Package datamap is the app data map of ADR 0012: the manifest's `data` block, which says per Postgres service which
// tables hold an organisation's rows and how each is tied to it, and the engine that compiles a map against a
// database's catalogue and counts an organisation's rows by it.
//
// The package imports neither internal/store nor internal/placement. It is given a *pgx.Conn its caller opened and
// never opens one itself. Every statement it sends is written in sql.go, every identifier in it is quoted there by
// one function, and every value is a bound parameter.
//
// The read-only half (ADR 0012, package W4) is Compile, Count, Check, Prove, Grants and the isolation check; the
// deleting half (W5, delete.go) is Plan.Delete, which needs a typed confirmation (ConfirmDeleting), and Plan.DryRun;
// erasing one person (W11, erase.go) is Plan.ErasePerson, with ConfirmErasing, and Plan.EraseDryRun.
package datamap

import (
	"bytes"
	"encoding/json"
)

// Data is the manifest's `data` block (ADR 0012 §3).
type Data struct {
	// Version is 1.
	Version int `json:"version"`
	// Services are the maps, keyed by the name of a postgres storage service of the app.
	Services map[string]*Map `json:"services"`
	// Outside is what the app holds that nobody in Matura can delete, as the app says it.
	Outside []Outside `json:"outside,omitempty"`

	// raw is the block as it was decoded, so that Normalize can refuse unknown fields while reading a stored manifest
	// stays tolerant (a newer binary may have stored a field this one does not know).
	raw json.RawMessage
}

// UnmarshalJSON decodes tolerantly and keeps the text for Normalize's strict check.
func (d *Data) UnmarshalJSON(b []byte) error {
	type plain Data
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*d = Data(p)
	d.raw = bytes.Clone(b)
	return nil
}

// Map is what one Postgres service holds (ADR 0012 §3.2).
type Map struct {
	Delete Delete `json:"delete"`
	Tenant Tenant `json:"tenant"`
	// Schema is the schema of table names written without one.
	Schema string `json:"schema"`
	// Session holds the custom settings applied in every transaction; a value is a literal or "{tenant_id}".
	Session map[string]string `json:"session,omitempty"`
	// RuntimeRole is the login the app's requests use; only the isolation check reads it.
	RuntimeRole string `json:"runtime_role,omitempty"`
	// Protection is what keeps organisations apart in these tables: rls (the database) or app (the app's code).
	Protection string    `json:"protection"`
	Tables     []Table   `json:"tables"`
	Shared     []Shared  `json:"shared,omitempty"`
	Files      []File    `json:"files,omitempty"`
	Objects    []Holding `json:"objects,omitempty"`
	Keys       []Holding `json:"keys,omitempty"`
	// AppExport is the address of the app's own export, for an app that deletes its own data (delete.by app): Matura
	// sends people there instead of exporting the tables itself.
	AppExport string `json:"app_export,omitempty"`
	// People says how the person columns (Table.Person, Shared.Person) name Matura's person (ADR 0012 §23, W11); nil
	// when they hold Matura's user id as uuid.
	People *People `json:"people,omitempty"`
}

// People says how a person column names Matura's person (ADR 0012 §23.1). Without Table the person columns hold
// Matura's user id (the token's sub) of the family Type. With Table, they hold the app's own id of a person
// (Table.Column), and Table.MaturaID holds Matura's user id of the family Type.
type People struct {
	Type     string `json:"type"` // uuid or text
	Table    string `json:"table,omitempty"`
	Column   string `json:"column,omitempty"`
	MaturaID string `json:"matura_id,omitempty"`
}

// Delete says who deletes an organisation's rows.
type Delete struct {
	By    string `json:"by"`    // app, matura or agent
	Batch int    `json:"batch"` // rows per transaction, 100 to 10000
}

// Tenant says how the organisation's id is stored.
type Tenant struct {
	Type string `json:"type"` // uuid or text
}

// Table is one entry of `tables`: a table whose rows each belong to one organisation (ADR 0012 §3.3). It has one of
// three forms: direct (Column), through a parent (Column and Parent), or prefix (Column and StartsWith).
type Table struct {
	Name         string      `json:"name"`
	Column       string      `json:"column"`
	Parent       string      `json:"parent,omitempty"`
	ParentColumn string      `json:"parent_column,omitempty"`
	Link         string      `json:"link,omitempty"` // fk or soft
	StartsWith   *StartsWith `json:"starts_with,omitempty"`
	Keep         *Keep       `json:"keep,omitempty"`
	Protection   string      `json:"protection,omitempty"`
	Reason       string      `json:"reason,omitempty"`
	Person       *Person     `json:"person,omitempty"`
	// Export is nil for true, the default.
	Export *bool    `json:"export,omitempty"`
	Secret []string `json:"secret,omitempty"`
}

// Form is the form of a table entry.
type Form string

// The three forms of a table entry.
const (
	FormDirect Form = "direct"
	FormParent Form = "parent"
	FormPrefix Form = "prefix"
)

// Form says how the entry ties a row to the organisation.
func (t Table) Form() Form {
	switch {
	case t.Parent != "":
		return FormParent
	case t.StartsWith != nil:
		return FormPrefix
	}
	return FormDirect
}

// StartsWith is the prefix form: the column equals Before+id, or starts with Before+id+Separator.
type StartsWith struct {
	Before    string `json:"before,omitempty"`
	Separator string `json:"separator"`
}

// Keep names rows the deletion leaves.
type Keep struct {
	Column string   `json:"column"`
	In     []string `json:"in"`
}

// Person marks the column that names a person and what erasing that person does (ADR 0012 §23): delete the
// organisation's rows that name them, or clear the listed columns in those rows.
type Person struct {
	Column string   `json:"column"`
	Erase  string   `json:"erase"` // delete or clear
	Clear  []string `json:"clear,omitempty"`
}

// Shared is a table that is not deleted from (ADR 0012 §3.4).
type Shared struct {
	Name   string  `json:"name"`
	Reason string  `json:"reason"`
	Column string  `json:"column,omitempty"`
	Person *Person `json:"person,omitempty"`
}

// File is a root of files the app keeps per row or per organisation (ADR 0012 §3.5).
type File struct {
	Root   string `json:"root"`
	Layout string `json:"layout"` // folder-per-row, file-per-row or folder-per-tenant
	Table  string `json:"table,omitempty"`
	Column string `json:"column,omitempty"`
}

// Holding is an entry of `objects` or `keys`: a store and the prefix of the organisation's names in it.
type Holding struct {
	Store  string `json:"store"`
	Prefix string `json:"prefix"`
}

// Outside is something the app holds that nobody in Matura deletes.
type Outside struct {
	What string `json:"what"`
	Who  string `json:"who"` // app, customer or operator
}

// Values of the closed lists.
const (
	ByApp    = "app"
	ByMatura = "matura"
	ByAgent  = "agent"

	TypeUUID = "uuid"
	TypeText = "text"

	ProtectionRLS = "rls"
	ProtectionApp = "app"

	LinkFK   = "fk"
	LinkSoft = "soft"

	EraseDelete = "delete"
	EraseClear  = "clear"
)

// HasPerson says whether the map marks a person column anywhere: only then does erasing a person touch this
// service.
func (m Map) HasPerson() bool {
	for _, t := range m.Tables {
		if t.Person != nil {
			return true
		}
	}
	return m.HasSharedPerson()
}

// HasSharedPerson says whether the map marks a person column on a shared entry: a table of people whose rows belong to
// no organisation, which erasing a person clears even when no organisation of theirs is left to erase (ADR 0012
// §23.7).
func (m Map) HasSharedPerson() bool {
	for _, s := range m.Shared {
		if s.Person != nil {
			return true
		}
	}
	return false
}

// Service is what Normalize needs to know of a storage service of the app.
type Service struct {
	Name  string
	Kind  string   // postgres, valkey
	Modes []string // the normalised modes
}
