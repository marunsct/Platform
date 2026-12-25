// SPDX-License-Identifier: Apache-2.0

// Package config reads maturad's settings from the environment (technical specification §10).
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/marunsct/Platform/internal/assistant"
	"github.com/marunsct/Platform/internal/outbound"
	"github.com/marunsct/Platform/internal/ratelimit"
)

var extensionNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

type Config struct {
	Env                string // development, staging, production
	DatabaseURL        string // runtime role, subject to row-level security
	MigrateDatabaseURL string // owner role, runs migrations at start-up
	RuntimeRole        string // role that receives table privileges after migrations
	WorkerDatabaseURL  string // direct connection for the background loops' locks; default DatabaseURL
	HTTPAddr           string
	MetricsAddr        string // separate listener for /metrics; empty turns it off
	Issuer             string // Keycloak realm URL
	Audience           string
	OperatorRole       string // realm role that grants operator scope
	// OperatorServiceAccounts lets a client's service account holding the operator role use it
	// (MATURA_OPERATOR_SERVICE_ACCOUNTS=on); off by default.
	OperatorServiceAccounts bool
	// OperatorSecondFactor says whether operator access takes proof of a second factor: required or off
	// (MATURA_OPERATOR_SECOND_FACTOR); empty: the installation's default (store.OperatorSecondFactorDefault).
	OperatorSecondFactor string
	// MCPClientHosts are the hosts outside MCP clients may come from (MATURA_MCP_CLIENT_HOSTS; docs/guide/mcp-clients.md);
	// none: no program nobody registered gets a token.
	MCPClientHosts []string
	Auth           string // oidc or dev
	KEK            string // base64 key-encryption key for stored secrets
	KEKProvider    string // where the key-encryption key lives: local (MATURA_KEK), transit, awskms, gcpkms, azurekv
	InternalToken  string // shared with Keycloak's Matura extension for /internal/v1
	// InternalTokenPrevious are earlier internal tokens still accepted (MATURA_INTERNAL_TOKEN_PREVIOUS, comma
	// separated), for changing the token without a sign-in outage.
	InternalTokenPrevious []string
	// MaxTokenLifetime is the longest an access token may live, exp minus iat (MATURA_MAX_TOKEN_LIFETIME, default
	// 10 minutes). How long revocations are kept follows it.
	MaxTokenLifetime time.Duration
	EventSource      string // CloudEvents source of this installation
	PublicURL        string // where people reach maturad, for links in emails
	InviteAcceptURL  string // page invitation links open; default <PublicURL>/invitations/accept
	PortalClientID   string // public Keycloak client the portal and the accept page sign in with (PKCE)
	SMTPAddr         string // host:port of the mail relay; empty: emails are queued but not sent
	SMTPFrom         string // an address, with or without a display name
	SMTPHelo         string // the name maturad gives itself (MATURA_SMTP_HELO); default the host of PublicURL
	SMTPUser         string
	SMTPPassword     string
	DeleteGrace      time.Duration // how long a deleted tenant can be restored; default 30 days
	TenantSignup     string        // who may create tenants: open (anyone signed in, the default) or operators
	ShutdownDelay    time.Duration // how long maturad keeps serving after readiness fails on shutdown
	RateLimits       RateLimits
	TrustedProxies   []netip.Prefix // reverse proxies whose X-Forwarded-For is believed (IP allow-lists, audit)
	KeycloakURL      string         // Keycloak base URL maturad calls (default: from Issuer)
	KeycloakClientID string         // confidential client whose service account manages the realm
	KeycloakSecret   string         // empty: session, MFA and SSO endpoints answer 503
	ProductName      string         // name shown on the trust page and in readiness reports
	TrustPage        bool           // serve the public trust page at /trust (MATURA_TRUST_PAGE=on)
	SecurityContact  string         // optional address the trust page gives for security reports
	Region           string         // where this installation runs, in the operator's words, for the trust page and policies
	Languages        []string       // what people's pages are offered in, the default first; nil: English only
	OpenFGAURL       string         // OpenFGA HTTP API; empty turns fine-grained permissions off (TS11)
	OpenFGAToken     string         // OpenFGA preshared key, if it requires one
	OpenFGAStore     string         // name of the installation's OpenFGA store
	// Outbound says what URLs tenants supply may reach: public addresses, MATURA_OUTBOUND_ALLOW and, in
	// development, loopback and private addresses.
	Outbound outbound.Policy
	// UsageRetention is how long usage events are kept (MATURA_USAGE_RETENTION, default 400 days, at least 35).
	UsageRetention time.Duration
	// InstallationAuditRetention is how long the installation's own audit events are kept
	// (MATURA_INSTALLATION_AUDIT_RETENTION, at least 400 days); zero, the default, keeps them for ever.
	InstallationAuditRetention time.Duration
	// PostgresPasswordRotation is how often the passwords of platform-managed database roles change
	// (MATURA_POSTGRES_PASSWORD_ROTATION); zero turns it off.
	PostgresPasswordRotation time.Duration
	// AppReadyGrace is how long a binding of shared storage that the app keeps, whose manifest does not say who
	// confirms it, waits for the app before Matura assumes it ready (MATURA_APP_READY_GRACE, default 1h); zero turns
	// it off.
	AppReadyGrace time.Duration
	// PostgresExtensions are the extensions apps may have created in the databases Matura provisions
	// (MATURA_POSTGRES_EXTENSIONS); none by default.
	PostgresExtensions []string
	// ProvisionerStatementTimeout ends a statement on a registered database server that takes longer
	// (MATURA_PROVISIONER_STATEMENT_TIMEOUT).
	ProvisionerStatementTimeout time.Duration
	// IsolationCheckEvery is how often Matura checks each app's database for the separation of organisations
	// (MATURA_ISOLATION_CHECK_EVERY, 1h to 648h, default 24h); negative: off (only checks an operator queues run). At
	// most 648 hours, so that with its spread of up to a tenth the next check comes before the 30 days a passing one
	// counts for.
	IsolationCheckEvery time.Duration
	// DataCheckBudget bounds one count of an organisation's rows in an app's database (MATURA_DATA_CHECK_BUDGET, 10s to
	// 30m, default 1m); IsolationCheckBudget one isolation check (MATURA_ISOLATION_CHECK_BUDGET, 10s to 30m, default
	// 2m). A check that runs out says so (unproven) and the next one goes on where it stopped (ADR 0012 §18).
	DataCheckBudget      time.Duration
	IsolationCheckBudget time.Duration
	// MigrateLockTimeout is how long a migration run at start-up waits for a lock before it gives way and tries again
	// (MATURA_MIGRATE_LOCK_TIMEOUT); zero waits for ever.
	MigrateLockTimeout time.Duration
	// DBStatementTimeout and DBLockTimeout bound the control plane's statements and lock waits
	// (MATURA_DB_STATEMENT_TIMEOUT, MATURA_DB_LOCK_TIMEOUT); zero is no limit.
	DBStatementTimeout time.Duration
	DBLockTimeout      time.Duration
	// DefaultPlan is the plan of an organisation that someone who is not an operator creates (MATURA_DEFAULT_PLAN);
	// empty: none.
	DefaultPlan string
	// MaxTenantsPerUser is how many organisations one account may own (MATURA_MAX_TENANTS_PER_USER, default 10);
	// zero is any number. Operators are not held to it.
	MaxTenantsPerUser int
	// MailGiveUp is how long an outage of the mail relay may last before a message is given up (MATURA_MAIL_GIVE_UP)
	MailGiveUp time.Duration
	// WebhookGiveUp is how long one event is retried at an app's webhook before it is skipped (MATURA_WEBHOOK_GIVE_UP)
	WebhookGiveUp time.Duration
	// InvitationsPerDay is how many invitations an organisation may send a day (MATURA_INVITATIONS_PER_DAY, default 200),
	// InvitationsPerDayUnverified the same until it has verified a domain (MATURA_INVITATIONS_PER_DAY_UNVERIFIED, default
	// 50, or InvitationsPerDay when that is lower), PendingInvitations how many may be open at once
	// (MATURA_PENDING_INVITATIONS, default 500); 0 is no limit. A plan can replace the numbers per day.
	InvitationsPerDay, InvitationsPerDayUnverified, PendingInvitations int
	// SMTPSecurity is how mail travels to the relay (MATURA_SMTP_SECURITY): starttls (required), tls (from the first
	// byte) or none (TLS not required). Default starttls, none in development.
	SMTPSecurity string
	// InternalAddr is a listener of its own for /internal/v1 (MATURA_INTERNAL_ADDR); empty: HTTPAddr serves it.
	InternalAddr string
	// InternalOnPublic has HTTPAddr serve /internal/v1 besides InternalAddr (MATURA_INTERNAL_ON_PUBLIC=on).
	InternalOnPublic bool
	// Social are the Google and GitHub sign-in providers maturad makes in Keycloak (MATURA_SOCIAL_*); a provider whose
	// client id and secret are both empty is off. Never logged.
	Social Social
	// SelfSignup says whether organisations may make sign-up links (MATURA_SELF_SIGNUP, default on); off, making one
	// is refused and existing links stop working.
	SelfSignup bool
	// SignupLinkMaxUses is the most people one sign-up link may let in (MATURA_SIGNUP_LINK_MAX_USES, default 1000).
	SignupLinkMaxUses int
	// SignupMembersCreateTenants lets people whose only memberships came from sign-up links create organisations
	// (MATURA_SIGNUP_MEMBERS_CREATE_TENANTS=on); off by default.
	SignupMembersCreateTenants bool
	// SignupUnverified would let a sign-up link take addresses nobody confirmed (MATURA_SIGNUP_UNVERIFIED); on is
	// refused at start-up until that work is built (decision D7 of the access-features plan).
	SignupUnverified bool
	// ExternalPortals lets organisations' owners connect a portal of their own (MATURA_EXTERNAL_PORTALS, default on;
	// docs/review/2026-11-30-portals-roles-linking.md §1.3, decision D3). Off, none can be connected and those that
	// are connected stop: their tokens are refused and members land on Matura's portal.
	ExternalPortals bool
	// AssistantOff is MATURA_ASSISTANT=off: the in-product assistant does not exist on this installation, whatever its
	// model configuration page says. Unset (the default), the page decides; the stored configuration starts disabled.
	AssistantOff bool
	// AssistantLimits are the assistant's limits and retention: MATURA_ASSISTANT_RATE_USER,
	// MATURA_ASSISTANT_MAX_TOOL_CALLS, MATURA_ASSISTANT_TURN_TIMEOUT, MATURA_ASSISTANT_MAX_OUTPUT_TOKENS,
	// MATURA_ASSISTANT_MAX_INPUT_TOKENS, MATURA_ASSISTANT_DAILY_TOKEN_BUDGET, MATURA_ASSISTANT_TENANT_SHARE,
	// MATURA_ASSISTANT_MAX_TURNS and MATURA_ASSISTANT_RETENTION_DAYS (assistant.LimitsFromEnv).
	AssistantLimits assistant.Limits
	// AssistantFakeScript is a file with the replies of the development model "fake" (MATURA_ASSISTANT_FAKE_SCRIPT),
	// for the end-to-end tests: each time the model configuration is applied, the fake starts again at its first
	// reply. Refused outside development.
	AssistantFakeScript string
	// DevSeed is a file with the people, the organisation and the apps an empty installation starts with
	// (MATURA_DEV_SEED), for the quick start. Refused anywhere but on a developer's own computer (CheckDevSeed).
	DevSeed string
}

