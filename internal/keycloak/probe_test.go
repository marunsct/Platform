// SPDX-License-Identifier: Apache-2.0

package keycloak_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// codeSteps matches the sign-in steps that may have to do with a code or a link sent by mail.
var codeSteps = regexp.MustCompile(`(?i)otp|email|code|magic|passwordless`)

// TestSignInStepsAgainstKeycloak prints which sign-in steps with a code or an email the Keycloak image has, with their
// settings, and which features of the server are on. It asserts nothing about what it finds: people read it in the
// job's log. It fails when a list cannot be read or is empty, so that a changed admin API is noticed.
func TestSignInStepsAgainstKeycloak(t *testing.T) {
	base := strings.TrimRight(os.Getenv("MATURA_TEST_KEYCLOAK_URL"), "/")
	if base == "" {
		t.Skip("MATURA_TEST_KEYCLOAK_URL is not set")
	}
	adm := masterAdmin(t, base)
	realm := "matura-it-" + randomHex(4)
	adm.call(t, "POST", "/admin/realms", map[string]any{"realm": realm, "enabled": true}, nil, http.StatusCreated)
	t.Cleanup(func() { adm.call(t, "DELETE", "/admin/realms/"+realm, nil, nil, http.StatusNoContent) })
	at := "/admin/realms/" + realm + "/authentication/"

	var out strings.Builder
	type step map[string]any
	list := func(kind, path, id string, mayBeEmpty bool, settings func(id string) string) {
		var steps []step
		adm.call(t, "GET", at+path, nil, &steps, http.StatusOK)
		if len(steps) == 0 && !mayBeEmpty {
			t.Errorf("%s: the list is empty", path)
		}
		slices.SortFunc(steps, func(a, b step) int { return strings.Compare(text(a[id]), text(b[id])) })
		fmt.Fprintf(&out, "\n%s: %d, of which with a code or an email:\n", kind, len(steps))
		for _, s := range steps {
			if text(s[id]) == "" {
				t.Errorf("%s: an entry without %s: %v", path, id, s)
			}
			said := strings.Join([]string{text(s[id]), text(s["displayName"]), text(s["name"]), text(s["description"])}, " | ")
			if !codeSteps.MatchString(said) {
				continue
			}
			fmt.Fprintf(&out, "  %s\n", said)
			if settings != nil {
				fmt.Fprint(&out, adm.settings(t, settings(url.PathEscape(text(s[id])))))
			}
		}
	}
	byID := func(id string) string { return at + "config-description/" + id }
	list("authenticators", "authenticator-providers", "id", false, byID)
	list("form actions", "form-action-providers", "id", false, byID)
	list("required actions", "required-actions", "alias", false,
		func(alias string) string { return at + "required-actions/" + alias + "/config-description" })
	list("required actions not registered in a new realm", "unregistered-required-actions", "providerId", true, nil)

	var info struct {
		SystemInfo struct {
			Version string `json:"version"`
		} `json:"systemInfo"`
		Features []struct {
			Name    string `json:"name"`
			Type    string `json:"type"` // DEFAULT, PREVIEW, EXPERIMENTAL …
			Enabled bool   `json:"enabled"`
		} `json:"features"`
	}
	adm.call(t, "GET", "/admin/serverinfo", nil, &info, http.StatusOK)
	if info.SystemInfo.Version == "" || len(info.Features) == 0 {
		t.Errorf("serverinfo: version %q, %d features", info.SystemInfo.Version, len(info.Features))
	}
	fmt.Fprintf(&out, "\nfeatures: %d\n", len(info.Features))
	on := 0
	for _, f := range info.Features {
		state := "off"
		if f.Enabled {
			state = "on"
			on++
		}
		fmt.Fprintf(&out, "  %-3s %-28s %s\n", state, f.Type, f.Name)
	}
	if on == 0 {
		t.Error("serverinfo: no feature is on, so the list does not say it as it did")
	}
	t.Logf("sign-in steps of Keycloak %s\n%s", info.SystemInfo.Version, out.String())
}

// text is v when it is a string on one line, else "".
func text(v any) string {
	s, _ := v.(string)
	return strings.Join(strings.Fields(s), " ")
}

// settings lists the settings of a step, a line each. Not every step can say: that is no failure.
func (a adminAPI) settings(t *testing.T, path string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, a.base+path, nil)
	req.Header.Set("Authorization", "Bearer "+a.token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		return fmt.Sprintf("      settings: not told (%d)\n", res.StatusCode)
	}
	var described struct {
		HelpText   string           `json:"helpText"`
		Properties []map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(raw, &described); err != nil {
		t.Errorf("%s: %v", path, err)
	}
	var out strings.Builder
	if h := text(described.HelpText); h != "" {
		fmt.Fprintf(&out, "      help: %s\n", h)
	}
	for _, p := range described.Properties {
		fmt.Fprintf(&out, "      setting %s (%s, default %v): %s\n", text(p["name"]), text(p["type"]), p["defaultValue"],
			text(p["helpText"]))
	}
	return out.String()
}
