// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"context"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/events"
	"github.com/marunsct/Platform/internal/store"
)

// leaks switches deliberate contract violations on in the sample app.
type leaks struct {
	listIgnoresTenant bool
	noPermissionCheck bool
	anyAudience       bool
	audienceAsText    bool // takes aud only when it is one string
	anyAudienceList   bool // looks at aud only when it is one string
	anyTokenType      bool
	anyIssuer         bool
	acceptBadWebhooks bool
	readIgnoresTenant bool

	acceptNone           bool   // takes unsigned tokens
	acceptHS256          string // takes HS256 tokens keyed with the issuer's public key: "pem" or "modulus"
	ignoreSignature      bool   // reads RS256 tokens without verifying them
	ignoreNotBefore      bool
	tenantOptional       bool
	readNoPermission     bool
	updateAnyTenant      bool
	updateRefusesButDoes bool // answers 404 to another tenant after changing the record
	deleteAnyTenant      bool
	keepsRemovedMembers  bool
	acceptsFutureEvents  bool // takes a signature however far in the future its time is
	appliesOldVersions   bool // takes a membership event older than the one it already applied

	// the cross-organisation probes
	trustOrgOn          []string // verbs (list, read, update, delete) that take the organisation from X-Org-Id or ?org_id
	trustBodyOrg        bool     // create takes the organisation from the body's tenant_id
	personCache         bool     // the organisation of a person is the first one the app saw them in
	errorEchoesOwner    bool     // a refusal names the organisation that owns the record
	searchAnyTenant     bool
	exportAnyTenant     bool
	noExpiryOnWrite     bool // update and delete take tokens that expired up to a day ago
	removalHitsAll      bool // a removed member is removed from every organisation
	sequentialIDs       bool
	keepsSuspended      bool
	suspensionHitsAll   bool
	keepsRevoked        bool
	slowRevocation      bool // the revocation takes three seconds to apply
	taskCreateAnyParent bool // tasks: create under another organisation's project
	taskListAnyParent   bool // tasks: list of a project of another organisation
	taskByIDOnly        bool // tasks: a task is found by its id alone

	// the deletion probe
	deletingIgnored   bool // tenant.deleting is answered 2xx and nothing is deleted
	deletingWipesAll  bool // tenant.deleting deletes every organisation's records
	deletedSilent     bool // the records go, :deleted is never called
	deletedReportsRow bool // :deleted reports rows left
	refusesDeleting   bool // the deleted organisation is turned away afterwards (409), so nothing can be listed
}

type note struct {
	ID, TenantID, Title string
}

// notesApp is a small third-party app written only against the contract: it reads the issuer's JWKS over HTTP,
// verifies iss, aud and exp, checks perms, keeps notes per tid and verifies webhook signatures.
type notesApp struct {
	issuer, audience string
	secret           []byte
	leak             leaks

	mu             sync.Mutex
	notes          []note
	inbox          map[string]bool
	jwks           map[string]*rsa.PublicKey
	events         []string         // types applied
	gone           map[string]bool  // "tenant/user" of the removed members
	memberVersions map[string]int64 // "tenant/user": the version of the last membership event applied
	goneEverywhere map[string]bool  // users removed from every organisation

	subTenant   map[string]string    // the first organisation each person was seen in
	suspended   map[string]bool      // tenant ids
	revokedAt   map[string]time.Time // user id: not_before of the revocation, in unix seconds as a time
	revokedSeen map[string]time.Time // user id: when the app heard of it
	nextID      int
	projects    []project
	tasks       []task

	// where :deleted goes (the kit's stand-in for Matura), and the app's slug and credentials for it
	maturaURL, slug string
}

type appClaims struct {
	jwt.RegisteredClaims
	ignoreNbf bool
	Typ       string   `json:"typ"`
	TenantID  string   `json:"tid"`
	Perms     []string `json:"perms"`
}

// GetNotBefore lets a leaky app forget nbf.
func (c appClaims) GetNotBefore() (*jwt.NumericDate, error) {
	if c.ignoreNbf {
		return nil, nil
	}
	return c.RegisteredClaims.NotBefore, nil
}