// Social holds the settings of the two social sign-in providers (MATURA_SOCIAL_GOOGLE_*, MATURA_SOCIAL_GITHUB_*).
type Social struct {
	GoogleClientID     string
	GoogleClientSecret string
	// GoogleHostedDomain, when set, takes only accounts of that Google Workspace domain (Keycloak's hostedDomain).
	GoogleHostedDomain string
	GitHubClientID     string
	GitHubClientSecret string
}

// Google says whether Google sign-in is configured.
func (s Social) Google() bool { return s.GoogleClientID != "" && s.GoogleClientSecret != "" }

// GitHub says whether GitHub sign-in is configured.
func (s Social) GitHub() bool { return s.GitHubClientID != "" && s.GitHubClientSecret != "" }

// Any says whether a social provider is configured.
func (s Social) Any() bool { return s.Google() || s.GitHub() }

// MaxSignupLinkUses bounds MATURA_SIGNUP_LINK_MAX_USES, as the database does a link's max_uses.
const MaxSignupLinkUses = 10000

// RateLimits are each replica's request limits (technical specification §9.4); a zero Limit is off.
type RateLimits struct {
	Public       ratelimit.Limit // MATURA_RATE_LIMIT_PUBLIC
	AuthFailures ratelimit.Limit // MATURA_RATE_LIMIT_AUTH_FAILURES
	Apps         ratelimit.Limit // MATURA_RATE_LIMIT_APP
	SCIM         ratelimit.Limit // MATURA_RATE_LIMIT_SCIM
	Users        ratelimit.Limit // MATURA_RATE_LIMIT_USER
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// MigrationSettings are what `maturad migrate` needs.
type MigrationSettings struct {
	DatabaseURL string        // MATURA_MIGRATE_DATABASE_URL, the owner role
	RuntimeRole string        // the role that receives table privileges
	LockTimeout time.Duration // MATURA_MIGRATE_LOCK_TIMEOUT; zero waits for ever
}

// Migration reads the settings `maturad migrate` needs. It requires nothing else, so a migration job holds no other
// secret.
func Migration() (MigrationSettings, error) {
	m := MigrationSettings{DatabaseURL: os.Getenv("MATURA_MIGRATE_DATABASE_URL"),
		RuntimeRole: getenv("MATURA_RUNTIME_ROLE", "matura_app")}
	if m.DatabaseURL == "" {
		return m, errors.New("MATURA_MIGRATE_DATABASE_URL is required: the owner role that runs migrations")
	}
	var err error
	m.LockTimeout, err = migrateLockTimeout()
	return m, err
}

// LogLevel is MATURA_LOG_LEVEL: debug, info (default), warn or error. It is read on its own, since `maturad migrate`
// takes it too.
func LogLevel() (slog.Level, error) {
	switch v := os.Getenv("MATURA_LOG_LEVEL"); strings.ToLower(v) {
	case "debug":
		return slog.LevelDebug, nil
	case "", "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("MATURA_LOG_LEVEL must be debug, info, warn or error, got %q", v)
	}
}

// days reads a retention: a whole number of days such as 400d (or a Go duration that is whole days, such as
// 9600h), def when unset, at least least days. With keep, an unset value, 0 or "keep" means for ever (0).
func days(name, def string, least int, keep bool) (time.Duration, error) {
	v := strings.ToLower(strings.TrimSpace(getenv(name, def)))
	if keep && (v == "" || v == "0" || v == "keep") {
		return 0, nil
	}
	var d time.Duration
	var err error
	if n, ok := strings.CutSuffix(v, "d"); ok {
		var i int
		if i, err = strconv.Atoi(n); err == nil {
			d = time.Duration(i) * 24 * time.Hour
		}
	} else {
		d, err = time.ParseDuration(v)
	}
	if err != nil || d%(24*time.Hour) != 0 || d < time.Duration(least)*24*time.Hour || d > 100*365*24*time.Hour {
		also := ""
		if keep {
			also = ", or keep (the default) to keep them for ever"
		}
		return 0, fmt.Errorf("%s must be a number of days from %d, such as %dd%s; got %q", name, least, least, also, v)
	}
	return d, nil
}

// count reads a limit: a whole number, def when unset; 0 is no limit.
func count(name string, def int) (int, error) {
	v := getenv(name, strconv.Itoa(def))
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a whole number, or 0 for no limit, got %q", name, v)
	}
	return n, nil
}

