// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/outbound"
)

// Key-encryption keys outside maturad (technical specification §9.1): OpenBao or Vault transit, AWS KMS, Google
// Cloud KMS and Azure Key Vault, each over its HTTP API with no SDK. maturad never sees these keys; it sends a data
// key to be wrapped and gets it back unwrapped when it opens a secret.

// ProviderError is a refusal or failure of the key service; Status is its HTTP status (0 when it was not reached).
type ProviderError struct {
	Provider string
	Status   int
	Body     string

	unanswered bool // the request got no answer, or only part of one
}

func (e *ProviderError) Error() string {
	if e.Status == 0 {
		return e.Provider + ": " + e.Body
	}
	return fmt.Sprintf("%s: HTTP %d: %s", e.Provider, e.Status, e.Body)
}

// Denied says whether the key service refused (key disabled, deleted or access revoked) rather than failed.
func (e *ProviderError) Denied() bool {
	return e.Status == http.StatusForbidden || e.Status == http.StatusUnauthorized || e.Status == http.StatusBadRequest ||
		e.Status == http.StatusNotFound
}

// transient says whether the same call may well succeed a moment later.
func (e *ProviderError) transient() bool {
	switch e.Status {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return e.unanswered
}

// retryDelays are the pauses before each further attempt at a call that got no answer or was asked to come back.
var retryDelays = []time.Duration{100 * time.Millisecond, 400 * time.Millisecond, 1600 * time.Millisecond}

// testDelays replaces retryDelays in tests; a refresh in the background may read it while a test sets it.
var testDelays atomic.Pointer[[]time.Duration]

// retried makes attempt, and makes it again while it fails transiently, up to len(retryDelays) more times with a
// jittered pause before each, within ctx. attempt builds its request anew every time.
func retried(ctx context.Context, attempt func() error) error {
	delays := retryDelays
	if d := testDelays.Load(); d != nil {
		delays = *d
	}
	for i := 0; ; i++ {
		err := attempt()
		var pe *ProviderError
		if err == nil || i >= len(delays) || ctx.Err() != nil || !errors.As(err, &pe) || !pe.transient() {
			return err
		}
		pause := delays[i]/2 + rand.N(delays[i]) // half to one and a half times, so that replicas spread
		select {
		case <-ctx.Done():
			return err
		case <-time.After(pause):
		}
	}
}

// maxErrorText is how much of a failed answer an error quotes, in bytes: the server may be an organisation's own, and
// the error goes into the installation's log.
const maxErrorText = 512

// brief is text of a key service's as an error quotes it: its start, on one line, and how much was left out.
func brief(text []byte) string {
	text = bytes.TrimSpace(text)
	cut := 0
	if len(text) > maxErrorText {
		end := maxErrorText
		for end > maxErrorText-utf8.UTFMax && !utf8.RuneStart(text[end]) {
			end--
		}
		cut, text = len(text)-end, text[:end]
	}
	s := strings.Map(func(r rune) rune {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, string(text))
	if cut > 0 {
		s = fmt.Sprintf("%s… (%d bytes cut)", s, cut)
	}
	return s
}

// send makes one request and returns the body of a successful answer.
func send(ctx context.Context, c *http.Client, provider string, req *http.Request) ([]byte, int, error) {
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	start := time.Now()
	res, err := c.Do(req.WithContext(ctx))
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
			stats.Outbound(stats.KMS, "error", time.Since(start))
			stats.KeyServiceError(provider)
		}
		return nil, 0, &ProviderError{Provider: provider, Body: brief([]byte(err.Error())), unanswered: true}
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	stats.Outbound(stats.KMS, stats.Status(res.StatusCode), time.Since(start))
	if res.StatusCode/100 != 2 || (err != nil && !errors.Is(ctx.Err(), context.Canceled)) {
		stats.KeyServiceError(provider)
	}
	if res.StatusCode/100 != 2 {
		return nil, res.StatusCode, &ProviderError{Provider: provider, Status: res.StatusCode,
			Body: brief(body)}
	}
	if err != nil {
		return nil, res.StatusCode, &ProviderError{Provider: provider, Body: err.Error(), unanswered: true}
	}
	return body, res.StatusCode, nil
}

func callJSON(ctx context.Context, c *http.Client, provider string, req *http.Request, out any) error {
	body, status, err := send(ctx, c, provider, req)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return &ProviderError{Provider: provider, Status: status, Body: "unexpected answer: " + err.Error()}
	}
	return nil
}

