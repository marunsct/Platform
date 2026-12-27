// SPDX-License-Identifier: Apache-2.0

package readiness

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// DocsBase is where each control's guide section lives; the anchor is the control id.
const DocsBase = "https://github.com/marunsct/Platform/blob/main/docs/guide/readiness.md"

// Control is one entry of the catalogue. Installation controls set install; tenant controls set tenant, which
// returns NotApplicable for tenants the control does not cover.
type Control struct {
	ID       string
	Title    string
	Scope    string // installation or tenant
	Kind     Kind   // "" counts as Required
	Public   bool   // shown on the trust page
	Optional bool   // only counted when configured
	Fix      string
	Refs     []Ref
	// share is what the trust page says of a public CustomerChoice control; %s is the percentage
	share   string
	install func(Facts) (Status, string)
	tenant  func(Facts, Tenant) (Status, string)
}

const (
	soc2  = "SOC 2"              // AICPA Trust Services Criteria (2017, revised points of focus 2022)
	iso   = "ISO/IEC 27001:2022" // Annex A
	gdpr  = "GDPR"               // Regulation (EU) 2016/679
	aiAct = "EU AI Act"          // Regulation (EU) 2024/1689
	iso42 = "ISO/IEC 42001:2023" // AI management system, Annex A
	scIns = "installation"
	scTen = "tenant"
)

func refs(pairs ...string) []Ref {
	out := make([]Ref, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, Ref{Framework: pairs[i], ID: pairs[i+1]})
	}
	return out
}

func check(ok bool, yes, no string) (Status, string) {
	if ok {
		return Pass, yes
	}
	return Fail, no
}

func storedKeys(f Facts) (Status, string) {
	k := f.StoredKeys
	switch {
	case k == nil:
		return NotApplicable, "stored secrets were not checked"
	case k.CheckFailed:
		return Fail, "stored secrets could not be checked against the configured keys (see maturad's log)"
	case k.UnopenableItems > 0 || len(k.Failing) > 0:
		var why []string
		if k.UnopenableItems > 0 {
			why = append(why, fmt.Sprintf("%d stored items cannot be opened: they name keys that are not configured (%s)",
				k.UnopenableItems, strings.Join(k.NotConfigured, ", ")))
		}
		if len(k.Failing) > 0 {
			why = append(why, "configured keys that did not open a stored item: "+strings.Join(k.Failing, ", "))
		}
		return Fail, strings.Join(why, "; ")
	case k.PreviousKeyItems > 0:
		return Pass, fmt.Sprintf("stored secrets name configured keys; %d still need a previous key (%s): rewrap before "+
			"removing it", k.PreviousKeyItems, strings.Join(k.Needed, ", "))
	case len(k.Removable) > 0:
		return Pass, "no stored item needs a previous key; these can be removed: " + strings.Join(k.Removable, ", ")
	}
	return Pass, "every stored secret is sealed under the current key"
}

func tokenLifetime(f Facts) (Status, string) {
	limit := f.Install.MaxTokenLifetime
	if limit == 0 || f.Install.TokenLifetimes == nil {
		return NotApplicable, "access tokens are not verified on this installation"
	}
	longest, refused := f.Install.TokenLifetimes()
	switch {
	case limit > longestSafeToken:
		return Fail, fmt.Sprintf("MATURA_MAX_TOKEN_LIFETIME is %s: apps' SDKs forget a revocation after 15 minutes, so "+
			"a revoked token that lives longer than %s works in them again", limit, longestSafeToken)
	case refused > 0:
		return Fail, fmt.Sprintf("this replica refused %d tokens since it started because they live longer than %s "+
			"(the longest: %s): the people and apps holding them cannot use Matura", refused, limit, longest)
	case longest == 0:
		return NotApplicable, "this replica has verified no access token since it started"
	}
	return Pass, fmt.Sprintf("tokens living longer than %s are refused; the longest this replica has seen lives %s",
		limit, longest)
}

// longestSafeToken is the longest access token whose revocation every SDK still holds when the token expires.
const longestSafeToken = 10 * time.Minute

