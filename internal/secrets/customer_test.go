// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marunsct/Platform/internal/outbound"
)

// TestCustomerKeyHosts: the cloud providers are reached at their own hosts only, without redirects; a tenant's
// transit address is subject to the outbound policy and its redirects are not followed.
func TestCustomerKeyHosts(t *testing.T) {
	c := &CustomerKeys{Providers: []string{"transit", "awskms", "gcpkms", "azurekv"}, AllowHTTP: true}
	ok := []struct {
		provider string
		cfg      map[string]string
	}{
		{"awskms", map[string]string{"key_id": "arn:aws:kms:eu-west-1:1:key/a", "region": "eu-west-1"}},
		{"awskms", map[string]string{"key_id": "arn:aws-us-gov:kms:us-gov-west-1:1:key/a", "region": "us-gov-west-1"}},
		{"gcpkms", map[string]string{"key": "projects/example.com:p-1/locations/europe-west1/keyRings/r/cryptoKeys/k_1"}},
		{"azurekv", map[string]string{"key_url": "https://acme.vault.azure.net/keys/matura/0a1b"}},
		{"azurekv", map[string]string{"key_url": "https://Acme.managedhsm.azure.net/keys/matura"}},
	}
	for _, x := range ok {
		w, err := c.Wrapper(x.provider, x.cfg)
		if err != nil {
			t.Errorf("%s %v: %v", x.provider, x.cfg, err)
			continue
		}
		var hc *http.Client
		switch k := w.(type) {
		case *AWSKMS:
			hc = k.Client
		case *GCPKMS:
			hc = k.Client
		case *AzureKeyVault:
			hc = k.Client
		}
		if hc == nil || hc.CheckRedirect == nil {
			t.Errorf("%s follows redirects", x.provider)
		}
	}
	if w, err := c.Wrapper("awskms", map[string]string{"key_id": "arn:aws-cn:kms:x", "region": "cn-north-1"}); err != nil ||
		w.(*AWSKMS).endpoint() != "https://kms.cn-north-1.amazonaws.com.cn" {
		t.Errorf("China region: %v", err)
	}
	for _, u := range []string{"https://vault.azure.net/keys/k", "https://a.b.vault.azure.net/keys/k",
		"https://acme.vault.azure.net.evil.test/keys/k", "https://acme-vault.azure.net/keys/k",
		"https://acme.vault.azure.net/secrets/k", "https://acme.vault.azure.net/keys/../secrets",
		"https://acme.vault.azure.net/keys/k?x=1", "https://acme.vault.azure.net:8443/keys/k",
		"http://acme.vault.azure.net/keys/k"} {
		if _, err := c.Wrapper("azurekv", map[string]string{"key_url": u}); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
	if _, err := c.Wrapper("gcpkms", map[string]string{"key": "projects/../locations/l/keyRings/r/cryptoKeys/k"}); err == nil {
		t.Error("a path out of the key name was accepted")
	}

	followed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed = true
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	loopback, err := outbound.Parse("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	c.Outbound = loopback
	w, err := c.Wrapper("transit", map[string]string{"addr": srv.URL, "token": "t"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Wrap(context.Background(), []byte("k"), nil); err == nil || followed {
		t.Fatalf("redirect followed %v: %v", followed, err)
	}
}
