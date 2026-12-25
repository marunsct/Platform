// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// delegation is an organisation with one person, and the app devflow with auth.delegation as given.
type delegation struct {
	t    *testing.T
	st   *store.Store
	pool *pgxpool.Pool
	acme store.Tenant
	p    store.UserProfile
	made int
}

func newDelegation(t *testing.T, setting string) *delegation {
	st, _, pool, acme, p := tokenSetup(t)
	d := &delegation{t: t, st: st, pool: pool, acme: acme, p: p}
	d.apply(setting)
	return d
}

func (d *delegation) apply(setting string) {
	d.t.Helper()
	m := devflow
	m.Auth.Delegation = setting
	if _, err := d.st.ApplyManifest(ctx, store.Scope{Operator: true}, m, false); err != nil {
		d.t.Fatal(err)
	}
}

// agent makes an agent in an organisation owned by owner, with a role in devflow unless role is "".
func (d *delegation) agent(tn store.Tenant, owner uuid.UUID, kind, role string) store.Agent {
	d.t.Helper()
	d.made++
	prefix := "agent-"
	if kind == "service" {
		prefix = "svc-"
	}
	in := store.NewAgent{Kind: kind, Name: fmt.Sprintf("%s %d", kind, d.made), OwnerID: owner, Consent: "implicit"}
	if role != "" {
		in.Grants = []store.NewGrant{{App: "devflow", Role: role}}
	}
	id := ids.New()
	a, err := d.st.CreateAgent(ctx, store.Scope{UserID: owner}, tn.ID, in, fmt.Sprintf("%s%012x", prefix, d.made),
		id.String(), id)
	if err != nil {
		d.t.Fatal(err)
	}
	return a
}

func (d *delegation) exec(sql string, args ...any) {
	d.t.Helper()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		d.t.Fatal(err)
	}
	if tag, err := tx.Exec(ctx, sql, args...); err != nil || tag.RowsAffected() == 0 {
		d.t.Fatalf("%s: %v %v", sql, tag, err)
	}
	if err := tx.Commit(ctx); err != nil {
		d.t.Fatal(err)
	}
}

func (d *delegation) token() store.TokenContext {
	d.t.Helper()
	out, err := d.st.TokenContextFor(ctx, store.TokenRequest{User: d.p, ClientID: "devflow", Tenant: d.acme.Slug})
	if err != nil {
		d.t.Fatal(err)
	}
	return out
}

func (d *delegation) wants(what string, agents ...store.Agent) {
	d.t.Helper()
	var want []string
	for _, a := range agents {
		want = append(want, a.ClientID)
	}
	if out := d.token(); !slices.Equal(out.AudAlso, want) || out.AudLeftOut {
		d.t.Errorf("%s: %v (left out %v), want %v", what, out.AudAlso, out.AudLeftOut, want)
	}
}

// TestDelegationAudience: a person's token for an app with auth.delegation names the organisation's own agents that
// hold a role in the app, and nobody else.
func TestDelegationAudience(t *testing.T) {
	d := newDelegation(t, store.DelegationOrganisationAgents)
	first := d.agent(d.acme, d.p.ID, "agent", "viewer")
	d.agent(d.acme, d.p.ID, "agent", "")
	d.agent(d.acme, d.p.ID, "service", "viewer")
	globex := tenant(t, d.st, d.p.ID, "globex") // the same person's other organisation
	if _, err := d.st.EnableApp(ctx, store.Scope{UserID: d.p.ID}, globex.ID, "devflow"); err != nil {
		t.Fatal(err)
	}
	d.agent(globex, d.p.ID, "agent", "viewer")
	second := d.agent(d.acme, d.p.ID, "agent", "operator")
	d.wants("two agents with a role", first, second)

	// somebody without an organisation gets a token that names no agent
	nobody := store.UserProfile{ID: ids.New(), Email: "n@example.test", EmailVerified: true}
	out, err := d.st.TokenContextFor(ctx, store.TokenRequest{User: nobody, ClientID: "devflow"})
	if err != nil || out.TenantID != nil || out.AudAlso != nil {
		t.Errorf("no organisation: %+v %v", out, err)
	}
}

// TestDelegationOffByDefault: without the setting the answer has nothing new, and taking the setting out ends it.
func TestDelegationOffByDefault(t *testing.T) {
	d := newDelegation(t, "")
	a := d.agent(d.acme, d.p.ID, "agent", "viewer")
	raw, err := json.Marshal(d.token())
	if err != nil || strings.Contains(string(raw), "aud_") {
		t.Errorf("without the setting: %s %v", raw, err)
	}
	d.apply(store.DelegationOrganisationAgents)
	d.wants("with the setting", a)
	d.apply("")
	d.wants("taken out again")
}

