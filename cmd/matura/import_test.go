// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func fixtureFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/import/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func tenantsOf(u ImportUser) map[string]string {
	out := map[string]string{}
	for _, t := range u.Tenants {
		out[t.Slug] = t.TenantRole
	}
	return out
}

func TestFromAuth0(t *testing.T) {
	users, err := fromAuth0(fixtureFile(t, "auth0.ndjson"), importOptions{Tenant: "globex", Owners: map[string]bool{"cy@globex.test": true}})
	if err != nil || len(users) != 3 {
		t.Fatalf("%v %v", users, err)
	}
	ana, bo, cy := users[0], users[1], users[2]
	if ana.FirstName != "Ana" || !ana.EmailVerified || ana.ExternalID != "auth0|1" || tenantsOf(ana)["acme"] != "owner" {
		t.Fatalf("ana: %+v", ana)
	}
	if bo.FirstName != "Bo" || tenantsOf(bo)["acme"] != "member" {
		t.Fatalf("bo: %+v", bo)
	}
	if !cy.Disabled || tenantsOf(cy)["globex"] != "owner" { // no tenant in the export: --tenant
		t.Fatalf("cy: %+v", cy)
	}
}

func TestFromClerk(t *testing.T) {
	users, err := fromClerk(fixtureFile(t, "clerk-users.json"), fixtureFile(t, "clerk-memberships.json"),
		importOptions{AppRole: "devflow:viewer"})
	if err != nil || len(users) != 2 {
		t.Fatalf("%v %v", users, err)
	}
	ana, bo := users[0], users[1]
	if ana.Email != "ana@acme.test" || !ana.EmailVerified || tenantsOf(ana)["acme"] != "admin" || tenantsOf(ana)["globex"] != "member" ||
		len(ana.Tenants[0].AppRoles) != 1 || ana.Tenants[0].AppRoles[0].Role != "viewer" {
		t.Fatalf("ana: %+v", ana)
	}
	if bo.EmailVerified || !bo.Disabled || tenantsOf(bo)["acme"] != "member" {
		t.Fatalf("bo: %+v", bo)
	}
	csv := "id,first_name,last_name,primary_email_address\nuser_9,Dee,Doe,dee@acme.test\n"
	users, err = fromClerk([]byte(csv), nil, importOptions{Tenant: "acme"})
	if err != nil || len(users) != 1 || users[0].Email != "dee@acme.test" || tenantsOf(users[0])["acme"] != "member" {
		t.Fatalf("csv: %+v %v", users, err)
	}
}

// TestFromClerkCSVVerification: an address is verified only when the export lists it as verified, and accounts Clerk
// keeps out are imported deactivated.
func TestFromClerkCSVVerification(t *testing.T) {
	var warned []string
	o := importOptions{Warn: func(s string) { warned = append(warned, s) }}
	users, err := fromClerk([]byte(`id,primary_email_address,verified_email_addresses,unverified_email_addresses,banned,locked
u1,ana@acme.test,ana@acme.test,,false,false
u2,bo@acme.test,other@acme.test,bo@acme.test,,
u3,cy@acme.test,old@acme.test|Cy@acme.test,,true,
u4,dee@acme.test,"old@acme.test, dee@acme.test",,,TRUE
u5,eve@acme.test,,eve@acme.test,,
u6,,x@acme.test,,,
`), nil, o)
	if err != nil || len(users) != 6 || len(warned) != 0 {
		t.Fatalf("%v %v %v", users, warned, err)
	}
	for i, want := range []struct{ verified, disabled bool }{{true, false}, {false, false}, {true, true}, {true, true},
		{false, false}, {false, false}} {
		if users[i].EmailVerified != want.verified || users[i].Disabled != want.disabled {
			t.Errorf("%s: %+v, want %+v", users[i].ExternalID, users[i], want)
		}
	}
	users, err = fromClerk([]byte("id,primary_email_address\nu1,ana@acme.test\nu2,bo@acme.test\n"), nil, o)
	if err != nil || len(warned) != 1 || users[0].EmailVerified || users[1].EmailVerified {
		t.Fatalf("without the column: %+v %v %v", users, warned, err)
	}
}

