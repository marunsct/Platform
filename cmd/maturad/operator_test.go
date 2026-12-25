// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/testdb"
)

const operatorRole = "matura-operator"

// operatorSetup is a production installation with a Keycloak and a migrated database, for `maturad operator`.
func operatorSetup(t *testing.T) (*keycloaktest.Server, testdb.URLs) {
	t.Helper()
	db := testdb.NewURLs(t, true)
	productionEnv(t, db.Runtime)
	f := keycloaktest.New(t)
	t.Setenv("MATURA_KEYCLOAK_URL", f.URL)
	t.Setenv("MATURA_KEYCLOAK_CLIENT_SECRET", keycloaktest.ClientSecret)
	return f, db
}

// operator runs `maturad operator args` and returns its status and what it wrote.
func operator(t *testing.T, args ...string) (status int, out, errOut string) {
	t.Helper()
	var o, e bytes.Buffer
	err := operatorCommand(context.Background(), &o, &e, args)
	var told exitStatus
	if err != nil && !errors.As(err, &told) {
		t.Fatalf("operator %q: %v", args, err)
	}
	return int(told), o.String(), e.String()
}

// operatorEvents are the installation's operator.added and operator.removed events, oldest first.
func operatorEvents(t *testing.T, db testdb.URLs) (out []string) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), db.Super)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	rows, err := conn.Query(context.Background(), `SELECT action || ' ' || actor_kind || ' ' || target || ' ' || data::text
		FROM audit_event WHERE tenant_id IS NULL AND action IN ('operator.added', 'operator.removed') ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	if out, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	return out
}

func accountID(t *testing.T, f *keycloaktest.Server, email string) string {
	t.Helper()
	f.Lock()
	defer f.Unlock()
	for id, a := range f.Accounts {
		if a["email"] == email {
			return id
		}
	}
	return ""
}

func TestOperatorAddNewAccount(t *testing.T) {
	f, _ := operatorSetup(t)
	status, out, errOut := operator(t, "add", "Olu@Example.test", "--name", "Olu Ade")
	if status != 0 {
		t.Fatalf("status %d: %s", status, errOut)
	}
	id := accountID(t, f, "olu@example.test")
	if id == "" || strings.Join(f.RealmRoles[id], " ") != operatorRole {
		t.Fatalf("account %q with roles %q", id, f.RealmRoles[id])
	}
	b, _ := json.Marshal(f.Account(id))
	var a struct {
		Username, FirstName, LastName string
		EmailVerified, Enabled        bool
		RequiredActions               []string
		Credentials                   []struct {
			Type, Value string
			Temporary   bool
		}
	}
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatal(err)
	}
	if a.Username != "olu@example.test" || a.FirstName != "Olu" || a.LastName != "Ade" || !a.EmailVerified ||
		!a.Enabled || len(a.RequiredActions) != 1 || a.RequiredActions[0] != "UPDATE_PASSWORD" {
		t.Fatalf("account: %+v", a)
	}
	if len(a.Credentials) != 1 || a.Credentials[0].Type != "password" || !a.Credentials[0].Temporary {
		t.Fatalf("credentials: %+v", a.Credentials)
	}
	password := a.Credentials[0].Value
	if !regexp.MustCompile(`^[A-Za-z0-9]{16}$`).MatchString(password) || strings.Count(out, password) != 1 {
		t.Fatalf("the output must hold the password once:\n%s", out)
	}
	if strings.Contains(errOut, password) {
		t.Fatal("the password is in the log")
	}
	for _, want := range []string{"olu@example.test is an operator now.", "https://id.example.test/portal/",
		"second factor", "not shown again"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestOperatorAddExistingNeedsFlag(t *testing.T) {
	f, db := operatorSetup(t)
	id := f.AddAccount("olu@example.test", "Olu", "Ade")
	before := f.Account(id)
	status, out, errOut := operator(t, "add", "olu@example.test")
	if status != 2 || out != "" || !strings.Contains(errOut, "--existing") || len(f.RealmRoles[id]) != 0 {
		t.Fatalf("without the flag: %d %q %q %v", status, out, errOut, f.RealmRoles[id])
	}
	status, out, errOut = operator(t, "add", "--existing", "olu@example.test")
	if status != 0 || !strings.Contains(out, "Its password did not change.") || len(f.RealmRoles[id]) != 1 {
		t.Fatalf("with it: %d %q %q %v", status, out, errOut, f.RealmRoles[id])
	}
	a, _ := json.Marshal(before)
	if b, _ := json.Marshal(f.Account(id)); !bytes.Equal(a, b) {
		t.Fatalf("the account changed: %s, was %s", b, a)
	}
	if status, out, _ = operator(t, "add", "--existing", "olu@example.test"); status != 0 ||
		!strings.Contains(out, "already an operator") {
		t.Fatalf("again: %d %q", status, out)
	}
	if e := operatorEvents(t, db); len(e) != 1 {
		t.Fatalf("one change is one event: %q", e)
	}
	// nobody gets the role by registering an address first, or while their account is off
	for field, want := range map[string]string{"emailVerified": "not confirmed", "enabled": "disabled"} {
		email := strings.ToLower(field) + "@example.test"
		id := f.AddAccount(email, "", "")
		f.Lock()
		f.Accounts[id][field] = false
		f.Unlock()
		if status, _, errOut := operator(t, "add", email, "--existing"); status != 2 ||
			!strings.Contains(errOut, want) || len(f.RealmRoles[id]) != 0 {
			t.Errorf("%s false: %d %q %v", field, status, errOut, f.RealmRoles[id])
		}
	}
	if status, _, errOut := operator(t, "add", "typo@example.test", "--existing"); status != 2 ||
		!strings.Contains(errOut, "no account") || accountID(t, f, "typo@example.test") != "" {
		t.Errorf("--existing without an account: %d %q", status, errOut)
	}
}

func TestOperatorMailNeedsMailServer(t *testing.T) {
	f, _ := operatorSetup(t)
	t.Setenv("MATURA_SMTP_ADDR", "")
	status, _, errOut := operator(t, "add", "olu@example.test", "--mail")
	if status != 2 || !strings.Contains(errOut, "MATURA_SMTP_ADDR") || len(f.Accounts) != 0 {
		t.Fatalf("without a mail server: %d %q", status, errOut)
	}
	t.Setenv("MATURA_SMTP_ADDR", "smtp.example.test:587")
	status, out, errOut := operator(t, "add", "olu@example.test", "--mail")
	id := accountID(t, f, "olu@example.test")
	if status != 0 || !strings.Contains(out, "A message with a link to set the password went to olu@example.test.") ||
		strings.Contains(out, "not shown again") {
		t.Fatalf("with one: %d %q %q", status, out, errOut)
	}
	if len(f.ActionEmails) != 1 || f.ActionEmails[0] != id+":UPDATE_PASSWORD" || f.Account(id)["credentials"] != nil ||
		len(f.RealmRoles[id]) != 1 {
		t.Fatalf("mail %q, account %v", f.ActionEmails, f.Account(id))
	}
}

func TestOperatorRemove(t *testing.T) {
	f, _ := operatorSetup(t)
	id := f.AddAccount("olu@example.test", "Olu", "Ade")
	f.GrantRealmRole(id, operatorRole)
	status, out, errOut := operator(t, "remove", "olu@example.test")
	if status != 0 || !strings.Contains(out, "no longer an operator") || len(f.RealmRoles[id]) != 0 || f.Account(id) == nil {
		t.Fatalf("%d %q %q %v", status, out, errOut, f.RealmRoles[id])
	}
	if status, out, _ = operator(t, "remove", "olu@example.test"); status != 0 || !strings.Contains(out, "not an operator") {
		t.Fatalf("again: %d %q", status, out)
	}
	if status, _, errOut = operator(t, "remove", "nobody@example.test"); status != 2 || !strings.Contains(errOut, "no account") {
		t.Fatalf("no account: %d %q", status, errOut)
	}
}

func TestOperatorAddWritesAudit(t *testing.T) {
	f, db := operatorSetup(t)
	if status, _, errOut := operator(t, "add", "olu@example.test"); status != 0 {
		t.Fatal(errOut)
	}
	id := accountID(t, f, "olu@example.test")
	if status, _, errOut := operator(t, "remove", "olu@example.test"); status != 0 {
		t.Fatal(errOut)
	}
	got := strings.Join(operatorEvents(t, db), "\n")
	want := `operator.added system users/` + id +
		` {"by": "maturad operator", "mail": false, "email": "olu@example.test", "new_account": true}` + "\n" +
		`operator.removed system users/` + id +
		` {"by": "maturad operator", "mail": false, "email": "olu@example.test", "new_account": false}`
	if got != want {
		t.Fatalf("events:\n%s\nwant:\n%s", got, want)
	}

	// no role without its record: when the event cannot be written, the role goes again
	exec(t, db.Super, `ALTER TABLE audit_event ADD CONSTRAINT test_refuse CHECK (action NOT LIKE 'operator.%') NOT VALID`)
	if status, out, errOut := operator(t, "add", "new@example.test"); status != 1 || out != "" ||
		accountID(t, f, "new@example.test") != "" {
		t.Fatalf("a new account without a record: %d %q %q", status, out, errOut)
	}
	if status, _, errOut := operator(t, "add", "olu@example.test", "--existing"); status != 1 || len(f.RealmRoles[id]) != 0 {
		t.Fatalf("an existing one without a record: %d %q %v", status, errOut, f.RealmRoles[id])
	}
}

func TestOperatorSaysWhatToFix(t *testing.T) {
	f, _ := operatorSetup(t)
	f.RefuseRoles = true
	status, out, errOut := operator(t, "add", "olu@example.test")
	if status != 1 || out != "" || !strings.Contains(errOut, "403") ||
		!strings.Contains(errOut, "keycloak/update_realm.py --apply") {
		t.Errorf("role refused: %d %q %q", status, out, errOut)
	}
	if accountID(t, f, "olu@example.test") != "" {
		t.Error("an account whose password nobody saw is left behind")
	}
	for want, args := range map[string][]string{
		"not an email address": {"add", "olu"},
		"one email address":    {"add"},
		"add or remove":        {"promote", "olu@example.test"},
		"leave out":            {"add", "olu@example.test", "--existing", "--mail"},
	} {
		if status, _, errOut := operator(t, args...); status != 2 || !strings.Contains(errOut, want) {
			t.Errorf("%q: %d %q", args, status, errOut)
		}
	}
	t.Setenv("MATURA_KEYCLOAK_CLIENT_SECRET", "")
	if status, _, errOut := operator(t, "add", "olu@example.test"); status != 2 ||
		!strings.Contains(errOut, "MATURA_KEYCLOAK_CLIENT_SECRET") || !strings.Contains(errOut, "MATURA_KEYCLOAK_URL") {
		t.Errorf("no Keycloak: %d %q", status, errOut)
	}
}
