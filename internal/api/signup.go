// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/ratelimit"
	"github.com/marunsct/Platform/internal/store"
)

// Self sign-up per organisation (access features §4): owners and admins make sign-up links, whoever holds one joins as
// a member through the portal's join page (/portal/join?code=…), which works before sign-in.

// SelfSignup is the installation's setting for sign-up links.
type SelfSignup struct {
	On                   bool // MATURA_SELF_SIGNUP: organisations may make links; off, existing ones stop working
	MaxUses              int  // MATURA_SIGNUP_LINK_MAX_USES; 0: 1000
	MembersCreateTenants bool // MATURA_SIGNUP_MEMBERS_CREATE_TENANTS
	UnverifiedAllowed    bool // MATURA_SIGNUP_UNVERIFIED: not available yet, so always false
	// DiscoveryURL is the realm's OpenID configuration, read once a minute to learn whether it takes new password
	// accounts (prompt_values_supported holds "create"); empty: the join page always offers to create one.
	DiscoveryURL string
}

const (
	// minJoinsPerHour is how many people a link takes an hour, on one replica, when it has fewer uses than that: those it
	// refuses count too, and must not keep the others out.
	minJoinsPerHour = 30
	// repeatsPerHour is how often one person may use the same link again within an hour, on one replica.
	repeatsPerHour = 10
)

// joinsPerHour is how many people a link with this many uses takes an hour, on one replica: all it is for may come at
// once.
func joinsPerHour(uses int) int { return max(uses, minJoinsPerHour) }

type signupState struct {
	SelfSignup
	// joins holds a limiter (by the code's hash) for each joinsPerHour. Only a person's first call of the hour counts
	// there (first, by code and person); their further calls count against themselves alone (repeats, likewise).
	joins          sync.Map // int → *ratelimit.Limiter
	first, repeats *ratelimit.Limiter
	reg            *registrationProbe
}

// perHour is a limit of n an hour, all of which may come at once.
func perHour(n int) ratelimit.Limit { return ratelimit.Limit{Rate: float64(n) / 3600, Burst: n} }

// joinsOf is the limiter of the links with this many uses.
func (s *signupState) joinsOf(uses int) *ratelimit.Limiter {
	n := joinsPerHour(uses)
	if l, ok := s.joins.Load(n); ok {
		return l.(*ratelimit.Limiter)
	}
	l, _ := s.joins.LoadOrStore(n, ratelimit.New(perHour(n)))
	return l.(*ratelimit.Limiter)
}

// defaultSignup is the setting until SetSelfSignup: links allowed, 1000 uses at most.
var defaultSignup = newSignupState(SelfSignup{On: true})

// signup is the sign-up setting in force; SetSelfSignup may change it while requests are served.
func (s *Server) signup() *signupState {
	if c := s.signupConf.Load(); c != nil {
		return c
	}
	return defaultSignup
}

func newSignupState(c SelfSignup) *signupState {
	if c.MaxUses <= 0 {
		c.MaxUses = 1000
	}
	return &signupState{SelfSignup: c,
		first: ratelimit.New(perHour(1)), repeats: ratelimit.New(perHour(repeatsPerHour)),
		reg: &registrationProbe{url: c.DiscoveryURL, open: true}}
}

// registrationProbe remembers whether the realm takes new password accounts, read from its discovery document at
// most once a minute. Unknown (unreachable, or never read) counts as open: Keycloak's own page then says if it is not.
type registrationProbe struct {
	url  string
	mu   sync.Mutex
	at   time.Time
	open bool
}

func (p *registrationProbe) get(ctx context.Context) bool {
	if p == nil || p.url == "" {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.at.IsZero() && time.Since(p.at) < time.Minute {
		return p.open
	}
	p.at = time.Now()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return p.open
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return p.open
	}
	defer res.Body.Close()
	var doc struct {
		Prompts []string `json:"prompt_values_supported"`
	}
	if res.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&doc) == nil &&
		doc.Prompts != nil {
		p.open = slices.Contains(doc.Prompts, "create")
	}
	return p.open
}

var (
	errSelfSignupOff = &apiProblem{http.StatusForbidden, "self-signup-off",
		"sign-up links are turned off for this organisation (MATURA_SELF_SIGNUP, or the organisation's plan)"}
	errSignupUnverifiedOff = &apiProblem{http.StatusForbidden, "signup-unverified-off",
		"sign-up links take confirmed email addresses only on this installation (email_verification: required)"}
)

// signupURL is the address of the join page for a code.
func (s *Server) signupURL(code string) string {
	base := strings.TrimRight(s.invites.PublicURL, "/")
	return base + "/portal/join?code=" + code
}

