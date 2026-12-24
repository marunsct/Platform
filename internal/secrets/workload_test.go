// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// clock is a settable time.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newClock() *clock { return &clock{now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)} }

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// quickRetries shortens the pauses between attempts.
func quickRetries(t *testing.T) {
	was := retryDelays
	retryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { retryDelays = was })
}

// kmsStub answers AWS KMS Encrypt after failing with the statuses given, and records each attempt.
type kmsStub struct {
	mu       sync.Mutex
	fail     []int
	attempts []*http.Request
	bodies   []string
}

func (s *kmsStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := io.ReadAll(r.Body)
	s.attempts, s.bodies = append(s.attempts, r), append(s.bodies, string(b))
	if len(s.fail) > 0 {
		code := s.fail[0]
		s.fail = s.fail[1:]
		http.Error(w, `{"__type":"ThrottlingException"}`, code)
		return
	}
	fmt.Fprintf(w, `{"CiphertextBlob":%q,"value":%q,"ciphertext":%q,"data":{"ciphertext":"vault:v1:x"}}`,
		base64.StdEncoding.EncodeToString([]byte("wrapped")), base64.RawURLEncoding.EncodeToString([]byte("wrapped")),
		base64.StdEncoding.EncodeToString([]byte("wrapped")))
}

func (s *kmsStub) count() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.attempts) }

// TestKeyServiceCallsAreRetried: a key service that throttles or fails for a moment costs the caller nothing, whatever
// the provider; every attempt sends the whole request again, and AWS requests are signed anew.
func TestKeyServiceCallsAreRetried(t *testing.T) {
	quickRetries(t)
	ctx := context.Background()
	providers := map[string]func(url string, c *clock) Wrapper{
		"awskms": func(u string, c *clock) Wrapper {
			return &AWSKMS{KeyID: "arn:aws:kms:eu-west-1:1:key/k", Region: "eu-west-1", Endpoint: u,
				Now: func() time.Time { c.add(time.Second); return c.Now() },
				Creds: func() (AWSCredentials, error) {
					return AWSCredentials{AccessKeyID: "id", SecretAccessKey: "secret"}, nil
				}}
		},
		"gcpkms": func(u string, _ *clock) Wrapper {
			return &GCPKMS{Key: "projects/p/locations/l/keyRings/r/cryptoKeys/k", Endpoint: u, Tokens: StaticToken("t")}
		},
		"azurekv": func(u string, _ *clock) Wrapper {
			return &AzureKeyVault{KeyURL: u + "/keys/k/1", Tokens: StaticToken("t")}
		},
		"transit": func(u string, _ *clock) Wrapper { return &Transit{Addr: u, Token: "t"} },
	}
	for name, make := range providers {
		t.Run(name, func(t *testing.T) {
			wrap := func(fail ...int) (*kmsStub, error) {
				stub := &kmsStub{fail: fail}
				srv := httptest.NewServer(stub)
				defer srv.Close()
				_, err := make(srv.URL, newClock()).Wrap(ctx, []byte("data-key"), []byte("aad"))
				return stub, err
			}
			stub, err := wrap(429, 429)
			if err != nil || stub.count() != 3 {
				t.Fatalf("two 429s then success: %d attempts, %v", stub.count(), err)
			}
			if stub.bodies[2] == "" || stub.bodies[2] != stub.bodies[0] {
				t.Errorf("a later attempt sent another body: %q, first %q", stub.bodies[2], stub.bodies[0])
			}
			if name == "awskms" {
				a, b := stub.attempts[0].Header, stub.attempts[2].Header
				if a.Get("Authorization") == b.Get("Authorization") || a.Get("X-Amz-Date") == b.Get("X-Amz-Date") {
					t.Error("the request was not signed again")
				}
			}
			if stub, err := wrap(500, 502, 503); err != nil || stub.count() != 4 {
				t.Errorf("three failures then success: %d attempts, %v", stub.count(), err)
			}
			if stub, err := wrap(503, 503, 504, 503, 503); err == nil || stub.count() != 4 {
				t.Errorf("a service that stays down: %d attempts, %v", stub.count(), err)
			}
			for _, code := range []int{400, 403, 404, 501} {
				if stub, err := wrap(code); err == nil || stub.count() != 1 {
					t.Errorf("a %d: %d attempts, %v, want one refused call", code, stub.count(), err)
				}
			}
		})
	}
}

