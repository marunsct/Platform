// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// RingConfig picks the key-encryption key (technical specification §9.1).
type RingConfig struct {
	Provider string   // local (default), transit, awskms, gcpkms or azurekv
	LocalKEK string   // MATURA_KEK: the local KEK; with another provider, an earlier KEK that still opens old secrets
	Previous []string // MATURA_KEK_PREVIOUS: earlier local KEKs, comma-separated, kept to open old secrets
	Getenv   func(string) string
	Environ  []string // the variables searched for previous keys (nil: the process's)
}

// ProviderFromEnv reads MATURA_KEK_PROVIDER (default local).
func ProviderFromEnv() string {
	return strings.ToLower(strings.TrimSpace(orDefault(os.Getenv("MATURA_KEK_PROVIDER"), "local")))
}

// RingFromConfig builds the key ring: the provider's key is the primary. Earlier keys are kept so that what they
// sealed still opens (rotate them away with `POST /admin/v1/keys:rewrap`): local KEKs given here, and keys of a key
// service configured as MATURA_KEK_PREVIOUS_<n>_* (nothing new is sealed under them).
func RingFromConfig(c RingConfig) (*Ring, error) {
	env := c.Getenv
	if env == nil {
		env = os.Getenv
	}
	var locals []Wrapper
	for _, k := range append([]string{c.LocalKEK}, c.Previous...) {
		if k = strings.TrimSpace(k); k == "" {
			continue
		}
		l, err := NewLocal(k)
		if err != nil {
			return nil, err
		}
		locals = append(locals, l)
	}
	var primary Wrapper
	switch c.Provider {
	case "", "local":
		if strings.TrimSpace(c.LocalKEK) == "" {
			return nil, errors.New("MATURA_KEK is required with the local key provider")
		}
		primary, locals = locals[0], locals[1:]
	case "transit", "awskms", "gcpkms", "azurekv":
		w, err := serviceKey(c.Provider, "MATURA_KEK_PROVIDER="+c.Provider, keySettings{env: env, prefix: "MATURA_"})
		if err != nil {
			return nil, err
		}
		primary = w
	default:
		return nil, fmt.Errorf("MATURA_KEK_PROVIDER must be local, transit, awskms, gcpkms or azurekv, got %q", c.Provider)
	}
	previous, err := previousKeys(env, c.Environ)
	if err != nil {
		return nil, err
	}
	return NewRing(primary, append(locals, previous...)...), nil
}

// keySettings reads one key service key's settings: the current key's are MATURA_<name>, an earlier key's are
// MATURA_KEK_PREVIOUS_<n>_<name>. Both are the installation's own settings; nothing a tenant sets reaches them.
type keySettings struct {
	env    func(string) string
	prefix string
}

func (s keySettings) name(n string) string { return s.prefix + n }
func (s keySettings) get(n string) string  { return s.env(s.name(n)) }

// token is a cloud access token: the key's own setting, else the installation's, since it is one identity.
func (s keySettings) token(n string) string { return orDefault(s.get(n), s.env("MATURA_"+n)) }

// serviceSettings are the settings each key service takes, without their prefix.
var serviceSettings = map[string][]string{
	"transit": {"TRANSIT_ADDR", "TRANSIT_TOKEN", "TRANSIT_TOKEN_FILE", "TRANSIT_K8S_ROLE", "TRANSIT_K8S_MOUNT",
		"TRANSIT_K8S_TOKEN_FILE", "TRANSIT_MOUNT", "TRANSIT_KEY", "TRANSIT_NAMESPACE"},
	"awskms":  {"AWS_KMS_KEY_ID", "AWS_REGION", "AWS_KMS_ENDPOINT"},
	"gcpkms":  {"GCP_KMS_KEY", "GCP_KMS_ENDPOINT", "GCP_ACCESS_TOKEN"},
	"azurekv": {"AZURE_KEY_URL", "AZURE_ACCESS_TOKEN"},
}

