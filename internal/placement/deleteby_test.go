// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/store"
)

// The review of W7 and W8 (docs/review/2026-12-03-w7-w8-review.md): who deletes is fixed when the deletion begins, an
// operator's word against Matura's own unfinished deletion needs the override, a database too slow for a turn is held
// with a line that says so, and a hold's age does not start again with a password change.

// deleteBy is what the binding's record says about who deletes.
func (e *dataEnv) deleteBy(tid any) *string {
	e.t.Helper()
	var by *string
	if err := e.su.QueryRow(ctx, `SELECT data_delete_by FROM binding WHERE tenant_id = $1`, tid).Scan(&by); err != nil {
		e.t.Fatal(err)
	}
	return by
}

// A manifest that changes delete.by while an organisation is being deleted does not move the deletion to another
// runner: one that began as Matura's stops, held, with a line that says so, and goes on when the map says matura
// again; one that began as the app's stays the app's. A deletion an older replica began gets its record at the next
// round.
func TestDeleteByIsFixedWhenTheDeletionBegins(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.matura()
	a, b, c := e.tenant("orga"), e.tenant("orgb"), e.tenant("orgc")
	e.rows(a, 3)
	e.rows(b, 2)
	e.rows(c, 1)
	e.deleteLogin()
	e.approve()
	e.deleting(a)
	if by := e.deleteBy(a); by == nil || *by != datamap.ByMatura {
		t.Fatalf("the record of who deletes: %v", by)
	}
	if by := e.deleteBy(b); by != nil {
		t.Fatalf("a record on a binding that is not retiring: %v", *by)
	}

	// the manifest now says that the app deletes, and an operator approves that map
	e.changeMap(func(m *datamap.Map) { m.Delete.By = datamap.ByApp })
	e.approve()
	e.round()
	e.heldByMatura(a, "said that Matura deletes when this deletion began")
	if _, n := orgRows(t, e.appDB, a); n != 6 {
		t.Fatalf("rows deleted by a map that says the app deletes: %d left", n)
	}
	// the app's word is still a claim only: it does not finish what began as Matura's
	if got := e.claim(a); got.State != "retiring" || len(e.runs(a, "claim")) != 1 {
		t.Fatalf("the app's word finished a deletion that began as Matura's: %+v", got)
	}

	// b's deletion begins while the map says app
	e.deleting(b)
	if by := e.deleteBy(b); by == nil || *by != datamap.ByApp {
		t.Fatalf("the record of who deletes: %v", by)
	}

	// the map says matura again: a's deletion goes on, b's does not become Matura's
	e.matura()
	e.approve()
	e.due()
	for i := 0; i < 5 && e.binding(a).State != "deleted"; i++ {
		e.round()
		e.due()
	}
	if _, n := orgRows(t, e.appDB, a); n != 0 || e.binding(a).State != "deleted" {
		t.Fatalf("a's deletion did not go on: %d rows, %+v", n, e.binding(a))
	}
	if n := len(e.runs(b, "delete")); n != 0 {
		t.Fatalf("%d deletion turns for a deletion that began as the app's", n)
	}
	if _, n := orgRows(t, e.appDB, b); n != 4 {
		t.Fatalf("b's rows: %d", n)
	}
	if got := e.binding(b); got.WaitingFor != store.WaitApp {
		t.Fatalf("b waits for %q", got.WaitingFor)
	}
	if got := e.claim(b); got.State != "deleted" {
		t.Fatalf("the app's word did not finish its own deletion: %+v", got)
	}

	// a deletion an older replica began has no record: the next round writes what the manifest says, and deletes
	e.deleting(c)
	if _, err := e.su.Exec(ctx, `UPDATE binding SET data_delete_by = NULL WHERE tenant_id = $1`, c); err != nil {
		t.Fatal(err)
	}
	e.round()
	if by := e.deleteBy(c); by == nil || *by != datamap.ByMatura || e.binding(c).State != "deleted" {
		t.Fatalf("the older replica's deletion: %v %+v", by, e.binding(c))
	}
}

