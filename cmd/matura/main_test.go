// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/readiness"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

func intp(i int) *int { return &i }

// fixedReport is a report from a known installation: production settings, one company with every gap closed but
// streaming, one without a policy, a restore test eight days old and no access review.
func fixedReport() readiness.Report {
	now := time.Date(2026, 10, 17, 9, 30, 0, 0, time.UTC)
	f := readiness.Facts{Now: now,
		Install: readiness.Install{Product: "Acme Cloud", Env: "production", Auth: "oidc", OperatorSecondFactor: true, KEKConfigured: true, TenantKeys: true,
			SMTPConfigured: true, MetricsEnabled: true, PublicURL: "https://id.acme.example"},
		Installation: readiness.Chain{OK: true, Events: 212},
		Webhooks:     readiness.Webhooks{Active: 2, Failing: 1, Dropped: 3},
		Tenants: []readiness.Tenant{
			{ID: uuid.MustParse("0192a000-0000-7000-8000-000000000001"), Slug: "acme", Kind: "company", Status: "active",
				PolicySet: true, RequireMFA: true, SessionMaxAge: intp(28800), IdleTimeout: intp(1800),
				AllowedEmailDomains: 1, IPAllowlist: 1, RetentionDays: 730, LegalHold: true, Audit: readiness.Chain{OK: true, Events: 90},
				LastAccessReview: timep(now.Add(-30 * 24 * time.Hour))},
			{ID: uuid.MustParse("0192a000-0000-7000-8000-000000000002"), Slug: "globex", Kind: "company", Status: "active",
				SinksActive: 1, RetentionDays: 90, Audit: readiness.Chain{OK: true, Events: 14}},
		},
		Latest: map[string]*readiness.Evidence{
			"restore-test":       {Kind: "restore-test", Passed: true, RecordedAt: now.Add(-8 * 24 * time.Hour)},
			"vulnerability-scan": {Kind: "vulnerability-scan", Passed: true, RecordedAt: now.Add(-2 * 24 * time.Hour)},
		},
		Recent: map[string]int{"restore-test": 2, "vulnerability-scan": 1},
		// two apps with a data map and a check login: one passed yesterday, one's latest check found a problem
		AppIsolation: []readiness.AppIsolation{
			{App: "notes", Service: "main", Result: "passed", At: timep(now.Add(-20 * time.Hour)), Current: true},
			{App: "ledger", Service: "main", Result: "findings", At: timep(now.Add(-20 * time.Hour)), Current: true},
		},
	}
	return readiness.Evaluate(f)
}

// fakeMaturad serves the fixed report to an operator token, like GET /admin/v1/readiness.
func fakeMaturad(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/v1/readiness" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer op-token" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"missing bearer token"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(fixedReport())
	}))
	t.Cleanup(srv.Close)
	return srv
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./cmd/matura -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file (go test ./cmd/matura -update after checking the change):\n%s", name, got)
	}
}

