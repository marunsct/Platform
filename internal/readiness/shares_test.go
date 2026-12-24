// SPDX-License-Identifier: Apache-2.0

package readiness

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// manyTenants is a production installation with n organisations; those numbered in without have no security policy.
func manyTenants(n int, without ...int) Facts {
	f := prodFacts()
	reviewed := now.Add(-10 * 24 * time.Hour)
	bare := map[int]bool{}
	for _, i := range without {
		bare[i] = true
	}
	f.Tenants = nil
	for i := range n {
		t := Tenant{ID: uuid.New(), Slug: fmt.Sprintf("org-%05d", i), Kind: "company", Status: "active", SinksActive: 1,
			Audit: Chain{OK: true, Events: 12}, LastAccessReview: &reviewed, RetentionDays: 400}
		if !bare[i] {
			t.PolicySet, t.RequireMFA, t.SessionMaxAge, t.IdleTimeout, t.AllowedEmailDomains = true, true, ptr(28800), ptr(1800), 1
		}
		f.Tenants = append(f.Tenants, t)
	}
	return f
}

func asJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func controlOf(t *testing.T, doc map[string]any, id string) map[string]any {
	t.Helper()
	for _, c := range doc["controls"].([]any) {
		if c := c.(map[string]any); c["id"] == id {
			return c
		}
	}
	return nil
}

// TestReportStaysSmallWithManyOrganisations: a report names at most 20 organisations per control, however many there
// are, and carries the counts.
func TestReportStaysSmallWithManyOrganisations(t *testing.T) {
	f := manyTenants(10000)
	for i := range f.Tenants { // the worst case: none has anything
		f.Tenants[i] = Tenant{ID: f.Tenants[i].ID, Slug: f.Tenants[i].Slug, Kind: "company", Status: "active", Agents: 2,
			AgentsWithoutOwner: 1, SinksFailing: 1, Audit: Chain{Reason: "seq 4: hash does not match"},
			DomainsFailingCheck: []string{"acme.example"}}
	}
	r := Evaluate(f)
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) >= 100_000 {
		t.Errorf("the report of 10,000 organisations is %d bytes", len(raw))
	}
	mfa := controlOf(t, asJSON(t, r), "tenant-mfa")
	if mfa["passing"] != 0.0 || mfa["total"] != 10000.0 {
		t.Errorf("tenant-mfa: %v of %v", mfa["passing"], mfa["total"])
	}
	listed, _ := mfa["tenants"].([]any)
	if len(listed) != 20 || listed[0].(map[string]any)["slug"] != "org-00000" {
		t.Errorf("%d organisations listed", len(listed))
	}
	if c := controlOf(t, asJSON(t, r), "install-kek"); c["passing"] != nil || c["total"] != nil {
		t.Errorf("an installation control has counts: %v", c)
	}
}

// TestChoicesCountByShare: what each organisation chooses for itself never fails the installation; it counts by the
// share that chose it, and only a report where every one did reads 100.
func TestChoicesCountByShare(t *testing.T) {
	r := asJSON(t, Evaluate(manyTenants(100, 7)))
	if r["failed"] != 0.0 {
		t.Errorf("%v controls fail", r["failed"])
	}
	mfa := controlOf(t, r, "tenant-mfa")
	if mfa["status"] != "by-choice" || mfa["kind"] != "customer-choice" || mfa["passing"] != 99.0 || mfa["total"] != 100.0 {
		t.Errorf("tenant-mfa: %v", mfa)
	}
	if s := r["score"].(float64); s < 99 || s >= 100 {
		t.Errorf("score %v", s)
	}
	if s := Evaluate(manyTenants(10000, 7)).Score; s != 99.9 {
		t.Errorf("one organisation of 10,000 without a policy: score %v, want 99.9", s)
	}
	if s := Evaluate(manyTenants(100)).Score; s != 100 {
		t.Errorf("score %v, want 100", s)
	}

	// an audit log that does not verify is nobody's choice
	f := manyTenants(100)
	f.Tenants[3].Audit = Chain{Reason: "seq 4: hash does not match"}
	broken := controlOf(t, asJSON(t, Evaluate(f)), "tenant-audit-chain")
	if broken["status"] != "fail" || broken["kind"] != "required" || broken["passing"] != 99.0 {
		t.Errorf("tenant-audit-chain: %v", broken)
	}
}

