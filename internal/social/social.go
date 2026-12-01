// SPDX-License-Identifier: Apache-2.0

// Package social makes the Google and GitHub sign-in providers in Keycloak from maturad's settings (access features
// §2.3). The operator configures a provider with MATURA_SOCIAL_<NAME>_CLIENT_ID and _CLIENT_SECRET; the Reconciler
// creates the provider in the realm, keeps it as configured, and disables it (never deletes it, so people's links to
// it survive a mistake in the settings) when the settings go away.
//
// Every provider it makes is bound to the first-login flow "matura social first login", which never links a social
// identity to an account whose address was never confirmed. A realm without that flow (imported before it existed,
// and not yet updated with keycloak/update_realm.py) gets no provider: the Reconciler never falls back to Keycloak's
// stock first-login flow.
//
// Client secrets are never logged and never compared with what Keycloak holds (Keycloak masks them when a provider
// is read back): the provider's config keeps matura.secretDigest, a SHA-256 of the client id and secret, and the
// provider is written again when that digest differs.
package social

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/metrics/stats"
)

// Flow aliases the providers are bound to (keycloak/realm/matura-realm.json).
const (
	FirstLoginFlow = "matura social first login"
	PostLoginFlow  = "matura post broker login"
)

// Keys of a provider's config that are Matura's own.
const (
	ManagedKey      = "matura.managed"      // "true": maturad made or adopted the provider and keeps it
	SecretDigestKey = "matura.secretDigest" // hex SHA-256 of client id and secret, to see a changed secret
)

// States of a provider, as GET /admin/v1/stats reports them.
const (
	On            = "on"
	Off           = "off"
	RealmOutdated = "realm-outdated" // the realm lacks FirstLoginFlow: run keycloak/update_realm.py
	Error         = "error"          // Keycloak refused, or holds a provider of this alias of another kind
)

// LeaderLock is the advisory lock (store.TryLeader) of the replica that writes the providers.
const LeaderLock = 7351031

// Names are the provider aliases, in the order they are shown. They are also Keycloak's provider ids.
var Names = []string{"google", "github"}

// Reserved says whether an alias belongs to a social provider, which nothing else may take.
func Reserved(alias string) bool {
	for _, n := range Names {
		if alias == n {
			return true
		}
	}
	return false
}

// Provider is one provider's settings. A provider without a client id is not configured.
type Provider struct {
	ClientID, ClientSecret string
	HostedDomain           string // Google only: accounts of that Workspace domain only
}

func (p Provider) configured() bool { return p.ClientID != "" && p.ClientSecret != "" }

// Digest is what the provider's config keeps instead of the secret.
func (p Provider) Digest() string {
	sum := sha256.Sum256([]byte(p.ClientID + "\x00" + p.ClientSecret))
	return hex.EncodeToString(sum[:])
}

// Settings are the configured providers by alias (google, github).
type Settings map[string]Provider

// Keycloak is the part of the admin API the Reconciler uses (*keycloak.Client).
type Keycloak interface {
	FlowExists(ctx context.Context, alias string) (bool, error)
	IdentityProvider(ctx context.Context, alias string) (keycloak.IdentityProvider, error)
	CreateIdentityProvider(ctx context.Context, idp keycloak.IdentityProvider) error
	UpdateIdentityProvider(ctx context.Context, idp keycloak.IdentityProvider) error
}

// Leader takes the lock that makes one replica the one that writes (store.TryLeader with a key of its own). lead ends
// when the lock is lost.
type Leader func(ctx context.Context) (lead context.Context, release func(), ok bool, err error)

// Reconciler brings the realm's social providers to the settings.
type Reconciler struct {
	KC       Keycloak
	Settings Settings
	Log      *slog.Logger
	// Report receives each provider's state after every round (all of Names).
	Report func(map[string]string)
	// Leader, when set, makes only the lock holder write; other replicas only read what is there, to report it.
	Leader Leader
	// Every is how often a round runs again after one that succeeded (default 10 minutes): a provider changed by hand
	// is brought back. Retry is the first wait after a round that failed (default 2 s), doubled up to MaxRetry
	// (default 2 minutes).
	Every, Retry, MaxRetry time.Duration

	once   sync.Once
	warned map[string]string // the last thing logged per alias, so a round that changes nothing logs nothing
}

