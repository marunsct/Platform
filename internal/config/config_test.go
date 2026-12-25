// SPDX-License-Identifier: Apache-2.0

package config

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/ratelimit"
)

func TestValidateFailsClosed(t *testing.T) {
	base := Config{DatabaseURL: "postgres://x", Issuer: "https://id", Auth: "oidc", Env: "production", KEK: "k",
		PublicURL: "https://matura.example.com"}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	cases := map[string]func(*Config){
		"no database":         func(c *Config) { c.DatabaseURL = "" },
		"dev auth in prod":    func(c *Config) { c.Auth = "dev" },
		"oidc without issuer": func(c *Config) { c.Issuer = "" },
		"unknown auth":        func(c *Config) { c.Auth = "none" },
		"no KEK in prod":      func(c *Config) { c.KEK = "" },
	}
	for name, mod := range cases {
		c := base
		mod(&c)
		if c.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	dev := base
	dev.Auth, dev.Env = "dev", "development"
	if err := dev.Validate(); err != nil {
		t.Fatalf("dev auth in development: %v", err)
	}
}

func TestTrustedProxies(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	t.Setenv("MATURA_TRUSTED_PROXIES", "10.0.0.1, 172.16.5.0/12")
	c, err := FromEnv()
	if err != nil || len(c.TrustedProxies) != 2 || c.TrustedProxies[0].String() != "10.0.0.1/32" ||
		c.TrustedProxies[1].String() != "172.16.0.0/12" {
		t.Fatalf("trusted proxies: %v %v", c.TrustedProxies, err)
	}
	t.Setenv("MATURA_TRUSTED_PROXIES", "proxy.local")
	if _, err := FromEnv(); err == nil {
		t.Fatal("a host name was accepted as a trusted proxy")
	}
}

func TestTrustPageDefaultsOff(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	c, err := FromEnv()
	if err != nil || c.TrustPage || c.ProductName != "Matura" {
		t.Fatalf("defaults: trust page %v, product %q, %v", c.TrustPage, c.ProductName, err)
	}
	t.Setenv("MATURA_TRUST_PAGE", "on")
	t.Setenv("MATURA_PRODUCT_NAME", "Acme Cloud")
	if c, err = FromEnv(); err != nil || !c.TrustPage || c.ProductName != "Acme Cloud" {
		t.Fatalf("on: %v %q %v", c.TrustPage, c.ProductName, err)
	}
	t.Setenv("MATURA_TRUST_PAGE", "maybe")
	if _, err = FromEnv(); err == nil {
		t.Fatal("MATURA_TRUST_PAGE=maybe accepted")
	}
}

func TestRegionSetting(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	for given, want := range map[string]string{"": "", "  ": "", "Tokyo (ap-northeast-1)": "Tokyo (ap-northeast-1)",
		" our own server room, Osaka ": "our own server room, Osaka", "eu_west/2.b": "eu_west/2.b", "東京": "東京",
		strings.Repeat("é", 64): strings.Repeat("é", 64)} {
		t.Setenv("MATURA_REGION", given)
		if c, err := FromEnv(); err != nil || c.Region != want {
			t.Errorf("%q: %q %v", given, c.Region, err)
		}
	}
	for _, refused := range []string{"<b>Tokyo</b>", "Tokyo\nOsaka", "Tokyo\tOsaka", `"Tokyo"`, "{{x}}", "a|b", "[a](b)", "a:b",
		"Tokyo\u202e", strings.Repeat("a", 65)} {
		t.Setenv("MATURA_REGION", refused)
		if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "MATURA_REGION") {
			t.Errorf("%q: %v", refused, err)
		}
	}
}

func TestLanguagesSetting(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	for given, want := range map[string][]string{"": nil, "en": nil, " , ": nil, "en,ja": {"en", "ja"},
		" ja , en ": {"ja", "en"}, "ja": {"ja"}, "ja,ja,en": {"ja", "en"}} {
		t.Setenv("MATURA_LANGUAGES", given)
		if c, err := FromEnv(); err != nil || !slices.Equal(c.Languages, want) || (want == nil) != (c.Languages == nil) {
			t.Errorf("%q: %v %v", given, c.Languages, err)
		}
	}
	for _, refused := range []string{"fr", "en,de", "ja-JP", "EN", "en ja"} {
		t.Setenv("MATURA_LANGUAGES", refused)
		if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "MATURA_LANGUAGES may hold en and ja") {
			t.Errorf("%q: %v", refused, err)
		}
	}
}

