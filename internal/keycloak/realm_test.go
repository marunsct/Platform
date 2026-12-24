// SPDX-License-Identifier: Apache-2.0

package keycloak_test

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/config"
	"github.com/marunsct/Platform/internal/store"
)

// TestRealmRequiresASecondFactorOfOperators reads the shipped realm: every way a person signs in asks a holder of the
// operator role for a second factor (plan 23, D4). The live check is scripts/e2e_identity.py.
func TestRealmRequiresASecondFactorOfOperators(t *testing.T) {
	raw, err := os.ReadFile("../../keycloak/realm/matura-realm.json")
	if err != nil {
		t.Fatal(err)
	}
	var realm struct {
		DirectGrantFlow string `json:"directGrantFlow"`
		Flows           []struct {
			Alias      string `json:"alias"`
			Executions []struct {
				Authenticator string `json:"authenticator"`
				Config        string `json:"authenticatorConfig"`
				Flow          string `json:"flowAlias"`
				Requirement   string `json:"requirement"`
			} `json:"authenticationExecutions"`
		} `json:"authenticationFlows"`
		Configs []struct {
			Alias  string            `json:"alias"`
			Config map[string]string `json:"config"`
		} `json:"authenticatorConfig"`
	}
	if err := json.Unmarshal(raw, &realm); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MATURA_OPERATOR_ROLE", "")
	cfg, _ := config.FromEnv() // refused without a database URL, which does not matter here
	if cfg.OperatorRole == "" {
		t.Fatal("maturad has no default operator role")
	}
	configs := map[string]map[string]string{}
	for _, c := range realm.Configs {
		configs[c.Alias] = c.Config
	}
	var methods []string
	for _, f := range realm.Flows {
		for _, e := range f.Executions {
			if e.Authenticator != "matura-sign-in-policy" {
				continue
			}
			methods = append(methods, configs[e.Config]["method"])
			if got := configs[e.Config]["second_factor_role"]; got != cfg.OperatorRole {
				t.Errorf("flow %q: second_factor_role %q, want %q", f.Alias, got, cfg.OperatorRole)
			}
		}
	}
	slices.Sort(methods)
	if want := []string{"direct_grant", "password", "reset", "social"}; !slices.Equal(methods, want) {
		t.Errorf("sign-in policy steps: %v, want %v", methods, want)
	}

	// a tenant's identity provider has no sign-in policy step: its post-login flow asks holders of the role itself
	flows := map[string]int{}
	for i, f := range realm.Flows {
		flows[f.Alias] = i
	}
	conditional := func(flow, sub string) {
		t.Helper()
		for _, e := range realm.Flows[flows[flow]].Executions {
			if e.Flow == sub && e.Requirement == "CONDITIONAL" {
				return
			}
		}
		t.Fatalf("flow %q has no conditional sub-flow %q", flow, sub)
	}
	conditional("matura sso post login", "matura sso operator")
	conditional("matura sso operator", "matura sso operator second factor")
	steps := realm.Flows[flows["matura sso operator"]].Executions
	first, last := steps[0], steps[len(steps)-1]
	// Matura's condition, which also asks maturad whether operators need one (MATURA_OPERATOR_SECOND_FACTOR)
	if first.Authenticator != "matura-operator-second-factor" || first.Requirement != "REQUIRED" ||
		configs[first.Config]["condUserRole"] != cfg.OperatorRole {
		t.Errorf("the sub-flow's condition: %+v %v", first, configs[first.Config])
	}
	if last.Authenticator != "matura-second-factor" || last.Requirement != "REQUIRED" {
		t.Errorf("the sub-flow ends by enrolling a factor: %+v", last)
	}
}