// nodeClient fetches credentials from an address of this machine or its node: never through a proxy, which would ask
// for another machine's.
func nodeClient(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	c = credentialClient(nil)
	c.Transport = &http.Transport{DialContext: (&net.Dialer{}).DialContext, DisableKeepAlives: true}
	return c
}

// credentialClient fetches credentials. It follows no redirect: the request carries a token that is an identity.
func credentialClient(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return &http.Client{Timeout: 5 * time.Second, CheckRedirect: outbound.NoRedirect}
}

// tokenCache keeps one short-lived token and fetches the next shortly before it expires. One fetch runs at a time, in
// a goroutine of its own, so that no caller's lock or context holds up another.
type tokenCache[T any] struct {
	mu      sync.Mutex
	value   T
	held    bool
	expires time.Time      // zero: it does not expire
	again   time.Time      // after a failed fetch, the token still held is used until then without asking again
	pending *tokenFetch[T] // the fetch under way, if any
}

// tokenFetch is one fetch; value and err are set when done is closed.
type tokenFetch[T any] struct {
	done  chan struct{}
	value T
	err   error
}

const (
	// refreshPause is how long a token that is still valid is used after fetching the next one failed.
	refreshPause = 10 * time.Second
	// fetchLimit bounds one fetch, its further attempts included.
	fetchLimit = 15 * time.Second
)

// get returns the token held while it is valid; with margin or less of its life left it also has the next one fetched
// meanwhile. With none valid it waits for the fetch, as long as ctx allows. A failed fetch is not an error while the
// token held has not expired.
func (c *tokenCache[T]) get(ctx context.Context, now func() time.Time, margin time.Duration,
	fetch func(context.Context) (T, time.Time, error)) (T, error) {
	c.mu.Lock()
	at := now()
	valid := c.held && (c.expires.IsZero() || at.Before(c.expires))
	value, f := c.value, c.pending
	if f == nil && !(valid && (c.expires.IsZero() || c.expires.Sub(at) > margin || at.Before(c.again))) {
		f = &tokenFetch[T]{done: make(chan struct{})}
		c.pending = f
		go c.run(context.WithoutCancel(ctx), f, now, fetch)
	}
	c.mu.Unlock()
	if valid {
		return value, nil
	}
	select {
	case <-f.done:
		return f.value, f.err
	case <-ctx.Done():
		var none T
		return none, fmt.Errorf("waiting for a token: %w", ctx.Err())
	}
}

// run makes one fetch and keeps what it gives.
func (c *tokenCache[T]) run(ctx context.Context, f *tokenFetch[T], now func() time.Time,
	fetch func(context.Context) (T, time.Time, error)) {
	ctx, cancel := context.WithTimeout(ctx, fetchLimit)
	defer cancel()
	v, expires, err := fetch(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		f.value = v
		c.value, c.held, c.expires, c.again = v, true, expires, time.Time{}
	} else {
		f.err = err
		c.again = now().Add(refreshPause)
	}
	c.pending = nil
	close(f.done)
}

// drop forgets the token held.
func (c *tokenCache[T]) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	var none T
	c.value, c.held, c.again = none, false, time.Time{}
}

// readTokenFile reads a token that something else (a projected volume, an agent) writes and renews.
func readTokenFile(setting, path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", setting, err)
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("%s: %s is empty", setting, path)
	}
	return tok, nil
}