// TestImportInDevelopment: an import runs on a development installation, as the user of MATURA_DEV_USER.
func TestImportInDevelopment(t *testing.T) {
	srv := realMaturad(t)
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "")
	t.Setenv("MATURA_TOKEN_COMMAND", "")
	t.Setenv("MATURA_DEV_USER", "")
	args := []string{"import", "auth0", "--users", "testdata/import/auth0.ndjson", "--tenant", "globex", "--owners", "cy@globex.test"}
	if code, _, errs := importRunOf(args); code != exitSignedOut || !strings.Contains(errs, "MATURA_DEV_USER") {
		t.Fatalf("without it: exit %d\n%s", code, errs)
	}
	t.Setenv("MATURA_DEV_USER", uuid.NewString())
	// maturad knows the operator, and has no Keycloak here to make accounts in
	if code, out, errs := importRunOf(args); code == exitSignedOut || strings.Contains(errs, "401") {
		t.Fatalf("with it: exit %d\n%s%s", code, out, errs)
	}
}

// TestImportWithAnOperatorToken: maturad's refusal is explained.
func TestImportWithAnOperatorToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"type":"urn:matura:problem:operator-token-scope","detail":"operator tokens cannot call this endpoint"}`))
	}))
	defer srv.Close()
	args, _ := importFixture(t, &fakeImport{})
	t.Setenv("MATURA_TOKEN", "mop_secret-of-the-pipeline")
	code, out, errs := importRunOf(append(args, "--url", srv.URL))
	if code != 2 || !strings.Contains(errs, "imports need your own access token") || strings.Contains(out+errs, "mop_secret") {
		t.Fatalf("exit %d\n%s", code, errs)
	}
}

func TestFromKeycloak(t *testing.T) {
	users, err := fromKeycloak(fixtureFile(t, "keycloak-realm.json"), importOptions{GroupPrefix: "/orgs"})
	if err != nil || len(users) != 2 { // the service account is left out
		t.Fatalf("%+v %v", users, err)
	}
	if tenantsOf(users[0])["acme"] != "admin" || len(users[0].Tenants) != 1 || !users[1].Disabled || tenantsOf(users[1])["acme"] != "member" {
		t.Fatalf("users: %+v", users)
	}
}

func TestBatchesPutOwnersFirst(t *testing.T) {
	users := []ImportUser{{Email: "m1"}, {Email: "o1", Tenants: []ImportTenant{{Slug: "a", TenantRole: "owner"}}}, {Email: "m2"}}
	b := batches(users, 2)
	if len(b) != 2 || b[0][0].Email != "o1" || len(b[1]) != 1 {
		t.Fatalf("%+v", b)
	}
}

// The owners of a tenant, and those linked to them through other tenants, are sent in one request: once a tenant has
// an owner, maturad refuses it another from a later one.
func TestBatchesKeepOwnersOfATenantTogether(t *testing.T) {
	owner := func(email string, slugs ...string) ImportUser {
		u := ImportUser{Email: email}
		for _, s := range slugs {
			u.Tenants = append(u.Tenants, ImportTenant{Slug: s, TenantRole: "owner"})
		}
		return u
	}
	users := []ImportUser{owner("a1", "a"), owner("b1", "b"), {Email: "m1"}, owner("c1", "c"), owner("a2", "a", "c"),
		owner("a3", "a"), {Email: "m2"}}
	got := map[string]int{}
	total := 0
	for i, b := range batches(users, 2) {
		for _, u := range b {
			got[u.Email] = i
			total++
		}
	}
	if total != len(users) || got["a1"] != got["a2"] || got["a1"] != got["a3"] || got["a1"] != got["c1"] ||
		got["m1"] < got["b1"] || got["m1"] < got["a1"] {
		t.Fatalf("%v", got)
	}
	many := make([]ImportUser, maxBatch+1)
	for i := range many {
		many[i] = owner("o", "big")
	}
	if b := batches(many, 500); len(b) != 2 || len(b[0]) != maxBatch || len(b[1]) != 1 {
		t.Fatalf("an oversized group: %d requests", len(b))
	}
}

func TestImportCommand(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/v1/users:import" || r.Header.Get("Authorization") != "Bearer op-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		got = append(got, in)
		results := []any{}
		for _, u := range in["users"].([]any) {
			email := u.(map[string]any)["email"].(string)
			status := "created"
			if strings.HasPrefix(email, "cy") {
				status = "existing"
			}
			results = append(results, map[string]any{"email": email, "status": status})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"created": 2, "existing": 1, "failed": 0, "results": results})
	}))
	defer srv.Close()
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "op-token")
	var out, errb bytes.Buffer
	code := run([]string{"import", "auth0", "--users", "testdata/import/auth0.ndjson", "--tenant", "globex", "--owners",
		"cy@globex.test", "--send-password-email"}, &out, &errb)
	if code != 0 || len(got) != 1 || got[0]["send_password_email"] != true ||
		!strings.Contains(out.String(), "imported 3 people: 2 created, 1 already there, 0 failed") {
		t.Fatalf("exit %d: %s %s %v", code, out.String(), errb.String(), got)
	}
	// owners go first in the request
	if first := got[0]["users"].([]any)[0].(map[string]any)["email"]; first != "ana@acme.test" && first != "cy@globex.test" {
		t.Fatalf("first: %v", first)
	}
	out.Reset()
	if code := run([]string{"import", "keycloak", "--users", "testdata/import/keycloak-realm.json", "--group-prefix", "/orgs",
		"--dry-run"}, &out, &errb); code != 0 || !strings.Contains(out.String(), `"slug": "acme"`) {
		t.Fatalf("dry run: %d %s", code, out.String())
	}
	if code := run([]string{"import", "okta", "--users", "x"}, &out, &errb); code != 2 {
		t.Fatalf("unknown source: %d", code)
	}
}

// fakeImport is a maturad that records who each accepted request carried.
type fakeImport struct {
	mu       sync.Mutex
	requests int
	sent     []string // the first person of each accepted batch
	tokens   []string // the token of every request
	// answer returns a status other than 200 to refuse request n (from 1)
	answer func(n int, token string) int
}

func (f *fakeImport) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.tokens = append(f.tokens, token)
	if f.answer != nil {
		if status := f.answer(f.requests, token); status != 0 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"detail":"refused"}`))
			return
		}
	}
	var in struct{ Users []ImportUser }
	_ = json.NewDecoder(r.Body).Decode(&in)
	f.sent = append(f.sent, in.Users[0].Email)
	results := []any{}
	for _, u := range in.Users {
		results = append(results, map[string]any{"email": u.Email, "status": "created"})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"created": len(in.Users), "existing": 0, "failed": 0, "results": results})
}

