// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/marunsct/Platform/internal/outbound"
)

// CustomerKeys builds wrappers for tenants' own key-encryption keys (BYOK, technical specification §9.2). The
// installation turns providers on with MATURA_BYOK_PROVIDERS. Cloud KMS keys are reached with the installation's own
// cloud identity, which the tenant grants use of its key (a key policy or IAM binding); an OpenBao or Vault transit
// key with a token the tenant gives, kept sealed. Preview: off unless the installation enables a provider.
//
// Nothing a tenant sets may send that identity elsewhere: the cloud providers' hosts are fixed (no endpoint
// setting), a transit address is dialled under the outbound policy, and no redirect is followed.
type CustomerKeys struct {
	Providers []string // allowed: transit, awskms, gcpkms, azurekv
	AllowHTTP bool     // transit over http (development and tests only)
	// Cloud credentials, as for the installation's key (nil: the defaults of RingFromConfig).
	AWSCreds    func() (AWSCredentials, error)
	GCPTokens   TokenSource
	AzureTokens TokenSource
	// Outbound says where a tenant's transit address may point (zero: public addresses only).
	Outbound outbound.Policy
}

var (
	awsRegionRE = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)
	gcpKeyRE    = regexp.MustCompile(`^projects/[a-z0-9][a-z0-9.:-]*/locations/[a-z0-9-]+/keyRings/[A-Za-z0-9_-]+/cryptoKeys/[A-Za-z0-9_-]+$`)
	azureHostRE = regexp.MustCompile(`^[a-z0-9-]+\.(vault|managedhsm)\.azure\.net$`)
	azurePathRE = regexp.MustCompile(`^/keys/[A-Za-z0-9-]+(/[A-Za-z0-9]+)?/?$`)
)

// cloudClient reaches a cloud KMS at its fixed host, which may resolve to a private endpoint of the installation's
// network.
func cloudClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second, CheckRedirect: outbound.NoRedirect}
}

// Wrapper builds the wrapper for a tenant's key settings.
func (c *CustomerKeys) Wrapper(provider string, cfg map[string]string) (Wrapper, error) {
	if !slices.Contains(c.Providers, provider) {
		return nil, fmt.Errorf("provider %q is not enabled on this installation (MATURA_BYOK_PROVIDERS: %s)", provider,
			strings.Join(c.Providers, ", "))
	}
	if _, ok := cfg["endpoint"]; ok {
		return nil, errors.New("endpoint cannot be set: the cloud provider's own address is used")
	}
	need := func(k string) (string, error) {
		v := strings.TrimSpace(cfg[k])
		if v == "" {
			return "", fmt.Errorf("%s is required for %s", k, provider)
		}
		return v, nil
	}
	switch provider {
	case "transit":
		addr, err := need("addr")
		if err != nil {
			return nil, err
		}
		u, err := url.Parse(addr)
		if err != nil || u.Host == "" || (u.Scheme != "https" && !(c.AllowHTTP && u.Scheme == "http")) || u.User != nil ||
			strings.ContainsAny(addr, "?#") {
			return nil, errors.New("addr must be an https URL without credentials, query or fragment")
		}
		token, err := need("token")
		if err != nil {
			return nil, err
		}
		return &Transit{Addr: addr, Token: token, Mount: cfg["mount"], Key: cfg["key"], Namespace: cfg["namespace"],
			Client: c.Outbound.Client(10 * time.Second)}, nil
	case "awskms":
		key, err := need("key_id")
		if err != nil {
			return nil, err
		}
		region, err := need("region")
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(key, "arn:aws") {
			return nil, errors.New("key_id must be the key's ARN (the installation's account reaches it through its key policy)")
		}
		if !awsRegionRE.MatchString(region) {
			return nil, errors.New("region must be an AWS region such as eu-west-1")
		}
		endpoint := "" // https://kms.<region>.amazonaws.com
		if strings.HasPrefix(region, "cn-") {
			endpoint = "https://kms." + region + ".amazonaws.com.cn"
		}
		return &AWSKMS{KeyID: key, Region: region, Creds: c.AWSCreds, Endpoint: endpoint, Client: cloudClient()}, nil
	case "gcpkms":
		key, err := need("key")
		if err != nil {
			return nil, err
		}
		if !gcpKeyRE.MatchString(key) {
			return nil, errors.New("key must be projects/<p>/locations/<l>/keyRings/<r>/cryptoKeys/<k>")
		}
		ts := c.GCPTokens
		if ts == nil {
			ts = GoogleMetadataToken()
		}
		return &GCPKMS{Key: key, Tokens: ts, Client: cloudClient()}, nil
	case "azurekv":
		key, err := need("key_url")
		if err != nil {
			return nil, err
		}
		u, err := url.Parse(key)
		if err != nil || u.Scheme != "https" || u.User != nil || strings.ContainsAny(key, "?#%") ||
			!azureHostRE.MatchString(strings.ToLower(u.Host)) || !azurePathRE.MatchString(u.Path) {
			return nil, errors.New("key_url must be https://<name>.vault.azure.net/keys/<key>[/<version>] " +
				"(or .managedhsm.azure.net)")
		}
		ts := c.AzureTokens
		if ts == nil {
			ts = AzureMetadataToken()
		}
		return &AzureKeyVault{KeyURL: key, Tokens: ts, Client: cloudClient()}, nil
	}
	return nil, fmt.Errorf("unknown provider %q", provider)
}

// KeyRef is what is shown of a tenant's key settings (never the token).
func KeyRef(provider string, cfg map[string]string) string {
	switch provider {
	case "transit":
		return strings.TrimRight(cfg["addr"], "/") + "/" + orDefault(cfg["mount"], "transit") + "/" + orDefault(cfg["key"], "matura")
	case "awskms":
		return cfg["key_id"]
	case "gcpkms":
		return cfg["key"]
	case "azurekv":
		return cfg["key_url"]
	}
	return ""
}
