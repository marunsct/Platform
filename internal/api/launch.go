// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// Launch with the organisation already chosen (docs/review/2026-12-03-launch-with-organisation.md). The launcher's
// tile opens GET /v1/launch?t=<ticket>; the ticket, signed by maturad for the person, the sid of the token that asked,
// the app's client and the organisation, is the only proof the route takes: no cookie, no bearer token. A good ticket
// records the organisation for that sign-in session and client (store.RecordLaunch) and sends the browser to the
// app's launch address from the stored manifest; Keycloak's chooser then uses the record instead of asking. The
// record grants nothing: token-context decides at every token and never reads it.

const (
	// launchTicketTTL is how long a ticket opens an app. The portal reads the launcher again whenever it is shown.
	launchTicketTTL = 10 * time.Minute
	// maxLaunchTicket bounds the ticket read from an address.
	maxLaunchTicket = 2048
	// maxSessionID bounds a Keycloak session id (sid) taken from a token or the extension.
	maxSessionID = 255
	// launchKeysFresh is how long a replica signs with the keys it read; launchKeysRetry how soon it reads them again
	// for a ticket signed by a key it does not know.
	launchKeysFresh = 5 * time.Minute
	launchKeysRetry = 10 * time.Second
	// launchMAC separates the tickets' signatures from anything else a launch key could sign.
	launchMAC = "matura-launch-v1."
)

// launchTicket is what a ticket says. It is signed, not encrypted: it holds ids only.
type launchTicket struct {
	Key     uuid.UUID `json:"k"` // the launch key that signed it
	User    uuid.UUID `json:"u"`
	Session string    `json:"s"` // the Keycloak sign-in session (sid) of the token the launcher was asked with
	Client  string    `json:"c"` // the app's client id
	Tenant  uuid.UUID `json:"t"`
	Expires int64     `json:"e"` // Unix seconds
	Nonce   string    `json:"n"` // a ticket opens an app once
}

// launchKeyCache holds the launch keys this replica read, newest first.
type launchKeyCache struct {
	mu     sync.Mutex
	keys   []store.LaunchKey
	loaded time.Time
}

// launchKeyring returns the launch keys, read again when they are older than launchKeysFresh, or when stale is true
// and they were not read in the last launchKeysRetry.
func (s *Server) launchKeyring(ctx context.Context, stale bool) ([]store.LaunchKey, error) {
	c := &s.launchKeys
	c.mu.Lock()
	defer c.mu.Unlock()
	age := time.Since(c.loaded)
	if len(c.keys) > 0 && age < launchKeysFresh && (!stale || age < launchKeysRetry) {
		return c.keys, nil
	}
	if s.keys == nil {
		return nil, errors.New("no key manager for launch keys")
	}
	keys, err := s.store.LaunchKeys(ctx, s.keys)
	if err != nil {
		return c.keys, err
	}
	c.keys, c.loaded = keys, time.Now()
	return keys, nil
}

func launchSignature(key []byte, payload string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(launchMAC + payload))
	return m.Sum(nil)
}

// signLaunchTicket returns the ticket as it goes in an address: base64url(payload) "." base64url(HMAC-SHA256).
func (s *Server) signLaunchTicket(ctx context.Context, t launchTicket) (string, error) {
	keys, err := s.launchKeyring(ctx, false)
	if err != nil || len(keys) == 0 {
		return "", errors.Join(errors.New("no launch key"), err)
	}
	nonce := make([]byte, 18)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	t.Key, t.Nonce = keys[0].ID, base64.RawURLEncoding.EncodeToString(nonce)
	raw, err := json.Marshal(t)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + base64.RawURLEncoding.EncodeToString(launchSignature(keys[0].Secret, payload)), nil
}

var (
	errLaunchTicketInvalid = errors.New("launch ticket not valid") // unreadable, or not signed by a launch key
	errLaunchTicketExpired = errors.New("launch ticket expired")   // signed, but too old: the portal asks again
)