func trustedProxies(f Facts) (Status, string) {
	n, seen := f.Install.TrustedProxies, f.UntrustedForwarded
	switch {
	case n == 0 && seen == 0:
		return NotApplicable, "MATURA_TRUSTED_PROXIES is not set, and this replica has had no request with " +
			"X-Forwarded-For: nothing shows a proxy in front of it"
	case n == 0:
		return Fail, fmt.Sprintf("MATURA_TRUSTED_PROXIES is not set and this replica has had %d requests with "+
			"X-Forwarded-For: behind a proxy every client then has the proxy's address, in IP allow-lists, the audit "+
			"log and the rate limits", seen)
	case seen > 0:
		return Pass, fmt.Sprintf("%d trusted address ranges; %d requests since this replica started carried "+
			"X-Forwarded-For from elsewhere and it was not believed (a proxy missing from the list, or clients that "+
			"send the header themselves)", n, seen)
	}
	return Pass, fmt.Sprintf("%d trusted address ranges; no request has carried X-Forwarded-For from elsewhere", n)
}

// defaultIsolationEvery is the period of the isolation check when none is set, as the store has it.
const defaultIsolationEvery = 24 * time.Hour

// isolationStaleAfter is how old a passing isolation check may be: three periods, and at least three days.
func isolationStaleAfter(every time.Duration) time.Duration { return max(3*every, 72*time.Hour) }

// isolationWords say what a result other than passed means, for the evidence.
var isolationWords = map[string]string{"findings": "found a problem", "unproven": "could not show the separation",
	"failed": "could not be made"}

// idleOperatorToken is how long an operator token may go unused before install-operator-tokens asks for it to be
// revoked.
const idleOperatorToken = 30 * 24 * time.Hour

