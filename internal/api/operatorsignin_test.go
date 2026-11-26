// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

const signInIssuer = "https://id.example.test/realms/matura"

// jwtServer is maturad verifying tokens as it does in production, so that the claims Keycloak sets decide.
type jwtServer struct {
	t   *testing.T
	srv *httptest.Server
	key *ecdsa.PrivateKey
}

func setupJWT(t *testing.T, opts ...func(*api.Server)) jwtServer {
	t.Helper()
	pool := testdb.New(t)
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	server := api.New(store.New(pool), api.JWTAuthenticator{
		Keyfunc: func(*jwt.Token) (any, error) { return &key.PublicKey, nil }, Issuer: signInIssuer,
		Audience: "matura-api", OperatorRole: "matura-operator"}, secrets.NewRing(local), slog.New(slog.DiscardHandler))
	for _, o := range opts {
		o(server)
	}
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	return jwtServer{t, srv, key}
}

// token signs the claims of an access token; a nil value removes a claim.
func (s jwtServer) token(claims ...map[string]any) string {
	s.t.Helper()
	c := jwt.MapClaims{"iss": signInIssuer, "aud": "matura-api", "typ": "Bearer", "iat": time.Now().Unix(),
		"exp": time.Now().Add(time.Minute).Unix()}
	for _, m := range claims {
		for k, v := range m {
			if v == nil {
				delete(c, k)
			} else {
				c[k] = v
			}
		}
	}
	raw, err := jwt.NewWithClaims(jwt.SigningMethodES256, c).SignedString(s.key)
	if err != nil {
		s.t.Fatal(err)
	}
	return raw
}

func (s jwtServer) call(want int, token, method, path string, body any) map[string]any {
	s.t.Helper()
	got, out := bearer(s.t, s.srv, token, method, path, body)
	if got != want {
		s.t.Fatalf("%s %s: status %d, want %d (%v)", method, path, got, want, out)
	}
	return out
}

var operatorRole = map[string]any{"realm_access": map[string]any{"roles": []string{"matura-operator"}}}

// The claims Keycloak 26.8.2 puts in the tokens of the tests below (measured): a person's has the sign-in session and
// the account's name; a client's service account's has neither a session nor, after an exchange, client_id.
func person(sub uuid.UUID, name string) map[string]any {
	return map[string]any{"sub": sub.String(), "azp": "matura-console", "sid": "s-" + name, "acr": "2",
		"preferred_username": name + "@example.test", "email": name + "@example.test", "email_verified": true}
}

func serviceAccountOf(sub uuid.UUID, client string) map[string]any {
	return map[string]any{"sub": sub.String(), "azp": client, "acr": "1", "client_id": client,
		"preferred_username": "service-account-" + client, "clientHost": "10.0.0.9", "clientAddress": "10.0.0.9"}
}