func TestMetricsAddrCanBeTurnedOff(t *testing.T) {
	t.Setenv("MATURA_METRICS_ADDR", "")
	if got := metricsAddr(); got != "" {
		t.Fatalf("empty MATURA_METRICS_ADDR gave %q, want off", got)
	}
}

func TestOpenFGAIsOptional(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	if c, err := FromEnv(); err != nil || c.OpenFGAURL != "" || c.OpenFGAStore != "matura" {
		t.Fatalf("default: %+v %v", c, err)
	}
	t.Setenv("MATURA_OPENFGA_URL", "http://openfga:6004")
	if c, err := FromEnv(); err != nil || c.OpenFGAURL != "http://openfga:6004" {
		t.Fatalf("set: %v", err)
	}
	t.Setenv("MATURA_OPENFGA_URL", "openfga:6004")
	if _, err := FromEnv(); err == nil {
		t.Fatal("a URL without scheme was accepted")
	}
}

func TestPublicURLsOutsideDevelopment(t *testing.T) {
	good := Config{DatabaseURL: "postgres://x", Auth: "oidc", KEK: "k", Env: "production",
		PublicURL: "https://id.example.com", Issuer: "https://login.example.com:8443/realms/matura"}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	private := good
	private.PublicURL, private.Issuer = "https://10.0.0.5", "https://keycloak.internal/realms/matura"
	if err := private.Validate(); err != nil {
		t.Fatalf("a private network address: %v", err)
	}
	bad := []string{"", "id.example.com", "http://id.example.com", "http://localhost:6001", "https://localhost",
		"https://LocalHost./x", "https://matura.localhost", "https://127.0.0.1:6001", "https://127.8.8.8",
		"https://[::1]:6001", "https://[::ffff:127.0.0.1]", "https://0.0.0.0", "https://[::]", "https://", "https://:6001"}
	for _, env := range []string{"production", "staging"} {
		for _, u := range bad {
			for name, set := range map[string]func(*Config){
				"MATURA_PUBLIC_URL": func(c *Config) { c.PublicURL = u },
				"MATURA_ISSUER":     func(c *Config) { c.Issuer = u },
			} {
				c := good
				c.Env = env
				set(&c)
				if err := c.Validate(); err == nil || !strings.Contains(err.Error(), name) {
					t.Errorf("%s %s=%q: %v", env, name, u, err)
				}
			}
		}
	}
	dev := good
	dev.Env, dev.PublicURL, dev.Issuer = "development", "http://localhost:6001", "http://localhost:6002/realms/matura"
	if err := dev.Validate(); err != nil {
		t.Fatalf("localhost in development: %v", err)
	}
	// the defaults are for development: production must say where it is
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "production")
	t.Setenv("MATURA_KEK", "k")
	t.Setenv("MATURA_ISSUER", "https://login.example.com/realms/matura")
	t.Setenv("MATURA_PUBLIC_URL", "")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "MATURA_PUBLIC_URL") {
		t.Fatalf("production without MATURA_PUBLIC_URL: %v", err)
	}
}