func (r *Reconciler) defaults() {
	r.once.Do(func() {
		if r.Log == nil {
			r.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
		}
		if r.Every == 0 {
			r.Every = 10 * time.Minute
		}
		if r.Retry == 0 {
			r.Retry = 2 * time.Second
		}
		if r.MaxRetry == 0 {
			r.MaxRetry = 2 * time.Minute
		}
		r.warned = map[string]string{}
	})
}

// Run loops until ctx ends: a round now, again after Every; sooner (Retry, doubled up to MaxRetry) after a failure or
// while a configured provider is not on, so that a realm updated while maturad runs gets its providers within
// MaxRetry. It never blocks maturad's start.
func (r *Reconciler) Run(ctx context.Context) {
	r.defaults()
	wait := r.Retry
	for ctx.Err() == nil {
		write, lead, release := false, ctx, func() {}
		if r.Leader != nil {
			l, rel, ok, err := r.Leader(ctx)
			if err != nil && ctx.Err() == nil {
				r.Log.Warn("social sign-in: leader check failed", "err", err)
			}
			if ok {
				write, lead, release = true, l, rel
			}
		} else {
			write = true
		}
		states, err := r.Round(lead, write)
		// the lock is held for one round only; a replica that only reads leaves the outcome to the one that writes
		switch {
		case !write:
			stats.Idle(stats.SocialSignIn)
		case lead.Err() == nil:
			stats.Round(stats.SocialSignIn, err)
		}
		release()
		next := r.Every
		// soon again while something is not as configured: Keycloak failing, or a realm that is being updated
		if err != nil || slices.ContainsFunc(Names, func(n string) bool {
			return states[n] == Error || (r.Settings[n].configured() && states[n] != On)
		}) {
			next, wait = wait, min(wait*2, r.MaxRetry)
		} else {
			wait = r.Retry
		}
		select {
		case <-ctx.Done():
		case <-time.After(next):
		}
	}
}

// Round looks at each provider and, with write, changes what differs from the settings. It reports and returns the
// states, and an error when Keycloak could not be asked or refused a change (the next round tries again).
func (r *Reconciler) Round(ctx context.Context, write bool) (map[string]string, error) {
	r.defaults()
	states := map[string]string{}
	for _, n := range Names {
		states[n] = Off
	}
	var errs []error
	flow, err := r.KC.FlowExists(ctx, FirstLoginFlow)
	if err != nil {
		errs = append(errs, err)
		r.note("", "flows", "social sign-in: cannot read the realm's flows yet; trying again", "err", err)
		for _, n := range Names {
			if r.Settings[n].configured() {
				states[n] = Error
			}
		}
	} else {
		r.note("", "", "")
		for _, n := range Names {
			st, err := r.one(ctx, n, flow, write)
			states[n] = st
			if err != nil {
				errs = append(errs, err)
			}
		}
	}
	if r.Report != nil {
		r.Report(maps.Clone(states))
	}
	return states, errors.Join(errs...)
}