// serviceKey builds the wrapper for an installation key held by a key service; why names the setting that chose it.
func serviceKey(provider, why string, s keySettings) (Wrapper, error) {
	need := func(n string) (string, error) {
		v := strings.TrimSpace(s.get(n))
		if v == "" {
			return "", fmt.Errorf("%s is required with %s", s.name(n), why)
		}
		return v, nil
	}
	switch provider {
	case "transit":
		addr, err := need("TRANSIT_ADDR")
		if err != nil {
			return nil, err
		}
		t := &Transit{Addr: addr, Token: s.get("TRANSIT_TOKEN"), TokenFile: s.get("TRANSIT_TOKEN_FILE"),
			Mount: s.get("TRANSIT_MOUNT"), Key: s.get("TRANSIT_KEY"), Namespace: s.get("TRANSIT_NAMESPACE")}
		if role := strings.TrimSpace(s.get("TRANSIT_K8S_ROLE")); role != "" {
			if t.Token != "" || t.TokenFile != "" {
				return nil, fmt.Errorf("%s logs in for a token of its own: unset %s and %s", s.name("TRANSIT_K8S_ROLE"),
					s.name("TRANSIT_TOKEN"), s.name("TRANSIT_TOKEN_FILE"))
			}
			t.Kubernetes = &TransitKubernetesAuth{Role: role, Mount: s.get("TRANSIT_K8S_MOUNT"),
				TokenFile: s.get("TRANSIT_K8S_TOKEN_FILE")}
			return t, nil
		}
		if t.TokenFile != "" {
			b, err := os.ReadFile(t.TokenFile)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", s.name("TRANSIT_TOKEN_FILE"), err)
			}
			t.Token = strings.TrimSpace(string(b))
		}
		if t.Token == "" {
			return nil, fmt.Errorf("%s or %s is required with %s (or %s, to log in as the pod's service account)",
				s.name("TRANSIT_TOKEN"), s.name("TRANSIT_TOKEN_FILE"), why, s.name("TRANSIT_K8S_ROLE"))
		}
		return t, nil
	case "awskms":
		key, err := need("AWS_KMS_KEY_ID")
		if err != nil {
			return nil, err
		}
		region := orDefault(s.get("AWS_REGION"), s.env("AWS_REGION"))
		if region == "" {
			return nil, fmt.Errorf("%s (or AWS_REGION) is required with %s", s.name("AWS_REGION"), why)
		}
		return &AWSKMS{KeyID: key, Region: region, Endpoint: s.get("AWS_KMS_ENDPOINT"),
			source: &AWSCredentialSource{Getenv: s.env}}, nil
	case "gcpkms":
		key, err := need("GCP_KMS_KEY")
		if err != nil {
			return nil, err
		}
		var ts TokenSource = GoogleMetadataToken()
		if tok := s.token("GCP_ACCESS_TOKEN"); tok != "" {
			ts = StaticToken(tok)
		}
		return &GCPKMS{Key: key, Endpoint: s.get("GCP_KMS_ENDPOINT"), Tokens: ts}, nil
	case "azurekv":
		key, err := need("AZURE_KEY_URL")
		if err != nil {
			return nil, err
		}
		ts := azureIdentity(s.env)
		if tok := s.token("AZURE_ACCESS_TOKEN"); tok != "" {
			ts = StaticToken(tok)
		}
		return &AzureKeyVault{KeyURL: key, Tokens: ts}, nil
	}
	return nil, fmt.Errorf("unknown key service %q", provider)
}

const previousPrefix = "MATURA_KEK_PREVIOUS_"

var previousRE = regexp.MustCompile(`^MATURA_KEK_PREVIOUS_([1-9][0-9]?)_([A-Z_]+)$`)

// previousKeys builds the earlier key service keys from MATURA_KEK_PREVIOUS_<n>_*, in the order of n (1 to 99). A
// variable with the prefix that nothing reads is refused: a key that is silently left out would leave secrets unopened.
// Empty variables count as unset.
func previousKeys(env func(string) string, environ []string) ([]Wrapper, error) {
	if environ == nil {
		environ = os.Environ()
	}
	set := map[int][]string{} // n -> the settings given for it
	for _, kv := range environ {
		name, value, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(name, previousPrefix) || strings.TrimSpace(value) == "" {
			continue
		}
		m := previousRE.FindStringSubmatch(name)
		if m == nil {
			return nil, fmt.Errorf("%s is not a setting: an earlier key is configured as %s<1-99>_PROVIDER and that "+
				"provider's settings", name, previousPrefix)
		}
		n, _ := strconv.Atoi(m[1])
		set[n] = append(set[n], m[2])
	}
	numbers := make([]int, 0, len(set))
	for n := range set {
		numbers = append(numbers, n)
	}
	slices.Sort(numbers)
	var out []Wrapper
	for _, n := range numbers {
		s := keySettings{env: env, prefix: previousPrefix + strconv.Itoa(n) + "_"}
		provider := strings.ToLower(strings.TrimSpace(s.get("PROVIDER")))
		allowed, ok := serviceSettings[provider]
		if !ok {
			return nil, fmt.Errorf("%s must be transit, awskms, gcpkms or azurekv, got %q (earlier local keys go in "+
				"MATURA_KEK_PREVIOUS)", s.name("PROVIDER"), provider)
		}
		slices.Sort(set[n])
		for _, name := range set[n] {
			if name != "PROVIDER" && !slices.Contains(allowed, name) {
				return nil, fmt.Errorf("%s is not a setting of the %s provider", s.name(name), provider)
			}
		}
		w, err := serviceKey(provider, s.name("PROVIDER")+"="+provider, s)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, nil
}