// heloName is the host of maturad's public URL as a mail server expects it in EHLO: a name, or an address in brackets.
func heloName(publicURL string) string {
	u, err := url.Parse(publicURL)
	if err != nil || u.Hostname() == "" {
		return "localhost"
	}
	ip, err := netip.ParseAddr(u.Hostname())
	switch {
	case err != nil:
		return u.Hostname()
	case ip.Is4():
		return "[" + ip.String() + "]"
	}
	return "[IPv6:" + ip.String() + "]"
}

// databaseLimit is a time limit Postgres applies, def when unset; 0 is no limit. Postgres counts it in
// milliseconds, so a shorter one would turn it off.
func databaseLimit(name, def string) (time.Duration, error) {
	v := getenv(name, def)
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 || (d > 0 && d < time.Millisecond) || d > 24*time.Hour {
		return 0, fmt.Errorf("%s must be a duration from 1ms to 24h such as %s, or 0 for no limit, got %q", name, def, v)
	}
	return d, nil
}

// migrateLockTimeout is MATURA_MIGRATE_LOCK_TIMEOUT, default 10s; 0 waits for ever. Postgres counts it in
// milliseconds, so a shorter one would turn it off.
func migrateLockTimeout() (time.Duration, error) {
	v := getenv("MATURA_MIGRATE_LOCK_TIMEOUT", "10s")
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 || (d > 0 && d < time.Millisecond) || d > 24*time.Hour {
		return 0, fmt.Errorf("MATURA_MIGRATE_LOCK_TIMEOUT must be a duration such as 10s (at most 24h), or 0 to wait for "+
			"ever, got %q", v)
	}
	return d, nil
}