func jsonRequest(method, u string, body any) (*http.Request, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(method, u, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

// --- OpenBao / Vault transit --------------------------------------------------------------------------------------

// Transit wraps data keys with an OpenBao (or Vault) transit key: POST /v1/<mount>/encrypt/<key> with the data key
// and the associated data (an aes256-gcm96 or chacha20-poly1305 key binds it).
//
// It logs in with a token that allows encrypt and decrypt on the key: Token as given; the contents of TokenFile, read
// again when the server answers 403, at most once a minute (an agent rotates the file); or, with Kubernetes, one it
// gets for the pod's service account and renews before it expires.
type Transit struct {
	Addr       string // https://bao.example:8200
	Token      string // a token whose policy allows encrypt and decrypt on the key
	TokenFile  string // the file Token was read from, if any
	Kubernetes *TransitKubernetesAuth
	Mount      string // default "transit"
	Key        string // default "matura"
	Namespace  string // Vault Enterprise / OpenBao namespace, optional
	Client     *http.Client
	Now        func() time.Time

	mu      sync.Mutex
	current string    // what TokenFile held when last read again ("": Token)
	renewed time.Time // when a token was last read or fetched again after a refusal
	login   tokenCache[string]
}

// TransitKubernetesAuth logs in to OpenBao or Vault with a pod's service account (the Kubernetes auth method).
type TransitKubernetesAuth struct {
	Role      string
	Mount     string // the auth method's path; default "kubernetes"
	TokenFile string // the service account's token; default the one Kubernetes mounts
}

const serviceAccountTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"

// renewEvery is the least time between two renewals that a refusal asks for: most refusals are a policy's.
const renewEvery = time.Minute

func (t *Transit) mount() string { return orDefault(t.Mount, "transit") }
func (t *Transit) key() string   { return orDefault(t.Key, "matura") }

func (t *Transit) ID() string { return "transit:" + t.mount() + "/" + t.key() }

func (t *Transit) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Transit) request(path string, body any, token string) (*http.Request, error) {
	req, err := jsonRequest(http.MethodPost, strings.TrimRight(t.Addr, "/")+"/v1/"+path, body)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	if t.Namespace != "" {
		req.Header.Set("X-Vault-Namespace", t.Namespace)
	}
	return req, nil
}

// token is the token to send now.
func (t *Transit) token(ctx context.Context) (string, error) {
	if t.Kubernetes == nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		return orDefault(t.current, t.Token), nil
	}
	return t.login.get(ctx, t.now, time.Minute, t.kubernetesLogin)
}

func (t *Transit) kubernetesLogin(ctx context.Context) (string, time.Time, error) {
	k := t.Kubernetes
	jwt, err := readTokenFile("the service account token", orDefault(k.TokenFile, serviceAccountTokenFile))
	if err != nil {
		return "", time.Time{}, err
	}
	var out struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int64  `json:"lease_duration"`
		} `json:"auth"`
	}
	asked := t.now()
	if err := retried(ctx, func() error {
		req, err := t.request("auth/"+url.PathEscape(orDefault(k.Mount, "kubernetes"))+"/login",
			map[string]string{"role": k.Role, "jwt": jwt}, "")
		if err != nil {
			return err
		}
		return callJSON(ctx, t.Client, "transit login", req, &out)
	}); err != nil {
		return "", time.Time{}, err
	}
	if out.Auth.ClientToken == "" {
		return "", time.Time{}, errors.New("transit login: no client token in the answer")
	}
	var expires time.Time // a lease of 0 does not expire
	if lease := time.Duration(out.Auth.LeaseDuration) * time.Second; lease > 0 {
		expires = asked.Add(lease)
	}
	return out.Auth.ClientToken, expires, nil
}

