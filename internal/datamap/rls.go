// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

// RLS prints the row-level security statements for the map's tables, for the app's own migration (ADR 0012 §8,
// decision D9): per table that the map says the database protects, a policy that shows a session only the rows of the
// organisation it names in a custom setting, then ENABLE and FORCE ROW LEVEL SECURITY. Matura never runs them: the
// schema belongs to the app's migrations, and an app that does not set the setting on each request would see no row.
//
// The policy is written per table by its form: the organisation's column, or the parent chain up to it. It reads the
// setting of `session` whose value is "{tenant_id}"; a session that never set it, or set it empty, sees nothing.
// The statements are safe to run again (DROP POLICY IF EXISTS before CREATE POLICY; ENABLE and FORCE repeat), and
// every name is quoted.
func RLS(m Map) (string, error) {
	mm, err := cloneMap(m)
	if err != nil {
		return "", err
	}
	if err := mm.normalize(); err != nil {
		return "", &InvalidError{Msg: "data map: " + err.Error()}
	}
	setting := ""
	for _, k := range slices.Sorted(maps.Keys(mm.Session)) {
		if mm.Session[k] == tenantIDToken {
			setting = k
			break
		}
	}
	if setting == "" {
		return "", &InvalidError{Msg: "data map: session names no setting with the value {tenant_id}: the policies " +
			"need the setting the app sets on each request (for example \"app.tenant_id\": \"{tenant_id}\")"}
	}
	entries := map[string]Table{}
	for _, t := range mm.Tables {
		entries[t.Name] = t
	}
	p := &Plan{m: mm}
	var b strings.Builder
	line := func(s string) { b.WriteString(s + "\n") }
	comment := func(s string) {
		line("-- " + strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return '?'
			}
			return r
		}, s))
	}
	comment(fmt.Sprintf("Row-level security for the data map %s (ADR 0012).", mm.Hash()))
	comment("Put these statements in the app's own migration. Matura never runs them.")
	comment("A session sees only the rows of the organisation named by the setting " + setting + ", which the app " +
		"must set at the start of every transaction:")
	comment("    " + rlsSetExample(setting))
	comment("A session that does not set it sees no row. FORCE makes the policies bind the tables' owner too.")
	comment("The login the app's requests use must not be a superuser, must not have BYPASSRLS, and should not own " +
		"the tables (ALTER ROLE <login> NOBYPASSRLS).")
	if mm.RuntimeRole != "" {
		comment("The map names that login: " + mm.RuntimeRole + ".")
	}
	comment("An existing policy named " + rlsPolicyName + " on these tables is replaced.")
	var left []string
	n := 0
	for _, t := range mm.Tables {
		eff := t.Protection
		if eff == "" {
			eff = mm.Protection
		}
		if eff != ProtectionRLS {
			left = append(left, t.Name)
			continue
		}
		chain, ok := p.chain(t, entries, map[string]bool{})
		if !ok {
			return "", &InvalidError{Msg: "data map: the chain of " + t.Name + " does not resolve"}
		}
		schema, table, _ := strings.Cut(t.Name, ".")
		line("")
		comment(t.Name + " (" + string(t.Form()) + ")")
		line(rlsPolicySQL(chain, mm.Tenant.Type, setting))
		line(rlsEnableSQL(schema, table))
		line(rlsForceSQL(schema, table))
		n++
	}
	if n == 0 {
		return "", &InvalidError{Msg: "data map: no table says protection rls: nothing to print (set protection: rls " +
			"on the service or on a table)"}
	}
	if len(left) > 0 {
		line("")
		comment("Tables the map says the app's own code separates (protection app), so no policy is printed:")
		for _, t := range left {
			comment("  " + t)
		}
	}
	return b.String(), nil
}