func FromEnv() (Config, error) {
	c := Config{
		Env:                getenv("MATURA_ENV", "production"),
		DatabaseURL:        os.Getenv("MATURA_DATABASE_URL"),
		MigrateDatabaseURL: os.Getenv("MATURA_MIGRATE_DATABASE_URL"),
		RuntimeRole:        getenv("MATURA_RUNTIME_ROLE", "matura_app"),
		WorkerDatabaseURL:  getenv("MATURA_WORKER_DATABASE_URL", os.Getenv("MATURA_DATABASE_URL")),
		HTTPAddr:           getenv("MATURA_HTTP_ADDR", ":6001"),
		MetricsAddr:        metricsAddr(),
		Issuer:             os.Getenv("MATURA_ISSUER"),
		Audience:           getenv("MATURA_AUDIENCE", "matura-api"),
		OperatorRole:       getenv("MATURA_OPERATOR_ROLE", "matura-operator"),
		Auth:               getenv("MATURA_AUTH", "oidc"),
		KEK:                os.Getenv("MATURA_KEK"),
		KEKProvider:        strings.ToLower(getenv("MATURA_KEK_PROVIDER", "local")),
		InternalToken:      os.Getenv("MATURA_INTERNAL_TOKEN"),
		InternalAddr:       os.Getenv("MATURA_INTERNAL_ADDR"),
		EventSource:        getenv("MATURA_EVENT_SOURCE", "matura://installation/main"),
		PublicURL:          getenv("MATURA_PUBLIC_URL", "http://localhost:6001"),
		InviteAcceptURL:    os.Getenv("MATURA_INVITE_ACCEPT_URL"),
		PortalClientID:     getenv("MATURA_PORTAL_CLIENT_ID", "matura-console"),
		SMTPAddr:           os.Getenv("MATURA_SMTP_ADDR"),
		SMTPFrom:           getenv("MATURA_SMTP_FROM", "no-reply@matura.local"),
		SMTPUser:           os.Getenv("MATURA_SMTP_USER"),
		SMTPPassword:       os.Getenv("MATURA_SMTP_PASSWORD"),
		KeycloakURL:        os.Getenv("MATURA_KEYCLOAK_URL"),
		KeycloakClientID:   getenv("MATURA_KEYCLOAK_CLIENT_ID", "matura-admin"),
		KeycloakSecret:     os.Getenv("MATURA_KEYCLOAK_CLIENT_SECRET"),
		ProductName:        getenv("MATURA_PRODUCT_NAME", "Matura"),
		SecurityContact:    os.Getenv("MATURA_SECURITY_CONTACT"),
		Region:             strings.TrimSpace(os.Getenv("MATURA_REGION")),
		OpenFGAURL:         os.Getenv("MATURA_OPENFGA_URL"),
		OpenFGAToken:       os.Getenv("MATURA_OPENFGA_TOKEN"),
		OpenFGAStore:       getenv("MATURA_OPENFGA_STORE", "matura"),
	}
	var err error
	if c.Languages, err = languages(os.Getenv("MATURA_LANGUAGES")); err != nil {
		return c, err
	}
	if c.TrustPage, err = onOff("MATURA_TRUST_PAGE"); err != nil {
		return c, err
	}
	if c.OperatorServiceAccounts, err = onOff("MATURA_OPERATOR_SERVICE_ACCOUNTS"); err != nil {
		return c, err
	}
	if c.InternalOnPublic, err = onOff("MATURA_INTERNAL_ON_PUBLIC"); err != nil {
		return c, err
	}
	if c.MigrateLockTimeout, err = migrateLockTimeout(); err != nil {
		return c, err
	}
	for _, t := range strings.Split(os.Getenv("MATURA_INTERNAL_TOKEN_PREVIOUS"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			c.InternalTokenPrevious = append(c.InternalTokenPrevious, t)
		}
	}
	lifetime := getenv("MATURA_MAX_TOKEN_LIFETIME", "10m")
	if c.MaxTokenLifetime, err = time.ParseDuration(lifetime); err != nil || c.MaxTokenLifetime < time.Minute ||
		c.MaxTokenLifetime > 24*time.Hour {
		return c, fmt.Errorf("MATURA_MAX_TOKEN_LIFETIME must be a duration from 1m to 24h such as 10m, got %q", lifetime)
	}
	if c.DBStatementTimeout, err = databaseLimit("MATURA_DB_STATEMENT_TIMEOUT", "30s"); err != nil {
		return c, err
	}
	if c.DBLockTimeout, err = databaseLimit("MATURA_DB_LOCK_TIMEOUT", "5s"); err != nil {
		return c, err
	}
	c.DefaultPlan = strings.TrimSpace(os.Getenv("MATURA_DEFAULT_PLAN"))
	tenants := getenv("MATURA_MAX_TENANTS_PER_USER", "10")
	if c.MaxTenantsPerUser, err = strconv.Atoi(tenants); err != nil || c.MaxTenantsPerUser < 0 {
		return c, fmt.Errorf("MATURA_MAX_TENANTS_PER_USER must be a whole number, or 0 for no limit, got %q", tenants)
	}
	smtpSecurity := "starttls"
	if c.Env == "development" {
		smtpSecurity = "none"
	}
	c.SMTPSecurity = strings.ToLower(getenv("MATURA_SMTP_SECURITY", smtpSecurity))
	if c.SMTPHelo = strings.TrimSpace(os.Getenv("MATURA_SMTP_HELO")); c.SMTPHelo == "" {
		c.SMTPHelo = heloName(c.PublicURL)
	}
	giveUp := getenv("MATURA_MAIL_GIVE_UP", "72h")
	if c.MailGiveUp, err = time.ParseDuration(giveUp); err != nil || c.MailGiveUp < time.Hour ||
		c.MailGiveUp > 30*24*time.Hour {
		return c, fmt.Errorf("MATURA_MAIL_GIVE_UP must be a duration from 1h to 720h such as 72h, got %q", giveUp)
	}
	webhook := getenv("MATURA_WEBHOOK_GIVE_UP", "24h")
	if c.WebhookGiveUp, err = time.ParseDuration(webhook); err != nil || c.WebhookGiveUp < time.Hour ||
		c.WebhookGiveUp > 30*24*time.Hour {
		return c, fmt.Errorf("MATURA_WEBHOOK_GIVE_UP must be a duration from 1h to 720h such as 24h, got %q", webhook)
	}
	if c.InvitationsPerDay, err = count("MATURA_INVITATIONS_PER_DAY", 200); err != nil {
		return c, err
	}
	unverified := 50
	if c.InvitationsPerDay > 0 {
		unverified = min(unverified, c.InvitationsPerDay)
	}
	if c.InvitationsPerDayUnverified, err = count("MATURA_INVITATIONS_PER_DAY_UNVERIFIED", unverified); err != nil {
		return c, err
	}
	if c.PendingInvitations, err = count("MATURA_PENDING_INVITATIONS", 500); err != nil {
		return c, err
	}
	statement := getenv("MATURA_PROVISIONER_STATEMENT_TIMEOUT", "2m")
	if c.ProvisionerStatementTimeout, err = time.ParseDuration(statement); err != nil ||
		c.ProvisionerStatementTimeout < time.Second || c.ProvisionerStatementTimeout > 24*time.Hour {
		return c, fmt.Errorf("MATURA_PROVISIONER_STATEMENT_TIMEOUT must be a duration from 1s to 24h such as 2m, got %q",
			statement)
	}
	grace := getenv("MATURA_TENANT_DELETE_GRACE", "720h")
	d, err := time.ParseDuration(grace)
	if err != nil || d < 0 {
		return c, fmt.Errorf("MATURA_TENANT_DELETE_GRACE must be a duration such as 720h (30 days), got %q", grace)
	}
	c.DeleteGrace = d
	if c.UsageRetention, err = days("MATURA_USAGE_RETENTION", "400d", 35, false); err != nil {
		return c, err
	}
	if c.InstallationAuditRetention, err = days("MATURA_INSTALLATION_AUDIT_RETENTION", "", 400, true); err != nil {
		return c, err
	}
	c.OperatorSecondFactor = strings.ToLower(os.Getenv("MATURA_OPERATOR_SECOND_FACTOR"))
	if v := c.OperatorSecondFactor; v != "" && v != "required" && v != "off" {
		return c, fmt.Errorf("MATURA_OPERATOR_SECOND_FACTOR must be required or off, got %q", v)
	}
	if c.MCPClientHosts, err = clientHosts(os.Getenv("MATURA_MCP_CLIENT_HOSTS")); err != nil {
		return c, err
	}
	c.TenantSignup = strings.ToLower(getenv("MATURA_TENANT_SIGNUP", "open"))
	if c.TenantSignup != "open" && c.TenantSignup != "operators" {
		return c, fmt.Errorf("MATURA_TENANT_SIGNUP must be open or operators, got %q", c.TenantSignup)
	}
	c.Social = Social{
		GoogleClientID:     strings.TrimSpace(os.Getenv("MATURA_SOCIAL_GOOGLE_CLIENT_ID")),
		GoogleClientSecret: os.Getenv("MATURA_SOCIAL_GOOGLE_CLIENT_SECRET"),
		GoogleHostedDomain: strings.TrimSpace(os.Getenv("MATURA_SOCIAL_GOOGLE_HOSTED_DOMAIN")),
		GitHubClientID:     strings.TrimSpace(os.Getenv("MATURA_SOCIAL_GITHUB_CLIENT_ID")),
		GitHubClientSecret: os.Getenv("MATURA_SOCIAL_GITHUB_CLIENT_SECRET"),
	}
	if c.SelfSignup, err = onOffDefault("MATURA_SELF_SIGNUP", true); err != nil {
		return c, err
	}
	if c.SignupMembersCreateTenants, err = onOff("MATURA_SIGNUP_MEMBERS_CREATE_TENANTS"); err != nil {
		return c, err
	}
	if c.SignupUnverified, err = onOff("MATURA_SIGNUP_UNVERIFIED"); err != nil {
		return c, err
	}
	if c.ExternalPortals, err = onOffDefault("MATURA_EXTERNAL_PORTALS", true); err != nil {
		return c, err
	}
	uses := getenv("MATURA_SIGNUP_LINK_MAX_USES", "1000")
	if c.SignupLinkMaxUses, err = strconv.Atoi(uses); err != nil || c.SignupLinkMaxUses < 1 ||
		c.SignupLinkMaxUses > MaxSignupLinkUses {
		return c, fmt.Errorf("MATURA_SIGNUP_LINK_MAX_USES must be a whole number from 1 to %d, got %q",
			MaxSignupLinkUses, uses)
	}
	if c.AssistantLimits, c.AssistantOff, err = assistant.LimitsFromEnv(os.Getenv); err != nil {
		return c, err
	}
	c.AssistantFakeScript = strings.TrimSpace(os.Getenv("MATURA_ASSISTANT_FAKE_SCRIPT"))
	c.DevSeed = strings.TrimSpace(os.Getenv("MATURA_DEV_SEED"))
	// Kubernetes takes a few seconds to stop routing to a terminating pod; a developer's machine has nothing to wait for
	delay := "5s"
	if c.Env == "development" {
		delay = "0s"
	}
	delay = getenv("MATURA_SHUTDOWN_DELAY", delay)
	if c.ShutdownDelay, err = time.ParseDuration(delay); err != nil || c.ShutdownDelay < 0 {
		return c, fmt.Errorf("MATURA_SHUTDOWN_DELAY must be a duration such as 5s or 0s, got %q", delay)
	}
	for _, l := range []struct {
		name, def string
		to        *ratelimit.Limit
	}{
		{"MATURA_RATE_LIMIT_PUBLIC", "10:40", &c.RateLimits.Public},
		{"MATURA_RATE_LIMIT_AUTH_FAILURES", "1:30", &c.RateLimits.AuthFailures},
		{"MATURA_RATE_LIMIT_APP", "500:1000", &c.RateLimits.Apps},
		{"MATURA_RATE_LIMIT_SCIM", "50:200", &c.RateLimits.SCIM},
		{"MATURA_RATE_LIMIT_USER", "50:200", &c.RateLimits.Users},
	} {
		if *l.to, err = ratelimit.Parse(getenv(l.name, l.def)); err != nil {
			return c, fmt.Errorf("%s: %w", l.name, err)
		}
	}
	for _, raw := range strings.Split(os.Getenv("MATURA_TRUSTED_PROXIES"), ",") {
		if raw = strings.TrimSpace(raw); raw == "" {
			continue
		}
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			a, aerr := netip.ParseAddr(raw)
			if aerr != nil {
				return c, fmt.Errorf("MATURA_TRUSTED_PROXIES: %q is not an address or CIDR range", raw)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		c.TrustedProxies = append(c.TrustedProxies, p.Masked())
	}
	for _, name := range strings.Split(os.Getenv("MATURA_POSTGRES_EXTENSIONS"), ",") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if !extensionNameRE.MatchString(name) {
			return c, fmt.Errorf("MATURA_POSTGRES_EXTENSIONS: %q is not a Postgres extension name", name)
		}
		c.PostgresExtensions = append(c.PostgresExtensions, name)
	}
	rotation := getenv("MATURA_POSTGRES_PASSWORD_ROTATION", "720h")
	if !strings.EqualFold(rotation, "off") {
		c.PostgresPasswordRotation, err = time.ParseDuration(rotation)
		if err != nil || c.PostgresPasswordRotation < time.Hour {
			return c, fmt.Errorf("MATURA_POSTGRES_PASSWORD_ROTATION must be off or a duration of at least 1h such as "+
				"720h (30 days), got %q", rotation)
		}
	}
	appGrace := getenv("MATURA_APP_READY_GRACE", "1h")
	if !strings.EqualFold(appGrace, "off") && appGrace != "0" {
		c.AppReadyGrace, err = time.ParseDuration(appGrace)
		if err != nil || c.AppReadyGrace < 10*time.Second || c.AppReadyGrace > 30*24*time.Hour {
			return c, fmt.Errorf("MATURA_APP_READY_GRACE must be off, 0, or a duration from 10s to 720h such as 1h, "+
				"got %q", appGrace)
		}
	}
	isolation := getenv("MATURA_ISOLATION_CHECK_EVERY", "24h")
	if strings.EqualFold(isolation, "off") {
		c.IsolationCheckEvery = -1
	} else if c.IsolationCheckEvery, err = time.ParseDuration(isolation); err != nil ||
		c.IsolationCheckEvery < time.Hour || c.IsolationCheckEvery > 648*time.Hour {
		return c, fmt.Errorf("MATURA_ISOLATION_CHECK_EVERY must be off or a duration from 1h to 648h such as 24h, got %q",
			isolation)
	}
	for _, b := range []struct {
		name, def string
		to        *time.Duration
	}{{"MATURA_DATA_CHECK_BUDGET", "1m", &c.DataCheckBudget}, {"MATURA_ISOLATION_CHECK_BUDGET", "2m",
		&c.IsolationCheckBudget}} {
		v := getenv(b.name, b.def)
		if *b.to, err = time.ParseDuration(v); err != nil || *b.to < 10*time.Second || *b.to > 30*time.Minute {
			return c, fmt.Errorf("%s must be a duration from 10s to 30m such as %s, got %q", b.name, b.def, v)
		}
	}
	allow := []string{os.Getenv("MATURA_OUTBOUND_ALLOW")}
	if c.Env == "development" {
		allow = append(allow, outbound.Development)
	}
	if c.Outbound, err = outbound.Parse(allow...); err != nil {
		return c, fmt.Errorf("MATURA_OUTBOUND_ALLOW: %w", err)
	}
	return c, c.Validate()
}

