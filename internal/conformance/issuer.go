// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// RealmPath is where the test issuer serves its realm, so its URL looks like Matura's (…/realms/matura).
const RealmPath = "/realms/conformance"

// Issuer is a test OIDC issuer: it serves discovery and a JWKS for a freshly generated RSA key and signs tokens
// with it. It also holds a second key that is never published, for "unknown key" tokens.
type Issuer struct {
	key      *rsa.PrivateKey
	stranger *rsa.PrivateKey
	kid      string
	url      string
	ln       net.Listener
	srv      *http.Server
	mux      *http.ServeMux
	realm    *signInRealm // set by startRealm: the issuer also signs people in (signinrealm.go)
}

// StartIssuer listens on addr (host:port; port 0 picks one) and serves the issuer until Close.
func StartIssuer(addr string) (*Issuer, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	stranger, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	i := &Issuer{key: key, stranger: stranger, kid: "conformance-" + uuid.NewString()[:8], ln: ln,
		url: "http://" + ln.Addr().String() + RealmPath}
	i.mux = i.routes()
	i.srv = &http.Server{Handler: i.mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = i.srv.Serve(ln) }()
	return i, nil
}

// URL is the issuer URL (the iss claim and MATURA_ISSUER).
func (i *Issuer) URL() string { return i.url }

// JWKSURL is where the public key is published.
func (i *Issuer) JWKSURL() string { return i.url + "/protocol/openid-connect/certs" }

// Close stops the server.
func (i *Issuer) Close() error {
	err := i.srv.Close()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Base is the issuer's address without the realm's path: where the checker answers as maturad (MATURA_URL).
func (i *Issuer) Base() string { return strings.TrimSuffix(i.url, RealmPath) }

// Handler serves /realms/conformance/.well-known/openid-configuration and …/protocol/openid-connect/certs.
func (i *Issuer) Handler() http.Handler { return i.routes() }

func (i *Issuer) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+RealmPath+"/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		doc := map[string]any{
			"issuer":                                i.url,
			"jwks_uri":                              i.JWKSURL(),
			"authorization_endpoint":                i.url + "/protocol/openid-connect/auth",
			"token_endpoint":                        i.url + "/protocol/openid-connect/token",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"grant_types_supported":                 []string{"authorization_code", "client_credentials"},
		}
		if i.realm != nil {
			i.realm.describe(doc)
		}
		writeJSON(w, doc)
	})
	mux.HandleFunc("GET "+RealmPath+"/protocol/openid-connect/certs", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, i.JWKS())
	})
	return mux
}

// JWKS is the published key set.
func (i *Issuer) JWKS() map[string]any {
	pub := i.key.PublicKey
	return map[string]any{"keys": []map[string]any{{
		"kty": "RSA", "kid": i.kid, "use": "sig", "alg": "RS256",
		"n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes()),
	}}}
}

// Sign signs claims with the published key (RS256, kid set).
func (i *Issuer) Sign(claims jwt.MapClaims) (string, error) { return i.sign(i.key, claims) }

// SignUnknown signs claims with a key that is not in the JWKS, under the published kid.
func (i *Issuer) SignUnknown(claims jwt.MapClaims) (string, error) { return i.sign(i.stranger, claims) }

func (i *Issuer) sign(key *rsa.PrivateKey, claims jwt.MapClaims) (string, error) {
	t := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	t.Header["kid"] = i.kid
	return t.SignedString(key)
}

// SignRaw makes a token with exactly this header and these claims, for the tokens an app must refuse. key chooses the
// signature: nil leaves it empty, a []byte signs with HMAC-SHA256, an *rsa.PrivateKey with RS256. The header's alg is
// not looked at.
func (i *Issuer) SignRaw(header map[string]any, claims jwt.MapClaims, key any) (string, error) {
	h, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	c, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signed := b64(h) + "." + b64(c)
	var signature []byte
	switch k := key.(type) {
	case nil:
	case []byte:
		signature, err = jwt.SigningMethodHS256.Sign(signed, k)
	case *rsa.PrivateKey:
		signature, err = jwt.SigningMethodRS256.Sign(signed, k)
	default:
		err = fmt.Errorf("conformance: cannot sign with a %T", key)
	}
	if err != nil {
		return "", err
	}
	return signed + "." + b64(signature), nil
}

// publicKeyForms are the bytes an app may hand its JWT library as "the key": what a verifier without an algorithm
// allow-list would use as an HMAC secret.
func (i *Issuer) publicKeyForms() ([]keyForm, error) {
	pkix, err := x509.MarshalPKIXPublicKey(&i.key.PublicKey)
	if err != nil {
		return nil, err
	}
	armour := func(kind string, der []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}) }
	spki := armour("PUBLIC KEY", pkix)
	pkcs1 := armour("RSA PUBLIC KEY", x509.MarshalPKCS1PublicKey(&i.key.PublicKey))
	return []keyForm{
		{"the PEM", spki},
		{"the PEM without its last newline", bytes.TrimSuffix(spki, []byte("\n"))},
		{"the PKCS #1 PEM", pkcs1},
		{"the raw modulus", i.key.PublicKey.N.Bytes()},
	}, nil
}

type keyForm struct {
	name  string
	bytes []byte
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
