// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/events"
	"github.com/marunsct/Platform/internal/secrets"
)

// TestSignAllVerifiesWithEither: a header signed with two secrets verifies with each of them, and with no other.
func TestSignAllVerifiesWithEither(t *testing.T) {
	body, now := []byte(`{"id":"evt_1"}`), time.Now()
	h := events.SignAll([][]byte{[]byte("whsec_new"), []byte("whsec_old")}, now, body)
	if strings.Count(h, ",v1=") != 2 || !strings.HasPrefix(h, "t=") {
		t.Fatalf("header %q", h)
	}
	if !strings.HasPrefix(h, events.Sign([]byte("whsec_new"), now, body)) {
		t.Errorf("the new secret's signature does not come first: %q", h)
	}
	for _, s := range []string{"whsec_new", "whsec_old"} {
		if err := events.Verify([]byte(s), h, body, now); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	if err := events.Verify([]byte("whsec_other"), h, body, now); !errors.Is(err, events.ErrBadSignature) {
		t.Errorf("another secret: %v", err)
	}
}

// recorder keeps every delivery's signature header and body.
type recorder struct {
	mu   sync.Mutex
	sigs []string
	body [][]byte
}

func (rc *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.sigs, rc.body = append(rc.sigs, r.Header.Get("Matura-Signature")), append(rc.body, b)
	w.WriteHeader(http.StatusNoContent)
}

// verifies says, for each delivery since from, whether secret verifies it.
func (rc *recorder) verifies(from int, secret string) []bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	var out []bool
	for i := from; i < len(rc.sigs); i++ {
		out = append(out, events.Verify([]byte(secret), rc.sigs[i], rc.body[i], time.Now()) == nil)
	}
	return out
}

func all(xs []bool, want bool) bool {
	return len(xs) > 0 && !slices.Contains(xs, !want)
}

// TestRelayAfterARotation (D7): while the replaced secret still signs, a receiver holding only the old one and one
// holding only the new one both accept every event; once it has expired, only the new one does.
func TestRelayAfterARotation(t *testing.T) {
	e := newEnv(t)
	rc := &recorder{}
	srv := httptest.NewServer(rc)
	t.Cleanup(srv.Close)
	e.exec(`UPDATE webhook_endpoint SET url = $1`, srv.URL)
	old := e.hook.Secret
	rotated, err := e.st.RotateWebhookSecret(ctx, operator, e.keys, "devflow", e.hook.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Secret == "" || rotated.Secret == old || rotated.PreviousSecretExpiresAt == nil ||
		time.Until(*rotated.PreviousSecretExpiresAt) < 59*time.Minute {
		t.Fatalf("rotated: %+v", rotated)
	}
	e.change("acme")
	e.round()
	if o, n := rc.verifies(0, old), rc.verifies(0, rotated.Secret); !all(o, true) || !all(n, true) {
		t.Fatalf("during the overlap: old secret %v, new secret %v", o, n)
	}
	if strings.Count(rc.sigs[0], "v1=") != 2 {
		t.Errorf("during the overlap: %q", rc.sigs[0])
	}

	// once the old secret has expired, only the new one's holder accepts
	e.exec(`UPDATE webhook_endpoint SET previous_secret_expires_at = now() - interval '1 second'`)
	from := len(rc.sigs)
	e.change("globex")
	e.round()
	if o, n := rc.verifies(from, old), rc.verifies(from, rotated.Secret); !all(o, false) || !all(n, true) {
		t.Fatalf("after the overlap: old secret %v, new secret %v", o, n)
	}
	if strings.Count(rc.sigs[len(rc.sigs)-1], "v1=") != 1 {
		t.Errorf("after the overlap: %q", rc.sigs[len(rc.sigs)-1])
	}
	if h := e.endpoint(); h.PreviousSecretExpiresAt != nil {
		t.Errorf("an expired previous secret is still shown: %v", h.PreviousSecretExpiresAt)
	}
	if n, err := e.st.ForgetReplacedWebhookSecrets(ctx); err != nil || n != 1 {
		t.Errorf("forget: %d %v", n, err)
	}

	// overlap 0 replaces at once; more than 7 days is refused; a rotation is recorded without the secret
	again, err := e.st.RotateWebhookSecret(ctx, operator, e.keys, "devflow", e.hook.ID, 0)
	if err != nil || again.PreviousSecretExpiresAt != nil {
		t.Fatalf("overlap 0: %+v %v", again, err)
	}
	if _, err := e.st.RotateWebhookSecret(ctx, operator, e.keys, "devflow", e.hook.ID, 8*24*time.Hour); err == nil {
		t.Error("an overlap over 7 days was taken")
	}
	var n int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE action = 'app.webhook.secret_rotated'
		AND data::text NOT LIKE '%whsec_%'`).Scan(&n); err != nil || n != 2 {
		t.Errorf("rotations recorded: %d %v", n, err)
	}
}

// countingKeys counts the times a signing secret is opened.
type countingKeys struct {
	secrets.KeyManager
	opens atomic.Int64
}

func (k *countingKeys) Open(ct []byte, aad string) ([]byte, error) {
	k.opens.Add(1)
	return k.KeyManager.Open(ct, aad)
}

// TestRelayIdleEndpointCostsNothing (C11): an endpoint with nothing new is not even looked at, so its secret is never
// opened; a new event opens it once, and further events within the cache's time do not open it again.
func TestRelayIdleEndpointCostsNothing(t *testing.T) {
	e := newEnv(t)
	keys := &countingKeys{KeyManager: e.keys}
	e.relay.Keys = keys
	e.change("acme")
	e.round()
	delivered := len(e.rc.seqs(t))
	if delivered == 0 || keys.opens.Load() != 1 {
		t.Fatalf("first delivery: %d events, %d opens", delivered, keys.opens.Load())
	}
	for range 20 {
		e.due()
		e.round()
	}
	if n := keys.opens.Load(); n != 1 {
		t.Errorf("20 idle rounds opened the secret %d more times", n-1)
	}
	due, err := e.st.DueWebhooks(ctx, nil, 10)
	if err != nil || len(due) != 0 {
		t.Errorf("an idle endpoint is due: %v %v", due, err)
	}
	e.change("globex")
	e.round()
	if got := e.rc.seqs(t); len(got) <= delivered || keys.opens.Load() != 1 {
		t.Errorf("new events: %d delivered, %d opens; want more delivered from the cached secret", len(got),
			keys.opens.Load())
	}
	// without the cache, each delivery with something to send opens it, and an idle one still does not
	uncached := &events.Relay{Store: e.st, Keys: keys, KeyTTL: -1}
	e.change("initech")
	if err := uncached.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if err := uncached.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if n := keys.opens.Load(); n != 2 {
		t.Errorf("uncached: %d opens, want 2", n)
	}
}