func TestShutdownDelay(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_KEK", "k")
	t.Setenv("MATURA_ISSUER", "https://login.example.com/realms/matura")
	t.Setenv("MATURA_PUBLIC_URL", "https://id.example.com")
	for _, c := range []struct {
		env, set string
		want     time.Duration
	}{{"production", "", 5 * time.Second}, {"staging", "", 5 * time.Second}, {"development", "", 0},
		{"production", "0s", 0}, {"development", "2s", 2 * time.Second}} {
		t.Setenv("MATURA_ENV", c.env)
		t.Setenv("MATURA_SHUTDOWN_DELAY", c.set)
		if got, err := FromEnv(); err != nil || got.ShutdownDelay != c.want {
			t.Errorf("%s %q: %v %v, want %v", c.env, c.set, got.ShutdownDelay, err, c.want)
		}
	}
	for _, bad := range []string{"5", "-1s", "soon"} {
		t.Setenv("MATURA_SHUTDOWN_DELAY", bad)
		if _, err := FromEnv(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRateLimits(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	c, err := FromEnv()
	want := RateLimits{Public: ratelimit.Limit{Rate: 10, Burst: 40}, AuthFailures: ratelimit.Limit{Rate: 1, Burst: 30},
		Apps: ratelimit.Limit{Rate: 500, Burst: 1000}, SCIM: ratelimit.Limit{Rate: 50, Burst: 200},
		Users: ratelimit.Limit{Rate: 50, Burst: 200}}
	if err != nil || c.RateLimits != want {
		t.Fatalf("defaults: %+v %v", c.RateLimits, err)
	}
	t.Setenv("MATURA_RATE_LIMIT_APP", "off")
	t.Setenv("MATURA_RATE_LIMIT_PUBLIC", "2:5")
	if c, err = FromEnv(); err != nil || c.RateLimits.Apps != (ratelimit.Limit{}) || c.RateLimits.Public.Burst != 5 {
		t.Fatalf("set: %+v %v", c.RateLimits, err)
	}
	t.Setenv("MATURA_RATE_LIMIT_SCIM", "lots")
	if _, err = FromEnv(); err == nil || !strings.Contains(err.Error(), "MATURA_RATE_LIMIT_SCIM") {
		t.Fatalf("a bad limit: %v", err)
	}
}

// TestOutboundAllow: production opens no private target unless the operator names it; development reaches loopback
// and private receivers, never the link-local metadata addresses.
func TestOutboundAllow(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ISSUER", "https://id.example.com/realms/matura")
	t.Setenv("MATURA_PUBLIC_URL", "https://matura.example.com")
	t.Setenv("MATURA_KEK", "k")
	loopback, private, meta := netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("10.1.2.3"),
		netip.MustParseAddr("169.254.169.254")
	for _, env := range []string{"production", "staging"} {
		t.Setenv("MATURA_ENV", env)
		c, err := FromEnv()
		if err != nil || c.Outbound.Allowed(loopback) || c.Outbound.Allowed(private) || c.Outbound.Allowed(meta) {
			t.Fatalf("%s: %v", env, err)
		}
	}
	t.Setenv("MATURA_OUTBOUND_ALLOW", "10.1.0.0/16")
	c, err := FromEnv()
	if err != nil || !c.Outbound.Allowed(private) || c.Outbound.Allowed(loopback) {
		t.Fatalf("allow-list: %v", err)
	}
	t.Setenv("MATURA_OUTBOUND_ALLOW", "")
	t.Setenv("MATURA_ENV", "development")
	if c, err = FromEnv(); err != nil || !c.Outbound.Allowed(loopback) || !c.Outbound.Allowed(private) || c.Outbound.Allowed(meta) {
		t.Fatalf("development: %v", err)
	}
	t.Setenv("MATURA_OUTBOUND_ALLOW", "http://siem")
	if _, err := FromEnv(); err == nil {
		t.Fatal("a URL was accepted as an allow-list entry")
	}
}

// Invitation links carry the invitation token, so the page they open follows the rule of the public URL.
func TestInviteAcceptURLOutsideDevelopment(t *testing.T) {
	good := Config{DatabaseURL: "postgres://x", Auth: "oidc", KEK: "k", Env: "production",
		PublicURL: "https://id.example.com", Issuer: "https://login.example.com/realms/matura"}
	for _, u := range []string{"", "https://app.example.com/join"} { // unset: maturad's own page
		c := good
		c.InviteAcceptURL = u
		if err := c.Validate(); err != nil {
			t.Errorf("MATURA_INVITE_ACCEPT_URL=%q: %v", u, err)
		}
	}
	for _, env := range []string{"production", "staging"} {
		for _, u := range []string{"app.example.com/join", "/join", "http://app.example.com/join",
			"https://localhost/join", "https://127.0.0.1/join", "https://[::1]/join", "https://0.0.0.0"} {
			c := good
			c.Env, c.InviteAcceptURL = env, u
			if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "MATURA_INVITE_ACCEPT_URL") {
				t.Errorf("%s MATURA_INVITE_ACCEPT_URL=%q: %v", env, u, err)
			}
		}
	}
	dev := good
	dev.Env, dev.InviteAcceptURL = "development", "http://localhost:3000/join"
	if err := dev.Validate(); err != nil {
		t.Fatalf("localhost in development: %v", err)
	}
}

// TestPostgresExtensions: no extension is allowed unless the operator names it, and a name that is not one stops the
// server.
func TestPostgresExtensions(t *testing.T) {
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	t.Setenv("MATURA_DATABASE_URL", "postgres://x@localhost/y")
	c, err := FromEnv()
	if err != nil || len(c.PostgresExtensions) != 0 {
		t.Fatalf("default: %v %v", c.PostgresExtensions, err)
	}
	t.Setenv("MATURA_POSTGRES_EXTENSIONS", " vector, pg_trgm ,uuid-ossp,")
	if c, err = FromEnv(); err != nil || !slices.Equal(c.PostgresExtensions, []string{"vector", "pg_trgm", "uuid-ossp"}) {
		t.Fatalf("listed: %v %v", c.PostgresExtensions, err)
	}
	t.Setenv("MATURA_POSTGRES_EXTENSIONS", "vector;DROP")
	if _, err = FromEnv(); err == nil || !strings.Contains(err.Error(), "MATURA_POSTGRES_EXTENSIONS") {
		t.Fatalf("a bad name: %v", err)
	}
}

// TestPostgresPasswordRotation: the passwords change every 30 days unless the operator says otherwise or turns it off.
func TestPostgresPasswordRotation(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	for set, want := range map[string]time.Duration{"": 720 * time.Hour, "off": 0, "OFF": 0, "1h": time.Hour,
		"168h": 168 * time.Hour} {
		t.Setenv("MATURA_POSTGRES_PASSWORD_ROTATION", set)
		if c, err := FromEnv(); err != nil || c.PostgresPasswordRotation != want {
			t.Fatalf("MATURA_POSTGRES_PASSWORD_ROTATION=%q: %s, %v", set, c.PostgresPasswordRotation, err)
		}
	}
	for _, bad := range []string{"30d", "59m", "-24h", "0"} {
		t.Setenv("MATURA_POSTGRES_PASSWORD_ROTATION", bad)
		if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "MATURA_POSTGRES_PASSWORD_ROTATION") {
			t.Fatalf("MATURA_POSTGRES_PASSWORD_ROTATION=%q: %v", bad, err)
		}
	}
}

func TestTenantSignup(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	for set, want := range map[string]string{"": "open", "open": "open", "Operators": "operators"} {
		t.Setenv("MATURA_TENANT_SIGNUP", set)
		if c, err := FromEnv(); err != nil || c.TenantSignup != want {
			t.Fatalf("MATURA_TENANT_SIGNUP=%q: %q, %v", set, c.TenantSignup, err)
		}
	}
	t.Setenv("MATURA_TENANT_SIGNUP", "closed")
	if _, err := FromEnv(); err == nil {
		t.Fatal("MATURA_TENANT_SIGNUP=closed accepted")
	}
}

// TestOperatorServiceAccounts: off unless the installation says otherwise (plan 23 F1).
func TestOperatorServiceAccounts(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	for set, want := range map[string]bool{"": false, "off": false, "on": true} {
		t.Setenv("MATURA_OPERATOR_SERVICE_ACCOUNTS", set)
		if c, err := FromEnv(); err != nil || c.OperatorServiceAccounts != want {
			t.Fatalf("MATURA_OPERATOR_SERVICE_ACCOUNTS=%q: %v, %v", set, c.OperatorServiceAccounts, err)
		}
	}
	t.Setenv("MATURA_OPERATOR_SERVICE_ACCOUNTS", "maybe")
	if _, err := FromEnv(); err == nil {
		t.Fatal("MATURA_OPERATOR_SERVICE_ACCOUNTS=maybe accepted")
	}
}

// TestOperatorSecondFactor: unset leaves it to the installation's default (plan 23 F2).
func TestOperatorSecondFactor(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	for set, want := range map[string]string{"": "", "Required": "required", "off": "off"} {
		t.Setenv("MATURA_OPERATOR_SECOND_FACTOR", set)
		if c, err := FromEnv(); err != nil || c.OperatorSecondFactor != want {
			t.Fatalf("MATURA_OPERATOR_SECOND_FACTOR=%q: %q, %v", set, c.OperatorSecondFactor, err)
		}
	}
	t.Setenv("MATURA_OPERATOR_SECOND_FACTOR", "on")
	if _, err := FromEnv(); err == nil {
		t.Fatal("MATURA_OPERATOR_SECOND_FACTOR=on accepted")
	}
}

// TestSocialProviders: a provider is on with both its client id and secret, refused with one of them, and needs the
// Keycloak admin client; no error names the secret (access features §2.3).
func TestSocialProviders(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	c, err := FromEnv()
	if err != nil || c.Social.Any() {
		t.Fatalf("nothing set: %+v, %v", c.Social, err)
	}
	t.Setenv("MATURA_ISSUER", "http://localhost:6002/realms/matura")
	t.Setenv("MATURA_KEYCLOAK_CLIENT_SECRET", "kc-admin")
	t.Setenv("MATURA_SOCIAL_GOOGLE_CLIENT_ID", "g-id")
	t.Setenv("MATURA_SOCIAL_GOOGLE_CLIENT_SECRET", "g-very-secret")
	t.Setenv("MATURA_SOCIAL_GOOGLE_HOSTED_DOMAIN", "acme.test")
	if c, err = FromEnv(); err != nil || !c.Social.Google() || c.Social.GitHub() || c.Social.GoogleHostedDomain != "acme.test" {
		t.Fatalf("google: %+v, %v", c.Social, err)
	}
	t.Setenv("MATURA_SOCIAL_GITHUB_CLIENT_ID", "gh-id")
	_, err = FromEnv()
	if err == nil || !strings.Contains(err.Error(), "MATURA_SOCIAL_GITHUB_CLIENT_SECRET") {
		t.Fatalf("github id without secret: %v", err)
	}
	t.Setenv("MATURA_SOCIAL_GITHUB_CLIENT_ID", "")
	t.Setenv("MATURA_SOCIAL_GITHUB_CLIENT_SECRET", "gh-very-secret")
	if _, err = FromEnv(); err == nil || strings.Contains(err.Error(), "gh-very-secret") {
		t.Fatalf("github secret without id: %v", err)
	}
	t.Setenv("MATURA_SOCIAL_GITHUB_CLIENT_SECRET", "")
	t.Setenv("MATURA_KEYCLOAK_CLIENT_SECRET", "")
	if _, err = FromEnv(); err == nil || !strings.Contains(err.Error(), "MATURA_KEYCLOAK_CLIENT_SECRET") ||
		strings.Contains(err.Error(), "g-very-secret") {
		t.Fatalf("social without the Keycloak admin client: %v", err)
	}
	t.Setenv("MATURA_SOCIAL_GOOGLE_CLIENT_ID", "")
	t.Setenv("MATURA_SOCIAL_GOOGLE_CLIENT_SECRET", "")
	if _, err = FromEnv(); err == nil {
		t.Fatal("a hosted domain without Google was accepted")
	}
}

// TestSelfSignupSettings: sign-up links are on by default, their use cap bounded, members who came by one do not
// create organisations unless allowed, and unconfirmed sign-up is refused (access features §4.2, §5.1).
func TestSelfSignupSettings(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	c, err := FromEnv()
	if err != nil || !c.SelfSignup || c.SignupLinkMaxUses != 1000 || c.SignupMembersCreateTenants || c.SignupUnverified {
		t.Fatalf("defaults: %+v, %v", c, err)
	}
	t.Setenv("MATURA_SELF_SIGNUP", "off")
	t.Setenv("MATURA_SIGNUP_MEMBERS_CREATE_TENANTS", "on")
	t.Setenv("MATURA_SIGNUP_LINK_MAX_USES", "50")
	if c, err = FromEnv(); err != nil || c.SelfSignup || !c.SignupMembersCreateTenants || c.SignupLinkMaxUses != 50 {
		t.Fatalf("set: %+v, %v", c, err)
	}
	for _, bad := range []string{"0", "10001", "many"} {
		t.Setenv("MATURA_SIGNUP_LINK_MAX_USES", bad)
		if _, err := FromEnv(); err == nil {
			t.Fatalf("MATURA_SIGNUP_LINK_MAX_USES=%s accepted", bad)
		}
	}
	t.Setenv("MATURA_SIGNUP_LINK_MAX_USES", "")
	t.Setenv("MATURA_SELF_SIGNUP", "maybe")
	if _, err := FromEnv(); err == nil {
		t.Fatal("MATURA_SELF_SIGNUP=maybe accepted")
	}
	t.Setenv("MATURA_SELF_SIGNUP", "")
	t.Setenv("MATURA_SIGNUP_UNVERIFIED", "on")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "MATURA_SIGNUP_UNVERIFIED") {
		t.Fatalf("MATURA_SIGNUP_UNVERIFIED=on accepted: %v", err)
	}
}