// TestDelegationAtTwenty: a token names at most 20 agents, the oldest, and the answer says that there are more.
func TestDelegationAtTwenty(t *testing.T) {
	d := newDelegation(t, store.DelegationOrganisationAgents)
	var oldest []store.Agent
	for range 20 {
		oldest = append(oldest, d.agent(d.acme, d.p.ID, "agent", "viewer"))
	}
	d.wants("exactly 20", oldest...)
	for range 5 {
		d.agent(d.acme, d.p.ID, "agent", "viewer")
	}
	out := d.token()
	if len(out.AudAlso) != 20 || !out.AudLeftOut || out.AudAlso[0] != oldest[0].ClientID ||
		out.AudAlso[19] != oldest[19].ClientID {
		t.Errorf("25 agents: %v, left out %v", out.AudAlso, out.AudLeftOut)
	}
}

// TestDelegationStopsWithTheAgent: an agent that could not get a token itself is not named in the next one.
func TestDelegationStopsWithTheAgent(t *testing.T) {
	d := newDelegation(t, store.DelegationOrganisationAgents)
	a := d.agent(d.acme, d.p.ID, "agent", "viewer")
	for _, c := range []struct{ what, off, on string }{
		{"deactivated", `UPDATE agent SET status = 'deactivated' WHERE id = $1`, `UPDATE agent SET status = 'active' WHERE id = $1`},
		{"expired", `UPDATE agent SET expires_at = now() - interval '1 second' WHERE id = $1`,
			`UPDATE agent SET expires_at = now() + interval '1 hour' WHERE id = $1`},
		{"no active member", `UPDATE membership SET status = 'deactivated' WHERE user_id = $1`,
			`UPDATE membership SET status = 'active' WHERE user_id = $1`},
		{"without a role", `UPDATE role_grant SET status = 'revoked' WHERE subject_id = $1`,
			`UPDATE role_grant SET status = 'active' WHERE subject_id = $1`},
	} {
		d.exec(c.off, a.ID)
		d.wants(c.what)
		d.exec(c.on, a.ID)
		d.wants("no longer "+c.what, a)
	}
}

// TestDelegationNotOnAgentTokens: an agent's own token and a delegated one name no further agent, so a delegated
// token cannot be handed on to another agent.
func TestDelegationNotOnAgentTokens(t *testing.T) {
	d := newDelegation(t, store.DelegationOrganisationAgents)
	a := d.agent(d.acme, d.p.ID, "agent", "viewer")
	d.agent(d.acme, d.p.ID, "agent", "viewer")
	for what, u := range map[string]store.UserProfile{"own": {ID: a.ID}, "delegated": d.p} {
		out, err := d.st.TokenContextFor(ctx, store.TokenRequest{User: u, ClientID: a.ClientID, App: "devflow",
			Now: time.Now()})
		if err != nil || out.Audience != "devflow" || out.AudAlso != nil || out.AudLeftOut {
			t.Errorf("%s token: %+v %v", what, out, err)
		}
	}
}

// TestDelegationSetting: the manifest takes one value or none, people who are not operators do not read it, and a
// change of it is marked in a preview as a change of what the app's tokens carry.
func TestDelegationSetting(t *testing.T) {
	st, _ := setup(t)
	m := devflow
	for _, v := range []string{"all", "Organisation_Agents", " "} {
		m.Auth.Delegation = v
		if _, err := st.ApplyManifest(ctx, store.Scope{Operator: true}, m, true); err == nil ||
			!strings.Contains(err.Error(), "auth.delegation must be organisation_agents, or left out") {
			t.Errorf("%q: %v", v, err)
		}
	}
	m.Auth.Delegation = ""
	if _, err := st.ApplyManifest(ctx, store.Scope{Operator: true}, m, false); err != nil {
		t.Fatal(err)
	}
	m.Auth.Delegation = store.DelegationOrganisationAgents
	if raw, _ := json.Marshal(m.Public()); strings.Contains(string(raw), "delegation") {
		t.Errorf("public manifest: %s", raw)
	}
	res, err := st.ApplyManifest(ctx, store.Scope{Operator: true}, m, true)
	if err != nil || len(res.Changes) != 1 || res.Changes[0].Path != "auth.delegation" ||
		res.Changes[0].Effect != store.EffectClaims {
		t.Errorf("preview: %+v %v", res.Changes, err)
	}
}
