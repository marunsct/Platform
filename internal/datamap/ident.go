// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxIdent is the longest name Postgres keeps; it cuts longer ones off silently, so the map refuses them.
const maxIdent = 63

// checkIdent applies the identifier rule of ADR 0012 §3.7: 1 to 63 bytes of UTF-8, no double quote, dot, NUL,
// control or format character or line or paragraph separator, no space at either end. Everything else is a valid name, including upper case, inner spaces and
// reserved words: the engine always quotes, and compares names byte for byte.
func checkIdent(s string) error {
	switch {
	case s == "":
		return fmt.Errorf("a name may not be empty")
	case len(s) > maxIdent:
		return fmt.Errorf("%q is longer than %d bytes (Postgres would cut it off)", s, maxIdent)
	case !utf8.ValidString(s):
		return fmt.Errorf("%q is not valid UTF-8", s)
	case strings.ContainsAny(s, `".`):
		return fmt.Errorf("%q may not hold a double quote or a dot", s)
	case strings.ContainsFunc(s, unicode.IsControl):
		return fmt.Errorf("%q may not hold a control character", s)
	case strings.ContainsFunc(s, invisible):
		// right-to-left marks, zero-width characters and line separators make a name read differently from what it
		// is, on the approval page and in the comments of printed grants
		return fmt.Errorf("%q may not hold a format character or a line or paragraph separator", s)
	}
	first, _ := utf8.DecodeRuneInString(s)
	last, _ := utf8.DecodeLastRuneInString(s)
	if unicode.IsSpace(first) || unicode.IsSpace(last) {
		return fmt.Errorf("%q may not start or end with a space", s)
	}
	return nil
}

// invisible is a character of the categories Cf (format: bidirectional marks, zero-width joiners), Zl and Zp.
func invisible(r rune) bool {
	return unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// checkSchema is checkIdent for a schema, which may not be Postgres's own.
func checkSchema(s string) error {
	if err := checkIdent(s); err != nil {
		return err
	}
	if s == "information_schema" || strings.HasPrefix(s, "pg_") {
		return fmt.Errorf("schema %q is Postgres's own", s)
	}
	return nil
}

// splitTable reads a table name, "table" or "schema.table", and returns its schema (def when none is written) and
// name. Because an identifier holds no dot, the split is unambiguous.
func splitTable(name, def string) (schema, table string, err error) {
	schema, table, qualified := strings.Cut(name, ".")
	if !qualified {
		schema, table = def, name
	} else if strings.Contains(table, ".") {
		return "", "", fmt.Errorf("table name %q has more than one dot: write schema.table", name)
	}
	if err := checkSchema(schema); err != nil {
		return "", "", err
	}
	if err := checkIdent(table); err != nil {
		return "", "", err
	}
	return schema, table, nil
}

// joinTable writes the normalised name of a table.
func joinTable(schema, table string) string { return schema + "." + table }

// contractTables are the tables of Matura's contract (contract §3). The first five hold an organisation's rows and
// are built into the engine (contract.go); the others hold none. A map lists none of them, and coverage never asks
// for them.
var contractTables = []string{"matura_tenant", "matura_workspace", "matura_user", "matura_membership",
	"matura_role_grant", "matura_app_role", "matura_sync_cursor", "matura_inbox", "matura_contract"}
