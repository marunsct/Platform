// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// txCounter counts the transactions a store begins, and keeps the scope each one was last given.
type txCounter struct {
	mu     sync.Mutex
	begun  int
	scopes []string // "<scope> <user>", one for every time a transaction's scope was set
}

func (c *txCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.HasPrefix(strings.ToLower(q.SQL), "begin") {
		c.begun++
	}
	if strings.Contains(q.SQL, "set_config('matura.scope'") && len(q.Args) >= 3 {
		c.scopes = append(c.scopes, q.Args[2].(string)+" "+q.Args[1].(string))
	}
	return ctx
}

func (c *txCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// taken returns what was counted since the last call.
func (c *txCounter) taken() (int, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, scopes := c.begun, c.scopes
	c.begun, c.scopes = 0, nil
	return n, scopes
}

// tokenSetup is an organisation with devflow enabled and its owner, a person recorded as profile describes them.
func tokenSetup(t *testing.T) (*store.Store, *txCounter, *pgxpool.Pool, store.Tenant, store.UserProfile) {
	t.Helper()
	urls := testdb.NewURLs(t, true)
	cfg, err := pgxpool.ParseConfig(urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	counter := &txCounter{}
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	p := store.UserProfile{ID: ids.New(), Email: "a@acme.test", EmailVerified: true, DisplayName: "Ada", Locale: "en"}
	if _, err := st.UpsertUser(ctx, p); err != nil {
		t.Fatal(err)
	}
	acme := tenant(t, st, p.ID, "acme")
	if _, err := st.ApplyManifest(ctx, store.Scope{Operator: true}, devflow, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnableApp(ctx, store.Scope{UserID: p.ID}, acme.ID, "devflow"); err != nil {
		t.Fatal(err)
	}
	return st, counter, pool, acme, p
}

func refusedWith(t *testing.T, err error, code string) {
	t.Helper()
	var r *store.TokenRefusal
	if !errors.As(err, &r) || r.Code != code {
		t.Errorf("%v, want %s", err, code)
	}
}

// TestTokenContextOneTransaction (review B12): a token for a person who needs nothing written takes one transaction,
// whose claims are read in the person's own scope; a new or changed account is still written first, and refusals stay.
func TestTokenContextOneTransaction(t *testing.T) {
	st, counter, _, acme, p := tokenSetup(t)
	req := store.TokenRequest{User: p, ClientID: "devflow"}
	counter.taken()

	var first store.TokenContext
	for i := range 3 { // the first remembers the organisation, the others change nothing
		out, err := st.TokenContextFor(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		n, scopes := counter.taken()
		if n != 1 {
			t.Errorf("issue %d took %d transactions, want 1", i, n)
		}
		// operator scope for what only it sees, then the person's: nothing of the claims is read as an operator
		if want := []string{"operator ", "tenant " + p.ID.String()}; !slices.Equal(scopes, want) {
			t.Errorf("issue %d: scopes %q, want %q", i, scopes, want)
		}
		if i == 0 {
			first = out
		} else if !reflect.DeepEqual(out, first) {
			t.Errorf("issue %d: %+v, first %+v", i, out, first)
		}
	}
	if first.TenantID == nil || *first.TenantID != acme.ID || !slices.Equal(first.Roles, []string{"admin"}) ||
		!slices.Equal(first.Perms, []string{"*"}) || !slices.Equal(first.TenantRoles, []string{"owner"}) {
		t.Fatalf("claims: %+v", first)
	}

	// a refusal takes no more
	_, err := st.TokenContextFor(ctx, store.TokenRequest{User: p, ClientID: "nobody"})
	refusedWith(t, err, "unknown_client")
	if n, _ := counter.taken(); n != 1 {
		t.Errorf("refusal took %d transactions", n)
	}

	// a changed profile is written first, and the token carries the new version
	changed := req
	changed.User.DisplayName = "Ada Lovelace"
	out, err := st.TokenContextFor(ctx, changed)
	if err != nil || out.Versions["u"] <= first.Versions["u"] {
		t.Fatalf("changed profile: %+v %v", out, err)
	}
	if u, err := st.GetUser(ctx, p.ID); err != nil || u.DisplayName == nil || *u.DisplayName != "Ada Lovelace" {
		t.Fatalf("profile not written: %+v %v", u, err)
	}
	counter.taken()
	if again, err := st.TokenContextFor(ctx, changed); err != nil || again.Versions["u"] != out.Versions["u"] {
		t.Fatalf("after the change: %+v %v", again, err)
	}
	if n, _ := counter.taken(); n != 1 {
		t.Errorf("after the change: %d transactions", n)
	}

	// someone new is recorded, and gets a token without a tenant
	nobody := store.UserProfile{ID: ids.New(), Email: "new@acme.test"}
	if out, err := st.TokenContextFor(ctx, store.TokenRequest{User: nobody, ClientID: "devflow"}); err != nil ||
		out.TenantID != nil || out.Versions["u"] == 0 {
		t.Fatalf("new person: %+v %v", out, err)
	}
	if _, err := st.GetUser(ctx, nobody.ID); err != nil {
		t.Fatalf("not recorded: %v", err)
	}

	// a deactivated account is refused, in one transaction
	if _, err := st.SetUserStatus(ctx, store.Scope{Operator: true}, p.ID, "deactivated"); err != nil {
		t.Fatal(err)
	}
	counter.taken()
	_, err = st.TokenContextFor(ctx, changed)
	refusedWith(t, err, "user_inactive")
	if n, _ := counter.taken(); n != 1 {
		t.Errorf("deactivated: %d transactions", n)
	}
}

// TestTokenContextDoesNotLockTheUser: while another transaction holds the person's row, a token that changes nothing
// is issued, and an unchanged profile is accepted.
func TestTokenContextDoesNotLockTheUser(t *testing.T) {
	st, _, pool, _, p := tokenSetup(t)
	req := store.TokenRequest{User: p, ClientID: "devflow"}
	if _, err := st.TokenContextFor(ctx, req); err != nil { // remembers the organisation
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM app_user WHERE id = $1 FOR UPDATE`, p.ID); err != nil {
		t.Fatal(err)
	}
	within, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := st.TokenContextFor(within, req); err != nil {
		t.Errorf("token while the row is locked: %v", err)
	}
	if _, err := st.UpsertUser(within, p); err != nil {
		t.Errorf("unchanged profile while the row is locked: %v", err)
	}
}

// TestUpsertUserComparesAgainUnderTheLock: requests that bring the same change at once write it once.
func TestUpsertUserComparesAgainUnderTheLock(t *testing.T) {
	st, pool := setup(t)
	p := store.UserProfile{ID: ids.New(), Email: "a@acme.test", EmailVerified: true}
	if _, err := st.UpsertUser(ctx, p); err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		p.DisplayName = "name " + strings.Repeat("x", i+1)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 4 {
			wg.Add(1)
			go func(p store.UserProfile) {
				defer wg.Done()
				<-start
				if u, err := st.UpsertUser(ctx, p); err != nil || u.DisplayName == nil || *u.DisplayName != p.DisplayName {
					t.Errorf("%+v %v", u, err)
				}
			}(p)
		}
		close(start)
		wg.Wait()
		var events int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE subject = $1 AND type = 'matura.user.updated'`,
			"users/"+p.ID.String()).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if events != i+1 {
			t.Fatalf("%d user.updated events after %d changes", events, i+1)
		}
	}
}

// TestTokenContextAcceptsInvitationsOfAKnownAccount: an account Matura already knows, with nothing to change in its
// profile, still joins the organisation a temporary-password invitation was made for at its next token.
func TestTokenContextAcceptsInvitationsOfAKnownAccount(t *testing.T) {
	st, counter, _, acme, owner := tokenSetup(t)
	p := store.UserProfile{ID: ids.New(), Email: "b@acme.test", EmailVerified: true}
	if _, err := st.UpsertUser(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInvitation(ctx, store.Scope{UserID: owner.ID}, acme.ID, store.NewInvitation{Email: p.Email,
		TenantRole: "member", Delivery: "temp_password", AccountID: p.ID},
		func(store.Invitation) store.Email { return store.Email{To: p.Email, Subject: "s", Body: "t"} }); err != nil {
		t.Fatal(err)
	}
	out, err := st.TokenContextFor(ctx, store.TokenRequest{User: p, ClientID: "devflow"})
	if err != nil || out.TenantID == nil || *out.TenantID != acme.ID {
		t.Fatalf("invited: %+v %v", out, err)
	}
	counter.taken()
	if _, err := st.TokenContextFor(ctx, store.TokenRequest{User: p, ClientID: "devflow"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := counter.taken(); n != 1 {
		t.Errorf("once joined: %d transactions", n)
	}
}
