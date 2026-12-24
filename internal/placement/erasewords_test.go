// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/store"
)

// An operator's word stands in for an erasure that was tried, or that nobody took for a day: not for one that has not
// had its turn, nor for one that is under way.
func TestVouchingWaitsForAFirstTurn(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	a := e.tenant("orga")
	ana := e.person("ana")
	if _, err := e.st.AddMember(ctx, operator, a, ana, "member"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	runs, err := e.st.UserDataErasures(ctx, ana)
	if err != nil || len(runs) != 1 || runs[0].Result != nil {
		t.Fatalf("runs: %v %+v", err, runs)
	}
	vouch := func() error {
		_, err := e.st.VouchErasure(ctx, operator, runs[0].ID, "the app's database was restored without this person")
		return err
	}
	set := func(sql string) {
		t.Helper()
		if _, err := e.su.Exec(ctx, `UPDATE data_run SET `+sql+` WHERE id = $1`, runs[0].ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := vouch(); !errors.Is(err, store.ErrConflict) || !strings.Contains(err.Error(), "first turn") {
		t.Fatalf("vouched for a run that was never tried: %v", err)
	}
	set(`result = 'running'`) // a turn ended with more to do: the next is due at once
	if err := vouch(); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("vouched for a run that is under way: %v", err)
	}
	if n := e.audits(a, "app.person_erasure_vouched"); n != 0 {
		t.Fatalf("%d words audited", n)
	}
	set(`result = NULL, created_at = now() - interval '25 hours'`) // nobody took it: the list of held runs shows it
	if err := vouch(); err != nil {
		t.Fatalf("a run nobody took for a day: %v", err)
	}
}

// An app that says again within a minute what it erased is answered as before, and writes nothing; later it may
// correct itself.
func TestRepeatedErasureClaimsAreRecordedOnce(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	e.changeMap(func(m *datamap.Map) { m.Delete.By = datamap.ByApp })
	ana := e.person("ana")
	orgs := []uuid.UUID{e.tenant("orga"), e.tenant("orgb")}
	for _, tid := range orgs {
		if _, err := e.st.AddMember(ctx, operator, tid, ana, "member"); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	claim := func(notes int64) {
		t.Helper()
		n, err := e.st.AppErasureClaim(ctx, e.app, ana, &store.AppDataReport{Counts: map[string]int64{"notes": notes}})
		if err != nil || n != 2 {
			t.Fatalf("claim: %d %v", n, err)
		}
	}
	recorded := func(audits int, counted int64) {
		t.Helper()
		for _, tid := range orgs {
			if n := e.audits(tid, "app.person_erasure_claimed"); n != audits {
				t.Fatalf("%d audit entries, want %d", n, audits)
			}
		}
		runs, err := e.st.UserDataErasures(ctx, ana)
		if err != nil || len(runs) != 2 {
			t.Fatalf("runs: %v %+v", err, runs)
		}
		for _, r := range runs {
			if r.Result == nil || *r.Result != store.ResultClaimed || r.Counted != counted {
				t.Fatalf("run: %+v", r)
			}
		}
	}
	claim(3)
	recorded(1, 3)
	for range 3 {
		claim(4)
	}
	recorded(1, 3)
	if _, err := e.su.Exec(ctx, `UPDATE data_run SET heartbeat_at = heartbeat_at - interval '2 minutes'
		WHERE kind = 'erase'`); err != nil {
		t.Fatal(err)
	}
	claim(5)
	recorded(2, 5)
}
