// SPDX-License-Identifier: Apache-2.0

package keycloak_test

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/marunsct/Platform/internal/config"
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
	if first.Authenticator != "conditional-user-role" || first.Requirement != "REQUIRED" ||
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
	// every listener must exist in the shipped image: Keycloak's own log listener, so far
	if want := []string{"jboss-logging"}; !slices.Equal(realm.EventsListeners, want) {
		t.Errorf("listeners: %v, want %v", realm.EventsListeners, want)
	}
	// an empty list would store every type, token exchanges and refreshes included
	for _, want := range []string{"LOGIN", "LOGIN_ERROR", "LOGOUT", "CLIENT_LOGIN_ERROR", "REGISTER",
		"IDENTITY_PROVIDER_LOGIN", "IDENTITY_PROVIDER_LOGIN_ERROR", "RESET_PASSWORD", "RESET_PASSWORD_ERROR",
		"UPDATE_PASSWORD", "UPDATE_TOTP", "REMOVE_TOTP", "UPDATE_CREDENTIAL", "REMOVE_CREDENTIAL"} {
		if !slices.Contains(realm.EventTypes, want) {
			t.Errorf("event type %s is not recorded", want)
		}
	}
}
