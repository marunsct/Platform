// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	appevidence "github.com/marunsct/Platform/internal/conformance/evidence"
	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/readiness"
	"github.com/marunsct/Platform/internal/store"
)

// Readiness (TS24, technical specification §14): operators read the readiness report and record evidence.

// SetReadiness tells the server about its own configuration, which installation controls are evaluated against.
func (s *Server) SetReadiness(in readiness.Install) {
	if in.Product == "" {
		in.Product = "Matura"
	}
	s.install = in
	s.trust.reset()
}

// readinessFacts gathers the installation's real state: tenant policies and audit destinations, what the background
// verification found of every audit chain, webhook health and the newest evidence of each kind. It walks no audit
// chain: recomputing them takes far longer than a request may (the privacy worker does it).
func (s *Server) readinessFacts(ctx context.Context) (readiness.Facts, error) {
	op := store.Scope{Operator: true}
	f, err := s.tenantFacts(ctx)
	if err != nil {
		return f, err
	}
	f.UntrustedForwarded = stats.UntrustedForwardedCount()
	if f.AccessChangesPending, err = s.store.AccessChangesPending(ctx); err != nil {
		return f, err
	}
	if f.DatabaseRole, err = s.store.RuntimeRoleProblem(ctx); err != nil {
		return f, err
	}
	w, err := s.store.WebhookHealth(ctx)
	if err != nil {
		return f, err
	}
	f.Webhooks = readiness.Webhooks{Active: w.Active, Failing: w.Failing, Failed: w.Failed,
		Disabled: w.Disabled, Dropped: w.Dropped}
	tokens, err := s.store.ListOperatorTokens(ctx, op)
	if err != nil {
		return f, err
	}
	for _, t := range tokens {
		if t.Live(f.Now) {
			f.OperatorTokens = append(f.OperatorTokens, readiness.OperatorToken{Name: t.Name, CreatedAt: t.CreatedAt,
				LastUsedAt: t.LastUsedAt, ExpiresAt: t.ExpiresAt})
		}
	}
	isolation, err := s.store.IsolationStates(ctx)
	if err != nil {
		return f, err
	}
	for _, st := range isolation {
		f.AppIsolation = append(f.AppIsolation, readiness.AppIsolation{App: st.App, Service: st.Service,
			Result: st.Result, At: st.FinishedAt, Current: st.Current()})
	}
	since := f.Now.Add(-90 * 24 * time.Hour)
	for kind := range readiness.EvidenceKinds {
		latest, err := s.store.ListEvidence(ctx, op, kind, nil, 1)
		if err != nil {
			return f, err
		}
		if len(latest) == 0 {
			continue
		}
		e := evidenceOut(latest[0])
		f.Latest[kind] = &e
		recent, err := s.store.ListEvidence(ctx, op, kind, &since, 1000)
		if err != nil {
			return f, err
		}
		f.Recent[kind] = len(recent)
	}
	return f, nil
}

// tenantFacts gathers what the tenant controls look at, and what the installation is configured with.
func (s *Server) tenantFacts(ctx context.Context) (readiness.Facts, error) {
	f := readiness.Facts{Now: time.Now().UTC(), Install: s.install,
		Latest: map[string]*readiness.Evidence{}, Recent: map[string]int{}}
	chains, err := s.store.AuditVerifications(ctx, store.Scope{Operator: true})
	if err != nil {
		return f, err
	}
	f.Installation = chain(chains[uuid.Nil], f.Now)
	postures, err := s.store.TenantPostures(ctx)
	if err != nil {
		return f, err
	}
	for _, p := range postures {
		t := readiness.Tenant{ID: p.Tenant.ID, Slug: p.Tenant.Slug, Kind: p.Tenant.Kind, Status: p.Tenant.Status,
			PolicySet: p.Policy.Version > 0, RequireMFA: p.Policy.RequireMFA, SessionMaxAge: p.Policy.SessionMaxAge,
			IdleTimeout: p.Policy.IdleTimeout, AllowedEmailDomains: len(p.Policy.AllowedEmailDomains),
			IPAllowlist: len(p.Policy.IPAllowlist), SinksActive: p.SinksActive, SinksFailing: p.SinksFailing,
			LastAccessReview: p.LastAccessReview, Agents: p.Agents, AgentsWithoutOwner: p.AgentsWithoutOwner,
			Oversight90d: p.Oversight90d, RetentionDays: p.RetentionDays, LegalHold: p.LegalHold,
			SSOCertificateExpiresAt: p.SSOCertificateExpiresAt, DomainsFailingCheck: p.DomainsFailingCheck}
		if t.Status == "active" {
			t.Audit = chain(chains[t.ID], f.Now)
			c := chains[t.ID]
			t.Audit.New = c.CheckedAt == nil && c.FirstBreak == nil && f.Now.Sub(p.Tenant.CreatedAt) < auditCheckAge
		}
		f.Tenants = append(f.Tenants, t)
	}
	return f, nil
}

