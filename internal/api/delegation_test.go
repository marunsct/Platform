// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// TestAgentClientIDsAreWhatTheExtensionAdds: the extension adds to a person's token only names of the form of an
// agent's client id. The ids made here have that form, and a service account's do not.
func TestAgentClientIDsAreWhatTheExtensionAdds(t *testing.T) {
	const file = "../../keycloak/extensions/src/main/java/dev/matura/keycloak/MaturaClaims.java"
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`AGENT_CLIENT = Pattern\.compile\("([^"]+)"\)`).FindSubmatch(src)
	if found == nil {
		t.Fatalf("%s has no AGENT_CLIENT pattern", file)
	}
	form := regexp.MustCompile("^(?:" + string(found[1]) + ")$")
	for range 20 {
		if id := newAgentClientID("agent"); !form.MatchString(id) {
			t.Errorf("an agent's client id %q does not match %s", id, form)
		}
		if id := newAgentClientID("service"); form.MatchString(id) {
			t.Errorf("a service account's client id %q matches %s", id, form)
		}
	}
}

// TestDelegatesLeftOutAreLoggedOnce: that a token could not name every agent is said once an hour for each
// organisation and app, and not at all when none was left out.
func TestDelegatesLeftOutAreLoggedOnce(t *testing.T) {
	var out bytes.Buffer
	s := New(nil, nil, nil, slog.New(slog.NewTextHandler(&out, nil)))
	acme, globex := uuid.New(), uuid.New()
	of := func(id uuid.UUID, more bool) store.TokenContext {
		return store.TokenContext{TenantID: &id, AudLeftOut: more}
	}
	s.warnDelegatesLeftOut(t.Context(), "notes", of(acme, false))
	if out.Len() != 0 {
		t.Fatalf("logged: %s", out.String())
	}
	for range 3 {
		s.warnDelegatesLeftOut(t.Context(), "notes", of(acme, true))
	}
	s.warnDelegatesLeftOut(t.Context(), "notes", of(globex, true))
	s.warnDelegatesLeftOut(t.Context(), "billing", of(acme, true))
	if n := strings.Count(out.String(), "cannot exchange"); n != 3 {
		t.Errorf("logged %d times, want 3:\n%s", n, out.String())
	}
}
