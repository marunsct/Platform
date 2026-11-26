// SPDX-License-Identifier: Apache-2.0

package keycloak_test

import (
	"encoding/json"
	"os"
	"slices"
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
