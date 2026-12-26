// SPDX-License-Identifier: Apache-2.0

// Package readiness evaluates an installation's controls against its real state and reports the gaps
// (TS24, technical specification §15). It never claims compliance: a passing control is evidence that a setting is
// in place, not an audit opinion.
package readiness

import (
	"encoding/json"
	"math"
	"time"

	"github.com/google/uuid"
)

// Notice goes with every report and trust page.
const Notice = "Readiness shows which controls are in place on this installation and the evidence for them. " +
	"It is not an audit and does not certify compliance with any framework; mappings are indicative and an " +
	"auditor decides."

// Install is what maturad knows about its own configuration.
type Install struct {
	Product         string
	Env             string // development, staging, production
	Auth            string // oidc or dev
	KEKConfigured   bool   // a key-encryption key is configured (not a random key for the run)
	KEKProvider     string // local, transit, awskms, gcpkms or azurekv ("" counts as local)
	TenantKeys      bool   // tenant secrets are sealed under per-tenant keys, destroyed on deletion
	SMTPConfigured  bool
	MetricsEnabled  bool
	PublicURL       string
	TrustPage       bool
	SecurityContact string
	Region          string // where the installation runs, in the operator's words; empty: not said
	// OperatorServiceAccounts: clients' service accounts holding the operator role may use it
	OperatorServiceAccounts bool
	OperatorSecondFactor    bool // maturad asks an operator for proof of a second factor
	TrustedProxies          int  // address ranges of MATURA_TRUSTED_PROXIES
	// MaxTokenLifetime is the longest access token maturad accepts (MATURA_MAX_TOKEN_LIFETIME); zero: tokens are not
	// checked (development sign-in).
	MaxTokenLifetime time.Duration
	// TokenLifetimes says what this replica has seen of verified tokens: the longest lifetime and how many it refused
	// for living too long; nil: nothing is recorded.
	TokenLifetimes func() (longest time.Duration, refused int64)
	// IsolationEvery is how often the isolation check runs (MATURA_ISOLATION_CHECK_EVERY); zero is the default, a day;
	// negative: it is off, and a result is held to the same age as with the default.
	IsolationEvery time.Duration
}

// AppIsolation is the latest isolation check of one app's service (ADR 0012 §8), for install-app-isolation.
type AppIsolation struct {
	App     string
	Service string
	// Result is passed, findings, unproven or failed; "" when no check has finished yet.
	Result string
	// At is when it finished; nil when none has.
	At *time.Time
	// Current is false when the app's data map changed after the check ran.
	Current bool
}

// Chain is the result of verifying one audit hash chain.
type Chain struct {
	OK     bool
	Events int64
	Reason string // first break, when not OK
	New    bool   // of a tenant so new that its first check is still to come
}

// Tenant is one tenant's posture.
type Tenant struct {
	ID                  uuid.UUID
	Slug                string
	Kind                string // company, shared, personal
	Status              string
	PolicySet           bool
	RequireMFA          bool
	SessionMaxAge       *int
	IdleTimeout         *int
	AllowedEmailDomains int
	IPAllowlist         int
	SinksActive         int // audit destinations delivering
	SinksFailing        int
	Audit               Chain
	LastAccessReview    *time.Time // newest completed access review
	Agents              int        // active agents and service accounts
	AgentsWithoutOwner  int
	Oversight90d        int // human oversight records in the last 90 days
	RetentionDays       int // days the audit log is kept (0: unknown)
	LegalHold           bool
	// SSOCertificateExpiresAt is when the SAML identity provider's signing certificate expires; nil: none known
	SSOCertificateExpiresAt *time.Time
	DomainsFailingCheck     []string // verified domains whose TXT record was not found at the last check
}

// Webhooks sums up the app webhook endpoints.
type Webhooks struct {
	Active   int   // not disabled
	Failing  int   // in the failing state
	Failed   int   // stopped until an operator restarts them
	Dropped  int64 // events given up on after 24 hours, over all endpoints
	Disabled int
}

// OperatorToken is a live operator API token (POST /admin/v1/operator-tokens), for install-operator-tokens.
type OperatorToken struct {
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	ExpiresAt  time.Time
}

// Evidence is one recorded piece of evidence (POST /admin/v1/evidence), kept in the installation audit chain.
type Evidence struct {
	ID         int64           `json:"id"`
	Kind       string          `json:"kind"`
	Passed     bool            `json:"passed"`
	Details    json.RawMessage `json:"details"`
	RecordedAt time.Time       `json:"recorded_at"`
	RecordedBy string          `json:"recorded_by"`
	Seq        int64           `json:"seq"`  // position in the installation audit chain
	Hash       string          `json:"hash"` // the audit event's hash
}

