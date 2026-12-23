// SPDX-License-Identifier: Apache-2.0

package readiness

import (
	"strings"
	"testing"
	"time"
)

// TestAppIsolationControl: not applicable while no app has a map and a check login; passes while every service's latest
// check passed with its current map within three periods; otherwise fails, naming the services and why.
func TestAppIsolationControl(t *testing.T) {
	f := prodFacts()
	if c := byID(Evaluate(f))["install-app-isolation"]; c.Status != NotApplicable || !c.Public {
		t.Fatalf("without apps: %s public=%v", c.Status, c.Public)
	}
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	f.AppIsolation = []AppIsolation{
		{App: "notes", Service: "main", Result: "passed", At: ago(2 * time.Hour), Current: true},
		{App: "ledger", Service: "main", Result: "passed", At: ago(60 * time.Hour), Current: true},
	}
	if c := byID(Evaluate(f))["install-app-isolation"]; c.Status != Pass || !strings.Contains(c.Evidence, "2 app services") {
		t.Fatalf("passing: %s %s", c.Status, c.Evidence)
	}
	for name, a := range map[string]AppIsolation{
		"found a problem":           {App: "bad", Service: "main", Result: "findings", At: ago(time.Hour), Current: true},
		"could not show":            {App: "bad", Service: "main", Result: "unproven", At: ago(time.Hour), Current: true},
		"could not be made":         {App: "bad", Service: "main", Result: "failed", At: ago(time.Hour), Current: true},
		"not checked yet":           {App: "bad", Service: "main"},
		"its data map changed":      {App: "bad", Service: "main", Result: "passed", At: ago(time.Hour)},
		"last passed on":            {App: "bad", Service: "main", Result: "passed", At: ago(80 * time.Hour), Current: true},
		"a second service of a bad": {App: "bad", Service: "reports", Result: "findings", At: ago(time.Hour), Current: true},
	} {
		g := f
		g.AppIsolation = append(append([]AppIsolation{}, f.AppIsolation...), a)
		c := byID(Evaluate(g))["install-app-isolation"]
		if c.Status != Fail || !strings.Contains(c.Evidence, "bad") || strings.Contains(c.Evidence, "notes") {
			t.Errorf("%s: %s %s", name, c.Status, c.Evidence)
		}
		if name == "a second service of a bad" && !strings.Contains(c.Evidence, "bad/reports") {
			t.Errorf("%s: the service is not named: %s", name, c.Evidence)
		}
	}
	// a longer period allows an older pass; a shorter one never less than three days
	g := f
	g.AppIsolation = []AppIsolation{{App: "slow", Service: "main", Result: "passed", At: ago(100 * time.Hour), Current: true}}
	if c := byID(Evaluate(g))["install-app-isolation"]; c.Status != Fail {
		t.Errorf("a pass 100 hours old with a daily check: %s", c.Status)
	}
	g.Install.IsolationEvery = 7 * 24 * time.Hour
	if c := byID(Evaluate(g))["install-app-isolation"]; c.Status != Pass {
		t.Errorf("a pass 100 hours old with a weekly check: %s %s", c.Status, c.Evidence)
	}
	g.Install.IsolationEvery = time.Hour
	g.AppIsolation[0].At = ago(60 * time.Hour)
	if c := byID(Evaluate(g))["install-app-isolation"]; c.Status != Pass {
		t.Errorf("an hourly check is still given three days: %s %s", c.Status, c.Evidence)
	}
}