func runCheck(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(append([]string{"check"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func TestCheckOutputs(t *testing.T) {
	srv := fakeMaturad(t)
	t.Setenv("MATURA_TOKEN", "op-token")
	t.Setenv("MATURA_URL", srv.URL)

	code, out, stderr := runCheck(t, "--json")
	if code != 0 {
		t.Fatalf("--json: exit %d: %s", code, stderr)
	}
	golden(t, "check.json", []byte(out))
	var rep readiness.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil || rep.Score != 73.9 || rep.Failed != 3 || rep.ByChoice != 6 {
		t.Fatalf("report: score %v, %d failed, %v", rep.Score, rep.Failed, err)
	}

	code, out, _ = runCheck(t, "--oscal")
	if code != 0 {
		t.Fatalf("--oscal: exit %d", code)
	}
	golden(t, "check.oscal.json", []byte(out))

	code, out, _ = runCheck(t)
	if code != 0 {
		t.Fatalf("table: exit %d", code)
	}
	golden(t, "check.txt", []byte(out))
	for _, want := range []string{"FAIL    install-webhooks", "1/2     tenant-mfa", "(n/a)   install-token-lifetime", "fix:  Review operators", "maps to: SOC 2 CC6.2"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q", want)
		}
	}
}

func TestCheckMinScoreAndErrors(t *testing.T) {
	srv := fakeMaturad(t)
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "op-token")
	if code, _, _ := runCheck(t, "--json", "--min-score", "73.9"); code != 0 {
		t.Fatalf("score above the minimum: exit %d", code)
	}
	if code, _, stderr := runCheck(t, "--json", "--min-score", "80"); code != 1 || !strings.Contains(stderr, "below --min-score") {
		t.Fatalf("score below the minimum: exit %d, %q", code, stderr)
	}
	if code, _, _ := runCheck(t, "--json", "--oscal"); code != 2 {
		t.Fatalf("--json with --oscal: exit %d", code)
	}
	t.Setenv("MATURA_TOKEN", "")
	if code, _, stderr := runCheck(t); code != 2 || !strings.Contains(stderr, "set MATURA_TOKEN") {
		t.Fatalf("no token: exit %d, %q", code, stderr)
	}
	if code := run([]string{"nope"}, io.Discard, io.Discard); code != 2 {
		t.Fatalf("unknown command: exit %d", code)
	}
}

func TestCheckFillsPolicies(t *testing.T) {
	srv := fakeMaturad(t)
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "op-token")
	out := t.TempDir()
	code, stdout, stderr := runCheck(t, "--json", "--policies", "../../docs/templates", "--out", out,
		"--set", "organisation=Acme Ltd", "--set", "backup_frequency=daily at 02:00 UTC")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !json.Valid([]byte(stdout)) {
		t.Fatal("--json output mixed with policy messages")
	}
	for _, name := range []string{"access-control-policy.md", "incident-response-policy.md", "backup-policy.md",
		"security-whitepaper.md", "questionnaire-answers.md"} {
		if !strings.Contains(stderr, filepath.Join(out, name)) {
			t.Errorf("no message for %s: %s", name, stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "README.md")); err == nil {
		t.Error("README.md was treated as a template")
	}
	access, _ := os.ReadFile(filepath.Join(out, "access-control-policy.md"))
	backup, _ := os.ReadFile(filepath.Join(out, "backup-policy.md"))
	for doc, wants := range map[string][]string{
		string(access): {"# Access control policy — Acme Ltd", "**TEMPLATE.**",
			"required by the security policy of 1 of 2 organisations", "OpenID Connect", "{{policy_owner}}",
			"no access review recorded"},
		string(backup): {"Backups run daily at 02:00 UTC", "restore test passed on 2026-10-09 (2 recorded in the last 90 days)"},
	} {
		for _, w := range wants {
			if !strings.Contains(doc, w) {
				t.Errorf("filled policy lacks %q", w)
			}
		}
	}
	if !strings.Contains(stderr, "still to fill") || !strings.Contains(stderr, "policy_owner") ||
		strings.Contains(stderr, "organisation,") {
		t.Errorf("unfilled placeholders not reported correctly: %s", stderr)
	}
}

// organisational are values for every placeholder only the organisation can fill, as the placeholder's name.
func organisational(t *testing.T, templates string, filled map[string]string) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(templates, "*.md"))
	args, seen := []string{}, map[string]bool{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range placeholder.FindAllStringSubmatch(string(raw), -1) {
			if _, ok := filled[m[1]]; !ok && !seen[m[1]] && m[1] != "placeholder" {
				seen[m[1]] = true
				args = append(args, "--set", m[1]+"=["+m[1]+"]")
			}
		}
	}
	return args
}

// TestFilledPolicies pins the documents people hand to customers and auditors, filled from the fixed report.
func TestFilledPolicies(t *testing.T) {
	srv := fakeMaturad(t)
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "op-token")
	const templates = "../../docs/templates"
	out := t.TempDir()
	args := append([]string{"--json", "--policies", templates, "--out", out},
		organisational(t, templates, policyValues(fixedReport()))...)
	if code, _, stderr := runCheck(t, args...); code != 0 || strings.Contains(stderr, "still to fill") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if err := os.MkdirAll("testdata/policies", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"access-control-policy.md", "incident-response-policy.md", "backup-policy.md",
		"security-whitepaper.md", "questionnaire-answers.md"} {
		got, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		golden(t, "policies/"+name, got)
	}
}

// TestPoliciesUseTheRegion: MATURA_REGION fills hosting_region, --set wins, and without either it stays open.
func TestPoliciesUseTheRegion(t *testing.T) {
	hosting := func(region string, sets map[string]string) string {
		rep, out := fixedReport(), t.TempDir()
		rep.Summary.Region = region
		if err := fillPolicies("../../docs/templates", out, rep, sets, io.Discard); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(out, "security-whitepaper.md"))
		if err != nil {
			t.Fatal(err)
		}
		_, after, _ := strings.Cut(string(raw), "| Hosting | ")
		line, _, _ := strings.Cut(after, " |")
		return line
	}
	const region = "Tokyo (ap-northeast-1)"
	if got := hosting(region, nil); got != "{{hosting_provider}}, region "+region {
		t.Errorf("from the report: %s", got)
	}
	if got := hosting(region, map[string]string{"hosting_region": "Osaka"}); got != "{{hosting_provider}}, region Osaka" {
		t.Errorf("--set: %s", got)
	}
	if got := hosting("", nil); got != "{{hosting_provider}}, region {{hosting_region}}" {
		t.Errorf("without a region: %s", got)
	}
}