// Catalogue is every control, in report order. Mappings are deliberately conservative: a control is listed against
// a clause only where it is a direct, technical contribution to it.
var Catalogue = []Control{
	{
		ID: "install-kek", Title: "Stored secrets are encrypted under an operator-held key", Scope: scIns, Public: true,
		Fix:  "Set MATURA_KEK to 32 random bytes, base64 (openssl rand -base64 32), and back it up apart from the database.",
		Refs: refs(soc2, "CC6.1", iso, "A.8.24", gdpr, "Art. 32(1)(a)"),
		install: func(f Facts) (Status, string) {
			if p := f.Install.KEKProvider; p != "" && p != "local" && f.Install.KEKConfigured {
				return Pass, "secrets are sealed with AES-256-GCM envelope encryption under a " + p +
					" key-encryption key that maturad never holds"
			}
			return check(f.Install.KEKConfigured, "MATURA_KEK is set; secrets are sealed with AES-256-GCM envelope encryption",
				"MATURA_KEK is not set: a random key is used for this run")
		},
	},
	{
		ID: "install-stored-keys", Title: "Every stored secret opens with a configured key", Scope: scIns,
		Fix: "Configure the key that sealed them as an earlier key (MATURA_KEK_PREVIOUS or MATURA_KEK_PREVIOUS_<n>_*), " +
			"check maturad may use it, then POST /admin/v1/keys:rewrap. GET /admin/v1/keys shows what each key still seals.",
		install: storedKeys,
	},
	{
		ID: "install-tenant-keys", Title: "Each tenant's secrets are sealed under its own key, destroyed when it is deleted",
		Scope: scIns, Public: true,
		Fix:  "Leave MATURA_TENANT_KEYS on (the default): tenant secrets and app data keys are sealed under per-tenant keys, which are erased when a tenant is deleted.",
		Refs: refs(iso, "A.8.10", iso, "A.8.24", gdpr, "Art. 17", gdpr, "Art. 32(1)(a)"),
		install: func(f Facts) (Status, string) {
			return check(f.Install.TenantKeys, "tenant keys are on: deleting a tenant destroys its keys, so its sealed data "+
				"cannot be read from the live installation again; backups can open it until they expire, unless the tenant "+
				"brought its own key and destroyed it",
				"tenant keys are off (MATURA_TENANT_KEYS=off): tenant secrets are sealed under the installation key only")
		},
	},
	{
		ID: "install-database-role", Title: "The database enforces tenant isolation on maturad's role", Scope: scIns,
		Public: true,
		Fix: "Point MATURA_DATABASE_URL at a role with LOGIN NOSUPERUSER NOBYPASSRLS that owns no tables, not at the " +
			"owner that runs migrations.",
		Refs: refs(soc2, "CC6.1", iso, "A.8.3", gdpr, "Art. 32(1)(b)"),
		install: func(f Facts) (Status, string) {
			return check(f.DatabaseRole == "", "row-level security binds maturad's database role", f.DatabaseRole)
		},
	},
	{
		ID: "install-oidc", Title: "People sign in through OpenID Connect", Scope: scIns, Public: true,
		Fix:  "Set MATURA_AUTH=oidc and MATURA_ISSUER to the Keycloak realm URL.",
		Refs: refs(soc2, "CC6.1", iso, "A.8.5"),
		install: func(f Facts) (Status, string) {
			return check(f.Install.Auth == "oidc", "MATURA_AUTH=oidc: bearer tokens are verified against the issuer's keys",
				"MATURA_AUTH="+f.Install.Auth+": request headers are trusted without verification")
		},
	},
	{
		ID: "install-token-lifetime", Title: "Access tokens are short-lived", Scope: scIns, Kind: Informational,
		Fix: "Set the access token lifespan of the realm, and of any client that overrides it, to at most " +
			"MATURA_MAX_TOKEN_LIFETIME, and leave that at 10 minutes or less.",
		Refs:    refs(soc2, "CC6.1", iso, "A.8.5"),
		install: tokenLifetime,
	},
	{
		ID: "install-operator-sign-in", Title: "Operator access takes a person's sign-in with a second factor",
		Scope: scIns,
		Fix: "Set MATURA_OPERATOR_SECOND_FACTOR=required, leave MATURA_OPERATOR_SERVICE_ACCOUNTS off and give " +
			"scripts a person's access token.",
		Refs: refs(iso, "A.8.2", iso, "A.8.5"),
		install: func(f Facts) (Status, string) {
			var gaps []string
			if !f.Install.OperatorSecondFactor {
				gaps = append(gaps, "MATURA_OPERATOR_SECOND_FACTOR is off: maturad does not ask operators for proof "+
					"of a second factor")
			}
			if f.Install.OperatorServiceAccounts {
				gaps = append(gaps, "MATURA_OPERATOR_SERVICE_ACCOUNTS=on: a client's secret alone gives operator access")
			}
			return check(gaps == nil, "operator access takes a person's own sign-in that had a second factor; a "+
				"client's service account is refused", strings.Join(gaps, "; "))
		},
	},
	{
		ID: "install-operator-tokens", Title: "Operator API tokens are in use, scoped and short-lived", Scope: scIns,
		Fix: "Revoke the operator tokens nothing has used for 30 days (DELETE /admin/v1/operator-tokens/{id}), and give " +
			"each job a token of its own with only the scopes it needs.",
		Refs: refs(soc2, "CC6.2", iso, "A.5.18", iso, "A.8.2"),
		install: func(f Facts) (Status, string) {
			if len(f.OperatorTokens) == 0 {
				return NotApplicable, "no live operator tokens"
			}
			var idle []string
			for _, t := range f.OperatorTokens {
				switch {
				case t.LastUsedAt == nil && f.Now.Sub(t.CreatedAt) > idleOperatorToken:
					idle = append(idle, fmt.Sprintf("%q (made %s, never used)", t.Name, t.CreatedAt.Format(time.DateOnly)))
				case t.LastUsedAt != nil && f.Now.Sub(*t.LastUsedAt) > idleOperatorToken:
					idle = append(idle, fmt.Sprintf("%q (last used %s)", t.Name, t.LastUsedAt.Format(time.DateOnly)))
				}
			}
			ev := fmt.Sprintf("%d live operator tokens, each scoped and expiring within 90 days", len(f.OperatorTokens))
			return check(idle == nil, ev+"; every one used in the last 30 days",
				ev+"; unused for over 30 days: "+strings.Join(idle, ", "))
		},
	},
	{
		ID: "install-production", Title: "Development mode is off", Scope: scIns, Public: true,
		Fix:  "Set MATURA_ENV=production (or staging for a test installation).",
		Refs: refs(iso, "A.8.31"),
		install: func(f Facts) (Status, string) {
			return check(f.Install.Env != "development", "MATURA_ENV="+f.Install.Env,
				"MATURA_ENV=development: development shortcuts (plain-HTTP webhooks, header sign-in) are allowed")
		},
	},
	{
		ID: "install-tls", Title: "The public address uses HTTPS", Scope: scIns, Public: true,
		Fix:  "Put maturad behind a TLS-terminating proxy and set MATURA_PUBLIC_URL to its https:// address.",
		Refs: refs(soc2, "CC6.7", iso, "A.8.24", gdpr, "Art. 32(1)(a)"),
		install: func(f Facts) (Status, string) {
			u, err := url.Parse(f.Install.PublicURL)
			return check(err == nil && u.Scheme == "https", "MATURA_PUBLIC_URL is "+f.Install.PublicURL,
				"MATURA_PUBLIC_URL is "+f.Install.PublicURL+", not https")
		},
	},
	{
		ID: "install-trusted-proxies", Title: "Client addresses behind a proxy are the clients' own", Scope: scIns,
		Kind: Informational,
		Fix: "Set MATURA_TRUSTED_PROXIES (the chart's trustedProxies) to the addresses or CIDR ranges your reverse " +
			"proxy or ingress controller connects from.",
		Refs:    refs(soc2, "CC6.6", iso, "A.8.15"),
		install: trustedProxies,
	},
	{
		ID: "install-smtp", Title: "Outgoing email is configured", Scope: scIns,
		Fix: "Set MATURA_SMTP_ADDR (and MATURA_SMTP_FROM, MATURA_SMTP_USER, MATURA_SMTP_PASSWORD) to your mail relay.",
		install: func(f Facts) (Status, string) {
			return check(f.Install.SMTPConfigured, "MATURA_SMTP_ADDR is set; invitation emails are sent",
				"MATURA_SMTP_ADDR is not set: emails are queued but never sent")
		},
	},
	{
		ID: "install-metrics", Title: "Metrics are exported for monitoring", Scope: scIns,
		Fix:  "Set MATURA_METRICS_ADDR (default :6006) and scrape /metrics with Prometheus; alert on webhook and email backlogs.",
		Refs: refs(soc2, "CC7.2", iso, "A.8.16"),
		install: func(f Facts) (Status, string) {
			return check(f.Install.MetricsEnabled, "MATURA_METRICS_ADDR is set: /metrics is served on its own listener",
				"MATURA_METRICS_ADDR is empty: no metrics are exported")
		},
	},
	{
		ID: "install-audit-chain", Title: "The installation audit log verifies", Scope: scIns, Public: true,
		Fix:  "Investigate the first break reported by GET /admin/v1/audit:verify; history was changed outside maturad.",
		Refs: refs(soc2, "CC7.2", iso, "A.8.15"),
		install: func(f Facts) (Status, string) {
			c := f.Installation
			return check(c.OK, fmt.Sprintf("%d events, every hash and link recomputed", c.Events),
				chainFailure(c.Reason))
		},
	},
	{
		ID: "install-webhooks", Title: "Webhook deliveries to apps are healthy", Scope: scIns,
		Fix: "Check the failing and failed endpoints (GET /admin/v1/apps/{slug}/webhooks): fix the receiver or its URL, then send a test event. A failed endpoint also needs resuming or restarting.",
		install: func(f Facts) (Status, string) {
			w := f.Webhooks
			if w.Active == 0 {
				return NotApplicable, "no webhook endpoints"
			}
			ev := fmt.Sprintf("%d active endpoints, %d failing, %d failed and stopped, %d events dropped after 24 h in total",
				w.Active, w.Failing, w.Failed, w.Dropped)
			return check(w.Failing == 0 && w.Failed == 0, ev, ev)
		},
	},
	{
		ID: "install-restore-test", Title: "A restored backup passed its check in the last 35 days", Scope: scIns, Public: true,
		Fix:  "Run scripts/backup.sh restore-test <dir> --report <maturad URL> weekly (MATURA_TOKEN set to an operator token).",
		Refs: refs(soc2, "A1.3", iso, "A.8.13", gdpr, "Art. 32(1)(c)", gdpr, "Art. 32(1)(d)"),
		install: func(f Facts) (Status, string) {
			return evidenceStatus(f, "restore-test", "restore test")
		},
	},
	{
		ID: "install-app-isolation", Title: "Databases of the apps registered for it are checked for the separation of organisations",
		Scope: scIns, Public: true,
		Fix: "Open the app's isolation result (GET /admin/v1/apps/{slug}/isolation or matura data isolation --app NAME): " +
			"each finding says what to change in the app's database or in its data map. Then run the check again " +
			"(matura data isolation --app NAME --run).",
		Refs: refs(soc2, "CC6.1", iso, "A.8.3", gdpr, "Art. 32(1)(b)"),
		install: func(f Facts) (Status, string) {
			if len(f.AppIsolation) == 0 {
				return NotApplicable, "no app has both a data map and a registered check login"
			}
			every := f.Install.IsolationEvery
			if every <= 0 {
				every = defaultIsolationEvery
			}
			var bad []string
			for _, a := range f.AppIsolation {
				name := a.App
				if a.Service != "main" {
					name += "/" + a.Service
				}
				switch {
				case a.Result == "" || a.At == nil:
					bad = append(bad, name+" (not checked yet)")
				case a.Result != "passed":
					bad = append(bad, fmt.Sprintf("%s (%s on %s)", name, isolationWords[a.Result], a.At.UTC().Format(time.DateOnly)))
				case !a.Current:
					bad = append(bad, name+" (its data map changed since the last check)")
				case f.Now.Sub(*a.At) > isolationStaleAfter(every):
					bad = append(bad, fmt.Sprintf("%s (last passed on %s, too long ago)", name, a.At.UTC().Format(time.DateOnly)))
				}
			}
			ev := fmt.Sprintf("%d app services checked", len(f.AppIsolation))
			if len(bad) == 0 {
				return Pass, fmt.Sprintf("%s; each passed in the last %d days", ev, int(isolationStaleAfter(every).Hours()/24))
			}
			return Fail, fmt.Sprintf("%s; %d without a current pass: %s", ev, len(bad), strings.Join(bad, ", "))
		},
	},
	{
		ID: "install-access-review", Title: "A review of who has access was recorded in the last 92 days", Scope: scIns, Public: true,
		Fix:  "Review operators, tenant owners and admins, then record it: POST /admin/v1/evidence {\"kind\":\"access-review\",\"passed\":true,\"details\":{...}}.",
		Refs: refs(soc2, "CC6.2", soc2, "CC6.3", iso, "A.5.18"),
		install: func(f Facts) (Status, string) {
			return evidenceStatus(f, "access-review", "access review")
		},
	},
	{
		ID: "install-vulnerability-scan", Title: "A passed vulnerability scan was recorded in the last 35 days", Scope: scIns, Public: true,
		Fix:  "Scan the deployed images (e.g. Trivy or Grype) monthly or on release, then record it: POST /admin/v1/evidence {\"kind\":\"vulnerability-scan\",...}.",
		Refs: refs(soc2, "CC7.1", iso, "A.8.8"),
		install: func(f Facts) (Status, string) {
			return evidenceStatus(f, "vulnerability-scan", "vulnerability scan")
		},
	},
	{
		ID: "tenant-audit-chain", Title: "Every tenant's audit log verifies", Scope: scTen, Public: true,
		Fix:  "Investigate the first break reported by GET /v1/tenants/{tid}/audit:verify; history was changed outside maturad.",
		Refs: refs(soc2, "CC7.2", iso, "A.8.15"),
		tenant: func(_ Facts, t Tenant) (Status, string) {
			if t.Audit.New {
				return NotApplicable, "a new organisation, whose first check is still to come"
			}
			return check(t.Audit.OK, fmt.Sprintf("%d events verified", t.Audit.Events), chainFailure(t.Audit.Reason))
		},
	},
	{
		ID: "tenant-access-review", Title: "Organisations review who has access at least quarterly", Scope: scTen, Kind: CustomerChoice,
		Fix:  "Owners or admins start one with POST /v1/tenants/{tid}/access-reviews and complete it; un-reviewed access is revoked at its deadline.",
		Refs: refs(soc2, "CC6.2", soc2, "CC6.3", iso, "A.5.18"),
		tenant: func(f Facts, t Tenant) (Status, string) {
			if t.Kind == "personal" {
				return NotApplicable, "personal tenant"
			}
			if t.LastAccessReview == nil {
				return Fail, "no access review completed"
			}
			age := f.Now.Sub(*t.LastAccessReview)
			return check(age <= 92*24*time.Hour, "access review completed "+t.LastAccessReview.Format("2006-01-02"),
				"last access review "+t.LastAccessReview.Format("2006-01-02")+", over a quarter ago")
		},
	},
	{
		ID: "tenant-agent-accountability", Title: "Every AI agent has a person accountable for it",
		Scope: scTen, Kind: CustomerChoice, Public: true,
		share: "so for %s of the organisations that have AI agents",
		Fix:   "Give each agent an owner who is an active member: PATCH /v1/tenants/{tid}/agents/{id} {\"owner_id\": …}.",
		Refs:  refs(aiAct, "Art. 26(2)", iso42, "A.3.2"),
		tenant: func(_ Facts, t Tenant) (Status, string) {
			if t.Agents == 0 {
				return NotApplicable, "no agents"
			}
			return check(t.AgentsWithoutOwner == 0, fmt.Sprintf("all %d agents have an active owner", t.Agents),
				fmt.Sprintf("%d of %d agents have no active person as owner", t.AgentsWithoutOwner, t.Agents))
		},
	},
	{
		ID: "tenant-agent-oversight", Title: "People oversee what AI agents do, and it is recorded",
		Scope: scTen, Kind: CustomerChoice, Public: true,
		share: "recorded in the last 90 days for %s of the organisations that have AI agents",
		Fix:   "Have the app record approvals, rejections, overrides and stops with POST /v1/apps/{app}/tenants/{tid}/oversight, and require consent for delegated agents.",
		Refs:  refs(aiAct, "Art. 14", aiAct, "Art. 26(5)", iso42, "A.9.2"),
		tenant: func(_ Facts, t Tenant) (Status, string) {
			if t.Agents == 0 {
				return NotApplicable, "no agents"
			}
			return check(t.Oversight90d > 0, fmt.Sprintf("%d human oversight records in the last 90 days", t.Oversight90d),
				"agents are active but no human oversight was recorded in the last 90 days")
		},
	},
	{
		ID: "tenant-agent-logs", Title: "Changes AI agents make in Matura are logged and kept at least six months",
		Scope: scTen, Kind: Informational,
		Fix:  "Keep audit_retention at 183 days or more (maturad does not purge earlier for tenants with agents).",
		Refs: refs(aiAct, "Art. 12", aiAct, "Art. 26(6)", iso42, "A.6.2.8"),
		tenant: func(_ Facts, t Tenant) (Status, string) {
			if t.Agents == 0 {
				return NotApplicable, "no agents"
			}
			days := max(t.RetentionDays, 183)
			return Pass, fmt.Sprintf("the changes agents make in Matura, on their own or for a person, are in the hash-chained "+
				"audit log, kept %d days", days)
		},
	},
	{
		ID: "tenant-security-policy", Title: "Each organisation has a security policy", Scope: scTen, Kind: CustomerChoice,
		Fix:  "Owners or admins save one on the portal's Settings page (Security policy) or with PUT /v1/tenants/{tid}/security-policy.",
		Refs: refs(soc2, "CC6.1"),
		tenant: func(_ Facts, t Tenant) (Status, string) {
			if t.Kind == "personal" {
				return NotApplicable, "personal tenant"
			}
			return check(t.PolicySet, "security policy set", "no security policy: installation defaults apply")
		},
	},
	{
		ID: "tenant-mfa", Title: "Organisations require multi-factor authentication",
		Scope: scTen, Kind: CustomerChoice, Public: true,
		share: "required by %s of organisations (personal ones are not counted)",
		Fix:   "Set require_mfa: true in the tenant's security policy.",
		Refs:  refs(soc2, "CC6.1", iso, "A.8.5"),
		tenant: func(_ Facts, t Tenant) (Status, string) {
			if t.Kind == "personal" {
				return NotApplicable, "personal tenant"
			}
			return check(t.RequireMFA, "require_mfa is set; Keycloak's Matura sign-in flows enforce it",
				"require_mfa is off")
		},
	},
	{
		ID: "tenant-session-limits", Title: "Organisations limit session length and idle time", Scope: scTen, Kind: CustomerChoice,
		Fix:  "Set session_max_age and idle_timeout in the tenant's security policy.",
		Refs: refs(soc2, "CC6.1", iso, "A.8.5"),
		tenant: func(_ Facts, t Tenant) (Status, string) {
			if t.Kind == "personal" {
				return NotApplicable, "personal tenant"
			}
			return check(t.SessionMaxAge != nil && t.IdleTimeout != nil,
				"session_max_age and idle_timeout are set; enforced when tokens are issued",
				"installation default session limits")
		},
	},
	{
		ID: "tenant-invite-domains", Title: "Company invitations are limited to the company's domains", Scope: scTen, Kind: CustomerChoice,
		Fix:  "Set allowed_email_domains in the tenant's security policy.",
		Refs: refs(soc2, "CC6.2", iso, "A.5.16"),
		tenant: func(_ Facts, t Tenant) (Status, string) {
			if t.Kind != "company" {
				return NotApplicable, t.Kind + " tenant"
			}
			return check(t.AllowedEmailDomains > 0, fmt.Sprintf("%d allowed domains", t.AllowedEmailDomains),
				"invitations may go to any address")
		},
	},
	{
		ID: "tenant-audit-streaming", Title: "Company audit logs stream to the company's own systems", Scope: scTen, Kind: CustomerChoice,
		Fix:  "Add an audit destination on the portal's Audit log page (Streaming destinations) or with POST /v1/tenants/{tid}/audit/sinks, and keep it delivering.",
		Refs: refs(soc2, "CC7.2", iso, "A.8.15"),
		tenant: func(_ Facts, t Tenant) (Status, string) {
			switch {
			case t.Kind != "company":
				return NotApplicable, t.Kind + " tenant"
			case t.SinksFailing > 0:
				return Fail, fmt.Sprintf("%d of %d destinations failing", t.SinksFailing, t.SinksActive+t.SinksFailing)
			}
			return check(t.SinksActive > 0, fmt.Sprintf("%d destinations delivering", t.SinksActive), "no audit destination")
		},
	},
	{
		ID: "tenant-sso-identity-provider", Title: "Single sign-on keeps working: certificate and domains current",
		Scope: scTen,
		Fix: "Before the SAML signing certificate expires, have the identity provider publish the new one and read it " +
			"again: POST /v1/tenants/{tid}/sso:refresh. Publish the TXT record of each listed domain again, then " +
			"POST /v1/tenants/{tid}/domains/{domain}:verify.",
		Refs: refs(soc2, "CC6.1", iso, "A.8.5"),
		tenant: func(f Facts, t Tenant) (Status, string) {
			var gaps []string
			if e := t.SSOCertificateExpiresAt; e != nil && e.Sub(f.Now) < 30*24*time.Hour {
				day := e.UTC().Format("2006-01-02")
				if e.Before(f.Now) {
					gaps = append(gaps, "the identity provider's signing certificate expired on "+day)
				} else {
					gaps = append(gaps, "the identity provider's signing certificate expires on "+day)
				}
			}
			if len(t.DomainsFailingCheck) > 0 {
				gaps = append(gaps, "the TXT record of "+strings.Join(t.DomainsFailingCheck, ", ")+
					" was not found at the last check")
			}
			if t.SSOCertificateExpiresAt == nil && len(t.DomainsFailingCheck) == 0 {
				return NotApplicable, "no SAML signing certificate and no failing domain check"
			}
			ok := "domains checked"
			if e := t.SSOCertificateExpiresAt; e != nil {
				ok = "signing certificate valid until " + e.UTC().Format("2006-01-02") + "; domains checked"
			}
			return check(gaps == nil, ok, strings.Join(gaps, "; "))
		},
	},
	{
		ID: "tenant-ip-allowlist", Title: "Organisations restrict API access by network (optional)", Scope: scTen, Kind: CustomerChoice,
		Optional: true,
		Fix:      "Optional: set ip_allowlist in the tenant's security policy to its office or VPN ranges.",
		Refs:     refs(soc2, "CC6.6", iso, "A.8.20"),
		tenant: func(_ Facts, t Tenant) (Status, string) {
			if t.IPAllowlist == 0 {
				return NotApplicable, "optional; no allow-list set"
			}
			return Pass, fmt.Sprintf("%d address ranges allowed", t.IPAllowlist)
		},
	},
}

