// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// eventually waits for what a refresh in the background does.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not within five seconds: %s", what)
		}
	}
}

// hangingSTS answers the first request with credentials for an hour and keeps the later ones waiting.
func hangingSTS(t *testing.T, c *clock) (src *AWSCredentialSource, asked *atomic.Int32) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	write(t, file, "jwt")
	asked = new(atomic.Int32)
	release := make(chan struct{})
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) > 1 {
			_ = r.ParseForm() // read, so that the server notices when the client goes away
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		fmt.Fprintf(w, `<R><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>AKID</AccessKeyId>
			<SecretAccessKey>sk</SecretAccessKey><SessionToken>s</SessionToken><Expiration>%s</Expiration></Credentials>
			</AssumeRoleWithWebIdentityResult></R>`, c.Now().Add(time.Hour).Format(time.RFC3339))
	}))
	t.Cleanup(func() { close(release); sts.CloseClientConnections(); sts.Close() })
	return &AWSCredentialSource{Now: c.Now, Getenv: env(map[string]string{"AWS_WEB_IDENTITY_TOKEN_FILE": file,
		"AWS_ROLE_ARN": "arn:aws:iam::1:role/matura", "AWS_ENDPOINT_URL_STS": sts.URL})}, asked
}

// TestARefreshHoldsUpNoCall: while the credentials held are valid every call uses them at once, though the service
// that gives the next ones does not answer, and one request at a time asks it.
func TestARefreshHoldsUpNoCall(t *testing.T) {
	c := newClock()
	src, asked := hangingSTS(t, c)
	kms := httptest.NewServer(&kmsStub{})
	defer kms.Close()
	k := &AWSKMS{KeyID: "k", Region: "eu-west-1", Endpoint: kms.URL, source: src}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := k.Wrap(ctx, []byte("k"), nil); err != nil {
		t.Fatal(err)
	}
	c.add(56 * time.Minute) // within five minutes of the expiry
	start := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for range 50 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			_, err := k.Wrap(ctx, []byte("k"), nil)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a call failed while valid credentials were held: %v", err)
		}
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("50 calls took %s", took)
	}
	eventually(t, "the refresh asks", func() bool { return asked.Load() == 2 })
}

// TestExpiredCredentialsWaitAsLongAsTheCaller: with nothing valid held, a call waits for the fetch under way, but no
// longer than its own request.
func TestExpiredCredentialsWaitAsLongAsTheCaller(t *testing.T) {
	c := newClock()
	src, asked := hangingSTS(t, c)
	if _, err := src.Credentials(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.add(2 * time.Hour)
	var wg sync.WaitGroup
	for _, limit := range []time.Duration{50, 150, 300, 400} {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), limit*time.Millisecond)
			defer cancel()
			start := time.Now()
			_, err := src.Credentials(ctx)
			if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took > (limit+250)*time.Millisecond {
				t.Errorf("a caller with %d ms: %v after %s", limit, err, took)
			}
		})
	}
	wg.Wait()
	if n := asked.Load(); n != 2 {
		t.Errorf("asked %d times, want the first fetch and one for all four callers", n)
	}
}

// TestACallerWhoGivesUpDoesNotEndTheFetch: the token still arrives for the callers after it.
func TestACallerWhoGivesUpDoesNotEndTheFetch(t *testing.T) {
	var cache tokenCache[string]
	release := make(chan struct{})
	fetch := func(ctx context.Context) (string, time.Time, error) {
		select {
		case <-release:
			return "token", time.Time{}, nil
		case <-ctx.Done():
			return "", time.Time{}, ctx.Err()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cache.get(ctx, time.Now, time.Minute, fetch); !errors.Is(err, context.Canceled) {
		t.Fatalf("a caller who gave up: %v", err)
	}
	close(release)
	got, err := cache.get(context.Background(), time.Now, time.Minute, func(context.Context) (string, time.Time, error) {
		return "", time.Time{}, errors.New("asked again")
	})
	if err != nil || got != "token" {
		t.Fatalf("%q %v, want the token of the fetch under way", got, err)
	}
}

// TestMetadataTokenIsKeptWhileValid: a metadata service that fails does not cost the token still held, and an answer
// without a token is an error.
func TestMetadataTokenIsKeptWhileValid(t *testing.T) {
	quickRetries(t)
	c := newClock()
	var asked atomic.Int32
	answer := atomic.Value{}
	answer.Store(`{"access_token":"one","expires_in":3600}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		if a := answer.Load().(string); a != "" {
			fmt.Fprint(w, a)
			return
		}
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	defer srv.Close()
	m := &MetadataToken{URL: srv.URL, Header: [2]string{"Metadata", "true"}, Now: c.Now}
	get := func() (string, error) { return m.Token(context.Background()) }
	if tok, err := get(); err != nil || tok != "one" {
		t.Fatalf("%q %v", tok, err)
	}
	answer.Store("")
	c.add(3600*time.Second - 30*time.Second)
	if tok, err := get(); err != nil || tok != "one" {
		t.Fatalf("in its last minute, with the service down: %q %v", tok, err)
	}
	eventually(t, "the refresh gives up", func() bool { return asked.Load() == 5 })
	c.add(time.Minute)
	answer.Store(`{"expires_in":3600}`)
	eventually(t, "an answer without a token is an error", func() bool {
		tok, err := get()
		if err == nil {
			t.Fatalf("an answer without a token gave %q", tok)
		}
		return strings.Contains(err.Error(), "no access token")
	})
}

// TestMetadataTokenUsesNoProxy: the metadata service is this node's own; a proxy would answer for another machine.
// The proxy settings of a process are read once, so the request is made in one of its own.
func TestMetadataTokenUsesNoProxy(t *testing.T) {
	if os.Getenv("MATURA_TEST_METADATA_CHILD") != "" {
		m := GoogleMetadataToken()
		m.URL = "http://metadata.invalid/token"
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if tok, err := m.Token(ctx); err == nil {
			t.Errorf("a token %q from the proxy", tok)
		}
		return
	}
	var seen atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		seen.Add(1)
		fmt.Fprint(w, `{"access_token":"the proxy's","expires_in":3600}`)
	}))
	defer proxy.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMetadataTokenUsesNoProxy$")
	cmd.Env = append(os.Environ(), "MATURA_TEST_METADATA_CHILD=1", "HTTP_PROXY="+proxy.URL, "http_proxy="+proxy.URL,
		"NO_PROXY=", "no_proxy=")
	if out, err := cmd.CombinedOutput(); err != nil || seen.Load() != 0 {
		t.Fatalf("the proxy was asked %d times: %v\n%s", seen.Load(), err, out)
	}
}

// TestKeyServiceErrorsAreShort: what a key service, which may be an organisation's own, answers with an error reaches
// the log as one short line.
func TestKeyServiceErrorsAreShort(t *testing.T) {
	body := strings.Repeat("no\r\n\x1b[31m\u2028é\xff", 1<<20/16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	_, err := (&Transit{Addr: srv.URL, Token: "t"}).Wrap(context.Background(), []byte("k"), nil)
	if err == nil {
		t.Fatal("no error")
	}
	s := err.Error()
	if len(s) >= 600 || strings.ContainsAny(s, "\r\n\x1b\u2028\ufffd") || !strings.Contains(s, "HTTP 403: no") ||
		!strings.Contains(s, "bytes cut)") {
		t.Fatalf("%d bytes: %.700q", len(s), s)
	}
	if got := brief([]byte(" permission denied\n")); got != "permission denied" {
		t.Errorf("a short answer: %q", got)
	}
}