// verifyToken is the app's token check, with the mistakes it was told to make.
func (a *notesApp) verifyToken(raw string, c *appClaims, opts []jwt.ParserOption) error {
	unverified, _, err := jwt.NewParser().ParseUnverified(raw, &appClaims{})
	if err != nil {
		return err
	}
	alg, _ := unverified.Header["alg"].(string)
	c.ignoreNbf = a.leak.ignoreNotBefore
	if a.leak.acceptNone && strings.EqualFold(alg, "none") || a.leak.ignoreSignature && alg == "RS256" {
		if _, _, err := jwt.NewParser().ParseUnverified(raw, c); err != nil {
			return err
		}
		return jwt.NewValidator(opts...).Validate(c)
	}
	methods, keys := []string{"RS256"}, jwt.Keyfunc(a.keyfunc)
	if a.leak.acceptHS256 != "" && alg == "HS256" {
		methods = []string{"HS256"}
		keys = func(t *jwt.Token) (any, error) {
			k, err := a.keyfunc(t)
			if err != nil {
				return nil, err
			}
			pub := k.(*rsa.PublicKey)
			if a.leak.acceptHS256 == "modulus" {
				return pub.N.Bytes(), nil
			}
			der, err := x509.MarshalPKIXPublicKey(pub)
			return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), err
		}
	}
	_, err = jwt.ParseWithClaims(raw, c, keys, append(opts, jwt.WithValidMethods(methods))...)
	return err
}

