// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
)

const samlFile = `<?xml version="1.0"?><md:EntityDescriptor entityID="https://idp.acme.test"/>`

// samlOrg is an organisation with a verified domain, its owner and the path of its connection. Keycloak reads
// samlFile, and the metadata at https://idp.acme.test/metadata, as settings.
func samlOrg(t *testing.T, settings map[string]string) (client, *keycloaktest.Server, string) {
	t.Helper()
	srv, fake, dns := setupIdentity(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	verifyDomain(t, alice, dns, tid, "acme.test")
	fake.Lock()
	fake.FileImports[samlFile] = maps.Clone(settings)
	fake.Imports["https://idp.acme.test/metadata"] = maps.Clone(settings)
	fake.Unlock()
	return alice, fake, "/v1/tenants/" + tid + "/sso"
}

func samlSettings(t *testing.T, expires time.Time) map[string]string {
	return map[string]string{"idpEntityId": "https://idp.acme.test",
		"singleSignOnServiceUrl": "https://idp.acme.test/sso", "signingCertificate": signingCertificate(t, expires)}
}

// idpConfig is a copy of the settings of the identity provider t-acme at Keycloak.
func idpConfig(t *testing.T, fake *keycloaktest.Server) map[string]any {
	t.Helper()
	fake.Lock()
	defer fake.Unlock()
	cfg, ok := fake.IdPs["t-acme"]["config"].(map[string]any)
	if !ok {
		t.Fatalf("no identity provider t-acme: %v", fake.IdPs)
	}
	return maps.Clone(cfg)
}

func TestCreateSSOWithMetadataFile(t *testing.T) {
	expires := time.Now().Add(300 * 24 * time.Hour).UTC().Truncate(time.Second)
	alice, fake, base := samlOrg(t, samlSettings(t, expires))
	got := alice.must(http.StatusCreated, "POST", base, map[string]any{"protocol": "saml", "metadata_xml": samlFile})

	fake.Lock()
	files := fake.ImportedFiles
	fake.Unlock()
	if len(files) != 1 || files[0].ProviderID != "saml" || files[0].Content != samlFile {
		t.Fatalf("files Keycloak got: %+v", files)
	}
	cfg := got["config"].(map[string]any)
	sum := sha256.Sum256([]byte(samlFile))
	if cfg["metadata_source"] != "file" || cfg["metadata_sha256"] != hex.EncodeToString(sum[:]) ||
		cfg["idp_entity_id"] != "https://idp.acme.test" || cfg["email_attribute"] != "email" {
		t.Fatalf("stored config: %v", cfg)
	}
	if _, ok := cfg["metadata_url"]; ok {
		t.Fatalf("an address is stored: %v", cfg)
	}
	at, err := time.Parse(time.RFC3339, cfg["metadata_uploaded_at"].(string))
	if err != nil || time.Since(at) > time.Minute || !strings.HasSuffix(cfg["metadata_uploaded_at"].(string), "Z") {
		t.Fatalf("uploaded at %v: %v", cfg["metadata_uploaded_at"], err)
	}
	if !sameTime(got["certificate_expires_at"], expires) {
		t.Fatalf("certificate expiry: %v, want %s", got["certificate_expires_at"], expires)
	}
	if c := idpConfig(t, fake); c["singleSignOnServiceUrl"] != "https://idp.acme.test/sso" || c["validateSignature"] != "true" {
		t.Fatalf("identity provider: %v", c)
	}
}

func TestMetadataFileRefusals(t *testing.T) {
	alice, fake, base := samlOrg(t, samlSettings(t, time.Now().Add(time.Hour)))
	for name, tc := range map[string]struct {
		body map[string]any
		want string
	}{
		"both": {map[string]any{"metadata_xml": samlFile, "metadata_url": "https://idp.acme.test/metadata"},
			"send metadata_url or metadata_xml, not both"},
		"neither":   {map[string]any{}, "metadata_url or metadata_xml is required for SAML"},
		"too large": {map[string]any{"metadata_xml": samlFile + strings.Repeat(" ", 256<<10)}, "metadata_xml is larger than 256 kB"},
		"NUL":       {map[string]any{"metadata_xml": samlFile + "\x00"}, "metadata_xml is not UTF-8 text"},
		"not UTF-8": {map[string]any{"metadata_xml": samlFile + "\uFFFD"}, "metadata_xml is not UTF-8 text"},
		"document type": {map[string]any{"metadata_xml": `<!DocType x SYSTEM "https://x.test/">` + samlFile},
			"metadata_xml must not contain a document type declaration"},
		"entity": {map[string]any{"metadata_xml": `<!ENTITY a "b">` + samlFile},
			"metadata_xml must not contain a document type declaration"},
		"other XML": {map[string]any{"metadata_xml": "<html/>"},
			"metadata_xml is not SAML metadata: it has no EntityDescriptor"},
	} {
		tc.body["protocol"] = "saml"
		if got := alice.must(http.StatusUnprocessableEntity, "POST", base, tc.body); got["detail"] != tc.want {
			t.Errorf("%s: %v", name, got["detail"])
		}
	}
	fake.Lock()
	if len(fake.ImportedFiles) != 0 || len(fake.IdPs) != 0 {
		t.Errorf("Keycloak was asked: %v, %v", fake.ImportedFiles, fake.IdPs)
	}
	// Keycloak reads these, and finds nothing it can use
	const empty = "<EntityDescriptor/>"
	fake.FileImports[empty] = map[string]string{}
	fake.Unlock()
	for _, file := range []string{"<EntityDescriptor", empty} {
		got := alice.must(http.StatusUnprocessableEntity, "POST", base, map[string]any{"protocol": "saml", "metadata_xml": file})
		if got["detail"] != "Keycloak could not read the identity provider's discovery document or metadata" {
			t.Errorf("%s: %v", file, got["detail"])
		}
	}
	alice.must(http.StatusNotFound, "GET", base, nil)
}

// TestMetadataEndpointsAreChecked: an address in the metadata that Keycloak may call itself must be one an
// organisation may name, whether the metadata came from a file or an address.
func TestMetadataEndpointsAreChecked(t *testing.T) {
	alice, fake, base := samlOrg(t, nil)
	for _, key := range []string{"artifactResolutionServiceUrl", "singleLogoutServiceUrl"} {
		settings := samlSettings(t, time.Now().Add(time.Hour))
		settings[key] = "http://10.0.0.5/"
		fake.Lock()
		fake.FileImports[samlFile], fake.Imports["https://idp.acme.test/metadata"] = settings, settings
		fake.Unlock()
		for field, value := range map[string]string{"metadata_xml": samlFile, "metadata_url": "https://idp.acme.test/metadata"} {
			if code, got := alice.do("POST", base, map[string]any{"protocol": "saml", field: value}); code != http.StatusUnprocessableEntity {
				t.Errorf("%s from %s: %d %v", key, field, code, got)
			}
		}
	}
	fake.Lock()
	defer fake.Unlock()
	if len(fake.IdPs) != 0 {
		t.Fatalf("identity providers made: %v", fake.IdPs)
	}
}

func TestRefreshRefusedForUploadedMetadata(t *testing.T) {
	alice, fake, base := samlOrg(t, samlSettings(t, time.Now().Add(time.Hour)))
	alice.must(http.StatusCreated, "POST", base, map[string]any{"protocol": "saml", "metadata_xml": samlFile})
	got := alice.must(http.StatusConflict, "POST", base+":refresh", nil)
	if got["type"] != "urn:matura:problem:metadata-uploaded" || !strings.Contains(got["detail"].(string), "upload the new file") {
		t.Fatalf("refresh: %v", got)
	}
	fake.Lock()
	defer fake.Unlock()
	if fake.IdPWrites != 1 {
		t.Fatalf("%d writes at Keycloak", fake.IdPWrites)
	}
}

// TestReplaceKeepsUploadedMetadata: a PUT without metadata changes the rest of a connection made from a file.
func TestReplaceKeepsUploadedMetadata(t *testing.T) {
	expires := time.Now().Add(300 * 24 * time.Hour).UTC().Truncate(time.Second)
	alice, fake, base := samlOrg(t, samlSettings(t, expires))
	created := alice.must(http.StatusCreated, "POST", base, map[string]any{"protocol": "saml", "metadata_xml": samlFile})
	before := idpConfig(t, fake)

	got := alice.must(http.StatusOK, "PUT", base, map[string]any{"protocol": "saml", "display_name": "Acme people",
		"email_attribute": "mail", "default_tenant_role": "billing"})
	was, cfg := created["config"].(map[string]any), got["config"].(map[string]any)
	if got["display_name"] != "Acme people" || got["default_tenant_role"] != "billing" || cfg["email_attribute"] != "mail" ||
		!sameTime(got["certificate_expires_at"], expires) {
		t.Fatalf("connection: %v", got)
	}
	for _, k := range []string{"metadata_source", "metadata_sha256", "metadata_uploaded_at", "idp_entity_id"} {
		if cfg[k] == nil || cfg[k] != was[k] {
			t.Errorf("%s: %v, was %v", k, cfg[k], was[k])
		}
	}
	if after := idpConfig(t, fake); !maps.Equal(before, after) {
		t.Fatalf("settings at Keycloak: %v, were %v", after, before)
	}
	fake.Lock()
	name, mappers, imports := fake.IdPs["t-acme"]["displayName"], fake.Mappers["t-acme"], len(fake.ImportedFiles)
	fake.Unlock()
	if name != "Acme people" || len(mappers) != 3 || mappers[0]["config"].(map[string]any)["attribute.name"] != "mail" || imports != 1 {
		t.Fatalf("at Keycloak: %v, %v, %d imports", name, mappers, imports)
	}

	// Keycloak lost the identity provider: only a file brings it back
	fake.Lock()
	delete(fake.IdPs, "t-acme")
	fake.Unlock()
	lost := alice.must(http.StatusUnprocessableEntity, "PUT", base, map[string]any{"protocol": "saml"})
	if !strings.Contains(lost["detail"].(string), "upload the metadata file again") {
		t.Fatalf("lost: %v", lost)
	}
	alice.must(http.StatusOK, "PUT", base, map[string]any{"protocol": "saml", "metadata_xml": samlFile})
}

func TestReplaceFromFileToAddressAndBack(t *testing.T) {
	alice, _, base := samlOrg(t, samlSettings(t, time.Now().Add(time.Hour)))
	alice.must(http.StatusCreated, "POST", base, map[string]any{"protocol": "saml", "metadata_xml": samlFile})
	cfg := alice.must(http.StatusOK, "PUT", base, map[string]any{"protocol": "saml",
		"metadata_url": "https://idp.acme.test/metadata"})["config"].(map[string]any)
	if cfg["metadata_url"] != "https://idp.acme.test/metadata" || cfg["metadata_source"] != nil || cfg["metadata_sha256"] != nil ||
		cfg["metadata_uploaded_at"] != nil {
		t.Fatalf("from an address: %v", cfg)
	}
	alice.must(http.StatusOK, "POST", base+":refresh", nil)
	alice.must(http.StatusUnprocessableEntity, "PUT", base, map[string]any{"protocol": "saml"}) // as before: an address is sent again
	cfg = alice.must(http.StatusOK, "PUT", base, map[string]any{"protocol": "saml", "metadata_xml": samlFile})["config"].(map[string]any)
	if cfg["metadata_source"] != "file" || cfg["metadata_url"] != nil {
		t.Fatalf("from a file again: %v", cfg)
	}
}

// TestSSOChangesOneAtATime: a change that keeps Keycloak's settings must not put old ones back over a file
// uploaded meanwhile, so while one change runs another is told to try again.
func TestSSOChangesOneAtATime(t *testing.T) {
	alice, fake, base := samlOrg(t, samlSettings(t, time.Now().Add(time.Hour)))
	alice.must(http.StatusCreated, "POST", base, map[string]any{"protocol": "saml", "metadata_xml": samlFile})
	code := 0
	keycloak := fake.Config.Handler
	fake.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/instances/t-acme") {
			code, _ = alice.do("PUT", base, map[string]any{"protocol": "saml", "metadata_xml": samlFile})
		}
		keycloak.ServeHTTP(w, r)
	})
	alice.must(http.StatusOK, "PUT", base, map[string]any{"protocol": "saml", "display_name": "Acme people"})
	if code != http.StatusConflict {
		t.Fatalf("an upload during another change: %d", code)
	}
}