// readLaunchTicket checks a ticket's signature and expiry. An expired ticket comes back with errLaunchTicketExpired.
func (s *Server) readLaunchTicket(ctx context.Context, raw string) (launchTicket, error) {
	var t launchTicket
	payload, sig, ok := strings.Cut(raw, ".")
	if !ok || len(raw) > maxLaunchTicket || strings.Contains(sig, ".") {
		return t, errLaunchTicketInvalid
	}
	body, err1 := base64.RawURLEncoding.DecodeString(payload)
	mac, err2 := base64.RawURLEncoding.DecodeString(sig)
	if err1 != nil || err2 != nil || len(mac) != sha256.Size {
		return t, errLaunchTicketInvalid
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil || dec.More() || t.Key == uuid.Nil || t.User == uuid.Nil ||
		t.Tenant == uuid.Nil || t.Session == "" || len(t.Session) > maxSessionID || t.Client == "" ||
		len(t.Nonce) < 16 || len(t.Nonce) > 64 {
		return launchTicket{}, errLaunchTicketInvalid
	}
	find := func(stale bool) ([]byte, error) {
		keys, err := s.launchKeyring(ctx, stale)
		for _, k := range keys {
			if k.ID == t.Key {
				return k.Secret, nil
			}
		}
		return nil, err
	}
	key, err := find(false)
	if key == nil && err == nil { // signed by a key newer than this replica read
		key, err = find(true)
	}
	if err != nil {
		return launchTicket{}, err
	}
	if key == nil || !hmac.Equal(mac, launchSignature(key, payload)) {
		return launchTicket{}, errLaunchTicketInvalid
	}
	if time.Now().Unix() >= t.Expires {
		return t, errLaunchTicketExpired
	}
	return t, nil
}

// withLaunchTickets gives each launchable item maturad's launch address with a ticket for the caller, keeping the
// app's own address in AppURL. A token that names no sign-in session (a service account, an agent) gets the app's
// addresses as they are, and so does every caller when no ticket can be signed: the tile then works as before.
func (s *Server) withLaunchTickets(r *http.Request, tid uuid.UUID, items []store.LauncherItem) {
	p := principalFrom(r.Context())
	if p.SessionID == "" || len(p.SessionID) > maxSessionID || !p.isPerson() || p.ServiceAccount || p.UserID == uuid.Nil {
		return
	}
	expires := time.Now().Add(launchTicketTTL).Unix()
	for i := range items {
		it := &items[i]
		if !it.Launchable || it.State != "ready" || it.URL == "" || it.ClientID == "" {
			continue
		}
		ticket, err := s.signLaunchTicket(r.Context(), launchTicket{User: p.UserID, Session: p.SessionID,
			Client: it.ClientID, Tenant: tid, Expires: expires})
		if err != nil {
			s.log.WarnContext(r.Context(), "launch tickets: the launcher gives the apps' own addresses", "err", err)
			return
		}
		it.AppURL, it.URL = it.URL, s.publicBase()+"/v1/launch?t="+ticket
	}
}

// launch is GET /v1/launch?t=<ticket>: it records the ticket's organisation for the person's sign-in session and the
// app's client, then sends the browser to the app's launch address. An expired or used ticket, or one the person may
// no longer use, records nothing and sends the browser to the organisation's page in the portal, which asks again.
func (s *Server) launch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	ctx := r.Context()
	t, err := s.readLaunchTicket(ctx, r.URL.Query().Get("t"))
	switch {
	case errors.Is(err, errLaunchTicketInvalid):
		problem(w, http.StatusBadRequest, "bad-request", "this launch link is not valid: open the app from the portal")
		return
	case errors.Is(err, errLaunchTicketExpired):
		app := ""
		if a, err := s.store.FindApp(ctx, t.Client); err == nil && a.ClientID == t.Client {
			app = a.Slug
		}
		s.launchAgain(w, t.Tenant, app, "expired")
		return
	case err != nil:
		s.fail(w, r, err)
		return
	}
	// a prefetch, a link checker's HEAD: nothing is recorded and the ticket stays unused
	if r.Method != http.MethodGet || isPrefetch(r) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	target, err := s.store.LaunchTarget(ctx, t.User, t.Tenant, t.Client)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if target.Reason != "" {
		s.launchAgain(w, t.Tenant, target.App, target.Reason)
		return
	}
	reason, err := s.store.RecordLaunch(ctx, store.LaunchRecord{UserID: t.User, SessionID: t.Session,
		ClientID: t.Client, TenantID: t.Tenant, Nonce: t.Nonce, Expires: time.Unix(t.Expires, 0)})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if reason != "" {
		s.launchAgain(w, t.Tenant, target.App, reason)
		return
	}
	// the address comes from the stored manifest only, never from the request: no open redirect
	w.Header().Set("Location", target.URL)
	w.WriteHeader(http.StatusSeeOther)
}

// launchAgain sends the browser to the organisation's page in the portal, which shows the app to open with one click
// (a fresh ticket), or says why it cannot be opened.
func (s *Server) launchAgain(w http.ResponseWriter, tid uuid.UUID, app, reason string) {
	q := url.Values{"launch": {reason}}
	if app != "" {
		q.Set("open", app)
	}
	w.Header().Set("Location", s.publicBase()+"/portal/t/"+tid.String()+"/?"+q.Encode())
	w.WriteHeader(http.StatusSeeOther)
}

// isPrefetch says the browser only fetches ahead of a click that may never come.
func isPrefetch(r *http.Request) bool {
	for _, h := range []string{"Sec-Purpose", "Purpose", "X-Purpose", "X-Moz"} {
		if strings.Contains(strings.ToLower(r.Header.Get(h)), "prefetch") ||
			strings.Contains(strings.ToLower(r.Header.Get(h)), "preview") {
			return true
		}
	}
	return false
}
