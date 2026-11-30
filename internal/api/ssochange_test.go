// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/lifecycle"
)

// ifMatch sends a request with If-Match and returns its status and body.
func ifMatch(c client, method, path, version string, body any) (int, map[string]any) {
	c.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, c.srv.URL+path, bytes.NewReader(b))
	req.Header.Set("X-Matura-Dev-User", c.user.String())
	req.Header.Set("X-Matura-Dev-Email", c.user.String()[24:]+"@example.test")
	req.Header.Set("If-Match", `"`+version+`"`)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// signingCertificate is a self-signed certificate valid until notAfter, base64 DER as SAML metadata carries it.
func signingCertificate(t *testing.T, notAfter time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "idp"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(der)
}

// TestChangeSSOConnection (B5): owners change the identity provider's settings in place, so sso_only and the
// account links stay and an omitted client secret is the stored one; owners and admins read the metadata again;
// admins change nothing else; a stale If-Match or another protocol is refused before Keycloak is touched; a SAML
// connection shows when its signing certificate expires.
func TestChangeSSOConnection(t *testing.T) {
	srv, fake, dns := setupIdentity(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	verifyDomain(t, alice, dns, tid, "acme.test")
	fake.Lock()
	fake.Imports["https://login.acme.test/.well-known/openid-configuration"] = map[string]string{
		"issuer": "https://login.acme.test/", "tokenUrl": "https://login.acme.test/token", "jwksUrl": "https://login.acme.test/jwks"}
	fake.Imports["https://login2.acme.test/.well-known/openid-configuration"] = map[string]string{
		"issuer": "https://login2.acme.test/", "tokenUrl": "https://login2.acme.test/token", "jwksUrl": "https://login2.acme.test/jwks"}
	fake.Unlock()
	base := "/v1/tenants/" + tid + "/sso"
	alice.must(http.StatusNotFound, "PUT", base, map[string]any{"protocol": "oidc"}) // nothing to change yet
	alice.must(http.StatusCreated, "POST", base, map[string]any{"protocol": "oidc", "discovery_url": "https://login.acme.test/",
		"client_id": "matura", "client_secret": "s3cret-value", "default_tenant_role": "admin"})
	c := alice.must(http.StatusOK, "PATCH", base, map[string]any{"sso_only": true})
	if c["jit_provisioning"] != "on" || c["certificate_expires_at"] != nil {
		t.Fatalf("connection: %v", c)
	}
	adminID := fake.AddAccount("ada@acme.test", "Ada", "Admin")
	ada := client{t: t, srv: srv, user: uuidOf(t, adminID)}
	ada.must(http.StatusOK, "GET", "/v1/me", nil)
	alice.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members",
		map[string]any{"user_id": adminID, "tenant_role": "admin"})
	writes := func() int {
		fake.Lock()
		defer fake.Unlock()
		return fake.IdPWrites
	}
	before := writes()

	put := map[string]any{"protocol": "oidc", "discovery_url": "https://login2.acme.test/", "client_id": "matura2"}
	ada.must(http.StatusForbidden, "PUT", base, put)
	version := jsonNumber(c["version"])
	if code, _ := ifMatch(alice, "PUT", base, "1", put); code != http.StatusPreconditionFailed {
		t.Fatalf("stale If-Match: %d", code)
	}
	alice.must(http.StatusUnprocessableEntity, "PUT", base, map[string]any{"protocol": "saml",
		"metadata_url": "https://idp.acme.test/metadata"})
	if writes() != before {
		t.Fatal("a refused change reached Keycloak")
	}
	code, got := ifMatch(alice, "PUT", base, version, put)
	if code != http.StatusOK || got["sso_only"] != true || got["default_tenant_role"] != "admin" ||
		got["config"].(map[string]any)["client_id"] != "matura2" || got["has_client_secret"] != true ||
		jsonNumber(got["version"]) == version {
		t.Fatalf("put: %d %v", code, got)
	}
	fake.Lock()
	cfg := fake.IdPs["t-acme"]["config"].(map[string]any)
	if cfg["clientSecret"] != "s3cret-value" || cfg["clientId"] != "matura2" || cfg["tokenUrl"] != "https://login2.acme.test/token" ||
		len(fake.Mappers["t-acme"]) != 3 {
		t.Fatalf("keycloak after the change: %v, %d mappers", cfg, len(fake.Mappers["t-acme"]))
	}
	fake.Unlock()
	// a new secret replaces the stored one
	alice.must(http.StatusOK, "PUT", base, map[string]any{"protocol": "oidc", "discovery_url": "https://login2.acme.test/",
		"client_id": "matura2", "client_secret": "rotated"})
	fake.Lock()
	fake.IdPs["t-acme"]["config"].(map[string]any)["clientSecret"] = "changed in Keycloak"
	fake.Imports["https://login2.acme.test/.well-known/openid-configuration"]["tokenUrl"] = "https://login2.acme.test/token2"
	fake.Unlock()

	// admins read the metadata again: everything as stored, the secret the stored one
	r := ada.must(http.StatusOK, "POST", base+":refresh", nil)
	if r["sso_only"] != true || r["config"].(map[string]any)["client_id"] != "matura2" {
		t.Fatalf("refresh: %v", r)
	}
	fake.Lock()
	cfg = fake.IdPs["t-acme"]["config"].(map[string]any)
	if cfg["clientSecret"] != "rotated" || cfg["tokenUrl"] != "https://login2.acme.test/token2" {
		t.Fatalf("keycloak after the refresh: %v", cfg)
	}
	fake.Unlock()
	if alice.must(http.StatusOK, "GET", base, nil)["sso_only"] != true {
		t.Fatal("sso_only did not stay")
	}
	stranger := client{t: t, srv: srv, user: ids.New()}
	stranger.must(http.StatusNotFound, "POST", base+":refresh", nil)

	// SAML: the certificate's expiry, read at every import
	gina := client{t: t, srv: srv, user: ids.New()}
	gid := gina.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	verifyDomain(t, gina, dns, gid, "globex.test")
	soon, later := time.Now().Add(20*24*time.Hour).UTC().Truncate(time.Second), time.Now().Add(400*24*time.Hour).UTC().Truncate(time.Second)
	fake.Lock()
	fake.Imports["https://idp.globex.test/metadata"] = map[string]string{"idpEntityId": "https://idp.globex.test",
		"singleSignOnServiceUrl": "https://idp.globex.test/sso", "signingCertificate": signingCertificate(t, soon)}
	fake.Unlock()
	s := gina.must(http.StatusCreated, "POST", "/v1/tenants/"+gid+"/sso", map[string]any{"protocol": "saml",
		"metadata_url": "https://idp.globex.test/metadata", "email_attribute": "mail"})
	if !sameTime(s["certificate_expires_at"], soon) {
		t.Fatalf("certificate expiry: %v, want %s", s["certificate_expires_at"], soon)
	}
	// the IdP publishes the next certificate beside the old one: the later one counts
	fake.Lock()
	fake.Imports["https://idp.globex.test/metadata"]["signingCertificate"] = signingCertificate(t, soon) + "," +
		signingCertificate(t, later)
	fake.Unlock()
	s = gina.must(http.StatusOK, "POST", "/v1/tenants/"+gid+"/sso:refresh", nil)
	if !sameTime(s["certificate_expires_at"], later) || s["config"].(map[string]any)["email_attribute"] != "mail" {
		t.Fatalf("after the rollover: %v", s)
	}
	// a PUT without the attribute names keeps them
	s = gina.must(http.StatusOK, "PUT", "/v1/tenants/"+gid+"/sso", map[string]any{"protocol": "saml",
		"metadata_url": "https://idp.globex.test/metadata"})
	if s["config"].(map[string]any)["email_attribute"] != "mail" {
		t.Fatalf("attribute after a put: %v", s)
	}
}

