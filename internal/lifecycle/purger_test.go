// SPDX-License-Identifier: Apache-2.0

package lifecycle_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/lifecycle"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

var ctx = context.Background()

// env is a migrated database as maturad's role (st) and as the superuser (su), for states the API does not make.
type env struct {
	t  *testing.T
	st *store.Store
	su *pgxpool.Pool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	urls := testdb.NewURLs(t, true)
	db, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	su, err := pgxpool.New(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(su.Close)
	return &env{t: t, st: store.New(db), su: su}
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, sql, args...); err != nil {
		e.t.Fatalf("%v\n%s", err, sql)
	}
}

func (e *env) count(sql string, args ...any) (n int) {
	e.t.Helper()
	if err := e.su.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("%v\n%s", err, sql)
	}
	return n
}

// tenant creates an active tenant whose owner has the given address.
func (e *env) tenant(slug, ownerEmail string) uuid.UUID {
	e.t.Helper()
	u, err := e.st.UpsertUser(ctx, store.UserProfile{ID: ids.New(), Email: ownerEmail, EmailVerified: true,
		DisplayName: ownerEmail})
	if err != nil {
		e.t.Fatal(err)
	}
	tn, err := e.st.CreateTenant(ctx, store.Scope{UserID: u.ID}, store.NewTenant{Slug: slug, Name: slug}, u.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return tn.ID
}

// flakyIdP fails to remove an identity provider the first time it is asked.
type flakyIdP struct {
	mu      sync.Mutex
	asked   map[string]int
	removed []string
}

func (f *flakyIdP) DeleteIdentityProvider(_ context.Context, alias string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked[alias]++
	if f.asked[alias] == 1 {
		return errors.New("keycloak is not answering")
	}
	f.removed = append(f.removed, alias)
	return nil
}

// TestRoundGoesOnPastFailures (C8, C4): a tenant whose purge fails every time and an identity provider Keycloak does
// not remove the first time are reported, and the rest of the round still runs: the next tenant is purged and old
// email is pruned. The identity provider is removed, with its connection, at the next round.
func TestRoundGoesOnPastFailures(t *testing.T) {
	e := newEnv(t)
	bad, good := e.tenant("bad", "o1@acme.test"), e.tenant("good", "o2@acme.test")
	gone := e.tenant("gone", "o3@acme.test")
	for i, id := range []uuid.UUID{bad, good} { // bad sorts first
		e.exec(`UPDATE tenant SET status = 'pending_deletion', purge_after = now() - make_interval(mins => $2)
			WHERE id = $1`, id, 10-i)
	}
	e.exec(`UPDATE tenant SET status = 'deleted' WHERE id = $1`, gone)
	e.exec(`INSERT INTO tenant_sso (tenant_id, alias, protocol, display_name, version) VALUES ($1, 't-gone', 'saml', 'G', 1)`, gone)
	e.exec(`INSERT INTO email_outbox (tenant_id, to_address, subject, body_text, created_at)
		VALUES ($1, 'x@acme.test', 's', 'b', now() - interval '40 days')`, good)
	e.exec(`CREATE FUNCTION refuse_bad() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.slug = 'bad' THEN RAISE EXCEPTION 'a row the purger does not expect'; END IF; RETURN NEW; END $$`)
	e.exec(`CREATE TRIGGER refuse_bad BEFORE UPDATE ON tenant FOR EACH ROW EXECUTE FUNCTION refuse_bad()`)

	idps := &flakyIdP{asked: map[string]int{}}
	p := &lifecycle.Purger{Store: e.st, IdentityProviders: idps, Resolver: &fakeDNS{}}
	purged, _, err := p.Round(ctx)
	if purged != 1 || err == nil || !strings.Contains(err.Error(), bad.String()) ||
		!strings.Contains(err.Error(), "t-gone") {
		t.Fatalf("round: %d %v", purged, err)
	}
	if s := e.count(`SELECT count(*) FROM tenant WHERE id = $1 AND status IN ('deleting', 'deleted')`, good); s != 1 {
		t.Fatal("the tenant after the failing one was not purged")
	}
	if n := e.count(`SELECT count(*) FROM email_outbox`); n != 0 {
		t.Fatalf("%d old emails left: the round stopped early", n)
	}
	if n := e.count(`SELECT count(*) FROM tenant_sso WHERE tenant_id = $1`, gone); n != 1 {
		t.Fatal("the connection went although its identity provider is still in Keycloak")
	}
	if _, _, err := p.Round(ctx); err == nil || strings.Contains(err.Error(), "t-gone") {
		t.Fatalf("second round: %v", err)
	}
	if n := e.count(`SELECT count(*) FROM tenant_sso WHERE tenant_id = $1`, gone); n != 0 || len(idps.removed) != 1 {
		t.Fatalf("connection left %d, removed %v", n, idps.removed)
	}
}

// TestRoundWithoutKeycloak: without Keycloak there is no identity provider to remove, so a deleted tenant's
// connection goes at once.
func TestRoundWithoutKeycloak(t *testing.T) {
	e := newEnv(t)
	id := e.tenant("acme", "o@acme.test")
	e.exec(`UPDATE tenant SET status = 'deleting' WHERE id = $1`, id)
	e.exec(`INSERT INTO tenant_sso (tenant_id, alias, protocol, display_name, version) VALUES ($1, 't-acme', 'oidc', 'A', 1)`, id)
	if _, finished, err := (&lifecycle.Purger{Store: e.st, Resolver: &fakeDNS{}}).Round(ctx); err != nil || finished != 1 {
		t.Fatalf("round: %d %v", finished, err)
	}
	if n := e.count(`SELECT count(*) FROM tenant_sso`); n != 0 {
		t.Fatal("connection left")
	}
}

// fakeDNS answers TXT lookups from a map and counts them.
type fakeDNS struct {
	mu      sync.Mutex
	txt     map[string][]string
	lookups int
}

func (d *fakeDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lookups++
	if v, ok := d.txt[name]; ok {
		return v, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

// TestVerifiedDomainsAreCheckedAgain (B13): a verified domain last checked over 30 days ago is looked up again; a
// missing record is recorded and audited once, the domain stays verified, and the record coming back clears it.
func TestVerifiedDomainsAreCheckedAgain(t *testing.T) {
	e := newEnv(t)
	id := e.tenant("acme", "o@acme.test")
	e.exec(`INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, last_checked_at, version)
		VALUES ($1, 'acme.test', 'c1', now() - interval '40 days', now() - interval '31 days', 1),
			($1, 'fresh.test', 'c2', now() - interval '10 days', now() - interval '10 days', 1),
			($1, 'unverified.test', 'c3', NULL, now() - interval '40 days', 1)`, id)
	dns := &fakeDNS{txt: map[string][]string{}}
	p := &lifecycle.Purger{Store: e.st, Resolver: dns}
	round := func() {
		t.Helper()
		if _, _, err := p.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	round()
	if dns.lookups != 1 {
		t.Fatalf("%d lookups, want only acme.test", dns.lookups)
	}
	var verified bool
	var lastError *string
	state := func() {
		t.Helper()
		if err := e.su.QueryRow(ctx, `SELECT verified_at IS NOT NULL, last_error FROM tenant_domain
			WHERE domain = 'acme.test'`).Scan(&verified, &lastError); err != nil {
			t.Fatal(err)
		}
	}
	state()
	if !verified || lastError == nil || !strings.Contains(*lastError, "_matura-challenge.acme.test") {
		t.Fatalf("after a failed check: verified %v, error %v", verified, lastError)
	}
	round() // checked just now: not again
	if dns.lookups != 1 {
		t.Fatalf("%d lookups", dns.lookups)
	}
	audited := func(action string) int {
		return e.count(`SELECT count(*) FROM audit_event WHERE tenant_id = $1 AND action = $2`, id, action)
	}
	if audited("domain.check_failed") != 1 {
		t.Fatal("the failed check is not audited")
	}
	// failing again is not audited again; the record back is
	e.exec(`UPDATE tenant_domain SET last_checked_at = now() - interval '31 days' WHERE domain = 'acme.test'`)
	round()
	if audited("domain.check_failed") != 1 {
		t.Fatal("a second failure was audited again")
	}
	dns.txt["_matura-challenge.acme.test"] = []string{"matura-verification=c1"}
	e.exec(`UPDATE tenant_domain SET last_checked_at = now() - interval '31 days' WHERE domain = 'acme.test'`)
	round()
	state()
	if !verified || lastError != nil || audited("domain.check_passed") != 1 {
		t.Fatalf("after the record is back: verified %v, error %v", verified, lastError)
	}
}

// TestCertificateWarning (B5): the owners of a tenant whose SAML signing certificate expires within 30 days are
// mailed once; a later certificate from a new import lets them be told again.
func TestCertificateWarning(t *testing.T) {
	e := newEnv(t)
	acme := e.tenant("acme", "owner@acme.test")
	globex := e.tenant("globex", "owner@globex.test")
	e.exec(`INSERT INTO tenant_sso (tenant_id, alias, protocol, display_name, version, certificate_expires_at)
		VALUES ($1, 't-acme', 'saml', 'A', 1, now() + interval '10 days'),
			($2, 't-globex', 'saml', 'G', 1, now() + interval '200 days')`, acme, globex)
	p := &lifecycle.Purger{Store: e.st, Resolver: &fakeDNS{}}
	for range 2 {
		if _, _, err := p.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	mails := func() int {
		return e.count(`SELECT count(*) FROM email_outbox WHERE subject LIKE 'Single sign-on for % stops working on %'`)
	}
	if n := e.count(`SELECT count(*) FROM email_outbox WHERE to_address = 'owner@acme.test'
		AND body_text LIKE '%sso:refresh%'`); n != 1 || mails() != 1 {
		t.Fatalf("%d mails to acme's owner, %d in all", n, mails())
	}
	if n := e.count(`SELECT count(*) FROM audit_event WHERE tenant_id = $1 AND action = 'sso.certificate_expiring'`,
		acme); n != 1 {
		t.Fatalf("%d audit events", n)
	}
	// a new import with a certificate that also expires soon: told again
	in := time.Now().Add(20 * 24 * time.Hour)
	if _, err := e.st.UpdateSSO(ctx, store.Scope{Operator: true}, acme, store.SSOUpdate{DisplayName: "A",
		Config: map[string]string{}, CertificateExpiresAt: &in}, 0, "sso.refreshed"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if mails() != 2 {
		t.Fatalf("%d mails after a new certificate", mails())
	}
}

// TestCertificateWarningForUploadedMetadata: a connection made from a metadata file has nothing to read again, so its
// owners are told to upload the new file.
func TestCertificateWarningForUploadedMetadata(t *testing.T) {
	e := newEnv(t)
	acme := e.tenant("acme", "owner@acme.test")
	e.exec(`INSERT INTO tenant_sso (tenant_id, alias, protocol, display_name, version, certificate_expires_at, config)
		VALUES ($1, 't-acme', 'saml', 'A', 1, now() + interval '10 days', '{"metadata_source": "file"}')`, acme)
	if _, _, err := (&lifecycle.Purger{Store: e.st, Resolver: &fakeDNS{}}).Round(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM email_outbox WHERE to_address = 'owner@acme.test'
		AND body_text LIKE '%new metadata file%upload it in Matura under Single sign-on%'
		AND body_text NOT LIKE '%:refresh%'`); n != 1 {
		t.Fatalf("%d mails that say to upload the new file", n)
	}
}