// renew is for a 403 answered to the token used: it says whether there is another one to try.
func (t *Transit) renew(used string) bool {
	if t.Kubernetes == nil && t.TokenFile == "" {
		return false
	}
	if t.Kubernetes != nil {
		t.login.mu.Lock()
		replaced := t.login.held && t.login.value != used // by a call made meanwhile
		t.login.mu.Unlock()
		if replaced {
			return true
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Kubernetes == nil && orDefault(t.current, t.Token) != used {
		return true
	}
	now := t.now()
	if !t.renewed.IsZero() && now.Sub(t.renewed) < renewEvery {
		return false
	}
	t.renewed = now
	if t.Kubernetes != nil {
		t.login.drop()
		return true
	}
	next, err := readTokenFile("the transit token file", t.TokenFile)
	if err != nil || next == used {
		return false
	}
	t.current = next
	return true
}

func (t *Transit) call(ctx context.Context, op string, body map[string]string, out any) error {
	path := url.PathEscape(t.mount()) + "/" + op + "/" + url.PathEscape(t.key())
	for attempt := 0; ; attempt++ {
		token, err := t.token(ctx)
		if err != nil {
			return &ProviderError{Provider: "transit", Body: "no token: " + err.Error()}
		}
		err = retried(ctx, func() error {
			req, err := t.request(path, body, token)
			if err != nil {
				return err
			}
			return callJSON(ctx, t.Client, "transit", req, out)
		})
		var pe *ProviderError
		if attempt == 0 && errors.As(err, &pe) && pe.Status == http.StatusForbidden && t.renew(token) {
			continue
		}
		return err
	}
}

func (t *Transit) Wrap(ctx context.Context, dataKey, aad []byte) ([]byte, error) {
	var out struct {
		Data struct {
			Ciphertext string `json:"ciphertext"`
		} `json:"data"`
	}
	err := t.call(ctx, "encrypt", map[string]string{"plaintext": base64.StdEncoding.EncodeToString(dataKey),
		"associated_data": base64.StdEncoding.EncodeToString(aad)}, &out)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(out.Data.Ciphertext, "vault:") {
		return nil, &ProviderError{Provider: "transit", Status: 200, Body: "no ciphertext in the answer"}
	}
	return []byte(out.Data.Ciphertext), nil
}

func (t *Transit) Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error) {
	var out struct {
		Data struct {
			Plaintext string `json:"plaintext"`
		} `json:"data"`
	}
	err := t.call(ctx, "decrypt", map[string]string{"ciphertext": string(wrapped),
		"associated_data": base64.StdEncoding.EncodeToString(aad)}, &out)
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(out.Data.Plaintext)
}

// --- AWS KMS ------------------------------------------------------------------------------------------------------

// AWSKMS wraps data keys with an AWS KMS key (Encrypt / Decrypt, the associated data as encryption context).
// Requests are signed with the credentials of Creds, else with those AWSCredentialSource finds in the environment.
type AWSKMS struct {
	KeyID    string // key ARN or alias ARN
	Region   string
	Endpoint string // default https://kms.<region>.amazonaws.com
	Creds    func() (AWSCredentials, error)
	Client   *http.Client
	Now      func() time.Time

	source *AWSCredentialSource // used without Creds; nil: the process's
}

// AWSCredentials sign requests (SigV4).
type AWSCredentials struct{ AccessKeyID, SecretAccessKey, SessionToken string }

// AWSCredentialSource finds the credentials of the installation's AWS identity, from the first of:
//
//	AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY (with AWS_SESSION_TOKEN)
//	AWS_WEB_IDENTITY_TOKEN_FILE and AWS_ROLE_ARN: a role assumed with the token (IAM roles for service accounts)
//	AWS_CONTAINER_CREDENTIALS_FULL_URI: the container credentials endpoint (EKS Pod Identity)
//
// Temporary credentials are kept until five minutes before they expire, and the token files are read again each time.
type AWSCredentialSource struct {
	Getenv func(string) string // nil: the process's environment
	Client *http.Client
	Now    func() time.Time

	cache tokenCache[AWSCredentials]
}

// processAWSCredentials is what the keys of a running maturad share.
var processAWSCredentials = &AWSCredentialSource{}

// credentialsMargin is how long before they expire temporary credentials are replaced.
const credentialsMargin = 5 * time.Minute

// Credentials returns credentials that are valid now.
func (s *AWSCredentialSource) Credentials(ctx context.Context) (AWSCredentials, error) {
	env := s.Getenv
	if env == nil {
		env = os.Getenv
	}
	static := AWSCredentials{AccessKeyID: env("AWS_ACCESS_KEY_ID"), SecretAccessKey: env("AWS_SECRET_ACCESS_KEY"),
		SessionToken: env("AWS_SESSION_TOKEN")}
	if static.AccessKeyID != "" && static.SecretAccessKey != "" {
		return static, nil
	}
	var fetch func(context.Context, func(string) string) (AWSCredentials, time.Time, error)
	switch {
	case env("AWS_WEB_IDENTITY_TOKEN_FILE") != "" && env("AWS_ROLE_ARN") != "":
		fetch = s.webIdentity
	case env("AWS_CONTAINER_CREDENTIALS_FULL_URI") != "":
		fetch = s.container
	default:
		return AWSCredentials{}, errors.New("AWS KMS needs credentials: AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, " +
			"or AWS_WEB_IDENTITY_TOKEN_FILE and AWS_ROLE_ARN (IAM roles for service accounts), or " +
			"AWS_CONTAINER_CREDENTIALS_FULL_URI (EKS Pod Identity)")
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return s.cache.get(ctx, now, credentialsMargin, func(ctx context.Context) (c AWSCredentials, expires time.Time, err error) {
		err = retried(ctx, func() error {
			c, expires, err = fetch(ctx, env)
			return err
		})
		if err == nil && (c.AccessKeyID == "" || c.SecretAccessKey == "") {
			err = errors.New("AWS credentials: no access key in the answer")
		}
		if err == nil && expires.IsZero() {
			expires = now().Add(3 * credentialsMargin)
		}
		return c, expires, err
	})
}

// stsEndpoint is the regional STS endpoint of the installation's region, else the global one. A key's own region does
// not choose it: a tenant names that.
func stsEndpoint(env func(string) string) string {
	if e := env("AWS_ENDPOINT_URL_STS"); e != "" {
		return strings.TrimRight(e, "/") + "/"
	}
	region := orDefault(env("AWS_REGION"), orDefault(env("AWS_DEFAULT_REGION"), env("MATURA_AWS_REGION")))
	switch {
	case region == "":
		return "https://sts.amazonaws.com/"
	case strings.HasPrefix(region, "cn-"):
		return "https://sts." + region + ".amazonaws.com.cn/"
	}
	return "https://sts." + region + ".amazonaws.com/"
}

// webIdentity assumes the role with the token (AssumeRoleWithWebIdentity, which is not signed).
func (s *AWSCredentialSource) webIdentity(ctx context.Context,
	env func(string) string) (AWSCredentials, time.Time, error) {
	var none AWSCredentials
	token, err := readTokenFile("AWS_WEB_IDENTITY_TOKEN_FILE", env("AWS_WEB_IDENTITY_TOKEN_FILE"))
	if err != nil {
		return none, time.Time{}, err
	}
	form := url.Values{"Action": {"AssumeRoleWithWebIdentity"}, "Version": {"2011-06-15"},
		"RoleArn": {env("AWS_ROLE_ARN")}, "RoleSessionName": {orDefault(env("AWS_ROLE_SESSION_NAME"), "maturad")},
		"WebIdentityToken": {token}}
	req, err := http.NewRequest(http.MethodPost, stsEndpoint(env), strings.NewReader(form.Encode()))
	if err != nil {
		return none, time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body, status, err := send(ctx, credentialClient(s.Client), "aws sts", req)
	if err != nil {
		return none, time.Time{}, err
	}
	var out struct {
		Credentials struct {
			AccessKeyID     string `xml:"AccessKeyId"`
			SecretAccessKey string `xml:"SecretAccessKey"`
			SessionToken    string `xml:"SessionToken"`
			Expiration      string `xml:"Expiration"`
		} `xml:"AssumeRoleWithWebIdentityResult>Credentials"`
	}
	if err := xml.Unmarshal(body, &out); err != nil {
		return none, time.Time{}, &ProviderError{Provider: "aws sts", Status: status,
			Body: "unexpected answer: " + err.Error()}
	}
	c := out.Credentials
	expires, err := expiry(c.Expiration)
	return AWSCredentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken},
		expires, err
}

// podCredentialHosts are the addresses besides this machine that AWS serves container credentials on over http.
var podCredentialHosts = []string{"169.254.170.2", "169.254.170.23", "fd00:ec2::23"}

// container asks the container credentials endpoint.
func (s *AWSCredentialSource) container(ctx context.Context,
	env func(string) string) (AWSCredentials, time.Time, error) {
	var none AWSCredentials
	u, err := url.Parse(env("AWS_CONTAINER_CREDENTIALS_FULL_URI"))
	if err != nil {
		return none, time.Time{}, fmt.Errorf("AWS_CONTAINER_CREDENTIALS_FULL_URI: %w", err)
	}
	local := u.Hostname() == "localhost"
	if a, err := netip.ParseAddr(u.Hostname()); err == nil {
		local = a.IsLoopback() || slices.Contains(podCredentialHosts, a.String())
	}
	if u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && local)) {
		return none, time.Time{}, errors.New("AWS_CONTAINER_CREDENTIALS_FULL_URI must be an https URL, or an http URL " +
			"of this machine or of the container credentials agent: the request carries a token")
	}
	token := env("AWS_CONTAINER_AUTHORIZATION_TOKEN")
	if f := env("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE"); f != "" {
		if token, err = readTokenFile("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", f); err != nil {
			return none, time.Time{}, err
		}
	}
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return none, time.Time{}, err
	}
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	client := credentialClient(s.Client)
	if local {
		client = nodeClient(s.Client)
	}
	var out struct {
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		Token           string `json:"Token"`
		Expiration      string `json:"Expiration"`
	}
	if err := callJSON(ctx, client, "aws container credentials", req, &out); err != nil {
		return none, time.Time{}, err
	}
	expires, err := expiry(out.Expiration)
	return AWSCredentials{AccessKeyID: out.AccessKeyID, SecretAccessKey: out.SecretAccessKey, SessionToken: out.Token},
		expires, err
}

