// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Switching the installation's key (technical specification §9.1): the earlier key is configured as a previous key,
// what it sealed still opens, rewrapping moves it to the current key and the previous key can then be removed.

// fakeTransitServer is an OpenBao transit key held in memory.
func fakeTransitServer(t *testing.T, seed byte, token string) *httptest.Server {
	f := &fakeKMS{t: t, key: localKEK(t, seed)}
	return f.server(func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		if r.Header.Get("X-Vault-Token") != token {
			http.Error(w, "permission denied", http.StatusForbidden)
			return
		}
		aad := unb64(body["associated_data"].(string))
		switch {
		case strings.Contains(r.URL.Path, "/encrypt/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"ciphertext": "vault:v1:" + b64(f.seal(unb64(body["plaintext"].(string)), aad))}})
		case strings.Contains(r.URL.Path, "/decrypt/"):
			p, ok := f.open(unb64(strings.TrimPrefix(body["ciphertext"].(string), "vault:v1:")), aad)
			if !ok {
				http.Error(w, "message authentication failed", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"plaintext": b64(p)}})
		default:
			http.NotFound(w, r)
		}
	})
}

func fakeAWSServer(t *testing.T, seed byte) *httptest.Server {
	f := &fakeKMS{t: t, key: localKEK(t, seed)}
	return f.server(func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		aad := []byte(body["EncryptionContext"].(map[string]any)["matura"].(string))
		switch r.Header.Get("X-Amz-Target") {
		case "TrentService.Encrypt":
			_ = json.NewEncoder(w).Encode(map[string]any{"CiphertextBlob": b64(f.seal(unb64(body["Plaintext"].(string)), aad))})
		case "TrentService.Decrypt":
			p, ok := f.open(unb64(body["CiphertextBlob"].(string)), aad)
			if !ok {
				http.Error(w, "InvalidCiphertextException", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Plaintext": b64(p)})
		}
	})
}

// fakeVaultServer is an Azure Key Vault key with a different key per version.
func fakeVaultServer(t *testing.T) *httptest.Server {
	versions := map[string]*fakeKMS{"v1": {t: t, key: localKEK(t, 21)}, "v2": {t: t, key: localKEK(t, 22)}}
	return versions["v1"].server(func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		parts := strings.Split(r.URL.Path, "/") // "", keys, <name>, <version>, <op>
		if r.Header.Get("Authorization") != "Bearer az" || len(parts) != 5 || versions[parts[3]] == nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		f := versions[parts[3]]
		v, _ := base64.RawURLEncoding.DecodeString(body["value"].(string))
		out := v
		if parts[4] == "wrapkey" {
			out = f.seal(v, nil)
		} else if p, ok := f.open(v, nil); ok {
			out = p
		} else {
			http.Error(w, "this version did not wrap it", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": base64.RawURLEncoding.EncodeToString(out)})
	})
}

// configured sets exactly these settings in the environment and builds the ring from it, as maturad does.
func configured(t *testing.T, seen map[string]bool, env map[string]string) (*Ring, error) {
	t.Helper()
	for k := range env {
		seen[k] = true
	}
	for k := range seen {
		t.Setenv(k, env[k])
	}
	var previous []string
	if v := env["MATURA_KEK_PREVIOUS"]; v != "" {
		previous = strings.Split(v, ",")
	}
	return RingFromConfig(RingConfig{Provider: env["MATURA_KEK_PROVIDER"], LocalKEK: env["MATURA_KEK"], Previous: previous})
}

func TestSwitchingTheInstallationKey(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKID")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	bao, otherBao := fakeTransitServer(t, 31, "old-token"), fakeTransitServer(t, 32, "new-token")
	aws, aws2, vault := fakeAWSServer(t, 33), fakeAWSServer(t, 34), fakeVaultServer(t)
	local := b64(make([]byte, 32))

	transit := func(prefix, addr, token string) map[string]string {
		return map[string]string{prefix + "TRANSIT_ADDR": addr, prefix + "TRANSIT_TOKEN": token}
	}
	awskms := func(prefix, key, endpoint string) map[string]string {
		return map[string]string{prefix + "AWS_KMS_KEY_ID": "arn:aws:kms:eu-west-1:1:key/" + key,
			prefix + "AWS_REGION": "eu-west-1", prefix + "AWS_KMS_ENDPOINT": endpoint}
	}
	azure := func(prefix, version string) map[string]string {
		return map[string]string{prefix + "AZURE_KEY_URL": vault.URL + "/keys/matura/" + version,
			prefix + "AZURE_ACCESS_TOKEN": "az"}
	}
	join := func(provider string, parts ...map[string]string) map[string]string {
		out := map[string]string{"MATURA_KEK_PROVIDER": provider}
		for _, p := range parts {
			for k, v := range p {
				out[k] = v
			}
		}
		return out
	}
	was := func(n, provider string) map[string]string {
		return map[string]string{"MATURA_KEK_PREVIOUS_" + n + "_PROVIDER": provider}
	}
	const cur, p1, p2 = "MATURA_", "MATURA_KEK_PREVIOUS_1_", "MATURA_KEK_PREVIOUS_2_"

	for _, c := range []struct {
		name                   string
		before, during, after_ map[string]string
	}{
		{"provider to provider",
			join("transit", transit(cur, bao.URL, "old-token")),
			join("awskms", awskms(cur, "new", aws.URL), was("1", "transit"), transit(p1, bao.URL, "old-token")),
			join("awskms", awskms(cur, "new", aws.URL))},
		{"one key of a provider to another",
			join("awskms", awskms(cur, "old", aws.URL)),
			join("awskms", awskms(cur, "new", aws2.URL), was("1", "awskms"), awskms(p1, "old", aws.URL)),
			join("awskms", awskms(cur, "new", aws2.URL))},
		{"provider to local",
			join("awskms", awskms(cur, "old", aws.URL)),
			join("local", map[string]string{"MATURA_KEK": local}, was("1", "awskms"), awskms(p1, "old", aws.URL)),
			join("local", map[string]string{"MATURA_KEK": local})},
		{"new Azure Key Vault key version",
			join("azurekv", azure(cur, "v1")),
			join("azurekv", azure(cur, "v2"), was("1", "azurekv"), azure(p1, "v1")),
			join("azurekv", azure(cur, "v2"))},
		{"two earlier keys",
			join("azurekv", azure(cur, "v1")),
			join("local", map[string]string{"MATURA_KEK": local}, was("1", "transit"), transit(p1, bao.URL, "old-token"),
				was("2", "azurekv"), azure(p2, "v1")),
			join("local", map[string]string{"MATURA_KEK": local})},
		{"the same transit key name on another server",
			join("transit", transit(cur, bao.URL, "old-token")),
			join("transit", transit(cur, otherBao.URL, "new-token"), was("1", "transit"), transit(p1, bao.URL, "old-token")),
			join("transit", transit(cur, otherBao.URL, "new-token"))},
	} {
		t.Run(c.name, func(t *testing.T) {
			seen := map[string]bool{}
			build := func(env map[string]string) *Ring {
				t.Helper()
				r, err := configured(t, seen, env)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			ct, err := build(c.before).Seal([]byte("kept"), "row:1")
			if err != nil {
				t.Fatal(err)
			}
			during := build(c.during)
			if got, err := during.Open(ct, "row:1"); err != nil || string(got) != "kept" {
				t.Fatalf("after the switch: %q %v", got, err)
			}
			moved, changed, err := during.Rewrap(ct, "row:1")
			if err != nil || !changed {
				t.Fatalf("rewrap: changed=%v %v", changed, err)
			}
			if _, changed, err := during.Rewrap(moved, "row:1"); changed || err != nil {
				t.Fatalf("second rewrap: changed=%v %v", changed, err)
			}
			after := build(c.after_)
			if got, err := after.Open(moved, "row:1"); err != nil || string(got) != "kept" {
				t.Fatalf("without the previous key: %q %v", got, err)
			}
			if _, err := after.Open(ct, "row:1"); err == nil {
				t.Fatal("what was not rewrapped opened without the previous key")
			}
		})
	}
}

// Previous keys are validated like the current one; a setting nothing would read is refused rather than ignored.
func TestPreviousKeySettings(t *testing.T) {
	local := b64(make([]byte, 32))
	build := func(env map[string]string) (*Ring, error) {
		var environ []string
		for k, v := range env {
			environ = append(environ, k+"="+v)
		}
		return RingFromConfig(RingConfig{Provider: "local", LocalKEK: local, Environ: environ,
			Getenv: func(n string) string { return env[n] }})
	}
	const p = "MATURA_KEK_PREVIOUS_1_"
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{p + "AWS_KMS_KEY_ID": "arn:k"}, p + "PROVIDER must be"},
		{map[string]string{p + "PROVIDER": "pkcs11"}, p + "PROVIDER must be"},
		{map[string]string{p + "PROVIDER": "local"}, "MATURA_KEK_PREVIOUS)"},
		{map[string]string{p + "PROVIDER": "awskms"}, p + "AWS_KMS_KEY_ID is required"},
		{map[string]string{p + "PROVIDER": "awskms", p + "AWS_KMS_KEY_ID": "arn:k"}, p + "AWS_REGION"},
		{map[string]string{p + "PROVIDER": "gcpkms"}, p + "GCP_KMS_KEY is required"},
		{map[string]string{p + "PROVIDER": "azurekv"}, p + "AZURE_KEY_URL is required"},
		{map[string]string{p + "PROVIDER": "transit"}, p + "TRANSIT_ADDR is required"},
		{map[string]string{p + "PROVIDER": "transit", p + "TRANSIT_ADDR": "https://bao.test",
			"MATURA_TRANSIT_TOKEN": "the current server's"}, p + "TRANSIT_TOKEN or " + p + "TRANSIT_TOKEN_FILE"},
		{map[string]string{p + "PROVIDER": "transit", p + "TRANSIT_ADDR": "https://bao.test",
			p + "TRANSIT_TOKEN_FILE": "/does/not/exist"}, p + "TRANSIT_TOKEN_FILE"},
		{map[string]string{p + "PROVIDER": "azurekv", p + "AZURE_KEY_URL": "https://v.vault.azure.net/keys/k/1",
			p + "AWS_REGION": "eu-west-1"}, p + "AWS_REGION is not a setting of the azurekv provider"},
		{map[string]string{p + "PROVIDER": "azurekv", p + "AZURE_KEYURL": "https://v"}, p + "AZURE_KEYURL is not a setting"},
		{map[string]string{"MATURA_KEK_PREVIOUS_PROVIDER": "awskms"}, "MATURA_KEK_PREVIOUS_PROVIDER is not a setting"},
		{map[string]string{"MATURA_KEK_PREVIOUS_0_PROVIDER": "awskms"}, "is not a setting"},
	} {
		if _, err := build(c.env); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.env, err, c.want)
		}
	}
	// empty variables are unset; a previous key never becomes the one new secrets are sealed under; cloud tokens and the
	// AWS region fall back to the installation's own
	r, err := build(map[string]string{p + "PROVIDER": "", "MATURA_KEK_PREVIOUS_3_PROVIDER": "awskms",
		"MATURA_KEK_PREVIOUS_3_AWS_KMS_KEY_ID": "arn:k", "AWS_REGION": "eu-west-1",
		"MATURA_KEK_PREVIOUS_2_PROVIDER": "gcpkms", "MATURA_KEK_PREVIOUS_2_GCP_KMS_KEY": "projects/p/k",
		"MATURA_GCP_ACCESS_TOKEN": "installation"})
	if err != nil {
		t.Fatal(err)
	}
	ids := r.KeyIDs()
	if len(ids) != 3 || ids[0] != r.Primary().ID() || !strings.HasPrefix(ids[0], "local:") ||
		ids[1] != "gcpkms:projects/p/k" || ids[2] != "awskms:arn:k" {
		t.Fatalf("keys %v", ids)
	}
	if w, _ := r.Wrapper(ids[1]); w.(*GCPKMS).Tokens != StaticToken("installation") {
		t.Fatal("the installation's token is not used")
	}
}
