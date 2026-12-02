// SPDX-License-Identifier: Apache-2.0

package keycloak_test

import (
	"context"
	"errors"
	"testing"

	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
)

// TestFederatedIdentities: an account's links are listed by provider and removed one at a time; a link that is not
// there, or an account Keycloak does not have, is ErrNotFound (as Keycloak 26.8.2 answers, seen against it).
func TestFederatedIdentities(t *testing.T) {
	ctx := context.Background()
	f := keycloaktest.New(t)
	c := newClient(t, f)
	id := f.AddAccount("ann@acme.test", "Ann", "Acme")
	f.Lock()
	f.IdPs["google"], f.IdPs["github"] = map[string]any{"alias": "google"}, map[string]any{"alias": "github"}
	f.Unlock()

	if got, err := c.FederatedIdentities(ctx, id); err != nil || len(got) != 0 {
		t.Fatalf("none linked: %v %v", got, err)
	}
	f.Link(id, "google", "g-1", "ann@gmail.com")
	f.Link(id, "github", "gh-1", "ann-gh")
	got, err := c.FederatedIdentities(ctx, id)
	if err != nil || len(got) != 2 || got[0] != (keycloak.FederatedIdentity{Provider: "github", UserID: "gh-1",
		Username: "ann-gh"}) || got[1].Provider != "google" || got[1].Username != "ann@gmail.com" {
		t.Fatalf("linked: %+v %v", got, err)
	}
	if err := c.RemoveFederatedIdentity(ctx, id, "google"); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveFederatedIdentity(ctx, id, "google"); !errors.Is(err, keycloak.ErrNotFound) {
		t.Fatalf("removing it again: %v", err)
	}
	if links := f.Links(id); len(links) != 1 || links[0] != "github" {
		t.Fatalf("links left: %v", links)
	}
	if _, err := c.FederatedIdentities(ctx, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, keycloak.ErrNotFound) {
		t.Fatalf("no such account: %v", err)
	}
}