// auditCheckAge is how old a chain's verification may be and still count.
const auditCheckAge = 24 * time.Hour

// chain is a chain's control state from its stored verification (the zero value: none). A known break stays one
// however old it is; otherwise a chain counts only when it was checked to its head lately.
func chain(v store.ChainVerification, now time.Time) readiness.Chain {
	c := readiness.Chain{Events: v.Events}
	switch {
	case v.FirstBreak != nil:
		c.Reason = "seq " + strconv.FormatInt(v.FirstBreak.Seq, 10) + ": " + v.FirstBreak.Reason
	case v.CheckedAt == nil || now.Sub(*v.CheckedAt) > auditCheckAge:
		c.Reason = "not yet verified: no check has reached the end of this chain in the last 24 hours"
	default:
		c.OK = v.OK
	}
	return c
}

func evidenceOut(e store.EvidenceRecord) readiness.Evidence {
	return readiness.Evidence{ID: e.ID, Kind: e.Kind, Passed: e.Passed, Details: e.Details, RecordedAt: e.RecordedAt,
		RecordedBy: e.RecordedBy, Seq: e.Seq, Hash: e.Hash}
}

func (s *Server) report(ctx context.Context) (readiness.Report, error) {
	f, err := s.readinessFacts(ctx)
	if err != nil {
		return readiness.Report{}, err
	}
	return readiness.Evaluate(f), nil
}

// keyCheckTimeout bounds the check of stored secrets in a report, which calls the key services.
const keyCheckTimeout = 15 * time.Second

// storedKeys checks the stored secrets against the configured keys (nil without a key ring).
func (s *Server) storedKeys(ctx context.Context) *readiness.StoredKeys {
	if s.ring == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, keyCheckTimeout)
	defer cancel()
	st, err := s.store.KeyStatus(ctx, s.ring)
	if err != nil {
		s.log.WarnContext(ctx, "stored secrets not checked", "err", err)
		return &readiness.StoredKeys{CheckFailed: true}
	}
	out := &readiness.StoredKeys{PreviousKeyItems: st.PreviousKeyItems, UnopenableItems: st.UnopenableItems}
	for _, k := range st.Keys {
		switch {
		case k.Role == store.KeyNotConfigured:
			out.NotConfigured = append(out.NotConfigured, k.KeyID)
		case k.Error != "":
			out.Failing = append(out.Failing, k.KeyID)
		case k.Removable:
			out.Removable = append(out.Removable, k.KeyID)
		}
		if k.Role == store.KeyPrevious && k.Items > 0 {
			out.Needed = append(out.Needed, k.KeyID)
		}
	}
	return out
}

// GET /admin/v1/readiness. Only this report, not the public trust page, calls the key services.
func (s *Server) getReadiness(w http.ResponseWriter, r *http.Request) {
	f, err := s.readinessFacts(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f.StoredKeys = s.storedKeys(r.Context())
	rep := readiness.Evaluate(f)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, rep)
}

