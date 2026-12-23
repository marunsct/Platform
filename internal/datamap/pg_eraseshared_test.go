// SPDX-License-Identifier: Apache-2.0

package datamap

// Tests of erasing a person's rows of the shared tables of people only (ADR 0012 §23.7: no organisation of theirs is
// left to erase) against a real Postgres; skipped without MATURA_TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestErasePersonSharedClearsOnlyTheSharedRow: the person's own row of the app's table of people is cleared, and not
// one other row of any table changes: not their rows of any organisation, not another person's row.
func TestErasePersonSharedClearsOnlyTheSharedRow(t *testing.T) {
	d, m, role := setupErase(t)
	ctx := context.Background()
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginDelete)
	if !p.CanErase() {
		t.Fatalf("the delete login cannot erase: %s", jsonText(p.Findings))
	}
	mine := eraseIDs("id = 'UID_A'")
	before := map[string]string{}
	for _, table := range eraseTables {
		where := "true"
		if table == "public.app_user" {
			where = "NOT (" + mine + ")"
		}
		before[table] = d.checksum(t, table, where)
	}
	unchanged := func() {
		t.Helper()
		for _, table := range eraseTables {
			where := "true"
			if table == "public.app_user" {
				where = "NOT (" + mine + ")"
			}
			if got := d.checksum(t, table, where); got != before[table] {
				t.Errorf("%s: rows that had to stay changed", table)
			}
		}
	}

	// refusals, before anything is touched
	for name, tc := range map[string]struct {
		person  uuid.UUID
		confirm Erasing
	}{
		"none":                         {personA, Erasing{}},
		"an organisation's statement":  {personA, ConfirmErasing(orgA, personA)},
		"another person":               {personA, ConfirmErasingShared(personB)},
		"the nil person":               {uuid.Nil, ConfirmErasingShared(uuid.Nil)},
		"a statement with a tenant id": {personA, Erasing{tenant: orgA, person: personA, shared: true}},
	} {
		r, err := p.ErasePersonShared(ctx, c, tc.person, tc.confirm, Options{Pause: -1})
		if !errors.Is(err, ErrErasureNotConfirmed) || r.Error == nil || r.Error.Code != "confirmation" {
			t.Errorf("%s: %v %s", name, err, jsonText(r))
		}
	}
	if r, err := p.ErasePerson(ctx, c, orgA, personA, ConfirmErasingShared(personA), Options{Pause: -1}); !errors.Is(err,
		ErrErasureNotConfirmed) || r.Error == nil || r.Error.Code != "confirmation" {
		t.Errorf("an organisation's erasure by the shared statement: %v %s", err, jsonText(r))
	}
	if w := d.writes(t); len(w) != 0 {
		t.Fatalf("a refusal wrote: %v", w)
	}

	// the dry run counts the one row and writes nothing
	dry, err := p.EraseSharedDryRun(ctx, c, personA, Options{Runner: "cli"})
	if err != nil || dry.Result != ResultCounted || dry.Totals.Counted != 1 || len(dry.Tables) != 1 ||
		dry.TenantID != "" {
		t.Fatalf("dry run: %v %s", err, jsonText(dry))
	}
	if w := d.writes(t); len(w) != 0 {
		t.Fatalf("the dry run wrote: %v", w)
	}

	r, err := p.ErasePersonShared(ctx, c, personA, ConfirmErasingShared(personA), Options{Runner: "cli", Pause: -1})
	if err != nil || r.Result != ResultErased || r.Totals.Cleared != 1 || r.Totals.Deleted != 0 || r.TenantID != "" ||
		len(r.Tables) != 1 || r.Tables[0].Table != "public.app_user" || !r.Runner.Proven {
		t.Fatalf("erase: %v %s", err, jsonText(r))
	}
	if strings.Contains(jsonText(r), personA.String()) || strings.Contains(jsonText(r), uidA) {
		t.Fatalf("the person's id in the report: %s", jsonText(r))
	}
	unchanged()
	var left, kept int
	if err := d.super.QueryRow(ctx, eraseIDs(`SELECT count(*) FILTER (WHERE email IS NOT NULL OR display_name IS NOT NULL),
		count(*) FILTER (WHERE matura_sub = 'PID_A') FROM app_user WHERE id = 'UID_A'`)).Scan(&left, &kept); err != nil ||
		left != 0 || kept != 1 {
		t.Fatalf("the person's row: %d still set, %d kept, %v", left, kept, err)
	}
	if w := d.writes(t); slices.ContainsFunc(w, func(s string) bool { return s != "public.app_user UPDATE" }) ||
		len(w) == 0 {
		t.Fatalf("writes: %v", w)
	}

	// again: nothing left, nothing written
	r, err = p.ErasePersonShared(ctx, c, personA, ConfirmErasingShared(personA), Options{Pause: -1})
	if err != nil || r.Result != ResultErased || r.Totals.Cleared != 0 {
		t.Fatalf("again: %v %s", err, jsonText(r))
	}
	if w := d.writes(t); len(w) != 0 {
		t.Fatalf("again wrote: %v", w)
	}
	unchanged()

	// a person the app does not know: erased with nothing, and the report says it rests on that
	r, err = p.ErasePersonShared(ctx, c, personC, ConfirmErasingShared(personC), Options{Pause: -1})
	if err != nil || r.Result != ResultErased || !slices.ContainsFunc(r.Findings, func(f Finding) bool {
		return f.Code == FindPersonUnknown
	}) {
		t.Fatalf("a person the app does not know: %v %s", err, jsonText(r))
	}

	// a map that marks no shared person column has nothing to clear this way
	noShared := mapOf(t, eraseMap)
	for i := range noShared.Shared {
		noShared.Shared[i].Person = nil
	}
	if r, err := compile(t, c, noShared, LoginDelete).ErasePersonShared(ctx, c, personA,
		ConfirmErasingShared(personA), Options{Pause: -1}); err == nil || r.Error == nil ||
		r.Error.Code != "no-person-mark" {
		t.Fatalf("no shared mark: %v %s", err, jsonText(r))
	}
}