func expiry(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("AWS credentials: the expiry %q is not a time", s)
	}
	return t, nil
}

func (k *AWSKMS) ID() string { return "awskms:" + k.KeyID }

func (k *AWSKMS) endpoint() string {
	if k.Endpoint != "" {
		return strings.TrimRight(k.Endpoint, "/")
	}
	return "https://kms." + k.Region + ".amazonaws.com"
}

func (k *AWSKMS) credentials(ctx context.Context) (AWSCredentials, error) {
	switch {
	case k.Creds != nil:
		return k.Creds()
	case k.source != nil:
		return k.source.Credentials(ctx)
	}
	return processAWSCredentials.Credentials(ctx)
}

func (k *AWSKMS) call(ctx context.Context, target string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	now := time.Now
	if k.Now != nil {
		now = k.Now
	}
	return retried(ctx, func() error {
		c, err := k.credentials(ctx)
		if err != nil { // the source has made its own attempts
			return &ProviderError{Provider: "awskms", Body: err.Error()}
		}
		req, err := http.NewRequest(http.MethodPost, k.endpoint()+"/", bytes.NewReader(b))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-amz-json-1.1")
		req.Header.Set("X-Amz-Target", "TrentService."+target)
		signV4(req, b, c, k.Region, "kms", now().UTC())
		return callJSON(ctx, k.Client, "awskms", req, out)
	})
}

