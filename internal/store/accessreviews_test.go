// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// reviewWorld is an organisation whose members u1 to u<n> each hold devflow's viewer role by hand.
type reviewWorld struct {
	st     *store.Store
	log    *statements
	su     *pgx.Conn
	owner  uuid.UUID
	second uuid.UUID // another owner
	admin  uuid.UUID
	t      store.Tenant
	sc     store.Scope
}

func newReviewWorld(t *testing.T, grants int) reviewWorld {
	t.Helper()
	urls := testdb.NewURLs(t, true)
	st, _, log := logged(t, urls.Runtime)
	w := reviewWorld{st: st, log: log, su: connect(t, urls.Super)}
	if _, _, err := st.ApplyApp(ctx, operator, devflow); err != nil {
		t.Fatal(err)
	}
	w.owner = user(t, st, "owner@acme.test")
	w.t = tenant(t, st, w.owner, "acme")
	w.sc = store.Scope{UserID: w.owner}
	if _, err := st.EnableApp(ctx, w.sc, w.t.ID, "devflow"); err != nil {
		t.Fatal(err)
	}
	w.second, w.admin = user(t, st, "second@acme.test"), user(t, st, "admin@acme.test")
	for u, role := range map[uuid.UUID]string{w.second: "owner", w.admin: "admin"} {
		if _, err := st.AddMember(ctx, w.sc, w.t.ID, u, role); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO app_user (id, email, email_verified, status, version)
			SELECT md5('u' || n)::uuid, CASE WHEN n % 100 > 0 THEN 'u' || n || '@acme.test' END, true, 'active', 1
			FROM generate_series(1, $2) n WHERE $1::uuid IS NOT NULL`,
		`INSERT INTO membership (tenant_id, user_id, tenant_role, status, version)
			SELECT $1, md5('u' || n)::uuid, 'member', 'active', 1 FROM generate_series(1, $2) n`,
		`INSERT INTO role_grant (id, tenant_id, app_id, subject_type, subject_id, role, status, version)
			SELECT md5('g' || n)::uuid, $1, (SELECT id FROM app WHERE slug = 'devflow'), 'user', md5('u' || n)::uuid,
			'viewer', 'active', 1 FROM generate_series(1, $2) n`,
	} {
		if _, err := w.su.Exec(ctx, q, w.t.ID, grants); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func (w reviewWorld) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := w.su.Exec(ctx, q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func (w reviewWorld) count(t *testing.T, q string, args ...any) (n int) {
	t.Helper()
	if err := w.su.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (w reviewWorld) start(t *testing.T, onPending string) store.AccessReview {
	t.Helper()
	r, err := w.st.StartAccessReview(ctx, w.sc, w.t.ID, store.NewAccessReview{Name: "Q4",
		DueAt: time.Now().Add(48 * time.Hour), OnPending: onPending})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// item is the id of the review's item about a person's tenant role, or about their grant.
func (w reviewWorld) item(t *testing.T, review, user uuid.UUID, kind string) (id uuid.UUID) {
	t.Helper()
	if err := w.su.QueryRow(ctx, `SELECT id FROM access_review_item WHERE review_id = $1 AND user_id = $2 AND kind = $3`,
		review, user, kind).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (w reviewWorld) roleOf(t *testing.T, u uuid.UUID) (role string) {
	t.Helper()
	if err := w.su.QueryRow(ctx, `SELECT tenant_role FROM membership WHERE tenant_id = $1 AND user_id = $2`, w.t.ID, u).
		Scan(&role); err != nil {
		t.Fatal(err)
	}
	return role
}

func (w reviewWorld) get(t *testing.T, id uuid.UUID) store.AccessReview {
	t.Helper()
	r, err := w.st.GetAccessReview(ctx, w.sc, w.t.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (w reviewWorld) audited(t *testing.T, action string) int {
	t.Helper()
	return w.count(t, `SELECT count(*) FROM audit_event WHERE tenant_id = $1 AND action = $2`, w.t.ID, action)
}

// TestAccessReviewInterrupted: a large review is applied in several transactions. When one of them fails, and access
// changes before the next, the completion goes on with the items nobody has applied: it revokes what was decided and
// nothing else, each thing once.
func TestAccessReviewInterrupted(t *testing.T) {
	const grants = 2000
	w := newReviewWorld(t, grants)
	r := w.start(t, "keep") // what nobody decides stays
	if r.ItemCount != grants+3 || r.Pending != grants+3 {
		t.Fatalf("started: %+v", r)
	}
	// every third grant and the admin's role are marked revoke, every seventh (of the others) keep; the rest pending
	w.exec(t, `UPDATE access_review_item SET decision = 'revoke', decided_by = $2, decided_at = now()
		WHERE review_id = $1 AND grant_id IN (SELECT md5('g' || n)::uuid FROM generate_series(3, 2000, 3) n)`, r.ID, w.owner)
	w.exec(t, `UPDATE access_review_item SET decision = 'keep', decided_by = $2, decided_at = now()
		WHERE review_id = $1 AND decision = 'pending' AND grant_id IN (SELECT md5('g' || n)::uuid FROM generate_series(7, 2000, 7) n)`,
		r.ID, w.owner)
	// one owner takes the role from the other; it must not matter that the review lowers admins too
	for u, by := range map[uuid.UUID]uuid.UUID{w.admin: w.owner, w.second: w.owner} {
		if _, err := w.st.DecideAccessReviewItem(ctx, w.sc, w.t.ID, r.ID, w.item(t, r.ID, u, "tenant_role"), by, "revoke", ""); err != nil {
			t.Fatal(err)
		}
	}
	const marked = grants / 3
	revoked := func() int {
		return w.count(t, `SELECT count(*) FROM role_grant WHERE tenant_id = $1 AND status = 'revoked'`, w.t.ID)
	}

	done, err := w.st.CompleteAccessReview(ctx, w.sc, w.t.ID, r.ID, &w.owner)
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != "completing" || done.CompletedBy == nil || *done.CompletedBy != w.owner || done.CompletedAt != nil ||
		done.Kept+done.Revoked != store.ReviewBatch+3 || !done.ItemsTruncated || done.Items == nil || len(done.Items) != 0 {
		t.Fatalf("after the first transaction: %+v", done)
	}
	if w.roleOf(t, w.admin) != "member" || w.roleOf(t, w.second) != "member" || w.roleOf(t, w.owner) != "owner" {
		t.Fatal("tenant roles are applied when the completion starts")
	}
	first := revoked()
	if first == 0 || first >= marked {
		t.Fatalf("%d grants revoked at first", first)
	}

	// no decision, completion or cancellation gets in between
	var inv *store.InvalidError
	some := w.item(t, r.ID, w.person(t, "u1"), "grant")
	if _, err := w.st.DecideAccessReviewItem(ctx, w.sc, w.t.ID, r.ID, some, w.owner, "revoke", ""); !errors.As(err, &inv) {
		t.Errorf("decided while completing: %v", err)
	}
	if _, err := w.st.CompleteAccessReview(ctx, w.sc, w.t.ID, r.ID, &w.owner); !errors.As(err, &inv) {
		t.Errorf("completed while completing: %v", err)
	}
	if err := w.st.CancelAccessReview(ctx, w.sc, w.t.ID, r.ID); err == nil {
		t.Error("cancelled while completing")
	}

	// the database fails at one of the revocations of the last batch
	w.exec(t, `CREATE FUNCTION fail_once() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected'; END $$`)
	var last uuid.UUID
	if err := w.su.QueryRow(ctx, `SELECT grant_id FROM access_review_item WHERE review_id = $1 AND decision = 'revoke'
		AND outcome IS NULL ORDER BY id DESC LIMIT 1`, r.ID).Scan(&last); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `CREATE TRIGGER fail_once BEFORE UPDATE ON role_grant FOR EACH ROW WHEN (OLD.id = '`+last.String()+`')
		EXECUTE FUNCTION fail_once()`)
	if n, err := w.st.CompleteDueAccessReviews(ctx); err == nil || !strings.Contains(err.Error(), "injected") || n != 0 {
		t.Fatalf("the injected failure: %d %v", n, err)
	}
	stopped := w.get(t, r.ID)
	if stopped.Status != "completing" || revoked() <= first || revoked() >= marked {
		t.Fatalf("interrupted: %+v, %d revoked", stopped, revoked())
	}
	// what is counted is what was done: the failed transaction left nothing
	if n := w.count(t, `SELECT count(*) FROM access_review_item WHERE review_id = $1 AND outcome = 'revoked' AND kind = 'grant'`,
		r.ID); n != revoked() || stopped.Revoked != n+2 {
		t.Fatalf("%d outcomes, %d grants, %d counted", n, revoked(), stopped.Revoked)
	}

	// Meanwhile people are given access again: the admin their role, one whose grant is gone the role anew, and one
	// whose grant is still to be revoked loses it by hand and gets it anew.
	if _, err := w.st.UpdateMember(ctx, w.sc, w.t.ID, w.admin, store.MemberPatch{TenantRole: ptr("admin")}); err != nil {
		t.Fatal(err)
	}
	person := func(where string) (u uuid.UUID) {
		t.Helper()
		if err := w.su.QueryRow(ctx, `SELECT user_id FROM access_review_item WHERE review_id = $1 AND kind = 'grant'
			AND decision = 'revoke' AND grant_id <> $2 AND `+where+` ORDER BY id DESC LIMIT 1`, r.ID, last).Scan(&u); err != nil {
			t.Fatal(err)
		}
		return u
	}
	gone, waiting := person(`outcome = 'revoked'`), person(`outcome IS NULL`)
	var old uuid.UUID
	if err := w.su.QueryRow(ctx, `SELECT id FROM role_grant WHERE subject_id = $1 AND status = 'active'`, waiting).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if err := w.st.RevokeGrant(ctx, w.sc, w.t.ID, old); err != nil {
		t.Fatal(err)
	}
	for _, u := range []uuid.UUID{gone, waiting} {
		if _, err := w.st.CreateGrant(ctx, w.sc, w.t.ID, store.NewGrant{App: "devflow", UserID: u, Role: "viewer"}); err != nil {
			t.Fatal(err)
		}
	}

	w.exec(t, `DROP TRIGGER fail_once ON role_grant`)
	if n, err := w.st.CompleteDueAccessReviews(ctx); err != nil || n != 1 {
		t.Fatalf("resumed: %d %v", n, err)
	}
	end := w.get(t, r.ID)
	if end.Status != "completed" || end.CompletedAt == nil || end.CompletedBy == nil || *end.CompletedBy != w.owner ||
		end.Revoked != marked-1+2 || end.Kept+end.Revoked != grants+3 {
		t.Fatalf("completed: %+v", end)
	}
	if w.roleOf(t, w.admin) != "admin" || w.roleOf(t, w.owner) != "owner" {
		t.Error("the role given again after the review was taken by it")
	}
	for _, u := range []uuid.UUID{gone, waiting} {
		if n := w.count(t, `SELECT count(*) FROM role_grant WHERE subject_id = $1 AND status = 'active'`, u); n != 1 {
			t.Errorf("the grant made after the review: %d active", n)
		}
	}
	// exactly the grants marked revoke are gone, each with one event
	if n := w.count(t, `SELECT count(*) FROM role_grant g JOIN access_review_item i ON i.grant_id = g.id
		WHERE i.review_id = $1 AND (g.status = 'revoked') <> (i.decision = 'revoke')`, r.ID); n != 0 {
		t.Errorf("%d grants are not as decided", n)
	}
	if n := w.count(t, `SELECT count(*) FROM outbox WHERE tenant_id = $1 AND type = 'matura.grant.revoked'`, w.t.ID); n != marked {
		t.Errorf("%d grant.revoked events, want %d", n, marked)
	}
	if n := w.count(t, `SELECT count(*) FROM access_review_item WHERE review_id = $1 AND outcome IS NULL`, r.ID); n != 0 {
		t.Errorf("%d items without an outcome", n)
	}
	if a, b := w.audited(t, "access_review.completing"), w.audited(t, "access_review.completed"); a != 1 || b != 1 {
		t.Errorf("audited %d starts and %d ends", a, b)
	}
	if n, err := w.st.CompleteDueAccessReviews(ctx); err != nil || n != 0 {
		t.Errorf("again: %d %v", n, err)
	}
}