func evidenceStatus(f Facts, kind, name string) (Status, string) {
	e := f.Latest[kind]
	if e == nil {
		return Fail, "no " + name + " recorded"
	}
	day := e.RecordedAt.UTC().Format("2006-01-02")
	window := EvidenceKinds[kind]
	switch {
	case !e.Passed:
		return Fail, "last " + name + " on " + day + " failed"
	case f.Now.Sub(e.RecordedAt) > window:
		return Fail, fmt.Sprintf("last %s passed on %s, more than %d days ago", name, day, int(window/(24*time.Hour)))
	}
	return Pass, fmt.Sprintf("%s passed on %s (%d recorded in the last 90 days)", name, day, f.Recent[kind])
}

// failingListed is how many failing organisations a report names per control; TenantResults has them all.
const failingListed = 20

func (c Control) evaluate(f Facts) Result {
	res := Result{ID: c.ID, Title: c.Title, Scope: c.Scope, Kind: c.Kind, Fix: c.Fix, Docs: DocsBase + "#" + c.ID,
		Public: c.Public, Optional: c.Optional, Refs: c.Refs}
	if res.Kind == "" {
		res.Kind = Required
	}
	if res.Refs == nil {
		res.Refs = []Ref{}
	}
	if c.install != nil {
		res.Status, res.Evidence = c.install(f)
		return res
	}
	var passing, total int
	for _, t := range f.Tenants {
		if t.Status != "active" {
			continue
		}
		st, ev := c.tenant(f, t)
		switch st {
		case Pass:
			passing++
			total++
		case Fail:
			total++
			if len(res.Tenants) < failingListed {
				res.Tenants = append(res.Tenants, TenantResult{TenantID: t.ID, Slug: t.Slug, Status: st, Evidence: ev})
			}
		}
	}
	res.Passing, res.Total = &passing, &total
	switch {
	case total == 0:
		res.Status, res.Evidence = NotApplicable, "no active tenant this control applies to"
		return res
	case passing == total:
		res.Status, res.Evidence = Pass, fmt.Sprintf("%d of %d tenants", passing, total)
		return res
	}
	failing := total - passing
	var names []string
	for _, t := range res.Tenants[:min(len(res.Tenants), 5)] {
		names = append(names, t.Slug)
	}
	if failing > len(names) {
		names = append(names, fmt.Sprintf("and %d more", failing-len(names)))
	}
	if res.Kind == CustomerChoice {
		res.Status = ByChoice
		res.Evidence = fmt.Sprintf("%d of %d tenants (%s); without: %s", passing, total, percent(passing, total),
			strings.Join(names, ", "))
		return res
	}
	res.Status = Fail
	res.Evidence = fmt.Sprintf("%d of %d tenants fail: %s", failing, total, strings.Join(names, ", "))
	return res
}

