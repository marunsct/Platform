// SPDX-License-Identifier: Apache-2.0

// Package config reads maturad's settings from the environment (technical specification §10).
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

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
	Auth                 string // oidc or dev
	KEK                  string // base64 key-encryption key for stored secrets
	KEKProvider          string // where the key-encryption key lives: local (MATURA_KEK), transit, awskms, gcpkms, azurekv
	InternalToken        string // shared with Keycloak's Matura extension for /internal/v1
	EventSource          string // CloudEvents source of this installation
	PublicURL            string // where people reach maturad, for links in emails
	InviteAcceptURL      string // page invitation links open; default <PublicURL>/invitations/accept
	PortalClientID       string // public Keycloak client the portal and the accept page sign in with (PKCE)
	SMTPAddr             string // host:port of the mail relay; empty: emails are queued but not sent
	SMTPFrom             string
	SMTPUser             string
	SMTPPassword         string
	DeleteGrace          time.Duration // how long a deleted tenant can be restored; default 30 days
	TenantSignup         string        // who may create tenants: open (anyone signed in, the default) or operators
	ShutdownDelay        time.Duration // how long maturad keeps serving after readiness fails on shutdown
	RateLimits           RateLimits
	TrustedProxies       []netip.Prefix // reverse proxies whose X-Forwarded-For is believed (IP allow-lists, audit)
	KeycloakURL          string         // Keycloak base URL maturad calls (default: from Issuer)
	KeycloakClientID     string         // confidential client whose service account manages the realm
	KeycloakSecret       string         // empty: session, MFA and SSO endpoints answer 503
	ProductName          string         // name shown on the trust page and in readiness reports
	TrustPage            bool           // serve the public trust page at /trust (MATURA_TRUST_PAGE=on)
	SecurityContact      string         // optional address the trust page gives for security reports
	OpenFGAURL           string         // OpenFGA HTTP API; empty turns fine-grained permissions off (TS11)
	OpenFGAToken         string         // OpenFGA preshared key, if it requires one
	OpenFGAStore         string         // name of the installation's OpenFGA store
	// Outbound says what URLs tenants supply may reach: public addresses, MATURA_OUTBOUND_ALLOW and, in
	// development, loopback and private addresses.
	Outbound outbound.Policy
	// PostgresPasswordRotation is how often the passwords of platform-managed database roles change
	// (MATURA_POSTGRES_PASSWORD_ROTATION); zero turns it off.
	PostgresPasswordRotation time.Duration
	// PostgresExtensions are the extensions apps may have created in the databases Matura provisions
	// (MATURA_POSTGRES_EXTENSIONS); none by default.
	PostgresExtensions []string
	// ProvisionerStatementTimeout ends a statement on a registered database server that takes longer
	// (MATURA_PROVISIONER_STATEMENT_TIMEOUT).
	ProvisionerStatementTimeout time.Duration
	// MigrateLockTimeout is how long a migration run at start-up waits for a lock before it gives way and tries again
	// (MATURA_MIGRATE_LOCK_TIMEOUT); zero waits for ever.
	MigrateLockTimeout time.Duration
	// InternalAddr is a listener of its own for /internal/v1 (MATURA_INTERNAL_ADDR); empty: HTTPAddr serves it.
	InternalAddr string
	// InternalOnPublic has HTTPAddr serve /internal/v1 besides InternalAddr (MATURA_INTERNAL_ON_PUBLIC=on).
	InternalOnPublic bool
}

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
		OpenFGAURL:         os.Getenv("MATURA_OPENFGA_URL"),
		OpenFGAToken:       os.Getenv("MATURA_OPENFGA_TOKEN"),
		OpenFGAStore:       getenv("MATURA_OPENFGA_STORE", "matura"),
	}
	var err error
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
	c.OperatorSecondFactor = strings.ToLower(os.Getenv("MATURA_OPERATOR_SECOND_FACTOR"))
	if v := c.OperatorSecondFactor; v != "" && v != "required" && v != "off" {
		return c, fmt.Errorf("MATURA_OPERATOR_SECOND_FACTOR must be required or off, got %q", v)
	}
	c.TenantSignup = strings.ToLower(getenv("MATURA_TENANT_SIGNUP", "open"))
	if c.TenantSignup != "open" && c.TenantSignup != "operators" {
		return c, fmt.Errorf("MATURA_TENANT_SIGNUP must be open or operators, got %q", c.TenantSignup)
	}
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
	allow := []string{os.Getenv("MATURA_OUTBOUND_ALLOW")}
	if c.Env == "development" {
		allow = append(allow, outbound.Development)
	}
	if c.Outbound, err = outbound.Parse(allow...); err != nil {
		return c, fmt.Errorf("MATURA_OUTBOUND_ALLOW: %w", err)
	}
	return c, c.Validate()
}

// Validate fails closed: a production server never starts with development authentication or without an issuer.
func (c Config) Validate() error {
	if c.DatabaseURL == "" {
		return errors.New("MATURA_DATABASE_URL is required")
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
	if c.InternalAddr != "" && c.InternalToken == "" {
		return errors.New("MATURA_INTERNAL_ADDR needs MATURA_INTERNAL_TOKEN: without the token the internal API is not served")
	}
	if c.SMTPAddr != "" && !strings.Contains(c.SMTPFrom, "@") {
		return errors.New("MATURA_SMTP_FROM must be an email address")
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