// languages reads MATURA_LANGUAGES: a list of en and ja, the first for a browser that asks for neither. English alone,
// which is also the default, is nil: nothing is chosen or translated then.
func languages(list string) ([]string, error) {
	var out []string
	for _, l := range strings.Split(list, ",") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		if l != "en" && l != "ja" {
			return nil, fmt.Errorf("MATURA_LANGUAGES may hold en and ja, got %q", l)
		}
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	if len(out) == 1 && out[0] == "en" {
		return nil, nil
	}
	return out, nil
}

// maxRegion is how many characters MATURA_REGION may have.
const maxRegion = 64

// Validate fails closed: a production server never starts with development authentication or without an issuer.
func (c Config) Validate() error {
	if c.DatabaseURL == "" {
		return errors.New("MATURA_DATABASE_URL is required")
	}
	if c.AssistantFakeScript != "" && c.Env != "development" {
		return errors.New("MATURA_ASSISTANT_FAKE_SCRIPT is for development only (MATURA_ENV=development)")
	}
	if c.DevSeed != "" {
		if err := CheckDevSeed(c.Env, c.Auth, c.PublicURL, c.Issuer); err != nil {
			return err
		}
	}
	switch c.KEKProvider {
	case "", "local":
		if c.KEK == "" && c.Env != "development" {
			return errors.New("MATURA_KEK is required outside development: 32 random bytes, base64 (openssl rand -base64 32)")
		}
	case "transit", "awskms", "gcpkms", "azurekv":
	default:
		return fmt.Errorf("MATURA_KEK_PROVIDER must be local, transit, awskms, gcpkms or azurekv, got %q", c.KEKProvider)
	}
	if c.InternalToken != "" && len(c.InternalToken) < 32 {
		return errors.New("MATURA_INTERNAL_TOKEN must be at least 32 characters (openssl rand -hex 32)")
	}
	if len(c.InternalTokenPrevious) > 0 && c.InternalToken == "" {
		return errors.New("MATURA_INTERNAL_TOKEN_PREVIOUS needs MATURA_INTERNAL_TOKEN, the token Keycloak is moving to")
	}
	for _, t := range c.InternalTokenPrevious {
		if len(t) < 32 {
			return errors.New("every token of MATURA_INTERNAL_TOKEN_PREVIOUS must be at least 32 characters")
		}
	}
	if c.InternalAddr != "" && c.InternalToken == "" {
		return errors.New("MATURA_INTERNAL_ADDR needs MATURA_INTERNAL_TOKEN: without the token the internal API is not served")
	}
	if c.SMTPAddr != "" {
		if _, err := mail.ParseAddress(c.SMTPFrom); err != nil {
			return fmt.Errorf("MATURA_SMTP_FROM must be an email address, or a name and an address such as "+
				"Acme ID <no-reply@acme.com>, got %q", c.SMTPFrom)
		}
	}
	if utf8.RuneCountInString(c.Region) > maxRegion {
		return fmt.Errorf("MATURA_REGION may have at most %d characters", maxRegion)
	}
	if strings.ContainsFunc(c.Region, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" -_.,()/", r)
	}) { // it is shown on a public page and in documents
		return errors.New("MATURA_REGION may hold letters, digits, spaces and - _ . , ( ) / only")
	}
	if strings.ContainsFunc(c.SMTPHelo, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return fmt.Errorf("MATURA_SMTP_HELO must be a host name such as id.example.com, got %q", c.SMTPHelo)
	}
	switch c.SMTPSecurity {
	case "", "starttls", "tls":
	case "none":
		if c.Env != "development" && c.SMTPAddr != "" && !loopback(c.SMTPAddr) {
			return errors.New("MATURA_SMTP_SECURITY=none sends invitation links and temporary passwords in clear: it " +
				"needs MATURA_ENV=development, or a mail server on this machine (a loopback MATURA_SMTP_ADDR)")
		}
	default:
		return fmt.Errorf("MATURA_SMTP_SECURITY must be starttls, tls or none, got %q", c.SMTPSecurity)
	}
	if c.OpenFGAURL != "" {
		u, err := url.Parse(c.OpenFGAURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("MATURA_OPENFGA_URL must be an http(s) URL such as http://openfga:6004, got %q", c.OpenFGAURL)
		}
	}
	if c.KeycloakSecret != "" && c.Issuer == "" {
		return errors.New("MATURA_KEYCLOAK_CLIENT_SECRET needs MATURA_ISSUER (the realm comes from it)")
	}
	if err := c.Social.validate(c.KeycloakSecret != ""); err != nil {
		return err
	}
	if c.SignupUnverified {
		return errors.New("MATURA_SIGNUP_UNVERIFIED=on is not available in this version: sign-up links take confirmed " +
			"addresses only; leave it off")
	}
	if c.SignupLinkMaxUses != 0 && (c.SignupLinkMaxUses < 1 || c.SignupLinkMaxUses > MaxSignupLinkUses) {
		return fmt.Errorf("MATURA_SIGNUP_LINK_MAX_USES must be from 1 to %d", MaxSignupLinkUses)
	}
	switch c.Auth {
	case "dev":
		if c.Env != "development" {
			return fmt.Errorf("MATURA_AUTH=dev trusts request headers; it needs MATURA_ENV=development (got %q)", c.Env)
		}
	case "oidc":
		if c.Issuer == "" {
			return errors.New("MATURA_AUTH=oidc needs MATURA_ISSUER (the Keycloak realm URL)")
		}
	default:
		return fmt.Errorf("MATURA_AUTH must be oidc or dev, got %q", c.Auth)
	}
	if c.Env != "development" {
		// people follow these: invitation links, sign-in, token issuer
		if err := publicHTTPS("MATURA_PUBLIC_URL", c.PublicURL); err != nil {
			return err
		}
		if err := publicHTTPS("MATURA_ISSUER", c.Issuer); err != nil {
			return err
		}
		if c.InviteAcceptURL != "" { // the link carries the invitation token
			if err := publicHTTPS("MATURA_INVITE_ACCEPT_URL", c.InviteAcceptURL); err != nil {
				return err
			}
		}
	}
	return nil
}

