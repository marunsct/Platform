// SPDX-License-Identifier: Apache-2.0

package store

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/datamap"
)

// TestDeleteHoldLineKeepsNamesForOperators: the line of a held deletion names the table and the constraint for the
// installation's operators only. What the organisation's people and the app read (Binding.Waiting) and the report an
// organisation's administrator opens say why, without a name from inside the app's database that is no part of its map.
func TestDeleteHoldLineKeepsNamesForOperators(t *testing.T) {
	for _, code := range []string{"sqlstate", "count-guard", "cross-reference", "lock-timeout", "too-slow", "interrupted",
		"something-new"} {
		rep := datamap.Report{Result: datamap.ResultFailed, Error: &datamap.RunError{Code: code, SQLState: "23503",
			Table: "public.invoice_line", Constraint: "invoice_line_created_by_fkey"}}
		line := deleteHoldLine("main", rep)
		if !strings.HasSuffix(line, "; where: public.invoice_line (constraint invoice_line_created_by_fkey)") {
			t.Errorf("%s: the operator's line does not end in the names: %q", code, line)
		}
		b := Binding{State: "retiring", Kind: "postgres", Manager: "app", Mode: "shared", Error: &line, deletesItself: true}
		b.fillWaiting(time.Now(), 0)
		if b.WaitingFor != WaitOperator || b.Waiting == "" || strings.Contains(b.Waiting, "invoice_line") ||
			strings.Contains(b.Waiting, "where:") {
			t.Errorf("%s: what the organisation is told: %q (%s)", code, b.Waiting, b.WaitingFor)
		}
	}
	// lines without a place say the same to both
	line := deleteHoldLine("main", datamap.Report{Result: datamap.ResultFailed, Error: &datamap.RunError{Code: "unapproved"}})
	if strings.Contains(line, "where:") {
		t.Errorf("a line without a table: %q", line)
	}

	raw, _ := json.Marshal(datamap.Report{Result: datamap.ResultFailed, Error: &datamap.RunError{Code: "sqlstate",
		SQLState: "23503", Table: "public.invoice_line", Constraint: "invoice_line_created_by_fkey"}})
	shown := string(withoutConstraint(raw))
	if strings.Contains(shown, "invoice_line_created_by_fkey") || !strings.Contains(shown, "23503") ||
		!strings.Contains(shown, "public.invoice_line") {
		t.Errorf("the organisation's report: %s", shown)
	}
	if got := withoutConstraint(nil); got != nil {
		t.Errorf("no report: %s", got)
	}
}
