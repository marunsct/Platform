// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/reqinfo"
	"github.com/marunsct/Platform/internal/store"
)

// Security policies (TS9): maturad enforces the IP allow-list on tenant API calls and the email domains on
// invitations; Keycloak enforces MFA and session limits from the same record.

var errIPNotAllowed = errors.New("this tenant does not allow requests from your network address")

// SetTrustedProxies names the reverse proxies whose X-Forwarded-For maturad believes. Without any, the client
// address is the connection's.
func (s *Server) SetTrustedProxies(p []netip.Prefix) { s.trustedProxies = p }

func (s *Server) trusted(a netip.Addr) bool {
	for _, p := range s.trustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// clientIP is the connection's address or, behind trusted proxies, the right-most X-Forwarded-For entry that is
// not one of them.
func (s *Server) clientIP(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, _ := netip.ParseAddr(host)
	ip = ip.Unmap()
	if !s.trusted(ip) {
		return ip
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			return ip
		}
		if a = a.Unmap(); !s.trusted(a) {
			return a
		}
		ip = a
	}
	return ip
}

// requestID keeps a caller's X-Request-Id when it is short and printable, else makes one.
func requestID(r *http.Request) string {
	if info := reqinfo.From(r.Context()); info != nil && info.RequestID != "" {
		return info.RequestID
	}
	if v := r.Header.Get("X-Request-Id"); v != "" && len(v) <= 128 &&
		strings.IndexFunc(v, func(c rune) bool { return c < 0x21 || c > 0x7e }) < 0 {
		return v
	}
	return "req_" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

type cachedPolicy struct {
	policy store.SecurityPolicy
	at     time.Time
}

// policyTTL is how long a replica uses a tenant's policy before reading it again.
const policyTTL = 5 * time.Second

func (s *Server) policy(ctx context.Context, tid uuid.UUID) (store.SecurityPolicy, error) {
	if c, ok := s.policies.Load(tid); ok && time.Since(c.(cachedPolicy).at) < policyTTL {
		return c.(cachedPolicy).policy, nil
	}
	p, err := s.store.SecurityPolicy(ctx, store.Scope{}, tid)
	if err != nil {
		return p, err
	}
	s.policies.Store(tid, cachedPolicy{policy: p, at: time.Now()})
	return p, nil
}

// checkIP refuses a member's request from outside the tenant's allow-list.
func (s *Server) checkIP(r *http.Request, tid uuid.UUID) error {
	p, err := s.policy(r.Context(), tid)
	if err != nil {
		return err
	}
	if !p.AllowsIP(s.clientIP(r)) {
		return errIPNotAllowed
	}
	return nil
}

// How many refusals of one kind a caller can add to one audit chain: a burst, and then one a minute (per replica).
// Anyone who can sign in can be refused as often as the rate limit lets them ask, and the audit log must not grow at
// that rate.
const (
	deniedRate  = 1.0 / 60
	deniedBurst = 5
)

// what is kept of a refused request's path
const maxDeniedPath = 256

// refusedRoute names the route of a refused request. It is what the audit log shows as the target: never the path,
// which the caller writes. Before a request reaches its route, only the prefix is known.
func refusedRoute(pattern string) string {
	if _, path, ok := strings.Cut(pattern, " "); ok {
		return path
	}
	if strings.HasPrefix(pattern, "/admin/v1/") {
		return "/admin/v1/*"
	}
	return "/v1/*"
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// auditDenied records a refused request in the tenant's audit log (or the installation's when the path names no
// tenant), unless the caller has had that refusal recorded too often lately. It never fails the response.
func (s *Server) auditDenied(r *http.Request, reason string) {
	stats.Denied(reason) // every one, also those the limit below keeps out of the audit log
	p := principalFrom(r.Context())
	var tid uuid.UUID
	if v := r.PathValue("tid"); v != "" {
		tid, _ = uuid.Parse(v)
	}
	who := p.UserID
	if p.Actor != nil { // an agent uses up its own allowance, not that of the person it acts for
		who = p.Actor.ID
	} else if who == uuid.Nil {
		who = p.AppID
	}
	// per tenant too, so that being refused in one organisation does not hide a refusal from another
	if ok, _ := s.denied.Take(who.String() + " " + reason + " " + tid.String()); !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	if err := s.store.RecordAudit(ctx, store.Scope{UserID: p.UserID, Operator: p.Operator}, tid, "authz.denied",
		refusedRoute(r.Pattern), map[string]any{"method": cut(r.Method, 16), "path": cut(r.URL.Path, maxDeniedPath),
			"reason": reason}); err != nil {
		s.log.WarnContext(ctx, "recording a refused request", "err", err)
	}
}

type policyIO struct {
	RequireMFA          *bool    `json:"require_mfa"` // required: left out, it would turn the rule off unsaid
	SessionMaxAge       *int     `json:"session_max_age"`
	IdleTimeout         *int     `json:"idle_timeout"`
	AllowedEmailDomains []string `json:"allowed_email_domains"`
	IPAllowlist         []string `json:"ip_allowlist"`
	// what an API key may be here; left out, each stays as it is (a client written before them does not know them)
	APIKeys       json.RawMessage `json:"api_keys"`
	APIKeyMaxDays json.RawMessage `json:"api_key_max_days"` // null removes the organisation's limit
	// whether members may let outside MCP clients in; left out, it stays as it is
	OutsideClients json.RawMessage `json:"outside_clients"`
}

func (s *Server) getSecurityPolicy(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := s.store.SecurityPolicy(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(p.Version))
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) putSecurityPolicy(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in policyIO
	if !decode(w, r, &in) {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ver, err := ifMatch(r)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	if in.RequireMFA == nil {
		problem(w, http.StatusUnprocessableEntity, "invalid", "say require_mfa explicitly: true or false")
		return
	}
	p := store.SecurityPolicy{RequireMFA: *in.RequireMFA, SessionMaxAge: in.SessionMaxAge, IdleTimeout: in.IdleTimeout,
		AllowedEmailDomains: in.AllowedEmailDomains}
	for _, raw := range in.IPAllowlist {
		raw = strings.TrimSpace(raw)
		pfx, err := netip.ParsePrefix(raw)
		if err != nil {
			a, aerr := netip.ParseAddr(raw)
			if aerr != nil {
				problem(w, http.StatusUnprocessableEntity, "invalid", fmt.Sprintf("%q is not an address or CIDR range", raw))
				return
			}
			pfx = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		}
		p.IPAllowlist = append(p.IPAllowlist, pfx)
	}
	if in.APIKeys != nil && (json.Unmarshal(in.APIKeys, &p.APIKeys) != nil || p.APIKeys == "") {
		problem(w, http.StatusUnprocessableEntity, "invalid", "api_keys must be on or off")
		return
	}
	if in.OutsideClients != nil && (json.Unmarshal(in.OutsideClients, &p.OutsideClients) != nil || p.OutsideClients == "") {
		problem(w, http.StatusUnprocessableEntity, "invalid", "outside_clients must be on or off")
		return
	}
	p.KeepAPIKeyMaxDays = in.APIKeyMaxDays == nil
	if !p.KeepAPIKeyMaxDays && json.Unmarshal(in.APIKeyMaxDays, &p.APIKeyMaxDays) != nil {
		problem(w, http.StatusUnprocessableEntity, "invalid", "api_key_max_days must be a whole number, or null")
		return
	}
	// nobody locks themself out; operators are not bound by the list
	if ip := s.clientIP(r); !sc.Operator && !p.AllowsIP(ip) {
		problem(w, http.StatusUnprocessableEntity, "invalid",
			"the IP allow-list must include your own address ("+ip.String()+")")
		return
	}
	out, err := s.store.PutSecurityPolicy(r.Context(), sc, tid, p, ver)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.policies.Delete(tid)
	w.Header().Set("ETag", etag(out.Version))
	writeJSON(w, http.StatusOK, out)
}