// EvidenceKinds are the kinds POST /admin/v1/evidence accepts, with how long one stays current.
var EvidenceKinds = map[string]time.Duration{
	"restore-test":       35 * 24 * time.Hour,
	"vulnerability-scan": 35 * 24 * time.Hour,
	"access-review":      92 * 24 * time.Hour,
	"app-conformance":    30 * 24 * time.Hour, // a kit run (internal/conformance/evidence.MaxAge); not a control of its own
}

// StoredKeys says whether the stored secrets open with the configured key-encryption keys. Key ids only.
type StoredKeys struct {
	CheckFailed      bool     // the check did not finish
	UnopenableItems  int      // stored items naming a key that is not configured
	NotConfigured    []string // those keys
	Failing          []string // configured keys that did not open a stored item
	PreviousKeyItems int      // stored items that still need a previous key
	Needed           []string // the previous keys they need
	Removable        []string // previous keys no stored item needs
}

// Facts is everything the controls are evaluated against.
type Facts struct {
	Now          time.Time
	Install      Install
	Installation Chain // the installation audit chain
	Tenants      []Tenant
	Webhooks     Webhooks
	// OperatorTokens are the live operator API tokens
	OperatorTokens []OperatorToken
	// AppIsolation are the latest isolation checks of the apps that have a data map and a check login registered
	AppIsolation []AppIsolation
	// UntrustedForwarded counts the requests this replica got, since it started, with X-Forwarded-For from an address
	// that is not a trusted proxy.
	UntrustedForwarded int64
	StoredKeys         *StoredKeys // nil: not checked
	// DatabaseRole says why row-level security does not bind maturad's database role; empty when it does.
	DatabaseRole string
	Latest       map[string]*Evidence // newest evidence of each kind
	Recent       map[string]int       // evidence of each kind in the last 90 days
	// AccessChangesPending counts organisations whose one-time change to access only through roles has not run yet
	// (docs/review/2026-11-30-portals-roles-linking.md §2.5); not a control, reported beside them
	AccessChangesPending int
}

type Status string

const (
	Pass          Status = "pass"
	Fail          Status = "fail"
	NotApplicable Status = "not-applicable"
	// ByChoice is a CustomerChoice control that some, or no, organisations chose: not a failure of the installation,
	// and not in place everywhere either
	ByChoice Status = "by-choice"
)

// Kind says how a control counts.
type Kind string

const (
	// Required: the installation answers for it. A tenant control of this kind fails when any organisation fails it.
	Required Kind = "required"
	// CustomerChoice: each organisation decides for itself. It never fails; it scores by the share that chose it.
	CustomerChoice Kind = "customer-choice"
	// Informational: reported and never scored, because it describes one replica since it started, or Matura itself.
	Informational Kind = "informational"
)

// Ref is a framework clause a control contributes to.
type Ref struct {
	Framework string `json:"framework"`
	ID        string `json:"id"`
}

// Result is one control evaluated.
type Result struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Scope    string `json:"scope"` // installation or tenant
	Kind     Kind   `json:"kind"`
	Status   Status `json:"status"`
	Evidence string `json:"evidence"`
	Fix      string `json:"fix"`
	Docs     string `json:"docs"`
	Public   bool   `json:"public"`
	Optional bool   `json:"optional"`
	Refs     []Ref  `json:"refs"`
	// Tenant controls: how many of the organisations it applies to pass, and the first 20 that do not
	Passing *int           `json:"passing,omitempty"`
	Total   *int           `json:"total,omitempty"`
	Tenants []TenantResult `json:"tenants,omitempty"`
}

type TenantResult struct {
	TenantID uuid.UUID `json:"tenant_id"`
	Slug     string    `json:"slug"`
	Status   Status    `json:"status"`
	Evidence string    `json:"evidence"`
}

// Summary holds the settings policy templates are filled from.
type Summary struct {
	Product              string `json:"product"`
	PublicURL            string `json:"public_url"`
	Environment          string `json:"environment"`
	Auth                 string `json:"auth"`
	Region               string `json:"region,omitempty"` // where the installation runs (MATURA_REGION)
	Tenants              int    `json:"tenants"`          // active tenants
	TenantsMFA           int    `json:"tenants_mfa"`
	TenantsSessionLimits int    `json:"tenants_session_limits"`
	TenantsDomains       int    `json:"tenants_domain_restricted"`
	TenantsIPAllowlist   int    `json:"tenants_ip_allowlist"`
	TenantsAuditStream   int    `json:"tenants_audit_streaming"`
	LegalHolds           int    `json:"legal_holds"` // tenants whose audit log is under legal hold
	// the shortest and longest time active tenants' audit logs are kept; 0: no active tenant
	AuditRetentionMinDays int        `json:"audit_retention_min_days"`
	AuditRetentionMaxDays int        `json:"audit_retention_max_days"`
	AuditChains           int        `json:"audit_chains"`
	AuditChainsOK         int        `json:"audit_chains_verified"`
	LastRestoreTest       *time.Time `json:"last_restore_test"`
	LastRestorePassed     bool       `json:"last_restore_test_passed"`
	RestoreTests90d       int        `json:"restore_tests_90d"`
	LastAccessReview      *time.Time `json:"last_access_review"`
	LastVulnScan          *time.Time `json:"last_vulnerability_scan"`
}