// TestTrustPageShowsChoicesAsShares: one customer's own setting is not shown as a gap of the installation, nor
// rounded away.
func TestTrustPageShowsChoicesAsShares(t *testing.T) {
	for _, c := range []struct {
		n       int
		without []int
		says    string
	}{
		{100, []int{7}, "required by 99% of organisations"},
		{10000, []int{7}, "required by 99% of organisations"},
		{2, []int{0, 1}, "required by 0% of organisations"},
		{2, nil, "required by 100% of organisations"},
	} {
		tr := Public(Evaluate(manyTenants(c.n, c.without...)), "")
		mfa := controlOf(t, asJSON(t, tr), "tenant-mfa")
		if d, _ := mfa["detail"].(string); mfa["status"] != "available" || !strings.HasPrefix(d, c.says) {
			t.Errorf("%d organisations, %d without: %v", c.n, len(c.without), mfa)
		}
		if tr.InPlace != tr.Applicable {
			t.Errorf("in place %d of %d: a choice counted as a gap", tr.InPlace, tr.Applicable)
		}
	}
	if d := shareText("required by %s of organisations", 1, 1000); d != "required by less than 1% of organisations" {
		t.Errorf("one of 1,000: %q", d)
	}
}

// TestReplicaFactsDoNotScore: what one replica has seen since it started informs, and the score is the same whichever
// replica answers.
func TestReplicaFactsDoNotScore(t *testing.T) {
	quiet, busy := prodFacts(), prodFacts()
	quiet.Install.MaxTokenLifetime, busy.Install.MaxTokenLifetime = 10*time.Minute, 10*time.Minute
	quiet.Install.TokenLifetimes = func() (time.Duration, int64) { return 0, 0 }
	busy.Install.TokenLifetimes = func() (time.Duration, int64) { return time.Hour, 4 }
	busy.UntrustedForwarded = 9
	quiet.Tenants[0].RequireMFA, busy.Tenants[0].RequireMFA = false, false
	a, b := Evaluate(quiet), Evaluate(busy)
	if a.Score != b.Score || a.Passed != b.Passed || a.Failed != b.Failed || a.NotApplicable != b.NotApplicable {
		t.Errorf("scores %v and %v, failed %d and %d", a.Score, b.Score, a.Failed, b.Failed)
	}
	c := controlOf(t, asJSON(t, b), "install-token-lifetime")
	if c["kind"] != "informational" || c["status"] != "fail" {
		t.Errorf("install-token-lifetime: %v", c)
	}
}

// TestAgentLogsInform: that agents' changes are logged is a property of Matura, so it neither scores nor counts as a
// control in place on the trust page.
func TestAgentLogsInform(t *testing.T) {
	f := prodFacts()
	f.Tenants[0].Agents = 1
	r := Evaluate(f)
	if c := controlOf(t, asJSON(t, r), "tenant-agent-logs"); c["kind"] != "informational" {
		t.Errorf("tenant-agent-logs: %v", c)
	}
	if c := controlOf(t, asJSON(t, Public(r, "")), "tenant-agent-logs"); c != nil {
		t.Errorf("on the trust page: %v", c)
	}
}

// TestOSCALFindings: a satisfied finding names no fix, a choice only some organisations made is not reported as
// satisfied, and a control for information has no finding.
func TestOSCALFindings(t *testing.T) {
	f := manyTenants(4, 1)
	f.Install.SMTPConfigured = false
	f.Install.TrustedProxies = 1
	doc := asJSON(t, OSCAL(Evaluate(f)))
	res := doc["assessment-results"].(map[string]any)["results"].([]any)[0].(map[string]any)
	findings := map[string]map[string]any{}
	for _, x := range res["findings"].([]any) {
		x := x.(map[string]any)
		findings[x["target"].(map[string]any)["target-id"].(string)] = x
	}
	for id, x := range findings {
		state := x["target"].(map[string]any)["status"].(map[string]any)["state"]
		if fix := strings.Contains(x["description"].(string), "Fix: "); fix != (state == "not-satisfied") {
			t.Errorf("%s: %s, and its description is %q", id, state, x["description"])
		}
	}
	mfa := findings["tenant-mfa"]["target"].(map[string]any)["status"].(map[string]any)
	if mfa["state"] != "not-satisfied" || mfa["reason"] != "other" || !strings.Contains(fmt.Sprint(mfa["remarks"]), "3 of 4") {
		t.Errorf("tenant-mfa: %v", mfa)
	}
	if findings["install-trusted-proxies"] != nil {
		t.Error("a control for information has a finding")
	}
}