func (k *AWSKMS) context(aad []byte) map[string]string {
	return map[string]string{"matura": string(aad)}
}

func (k *AWSKMS) Wrap(ctx context.Context, dataKey, aad []byte) ([]byte, error) {
	var out struct{ CiphertextBlob string }
	if err := k.call(ctx, "Encrypt", map[string]any{"KeyId": k.KeyID, "Plaintext": base64.StdEncoding.EncodeToString(dataKey),
		"EncryptionContext": k.context(aad)}, &out); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(out.CiphertextBlob)
}

func (k *AWSKMS) Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error) {
	var out struct{ Plaintext string }
	if err := k.call(ctx, "Decrypt", map[string]any{"KeyId": k.KeyID, "CiphertextBlob": base64.StdEncoding.EncodeToString(wrapped),
		"EncryptionContext": k.context(aad)}, &out); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(out.Plaintext)
}

// signV4 signs req with AWS Signature Version 4.
func signV4(req *http.Request, body []byte, c AWSCredentials, region, service string, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	date := now.Format("20060102")
	payload := sha256.Sum256(body)
	req.Header.Set("X-Amz-Date", amzDate)
	if c.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", c.SessionToken)
	}
	req.Header.Set("Host", req.URL.Host)
	names := []string{}
	for h := range req.Header {
		names = append(names, strings.ToLower(h))
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, h := range names {
		v := strings.TrimSpace(req.Header.Get(h))
		if h == "host" {
			v = req.URL.Host
		}
		canonHeaders.WriteString(h + ":" + v + "\n")
	}
	signed := strings.Join(names, ";")
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonical := strings.Join([]string{req.Method, path, req.URL.RawQuery, canonHeaders.String(), signed,
		hex.EncodeToString(payload[:])}, "\n")
	scope := date + "/" + region + "/" + service + "/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	key := hmacSHA256([]byte("AWS4"+c.SecretAccessKey), date)
	key = hmacSHA256(key, region)
	key = hmacSHA256(key, service)
	key = hmacSHA256(key, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(key, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.AccessKeyID+"/"+scope+", SignedHeaders="+signed+
		", Signature="+sig)
}

func hmacSHA256(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

// --- bearer tokens for Google Cloud and Azure ---------------------------------------------------------------------

// TokenSource gives an OAuth access token for a cloud API.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// StaticToken is a fixed token (tests, or a token a sidecar refreshes into the environment).
type StaticToken string

func (t StaticToken) Token(context.Context) (string, error) { return string(t), nil }

// MetadataToken reads a token from a cloud metadata service and caches it until shortly before it expires: Google's
// (URL .../service-accounts/default/token, header Metadata-Flavor: Google) or Azure's managed identity (IMDS,
// header Metadata: true).
type MetadataToken struct {
	URL    string
	Header [2]string
	Client *http.Client // nil: one that uses no proxy and follows no redirect
	Now    func() time.Time

	cache tokenCache[string]
}

// GoogleMetadataToken is the token of the VM's or pod's Google service account.
func GoogleMetadataToken() *MetadataToken {
	return &MetadataToken{URL: "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token",
		Header: [2]string{"Metadata-Flavor", "Google"}}
}

// AzureMetadataToken is a managed identity's token for Key Vault.
func AzureMetadataToken() *MetadataToken {
	return &MetadataToken{URL: "http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&resource=" +
		url.QueryEscape("https://vault.azure.net"), Header: [2]string{"Metadata", "true"}}
}

func (m *MetadataToken) Token(ctx context.Context) (string, error) {
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	return m.cache.get(ctx, now, time.Minute, func(ctx context.Context) (string, time.Time, error) {
		var out oauthToken
		asked := now()
		if err := retried(ctx, func() error {
			req, err := http.NewRequest(http.MethodGet, m.URL, nil)
			if err != nil {
				return err
			}
			req.Header.Set(m.Header[0], m.Header[1])
			return callJSON(ctx, nodeClient(m.Client), "metadata", req, &out)
		}); err != nil {
			return "", time.Time{}, err
		}
		if out.AccessToken == "" {
			return "", time.Time{}, errors.New("metadata: no access token in the answer")
		}
		return out.AccessToken, asked.Add(out.lifetime()), nil
	})
}

// oauthToken is a token endpoint's answer.
type oauthToken struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   any    `json:"expires_in"` // a number (Google, Entra ID) or a string (Azure IMDS)
}

func (t oauthToken) lifetime() time.Duration {
	secs := 300.0
	switch v := t.ExpiresIn.(type) {
	case float64:
		secs = v
	case string:
		fmt.Sscan(v, &secs)
	}
	return time.Duration(secs) * time.Second
}

// AzureWorkloadToken is a Key Vault token of an Azure workload identity: the pod's service account token, read from
// the file again each time, is exchanged at the Entra ID token endpoint.
type AzureWorkloadToken struct {
	TokenFile string // AZURE_FEDERATED_TOKEN_FILE
	ClientID  string // AZURE_CLIENT_ID
	TenantID  string // AZURE_TENANT_ID
	Authority string // AZURE_AUTHORITY_HOST; default https://login.microsoftonline.com/
	Client    *http.Client
	Now       func() time.Time

	cache tokenCache[string]
}

func (a *AzureWorkloadToken) Token(ctx context.Context) (string, error) {
	now := time.Now
	if a.Now != nil {
		now = a.Now
	}
	return a.cache.get(ctx, now, time.Minute, func(ctx context.Context) (string, time.Time, error) {
		assertion, err := readTokenFile("AZURE_FEDERATED_TOKEN_FILE", a.TokenFile)
		if err != nil {
			return "", time.Time{}, err
		}
		u := strings.TrimRight(orDefault(a.Authority, "https://login.microsoftonline.com/"), "/") + "/" +
			url.PathEscape(a.TenantID) + "/oauth2/v2.0/token"
		form := url.Values{"grant_type": {"client_credentials"}, "client_id": {a.ClientID},
			"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
			"client_assertion":      {assertion}, "scope": {"https://vault.azure.net/.default"}}.Encode()
		var out oauthToken
		asked := now()
		if err := retried(ctx, func() error {
			req, err := http.NewRequest(http.MethodPost, u, strings.NewReader(form))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return callJSON(ctx, credentialClient(a.Client), "azure token", req, &out)
		}); err != nil {
			return "", time.Time{}, err
		}
		if out.AccessToken == "" {
			return "", time.Time{}, errors.New("azure token: no access token in the answer")
		}
		return out.AccessToken, asked.Add(out.lifetime()), nil
	})
}

// azureIdentity is the installation's own Azure identity: its workload identity where the environment names one, else
// the managed identity the metadata service gives.
func azureIdentity(env func(string) string) TokenSource {
	file, client, tenant := env("AZURE_FEDERATED_TOKEN_FILE"), env("AZURE_CLIENT_ID"), env("AZURE_TENANT_ID")
	if file != "" && client != "" && tenant != "" {
		return &AzureWorkloadToken{TokenFile: file, ClientID: client, TenantID: tenant, Authority: env("AZURE_AUTHORITY_HOST")}
	}
	return AzureMetadataToken()
}

// The cloud identities tenants' keys are reached with, shared so that their tokens are kept.
var (
	processGoogleToken = sync.OnceValue(func() TokenSource { return GoogleMetadataToken() })
	processAzureToken  = sync.OnceValue(func() TokenSource { return azureIdentity(os.Getenv) })
)

// --- Google Cloud KMS ---------------------------------------------------------------------------------------------

// GCPKMS wraps data keys with a Cloud KMS symmetric key (encrypt / decrypt with additionalAuthenticatedData).
type GCPKMS struct {
	Key      string // projects/<p>/locations/<l>/keyRings/<r>/cryptoKeys/<k>
	Endpoint string // default https://cloudkms.googleapis.com
	Tokens   TokenSource
	Client   *http.Client
}

func (g *GCPKMS) ID() string { return "gcpkms:" + g.Key }

func (g *GCPKMS) call(ctx context.Context, op string, body, out any) error {
	tok, err := g.Tokens.Token(ctx)
	if err != nil {
		return &ProviderError{Provider: "gcpkms", Body: "no access token: " + err.Error()}
	}
	return retried(ctx, func() error {
		req, err := jsonRequest(http.MethodPost, strings.TrimRight(orDefault(g.Endpoint,
			"https://cloudkms.googleapis.com"), "/")+"/v1/"+g.Key+":"+op, body)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return callJSON(ctx, g.Client, "gcpkms", req, out)
	})
}

func (g *GCPKMS) Wrap(ctx context.Context, dataKey, aad []byte) ([]byte, error) {
	var out struct {
		Ciphertext string `json:"ciphertext"`
	}
	if err := g.call(ctx, "encrypt", map[string]string{"plaintext": base64.StdEncoding.EncodeToString(dataKey),
		"additionalAuthenticatedData": base64.StdEncoding.EncodeToString(aad)}, &out); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(out.Ciphertext)
}

func (g *GCPKMS) Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error) {
	var out struct {
		Plaintext string `json:"plaintext"`
	}
	if err := g.call(ctx, "decrypt", map[string]string{"ciphertext": base64.StdEncoding.EncodeToString(wrapped),
		"additionalAuthenticatedData": base64.StdEncoding.EncodeToString(aad)}, &out); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(out.Plaintext)
}