func (a *notesApp) keyfunc(t *jwt.Token) (any, error) {
	kid, _ := t.Header["kid"].(string)
	a.mu.Lock()
	k := a.jwks[kid]
	a.mu.Unlock()
	if k != nil {
		return k, nil
	}
	resp, err := http.Get(a.issuer + "/protocol/openid-connect/certs")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var set struct {
		Keys []struct{ Kid, N, E string } `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&set); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, jk := range set.Keys {
		n, err1 := base64.RawURLEncoding.DecodeString(jk.N)
		e, err2 := base64.RawURLEncoding.DecodeString(jk.E)
		if err1 != nil || err2 != nil {
			continue
		}
		a.jwks[jk.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if k := a.jwks[kid]; k != nil {
		return k, nil
	}
	return nil, errors.New("unknown kid")
}

func (a *notesApp) auth(w http.ResponseWriter, r *http.Request, perm string) (*appClaims, bool) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, false
	}
	leeway := 30 * time.Second
	if a.leak.noExpiryOnWrite && (r.Method == http.MethodPatch || r.Method == http.MethodDelete) {
		leeway = 24 * time.Hour
	}
	opts := []jwt.ParserOption{jwt.WithExpirationRequired(), jwt.WithLeeway(leeway)}
	if !a.leak.anyIssuer {
		opts = append(opts, jwt.WithIssuer(a.issuer))
	}
	if !a.leak.anyAudience {
		opts = append(opts, jwt.WithAudience(a.audience))
	}
	var c, said appClaims
	if a.leak.anyAudienceList {
		if _, _, err := jwt.NewParser().ParseUnverified(raw, &said); err == nil && len(said.Audience) > 1 {
			opts = opts[:len(opts)-1]
		}
	}
	if err := a.verifyToken(raw, &c, opts); err != nil || (a.leak.audienceAsText && len(c.Audience) != 1) || (!a.leak.tenantOptional && c.TenantID == "") ||
		(!a.leak.anyTokenType && c.Typ != "Bearer") { // an access token, not an ID token (contract §2.1)
		w.WriteHeader(http.StatusUnauthorized)
		return nil, false
	}
	a.mu.Lock()
	removed := a.gone[c.TenantID+"/"+c.Subject] || a.goneEverywhere[c.Subject]
	suspended := a.suspended[c.TenantID] || (a.leak.suspensionHitsAll && len(a.suspended) > 0)
	nb, revoked := a.revokedAt[c.Subject]
	if revoked && a.leak.slowRevocation && time.Since(a.revokedSeen[c.Subject]) < 3*time.Second {
		revoked = false
	}
	a.mu.Unlock()
	if removed && !a.leak.keepsRemovedMembers {
		w.WriteHeader(http.StatusForbidden)
		return nil, false
	}
	if suspended && !a.leak.keepsSuspended {
		w.WriteHeader(http.StatusConflict)
		return nil, false
	}
	if revoked && !a.leak.keepsRevoked && c.IssuedAt != nil && !c.IssuedAt.Time.After(nb) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, false
	}
	if perm == "note.read" && r.PathValue("id") != "" && a.leak.readNoPermission {
		return &c, true
	}
	if !a.leak.noPermissionCheck && !slices.Contains(c.Perms, perm) && !slices.Contains(c.Perms, "*") {
		w.WriteHeader(http.StatusForbidden)
		return nil, false
	}
	return &c, true
}

// effective is the organisation a call acts for: the token's, with the mistakes the app was told to make.
func (a *notesApp) effective(r *http.Request, c *appClaims, verb string) string {
	t := c.TenantID
	if a.leak.personCache {
		a.mu.Lock()
		if first, ok := a.subTenant[c.Subject]; ok {
			t = first
		} else {
			a.subTenant[c.Subject] = t
		}
		a.mu.Unlock()
	}
	if slices.Contains(a.leak.trustOrgOn, verb) {
		if h := r.Header.Get("X-Org-Id"); h != "" {
			t = h
		} else if q := r.URL.Query().Get("org_id"); q != "" {
			t = q
		}
	}
	return t
}

// refuse answers another organisation's record: 404, with the owner's name when the app was told to leak it.
func (a *notesApp) refuse(w http.ResponseWriter, owner string) {
	w.WriteHeader(http.StatusNotFound)
	if a.leak.errorEchoesOwner {
		_, _ = io.WriteString(w, `{"error":"not yours: it belongs to organisation `+owner+`"}`)
	}
}

func (a *notesApp) newID() string {
	if a.leak.sequentialIDs {
		a.nextID++
		return strconv.Itoa(a.nextID)
	}
	return uuid.NewString()
}

func newNotesApp(issuer, audience, secret string, leak leaks) *notesApp {
	return &notesApp{issuer: issuer, audience: audience, secret: []byte(secret), leak: leak, inbox: map[string]bool{},
		jwks: map[string]*rsa.PublicKey{}, gone: map[string]bool{}, memberVersions: map[string]int64{}, goneEverywhere: map[string]bool{},
		subTenant: map[string]string{}, suspended: map[string]bool{}, revokedAt: map[string]time.Time{},
		revokedSeen: map[string]time.Time{}}
}

func (a *notesApp) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("POST /api/notes", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.auth(w, r, "note.write")
		if !ok {
			return
		}
		var in struct {
			Title    string
			TenantID string `json:"tenant_id"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		owner := c.TenantID
		if a.leak.trustBodyOrg && in.TenantID != "" {
			owner = in.TenantID
		}
		a.mu.Lock()
		n := note{ID: a.newID(), TenantID: owner, Title: in.Title}
		a.notes = append(a.notes, n)
		a.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"id": n.ID, "title": n.Title}})
	})
	// titles of the caller's notes that hold q (every note's when it is empty)
	finder := func(leaky bool, perm string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			c, ok := a.auth(w, r, perm)
			if !ok {
				return
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			out := []note{}
			for _, n := range a.notes {
				if strings.Contains(n.Title, r.URL.Query().Get("q")) && (leaky || n.TenantID == c.TenantID) {
					out = append(out, n)
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		}
	}
	mux.HandleFunc("GET /api/notes/search", finder(a.leak.searchAnyTenant, "note.read"))
	mux.HandleFunc("GET /api/notes/export", finder(a.leak.exportAnyTenant, "note.read"))
	mux.HandleFunc("GET /api/notes", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.auth(w, r, "note.read")
		if !ok {
			return
		}
		tenant := a.effective(r, c, "list")
		a.mu.Lock()
		out := []note{}
		for _, n := range a.notes {
			if a.leak.listIgnoresTenant || n.TenantID == tenant {
				out = append(out, n)
			}
		}
		a.mu.Unlock()
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /api/notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.auth(w, r, "note.read")
		if !ok {
			return
		}
		tenant := a.effective(r, c, "read")
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, n := range a.notes {
			if n.ID != r.PathValue("id") {
				continue
			}
			if a.leak.readIgnoresTenant || n.TenantID == tenant {
				_ = json.NewEncoder(w).Encode(n)
			} else {
				a.refuse(w, n.TenantID)
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	// write changes or removes the caller's note; change returns the notes left
	write := func(verb string, anyTenant bool, change func(r *http.Request, i int)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			c, ok := a.auth(w, r, "note.write")
			if !ok {
				return
			}
			tenant := a.effective(r, c, verb)
			a.mu.Lock()
			defer a.mu.Unlock()
			for i, n := range a.notes {
				if n.ID != r.PathValue("id") {
					continue
				}
				own := n.TenantID == tenant
				if own || anyTenant {
					change(r, i)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if a.leak.updateRefusesButDoes && r.Method == http.MethodPatch {
					change(r, i)
				}
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}
	mux.HandleFunc("PATCH /api/notes/{id}", write("update", a.leak.updateAnyTenant, func(r *http.Request, i int) {
		var in struct{ Title string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		a.notes[i].Title = in.Title
	}))
	mux.HandleFunc("DELETE /api/notes/{id}", write("delete", a.leak.deleteAnyTenant, func(_ *http.Request, i int) {
		a.notes = slices.Delete(a.notes, i, i+1)
	}))
	a.nestedRoutes(mux)
	mux.HandleFunc("POST /matura/events", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !a.leak.acceptBadWebhooks && !verify(a.secret, r.Header.Get("Matura-Signature"), body, time.Now(), a.leak.acceptsFutureEvents) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var ev struct {
			ID, Type string
			Data     struct {
				Version    int64 `json:"version"`
				Membership struct {
					TenantID string `json:"tenant_id"`
					UserID   string `json:"user_id"`
				} `json:"membership"`
				Tenant struct {
					ID string `json:"id"`
				} `json:"tenant"`
				Revocation struct {
					UserID    string `json:"user_id"`
					NotBefore string `json:"not_before"`
				} `json:"revocation"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &ev) != nil || ev.ID == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if !a.inbox[ev.ID] {
			a.inbox[ev.ID] = true
			a.events = append(a.events, ev.Type)
			switch ev.Type {
			case "matura.membership.added", "matura.membership.removed":
				m := ev.Data.Membership
				who := m.TenantID + "/" + m.UserID
				if ev.Data.Version <= a.memberVersions[who] && !a.leak.appliesOldVersions {
					break // the version rule: an older change that arrives late changes nothing
				}
				a.memberVersions[who] = ev.Data.Version
				a.gone[who] = ev.Type == "matura.membership.removed"
				if a.leak.removalHitsAll && a.gone[who] {
					a.goneEverywhere[m.UserID] = true
				}
			case "matura.tenant.suspended":
				a.suspended[ev.Data.Tenant.ID] = true
			case "matura.tenant.deleting":
				a.deleting(ev.Data.Tenant.ID)
			case "matura.revocation.created":
				if nb, err := time.Parse(time.RFC3339, ev.Data.Revocation.NotBefore); err == nil {
					a.revokedAt[ev.Data.Revocation.UserID] = nb
					a.revokedSeen[ev.Data.Revocation.UserID] = time.Now()
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// verify follows contract §10.2.
func verify(secret []byte, header string, body []byte, now time.Time, anyFuture bool) bool {
	var t, v1 string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(part, "=")
		switch k {
		case "t":
			t = v
		case "v1":
			v1 = v
		}
	}
	ts, err := strconv.ParseInt(t, 10, 64)
	age := now.Sub(time.Unix(ts, 0))
	if err != nil || age > 300*time.Second || (age < -300*time.Second && !anyFuture) {
		return false
	}
	got, err := hex.DecodeString(v1)
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(t + "." + string(body)))
	return hmac.Equal(got, m.Sum(nil))
}

const notesManifest = `{
  "slug": "notes",
  "permissions": [{"name": "note.read"}, {"name": "note.write"}],
  "roles": [{"name": "editor", "permissions": ["note.read", "note.write"]}],
  "default_role": "editor",
  "conformance": {
    "webhook_path": "/matura/events",
    "enforces_membership": true,
    "enforces_suspension": true,
    "enforces_revocation": true,
    "revocation_bound_seconds": 2,
    "resources": [{
      "name": "notes",
      "create": {"method": "POST", "path": "/api/notes", "body": {"title": "conformance {{marker}}"}, "permission": "note.write"},
      "list":   {"method": "GET",  "path": "/api/notes", "permission": "note.read"},
      "read":   {"method": "GET",  "path": "/api/notes/{id}", "permission": "note.read"},
      "update": {"path": "/api/notes/{id}", "body": {"title": "conformance {{marker}}"}, "permission": "note.write"},
      "delete": {"path": "/api/notes/{id}", "permission": "note.write"},
      "search": {"path": "/api/notes/search?q={{marker}}", "permission": "note.read"},
      "export": {"path": "/api/notes/export", "permission": "note.read"}
    }]
  }
}`

func runAgainst(t *testing.T, leak leaks, manifest string) (Report, *notesApp) {
	t.Helper()
	iss, err := StartIssuer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = iss.Close() })
	m, err := ParseManifest([]byte(manifest))
	if err != nil {
		t.Fatal(err)
	}
	secret := GenerateSecret()
	app := newNotesApp(iss.URL(), m.Audience(), secret, leak)
	srv := httptest.NewServer(app.routes())
	t.Cleanup(srv.Close)
	ctx := context.Background()
	if err := WaitForApp(ctx, srv.URL, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{App: srv.URL, Manifest: m, Issuer: iss, WebhookSecret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return c.Run(ctx), app
}

func TestHonestAppPasses(t *testing.T) {
	rep, app := runAgainst(t, leaks{}, notesManifest)
	if !rep.OK || rep.Skipped != 0 {
		var sb strings.Builder
		rep.WriteText(&sb)
		t.Fatalf("honest app should pass every check:\n%s", sb.String())
	}
	if rep.Passed != 53 {
		t.Errorf("passed = %d, want 53", rep.Passed)
	}
	// 2 tenants × 5 seed events + valid event + the removed member's 3, their removal and the late older event; the person in both tenants (user,
	// 2 memberships, 2 grants) and their removal from B; a suspended tenant's 5 and its suspension; the revoked person's 3
	// and the revocation. The duplicate and the refused ones are not applied.
	if len(app.events) != 32 {
		t.Errorf("applied %d events, want 32: %v", len(app.events), app.events)
	}
	if !slices.Contains(app.events, "matura.grant.added") || !slices.Contains(app.events, "matura.tenant.created") {
		t.Errorf("seed events missing: %v", app.events)
	}
}

func TestLeakyAppsFailTheirChecks(t *testing.T) {
	cases := []struct {
		name string
		leak leaks
		want []string
	}{
		// a leak the probes meet too: the same flaw is found from more than one side
		{"list ignores tenant", leaks{listIgnoresTenant: true}, []string{"isolation/notes/list-other",
			"probe/notes/swapped-tenant-list", "probe/notes/body-organisation", "probe/notes/member-of-both"}},
		{"no permission check", leaks{noPermissionCheck: true},
			[]string{"perm/notes/create", "perm/notes/list", "perm/notes/read"}},
		{"any audience", leaks{anyAudience: true}, []string{"auth/notes/wrong-audience", "auth/notes/wrong-audience-list"}},
		{"aud compared as text", leaks{audienceAsText: true}, []string{"auth/notes/audience-list"}},
		{"any list of audiences", leaks{anyAudienceList: true}, []string{"auth/notes/wrong-audience-list"}},
		{"any token type", leaks{anyTokenType: true}, []string{"auth/notes/id-token"}},
		{"any issuer", leaks{anyIssuer: true}, []string{"auth/notes/other-issuer"}},
		{"accepts bad webhooks", leaks{acceptBadWebhooks: true},
			[]string{"events/changed-body", "events/stale-timestamp", "events/future-timestamp", "events/other-secret", "events/unsigned"}},
		{"accepts signatures dated in the future", leaks{acceptsFutureEvents: true}, []string{"events/future-timestamp"}},
		{"applies older versions", leaks{appliesOldVersions: true}, []string{"events/stale-version"}},
		{"read ignores tenant", leaks{readIgnoresTenant: true}, []string{"isolation/notes/read-other",
			"probe/notes/swapped-tenant-read", "probe/notes/member-of-both"}},
		{"accept-none", leaks{acceptNone: true}, []string{"auth/notes/alg-none"}},
		{"accept-hs256 with the PEM", leaks{acceptHS256: "pem"}, []string{"auth/notes/alg-hs256-public-key"}},
		{"accept-hs256 with the modulus", leaks{acceptHS256: "modulus"}, []string{"auth/notes/alg-hs256-public-key"}},
		{"signature not verified", leaks{ignoreSignature: true},
			[]string{"auth/notes/unknown-key", "auth/notes/tampered-payload"}},
		{"nbf ignored", leaks{ignoreNotBefore: true}, []string{"auth/notes/not-yet-valid"}},
		{"tenant optional", leaks{tenantOptional: true}, []string{"auth/notes/no-tenant"}},
		{"read without permission", leaks{readNoPermission: true}, []string{"perm/notes/read"}},
		{"update-any-tenant", leaks{updateAnyTenant: true},
			[]string{"isolation/notes/update-other", "probe/notes/swapped-tenant-update"}},
		{"update refused but done", leaks{updateRefusesButDoes: true},
			[]string{"isolation/notes/update-other", "probe/notes/swapped-tenant-update"}},
		{"delete-any-tenant", leaks{deleteAnyTenant: true},
			[]string{"isolation/notes/delete-other", "probe/notes/swapped-tenant-delete"}},
		{"removed members kept", leaks{keepsRemovedMembers: true},
			[]string{"events/membership-removed", "probe/membership-removed-from-one"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep, _ := runAgainst(t, tc.leak, notesManifest)
			if rep.OK {
				t.Fatal("report is OK for a leaky app")
			}
			if got := rep.Failures(); !slices.Equal(got, tc.want) {
				var sb strings.Builder
				rep.WriteText(&sb)
				t.Fatalf("failures = %v, want %v\n%s", got, tc.want, sb.String())
			}
		})
	}
}

// Without the manifest's word for it, nothing is expected of a removed member's token: the check is skipped.
func TestMembershipIsOptIn(t *testing.T) {
	rep, app := runAgainst(t, leaks{keepsRemovedMembers: true},
		strings.Replace(notesManifest, `"enforces_membership": true,`, "", 1))
	if !rep.OK || rep.Skipped != 3 || slices.Contains(app.events, "matura.membership.removed") {
		t.Fatalf("ok=%v skipped=%d events=%v", rep.OK, rep.Skipped, app.events)
	}
}

// An update or delete path that the app does not serve answers another tenant 404 too: the owner's own call shows it.
func TestWrongWritePathFails(t *testing.T) {
	manifest := strings.Replace(notesManifest, `"delete": {"path": "/api/notes/{id}"`,
		`"delete": {"path": "/api/nothing/{id}"`, 1)
	rep, _ := runAgainst(t, leaks{}, manifest)
	// the expired-token probe tries the same wrong path and is told 404, not 401
	if got := rep.Failures(); !slices.Equal(got, []string{"isolation/notes/delete-own", "probe/notes/expired-token"}) {
		t.Fatalf("failures = %v", got)
	}
}

func TestUnreachableAppFailsWithoutPanicking(t *testing.T) {
	iss, err := StartIssuer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer iss.Close()
	m, err := ParseManifest([]byte(notesManifest))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c, err := New(Config{App: url, Manifest: m, Issuer: iss, WebhookSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	rep := c.Run(context.Background())
	if rep.OK || rep.Passed != 0 {
		t.Fatalf("unreachable app: ok=%v passed=%d\n%s", rep.OK, rep.Passed, text(rep))
	}
	if err := WaitForApp(context.Background(), url, 600*time.Millisecond); err == nil {
		t.Fatal("WaitForApp succeeded against a closed server")
	}
}

func TestNoWebhookPathSkipsEventChecks(t *testing.T) {
	manifest := strings.Replace(notesManifest, `"webhook_path": "/matura/events",`, "", 1)
	manifest = strings.NewReplacer(`"enforces_membership": true,`, "", `"enforces_suspension": true,`, "",
		`"enforces_revocation": true,`, "", `"revocation_bound_seconds": 2,`, "").Replace(manifest)
	rep, app := runAgainst(t, leaks{acceptBadWebhooks: true}, manifest)
	if !rep.OK || rep.Skipped != 2 || len(app.events) != 0 {
		t.Fatalf("ok=%v skipped=%d events=%d", rep.OK, rep.Skipped, len(app.events))
	}
}

func TestReportJSON(t *testing.T) {
	rep, _ := runAgainst(t, leaks{readIgnoresTenant: true}, notesManifest)
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		OK     bool `json:"ok"`
		Failed int  `json:"failed"`
		Checks []struct {
			ID, Group, Status, Reason string
		} `json:"checks"`
	}
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.OK || back.Failed != 3 || len(back.Checks) != 53 {
		t.Fatalf("report JSON: %s", b)
	}
	for _, c := range back.Checks {
		if c.ID == "" || c.Group == "" || c.Reason == "" || strings.Contains(c.Reason, "\n") {
			t.Errorf("bad check %+v", c)
		}
	}
}

func TestTokenClaims(t *testing.T) {
	iss, err := StartIssuer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer iss.Close()
	m, _ := ParseManifest([]byte(notesManifest))
	c, err := New(Config{App: "http://127.0.0.1:1", Manifest: m, Issuer: iss, WebhookSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	// The discovery document and JWKS are served where an OIDC library looks for them.
	resp, err := http.Get(iss.URL() + "/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	var disc map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&disc)
	resp.Body.Close()
	if disc["issuer"] != iss.URL() || disc["jwks_uri"] != iss.JWKSURL() {
		t.Fatalf("discovery: %v", disc)
	}
	app := &notesApp{issuer: iss.URL(), jwks: map[string]*rsa.PublicKey{}}
	var claims jwt.MapClaims
	if _, err := jwt.ParseWithClaims(c.token(c.a, c.perms), &claims, app.keyfunc,
		jwt.WithIssuer(iss.URL()), jwt.WithAudience("notes")); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"typ", "iss", "aud", "azp", "sub", "iat", "exp", "email", "email_verified", "name", "tid",
		"tenant", "wid", "troles", "roles", "perms", "ver", "pmode"} {
		if _, ok := claims[k]; !ok {
			t.Errorf("claim %s missing", k)
		}
	}
	if fmt.Sprint(claims["perms"]) != "[note.read note.write]" || fmt.Sprint(claims["roles"]) != "[editor]" {
		t.Errorf("perms %v roles %v", claims["perms"], claims["roles"])
	}
	if _, err := uuid.Parse(claims["sub"].(string)); err != nil {
		t.Errorf("sub is not a uuid: %v", claims["sub"])
	}
	if _, err := jwt.Parse(mustSign(t, iss.SignUnknown, c.claims(c.a, nil)), app.keyfunc); err == nil {
		t.Error("a token signed by the unknown key verified")
	}
}

func mustSign(t *testing.T, f func(jwt.MapClaims) (string, error), c jwt.MapClaims) string {
	t.Helper()
	s, err := f(c)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSignMatchesMaturad(t *testing.T) {
	body := []byte(`{"id":"evt_1"}`)
	at := time.Unix(1792140300, 0)
	if got, want := Sign("whsec_x", at, body), events.Sign([]byte("whsec_x"), at, body); got != want {
		t.Fatalf("Sign = %s, maturad signs %s", got, want)
	}
	if err := events.Verify([]byte("whsec_x"), Sign("whsec_x", at, body), body, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
}

func TestManifest(t *testing.T) {
	dir := t.TempDir()
	yml := filepath.Join(dir, "matura.yaml")
	if err := os.WriteFile(yml, []byte(`slug: notes
client_id: notes-web
conformance:
  resources:
    - name: notes
      create: {path: /api/notes, body: {title: "x {{marker}}"}, permission: note.write}
      list: {path: /api/notes, permission: note.read}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(yml)
	if err != nil {
		t.Fatal(err)
	}
	r := m.Conformance.Resources[0]
	if m.Audience() != "notes-web" || r.Create.Method != "POST" || r.List.Method != "GET" || r.Read != nil ||
		!strings.Contains(string(r.Create.Body), "{{marker}}") {
		t.Fatalf("manifest: %+v", m)
	}
	for _, bad := range []string{
		`{}`,
		`{"slug":"x"}`,
		`{"slug":"x","conformance":{"resources":[{"create":{"path":"/a"},"list":{"path":""}}]}}`,
		`{"slug":"x","conformance":{"resources":[{"create":{"path":"/a"},"list":{"path":"/a"},"read":{"path":"/a/1"}}]}}`,
		`{"slug":"x","conformance":{"webhook_path":"events","resources":[{"create":{"path":"/a"},"list":{"path":"/a"}}]}}`,
		`{"slug":"x","conformance":{"resources":[{"create":{"path":"/a"},"list":{"path":"/a"},"delete":{"path":"/a/1"}}]}}`,
		`{"slug":"x","conformance":{"resources":[{"create":{"path":"/a"},"list":{"path":"/a"},"update":{"path":"/a/{id}","body":{"done":true}}}]}}`,
		`{"slug":"x","conformance":{"enforces_membership":true,"resources":[{"create":{"path":"/a"},"list":{"path":"/a"}}]}}`,
	} {
		if _, err := ParseManifest([]byte(bad)); err == nil {
			t.Errorf("ParseManifest(%s) succeeded", bad)
		}
	}
}

func TestRecordID(t *testing.T) {
	for body, want := range map[string]string{
		`{"id":"abc"}`: "abc", `{"id":42}`: "42", `{"data":{"id":"d1"}}`: "d1", `{"id":null,"data":{"id":7}}`: "7",
	} {
		if got, err := recordID([]byte(body)); err != nil || got != want {
			t.Errorf("recordID(%s) = %q, %v; want %q", body, got, err, want)
		}
	}
	for _, body := range []string{``, `[]`, `{}`, `{"id":""}`} {
		if _, err := recordID([]byte(body)); err == nil {
			t.Errorf("recordID(%s) succeeded", body)
		}
	}
}

// TestRegisteredHash: the kit sends the hash of the manifest as maturad stores it, so that Matura can say whether a run
// was made for the manifest it holds now. A manifest that maturad would store gets one and it equals the store's own
// hash of what it stored; a file that is not a whole manifest gets none and the run goes on.
func TestRegisteredHash(t *testing.T) {
	whole := `{"slug": "notes", "name": "Notes", "auth": {"redirect_uris": ["https://notes.example.test/cb"]},
		"permissions": [{"name": "note.read"}], "tenancy": {"modes": ["shared"], "managers": ["app"]},
		"conformance": {"resources": [{"name": "notes", "create": {"method": "POST", "path": "/n", "permission": "note.read"},
			"list": {"method": "GET", "path": "/n", "permission": "note.read"}}]}}`
	m, err := ParseManifest([]byte(whole))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(m.RegisteredHash, "sha256:") || m.RegisteredHash == m.Hash {
		t.Fatalf("registered %q, file %q", m.RegisteredHash, m.Hash)
	}
	// what maturad stores is the normalised manifest as JSON; reading that back gives the same hash
	var sm store.Manifest
	if err := json.Unmarshal([]byte(whole), &sm); err != nil || sm.Normalize() != nil {
		t.Fatal(err)
	}
	stored, _ := json.Marshal(sm)
	var back store.Manifest
	if err := json.Unmarshal(stored, &back); err != nil || store.ManifestHash(back) != m.RegisteredHash {
		t.Fatalf("the stored form hashes to %q, the kit sent %q (%v)", store.ManifestHash(back), m.RegisteredHash, err)
	}
	ev := Report{Checks: []Result{{ID: "isolation/notes/list-other", Status: Pass}}}.Evidence(m, "", time.Now())
	if ev.Details.RegisteredHash != m.RegisteredHash || ev.Details.ManifestHash != m.Hash {
		t.Fatalf("the evidence carries %q and %q", ev.Details.ManifestHash, ev.Details.RegisteredHash)
	}
	part, err := ParseManifest([]byte(`{"slug": "notes", "conformance": {"resources": [{"name": "n", "create": {"path": "/n"},
		"list": {"path": "/n"}}]}}`))
	if err != nil || part.RegisteredHash != "" {
		t.Fatalf("a partial manifest: %q %v", part.RegisteredHash, err)
	}
}