// TestExternalPortalSettings: organisations may connect a portal of their own unless the installation says off
// (docs/review/2026-11-30-portals-roles-linking.md, decision D3).
func TestExternalPortalSettings(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	if c, err := FromEnv(); err != nil || !c.ExternalPortals {
		t.Fatalf("default: %v, %v", c.ExternalPortals, err)
	}
	t.Setenv("MATURA_EXTERNAL_PORTALS", "off")
	if c, err := FromEnv(); err != nil || c.ExternalPortals {
		t.Fatalf("off: %v, %v", c.ExternalPortals, err)
	}
	t.Setenv("MATURA_EXTERNAL_PORTALS", "sometimes")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "MATURA_EXTERNAL_PORTALS") {
		t.Fatalf("MATURA_EXTERNAL_PORTALS=sometimes accepted: %v", err)
	}
}

func TestAssistantSettings(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "postgres://x")
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	c, err := FromEnv()
	if err != nil || c.AssistantOff || c.AssistantLimits.MaxToolCalls != 12 || c.AssistantLimits.RetentionDays != 30 {
		t.Fatalf("defaults: off %v, %+v, %v", c.AssistantOff, c.AssistantLimits, err)
	}
	t.Setenv("MATURA_ASSISTANT", "off")
	t.Setenv("MATURA_ASSISTANT_RATE_USER", "5/minute,50/day")
	t.Setenv("MATURA_ASSISTANT_TURN_TIMEOUT", "90s")
	t.Setenv("MATURA_ASSISTANT_RETENTION_DAYS", "0")
	c, err = FromEnv()
	if l := c.AssistantLimits; err != nil || !c.AssistantOff || l.TurnsPerMinute != 5 || l.TurnsPerDay != 50 ||
		l.TurnTimeout != 90*time.Second || l.RetentionDays != 0 {
		t.Fatalf("set: off %v, %+v, %v", c.AssistantOff, l, err)
	}
	// the development model's script: development only
	t.Setenv("MATURA_ASSISTANT_FAKE_SCRIPT", "/e2e/assistant-fake.json")
	if c, err = FromEnv(); err != nil || c.AssistantFakeScript != "/e2e/assistant-fake.json" {
		t.Fatalf("fake script in development: %q, %v", c.AssistantFakeScript, err)
	}
	c.Env = "production"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "MATURA_ASSISTANT_FAKE_SCRIPT") {
		t.Fatalf("fake script outside development accepted: %v", err)
	}
	t.Setenv("MATURA_ASSISTANT_FAKE_SCRIPT", "")
	for name, bad := range map[string]string{"MATURA_ASSISTANT": "on-please", "MATURA_ASSISTANT_MAX_TOOL_CALLS": "0",
		"MATURA_ASSISTANT_TURN_TIMEOUT": "1s", "MATURA_ASSISTANT_DAILY_TOKEN_BUDGET": "-1"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, bad)
			if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("%s=%s accepted: %v", name, bad, err)
			}
		})
	}
}

// TestMCPClientHosts: the hosts Keycloak fetches documents from are names, never addresses or everything.
func TestMCPClientHosts(t *testing.T) {
	got, err := clientHosts(" claude.ai, *.Example.com,,vscode.dev ")
	if want := []string{"claude.ai", "*.example.com", "vscode.dev"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("hosts: %v %v, want %v", got, err, want)
	}
	if got, err := clientHosts(""); err != nil || got != nil {
		t.Errorf("none: %v %v", got, err)
	}
	for _, wrong := range []string{"*", "*.", "localhost", "a.localhost", "127.0.0.1", "169.254.169.254", "[::1]", "https://claude.ai",
		"claude.ai/x", "claude.ai:443", "a.*.com"} {
		if got, err := clientHosts(wrong); err == nil {
			t.Errorf("%q was taken: %v", wrong, got)
		}
	}
}