type signupLinkOut struct {
	store.SignupLink
	JoinsPerHour int    `json:"joins_per_hour"` // how many people it takes an hour, on each replica
	URL          string `json:"url,omitempty"`  // only while the link works, and only to owners and admins
}

// signupLinkView opens a usable link's code into its address; a link that no longer works has none.
func (s *Server) signupLinkView(tid uuid.UUID, l store.SignupLink, showURL bool) signupLinkOut {
	out := signupLinkOut{SignupLink: l, JoinsPerHour: joinsPerHour(l.MaxUses)}
	if !showURL || !l.Usable() {
		return out
	}
	code, err := s.store.ForTenant(s.keys, tid).Open(l.SealedCode, store.SignupLinkAAD(l.ID))
	if err != nil {
		s.log.Warn("a sign-up link's code does not open with the configured keys", "link", l.ID, "err", err)
		return out
	}
	out.URL = s.signupURL(string(code))
	return out
}

// listSignupLinks is GET /v1/tenants/{tid}/signup-links (owners and admins; operators with support access read it,
// without the links' addresses).
func (s *Server) listSignupLinks(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, m, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	links, next, err := s.store.ListSignupLinks(r.Context(), sc, tid, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	planAllows, err := s.store.SignupAllowed(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	items := make([]signupLinkOut, 0, len(links))
	for _, l := range links {
		items = append(items, s.signupLinkView(tid, l, m.TenantRole == "owner" || m.TenantRole == "admin"))
	}
	w.Header().Set("Cache-Control", "no-store")
	out := listPage(items, next)
	out["allowed"], out["unverified_allowed"], out["max_uses"] = s.signup().On && planAllows,
		s.signup().UnverifiedAllowed, s.signup().MaxUses
	writeJSON(w, http.StatusOK, out)
}

// createSignupLink is POST /v1/tenants/{tid}/signup-links (owners and admins). The answer holds the link's address and
// is never kept for an idempotent replay (Cache-Control: no-store).
func (s *Server) createSignupLink(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		Label               string              `json:"label"`
		ExpiresIn           *int64              `json:"expires_in"` // seconds
		ExpiresAt           *time.Time          `json:"expires_at"`
		MaxUses             int                 `json:"max_uses"`
		AppRoles            []store.InvitedRole `json:"app_roles"`
		Collections         []uuid.UUID         `json:"collections"`
		GrantDefaults       bool                `json:"grant_defaults"` // the earlier rule; off unless asked
		AllowedEmailDomains []string            `json:"allowed_email_domains"`
		EmailVerification   string              `json:"email_verification"`
	}
	if !decode(w, r, &in) {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.signup().On {
		s.fail(w, r, errSelfSignupOff)
		return
	}
	if in.EmailVerification == store.SignupVerifyNone && !s.signup().UnverifiedAllowed {
		s.fail(w, r, errSignupUnverifiedOff)
		return
	}
	var ttl time.Duration
	switch {
	case in.ExpiresIn != nil && in.ExpiresAt != nil:
		problem(w, http.StatusUnprocessableEntity, "invalid", "give expires_in or expires_at, not both")
		return
	case in.ExpiresIn != nil:
		if *in.ExpiresIn <= 0 || *in.ExpiresIn > int64(store.SignupLinkMaxTTL/time.Second) {
			problem(w, http.StatusUnprocessableEntity, "invalid", "a sign-up link expires after 1 hour to 90 days")
			return
		}
		ttl = time.Duration(*in.ExpiresIn) * time.Second
	case in.ExpiresAt != nil:
		if ttl = time.Until(*in.ExpiresAt).Round(time.Second); ttl <= 0 {
			problem(w, http.StatusUnprocessableEntity, "invalid", "expires_at is in the past")
			return
		}
	}
	code, err := newInvitationToken() // 256 bits, 43 characters
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id := ids.New()
	sealed, err := s.store.ForTenant(s.keys, tid).Seal([]byte(code), store.SignupLinkAAD(id))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	l, err := s.store.CreateSignupLink(r.Context(), sc, tid, store.NewSignupLink{ID: id, Label: in.Label, TTL: ttl,
		MaxUses: in.MaxUses, AppRoles: in.AppRoles, Collections: in.Collections, GrantDefaults: in.GrantDefaults,
		AllowedEmailDomains: in.AllowedEmailDomains, EmailVerification: in.EmailVerification,
		CreatedBy: principalFrom(r.Context()).UserID, Code: code, SealedCode: sealed, MaxUsesLimit: s.signup().MaxUses})
	if errors.Is(err, store.ErrSelfSignupOff) {
		err = errSelfSignupOff
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, signupLinkOut{SignupLink: l, JoinsPerHour: joinsPerHour(l.MaxUses), URL: s.signupURL(code)})
}

// revokeSignupLink is DELETE /v1/tenants/{tid}/signup-links/{id}[?remove_members=true] (owners and admins).
func (s *Server) revokeSignupLink(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	remove := false
	if v, asked := r.URL.Query()["remove_members"]; asked {
		if len(v) != 1 || (v[0] != "true" && v[0] != "false") {
			problem(w, http.StatusBadRequest, "bad-request", "remove_members is true or false")
			return
		}
		remove = v[0] == "true"
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	removed, err := s.store.RevokeSignupLink(r.Context(), sc, tid, id, remove)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"removed": removed})
}

func signupClosed(w http.ResponseWriter) {
	problem(w, http.StatusGone, "signup-closed", store.ErrSignupClosed.Error())
}

// previewSignup is GET /signup/preview?code=…, unauthenticated: the code is the credential. Every code that does not
// let anyone join now gets the same 410, whatever the reason.
func (s *Server) previewSignup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !s.signup().On {
		signupClosed(w)
		return
	}
	out, err := s.store.PreviewSignup(r.Context(), r.URL.Query().Get("code"))
	if errors.Is(err, store.ErrSignupClosed) {
		signupClosed(w)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenant_name": out.TenantName,
		"email_verification": out.EmailVerification, "allowed_email_domains": out.AllowedEmailDomains,
		"social": s.socialProviders(), "registration": s.signup().reg.get(r.Context())})
}