// TestOperatorServiceAccounts: a client's service account holding the operator role is refused operator access,
// however its client is set up, unless the installation allows it (plan 23 F1).
func TestOperatorServiceAccounts(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused", true: "allowed"}[allowed], func(t *testing.T) {
			s := setupJWT(t, func(s *api.Server) { s.AllowOperatorServiceAccounts(allowed) })
			ana := s.token(person(ids.New(), "ana"), operatorRole)
			s.call(http.StatusOK, ana, "GET", "/admin/v1/stats", nil)
			owner := s.token(person(ids.New(), "owner"))
			tid := s.call(http.StatusCreated, owner, "POST", "/v1/tenants",
				map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)

			bot := ids.New()
			sa := serviceAccountOf(bot, "ci")
			for name, token := range map[string]string{
				"client credentials": s.token(sa, operatorRole),
				// standard token exchange of the service account's own token drops client_id
				"exchanged": s.token(sa, operatorRole, map[string]any{"client_id": nil, "clientHost": nil, "clientAddress": nil}),
				// client_credentials.use_refresh_token opens a session, so there is a sid
				"with a session": s.token(sa, operatorRole, map[string]any{"sid": "s-ci"}),
				// the scopes that name the account removed from the client
				"without a name":    s.token(sa, operatorRole, map[string]any{"sid": "s-ci", "preferred_username": nil, "client_id": nil}),
				"without a session": s.token(person(bot, "bot"), operatorRole, map[string]any{"sid": nil}),
			} {
				if allowed {
					s.call(http.StatusOK, token, "GET", "/admin/v1/stats", nil)
					s.call(http.StatusOK, token, "GET", "/v1/tenants/"+tid, nil)
					if me := s.call(http.StatusOK, token, "GET", "/v1/me", nil); me["operator"] != true {
						t.Errorf("%s: me %v", name, me)
					}
					continue
				}
				for _, c := range []struct {
					method, path string
					body         any
				}{
					{"GET", "/admin/v1/stats", nil},
					{"PUT", "/admin/v1/apps/devflow", manifest},
					{"GET", "/v1/tenants/" + tid, nil},
					{"PATCH", "/v1/tenants/" + tid, map[string]any{"plan": "free"}},
					{"DELETE", "/v1/tenants/" + tid, nil},
					{"GET", "/v1/tenants/" + tid + "/members", nil}, // support access is the operator's too
					{"POST", "/v1/tenants", map[string]any{"slug": "forbot", "name": "B", "owner_email": "x@example.test"}},
				} {
					out := s.call(http.StatusForbidden, token, c.method, c.path, c.body)
					if out["type"] != "https://matura.dev/problems/operator-service-account" {
						t.Errorf("%s: %s %s: %v", name, c.method, c.path, out)
					}
				}
				if me := s.call(http.StatusOK, token, "GET", "/v1/me", nil); me["operator"] != false {
					t.Errorf("%s: me %v", name, me)
				}
				if items := s.call(http.StatusOK, token, "GET", "/v1/tenants", nil)["items"].([]any); len(items) != 0 {
					t.Errorf("%s: sees %v", name, items)
				}
			}

			// the setting never makes an operator of Matura's own agents, or of someone acting for an operator
			for name, token := range map[string]string{
				"agent":   s.token(sa, operatorRole, map[string]any{"kind": "agent", "tid": tid}),
				"service": s.token(sa, operatorRole, map[string]any{"kind": "service", "tid": tid}),
				"delegated": s.token(person(ids.New(), "dee"), operatorRole, map[string]any{"tid": tid, "azp": "agent-1",
					"act": map[string]any{"sub": ids.New().String(), "kind": "agent", "client_id": "agent-1"}}),
			} {
				status, out := bearer(t, s.srv, token, "GET", "/admin/v1/stats", nil)
				if status != http.StatusForbidden {
					t.Errorf("%s: %d %v", name, status, out)
				}
			}
		})
	}
}

// TestRefusedOperatorStaysAMember: an account refused operator access keeps what its membership gives, and is told
// why it gets no more.
func TestRefusedOperatorStaysAMember(t *testing.T) {
	s := setupJWT(t)
	token := s.token(serviceAccountOf(ids.New(), "ci"), operatorRole, map[string]any{"sid": "s-ci"})
	tid := s.call(http.StatusCreated, token, "POST", "/v1/tenants",
		map[string]any{"slug": "own", "name": "Own"})["id"].(string)
	s.call(http.StatusOK, token, "GET", "/v1/tenants/"+tid, nil)
	s.call(http.StatusOK, token, "PATCH", "/v1/tenants/"+tid, map[string]any{"name": "Mine"})
	s.call(http.StatusOK, token, "GET", "/v1/tenants/"+tid+"/members", nil)
	// a plan is the operator's to change, its owner's not
	out := s.call(http.StatusForbidden, token, "PATCH", "/v1/tenants/"+tid, map[string]any{"plan": "free"})
	if out["type"] != "https://matura.dev/problems/operator-service-account" {
		t.Errorf("plan: %v", out)
	}
	// someone without the role is told nothing about it
	other := s.token(person(ids.New(), "pat"))
	out = s.call(http.StatusForbidden, other, "GET", "/admin/v1/stats", nil)
	if out["type"] != "https://matura.dev/problems/operator-only" {
		t.Errorf("non-operator: %v", out)
	}
	s.call(http.StatusNotFound, other, "GET", "/v1/tenants/"+tid, nil)
}

// bearer calls maturad with an access token and returns the status and the JSON answer.
func bearer(t *testing.T, srv *httptest.Server, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}