// TenantResults evaluates one tenant control for every active tenant, by slug; false when no tenant control has the id.
func TenantResults(f Facts, id string) ([]TenantResult, bool) {
	for _, c := range Catalogue {
		if c.ID != id || c.tenant == nil {
			continue
		}
		out := []TenantResult{}
		for _, t := range f.Tenants {
			if t.Status == "active" {
				st, ev := c.tenant(f, t)
				out = append(out, TenantResult{TenantID: t.ID, Slug: t.Slug, Status: st, Evidence: ev})
			}
		}
		slices.SortFunc(out, func(a, b TenantResult) int { return strings.Compare(a.Slug, b.Slug) })
		return out, true
	}
	return nil, false
}

// percent is part of whole as a whole percentage, rounded down: 100% means all of them.
func percent(part, whole int) string {
	p := sharePercent(part, whole)
	if p == 0 && part > 0 {
		return "less than 1%"
	}
	return fmt.Sprintf("%d%%", p)
}

func sharePercent(part, whole int) int {
	if whole == 0 {
		return 0
	}
	return 100 * part / whole
}

// chainFailure says why a chain control fails. A chain no check has reached the end of is not known to be broken.
func chainFailure(reason string) string {
	if strings.HasPrefix(reason, "not yet verified") {
		return reason
	}
	return "chain broken: " + reason
}