// joinBySignupLink is POST /v1/signup:join {"code"}, by the signed-in person who opened the link.
func (s *Server) joinBySignupLink(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !s.signup().On || in.Code == "" {
		signupClosed(w)
		return
	}
	p := principalFrom(r.Context())
	if ok, retry, err := s.takeJoin(r.Context(), in.Code, p.UserID); errors.Is(err, store.ErrSignupClosed) {
		signupClosed(w)
		return
	} else if err != nil {
		s.fail(w, r, err)
		return
	} else if !ok {
		rateLimited(w, "signup", retry)
		return
	}
	out, err := s.store.JoinBySignupLink(r.Context(), store.Joiner{ID: p.UserID, Email: p.Email,
		EmailVerified: p.EmailVerified}, in.Code, s.signup().UnverifiedAllowed)
	switch {
	case errors.Is(err, store.ErrSignupClosed):
		signupClosed(w)
	case errors.Is(err, store.ErrSignupRemoved):
		problem(w, http.StatusForbidden, "signup-removed", err.Error())
	case errors.Is(err, store.ErrSignupDomain):
		problem(w, http.StatusForbidden, "signup-domain", err.Error())
	case errors.Is(err, store.ErrSignupEmailNotVerified):
		problem(w, http.StatusForbidden, "email-not-verified", err.Error())
	case err != nil:
		s.fail(w, r, err)
	default:
		s.seen.Delete(p.UserID)
		writeJSON(w, http.StatusOK, out)
	}
}

// takeJoin counts a call of joinBySignupLink; ok is false when it is one too many, and retry says how long to wait.
func (s *Server) takeJoin(ctx context.Context, code string, user uuid.UUID) (ok bool, retry time.Duration, err error) {
	sum := sha256.Sum256([]byte(code))
	link := hex.EncodeToString(sum[:])
	person, conf := link+" "+user.String(), s.signup()
	if first, _ := conf.first.Take(person); !first {
		ok, retry = conf.repeats.Take(person)
		return ok, retry, nil
	}
	uses, err := s.store.SignupLinkUses(ctx, code)
	if err != nil {
		return false, 0, err
	}
	if ok, retry = conf.joinsOf(uses).Take(link); !ok {
		conf.first.Return(person) // it did not count
	}
	return ok, retry, nil
}

// canCreateTenant says whether the caller may create an organisation: operators may; with
// MATURA_TENANT_SIGNUP=operators nobody else may; otherwise anyone but a person all of whose memberships came from
// sign-up links, unless MATURA_SIGNUP_MEMBERS_CREATE_TENANTS=on.
func (s *Server) canCreateTenant(ctx context.Context, p Principal) (bool, error) {
	switch {
	case p.Operator:
		return true, nil
	case s.operatorSignup:
		return false, nil
	case s.signup().MembersCreateTenants:
		return true, nil
	}
	only, err := s.store.SignupOnly(ctx, p.UserID)
	return !only, err
}

// adminSignupCounts is GET /admin/v1/tenants/{tid}/signup-links: for the operator's tenant page, how many of the
// tenant's sign-up links work and how many members joined by one. Counts only: the links are the tenant's.
func (s *Server) adminSignupCounts(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	out, err := s.store.SignupCountsOf(r.Context(), operatorScope(r), tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
