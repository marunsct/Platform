// SPDX-License-Identifier: Apache-2.0

package store

import (
	"testing"

	"github.com/marunsct/Platform/internal/datamap"
)

// An erase run is one row over all its turns, so what its turns showed of what the login sees is carried in its
// report: a table an early turn emptied is still proven turns later, through a turn that never reached the database
// and one that ran out of time again, and only for the same map, login and policies (W11 review).
func TestEraseEvidenceIsCarriedOverTheTurns(t *testing.T) {
	turn := func(hash, login, result string, tables ...datamap.TableReport) datamap.Report {
		return datamap.Report{Format: datamap.ReportFormat, Kind: datamap.KindErase, Result: result,
			Map: datamap.MapInfo{Hash: hash}, Runner: datamap.RunnerInfo{LoginID: login}, Tables: tables}
	}
	tr := func(name string, counted int64, policies, proof string) datamap.TableReport {
		return datamap.TableReport{Table: name, Counted: counted, Policies: policies, Proof: proof}
	}
	next := func(prev []byte, r datamap.Report) []byte {
		t.Helper()
		raw, err := withEraseProof(prev, r)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	// turn 1 counted the person's rows in token and note, emptied token, and ran out of time
	r1 := next(nil, turn("h1", "l1", datamap.ResultRunning, tr("token", 5, "p-token", ""), tr("note", 9, "p-note", "")))
	// turn 2 never reached the database
	r2 := next(r1, turn("h1", "l1", datamap.ResultFailed))
	// turn 3 could not even name its login
	r3 := next(r2, turn("", "", datamap.ResultFailed))
	// turn 4 counted nothing in token (emptied by turn 1) and ran out of time in note again
	r4 := next(r3, turn("h1", "l1", datamap.ResultRunning, tr("token", 0, "p-token", ""), tr("note", 4, "p-note2", "")))
	for i, raw := range [][]byte{r1, r2, r3, r4} {
		got := eraseEvidence(raw, "h1", "l1")
		if got["token"].Counted < 1 || got["token"].Policies != "p-token" || got["note"].Counted < 1 {
			t.Fatalf("after turn %d: %+v", i+1, got)
		}
	}
	if got := eraseEvidence(r4, "h1", "l1"); got["note"].Policies != "p-note2" {
		t.Fatalf("the newest count's policies: %+v", got)
	}
	// another map, another login, or none: no evidence
	for _, c := range [][2]string{{"h2", "l1"}, {"h1", "l2"}, {"", ""}, {"h1", ""}} {
		if got := eraseEvidence(r4, c[0], c[1]); len(got) != 0 {
			t.Fatalf("evidence for map %q login %q: %+v", c[0], c[1], got)
		}
	}
	// a turn by another map drops what the turns by the old one showed, also for a later turn by the old map's hash
	r5 := next(r4, turn("h2", "l1", datamap.ResultFailed, tr("note", 2, "p-note2", "")))
	if got := eraseEvidence(r5, "h1", "l1"); len(got) != 0 {
		t.Fatalf("evidence of an older map kept: %+v", got)
	}
	if got := eraseEvidence(r5, "h2", "l1"); len(got) != 1 || got["note"].Counted < 1 {
		t.Fatalf("evidence of the new map: %+v", got)
	}
	// a report without anything to carry is written as it is
	if raw := next(nil, turn("h1", "l1", datamap.ResultFailed)); len(eraseEvidence(raw, "h1", "l1")) != 0 {
		t.Fatalf("evidence from nothing: %s", raw)
	}
}
