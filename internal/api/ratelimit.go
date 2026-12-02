// SPDX-License-Identifier: Apache-2.0

package api

import (
	"crypto/sha256"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/ratelimit"
)

// Rate limits (technical specification §9.4): public routes per client address, failed app, SCIM and internal
// credentials per client address, and authenticated apps, SCIM connections and signed-in principals each on their
// own.

// RateLimits are the limits of one replica; a zero Limit is off.
type RateLimits struct {
	Public       ratelimit.Limit // unauthenticated lookups, per client address
	AuthFailures ratelimit.Limit // refused app, SCIM or internal credentials, per client address
	Apps         ratelimit.Limit // requests of one app
	SCIM         ratelimit.Limit // requests with one SCIM token
	Users        ratelimit.Limit // requests of one signed-in principal
}

type limits struct {
	public, failures, apps, scim, users *ratelimit.Limiter
	known                               knownCredentials
	proxyWarning                        sync.Once
}

// SetRateLimits turns rate limiting on. Without it nothing is limited.
func (s *Server) SetRateLimits(l RateLimits) {
	s.limits = limits{public: ratelimit.New(l.Public), failures: ratelimit.New(l.AuthFailures),
		apps: ratelimit.New(l.Apps), scim: ratelimit.New(l.SCIM), users: ratelimit.New(l.Users)}
}

// countUntrustedForwarded counts a request that carries X-Forwarded-For from a peer maturad does not believe: with a
// proxy missing from MATURA_TRUSTED_PROXIES, that is every request.
func (s *Server) countUntrustedForwarded(r *http.Request) {
	if r.Header.Get("X-Forwarded-For") == "" || viaFrom(r.Context()) != nil { // the assistant's own calls repeat one
		return
	}
	if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil && !s.trusted(peer.Addr().Unmap()) {
		stats.UntrustedForwarded()
	}
}

// addressKey is what per-address limits count: the client address as trusted proxies report it, with an IPv6
// address shortened to its /64, which one host usually has to itself.
func (s *Server) addressKey(r *http.Request) string {
	a := s.clientIP(r)
	if r.Header.Get("X-Forwarded-For") != "" {
		if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil && !s.trusted(peer.Addr().Unmap()) {
			s.limits.proxyWarning.Do(func() {
				s.log.Warn("a request carries X-Forwarded-For but comes from an address that is not in "+
					"MATURA_TRUSTED_PROXIES; behind a proxy, every client then shares the proxy's rate limits",
					"peer", peer.Addr().Unmap().String())
			})
		}
	}
	if a.Is6() {
		if p, err := a.Prefix(64); err == nil {
			return p.String()
		}
	}
	return a.String()
}

// tooMany answers 429 with Retry-After in whole seconds.
func tooMany(w http.ResponseWriter, retry time.Duration) string {
	seconds := max(1, int(math.Ceil(retry.Seconds())))
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	return "too many requests; retry in " + strconv.Itoa(seconds) + " s"
}

// rateLimited answers 429; kind, one of stats.RateLimitKinds, says which limit refused.
func rateLimited(w http.ResponseWriter, kind string, retry time.Duration) {
	stats.RateLimited(kind)
	problem(w, http.StatusTooManyRequests, "rate-limited", tooMany(w, retry))
}

func scimRateLimited(w http.ResponseWriter, kind string, retry time.Duration) {
	stats.RateLimited(kind)
	writeSCIMError(w, scimErr(http.StatusTooManyRequests, "", tooMany(w, retry)))
}

// limitPublic applies the per-address limit of unauthenticated routes to h.
func (s *Server) limitPublic(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.limits.public != nil {
			if ok, retry := s.limits.public.Take(s.addressKey(r)); !ok {
				rateLimited(w, "public", retry)
				return
			}
		}
		h(w, r)
	}
}

// takeUser takes one request from the budget of whoever is calling: the agent of a delegated token, so that an agent
// running wild leaves the person it acts for able to work, else the token's user.
func (s *Server) takeUser(p Principal) (ok bool, retry time.Duration) {
	id := p.UserID
	if p.Actor != nil {
		id = p.Actor.ID
	}
	return s.limits.users.Take(id.String())
}

// credentialCheck is one check of an app or SCIM credential against the failure limit of its client address. A
// credential that was accepted a short while ago is not held back, so that a caller guessing from the same address
// (a shared NAT, or a proxy missing from MATURA_TRUSTED_PROXIES) cannot lock working integrations out.
type credentialCheck struct {
	l        *limits
	kind     string // one of stats.AuthKinds
	key      string
	hash     [sha256.Size]byte
	reserved bool // a failure token is held until the outcome is known
}

// checkCredential is called before the credential (identified by its parts) is looked up. ok is false when the
// address has failed too often; retry then says how long to wait.
func (s *Server) checkCredential(r *http.Request, kind string, parts ...string) (c credentialCheck, retry time.Duration, ok bool) {
	counted := kind
	if kind == "optoken" {
		counted = "operator_token"
	}
	if s.limits.failures == nil {
		return credentialCheck{kind: counted}, 0, true
	}
	c = credentialCheck{l: &s.limits, kind: counted, key: kind + " " + s.addressKey(r),
		hash: sha256.Sum256([]byte(kind + "\x00" + strings.Join(parts, "\x00")))}
	if c.l.known.has(c.hash) {
		return c, 0, true
	}
	ok, retry = c.l.failures.Take(c.key)
	c.reserved = ok
	return c, retry, ok
}

// accepted: the credential is good, so nothing counts against the address.
func (c credentialCheck) accepted() {
	if c.l == nil {
		return
	}
	if c.reserved {
		c.l.failures.Return(c.key)
	}
	c.l.known.add(c.hash)
}

// refused: the credential is wrong, which counts.
func (c credentialCheck) refused() {
	stats.AuthFailed(c.kind)
	if c.l == nil {
		return
	}
	if !c.reserved { // it worked before and no longer does
		c.l.failures.Take(c.key)
		c.l.known.remove(c.hash)
	}
}

// undecided: the check could not be made (the database failed, say), which does not count.
func (c credentialCheck) undecided() {
	if c.l != nil && c.reserved {
		c.l.failures.Return(c.key)
	}
}

const (
	knownFor = 15 * time.Minute
	maxKnown = 50_000
)

// knownCredentials remembers hashes of credentials accepted recently. It never grants access: every request is
// still checked.
type knownCredentials struct {
	mu    sync.Mutex
	until map[[sha256.Size]byte]time.Time
}

func (k *knownCredentials) has(h [sha256.Size]byte) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return time.Now().Before(k.until[h])
}

func (k *knownCredentials) add(h [sha256.Size]byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now()
	if k.until == nil {
		k.until = map[[sha256.Size]byte]time.Time{}
	}
	if _, ok := k.until[h]; !ok && len(k.until) >= maxKnown {
		for old, t := range k.until { // expired ones, and if none had expired, some of the rest
			if now.After(t) || len(k.until) >= maxKnown {
				delete(k.until, old)
			}
		}
	}
	k.until[h] = now.Add(knownFor)
}

func (k *knownCredentials) remove(h [sha256.Size]byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.until, h)
}
