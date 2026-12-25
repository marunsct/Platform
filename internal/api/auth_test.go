// SPDX-License-Identifier: Apache-2.0

package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func TestJWTAuthenticator(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	a := JWTAuthenticator{
		Keyfunc:      func(*jwt.Token) (any, error) { return &key.PublicKey, nil },
		Issuer:       "https://id.example.test/realms/matura",
		Audience:     "matura-api",
		OperatorRole: "matura-operator",
	}
	sub := uuid.New()
	sign := func(k *ecdsa.PrivateKey, mod func(jwt.MapClaims)) string {
		c := jwt.MapClaims{
			"iss": a.Issuer, "aud": "matura-api", "sub": sub.String(), "exp": time.Now().Add(time.Minute).Unix(),
			"iat": time.Now().Unix(), "email": "ana@acme.test", "email_verified": true, "name": "Ana",
			"sid": "session-1", "preferred_username": "ana@acme.test",
			"realm_access": map[string]any{"roles": []string{"matura-operator"}},
		}
		if mod != nil {
			mod(c)
		}
		s, err := jwt.NewWithClaims(jwt.SigningMethodES256, c).SignedString(k)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	check := func(token string) (Principal, error) {
		r := httptest.NewRequest("GET", "/v1/me", nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return a.Authenticate(r)
	}

	p, err := check(sign(key, nil))
	if err != nil || p.UserID != sub || !p.Operator || p.Email != "ana@acme.test" || !p.EmailVerified {
		t.Fatalf("valid token: %+v %v", p, err)
	}
	// when the person signed in, for what wants a recent sign-in; zero without the claim
	if !p.AuthTime.IsZero() {
		t.Errorf("auth_time without the claim: %v", p.AuthTime)
	}
	signedIn := time.Now().Add(-3 * time.Minute).Truncate(time.Second)
	if p, err := check(sign(key, func(c jwt.MapClaims) { c["auth_time"] = signedIn.Unix() })); err != nil ||
		!p.AuthTime.Equal(signedIn) {
		t.Errorf("auth_time: %v, want %v (%v)", p.AuthTime, signedIn, err)
	}
	for name, token := range map[string]string{
		"missing":        "",
		"wrong key":      sign(other, nil),
		"expired":        sign(key, func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Hour).Unix() }),
		"no expiry":      sign(key, func(c jwt.MapClaims) { delete(c, "exp") }),
		"wrong issuer":   sign(key, func(c jwt.MapClaims) { c["iss"] = "https://evil.test" }),
		"wrong audience": sign(key, func(c jwt.MapClaims) { c["aud"] = "devflow" }),
		"bad subject":    sign(key, func(c jwt.MapClaims) { c["sub"] = "service-account-x" }),
	} {
		if _, err := check(token); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Only access tokens (contract §2.1): the realm signs ID, refresh and logout tokens with the same keys.
	signHeader := func(typ string, mod func(jwt.MapClaims)) string {
		c := jwt.MapClaims{"iss": a.Issuer, "aud": "matura-api", "sub": sub.String(), "exp": time.Now().Add(time.Minute).Unix(),
			"iat": time.Now().Unix()}
		if mod != nil {
			mod(c)
		}
		tok := jwt.NewWithClaims(jwt.SigningMethodES256, c)
		tok.Header["typ"] = typ
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	set := func(k string, v any) func(jwt.MapClaims) { return func(c jwt.MapClaims) { c[k] = v } }
	for name, token := range map[string]string{
		"ID token":                       sign(key, set("typ", "ID")),
		"ID token without typ (nonce)":   sign(key, set("nonce", "n-1")),
		"ID token without typ (at_hash)": sign(key, set("at_hash", "x4Xf0v9AqEwM1c3bRr2k5A")),
		"ID token without typ (c_hash)":  sign(key, set("c_hash", "x4Xf0v9AqEwM1c3bRr2k5A")),
		"logout token without typ":       sign(key, set("events", map[string]any{})),
		"refresh token":                  sign(key, set("typ", "Refresh")),
		"DPoP-bound token":               sign(key, set("typ", "DPoP")),
		"typ is null":                    sign(key, set("typ", nil)),
		"typ is not a string":            sign(key, set("typ", 1)),
		"logout header typ":              signHeader("logout+jwt", set("typ", "Bearer")),
		"ID token with an at+jwt header": signHeader("at+jwt", set("typ", "ID")),
	} {
		if _, err := check(token); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, token := range map[string]string{
		"typ Bearer":                sign(key, set("typ", "Bearer")),
		"typ Bearer with a nonce":   sign(key, func(c jwt.MapClaims) { c["typ"], c["nonce"] = "Bearer", "n-1" }),
		"at+jwt header":             signHeader("at+jwt", nil),
		"application/at+jwt header": signHeader("application/AT+JWT", nil),
	} {
		if _, err := check(token); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	p, _ = check(sign(key, func(c jwt.MapClaims) { delete(c, "realm_access") }))
	if p.Operator {
		t.Error("operator without the realm role")
	}
}

// TestTokenLifetimes: a token that lives longer than the installation accepts, or does not say when it was issued, is
// refused: a revocation would be forgotten before it ends.
func TestTokenLifetimes(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	seen := &TokenLifetimes{}
	a := JWTAuthenticator{Keyfunc: func(*jwt.Token) (any, error) { return &key.PublicKey, nil },
		Issuer: "https://id.example.test/realms/matura", Audience: "matura-api", Lifetimes: seen}
	now := time.Now().Truncate(time.Second)
	check := func(a JWTAuthenticator, issued *time.Time, lifetime time.Duration) error {
		t.Helper()
		c := jwt.MapClaims{"iss": a.Issuer, "aud": "matura-api", "sub": uuid.NewString(), "exp": now.Add(lifetime).Unix()}
		if issued != nil {
			c["iat"] = issued.Unix()
		}
		s, err := jwt.NewWithClaims(jwt.SigningMethodES256, c).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/v1/me", nil)
		r.Header.Set("Authorization", "Bearer "+s)
		_, err = a.Authenticate(r)
		if _, _, appErr := a.AuthenticateAppToken(r); (appErr == nil) != (err == nil) {
			t.Errorf("an app's token is judged otherwise: %v, %v", appErr, err)
		}
		return err
	}
	for _, lifetime := range []time.Duration{5 * time.Minute, 10 * time.Minute} {
		if err := check(a, &now, lifetime); err != nil {
			t.Fatalf("%s by default: %v", lifetime, err)
		}
	}
	for _, lifetime := range []time.Duration{10*time.Minute + time.Second, time.Hour} {
		if err := check(a, &now, lifetime); err == nil || !strings.Contains(err.Error(), "MATURA_MAX_TOKEN_LIFETIME") {
			t.Fatalf("%s by default: %v", lifetime, err)
		}
	}
	if longest, refused := seen.Seen(); longest != time.Hour || refused != 4 { // each asked both ways
		t.Errorf("seen %s, %d refused", longest, refused)
	}
	if err := check(a, nil, time.Minute); err == nil || !strings.Contains(err.Error(), "iat") {
		t.Errorf("without iat: %v", err)
	}
	long := a
	long.MaxLifetime = 2 * time.Hour
	if err := check(long, &now, time.Hour); err != nil {
		t.Errorf("an hour where two are accepted: %v", err)
	}
	short := a
	short.MaxLifetime = time.Minute
	if err := check(short, &now, 5*time.Minute); err == nil {
		t.Error("five minutes where one is accepted")
	}
}

// TestDevelopmentNames: the portal percent-encodes the name, since a header carries no Japanese; scripts send it as it is.
func TestDevelopmentNames(t *testing.T) {
	for sent, want := range map[string]string{"%E9%88%B4%E6%9C%A8%20%E8%8A%B1%E5%AD%90": "鈴木 花子", "Ana Silva": "Ana Silva",
		"100% Ana": "100% Ana", "": ""} {
		r := httptest.NewRequest("GET", "/v1/me", nil)
		r.Header.Set("X-Matura-Dev-User", uuid.NewString())
		r.Header.Set("X-Matura-Dev-Name", sent)
		p, err := DevAuthenticator{}.Authenticate(r)
		if err != nil || p.Name != want {
			t.Errorf("%q: %q %v, want %q", sent, p.Name, err, want)
		}
	}
}