// importFixture starts a fake maturad and writes an export of five people, sent one per batch.
func importFixture(t *testing.T, f *fakeImport) (args []string, dir string) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "")
	t.Setenv("MATURA_TOKEN_COMMAND", "")
	dir = t.TempDir()
	var users []string
	for i := 1; i <= 5; i++ {
		users = append(users, fmt.Sprintf(`{"email":"p%d@acme.test"}`, i))
	}
	file := filepath.Join(dir, "users.json")
	if err := os.WriteFile(file, []byte("["+strings.Join(users, ",")+"]"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"import", "auth0", "--users", file, "--batch", "1"}, dir
}

// countingCommand prints token-1, token-2, … and returns how often it ran.
func countingCommand(t *testing.T, dir string) func() int {
	t.Helper()
	count := filepath.Join(dir, "runs")
	t.Setenv("MATURA_TOKEN_COMMAND", "echo x >>'"+count+"'; echo token-$(($(wc -l <'"+count+"')))")
	return func() int {
		b, _ := os.ReadFile(count)
		return strings.Count(string(b), "\n")
	}
}

func importRunOf(args []string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func people(n ...int) []string {
	var out []string
	for _, i := range n {
		out = append(out, "p"+strconv.Itoa(i)+"@acme.test")
	}
	return out
}

func TestImportRenewsTheTokenOn401(t *testing.T) {
	f := &fakeImport{answer: func(n int, _ string) int {
		if n == 3 {
			return http.StatusUnauthorized
		}
		return 0
	}}
	args, dir := importFixture(t, f)
	runs := countingCommand(t, dir)
	t.Setenv("MATURA_TOKEN", "stale") // the command is what counts
	code, out, errs := importRunOf(args)
	if code != 0 || runs() != 2 || !slices.Equal(f.sent, people(1, 2, 3, 4, 5)) ||
		!strings.Contains(out, "imported 5 people: 5 created") {
		t.Fatalf("exit %d, %d runs, sent %v\n%s%s", code, runs(), f.sent, out, errs)
	}
	if want := []string{"token-1", "token-1", "token-1", "token-2", "token-2", "token-2"}; !slices.Equal(f.tokens, want) {
		t.Fatalf("tokens %v, want %v", f.tokens, want)
	}
}

// A batch is retried once: a maturad that refuses the new token too ends the run, and the state resumes it.
func TestImportSignedOutAndResumed(t *testing.T) {
	refusing := true
	f := &fakeImport{}
	f.answer = func(int, string) int {
		if refusing && len(f.sent) == 2 {
			return http.StatusUnauthorized
		}
		return 0
	}
	args, dir := importFixture(t, f)
	runs := countingCommand(t, dir)
	state := filepath.Join(dir, "import state")
	args = append(args, "--state", state)
	code, out, errs := importRunOf(args)
	if code != exitSignedOut || runs() != 2 || f.requests != 4 || !slices.Equal(f.sent, people(1, 2)) {
		t.Fatalf("exit %d, %d runs, %d requests, sent %v\n%s%s", code, runs(), f.requests, f.sent, out, errs)
	}
	for _, want := range []string{"signed out after 2 of 5 batches", "To resume:", "matura import auth0 --users",
		"--state '" + state + "'"} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errs)
		}
	}
	if strings.Contains(out+errs, "token-2") {
		t.Error("the token was printed")
	}
	if info, err := os.Stat(state); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v %v", info, err)
	}

	refusing, f.sent = false, nil
	code, out, errs = importRunOf(args)
	if code != 0 || !slices.Equal(f.sent, people(3, 4, 5)) || !strings.Contains(out, "resuming: 2 of 5 batches") ||
		!strings.Contains(out, "imported 5 people: 5 created, 0 already there, 0 failed") {
		t.Fatalf("exit %d, sent %v\n%s%s", code, f.sent, out, errs)
	}

	// finished: a third run asks for no token and sends nothing
	before, requests := runs(), f.requests
	if code, out, errs = importRunOf(args); code != 0 || runs() != before || f.requests != requests {
		t.Fatalf("exit %d, %d requests\n%s%s", code, f.requests-requests, out, errs)
	}
}