// TestRealmRecordsSignInEvents: the shipped realm keeps who signed in, who failed to and what administrators changed
// (B6), without the representations of admin events, which can hold secrets. That Keycloak takes the settings is
// checked live by deploy/test.sh --live.
func TestRealmRecordsSignInEvents(t *testing.T) {
	raw, err := os.ReadFile("../../keycloak/realm/matura-realm.json")
	if err != nil {
		t.Fatal(err)
	}
	var realm struct {
		EventsEnabled      bool              `json:"eventsEnabled"`
		EventsExpiration   int               `json:"eventsExpiration"`
		EventsListeners    []string          `json:"eventsListeners"`
		EventTypes         []string          `json:"enabledEventTypes"`
		AdminEventsEnabled bool              `json:"adminEventsEnabled"`
		AdminEventsDetails *bool             `json:"adminEventsDetailsEnabled"`
		Attributes         map[string]string `json:"attributes"`
	}
	if err := json.Unmarshal(raw, &realm); err != nil {
		t.Fatal(err)
	}
	const ninetyDays = 90 * 24 * 60 * 60
	if !realm.EventsEnabled || !realm.AdminEventsEnabled {
		t.Errorf("events: %t, admin events: %t, want both on", realm.EventsEnabled, realm.AdminEventsEnabled)
	}
	if realm.AdminEventsDetails == nil || *realm.AdminEventsDetails {
		t.Error("adminEventsDetailsEnabled must be false: a representation can hold a secret")
	}
	if realm.EventsExpiration != ninetyDays || realm.Attributes["adminEventsExpiration"] != strconv.Itoa(ninetyDays) {
		t.Errorf("kept for %d s and (admin) %q s, want %d: without them the tables grow for ever", realm.EventsExpiration,
			realm.Attributes["adminEventsExpiration"], ninetyDays)
	}
	// every listener must exist in the shipped image: Keycloak's own log listener, and Matura's, which reports sign-ins
	// to maturad's audit log (keycloak/extensions: MaturaEventListenerFactory)
	if want := []string{"jboss-logging", "matura-events"}; !slices.Equal(realm.EventsListeners, want) {
		t.Errorf("listeners: %v, want %v", realm.EventsListeners, want)
	}
	factories, err := os.ReadFile("../../keycloak/extensions/src/main/resources/META-INF/services/" +
		"org.keycloak.events.EventListenerProviderFactory")
	if err != nil || !strings.Contains(string(factories), "dev.matura.keycloak.MaturaEventListenerFactory") {
		t.Errorf("the extension does not register the listener matura-events: %v", err)
	}
	// an empty list would store every type, token exchanges and refreshes included. CODE_TO_TOKEN_ERROR keeps a token
	// refused after the sign-in (an organisation's portal, a person who is not a member).
	for _, want := range []string{"LOGIN", "LOGIN_ERROR", "LOGOUT", "CODE_TO_TOKEN_ERROR", "CLIENT_LOGIN_ERROR", "REGISTER",
		"IDENTITY_PROVIDER_LOGIN", "IDENTITY_PROVIDER_LOGIN_ERROR", "RESET_PASSWORD", "RESET_PASSWORD_ERROR",
		"UPDATE_PASSWORD", "UPDATE_TOTP", "REMOVE_TOTP", "UPDATE_CREDENTIAL", "REMOVE_CREDENTIAL"} {
		if !slices.Contains(realm.EventTypes, want) {
			t.Errorf("event type %s is not recorded", want)
		}
	}
}

// TestRealmSocialFirstLogin reads the shipped realm's first-login flow for Google and GitHub (access features §2.3):
// Matura's rules first, then an account is made or, for an existing one, linked only after it is proven; never linked
// without proof, and the address is never reviewed (edited) before the account exists.
func TestRealmSocialFirstLogin(t *testing.T) {
	raw, err := os.ReadFile("../../keycloak/realm/matura-realm.json")
	if err != nil {
		t.Fatal(err)
	}
	var realm struct {
		Flows []struct {
			Alias      string `json:"alias"`
			TopLevel   bool   `json:"topLevel"`
			Executions []struct {
				Authenticator string `json:"authenticator"`
				Flow          string `json:"flowAlias"`
				Requirement   string `json:"requirement"`
			} `json:"authenticationExecutions"`
		} `json:"authenticationFlows"`
	}
	if err := json.Unmarshal(raw, &realm); err != nil {
		t.Fatal(err)
	}
	type step struct{ what, requirement string }
	flows := map[string][]step{}
	for _, f := range realm.Flows {
		for _, e := range f.Executions {
			what := e.Authenticator
			if e.Flow != "" {
				what = "flow:" + e.Flow
			}
			flows[f.Alias] = append(flows[f.Alias], step{what, e.Requirement})
		}
	}
	want := map[string][]step{
		"matura social first login": {{"matura-social", "REQUIRED"}, {"flow:matura social account", "REQUIRED"}},
		"matura social account": {{"idp-create-user-if-unique", "ALTERNATIVE"},
			{"flow:matura social existing account", "ALTERNATIVE"}},
		"matura social existing account": {{"idp-confirm-link", "REQUIRED"},
			{"flow:matura social prove account", "REQUIRED"}},
		"matura social prove account": {{"idp-email-verification", "ALTERNATIVE"},
			{"flow:matura social reauthenticate", "ALTERNATIVE"}},
		"matura social reauthenticate": {{"idp-username-password-form", "REQUIRED"},
			{"flow:matura social second factor", "CONDITIONAL"}},
		"matura social second factor": {{"conditional-user-configured", "REQUIRED"}, {"auth-otp-form", "ALTERNATIVE"},
			{"webauthn-authenticator", "ALTERNATIVE"}, {"webauthn-authenticator-passwordless", "ALTERNATIVE"},
			{"auth-recovery-authn-code-form", "ALTERNATIVE"}},
	}
	for alias, steps := range want {
		if !slices.Equal(flows[alias], steps) {
			t.Errorf("flow %q: %v, want %v", alias, flows[alias], steps)
		}
	}
	for alias := range want {
		for _, s := range flows[alias] {
			if s.what == "idp-auto-link" || s.what == "idp-review-profile" {
				t.Errorf("flow %q has %s", alias, s.what)
			}
		}
	}
}