// An operator's word against Matura's own deletion that has not finished needs the override and its reason, and is
// recorded with the turn it goes against; the hold's age is counted from the first held turn, whatever touches the
// binding afterwards.
func TestVouchAgainstMaturasOwnDeletion(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.matura()
	a := e.tenant("orga")
	e.rows(a, 2)
	e.deleteLogin()
	e.deleting(a)
	e.round()
	e.heldByMatura(a, "awaits an operator's approval")
	turn := e.runs(a, "delete")[0]

	// held since the first held turn: a password change or anything else that touches the binding does not restart it
	if _, err := e.su.Exec(ctx, `UPDATE binding SET data_held_at = data_held_at - interval '2 hours', updated_at = now()
		WHERE tenant_id = $1 AND data_held_at IS NOT NULL`, a); err != nil {
		t.Fatal(err)
	}
	e.due()
	e.round() // a second held turn keeps the moment
	bl, err := e.st.Backlog(ctx)
	if err != nil || bl.DataHeld != 1 || bl.OldestDataHeldAge < 7000 {
		t.Fatalf("held: %d, oldest %v s (%v)", bl.DataHeld, bl.OldestDataHeldAge, err)
	}
	turn = e.runs(a, "delete")[0]

	_, _, err = e.st.VouchBindingDataDeleted(ctx, operator, a, e.app.Slug, "main", store.DataVouch{})
	var held *store.DataHeldError
	if !errors.As(err, &held) || !held.Deletion || held.RunID != turn.ID || !strings.Contains(err.Error(), "Matura's own deletion") {
		t.Fatalf("a vouch without an override: %v", err)
	}
	if e.binding(a).State != "retiring" {
		t.Fatal("the vouch finished the binding")
	}
	b, _, err := e.st.VouchBindingDataDeleted(ctx, operator, a, e.app.Slug, "main",
		store.DataVouch{OverrideHold: true, Reason: "the app's database was dropped with its server"})
	if err != nil || b.State != "deleted" {
		t.Fatalf("override: %v %+v", err, b)
	}
	var data []byte
	if err := e.su.QueryRow(ctx, `SELECT data FROM audit_event WHERE tenant_id = $1
		AND action = 'binding.data_deleted_confirmed'`, a).Scan(&data); err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	_ = json.Unmarshal(data, &d)
	if d["held"] != true || d["run_id"] != turn.ID.String() || d["reason"] == nil || d["deleted_by"] != "matura" {
		t.Fatalf("audit entry: %s", data)
	}
	if v := e.runs(a, "vouch"); len(v) != 1 || !v[0].Final {
		t.Fatalf("vouch runs: %+v", v)
	}
	if _, n := orgRows(t, e.appDB, a); n != 4 {
		t.Fatalf("a vouch deleted rows: %d left", n)
	}
	if e.round() != 0 {
		t.Fatal("a turn after the operator's word")
	}
}

// A database whose counts take longer than a turn allows: the turn deletes nothing and no later turn would do better.
// It is held with a line that says so and what an operator can do, and is tried again after an hour, not a minute.
func TestDeletionTooSlowForATurnIsHeldClearly(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.matura()
	a := e.tenant("orga")
	e.rows(a, 2)
	e.deleteLogin()
	e.approve()
	e.deleting(a)
	j, err := e.st.NextDeleteJob(ctx, e.keys, time.Hour)
	if err != nil || j.Problem != "" {
		t.Fatalf("the job: %v %+v", err, j.Problem)
	}
	// another session holds a table: the count before waits until the turn's time is over
	tx, err := e.appDB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE note IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	rep, _ := placement.RunDeleteJob(short, j, time.Minute, nil)
	cancel()
	if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatal(err)
	}
	if rep.Result != datamap.ResultFailed || rep.Error == nil || rep.Error.Code != "too-slow" {
		t.Fatalf("the turn: %s %+v", rep.Result, rep.Error)
	}
	if err := e.st.FinishDeleteRun(ctx, j, rep, ""); err != nil {
		t.Fatal(err)
	}
	e.heldByMatura(a, "takes longer than a turn of the deletion allows")
	e.heldByMatura(a, "MATURA_DATA_CHECK_BUDGET")
	var wait time.Duration
	if err := e.su.QueryRow(ctx, `SELECT next_attempt_at - now() FROM binding WHERE tenant_id = $1`, a).
		Scan(&wait); err != nil || wait < 59*time.Minute {
		t.Fatalf("the next turn is in %s (%v)", wait, err)
	}
	if _, n := orgRows(t, e.appDB, a); n != 4 {
		t.Fatalf("rows: %d", n)
	}
	// what the organisation and the app are told names no table: that is in the operator's line
	b := e.binding(a)
	if strings.Contains(b.Waiting, "note") || strings.Contains(b.Waiting, "where:") ||
		b.Error == nil || !strings.Contains(*b.Error, "; where: public.note") {
		t.Fatalf("waiting %q, error %v", b.Waiting, b.Error)
	}
}
