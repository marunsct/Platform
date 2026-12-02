// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/privacy"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// flakyDirectory fails its first calls, and remembers what it was asked and whether the caller's context still stood.
type flakyDirectory struct {
	mu       sync.Mutex
	failures int
	calls    []uuid.UUID
	// wait, when set, blocks a call until it is closed
	wait      chan struct{}
	started   chan struct{}
	cancelled bool
}

func (d *flakyDirectory) DeleteUser(ctx context.Context, id uuid.UUID) error {
	d.mu.Lock()
	wait, started := d.wait, d.started
	d.wait, d.started = nil, nil
	d.mu.Unlock()
	if wait != nil {
		close(started)
		<-wait
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, id)
	d.cancelled = d.cancelled || ctx.Err() != nil
	if d.failures > 0 {
		d.failures--
		return errors.New("keycloak unreachable")
	}
	return nil
}

func (d *flakyDirectory) asked() []uuid.UUID {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

type queuedDeletion struct {
	attempts  int
	waiting   time.Duration // until the next attempt
	lastError string
}

func queuedDeletions(t *testing.T, pool *pgxpool.Pool) map[uuid.UUID]queuedDeletion {
	t.Helper()
	out := map[uuid.UUID]queuedDeletion{}
	if err := asTenant(t, pool, "", func(tx pgx.Tx) error {
		rows, err := tx.Query(context.Background(), `SELECT user_id, attempts,
			extract(epoch FROM next_attempt_at - now())::float8, coalesce(last_error, '') FROM directory_deletion`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			var q queuedDeletion
			var seconds float64
			if err := rows.Scan(&id, &q.attempts, &seconds, &q.lastError); err != nil {
				return err
			}
			q.waiting = time.Duration(seconds * float64(time.Second))
			out[id] = q
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// comeDue lets the wait before the next attempt pass.
func comeDue(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if err := asTenant(t, pool, "", func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE directory_deletion SET next_attempt_at = now()`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func erasureSetup(t *testing.T, dir api.UserDirectory) (*httptest.Server, *store.Store, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.New(t)
	st := store.New(pool)
	keys, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	server := api.New(st, api.DevAuthenticator{}, keys, slog.New(slog.NewTextHandler(io.Discard, nil)))
	server.SetUserDirectory(dir)
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	return srv, st, pool
}

// TestErasureIsRetried: an account the identity provider fails to delete stays queued, and the privacy worker tries
// again, backing off, until it is gone (A7).
func TestErasureIsRetried(t *testing.T) {
	dir := &flakyDirectory{failures: 2}
	srv, st, pool := erasureSetup(t, dir)
	ctx := context.Background()
	bob := client{t: t, srv: srv, user: ids.New()}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	bob.must(http.StatusNoContent, "DELETE", "/v1/me", nil)

	q := queuedDeletions(t, pool)[bob.user]
	if q.attempts != 1 || q.waiting < 20*time.Second || q.waiting > 40*time.Second || q.lastError != "keycloak unreachable" {
		t.Fatalf("after the request: %+v", queuedDeletions(t, pool))
	}
	worker := &privacy.Worker{Store: st, Directory: dir}
	round := func() {
		t.Helper()
		if err := worker.DirectoryDeletions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	round() // not due yet
	if n := len(dir.asked()); n != 1 {
		t.Fatalf("called %d times before the wait passed", n)
	}
	comeDue(t, pool)
	round()
	if q = queuedDeletions(t, pool)[bob.user]; q.attempts != 2 || q.waiting < 50*time.Second || q.waiting > 70*time.Second {
		t.Fatalf("after the second failure: %+v", q)
	}
	comeDue(t, pool)
	round()
	if !slices.Equal(dir.asked(), []uuid.UUID{bob.user, bob.user, bob.user}) || len(queuedDeletions(t, pool)) != 0 {
		t.Fatalf("calls %v, queued %v", dir.asked(), queuedDeletions(t, pool))
	}

	// the wait grows to an hour and no further
	id := ids.New()
	if _, err := st.QueueDirectoryDeletion(ctx, id); err != nil {
		t.Fatal(err)
	}
	for range 40 {
		if err := st.DirectoryDeletionFailed(ctx, id, "no"); err != nil {
			t.Fatal(err)
		}
	}
	if q = queuedDeletions(t, pool)[id]; q.attempts != 40 || q.waiting > time.Hour || q.waiting < 59*time.Minute {
		t.Fatalf("after 40 failures: %+v", q)
	}
}

// TestErasureOutlivesTheRequest: a caller that goes away after the erasure cancels neither the deletion of the account
// nor the record of it (A7).
func TestErasureOutlivesTheRequest(t *testing.T) {
	wait, started := make(chan struct{}), make(chan struct{})
	dir := &flakyDirectory{failures: 1, wait: wait, started: started}
	srv, _, pool := erasureSetup(t, dir)
	bob := client{t: t, srv: srv, user: ids.New()}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "DELETE", srv.URL+"/v1/me", nil)
	req.Header.Set("X-Matura-Dev-User", bob.user.String())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
		}
	}()
	<-started
	// the erasure has committed, with its row, while the directory is being asked
	if _, ok := queuedDeletions(t, pool)[bob.user]; !ok {
		t.Fatal("no queued deletion with the erasure")
	}
	cancel()
	<-done
	time.Sleep(200 * time.Millisecond) // for the server to notice that the caller left
	close(wait)
	deadline := time.Now().Add(10 * time.Second)
	for queuedDeletions(t, pool)[bob.user].attempts != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("queued: %v", queuedDeletions(t, pool))
		}
		time.Sleep(20 * time.Millisecond)
	}
	dir.mu.Lock()
	defer dir.mu.Unlock()
	if dir.cancelled {
		t.Fatal("the directory was called with the request's cancelled context")
	}
}

// TestDirectoryQueueSparesLivingAccounts: only accounts of erased people, and accounts Matura does not know, are
// deleted; without a directory the queue waits; a directory that keeps failing ends the round.
func TestDirectoryQueueSparesLivingAccounts(t *testing.T) {
	dir := &flakyDirectory{}
	srv, st, pool := erasureSetup(t, dir)
	ctx := context.Background()
	ann := client{t: t, srv: srv, user: ids.New()}
	later := ids.New()
	ann.must(http.StatusOK, "GET", "/v1/me", nil)
	if queued, err := st.QueueDirectoryDeletion(ctx, ann.user); err != nil || queued {
		t.Fatalf("a living user's account was queued: %v %v", queued, err)
	}
	// queued while unknown, then someone signs in with it
	if _, err := st.QueueDirectoryDeletion(ctx, later); err != nil {
		t.Fatal(err)
	}
	client{t: t, srv: srv, user: later}.must(http.StatusOK, "GET", "/v1/me", nil)
	if err := (&privacy.Worker{Store: st, Directory: dir}).DirectoryDeletions(ctx); err != nil {
		t.Fatal(err)
	}
	if len(dir.asked()) != 0 || len(queuedDeletions(t, pool)) != 0 {
		t.Fatalf("asked %v, queued %v", dir.asked(), queuedDeletions(t, pool))
	}

	for range 5 {
		if _, err := st.QueueDirectoryDeletion(ctx, ids.New()); err != nil {
			t.Fatal(err)
		}
	}
	if err := (&privacy.Worker{Store: st}).DirectoryDeletions(ctx); err != nil || len(queuedDeletions(t, pool)) != 5 {
		t.Fatalf("without a directory: %v %v", err, queuedDeletions(t, pool))
	}
	dir.failures = 100
	if err := (&privacy.Worker{Store: st, Directory: dir}).DirectoryDeletions(ctx); err != nil || len(dir.asked()) != 3 {
		t.Fatalf("a directory that does not answer: %v, asked %d times", err, len(dir.asked()))
	}

	// the running worker takes up what is due
	dir.mu.Lock()
	dir.failures = 0
	dir.mu.Unlock()
	comeDue(t, pool)
	run, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		(&privacy.Worker{Store: st, Directory: dir, Interval: 20 * time.Millisecond}).Run(run)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for len(queuedDeletions(t, pool)) != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	<-stopped
	if left := queuedDeletions(t, pool); len(left) != 0 {
		t.Fatalf("the running worker left %v", left)
	}
}

// keycloakWorker is a privacy worker that deletes accounts in the fake Keycloak.
func keycloakWorker(t *testing.T, e scimEnv) *privacy.Worker {
	t.Helper()
	kc, err := keycloak.New(keycloak.Config{BaseURL: e.fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	return &privacy.Worker{Store: store.New(e.pool), Directory: kc}
}

func (e scimEnv) deletionsFail(fail bool) {
	e.fake.Lock()
	defer e.fake.Unlock()
	e.fake.DeletesFail = fail
}

// TestSCIMErasureIsRetried: the account of a person SCIM erases, or discards, is deleted even when Keycloak fails at
// the time (A7).
func TestSCIMErasureIsRetried(t *testing.T) {
	e := setupSCIM(t)
	ctx := context.Background()
	worker := keycloakWorker(t, e)
	id := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("ann@acme.test"))["id"].(string)
	uid := uuidOf(t, id)
	e.deletionsFail(true)
	e.scim.must(http.StatusNoContent, "DELETE", "/Users/"+id, nil)
	if q := queuedDeletions(t, e.pool)[uid]; q.attempts != 1 || e.fake.Account(id) == nil {
		t.Fatalf("after DELETE: %+v", queuedDeletions(t, e.pool))
	}
	// the erased person's account is still there: it is not linked again
	e.scim.must(http.StatusServiceUnavailable, "POST", "/Users", scimNewUser("ann@acme.test"))
	if got := memberStatus(t, e.owner, e.tid, id); got == "active" {
		t.Fatal("an erased person became a member again")
	}
	e.deletionsFail(false)
	if err := worker.DirectoryDeletions(ctx); err != nil {
		t.Fatal(err)
	}
	if len(queuedDeletions(t, e.pool)) != 0 || e.fake.Account(id) != nil {
		t.Fatalf("after the worker: %v %v", queuedDeletions(t, e.pool), e.fake.Account(id))
	}
	if again := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("ann@acme.test")); again["id"] == id {
		t.Fatal("the erased account came back")
	}

	// an account made for a provisioning that is refused
	op := client{t: t, srv: e.srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/plans/full", map[string]any{"name": "Full",
		"limits": map[string]any{"max_members": 1}})
	op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+e.tid+"/plan", map[string]any{"plan": "full"})
	e.deletionsFail(true)
	e.scim.must(http.StatusForbidden, "POST", "/Users", scimNewUser("bea@acme.test"))
	if len(queuedDeletions(t, e.pool)) != 1 || !e.fakeHasEmail("bea@acme.test") {
		t.Fatalf("a discarded account: %v", queuedDeletions(t, e.pool))
	}
	// a retry that is refused too leaves it queued
	e.scim.must(http.StatusForbidden, "POST", "/Users", scimNewUser("bea@acme.test"))
	if len(queuedDeletions(t, e.pool)) != 1 {
		t.Fatalf("a discarded account after another refusal: %v", queuedDeletions(t, e.pool))
	}
	// the directory tries again: the account is linked, and no longer to be deleted
	op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+e.tid+"/plan", map[string]any{"plan": nil})
	e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("bea@acme.test"))
	e.deletionsFail(false)
	comeDue(t, e.pool)
	if err := worker.DirectoryDeletions(ctx); err != nil {
		t.Fatal(err)
	}
	if len(queuedDeletions(t, e.pool)) != 0 || !e.fakeHasEmail("bea@acme.test") {
		t.Fatalf("the linked account: %v", queuedDeletions(t, e.pool))
	}
	var made bool
	if err := asTenant(t, e.pool, e.tid, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT created_account FROM scim_user WHERE tenant_id = $1 AND email = 'bea@acme.test'`,
			e.tid).Scan(&made)
	}); err != nil || !made {
		t.Fatalf("the account SCIM made is not remembered as such: %v %v", made, err)
	}
}

// TestRefusedTemporaryPasswordAccountIsRemoved: the account made for a temporary-password invitation that is refused
// is removed, by the privacy worker when Keycloak fails at the time (A7).
func TestRefusedTemporaryPasswordAccountIsRemoved(t *testing.T) {
	e := setupSCIM(t)
	e.deletionsFail(true)
	e.owner.must(http.StatusUnprocessableEntity, "POST", "/v1/tenants/"+e.tid+"/invitations", map[string]any{
		"email": "temp@acme.test", "delivery": "temp_password",
		"app_roles": []map[string]any{{"app": "nosuchapp", "role": "admin"}}})
	if len(queuedDeletions(t, e.pool)) != 1 || !e.fakeHasEmail("temp@acme.test") {
		t.Fatalf("queued: %v", queuedDeletions(t, e.pool))
	}
	e.deletionsFail(false)
	comeDue(t, e.pool)
	if err := keycloakWorker(t, e).DirectoryDeletions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(queuedDeletions(t, e.pool)) != 0 || e.fakeHasEmail("temp@acme.test") {
		t.Fatalf("the account is left: %v", queuedDeletions(t, e.pool))
	}
}