// one brings one provider to its settings.
func (r *Reconciler) one(ctx context.Context, alias string, flow, write bool) (string, error) {
	want := r.Settings[alias]
	cur, err := r.KC.IdentityProvider(ctx, alias)
	exists := err == nil
	if err != nil && !errors.Is(err, keycloak.ErrNotFound) {
		r.note(alias, "read", "social sign-in: cannot read the provider", "provider", alias, "err", err)
		if want.configured() {
			return Error, err
		}
		return Off, err
	}
	managed := exists && cur.Config[ManagedKey] == "true"
	if !want.configured() {
		switch {
		case !exists:
			r.note(alias, "", "")
		case !managed:
			r.note(alias, "unmanaged", "social sign-in: a provider of this alias that maturad did not make is left "+
				"as it is; it is not configured in maturad's settings", "provider", alias)
		case cur.Enabled && write:
			cur.Enabled = false
			if err := r.KC.UpdateIdentityProvider(ctx, cur); err != nil {
				r.note(alias, "disable", "social sign-in: cannot disable the provider", "provider", alias, "err", err)
				return Off, err
			}
			r.Log.Info("social sign-in: provider disabled, its settings are gone (its links are kept)",
				"provider", alias)
			r.note(alias, "", "")
		}
		return Off, nil
	}
	if !flow {
		r.note(alias, "outdated", "social sign-in stays off: the realm has no flow \""+FirstLoginFlow+"\". Run "+
			"keycloak/update_realm.py --apply (docs/guide/upgrade.md), then restart maturad", "provider", alias)
		return RealmOutdated, nil
	}
	if exists && cur.ProviderID != alias {
		r.note(alias, "kind", "social sign-in stays off: the realm has a provider of this alias of another kind; "+
			"rename or delete it in Keycloak", "provider", alias, "kind", cur.ProviderID)
		return Error, nil
	}
	next := desired(alias, want, cur, exists)
	if exists && same(cur, next) {
		r.note(alias, "", "")
		return On, nil
	}
	if !write {
		return Off, nil // the leader makes it; until then it is not what the settings say
	}
	if exists {
		if !managed {
			r.Log.Info("social sign-in: adopting the provider that is in the realm", "provider", alias)
		}
		err = r.KC.UpdateIdentityProvider(ctx, next)
	} else {
		err = r.KC.CreateIdentityProvider(ctx, next)
	}
	if err != nil {
		r.note(alias, "write", "social sign-in: Keycloak refused the provider", "provider", alias, "err", err)
		return Error, err
	}
	r.Log.Info("social sign-in: provider is on", "provider", alias, "created", !exists)
	r.note(alias, "", "")
	return On, nil
}

// desired is the provider as the settings make it, keeping what else an existing one holds (its other config, its
// display name, its id).
func desired(alias string, p Provider, cur keycloak.IdentityProvider, exists bool) keycloak.IdentityProvider {
	out := keycloak.IdentityProvider{Config: map[string]string{}}
	if exists {
		out = cur
		out.Config = maps.Clone(cur.Config)
		if out.Config == nil {
			out.Config = map[string]string{}
		}
	}
	out.Alias, out.ProviderID = alias, alias
	out.Enabled, out.HideOnLogin = true, false
	// Google says whether it checked the address; GitHub does not, so its addresses are confirmed by mail
	out.TrustEmail = alias == "google"
	out.FirstBrokerLoginFlowAlias, out.PostBrokerLoginFlowAlias = FirstLoginFlow, PostLoginFlow
	out.Config["clientId"] = p.ClientID
	out.Config["clientSecret"] = p.ClientSecret
	out.Config["syncMode"] = "IMPORT"
	out.Config[ManagedKey] = "true"
	out.Config[SecretDigestKey] = p.Digest()
	if alias == "google" && p.HostedDomain != "" {
		out.Config["hostedDomain"] = p.HostedDomain
	} else {
		delete(out.Config, "hostedDomain")
	}
	return out
}

// same compares what the settings decide; the secret through its digest, as Keycloak does not give it back.
func same(cur, want keycloak.IdentityProvider) bool {
	if cur.Enabled != want.Enabled || cur.TrustEmail != want.TrustEmail || cur.HideOnLogin != want.HideOnLogin ||
		cur.FirstBrokerLoginFlowAlias != want.FirstBrokerLoginFlowAlias ||
		cur.PostBrokerLoginFlowAlias != want.PostBrokerLoginFlowAlias {
		return false
	}
	for _, k := range []string{"clientId", "syncMode", ManagedKey, SecretDigestKey, "hostedDomain"} {
		if cur.Config[k] != want.Config[k] {
			return false
		}
	}
	return true
}

// note logs msg once while it stays the same for the alias (what "" means: nothing to say now). An error is logged at
// error level, the rest at warn.
func (r *Reconciler) note(alias, what, msg string, args ...any) {
	if r.warned[alias] == what {
		return
	}
	r.warned[alias] = what
	if what == "" {
		return
	}
	level := slog.LevelWarn
	if what == "outdated" || what == "write" || what == "kind" || what == "error" {
		level = slog.LevelError
	}
	r.Log.Log(context.Background(), level, msg, args...)
}