func TestImportWithoutACommandExits3On401(t *testing.T) {
	f := &fakeImport{answer: func(n int, _ string) int {
		if n > 1 {
			return http.StatusUnauthorized
		}
		return 0
	}}
	args, _ := importFixture(t, f)
	t.Setenv("MATURA_TOKEN", "op-token")
	code, _, errs := importRunOf(args)
	if code != exitSignedOut || f.requests != 2 || !strings.Contains(errs, "MATURA_TOKEN_COMMAND") ||
		!strings.Contains(errs, "--state matura-import.state") {
		t.Fatalf("exit %d, %d requests\n%s", code, f.requests, errs)
	}
}

func TestImportFailingTokenCommand(t *testing.T) {
	f := &fakeImport{}
	args, _ := importFixture(t, f)
	for _, command := range []string{"exit 1", "true", "echo two words"} {
		t.Setenv("MATURA_TOKEN_COMMAND", command)
		code, _, errs := importRunOf(args)
		if code != exitSignedOut || f.requests != 0 || !strings.Contains(errs, "MATURA_TOKEN_COMMAND") {
			t.Fatalf("%q: exit %d, %d requests\n%s", command, code, f.requests, errs)
		}
	}
}

// Another failure is not a sign-out: exit 2, no new token, and the state still resumes.
func TestImportOtherFailureResumes(t *testing.T) {
	f := &fakeImport{answer: func(n int, _ string) int {
		if n == 2 {
			return http.StatusBadGateway
		}
		return 0
	}}
	args, dir := importFixture(t, f)
	runs := countingCommand(t, dir)
	args = append(args, "--state", filepath.Join(dir, "state"))
	code, _, errs := importRunOf(args)
	if code != 2 || runs() != 1 || !strings.Contains(errs, "stopped after 1 of 5 batches") ||
		!strings.Contains(errs, "To resume:") {
		t.Fatalf("exit %d, %d runs\n%s", code, runs(), errs)
	}
	if code, _, errs = importRunOf(args); code != 0 || !slices.Equal(f.sent, people(1, 2, 3, 4, 5)) {
		t.Fatalf("exit %d, sent %v\n%s", code, f.sent, errs)
	}
}