func sameTime(v any, want time.Time) bool {
	s, _ := v.(string)
	got, err := time.Parse(time.RFC3339, s)
	return err == nil && got.Equal(want)
}

func jsonNumber(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestJoiningAtSignInCanBeTurnedOff (B4): with jit_provisioning off, signing in through the identity provider makes
// nobody a member, already before Keycloak makes an account; active members still get in. Only owners change it.
func TestJoiningAtSignInCanBeTurnedOff(t *testing.T) {
	srv, fake, dns := setupIdentity(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	verifyDomain(t, alice, dns, tid, "acme.test")
	fake.Lock()
	fake.Imports["https://login.acme.test/.well-known/openid-configuration"] = map[string]string{
		"issuer": "https://login.acme.test/", "tokenUrl": "https://login.acme.test/token"}
	fake.Unlock()
	base := "/v1/tenants/" + tid + "/sso"
	alice.must(http.StatusCreated, "POST", base, map[string]any{"protocol": "oidc", "discovery_url": "https://login.acme.test/",
		"client_id": "matura", "client_secret": "s"})
	signIn := func(id uuid.UUID, email string) (int, map[string]any) {
		body := map[string]any{"alias": "t-acme", "email": email}
		if id != uuid.Nil {
			body["user_id"] = id
		}
		return internalCall(t, srv.URL, "/internal/v1/sso-login", body)
	}
	member := uuid.New()
	if code, out := signIn(member, "member@acme.test"); code != http.StatusOK || out["joined"] != true {
		t.Fatalf("joins while on: %d %v", code, out)
	}

	adminID := fake.AddAccount("ada@acme.test", "Ada", "Admin")
	ada := client{t: t, srv: srv, user: uuidOf(t, adminID)}
	ada.must(http.StatusOK, "GET", "/v1/me", nil)
	alice.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members",
		map[string]any{"user_id": adminID, "tenant_role": "admin"})
	ada.must(http.StatusForbidden, "PATCH", base, map[string]any{"jit_provisioning": "off"})
	alice.must(http.StatusUnprocessableEntity, "PATCH", base, map[string]any{"jit_provisioning": "maybe"})
	alice.must(http.StatusUnprocessableEntity, "PATCH", base, map[string]any{})
	c := alice.must(http.StatusOK, "PATCH", base, map[string]any{"jit_provisioning": "off"})
	if c["jit_provisioning"] != "off" || c["sso_only"] != false {
		t.Fatalf("patch: %v", c)
	}

	refused := func(id uuid.UUID, email string) {
		t.Helper()
		code, out := signIn(id, email)
		if code != http.StatusForbidden || out["error_description"] != "not_provisioned" {
			t.Fatalf("%s: %d %v", email, code, out)
		}
	}
	refused(uuid.Nil, "new@acme.test") // the first-login check, before an account exists
	refused(uuid.New(), "new@acme.test")
	if code, out := signIn(uuid.Nil, "member@acme.test"); code != http.StatusOK {
		t.Fatalf("an active member's first-login check: %d %v", code, out)
	}
	if code, out := signIn(member, "member@acme.test"); code != http.StatusOK || out["joined"] != false {
		t.Fatalf("an active member: %d %v", code, out)
	}
	alice.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid+"/members/"+member.String(), nil)
	refused(member, "member@acme.test")
	if got := memberStatus(t, alice, tid, member.String()); got == "active" {
		t.Fatal("a removed member joined again")
	}
	alice.must(http.StatusOK, "PATCH", base, map[string]any{"jit_provisioning": "on"})
	if code, out := signIn(member, "member@acme.test"); code != http.StatusOK || out["joined"] != true {
		t.Fatalf("joins again once on: %d %v", code, out)
	}
}

