// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturapg"
)

// The shared vectors (docs/contract/test-vectors.json) that every Matura SDK runs.

func TestSignatureVectors(t *testing.T) {
	v := loadVectors(t)
	for _, s := range v.Signatures {
		t.Run(s.Name, func(t *testing.T) {
			err := matura.VerifySignature([]byte(v.Secret), s.Header, []byte(s.Body), time.Unix(s.Now, 0))
			if (err == nil) != s.Valid {
				t.Fatalf("valid = %v, err = %v", s.Valid, err)
			}
			if err != nil && !errors.Is(err, matura.ErrBadSignature) {
				t.Fatalf("err = %v, want matura.ErrBadSignature", err)
			}
		})
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestTokenVectors(t *testing.T) {
	v := loadVectors(t).Tokens
	jwks := v.JWKS
	verifier, err := matura.NewVerifier(matura.VerifierOptions{Issuer: v.Issuer, Audience: v.Audience, JWKS: &jwks,
		Now: func() time.Time { return time.Unix(v.Now, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range v.Cases {
		t.Run(c.Name, func(t *testing.T) {
			p, err := verifier.Verify(context.Background(), c.Token)
			if !c.Valid {
				if !errors.Is(err, matura.ErrInvalidToken) {
					t.Fatalf("err = %v, want matura.ErrInvalidToken", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			w := c.Principal
			got := []any{p.UserID, p.TenantID, p.TenantSlug, p.WorkspaceID, p.TenantRoles, p.Roles, p.Permissions,
				p.Email, p.PlacementMode}
			want := []any{w.UserID, deref(w.TenantID), deref(w.TenantSlug), deref(w.WorkspaceID), w.TenantRoles, w.Roles,
				w.Permissions, w.Email, deref(w.PlacementMode)}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("principal = %v, want %v", got, want)
			}
			if p.Kind != w.Kind {
				t.Errorf("kind = %q, want %q", p.Kind, w.Kind)
			}
			switch {
			case w.Actor == nil && p.Actor != nil:
				t.Errorf("actor = %+v, want none", p.Actor)
			case w.Actor != nil && (p.Actor == nil ||
				*p.Actor != (matura.Actor{Sub: w.Actor.Sub, Kind: w.Actor.Kind, ClientID: w.Actor.ClientID})):
				t.Errorf("actor = %+v, want %+v", p.Actor, *w.Actor)
			}
			for perm, ok := range w.Has {
				if p.Has(perm) != ok {
					t.Errorf("Has(%q) = %v", perm, !ok)
				}
			}
		})
	}
}

// A revocation the app only reads from the change feed (no webhook) must stop the token (contract §6, §7).
func TestRevocationFeedVector(t *testing.T) {
	all := loadVectors(t)
	v, r := all.Tokens, all.Revocation
	var token string
	for _, c := range v.Cases {
		if c.Name == r.Token {
			token = c.Token
		}
	}
	if token == "" || len(r.Changes) == 0 {
		t.Fatal("the revocation vector is incomplete")
	}
	pool, _ := contractDB(t)
	ctx := context.Background()
	now := func() time.Time { return time.Unix(v.Now, 0) }
	revs := matura.NewRevocations()
	matura.SetRevocationsClock(revs, now)
	jwks := v.JWKS
	verifier, err := matura.NewVerifier(matura.VerifierOptions{Issuer: v.Issuer, Audience: v.Audience, JWKS: &jwks,
		Now: now, Revocations: revs})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(ctx, token); err != nil {
		t.Fatalf("before the revocation: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/apps/notes/changes" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": r.Changes, "next_cursor": "2", "has_more": false})
	}))
	defer srv.Close()
	c := maturapg.NewContract()
	if err := c.SaveCursor(ctx, pool, "1", ""); err != nil {
		t.Fatal(err)
	}
	s := &maturapg.Sync{Client: matura.NewClient(srv.URL, "notes", "secret"), App: "notes", Contract: c, DB: pool,
		Revocations: revs}
	if _, err := s.CatchUp(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(ctx, token); !errors.Is(err, matura.ErrInvalidToken) {
		t.Fatalf("after the feed delivered the revocation: err = %v, want matura.ErrInvalidToken", err)
	}
}

// What a revocation set loaded from the list refuses: the skew, the window and tokens without iat (contract §2.2).
func TestRevocationVectors(t *testing.T) {
	v := loadVectors(t).Tokens
	var r struct {
		Cases []struct {
			Name  string          `json:"name"`
			Token string          `json:"token"`
			List  json.RawMessage `json:"list"`
			Valid bool            `json:"valid"`
		} `json:"cases"`
	}
	section(t, "revocation", &r)
	if len(r.Cases) == 0 {
		t.Fatal("no cases")
	}
	now := func() time.Time { return time.Unix(v.Now, 0) }
	for _, c := range r.Cases {
		t.Run(c.Name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(c.List)
			}))
			defer srv.Close()
			revs := matura.NewRevocations()
			matura.SetRevocationsClock(revs, now)
			if err := revs.Load(context.Background(), matura.NewClient(srv.URL, "notes", "s"), "notes"); err != nil {
				t.Fatal(err)
			}
			verifier, err := matura.NewVerifier(matura.VerifierOptions{Issuer: v.Issuer, Audience: v.Audience,
				JWKS: &v.JWKS, Now: now, Revocations: revs})
			if err != nil {
				t.Fatal(err)
			}
			_, err = verifier.Verify(context.Background(), c.Token)
			if (err == nil) != c.Valid || (err != nil && !errors.Is(err, matura.ErrInvalidToken)) {
				t.Errorf("Verify: valid = %v, err = %v", c.Valid, err)
			}
			if _, err = verifier.VerifyClaims(context.Background(), c.Token); (err == nil) != c.Valid {
				t.Errorf("VerifyClaims: valid = %v, err = %v", c.Valid, err)
			}
		})
	}
}

// Tokens with perms_ref: what the principal and the permission guard make of them.
func TestPermsRefVectors(t *testing.T) {
	v := loadVectors(t).Tokens
	var r struct {
		RolePermissions map[string][]string `json:"role_permissions"`
		Unconfigured    struct {
			Status int    `json:"status"`
			Detail string `json:"detail"`
		} `json:"unconfigured"`
		Cases []struct {
			Name        string   `json:"name"`
			Token       string   `json:"token"`
			Permissions []string `json:"permissions"`
		} `json:"cases"`
	}
	section(t, "perms_ref", &r)
	if len(r.Cases) == 0 {
		t.Fatal("no cases")
	}
	var source error
	get := func(token string, perms matura.RolePermissions) *httptest.ResponseRecorder {
		t.Helper()
		verifier, err := matura.NewVerifier(matura.VerifierOptions{Issuer: v.Issuer, Audience: v.Audience, JWKS: &v.JWKS,
			Now: func() time.Time { return time.Unix(v.Now, 0) }, RolePermissions: perms})
		if err != nil {
			t.Fatal(err)
		}
		h := matura.Middleware(verifier)(matura.RequirePermission("note.read")(http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				p, _ := matura.PrincipalFrom(r.Context())
				_ = json.NewEncoder(w).Encode(map[string]any{"permissions": p.Permissions, "ref": p.PermsRef})
			})))
		req := httptest.NewRequest(http.MethodGet, "/notes", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	table := func(_ context.Context, roles []string) ([]string, error) {
		var out []string
		for _, role := range roles {
			out = append(out, r.RolePermissions[role]...)
		}
		return out, source
	}
	for _, c := range r.Cases {
		t.Run(c.Name, func(t *testing.T) {
			w := get(c.Token, table)
			if len(c.Permissions) == 0 {
				if w.Code != http.StatusForbidden {
					t.Fatalf("%d %s, want 403", w.Code, w.Body)
				}
				return
			}
			var got struct {
				Permissions []string
				Ref         string
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Ref != "" ||
				!reflect.DeepEqual(got.Permissions, c.Permissions) {
				t.Fatalf("%d %s, want %v", w.Code, w.Body, c.Permissions)
			}
		})
	}
	w := get(r.Cases[0].Token, nil)
	if w.Code != r.Unconfigured.Status || !strings.Contains(w.Body.String(), r.Unconfigured.Detail) {
		t.Errorf("without RolePermissions: %d %s", w.Code, w.Body)
	}
	source = errors.New("db.internal: connection refused")
	w = get(r.Cases[0].Token, table)
	if w.Code != 503 || w.Header().Get("Retry-After") == "" || strings.Contains(w.Body.String(), "db.internal") {
		t.Errorf("while the roles cannot be read: %d %v %s", w.Code, w.Header(), w.Body)
	}
}

// Events refused before anything is written.
func TestInvalidEventVectors(t *testing.T) {
	var v struct {
		Cases []struct {
			Name  string        `json:"name"`
			Event *matura.Event `json:"event"`
		} `json:"cases"`
	}
	section(t, "invalid_events", &v)
	if len(v.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range v.Cases {
		t.Run(c.Name, func(t *testing.T) {
			if _, err := matura.EventStatements(c.Event); !errors.Is(err, matura.ErrInvalidEvent) {
				t.Fatalf("err = %v, want matura.ErrInvalidEvent", err)
			}
		})
	}
}

type fieldVectors struct {
	App  string `json:"app"`
	Keys []struct {
		Plaintext []byte `json:"plaintext"`
		Wrapped   []byte `json:"wrapped"`
	} `json:"keys"`
	Cases []struct {
		Name      string `json:"name"`
		Tenant    string `json:"tenant"`
		AAD       string `json:"aad"`
		Plaintext []byte `json:"plaintext"`
		Value     string `json:"value"`
		Valid     bool   `json:"valid"`
	} `json:"cases"`
}

func section(t *testing.T, name string, out any) {
	t.Helper()
	var all map[string]json.RawMessage
	if err := json.Unmarshal(repoFile(t, "docs/contract/test-vectors.json"), &all); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(all[name], out); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// Field encryption: the values every SDK writes and reads.
func TestFieldVectors(t *testing.T) {
	var v fieldVectors
	section(t, "fields", &v)
	// maturad's data-key endpoints with the vectors' keys: it issues the first and unwraps any of them
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/data-keys") {
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(v.Keys[0])
			return
		}
		var in struct{ Wrapped []byte }
		_ = json.NewDecoder(r.Body).Decode(&in)
		for _, k := range v.Keys {
			if bytes.Equal(k.Wrapped, in.Wrapped) {
				_ = json.NewEncoder(w).Encode(map[string]any{"plaintext": k.Plaintext})
				return
			}
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
	}))
	defer srv.Close()
	ctx := context.Background()
	cipher := func() *matura.FieldCipher {
		return &matura.FieldCipher{Client: matura.NewClient(srv.URL, v.App, "s"), App: v.App}
	}
	if len(v.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range v.Cases {
		t.Run(c.Name, func(t *testing.T) {
			got, err := cipher().Decrypt(ctx, c.Tenant, c.Value, []byte(c.AAD))
			if !c.Valid {
				if err == nil {
					t.Fatalf("opened %q", got)
				}
				return
			}
			if err != nil || !bytes.Equal(got, c.Plaintext) {
				t.Fatalf("%q, %v", got, err)
			}
			// and what this SDK writes for the same place has the same form and opens again
			sealed, err := cipher().Encrypt(ctx, c.Tenant, c.Plaintext, []byte(c.AAD))
			if err != nil {
				t.Fatal(err)
			}
			parts := strings.Split(sealed, ":")
			if len(parts) != 3 || parts[0] != "mfe1" ||
				parts[1] != base64.RawURLEncoding.EncodeToString(v.Keys[0].Wrapped) ||
				len(parts[2]) != base64.RawURLEncoding.EncodedLen(12+len(c.Plaintext)+16) {
				t.Fatalf("sealed = %q", sealed)
			}
			if got, err := cipher().Decrypt(ctx, c.Tenant, sealed, []byte(c.AAD)); err != nil ||
				!bytes.Equal(got, c.Plaintext) {
				t.Fatalf("%q, %v", got, err)
			}
		})
	}
}

// Entitlements, usage and quotas: what each call sends, and what it makes of the answer.
func TestQuotaVectors(t *testing.T) {
	var v struct {
		App    string `json:"app"`
		Tenant string `json:"tenant"`
		Calls  []struct {
			Name    string          `json:"name"`
			Call    string          `json:"call"`
			Args    json.RawMessage `json:"args"`
			Request struct {
				Method string `json:"method"`
				Path   string `json:"path"`
				Body   any    `json:"body"`
			} `json:"request"`
			Status   int             `json:"status"`
			Response json.RawMessage `json:"response"`
			Result   json.RawMessage `json:"result"`
		} `json:"calls"`
	}
	section(t, "quota", &v)
	ctx := context.Background()
	// same compares two values as JSON.
	same := func(t *testing.T, what string, got any, want []byte) {
		t.Helper()
		raw, _ := json.Marshal(got)
		var a, b any
		_ = json.Unmarshal(raw, &a)
		if err := json.Unmarshal(want, &b); err != nil || !reflect.DeepEqual(a, b) {
			t.Errorf("%s:\n got %s\nwant %s", what, raw, want)
		}
	}
	for _, c := range v.Calls {
		t.Run(c.Name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if r.Method != c.Request.Method || r.URL.Path != c.Request.Path || !reflect.DeepEqual(body, c.Request.Body) {
					t.Errorf("request %s %s %v, want %s %s %v", r.Method, r.URL.Path, body, c.Request.Method,
						c.Request.Path, c.Request.Body)
				}
				w.WriteHeader(c.Status)
				_, _ = w.Write(c.Response)
			}))
			defer srv.Close()
			client := matura.NewClient(srv.URL, v.App, "s")
			switch c.Call {
			case "entitlements":
				got, err := client.Entitlements(ctx, v.App, v.Tenant)
				if err != nil || !got.Has("export") || got.Has("sso") || got.Has("unknown") {
					t.Fatal(got, err)
				}
				same(t, "entitlements", got, c.Response)
			case "record_usage":
				var args struct{ Events []matura.Usage }
				if err := json.Unmarshal(c.Args, &args); err != nil {
					t.Fatal(err)
				}
				got, err := client.RecordUsage(ctx, v.App, v.Tenant, args.Events)
				if err != nil {
					t.Fatal(err)
				}
				same(t, "results", got, c.Result)
			case "consume_quota":
				var u matura.Usage
				if err := json.Unmarshal(c.Args, &u); err != nil {
					t.Fatal(err)
				}
				q, err := client.ConsumeQuota(ctx, v.App, v.Tenant, u)
				if err != nil {
					t.Fatal(err)
				}
				same(t, "quota", map[string]any{"allowed": q.Allowed, "used": q.Used, "limit": q.Limit,
					"remaining": q.Remaining, "duplicate": q.Duplicate}, c.Result)
			default:
				t.Fatalf("unknown call %q", c.Call)
			}
		})
	}
}

// What an error makes of an answer.
func TestProblemVectors(t *testing.T) {
	var v struct {
		Cases []struct {
			Name       string            `json:"name"`
			Status     int               `json:"status"`
			Headers    map[string]string `json:"headers"`
			Body       string            `json:"body"`
			Problem    string            `json:"problem"`
			Detail     string            `json:"detail"`
			RetryAfter *int              `json:"retry_after"`
		} `json:"cases"`
	}
	section(t, "problems", &v)
	for _, c := range v.Cases {
		t.Run(c.Name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for k, h := range c.Headers {
					w.Header().Set(k, h)
				}
				w.WriteHeader(c.Status)
				_, _ = w.Write([]byte(c.Body))
			}))
			defer srv.Close()
			client := matura.NewClient(srv.URL, "notes", "s")
			client.MaxRetries = -1
			_, err := client.Snapshot(context.Background(), "notes", "")
			var api *matura.APIError
			if !errors.As(err, &api) {
				t.Fatal(err)
			}
			var after time.Duration
			if c.RetryAfter != nil {
				after = time.Duration(*c.RetryAfter) * time.Second
			}
			got := []any{api.Status, api.Problem, api.Detail, api.RetryAfter}
			if want := []any{c.Status, c.Problem, c.Detail, after}; !reflect.DeepEqual(got, want) {
				t.Fatalf("%v, want %v", got, want)
			}
		})
	}
}