// The token is replaced before a batch when its exp is less than a minute away.
func TestImportRenewsAnExpiringToken(t *testing.T) {
	jwt := func(life time.Duration) string {
		claims := fmt.Sprintf(`{"exp":%d}`, time.Now().Add(life).Unix())
		return "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".sig"
	}
	f := &fakeImport{}
	args, dir := importFixture(t, f)
	short, long := jwt(30*time.Second), jwt(5*time.Minute)
	first := filepath.Join(dir, "first")
	t.Setenv("MATURA_TOKEN_COMMAND", "if [ -e '"+first+"' ]; then echo "+long+"; else : >'"+first+"'; echo "+short+"; fi")
	code, _, errs := importRunOf(args)
	// the first token is about to expire when the first batch is due; the second lasts
	if want := []string{long, long, long, long, long}; code != 0 || !slices.Equal(f.tokens, want) {
		t.Fatalf("exit %d, tokens %v\n%s", code, f.tokens, errs)
	}
	for token, want := range map[string]bool{short: true, long: false, jwt(-time.Hour): true, "opaque": false,
		"a.!.c": false, "e30.e30.sig": false} {
		if got := expiresSoon(token, time.Now()); got != want {
			t.Errorf("expiresSoon(%q) = %v", token, got)
		}
	}
}