// TestOperatorConfirmsDataDeleted (C15): an operator vouches for an app that never confirms a deleted tenant's data
// is gone, only while the tenant is being deleted, and the tenant's deletion then finishes. Others may not.
func TestOperatorConfirmsDataDeleted(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	alice.must(http.StatusOK, "GET", "/v1/me", nil)
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/gone", map[string]any{"slug": "gone", "name": "Gone",
		"auth":  map[string]any{"redirect_uris": []string{"http://localhost:9000/cb"}, "public_client": true},
		"roles": []map[string]any{{"name": "user", "permissions": []string{"thing.read"}}}, "default_role": "user",
		"tenancy": map[string]any{"modes": []string{"shared"}, "managers": []string{"app"}}})
	tid := op.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme",
		"owner_id": alice.user})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/gone", nil)
	path := "/admin/v1/tenants/" + tid + "/apps/gone/bindings/main:data-deleted"

	alice.must(http.StatusForbidden, "POST", path, nil)
	op.must(http.StatusConflict, "POST", path, nil) // the tenant is active
	op.must(http.StatusNotFound, "POST", "/admin/v1/tenants/"+tid+"/apps/gone/bindings/main:gone", nil)

	op.must(http.StatusAccepted, "DELETE", "/v1/tenants/"+tid+"?grace_days=0", nil)
	ctx := context.Background()
	purger := &lifecycle.Purger{Store: st}
	if _, finished, err := purger.Round(ctx); err != nil || finished != 0 {
		t.Fatalf("round: %d %v", finished, err)
	}
	op.must(http.StatusNotFound, "POST", "/admin/v1/tenants/"+tid+"/apps/nosuch/bindings/main:data-deleted", nil)
	b := op.must(http.StatusOK, "POST", path, nil)
	if b["state"] != "deleted" {
		t.Fatalf("binding: %v", b)
	}
	op.must(http.StatusOK, "POST", path, nil) // again: nothing more to do
	if _, finished, err := purger.Round(ctx); err != nil || finished != 1 {
		t.Fatalf("round after the confirmation: %d %v", finished, err)
	}
	var inTenant, inInstallation int
	asOperator(t, pool, `SELECT count(*) FILTER (WHERE tenant_id = $1 AND action = 'binding.data_deleted_confirmed'),
		count(*) FILTER (WHERE tenant_id IS NULL AND action = 'operator.binding.data_deleted_confirmed')
		FROM audit_event`, []any{tid}, &inTenant, &inInstallation)
	if inTenant != 1 || inInstallation != 1 {
		t.Fatalf("audited %d times in the tenant's log and %d in the installation's", inTenant, inInstallation)
	}
	op.must(http.StatusConflict, "POST", path, nil) // the tenant is deleted
}
