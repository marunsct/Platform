// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// Two transactions that write the same two audit chains, or the same tenant and invitation, take them in one order:
// the tenant's rows, the tenant's chain, and the installation's chain last. Each test stops one transaction between
// its two locks until the other is waiting for a lock, so that they always overlap.

// pauseBefore runs do once, just before the nth query that contains match is sent.
type pauseBefore struct {
	match string
	nth   int32
	do    func()
	seen  atomic.Int32
}

func (p *pauseBefore) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, p.match) && p.seen.Add(1) == p.nth {
		p.do()
	}
	return ctx
}

func (*pauseBefore) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

const chainHead = "INSERT INTO audit_chain"

// lockWorld is a database with an organisation whose apps devflow and notes are on, and an agent in it.
type lockWorld struct {
	urls  testdb.URLs
	st    *store.Store
	su    *pgxpool.Pool
	owner uuid.UUID
	t     store.Tenant
	sc    store.Scope
	agent uuid.UUID
}

func newLockWorld(t *testing.T) lockWorld {
	t.Helper()
	w := lockWorld{urls: testdb.NewURLs(t, true)}
	open := func(url string) *pgxpool.Pool {
		p, err := store.Open(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	w.st, w.su = store.New(open(w.urls.Runtime)), open(w.urls.Super)
	w.owner = user(t, w.st, "owner@acme.test")
	w.t = tenant(t, w.st, w.owner, "acme")
	w.sc = store.Scope{UserID: w.owner}
	w.agent = ids.New()
	if err := w.createAgent(w.st, w.agent, "standing"); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w lockWorld) createAgent(st *store.Store, id uuid.UUID, name string) error {
	_, err := st.CreateAgent(ctx, w.sc, w.t.ID, store.NewAgent{Kind: "agent", Name: name, OwnerID: w.owner,
		Consent: "implicit"}, "agent-"+name, "uuid-"+name, id)
	return err
}

// renameAgent writes the tenant's chain and then the installation's, and takes no lock on the tenant.
func (w lockWorld) renameAgent(st *store.Store) error {
	name := "renamed"
	_, err := st.UpdateAgent(ctx, w.sc, w.t.ID, w.agent, store.AgentPatch{Name: &name}, 0)
	return err
}

// overlap runs first, stops it just before its nth query containing match, runs second until it waits for a lock, and
// then lets first go on. It returns what each answered.
func (w lockWorld) overlap(t *testing.T, match string, nth int32, first, second func(*store.Store) error) (error, error) {
	t.Helper()
	done := make(chan error, 1)
	met := false
	cfg, err := pgxpool.ParseConfig(w.urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = &pauseBefore{match: match, nth: nth, do: func() {
		go func() { done <- second(w.st) }()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !met; time.Sleep(5 * time.Millisecond) {
			if err := w.su.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&met); err != nil {
				t.Error(err)
				return
			}
		}
	}}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	err1 := first(store.New(pool))
	if !met {
		t.Fatalf("the two never overlapped (first: %v)", err1)
	}
	return err1, <-done
}

func TestAuditChainsAreLockedInOneOrder(t *testing.T) {
	op := store.Scope{Operator: true}
	str := func(s string) *string { return &s }
	apply := func(t *testing.T, st *store.Store, m store.Manifest) {
		t.Helper()
		if _, _, err := st.ApplyApp(ctx, op, m); err != nil {
			t.Fatal(err)
		}
	}
	for name, prepare := range map[string]func(*testing.T, lockWorld) func(*store.Store) error{
		"an agent is created": func(_ *testing.T, w lockWorld) func(*store.Store) error {
			return func(st *store.Store) error { return w.createAgent(st, ids.New(), "second") }
		},
		"a directory provisions a new person": func(_ *testing.T, w lockWorld) func(*store.Store) error {
			id := ids.New()
			in := store.SCIMUser{TenantID: w.t.ID, UserID: id, UserName: "ann", Active: true, Email: "ann@acme.test",
				Account: &store.UserProfile{ID: id, Email: "ann@acme.test", EmailVerified: true}}
			return func(st *store.Store) error { _, err := st.ProvisionSCIMUser(ctx, in); return err }
		},
		"a directory renames and deactivates a person": func(t *testing.T, w lockWorld) func(*store.Store) error {
			in := store.SCIMUser{TenantID: w.t.ID, UserID: user(t, w.st, "bob@acme.test"), UserName: "bob", Active: true,
				Email: "bob@acme.test"}
			if _, err := w.st.ProvisionSCIMUser(ctx, in); err != nil {
				t.Fatal(err)
			}
			in.Active, in.DisplayName = false, str("Bob B.")
			return func(st *store.Store) error { _, _, err := st.ReplaceSCIMUser(ctx, in, 0, true); return err }
		},
		"a manifest changes one role and takes others out of collections": func(t *testing.T, w lockWorld) func(*store.Store) error {
			m := notesApp
			m.Roles = append([]store.RoleDef{{Name: "old-a", Permissions: []string{"note.read"}},
				{Name: "old-b", Permissions: []string{"note.read"}}}, notesApp.Roles...)
			apply(t, w.st, m)
			if _, err := w.st.EnableApp(ctx, w.sc, w.t.ID, "notes"); err != nil {
				t.Fatal(err)
			}
			if _, err := w.st.CreateRoleCollection(ctx, w.sc, w.t.ID, store.NewRoleCollection{Name: "Old",
				Items: []store.RoleCollectionItem{{App: "notes", Role: "old-a"}, {App: "notes", Role: "old-b"}}}); err != nil {
				t.Fatal(err)
			}
			next := notesApp
			next.Roles = []store.RoleDef{notesApp.Roles[0], {Name: "reader", Description: "Reads", Permissions: []string{"note.read"}}}
			return func(st *store.Store) error { _, _, err := st.ApplyApp(ctx, op, next); return err }
		},
		"a data map changes while an organisation is being deleted": func(t *testing.T, w lockWorld) func(*store.Store) error {
			const storage = `,"tenancy":{"modes":["shared"],"managers":["app"]}`
			m, err := dataManifest(t, storage, notesData)
			if err != nil {
				t.Fatal(err)
			}
			apply(t, w.st, m)
			if _, err := w.st.EnableApp(ctx, w.sc, w.t.ID, "notes"); err != nil {
				t.Fatal(err)
			}
			if _, err := w.st.ChangeTenantStatus(ctx, op, w.t.ID, store.TenantAction{Do: "delete", Grace: time.Hour}); err != nil {
				t.Fatal(err)
			}
			next, err := dataManifest(t, storage, strings.Replace(notesData, `"org_id"`, `"organisation_id"`, 1))
			if err != nil {
				t.Fatal(err)
			}
			return func(st *store.Store) error { _, _, err := st.ApplyApp(ctx, op, next); return err }
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newLockWorld(t)
			first := prepare(t, w)
			if err1, err2 := w.overlap(t, chainHead, 2, first, w.renameAgent); err1 != nil || err2 != nil {
				t.Fatalf("this: %v; the agent's rename meanwhile: %v", err1, err2)
			}
		})
	}
}

// TestNewPeopleReachAppsBeforeTheirMemberships: apps get a person's record before what refers to it, whatever order
// the audit log is written in.
func TestNewPeopleReachAppsBeforeTheirMemberships(t *testing.T) {
	w := newLockWorld(t)
	id := ids.New()
	if _, err := w.st.ProvisionSCIMUser(ctx, store.SCIMUser{TenantID: w.t.ID, UserID: id, UserName: "ann", Active: true,
		Email: "ann@acme.test", Account: &store.UserProfile{ID: id, Email: "ann@acme.test", EmailVerified: true}}); err != nil {
		t.Fatal(err)
	}
	for _, who := range []uuid.UUID{w.agent, id} {
		var created, joined int64
		if err := w.su.QueryRow(ctx, `SELECT (SELECT id FROM outbox WHERE type = 'matura.user.created' AND subject = $1),
			(SELECT id FROM outbox WHERE type = 'matura.membership.added' AND subject LIKE '%' || $2)`,
			"users/"+who.String(), who.String()).Scan(&created, &joined); err != nil {
			t.Fatal(err)
		}
		if created >= joined {
			t.Errorf("%s: user.created is event %d, membership.added %d", who, created, joined)
		}
		var audited int
		if err := w.su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE tenant_id IS NULL AND action = 'user.created'
			AND target = $1`, "users/"+who.String()).Scan(&audited); err != nil {
			t.Fatal(err)
		}
		if audited != 1 {
			t.Errorf("%s: user.created audited %d times", who, audited)
		}
	}
}

// TestOwnerInvitationSentAgainWhileAccepted: an operator sends the first owner's invitation again at the moment the
// person accepts it. The acceptance stands, and the operator is told that the organisation has its owner.
func TestOwnerInvitationSentAgainWhileAccepted(t *testing.T) {
	op := store.Scope{Operator: true}
	mail := func(store.Tenant, store.Invitation) store.Email { return store.Email{} }
	invite := func(t *testing.T, w lockWorld) (store.Tenant, uuid.UUID, store.NewInvitation) {
		t.Helper()
		in := store.NewInvitation{Email: "ceo@initech.test", Token: "first-token"}
		tn, err := w.st.CreateTenantAwaitingOwner(ctx, op, store.NewTenant{Slug: "initech", Name: "Initech"}, in, mail)
		if err != nil {
			t.Fatal(err)
		}
		return tn, user(t, w.st, "ceo@initech.test"), store.NewInvitation{Token: "second-token"}
	}
	t.Run("the acceptance is first", func(t *testing.T) {
		w := newLockWorld(t)
		tn, ceo, again := invite(t, w)
		accepted, sent := w.overlap(t, "AND token_hash = $2 FOR UPDATE", 1,
			func(st *store.Store) error {
				_, _, err := st.AcceptInvitation(ctx, ceo, "ceo@initech.test", true, "first-token")
				return err
			},
			func(st *store.Store) error { _, err := st.SendOwnerInvitation(ctx, op, tn.ID, again, mail); return err })
		if accepted != nil || !errors.Is(sent, store.ErrConflict) {
			t.Fatalf("accepted: %v; sent again: %v, want a conflict", accepted, sent)
		}
	})
	t.Run("the operator is first", func(t *testing.T) {
		w := newLockWorld(t)
		tn, ceo, again := invite(t, w)
		sent, accepted := w.overlap(t, "SET state = 'revoked' WHERE tenant_id = $1 AND tenant_role = 'owner'", 1,
			func(st *store.Store) error { _, err := st.SendOwnerInvitation(ctx, op, tn.ID, again, mail); return err },
			func(st *store.Store) error {
				_, _, err := st.AcceptInvitation(ctx, ceo, "ceo@initech.test", true, "first-token")
				return err
			})
		if sent != nil || !errors.Is(accepted, store.ErrInvitationGone) {
			t.Fatalf("sent again: %v; accepted: %v, want the old link gone", sent, accepted)
		}
	})
}

// TestAccountDeletedWhileItsInvitationIsRevoked: both take the invitation before the organisation's chain.
func TestAccountDeletedWhileItsInvitationIsRevoked(t *testing.T) {
	w := newLockWorld(t)
	inv, err := w.st.CreateInvitation(ctx, w.sc, w.t.ID, store.NewInvitation{Email: "leaver@acme.test", TenantRole: "member",
		InvitedBy: w.owner, Token: "a-token"}, func(store.Invitation) store.Email { return store.Email{} })
	if err != nil {
		t.Fatal(err)
	}
	leaver := user(t, w.st, "leaver@acme.test")
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, leaver, "member"); err != nil {
		t.Fatal(err)
	}
	revoked, deleted := w.overlap(t, chainHead, 1,
		func(st *store.Store) error { return st.RevokeInvitation(ctx, w.sc, w.t.ID, inv.ID) },
		func(st *store.Store) error { return st.DeleteUser(ctx, store.Scope{Operator: true}, leaver) })
	if revoked != nil || deleted != nil {
		t.Fatalf("revoked: %v; deleted: %v", revoked, deleted)
	}
}
