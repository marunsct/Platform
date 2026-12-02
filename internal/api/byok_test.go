// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestBYOKSendsNoCredentialsToTenantHosts (S1): a tenant cannot point a key provider at its own server, which would
// receive the installation's cloud token or signed request, nor at an address inside the installation's network.
func TestBYOKSendsNoCredentialsToTenantHosts(t *testing.T) {
	pool := testdb.New(t)
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	ring := secrets.NewRing(local)
	server := api.New(store.New(pool), api.DevAuthenticator{}, ring, slog.New(slog.NewTextHandler(io.Discard, nil)))
	server.EnableTenantKeys(ring, &secrets.CustomerKeys{Providers: []string{"transit", "awskms", "gcpkms", "azurekv"},
		AWSCreds: func() (secrets.AWSCredentials, error) {
			return secrets.AWSCredentials{AccessKeyID: "AKIA", SecretAccessKey: "installation-secret"}, nil
		},
		GCPTokens: secrets.StaticToken("installation-token"), AzureTokens: secrets.StaticToken("installation-token")})
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	port, accepted := countingListener(t)
	evil := "127.0.0.1:" + port

	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	arn := "arn:aws:kms:eu-west-1:111122223333:key/abc"
	gcp := "projects/p/locations/global/keyRings/r/cryptoKeys/k"
	for name, c := range map[string]struct {
		provider string
		config   map[string]any
	}{
		"aws endpoint":       {"awskms", map[string]any{"key_id": arn, "region": "eu-west-1", "endpoint": "http://" + evil}},
		"aws region as host": {"awskms", map[string]any{"key_id": arn, "region": evil + "/x?"}},
		"gcp endpoint":       {"gcpkms", map[string]any{"key": gcp, "endpoint": "http://" + evil}},
		"gcp key as query":   {"gcpkms", map[string]any{"key": gcp + "?x=1"}},
		"azure foreign host": {"azurekv", map[string]any{"key_url": "https://" + evil + "/keys/k/1"}},
		"azure look-alike":   {"azurekv", map[string]any{"key_url": "https://localhost:" + port + "/x.vault.azure.net/keys/k"}},
		"azure user info":    {"azurekv", map[string]any{"key_url": "https://x.vault.azure.net@" + evil + "/keys/k/1"}},
		"transit loopback":   {"transit", map[string]any{"addr": "https://" + evil, "token": "t"}},
		"transit by name":    {"transit", map[string]any{"addr": "https://localhost:" + port, "token": "t"}},
		"transit mapped":     {"transit", map[string]any{"addr": "https://[::ffff:127.0.0.1]:" + port, "token": "t"}},
	} {
		code, out := alice.do("PUT", "/v1/tenants/"+aid+"/keys/provider",
			map[string]any{"provider": c.provider, "config": c.config})
		if code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %v", name, code, out)
		}
		if n := accepted.Swap(0); n != 0 {
			t.Errorf("%s: the tenant's server was dialled %d times", name, n)
		}
	}
}