// Report is the answer of GET /admin/v1/readiness.
type Report struct {
	GeneratedAt time.Time `json:"generated_at"`
	Product     string    `json:"product"`
	Notice      string    `json:"notice"`
	// Score is the percentage of the controls that apply and count that pass, one decimal; a ByChoice control counts by
	// the share of organisations that chose it. 100 means every one, in every organisation.
	Score         float64  `json:"score"`
	Passed        int      `json:"passed"`
	Failed        int      `json:"failed"`
	ByChoice      int      `json:"by_choice"`
	NotApplicable int      `json:"not_applicable"`
	Informational int      `json:"informational"` // not scored, whatever their status
	Controls      []Result `json:"controls"`
	Summary       Summary  `json:"summary"`
	// AccessChangesPending counts organisations whose change to access only through roles has not run yet: the
	// worker that holds the leader lock runs it within seconds of the upgrade, so more than 0 for long means it is not
	// running (matura check says so)
	AccessChangesPending int `json:"access_changes_pending"`
}

// Evaluate runs every control in the catalogue against the facts.
func Evaluate(f Facts) Report {
	r := Report{GeneratedAt: f.Now.UTC(), Product: f.Install.Product, Notice: Notice, Controls: []Result{}}
	shares := 0.0
	for _, c := range Catalogue {
		res := c.evaluate(f)
		switch {
		case res.Kind == Informational:
			r.Informational++
		case res.Status == Pass:
			r.Passed++
		case res.Status == Fail:
			r.Failed++
		case res.Status == ByChoice:
			r.ByChoice++
			shares += float64(*res.Passing) / float64(*res.Total)
		default:
			r.NotApplicable++
		}
		r.Controls = append(r.Controls, res)
	}
	r.Score = Score(float64(r.Passed)+shares, r.Passed+r.Failed+r.ByChoice)
	r.Summary = summarise(f)
	r.AccessChangesPending = f.AccessChangesPending
	return r
}

// Score is passed/applicable as a percentage with one decimal; 0 when nothing applies, and 100 only when all pass.
func Score(passed float64, applicable int) float64 {
	if applicable == 0 {
		return 0
	}
	s := math.Round(1000*passed/float64(applicable)) / 10
	if s == 100 && passed < float64(applicable) {
		return 99.9
	}
	return s
}

func summarise(f Facts) Summary {
	s := Summary{Product: f.Install.Product, PublicURL: f.Install.PublicURL, Environment: f.Install.Env,
		Auth: f.Install.Auth, Region: f.Install.Region, AuditChains: 1}
	if f.Installation.OK {
		s.AuditChainsOK++
	}
	for _, t := range f.Tenants {
		if t.Status != "active" {
			continue
		}
		s.Tenants++
		if !t.Audit.New {
			s.AuditChains++
		}
		if t.Audit.OK {
			s.AuditChainsOK++
		}
		if d := t.RetentionDays; d > 0 {
			if s.AuditRetentionMinDays == 0 || d < s.AuditRetentionMinDays {
				s.AuditRetentionMinDays = d
			}
			s.AuditRetentionMaxDays = max(s.AuditRetentionMaxDays, d)
		}
		if t.LegalHold {
			s.LegalHolds++
		}
		if t.RequireMFA {
			s.TenantsMFA++
		}
		if t.SessionMaxAge != nil && t.IdleTimeout != nil {
			s.TenantsSessionLimits++
		}
		if t.AllowedEmailDomains > 0 {
			s.TenantsDomains++
		}
		if t.IPAllowlist > 0 {
			s.TenantsIPAllowlist++
		}
		if t.SinksActive > 0 && t.SinksFailing == 0 {
			s.TenantsAuditStream++
		}
	}
	if e := f.Latest["restore-test"]; e != nil {
		at := e.RecordedAt
		s.LastRestoreTest, s.LastRestorePassed = &at, e.Passed
	}
	s.RestoreTests90d = f.Recent["restore-test"]
	if e := f.Latest["access-review"]; e != nil {
		at := e.RecordedAt
		s.LastAccessReview = &at
	}
	if e := f.Latest["vulnerability-scan"]; e != nil {
		at := e.RecordedAt
		s.LastVulnScan = &at
	}
	return s
}
