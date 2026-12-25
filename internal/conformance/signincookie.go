// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// The sign-in kit's cookies (contract §13.3), as far as the checker reads and writes them itself.

const (
	sessionInfo  = "matura-session-v1"
	sessionParts = 3
	partLength   = 3800
)

// cookieNames are the kit's cookies for an app address.
type cookieNames struct {
	session, pending, retry string
	secure                  bool
}

// signInCookieNames returns the names of the kit's cookies for the app's origin: __Host- names on https, names with the
// port on http, because every app on one localhost shares its cookies.
func signInCookieNames(origin *url.URL) cookieNames {
	if origin.Scheme == "https" {
		return cookieNames{"__Host-matura", "__Host-matura_signin", "__Host-matura_retry", true}
	}
	port := origin.Port()
	if port == "" {
		port = "80"
	}
	return cookieNames{"matura_" + port, "matura_signin_" + port, "matura_retry_" + port, false}
}

// isSession says whether name is the session cookie or one of its parts.
func (n cookieNames) isSession(name string) bool {
	rest, ok := strings.CutPrefix(name, n.session)
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	i, err := strconv.Atoi(strings.TrimPrefix(rest, "."))
	return strings.HasPrefix(rest, ".") && err == nil && i >= 0 && i < sessionParts
}

// joinSession puts the session's value together from a request's cookies; "" when there is none.
func joinSession(name string, cookies map[string]string) string {
	if v, ok := cookies[name]; ok {
		return v
	}
	var b strings.Builder
	for i := range sessionParts {
		v, ok := cookies[name+"."+strconv.Itoa(i)]
		if !ok {
			break
		}
		b.WriteString(v)
	}
	return b.String()
}

// splitSession cuts a value into the cookies that carry it; nil when it is too long for them.
func splitSession(name, value string) map[string]string {
	if len(value) <= partLength {
		return map[string]string{name: value}
	}
	if len(value) > partLength*sessionParts {
		return nil
	}
	out := map[string]string{}
	for i := 0; len(value) > 0; i++ {
		n := min(partLength, len(value))
		out[name+"."+strconv.Itoa(i)], value = value[:n], value[n:]
	}
	return out
}

// sealKey is a key derived from a session secret, with the id its values carry.
type sealKey struct {
	key []byte
	id  string
}

// newSealKey derives the key for info from a secret in base64 or base64url.
func newSealKey(secret, info string) (sealKey, error) {
	text := strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimRight(strings.TrimSpace(secret), "="))
	raw, err := base64.RawStdEncoding.DecodeString(text)
	if err != nil {
		return sealKey{}, errors.New("the session secret is not base64")
	}
	if len(raw) < 32 {
		return sealKey{}, errors.New("the session secret is shorter than 32 bytes")
	}
	key, err := hkdf.Key(sha256.New, raw, nil, info, 32)
	if err != nil {
		return sealKey{}, err
	}
	sum := sha256.Sum256(key)
	return sealKey{key: key, id: hex.EncodeToString(sum[:])[:8]}, nil
}

func (k sealKey) aead() (cipher.AEAD, error) {
	block, err := aes.NewCipher(k.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// sealWith seals text under k with this nonce; associated is the cookie's name without part number.
func (k sealKey) sealWith(nonce []byte, associated, text string) (string, error) {
	gcm, err := k.aead()
	if err != nil {
		return "", err
	}
	return "v1." + k.id + "." + b64(gcm.Seal(append([]byte{}, nonce...), nonce, []byte(text), []byte(associated))), nil
}

func (k sealKey) seal(associated, text string) (string, error) {
	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce)
	return k.sealWith(nonce, associated, text)
}

var errSealed = errors.New("the value does not open")

// openSealed opens a value with the key it names; used is that key.
func openSealed(keys []sealKey, associated, value string) (text string, used sealKey, err error) {
	parts := strings.Split(value, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return "", used, errSealed
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(raw) < 12+16 {
		return "", used, errSealed
	}
	for _, k := range keys {
		if k.id != parts[1] {
			continue
		}
		gcm, err := k.aead()
		if err != nil {
			return "", used, err
		}
		if plain, err := gcm.Open(nil, raw[:12], raw[12:], []byte(associated)); err == nil {
			return string(plain), k, nil
		}
	}
	return "", used, errSealed
}

// appOrigin reads an app address as the kit does (contract §13.1): an origin and nothing more, https, or http on this
// computer.
func appOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("give the app's origin, such as https://notes.example.com or http://localhost:8000")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && isLocalhost(u.Hostname()):
	default:
		return nil, errors.New("the app's address must be https, or http on localhost")
	}
	host := u.Host
	if defaults := map[string]string{"https": "443", "http": "80"}; u.Port() == defaults[u.Scheme] {
		host = strings.TrimSuffix(host, ":"+u.Port()) // as browsers write it in Origin
	}
	return &url.URL{Scheme: u.Scheme, Host: host}, nil
}

func isLocalhost(host string) bool {
	host = strings.ToLower(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "127.0.0.1" ||
		net.ParseIP(host).Equal(net.IPv6loopback)
}