// filledDocuments fills every template from a report and returns them as one text on one line per paragraph.
func filledDocuments(t *testing.T, rep readiness.Report) string {
	t.Helper()
	out := t.TempDir()
	if err := fillPolicies("../../docs/templates", out, rep, nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(out, "*.md"))
	var all strings.Builder
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all.WriteString(strings.Join(strings.Fields(string(raw)), " ") + "\n")
	}
	return all.String()
}

// TestPoliciesFollowTheInstallation: a document says of a setting what the installation has, on and off, and never
// what no installation guarantees.
func TestPoliciesFollowTheInstallation(t *testing.T) {
	facts := func(change func(*readiness.Facts)) readiness.Facts {
		f := readiness.Facts{Now: time.Date(2026, 10, 17, 9, 30, 0, 0, time.UTC),
			Install: readiness.Install{Product: "Acme Cloud", Env: "production", Auth: "oidc", OperatorSecondFactor: true,
				KEKConfigured: true, TenantKeys: true, PublicURL: "https://id.acme.example"},
			Tenants: []readiness.Tenant{{Slug: "secretcorp", Kind: "company", Status: "active", RetentionDays: 400}}}
		change(&f)
		return f
	}
	for _, tc := range []struct {
		name   string
		change func(*readiness.Facts)
		has    []string
		lacks  []string
	}{
		{"as installed", func(*readiness.Facts) {},
			[]string{"kept 400 days, then purged", "no organisation is under legal hold",
				"takes a person's own sign-in with a second factor", "under keys of that organisation's own",
				"no restore test recorded", "0 of 1 organisations"},
			[]string{"does not hold every operator", "none recorded"}},
		{"everything off", func(f *readiness.Facts) {
			f.Install.OperatorSecondFactor, f.Install.TenantKeys = false, false
			f.Tenants[0].LegalHold = true
			f.Tenants = append(f.Tenants, readiness.Tenant{Slug: "other", Kind: "company", Status: "active", RetentionDays: 30})
		},
			[]string{"kept from 30 to 400 days, as each organisation sets, then purged", "1 organisation is under legal hold",
				"does not hold every operator sign-in to a second factor", "Keys per organisation are turned off"},
			[]string{"takes a person's own sign-in with a second factor", "under keys of that organisation's own"}},
		{"development sign-in", func(f *readiness.Facts) { f.Install.Auth = "dev" },
			[]string{"trusts the sign-in headers of requests without checking them"},
			[]string{"takes a person's own sign-in with a second factor"}},
	} {
		doc := filledDocuments(t, readiness.Evaluate(facts(tc.change)))
		for _, want := range tc.has {
			if !strings.Contains(doc, want) {
				t.Errorf("%s: no document says %q", tc.name, want)
			}
		}
		for _, bad := range append(tc.lacks, "no update or delete path", "always sign in with multi-factor", "effect at once", "access at once",
			"instant", "crypto-shred", "every change is reviewed", "TLS for every external connection", "secretcorp") {
			if strings.Contains(doc, bad) {
				t.Errorf("%s: a document says %q", tc.name, bad)
			}
		}
	}

	// the report of an earlier maturad has no retention and none of the newer controls: nothing is made up
	old := readiness.Report{Summary: readiness.Summary{Auth: "oidc", Tenants: 1}}
	v := policyValues(old)
	if _, ok := v["operator_sign_in"]; ok {
		t.Error("operator sign-in described without its control")
	}
	if _, ok := v["tenant_keys"]; ok {
		t.Error("tenant keys described without their control")
	}
	if strings.Contains(v["audit_retention"], "legal hold") {
		t.Errorf("audit retention: %q", v["audit_retention"])
	}
}

// TestCheckAgainstMaturad runs the command against a real maturad over a test database.
func TestCheckAgainstMaturad(t *testing.T) {
	pool := testdb.New(t)
	keys, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	server := api.New(store.New(pool), api.DevAuthenticator{}, keys, slog.New(slog.NewTextHandler(io.Discard, nil)))
	server.SetReadiness(readiness.Install{Product: "Matura", Env: "development", Auth: "dev", PublicURL: "http://localhost:6001"})
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "")
	t.Setenv("MATURA_DEV_USER", uuid.NewString())

	code, out, stderr := runCheck(t, "--json", "--min-score", "50")
	var rep readiness.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("output: %v: %s %s", err, out, stderr)
	}
	if code != 1 || rep.Score >= 50 || len(rep.Controls) != len(readiness.Catalogue) {
		t.Fatalf("a development install: exit %d, score %v, %d controls", code, rep.Score, len(rep.Controls))
	}
}

func timep(t time.Time) *time.Time { return &t }

func TestVersionCommand(t *testing.T) {
	for _, arg := range []string{"version", "--version"} {
		var out, errOut bytes.Buffer
		if code := run([]string{arg}, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "matura ") ||
			!strings.Contains(out.String(), "(commit ") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", arg, code, out.String(), errOut.String())
		}
	}
}