// --- Azure Key Vault ----------------------------------------------------------------------------------------------

// AzureKeyVault wraps data keys with a Key Vault (or Managed HSM) RSA key (wrapkey / unwrapkey, RSA-OAEP-256).
// Key Vault's wrap takes no associated data, so a hash of it is wrapped with the data key and checked on unwrap.
type AzureKeyVault struct {
	KeyURL string // https://<vault>.vault.azure.net/keys/<name>/<version>
	Tokens TokenSource
	Client *http.Client
}

func (a *AzureKeyVault) ID() string { return "azurekv:" + a.KeyURL }

func (a *AzureKeyVault) call(ctx context.Context, op string, value []byte) ([]byte, error) {
	tok, err := a.Tokens.Token(ctx)
	if err != nil {
		return nil, &ProviderError{Provider: "azurekv", Body: "no access token: " + err.Error()}
	}
	var out struct {
		Value string `json:"value"`
	}
	if err := retried(ctx, func() error {
		req, err := jsonRequest(http.MethodPost, strings.TrimRight(a.KeyURL, "/")+"/"+op+"?api-version=7.4",
			map[string]string{"alg": "RSA-OAEP-256", "value": base64.RawURLEncoding.EncodeToString(value)})
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return callJSON(ctx, a.Client, "azurekv", req, &out)
	}); err != nil {
		return nil, err
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(out.Value, "="))
}

func (a *AzureKeyVault) Wrap(ctx context.Context, dataKey, aad []byte) ([]byte, error) {
	return a.call(ctx, "wrapkey", bindAAD(dataKey, aad))
}

func (a *AzureKeyVault) Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error) {
	plain, err := a.call(ctx, "unwrapkey", wrapped)
	if err != nil {
		return nil, err
	}
	return checkAAD(plain, aad)
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