func (w reviewWorld) person(t *testing.T, name string) (id uuid.UUID) {
	t.Helper()
	if err := w.su.QueryRow(ctx, `SELECT md5($1)::uuid`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestAccessReviewTwoWorkers: two replicas that apply the same reviews at the same time do each thing once, and a
// large review does not hold up a small one.
func TestAccessReviewTwoWorkers(t *testing.T) {
	defer func(n int) { store.ReviewBatch = n }(store.ReviewBatch)
	store.ReviewBatch = 20
	const grants = 200
	w := newReviewWorld(t, grants)
	large, small := w.start(t, "revoke"), store.AccessReview{}
	small, err := w.st.StartAccessReview(ctx, w.sc, w.t.ID, store.NewAccessReview{Name: "roles only",
		DueAt: time.Now().Add(48 * time.Hour), Apps: []string{"no-such-app"}, OnPending: "keep"})
	if err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE access_review SET due_at = now() - interval '1 hour' WHERE id = $1`, large.ID)
	w.exec(t, `UPDATE access_review SET due_at = now() - interval '1 minute' WHERE id = $1`, small.ID)
	type result struct {
		n   int
		err error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			n, err := w.st.CompleteDueAccessReviews(ctx)
			results <- result{n, err}
		})
	}
	wg.Wait()
	close(results)
	n := 0
	for r := range results {
		if r.err != nil {
			t.Error(r.err)
		}
		n += r.n
	}
	if n != 2 {
		t.Errorf("%d completed, want 2", n)
	}
	l, s := w.get(t, large.ID), w.get(t, small.ID)
	// the admin is lowered and every grant revoked; the owners stay
	if l.Status != "completed" || l.CompletedBy != nil || l.Revoked != grants+1 || l.Kept != 2 {
		t.Errorf("large: %+v", l)
	}
	if s.Status != "completed" || s.Revoked != 0 || !s.CompletedAt.Before(*l.CompletedAt) {
		t.Errorf("small: %+v, large completed %v", s, l.CompletedAt)
	}
	if n := w.count(t, `SELECT count(*) FROM outbox WHERE tenant_id = $1 AND type = 'matura.grant.revoked'`, w.t.ID); n != grants {
		t.Errorf("%d grant.revoked events, want %d", n, grants)
	}
	if n := w.audited(t, "access_review.completed"); n != 2 {
		t.Errorf("%d completions audited", n)
	}
}

// TestAccessReviewItemPages: deciding reads the one item back; a review with many items is answered without them, and
// they are read in pages, each once, people without an address last.
func TestAccessReviewItemPages(t *testing.T) {
	const grants = 2500
	w := newReviewWorld(t, grants)
	r := w.start(t, "revoke")
	if got := w.get(t, r.ID); !got.ItemsTruncated || got.Items == nil || len(got.Items) != 0 || got.ItemCount != grants+3 {
		t.Fatalf("a large review: %d of %d items, truncated %v", len(got.Items), got.ItemCount, got.ItemsTruncated)
	}

	one := w.item(t, r.ID, w.person(t, "u7"), "grant")
	w.log.mu.Lock()
	w.log.list = nil
	w.log.mu.Unlock()
	it, err := w.st.DecideAccessReviewItem(ctx, w.sc, w.t.ID, r.ID, one, w.owner, "keep", "needed")
	if err != nil || it.ID != one || it.Decision != "keep" || it.Note == nil || *it.Note != "needed" || it.Email == nil ||
		*it.Email != "u7@acme.test" {
		t.Fatalf("decided: %+v %v", it, err)
	}
	if q := w.log.containing(t, "SELECT i.id, i.kind"); !strings.Contains(q.SQL, "i.id = $1") {
		t.Errorf("deciding reads more than the item:\n%s", q.SQL)
	}

	seen := map[uuid.UUID]bool{}
	var emails []string
	noAddress := 0
	page, calls := store.Page{Limit: 700}, 0
	for {
		items, next, err := w.st.ListAccessReviewItems(ctx, w.sc, w.t.ID, r.ID, page)
		if err != nil {
			t.Fatal(err)
		}
		calls++
		for _, it := range items {
			if seen[it.ID] {
				t.Fatalf("%s twice", it.ID)
			}
			seen[it.ID] = true
			if it.Email == nil {
				noAddress++
			} else if noAddress > 0 {
				t.Fatalf("%s after people without an address", *it.Email)
			} else {
				emails = append(emails, *it.Email)
			}
		}
		if next == "" {
			break
		}
		page.Cursor = next
	}
	if len(seen) != grants+3 || calls != 4 || noAddress != grants/100 {
		t.Errorf("%d items in %d pages, %d without an address", len(seen), calls, noAddress)
	}
	if len(slices.Compact(slices.Clone(emails))) != len(emails) {
		t.Error("an address on two items")
	}
	if _, _, err := w.st.ListAccessReviewItems(ctx, w.sc, w.t.ID, uuid.New(), store.Page{}); err != store.ErrNotFound {
		t.Errorf("no such review: %v", err)
	}
	other := tenant(t, w.st, w.owner, "other")
	if _, _, err := w.st.ListAccessReviewItems(ctx, w.sc, other.ID, r.ID, store.Page{}); err != store.ErrNotFound {
		t.Errorf("another organisation's review: %v", err)
	}
	if _, _, err := w.st.ListAccessReviewItems(ctx, w.sc, w.t.ID, r.ID, store.Page{Cursor: "x"}); err != store.ErrBadCursor {
		t.Errorf("a made-up cursor: %v", err)
	}
}