// validate refuses half a provider (a client id without its secret, or the other way round), and a provider without
// the Keycloak admin client maturad makes it with. The messages never hold a secret.
func (s Social) validate(keycloakAdmin bool) error {
	for _, p := range []struct{ name, id, secret string }{
		{"GOOGLE", s.GoogleClientID, s.GoogleClientSecret},
		{"GITHUB", s.GitHubClientID, s.GitHubClientSecret},
	} {
		if (p.id == "") != (p.secret == "") {
			return fmt.Errorf("MATURA_SOCIAL_%[1]s_CLIENT_ID and MATURA_SOCIAL_%[1]s_CLIENT_SECRET go together: set both "+
				"to turn the provider on, or neither", p.name)
		}
	}
	if s.GoogleHostedDomain != "" && !s.Google() {
		return errors.New("MATURA_SOCIAL_GOOGLE_HOSTED_DOMAIN needs MATURA_SOCIAL_GOOGLE_CLIENT_ID and _CLIENT_SECRET")
	}
	if s.Any() && !keycloakAdmin {
		return errors.New("social sign-in (MATURA_SOCIAL_*) needs MATURA_KEYCLOAK_CLIENT_SECRET: maturad makes the " +
			"providers in Keycloak with that client")
	}
	return nil
}

// onOffDefault reads a setting that is def unless it says otherwise.
func onOffDefault(name string, def bool) (bool, error) {
	if os.Getenv(name) == "" {
		return def, nil
	}
	return onOff(name)
}