// GET /admin/v1/readiness/controls/{id}/tenants: one tenant control's result for every active organisation, by slug,
// a page at a time; the report names only the first ones that fail. The cursor is the last slug of the page before.
func (s *Server) listControlTenants(w http.ResponseWriter, r *http.Request) {
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	status := readiness.Status(r.URL.Query().Get("status"))
	switch status {
	case "", readiness.Pass, readiness.Fail, readiness.NotApplicable:
	default:
		problem(w, http.StatusBadRequest, "bad-request", `status must be one of "fail", "not-applicable", "pass"`)
		return
	}
	after, err := page.TextAfter("control")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id := r.PathValue("id")
	if _, ok := readiness.TenantResults(readiness.Facts{}, id); !ok {
		problem(w, http.StatusNotFound, "not-found", "no control of organisations has this id")
		return
	}
	f, err := s.tenantFacts(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	all, _ := readiness.TenantResults(f, id)
	items, next := []readiness.TenantResult{}, ""
	for _, t := range all {
		if t.Slug <= after || status != "" && t.Status != status {
			continue
		}
		if len(items) == page.Size() {
			next = store.TextCursor("control", items[len(items)-1].Slug)
			break
		}
		items = append(items, t)
	}
	writeJSON(w, http.StatusOK, listPage(items, next))
}

func evidenceKinds() []string {
	out := make([]string, 0, len(readiness.EvidenceKinds))
	for k := range readiness.EvidenceKinds {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (s *Server) recordEvidence(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind    string          `json:"kind"`
		Passed  *bool           `json:"passed"`
		Details json.RawMessage `json:"details"`
	}
	if !decode(w, r, &in) {
		return
	}
	if _, ok := readiness.EvidenceKinds[in.Kind]; !ok {
		problem(w, http.StatusUnprocessableEntity, "invalid", "kind must be one of "+joinQuoted(evidenceKinds()))
		return
	}
	if in.Passed == nil {
		problem(w, http.StatusUnprocessableEntity, "invalid", "passed is required")
		return
	}
	limit := 16 << 10
	if in.Kind == appevidence.Kind {
		limit = appevidence.MaxDetails
	}
	if d := bytes.TrimSpace(in.Details); len(d) > 0 && (d[0] != '{' || len(d) > limit) {
		problem(w, http.StatusUnprocessableEntity, "invalid", fmt.Sprintf("details must be a JSON object of at most %d KiB", limit>>10))
		return
	}
	p := principalFrom(r.Context())
	token := p.OperatorTokenID != uuid.Nil
	if in.Kind == appevidence.Kind {
		d, err := appevidence.Parse(in.Details, *in.Passed, time.Now())
		if err != nil {
			problem(w, http.StatusUnprocessableEntity, "invalid", err.Error())
			return
		}
		// a kit run sets what customers are told about an app: a token records it only for the app its scope names,
		// and the record says who recorded it (review H1)
		by := "an operator's own sign-in"
		switch {
		case token && !slices.Contains(p.OperatorScopes, store.AppConformanceScopePrefix+d.App):
			s.auditDenied(r, "operator-token-scope")
			problemWith(w, http.StatusForbidden, "operator-token-scope", "this operator token may not record test runs "+
				"of "+d.App+": that needs the scope "+store.AppConformanceScopePrefix+d.App,
				map[string]any{"scope": store.AppConformanceScopePrefix + d.App})
			return
		case token:
			by = "operator token " + strconv.Quote(p.OperatorTokenName)
		case !personalOperator(w, r):
			return
		}
		rec, err := s.store.RecordKitEvidence(r.Context(), operatorScope(r), d, *in.Passed, in.Details, by)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		s.trust.reset()
		s.levels.reset()
		writeJSON(w, http.StatusCreated, rec)
		return
	}
	if token && !slices.Contains(p.OperatorScopes, "evidence:write") {
		s.auditDenied(r, "operator-token-scope")
		problemWith(w, http.StatusForbidden, "operator-token-scope", "this operator token lacks the scope "+
			"evidence:write this endpoint needs", map[string]any{"scope": "evidence:write"})
		return
	}
	rec, err := s.store.RecordEvidence(r.Context(), operatorScope(r), in.Kind, *in.Passed, in.Details)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.trust.reset()
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) listEvidence(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	if _, ok := readiness.EvidenceKinds[kind]; kind != "" && !ok {
		problem(w, http.StatusBadRequest, "bad-request", "kind must be one of "+joinQuoted(evidenceKinds()))
		return
	}
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	before, ok := idCursor(w, page)
	if !ok {
		return
	}
	items, err := s.store.EvidenceBefore(r.Context(), operatorScope(r), kind, nil, before, page.Size()+1)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listPage(cutPage(items, page,
		func(e store.EvidenceRecord) string { return strconv.FormatInt(e.ID, 10) })))
}

func joinQuoted(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += ", "
		}
		out += strconv.Quote(x)
	}
	return out
}
