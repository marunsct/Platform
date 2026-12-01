// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/reconcile"
	"github.com/marunsct/Platform/internal/store"
)

// TestReconcileRepairsRefusedPasswords: after a restore the database can hold a password the server has since
// replaced. Reconcile names the role, and with --repair the provisioner gives it a new one, with rotation off.
func TestReconcileRepairsRefusedPasswords(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	sh1 := e.tenant("sh1-"+e.sfx, "")
	sh2 := e.tenant("sh2-"+e.sfx, "")
	da := e.tenant("da-"+e.sfx, "database")
	sleeping := e.tenant("zz-"+e.sfx, "schema")
	e.round(4)
	e.act(sleeping, "suspend")
	e.round(1)
	r := &reconcile.Reconciler{Store: e.st, Keys: e.keys}
	run := func(repair bool) reconcile.Report {
		t.Helper()
		rep, err := r.Run(ctx, reconcile.Options{Repair: repair})
		if err != nil {
			t.Fatal(err)
		}
		// this test compares no accounts and no clients, which the report says first
		if len(rep.Unchecked) == 0 || !strings.Contains(rep.Unchecked[0], "Keycloak is not configured") {
			t.Fatalf("unchecked: %v", rep.Unchecked)
		}
		rep.Unchecked = rep.Unchecked[1:]
		return rep
	}
	// shared mode's two roles once for both tenants, and the database tenant's one; the suspended tenant's is not tried
	if rep := run(false); !rep.Clean() || rep.Checked["logins"] != 3 {
		t.Fatalf("as provisioned: %+v", rep)
	}

	admin, err := pgx.Connect(ctx, os.Getenv("MATURA_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	before := map[string]store.Credentials{"shared owner": e.credentials(sh1, true), "database": e.credentials(da, false)}
	for _, c := range before {
		if _, err := admin.Exec(ctx, "ALTER ROLE "+pgx.Identifier{c.User}.Sanitize()+
			" PASSWORD 'changed-since-the-backup'"); err != nil {
			t.Fatal(err)
		}
		e.wrongPassword(c)
	}
	rep := run(false)
	if len(rep.Findings) != 2 || len(rep.Unchecked) != 0 {
		t.Fatalf("after the change: %+v", rep)
	}
	for _, f := range rep.Findings {
		if f.Kind != reconcile.PasswordRefused || f.Repair == "" || f.Repaired {
			t.Errorf("%+v", f)
		}
	}
	e.round(0) // nothing was asked for

	rep = run(true)
	if !rep.Clean() || len(rep.Findings) != 2 {
		t.Fatalf("repair: %+v", rep)
	}
	e.round(2)
	for _, c := range []store.Credentials{e.credentials(sh1, true), e.credentials(sh2, false), e.credentials(da, false)} {
		e.connect(c).Close(ctx)
	}
	if rep := run(false); !rep.Clean() || len(rep.Findings) != 0 {
		t.Fatalf("after the repair: %+v", rep)
	}

	// a server that does not answer is not a refusal
	if _, err := e.su.Exec(ctx, `UPDATE service_instance SET port = 1`); err != nil {
		t.Fatal(err)
	}
	if rep := run(true); len(rep.Findings) != 0 || len(rep.Unchecked) != 1 || rep.Clean() {
		t.Fatalf("an unreachable server: %+v", rep)
	}
}

func TestCheckLoginOnValkey(t *testing.T) {
	raw := os.Getenv(mainValkey)
	if raw == "" {
		t.Skip(mainValkey + " is not set")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	password, _ := u.User.Password()
	c := store.LoginCheck{Job: store.PasswordJob{Kind: "valkey"}, Host: u.Hostname(), Port: port, SSLMode: "disable",
		Role: u.User.Username()}
	if err := placement.CheckLogin(ctx, c, password); err != nil {
		t.Fatalf("the right password: %v", err)
	}
	if err := placement.CheckLogin(ctx, c, password+"x"); !errors.Is(err, placement.ErrPasswordRefused) {
		t.Fatalf("a wrong password: %v", err)
	}
	c.Port = 1
	if err := placement.CheckLogin(ctx, c, password); err == nil || errors.Is(err, placement.ErrPasswordRefused) ||
		!strings.Contains(err.Error(), "connect") {
		t.Fatalf("no server: %v", err)
	}
}