// TestRealmAllowsNoPasswordGrant: no client of the shipped realm takes a password at the token endpoint, Keycloak's own
// admin-cli included, which Keycloak adds with that grant on to a realm whose file does not name it; and mail goes over
// TLS unless a setting says otherwise.
func TestRealmAllowsNoPasswordGrant(t *testing.T) {
	raw, err := os.ReadFile("../../keycloak/realm/matura-realm.json")
	if err != nil {
		t.Fatal(err)
	}
	var realm struct {
		Clients []struct {
			ClientID     string `json:"clientId"`
			BearerOnly   bool   `json:"bearerOnly"`
			DirectGrants *bool  `json:"directAccessGrantsEnabled"`
		} `json:"clients"`
		SMTP map[string]string `json:"smtpServer"`
	}
	if err := json.Unmarshal(raw, &realm); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range realm.Clients {
		names = append(names, c.ClientID)
		if !c.BearerOnly && (c.DirectGrants == nil || *c.DirectGrants) {
			t.Errorf("client %s does not switch the password grant off", c.ClientID)
		}
	}
	if !slices.Contains(names, "admin-cli") {
		t.Errorf("the realm file does not name admin-cli: %v", names)
	}
	if got := realm.SMTP["starttls"]; got != "${MATURA_KEYCLOAK_SMTP_STARTTLS:true}" {
		t.Errorf("starttls: %s", got)
	}
}

// TestRealmCommandLineClient: the client of `matura login` can only do the authorisation code flow with PKCE (S256),
// back to a port of the person's own computer, and gives maturad's audience. Its tokens end with the sign-in session:
// it may not ask for offline ones.
func TestRealmCommandLineClient(t *testing.T) {
	raw, err := os.ReadFile("../../keycloak/realm/matura-realm.json")
	if err != nil {
		t.Fatal(err)
	}
	var realm struct {
		Clients []map[string]any `json:"clients"`
	}
	if err := json.Unmarshal(raw, &realm); err != nil {
		t.Fatal(err)
	}
	var cli, console map[string]any
	for _, c := range realm.Clients {
		switch c["clientId"] {
		case store.CLIClientID:
			cli = c
		case "matura-console":
			console = c
		}
	}
	if cli == nil {
		t.Fatal("the realm has no client " + store.CLIClientID)
	}
	for setting, want := range map[string]any{"enabled": true, "publicClient": true, "standardFlowEnabled": true,
		"implicitFlowEnabled": false, "directAccessGrantsEnabled": false, "serviceAccountsEnabled": false,
		"redirectUris": []any{"http://127.0.0.1/*"}, "webOrigins": []any{},
		"defaultClientScopes": []any{"web-origins", "acr", "profile", "roles", "basic", "email"},
		"protocolMappers":     console["protocolMappers"],
		"attributes": map[string]any{"pkce.code.challenge.method": "S256",
			"oauth2.device.authorization.grant.enabled": "false", "oidc.ciba.grant.enabled": "false"}} {
		if !reflect.DeepEqual(cli[setting], want) {
			t.Errorf("%s: %v, want %v", setting, cli[setting], want)
		}
	}
	if _, set := cli["optionalClientScopes"]; set {
		t.Error("the client has optional scopes")
	}
	for _, uri := range console["redirectUris"].([]any) {
		if strings.Contains(uri.(string), "127.0.0.1") || strings.Contains(uri.(string), "localhost") {
			t.Errorf("the portal's client goes back to %s", uri)
		}
	}
}