// A state file only skips batches that are the ones it recorded, and no other file is overwritten by it.
func TestImportStateRefusesAnotherImport(t *testing.T) {
	f := &fakeImport{answer: func(n int, _ string) int {
		if n == 3 {
			return http.StatusInternalServerError
		}
		return 0
	}}
	args, dir := importFixture(t, f)
	state := filepath.Join(dir, "state")
	resume := append(slices.Clone(args), "--state", state)
	if code, _, errs := importRunOf(resume); code != 2 {
		t.Fatalf("exit %d\n%s", code, errs)
	}
	saved, _ := os.ReadFile(state)
	if strings.Contains(string(saved), "acme.test") {
		t.Errorf("the state file names people: %s", saved)
	}
	requests := f.requests
	for name, more := range map[string][]string{
		"another batch size": {"--batch", "2"},
		"emails":             {"--send-password-email"},
		"other people":       {"--tenant", "globex"},
		"another maturad":    {"--url", "http://127.0.0.1:1"},
	} {
		code, _, errs := importRunOf(append(slices.Clone(resume), more...))
		if after, _ := os.ReadFile(state); code != 2 || f.requests != requests || !bytes.Equal(after, saved) {
			t.Errorf("%s: exit %d, %d requests\n%s", name, code, f.requests-requests, errs)
		}
	}
	// people not yet sent may be corrected
	users := args[3]
	raw, _ := os.ReadFile(users)
	if err := os.WriteFile(users, bytes.Replace(raw, []byte("p4@"), []byte("p6@"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	f.sent = nil
	if code, _, errs := importRunOf(resume); code != 0 || !slices.Equal(f.sent, people(3, 6, 5)) {
		t.Fatalf("exit %d, sent %v\n%s", code, f.sent, errs)
	}
	// the export given as --state by mistake stays as it is
	before, _ := os.ReadFile(users)
	code, _, errs := importRunOf(append(slices.Clone(args), "--state", users))
	if after, _ := os.ReadFile(users); code != 2 || !bytes.Equal(after, before) {
		t.Fatalf("exit %d\n%s", code, errs)
	}
	// a state file that cannot be written is found before anything is sent
	requests = f.requests
	if code, _, errs := importRunOf(append(slices.Clone(args), "--state", filepath.Join(dir, "no", "state"))); code != 2 ||
		f.requests != requests {
		t.Fatalf("exit %d, %d requests\n%s", code, f.requests-requests, errs)
	}
}

// Problems with people in batches already sent still fail the resumed run.
func TestImportStateKeepsProblems(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 2 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		status := "created"
		if calls == 1 {
			status = "error"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{status: 1, "failed": map[bool]int{true: 1}[calls == 1],
			"results": []any{map[string]any{"email": "x@acme.test", "status": status}}})
	}))
	defer srv.Close()
	args, dir := importFixture(t, &fakeImport{})
	args = append(args, "--url", srv.URL, "--state", filepath.Join(dir, "state"))
	if code, _, errs := importRunOf(args); code != 2 {
		t.Fatalf("exit %d\n%s", code, errs)
	}
	code, out, errs := importRunOf(args)
	if code != 1 || !strings.Contains(out, "4 created, 0 already there, 1 failed") {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
}

// TestImportFollowsAJob: a maturad that runs imports as jobs answers 202; the command asks for the job until it ended,
// renewing the token on a 401 while it waits, and reports the job's result as it would the answer's.
func TestImportFollowsAJob(t *testing.T) {
	defer func(d time.Duration) { jobPoll = d }(jobPoll)
	jobPoll = time.Millisecond
	var mu sync.Mutex
	polls, preferred := 0, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		token := r.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/admin/v1/users:import":
			preferred = r.Header.Get("Prefer")
			w.Header().Set("Location", "/admin/v1/jobs/j1")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"j1","kind":"users.import","state":"queued"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/jobs/j1":
			polls++
			if polls == 2 && token != "Bearer fresh" { // the token expired while the job ran
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if polls < 4 {
				_, _ = w.Write([]byte(`{"id":"j1","state":"running","progress":{"done":1,"total":6},"result":null}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"j1","state":"succeeded","result":{"created":2,"existing":1,"failed":0,` +
				`"results":[{"email":"cy@globex.test","status":"existing","issues":["globex: not made owner"]}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "op-token")
	dir := t.TempDir()
	script := filepath.Join(dir, "token.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho fresh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MATURA_TOKEN_COMMAND", script)
	var out, errb bytes.Buffer
	code := run([]string{"import", "auth0", "--users", "testdata/import/auth0.ndjson", "--tenant", "globex", "--owners",
		"cy@globex.test"}, &out, &errb)
	if code != 1 || preferred != "respond-async" || polls != 4 ||
		!strings.Contains(out.String(), "issue    cy@globex.test: globex: not made owner") ||
		!strings.Contains(out.String(), "imported 3 people: 2 created, 1 already there, 0 failed") {
		t.Fatalf("exit %d, Prefer %q, %d polls: %s %s", code, preferred, polls, out.String(), errb.String())
	}

	// a job that failed stops the run
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"j2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"j2","state":"failed","error":"keycloak went away"}`))
	}))
	defer failing.Close()
	t.Setenv("MATURA_URL", failing.URL)
	out.Reset()
	errb.Reset()
	if code := run([]string{"import", "auth0", "--users", "testdata/import/auth0.ndjson", "--tenant", "globex",
		"--owners", "cy@globex.test"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "keycloak went away") {
		t.Fatalf("failed job: exit %d: %s", code, errb.String())
	}
}