// TestKeyServiceNoAnswer: a connection that is dropped is tried again, and an ended context stops the attempts.
func TestKeyServiceNoAnswer(t *testing.T) {
	quickRetries(t)
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			c, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				c.Close()
			}
			return
		}
		fmt.Fprint(w, `{"data":{"ciphertext":"vault:v1:x"}}`)
	}))
	defer srv.Close()
	k := &Transit{Addr: srv.URL, Token: "t", Client: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}}
	if _, err := k.Wrap(context.Background(), []byte("k"), nil); err != nil || n != 2 {
		t.Fatalf("%d attempts, %v", n, err)
	}
	retryDelays = []time.Duration{time.Hour}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	stub := &kmsStub{fail: []int{503, 503}}
	down := httptest.NewServer(stub)
	defer down.Close()
	start := time.Now()
	if _, err := (&Transit{Addr: down.URL, Token: "t"}).Wrap(ctx, []byte("k"), nil); err == nil ||
		time.Since(start) > 5*time.Second || stub.count() != 1 {
		t.Fatalf("the context did not end the wait: %d attempts after %s, %v", stub.count(), time.Since(start), err)
	}
}

// TestAWSWebIdentity: with IAM roles for service accounts the token file is exchanged at STS without a signature, the
// credentials are kept until five minutes before they expire, the file is read again then, and KMS is signed with them.
func TestAWSWebIdentity(t *testing.T) {
	quickRetries(t)
	c := newClock()
	file := filepath.Join(t.TempDir(), "token")
	write(t, file, "jwt-one\n")
	var mu sync.Mutex
	var tokens []string
	down := false
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = r.ParseForm()
		if down {
			http.Error(w, "<ErrorResponse><Error><Code>AccessDenied</Code></Error></ErrorResponse>", http.StatusForbidden)
			return
		}
		if r.Method != "POST" || r.Header.Get("Authorization") != "" ||
			r.PostForm.Get("Action") != "AssumeRoleWithWebIdentity" || r.PostForm.Get("Version") != "2011-06-15" ||
			r.PostForm.Get("RoleArn") != "arn:aws:iam::1:role/matura" || r.PostForm.Get("RoleSessionName") != "maturad" {
			http.Error(w, "bad request", 400)
			return
		}
		tokens = append(tokens, r.PostForm.Get("WebIdentityToken"))
		fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
			<AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>AKID%d</AccessKeyId>
			<SecretAccessKey>sk</SecretAccessKey><SessionToken>session%d</SessionToken>
			<Expiration>%s</Expiration></Credentials></AssumeRoleWithWebIdentityResult>
			</AssumeRoleWithWebIdentityResponse>`, len(tokens), len(tokens), c.Now().Add(time.Hour).Format(time.RFC3339))
	}))
	defer sts.Close()
	stub := &kmsStub{}
	kms := httptest.NewServer(stub)
	defer kms.Close()
	src := &AWSCredentialSource{Now: c.Now, Getenv: env(map[string]string{"AWS_WEB_IDENTITY_TOKEN_FILE": file,
		"AWS_ROLE_ARN": "arn:aws:iam::1:role/matura", "AWS_ENDPOINT_URL_STS": sts.URL})}
	k := &AWSKMS{KeyID: "arn:aws:kms:eu-west-1:1:key/k", Region: "eu-west-1", Endpoint: kms.URL, source: src}
	wrap := func(wantKey, wantSession string) {
		t.Helper()
		if _, err := k.Wrap(context.Background(), []byte("k"), []byte("a")); err != nil {
			t.Fatal(err)
		}
		h := stub.attempts[len(stub.attempts)-1].Header
		if !strings.Contains(h.Get("Authorization"), "Credential="+wantKey+"/") ||
			h.Get("X-Amz-Security-Token") != wantSession {
			t.Fatalf("signed with %q, session %q, want %s", h.Get("Authorization"), h.Get("X-Amz-Security-Token"), wantKey)
		}
	}
	wrap("AKID1", "session1")
	write(t, file, "jwt-two")
	c.add(54 * time.Minute)
	wrap("AKID1", "session1") // still kept
	c.add(2 * time.Minute)    // within five minutes of the expiry: still used, and the next ones are fetched meanwhile
	wrap("AKID1", "session1")
	eventually(t, "the next credentials", func() bool {
		got, err := src.Credentials(context.Background())
		return err == nil && got.AccessKeyID == "AKID2"
	})
	wrap("AKID2", "session2")
	if len(tokens) != 2 || tokens[0] != "jwt-one" || tokens[1] != "jwt-two" {
		t.Fatalf("tokens sent: %q", tokens)
	}
	// a refresh that fails leaves the credentials that are still valid in use, and is an error once they are not
	down = true
	c.add(56 * time.Minute)
	wrap("AKID2", "session2")
	c.add(10 * time.Minute)
	_, err := k.Wrap(context.Background(), []byte("k"), []byte("a"))
	if err == nil || !strings.Contains(err.Error(), "AccessDenied") || strings.Contains(err.Error(), "jwt-two") {
		t.Fatalf("expired credentials: %v", err)
	}
}

// TestAWSContainerCredentials: EKS Pod Identity's endpoint is asked with the token file's content, the file being read
// again at each refresh, and the token goes to no other kind of address.
func TestAWSContainerCredentials(t *testing.T) {
	c := newClock()
	file := filepath.Join(t.TempDir(), "token")
	write(t, file, "pod-one")
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		_ = json.NewEncoder(w).Encode(map[string]string{"AccessKeyId": fmt.Sprintf("AKID%d", len(sent)),
			"SecretAccessKey": "sk", "Token": "session", "Expiration": c.Now().Add(time.Hour).Format(time.RFC3339)})
	}))
	defer srv.Close()
	vars := map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": srv.URL + "/v1/credentials",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": file}
	src := &AWSCredentialSource{Now: c.Now, Getenv: env(vars)}
	get := func(want string) {
		t.Helper()
		got, err := src.Credentials(context.Background())
		if err != nil || got.AccessKeyID != want || got.SessionToken != "session" {
			t.Fatalf("%+v %v, want %s", got, err, want)
		}
	}
	get("AKID1")
	get("AKID1")
	write(t, file, "pod-two")
	c.add(56 * time.Minute)
	get("AKID1") // still valid, and the next ones are fetched meanwhile
	eventually(t, "the next credentials", func() bool {
		got, err := src.Credentials(context.Background())
		return err == nil && got.AccessKeyID == "AKID2"
	})
	if want := []string{"GET /v1/credentials pod-one", "GET /v1/credentials pod-two"}; fmt.Sprint(sent) != fmt.Sprint(want) {
		t.Fatalf("requests: %q", sent)
	}
	// static variables come first
	vars["AWS_ACCESS_KEY_ID"], vars["AWS_SECRET_ACCESS_KEY"] = "static", "s"
	if got, err := src.Credentials(context.Background()); err != nil || got.AccessKeyID != "static" {
		t.Fatalf("static credentials: %+v %v", got, err)
	}
	for _, uri := range []string{"http://credentials.example.com/", "http://10.0.0.1/", "ftp://127.0.0.1/"} {
		bad := &AWSCredentialSource{Getenv: env(map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": uri,
			"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": file})}
		if _, err := bad.Credentials(context.Background()); err == nil || !strings.Contains(err.Error(), "https URL") {
			t.Errorf("%s: %v, want a refusal", uri, err)
		}
	}
	if _, err := (&AWSCredentialSource{Getenv: env(nil)}).Credentials(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "AWS_WEB_IDENTITY_TOKEN_FILE") {
		t.Errorf("nothing configured: %v", err)
	}
}

// TestAzureWorkloadIdentity: the federated token is exchanged at the tenant's token endpoint, kept until shortly
// before it expires and read from the file again; without the three variables the metadata service is asked.
func TestAzureWorkloadIdentity(t *testing.T) {
	c := newClock()
	file := filepath.Join(t.TempDir(), "token")
	write(t, file, "sa-one")
	var assertions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f := r.PostForm
		if r.URL.Path != "/tenant-id/oauth2/v2.0/token" || f.Get("grant_type") != "client_credentials" ||
			f.Get("client_id") != "client-id" || f.Get("scope") != "https://vault.azure.net/.default" ||
			f.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
			http.Error(w, "bad request", 400)
			return
		}
		assertions = append(assertions, f.Get("client_assertion"))
		fmt.Fprintf(w, `{"access_token":"aad%d","expires_in":3600}`, len(assertions))
	}))
	defer srv.Close()
	vars := map[string]string{"AZURE_FEDERATED_TOKEN_FILE": file, "AZURE_CLIENT_ID": "client-id",
		"AZURE_TENANT_ID": "tenant-id", "AZURE_AUTHORITY_HOST": srv.URL + "/"}
	ts, ok := azureIdentity(env(vars)).(*AzureWorkloadToken)
	if !ok {
		t.Fatalf("%T", azureIdentity(env(vars)))
	}
	ts.Now = c.Now
	get := func(want string) {
		t.Helper()
		if got, err := ts.Token(context.Background()); err != nil || got != want {
			t.Fatalf("%q %v, want %q", got, err, want)
		}
	}
	get("aad1")
	write(t, file, "sa-two")
	c.add(58 * time.Minute)
	get("aad1")
	c.add(90 * time.Second)
	get("aad1") // still valid, and the next one is fetched meanwhile
	eventually(t, "the next token", func() bool {
		got, err := ts.Token(context.Background())
		return err == nil && got == "aad2"
	})
	if fmt.Sprint(assertions) != "[sa-one sa-two]" {
		t.Fatalf("assertions: %q", assertions)
	}
	delete(vars, "AZURE_CLIENT_ID")
	if _, ok := azureIdentity(env(vars)).(*MetadataToken); !ok {
		t.Error("without a client id the managed identity is not used")
	}
	// the installation's key is built with it
	vars["AZURE_CLIENT_ID"], vars["MATURA_AZURE_KEY_URL"] = "client-id", "https://v.vault.azure.net/keys/k/1"
	r, err := RingFromConfig(RingConfig{Provider: "azurekv", Getenv: env(vars), Environ: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if kv := r.Primary().(*AzureKeyVault); fmt.Sprintf("%T", kv.Tokens) != "*secrets.AzureWorkloadToken" {
		t.Errorf("the installation's key uses %T", kv.Tokens)
	}
}

// vault is a stub OpenBao: it accepts one token at a time, and logs a service account in for it.
type vault struct {
	mu            sync.Mutex
	valid         string
	logins        []string // the jwt of each login
	calls, denied int
}

func (v *vault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if r.URL.Path == "/v1/auth/k8s/login" {
		var in struct{ Role, Jwt string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Role != "matura" || r.Header.Get("X-Vault-Token") != "" || r.Header.Get("X-Vault-Namespace") != "ns" {
			http.Error(w, "bad login", 400)
			return
		}
		v.logins = append(v.logins, in.Jwt)
		v.valid = fmt.Sprintf("hvs.%d", len(v.logins))
		fmt.Fprintf(w, `{"auth":{"client_token":%q,"lease_duration":600}}`, v.valid)
		return
	}
	v.calls++
	if r.Header.Get("X-Vault-Token") != v.valid {
		v.denied++
		http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
		return
	}
	fmt.Fprint(w, `{"data":{"ciphertext":"vault:v1:x"}}`)
}

func (v *vault) set(token string) { v.mu.Lock(); defer v.mu.Unlock(); v.valid = token }

// TestTransitTokenFileIsReadAgain: a token an agent replaced is picked up when the old one is refused, and a refusal
// makes maturad read the file at most once a minute.
func TestTransitTokenFileIsReadAgain(t *testing.T) {
	c := newClock()
	v := &vault{valid: "first"}
	srv := httptest.NewServer(v)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "token")
	write(t, file, "first\n")
	r, err := RingFromConfig(RingConfig{Provider: "transit", Environ: []string{},
		Getenv: env(map[string]string{"MATURA_TRANSIT_ADDR": srv.URL, "MATURA_TRANSIT_TOKEN_FILE": file})})
	if err != nil {
		t.Fatal(err)
	}
	k := r.Primary().(*Transit)
	k.Now = c.Now
	wrap := func(ok bool) {
		t.Helper()
		if _, err := k.Wrap(context.Background(), []byte("k"), nil); (err == nil) != ok {
			t.Fatalf("wrap: %v, want success %v", err, ok)
		}
	}
	wrap(true)
	v.set("second")
	write(t, file, "second")
	wrap(true)
	wrap(true)
	if v.denied != 1 {
		t.Fatalf("%d refused calls, want one", v.denied)
	}
	v.set("third")
	write(t, file, "third")
	wrap(false) // within a minute of the last reading
	c.add(time.Minute)
	wrap(true)
}

// TestTransitKubernetesAuth: maturad logs in with the service account token, keeps the Vault token until a minute
// before its lease ends, and logs in again when it is refused, at most once a minute.
func TestTransitKubernetesAuth(t *testing.T) {
	c := newClock()
	v := &vault{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "sa")
	write(t, file, "sa-one")
	vars := map[string]string{"MATURA_TRANSIT_ADDR": srv.URL, "MATURA_TRANSIT_K8S_ROLE": "matura",
		"MATURA_TRANSIT_K8S_MOUNT": "k8s", "MATURA_TRANSIT_K8S_TOKEN_FILE": file, "MATURA_TRANSIT_NAMESPACE": "ns"}
	r, err := RingFromConfig(RingConfig{Provider: "transit", Environ: []string{}, Getenv: env(vars)})
	if err != nil {
		t.Fatal(err)
	}
	k := r.Primary().(*Transit)
	k.Now = c.Now
	wrap := func(logins int) {
		t.Helper()
		if _, err := k.Wrap(context.Background(), []byte("k"), nil); err != nil || len(v.logins) != logins {
			t.Fatalf("wrap: %v, %d logins, want %d", err, len(v.logins), logins)
		}
	}
	wrap(1)
	write(t, file, "sa-two")
	c.add(8 * time.Minute)
	wrap(1)
	c.add(90 * time.Second)
	if tok, err := k.token(context.Background()); err != nil || tok != "hvs.1" { // the lease has 30 s left
		t.Fatalf("in the lease's last minute: %q %v", tok, err)
	}
	eventually(t, "the next login", func() bool {
		tok, err := k.token(context.Background())
		return err == nil && tok == "hvs.2"
	})
	wrap(2)
	if fmt.Sprint(v.logins) != "[sa-one sa-two]" {
		t.Fatalf("logins: %q", v.logins)
	}
	v.set("revoked")
	wrap(3)
	v.set("revoked")
	if _, err := k.Wrap(context.Background(), []byte("k"), nil); err == nil || len(v.logins) != 3 ||
		strings.Contains(err.Error(), "sa-two") || strings.Contains(err.Error(), "hvs.") {
		t.Fatalf("a second refusal within a minute: %v, %d logins", err, len(v.logins))
	}
	vars["MATURA_TRANSIT_TOKEN"] = "also"
	if _, err := RingFromConfig(RingConfig{Provider: "transit", Environ: []string{}, Getenv: env(vars)}); err == nil {
		t.Error("a role and a token were both accepted")
	}
}
