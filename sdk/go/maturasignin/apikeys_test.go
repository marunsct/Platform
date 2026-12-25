// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	matura "github.com/marunsct/Platform/sdk/go"
)

// TestAPIKeys: a route with WithBearer takes an API key when the kit can verify one, and never where a second factor is
// needed; a handler does not get the key.
func TestAPIKeys(t *testing.T) {
	key := "mk_" + strings.Repeat("a", 43)
	status := 200
	maturad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		if raw, _ := io.ReadAll(r.Body); !strings.Contains(string(raw), key) {
			fmt.Fprint(w, `{"active":false}`)
			return
		}
		fmt.Fprint(w, `{"active":true,"ttl":60,"principal":{"sub":"u1","kind":"human","email":"ada@example.test","tid":"t1",
			"tenant":"acme","perms":["note.read"],"api_key":{"id":"k1","name":"ci","expires_at":"2027-03-01T10:00:00Z"}}}`)
	}))
	defer maturad.Close()
	verifier := func() *matura.APIKeys { return matura.NewAPIKeys(matura.NewClient(maturad.URL, "notes", "s"), "notes") }
	b := newApp(t, func(o *Options) { o.APIKeys = verifier() }).browser()
	auth := []string{"Authorization", "Bearer " + key}
	b.do("GET", "/api/notes", nil, auth...).wantBody(t, inAcme)
	b.do("POST", "/api/notes", nil, auth...).wantBody(t, inAcme) // no cookie, so no cross-site rule
	b.do("GET", "/api/secret", nil, auth...).want(t, 403, "key_not_allowed")
	b.do("GET", "/notes", nil, auth...).want(t, 401, "signed_out")
	b.do("GET", "/api/notes", nil, "Authorization", "Bearer mk_"+strings.Repeat("b", 43)).want(t, 401, "invalid_token")
	newApp(t, nil).browser().do("GET", "/api/notes", nil, auth...).want(t, 401, "invalid_token") // no verifier
	status = 503
	got := newApp(t, func(o *Options) { o.APIKeys = verifier() }).browser().do("GET", "/api/notes", nil, auth...)
	got.want(t, 503, "unavailable")
	if got.Header.Get("Retry-After") != "5" {
		t.Errorf("%s", got)
	}
	status = 200

	kit, err := New(Options{Issuer: "https://id.example.com/realms/matura", ClientID: "notes", AppURL: "https://notes.example.com",
		SessionSecrets: [][]byte{testSecret}, MaturaURL: maturad.URL, APIKeys: verifier()})
	if err != nil {
		t.Fatal(err)
	}
	var s *Session
	h := kit.Require(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { s = SessionFrom(r.Context()) }), WithBearer())
	r := httptest.NewRequest("GET", "/api", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	h.ServeHTTP(httptest.NewRecorder(), r)
	if s == nil || s.AccessToken != "" || s.ExpiresAt.Year() != 2027 || s.Principal.APIKey.Name != "ci" {
		t.Fatalf("session: %v", s)
	}
	if _, err := s.Organisations(t.Context()); !errors.Is(err, ErrKeyNotAllowed) {
		t.Errorf("organisations: %v", err)
	}
}

func TestAPIKeysFromTheEnvironment(t *testing.T) {
	for name, value := range map[string]string{"MATURA_ISSUER": "https://id.example.com/realms/matura", "MATURA_CLIENT_ID": "web",
		"MATURA_APP_URL": "https://notes.example.com", "MATURA_URL": "https://matura.example.com", "MATURA_APP_SECRET": "",
		"MATURA_APP": "", "MATURA_SESSION_SECRET": base64.StdEncoding.EncodeToString(testSecret)} {
		t.Setenv(name, value)
	}
	if o, err := OptionsFromEnv(); err != nil || o.APIKeys != nil {
		t.Errorf("without the app's secret: %v %v", o.APIKeys, err)
	}
	t.Setenv("MATURA_APP_SECRET", "mts_x")
	if o, _ := OptionsFromEnv(); o.APIKeys == nil || o.APIKeys.App != "web" || o.APIKeys.Client.ClientSecret != "mts_x" {
		t.Errorf("with it: %+v", o.APIKeys)
	}
	t.Setenv("MATURA_APP", "notes")
	if o, _ := OptionsFromEnv(); o.APIKeys.App != "notes" {
		t.Errorf("with the slug: %s", o.APIKeys.App)
	}
}