// onOff reads a setting that is off unless it says otherwise.
func onOff(name string) (bool, error) {
	switch v := strings.ToLower(getenv(name, "off")); v {
	case "on", "true", "1":
		return true, nil
	case "off", "false", "0":
		return false, nil
	default:
		return false, fmt.Errorf("%s must be on or off, got %q", name, v)
	}
}

// loopback says whether the host of a host:port address is this machine.
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return a.Unmap().IsLoopback()
	}
	return strings.EqualFold(strings.TrimSuffix(host, "."), "localhost")
}

// CheckDevSeed refuses MATURA_DEV_SEED, which makes accounts with public passwords, unless maturad and Keycloak are at
// addresses only this computer reaches, in development with real sign-in. maturad asks at its start and again before
// it seeds (api.SeedDevelopment).
func CheckDevSeed(env, auth, publicURL, issuer string) error {
	if env == "development" && auth == "oidc" && onLocalhost(publicURL) && onLocalhost(issuer) {
		return nil
	}
	return errors.New("MATURA_DEV_SEED is for the quick start on your own computer: it needs MATURA_ENV=development, " +
		"MATURA_AUTH=oidc, and a MATURA_PUBLIC_URL and MATURA_ISSUER on localhost")
}

// onLocalhost says whether raw is an http(s) URL whose host is this machine: a loopback address, localhost or a name
// under .localhost.
func onLocalhost(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if a, err := netip.ParseAddr(host); err == nil {
		return a.Unmap().IsLoopback()
	}
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

// publicHTTPS requires an https URL whose host is not this machine.
func publicHTTPS(name, raw string) error {
	u, err := url.Parse(raw)
	ok := err == nil && u.Scheme == "https" && u.Hostname() != ""
	if ok {
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		if a, err := netip.ParseAddr(host); err == nil {
			a = a.Unmap()
			ok = !a.IsLoopback() && !a.IsUnspecified()
		} else {
			ok = host != "localhost" && !strings.HasSuffix(host, ".localhost")
		}
	}
	if !ok {
		return fmt.Errorf("%s must be an https URL that people can reach (not localhost or a loopback address) "+
			"outside MATURA_ENV=development, got %q", name, raw)
	}
	return nil
}

// metricsAddr is MATURA_METRICS_ADDR, default :6006; set but empty turns the metrics listener off.
func metricsAddr() string {
	if v, ok := os.LookupEnv("MATURA_METRICS_ADDR"); ok {
		return v
	}
	return ":6006"
}

var clientHostRE = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,62}$`)

// clientHosts reads MATURA_MCP_CLIENT_HOSTS, names separated by commas. Keycloak fetches documents from these hosts, so an
// address, a name without a dot and a pattern for everything are refused.
func clientHosts(raw string) ([]string, error) {
	var out []string
	for _, h := range strings.Split(raw, ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if !clientHostRE.MatchString(h) || strings.HasSuffix(h, ".localhost") {
			return nil, fmt.Errorf("MATURA_MCP_CLIENT_HOSTS: %q is not a host name such as claude.ai or *.example.com", h)
		}
		out = append(out, h)
	}
	return out, nil
}
