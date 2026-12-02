// SPDX-License-Identifier: Apache-2.0

package social_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/social"
)

const (
	googleSecret = "GOCSPX-google-secret-never-logged"
	githubSecret = "github-secret-never-logged-0123456789"
)

type env struct {
	fake *keycloaktest.Server
	kc   *keycloak.Client
	logs *bytes.Buffer
}

func newEnv(t *testing.T) env {
	t.Helper()
	fake := keycloaktest.New(t)
	fake.MaskSecrets = true
	fake.Flows = append(fake.Flows, social.FirstLoginFlow, social.PostLoginFlow)
	kc, err := keycloak.New(keycloak.Config{BaseURL: fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	return env{fake: fake, kc: kc, logs: &bytes.Buffer{}}
}

func (e env) reconciler(s social.Settings) *social.Reconciler {
	return &social.Reconciler{KC: e.kc, Settings: s, Log: slog.New(slog.NewTextHandler(e.logs, nil))}
}

func (e env) round(t *testing.T, s social.Settings) map[string]string {
	t.Helper()
	states, err := e.reconciler(s).Round(context.Background(), true)
	if err != nil {
		t.Fatalf("round: %v", err)
	}
	return states
}

func (e env) idp(alias string) map[string]any {
	e.fake.Lock()
	defer e.fake.Unlock()
	return e.fake.IdPs[alias]
}

func (e env) writes() int {
	e.fake.Lock()
	defer e.fake.Unlock()
	return e.fake.IdPWrites
}

func cfg(idp map[string]any) map[string]any {
	c, _ := idp["config"].(map[string]any)
	return c
}

func both() social.Settings {
	return social.Settings{
		"google": {ClientID: "g-id.apps.googleusercontent.com", ClientSecret: googleSecret, HostedDomain: "acme.test"},
		"github": {ClientID: "Iv1.github", ClientSecret: githubSecret},
	}
}

func TestReconcilerMakesProvidersAndKeepsThem(t *testing.T) {
	e := newEnv(t)
	states := e.round(t, both())
	if states["google"] != social.On || states["github"] != social.On {
		t.Fatalf("states %v", states)
	}
	g, gh := e.idp("google"), e.idp("github")
	if g["providerId"] != "google" || g["trustEmail"] != true || g["enabled"] != true || g["hideOnLogin"] != false ||
		g["firstBrokerLoginFlowAlias"] != social.FirstLoginFlow ||
		g["postBrokerLoginFlowAlias"] != social.PostLoginFlow {
		t.Fatalf("google %v", g)
	}
	if c := cfg(g); c["clientId"] != "g-id.apps.googleusercontent.com" || c["clientSecret"] != googleSecret ||
		c["syncMode"] != "IMPORT" || c[social.ManagedKey] != "true" || c["hostedDomain"] != "acme.test" ||
		c[social.SecretDigestKey] == "" || strings.Contains(c[social.SecretDigestKey].(string), googleSecret) {
		t.Fatalf("google config %v", c)
	}
	if gh["trustEmail"] != false || cfg(gh)["hostedDomain"] != nil {
		t.Fatalf("github: its addresses are never trusted %v", gh)
	}

	// unchanged: nothing is written, though Keycloak gives the secret back masked
	before := e.writes()
	if states := e.round(t, both()); states["google"] != social.On || states["github"] != social.On {
		t.Fatalf("second round %v", states)
	}
	if e.writes() != before {
		t.Fatalf("an unchanged provider was written again (%d writes)", e.writes()-before)
	}

	// a new secret is written, though nothing else changed
	s := both()
	g2 := s["google"]
	g2.ClientSecret = "GOCSPX-rotated-secret"
	s["google"] = g2
	e.round(t, s)
	if cfg(e.idp("google"))["clientSecret"] != "GOCSPX-rotated-secret" || e.writes() != before+1 {
		t.Fatalf("rotated secret not written: %v (%d writes)", cfg(e.idp("google")), e.writes()-before)
	}

	// changed by hand in Keycloak: brought back
	e.fake.Lock()
	e.fake.IdPs["github"]["firstBrokerLoginFlowAlias"] = "first broker login"
	e.fake.Unlock()
	e.round(t, s)
	if e.idp("github")["firstBrokerLoginFlowAlias"] != social.FirstLoginFlow {
		t.Fatal("the stock first-login flow was left on the provider")
	}

	// settings gone: disabled, not deleted, the secret kept for when it comes back
	states = e.round(t, social.Settings{"google": s["google"]})
	if states["github"] != social.Off || e.idp("github") == nil || e.idp("github")["enabled"] != false {
		t.Fatalf("github should be disabled and kept: %v %v", states, e.idp("github"))
	}
	if cfg(e.idp("github"))["clientSecret"] != githubSecret {
		t.Fatal("disabling lost the secret")
	}
	before = e.writes()
	e.round(t, social.Settings{"google": s["google"]})
	if e.writes() != before {
		t.Fatal("a disabled provider was written again")
	}

	for _, secret := range []string{googleSecret, githubSecret, "GOCSPX-rotated-secret"} {
		if strings.Contains(e.logs.String(), secret) {
			t.Fatalf("a secret is in the log:\n%s", e.logs)
		}
	}
}

func TestReconcilerLeavesUnmarkedProvidersAlone(t *testing.T) {
	e := newEnv(t)
	handmade := map[string]any{"alias": "github", "providerId": "github", "enabled": true,
		"firstBrokerLoginFlowAlias": "first broker login",
		"config":                    map[string]any{"clientId": "by-hand", "clientSecret": "by-hand-secret"}}
	e.fake.Lock()
	e.fake.IdPs["github"] = handmade
	e.fake.Unlock()
	states := e.round(t, social.Settings{})
	if states["github"] != social.Off || e.writes() != 0 {
		t.Fatalf("an unmarked provider was changed: %v, %d writes", states, e.writes())
	}
	if !strings.Contains(e.logs.String(), "did not make") {
		t.Fatalf("no log line about the provider left alone:\n%s", e.logs)
	}

	// configured: adopted, with the new flow, and its other settings kept
	e.fake.Lock()
	cfg(e.fake.IdPs["github"])["guiOrder"] = "3"
	e.fake.Unlock()
	states = e.round(t, social.Settings{"github": both()["github"]})
	gh := e.idp("github")
	if states["github"] != social.On || gh["firstBrokerLoginFlowAlias"] != social.FirstLoginFlow ||
		cfg(gh)[social.ManagedKey] != "true" || cfg(gh)["guiOrder"] != "3" || cfg(gh)["clientId"] != "Iv1.github" {
		t.Fatalf("not adopted: %v %v", states, gh)
	}
}

func TestReconcilerNeedsTheFirstLoginFlow(t *testing.T) {
	e := newEnv(t)
	e.fake.Lock()
	e.fake.Flows = []string{"matura browser", social.PostLoginFlow}
	e.fake.Unlock()
	r := e.reconciler(both())
	states, err := r.Round(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if states["google"] != social.RealmOutdated || states["github"] != social.RealmOutdated || e.writes() != 0 {
		t.Fatalf("an outdated realm got providers: %v, %d writes", states, e.writes())
	}
	if !strings.Contains(e.logs.String(), "update_realm.py") {
		t.Fatalf("the log does not say what to do:\n%s", e.logs)
	}
	// logged once, not at every round
	n := strings.Count(e.logs.String(), "update_realm.py")
	if _, err := r.Round(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if strings.Count(e.logs.String(), "update_realm.py") != n {
		t.Fatal("the same problem was logged again")
	}
}

func TestReconcilerRefusesAProviderOfAnotherKind(t *testing.T) {
	e := newEnv(t)
	e.fake.Lock()
	e.fake.IdPs["google"] = map[string]any{"alias": "google", "providerId": "oidc", "enabled": true,
		"config": map[string]any{}}
	e.fake.Unlock()
	states := e.round(t, both())
	if states["google"] != social.Error || e.idp("google")["providerId"] != "oidc" {
		t.Fatalf("a provider of another kind was taken over: %v %v", states, e.idp("google"))
	}
	if states["github"] != social.On {
		t.Fatalf("github should not suffer: %v", states)
	}
}

func TestReconcilerReadOnlyAndFailures(t *testing.T) {
	e := newEnv(t)
	states, err := e.reconciler(both()).Round(context.Background(), false)
	if err != nil || states["google"] != social.Off || e.writes() != 0 {
		t.Fatalf("a replica that does not lead wrote: %v %v %d", states, err, e.writes())
	}
	e.round(t, both())
	if states, _ := e.reconciler(both()).Round(context.Background(), false); states["google"] != social.On {
		t.Fatalf("a replica that does not lead reads the state: %v", states)
	}

	e.fake.Lock()
	e.fake.Down = true
	e.fake.Unlock()
	var reported map[string]string
	r := e.reconciler(both())
	r.Report = func(s map[string]string) { reported = s }
	if _, err := r.Round(context.Background(), true); err == nil {
		t.Fatal("no error while Keycloak is down")
	}
	if reported["google"] != social.Error || reported["github"] != social.Error {
		t.Fatalf("reported %v", reported)
	}
	for _, secret := range []string{googleSecret, githubSecret} {
		if strings.Contains(e.logs.String(), secret) {
			t.Fatalf("a secret is in the log:\n%s", e.logs)
		}
	}
}

func TestReconcilerRunRetriesUntilKeycloakAnswers(t *testing.T) {
	e := newEnv(t)
	e.fake.Lock()
	e.fake.Down = true
	e.fake.Unlock()
	var mu sync.Mutex
	var last map[string]string
	r := e.reconciler(both())
	r.Retry, r.MaxRetry, r.Every = 10*time.Millisecond, 20*time.Millisecond, time.Hour
	r.Report = func(s map[string]string) { mu.Lock(); last = s; mu.Unlock() }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	time.Sleep(50 * time.Millisecond)
	e.fake.Lock()
	e.fake.Down = false
	e.fake.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		on := last["google"] == social.On
		mu.Unlock()
		if on {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never on: %v", last)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestReserved(t *testing.T) {
	for alias, want := range map[string]bool{"google": true, "github": true, "t-acme": false, "Google": false} {
		if social.Reserved(alias) != want {
			t.Errorf("Reserved(%q) = %v", alias, !want)
		}
	}
}

func TestReconcilerRunNoticesAnUpdatedRealm(t *testing.T) {
	e := newEnv(t)
	e.fake.Lock()
	e.fake.Flows = []string{social.PostLoginFlow}
	e.fake.Unlock()
	var mu sync.Mutex
	var last map[string]string
	r := e.reconciler(both())
	r.Retry, r.MaxRetry, r.Every = 10*time.Millisecond, 20*time.Millisecond, time.Hour
	r.Report = func(s map[string]string) { mu.Lock(); last = s; mu.Unlock() }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if last["github"] != social.RealmOutdated {
		t.Errorf("before the update: %v", last)
	}
	mu.Unlock()
	e.fake.Lock()
	e.fake.Flows = append(e.fake.Flows, social.FirstLoginFlow) // keycloak/update_realm.py --apply ran
	e.fake.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		on := last["github"] == social.On
		mu.Unlock()
		if on {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the updated realm was not noticed: %v", last)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
