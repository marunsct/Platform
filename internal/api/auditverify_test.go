// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/privacy"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// queryCounter counts the queries that hold a piece of text.
type queryCounter struct {
	text string
	urls testdb.URLs
	n    atomic.Int64
}

func (q *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, q.text) {
		q.n.Add(1)
	}
	return ctx
}

func (q *queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// counted serves the API over a pool that counts the queries holding text.
func counted(t *testing.T, text string, opts ...func(*api.Server)) (*httptest.Server, *store.Store, *queryCounter) {
	t.Helper()
	urls := testdb.NewURLs(t, true)
	cfg, err := pgxpool.ParseConfig(urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	counter := &queryCounter{text: text}
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	counter.urls = urls
	local, err := secrets.NewLocal("BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc=")
	if err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	server := api.New(st, api.DevAuthenticator{}, secrets.NewRing(local), nil)
	for _, o := range opts {
		o(server)
	}
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	return srv, st, counter
}

// TestReadinessWalksNoAuditChain: the readiness report and the trust page answer from the stored verification, and
// report a chain that has none as not verified.
func TestReadinessWalksNoAuditChain(t *testing.T) {
	// the query that pages through a chain (evidence records are looked up in audit_event by their action)
	srv, st, reads := counted(t, "AND seq > $2", func(s *api.Server) { s.SetReadiness(prodInstall) })
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	owner := client{t: t, srv: srv, user: ids.New()}
	owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})
	reads.n.Store(0)

	got := statuses(t, op.must(http.StatusOK, "GET", "/admin/v1/readiness", nil))
	if got["install-audit-chain"] != "fail" || got["tenant-audit-chain"] != "not-applicable" {
		t.Fatalf("a new organisation's chain reads %s, the installation's %s", got["tenant-audit-chain"], got["install-audit-chain"])
	}
	super, err := pgx.Connect(context.Background(), reads.urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close(context.Background())
	if _, err := super.Exec(context.Background(), `UPDATE tenant SET created_at = created_at - interval '2 days'`); err != nil {
		t.Fatal(err)
	}
	got = statuses(t, op.must(http.StatusOK, "GET", "/admin/v1/readiness", nil))
	if got["install-audit-chain"] != "fail" || got["tenant-audit-chain"] != "fail" {
		t.Fatalf("chains nobody verified read %s and %s", got["install-audit-chain"], got["tenant-audit-chain"])
	}
	if res, _ := get(t, srv.URL+"/trust"); res.StatusCode != http.StatusOK {
		t.Fatalf("trust: %d", res.StatusCode)
	}
	if n := reads.n.Load(); n != 0 {
		t.Fatalf("%d pages of audit chains read", n)
	}

	if err := (&privacy.Worker{Store: st}).Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reads.n.Load() == 0 {
		t.Fatal("the counter does not see the worker's reads")
	}
	reads.n.Store(0)
	got = statuses(t, op.must(http.StatusOK, "GET", "/admin/v1/readiness", nil))
	if got["install-audit-chain"] != "pass" || got["tenant-audit-chain"] != "pass" {
		t.Fatalf("verified chains read %s and %s", got["install-audit-chain"], got["tenant-audit-chain"])
	}
	if n := reads.n.Load(); n != 0 {
		t.Fatalf("%d pages of audit chains read after verification", n)
	}
}

// TestAuditVerifyAnswers: audit:verify answers the stored result, full=true checks now and keeps a break it finds.
func TestAuditVerifyAnswers(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	ctx := context.Background()
	su := superuser(t, pool)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	path := "/v1/tenants/" + aid + "/audit:verify"
	// not taken by the worker yet: checked now
	if v := alice.must(http.StatusOK, "GET", path, nil); v["ok"] != true || v["complete"] != true || v["checked_at"] != nil {
		t.Fatalf("before the worker: %v", v)
	}
	if err := (&privacy.Worker{Store: st}).Verify(ctx); err != nil {
		t.Fatal(err)
	}
	v := alice.must(http.StatusOK, "GET", path, nil)
	if v["ok"] != true || v["checked_at"] == nil || v["verified_seq"] != v["head_seq"] || v["events"] != v["head_seq"] {
		t.Fatalf("stored: %v", v)
	}
	if _, err := su.Exec(ctx, `UPDATE audit_event SET action = 'x' WHERE tenant_id = $1 AND seq = 1`, aid); err != nil {
		t.Fatal(err)
	}
	if again := alice.must(http.StatusOK, "GET", path, nil); again["checked_at"] != v["checked_at"] || again["ok"] != true {
		t.Fatalf("the stored result was not answered: %v", again)
	}
	alice.must(http.StatusBadRequest, "GET", path+"?full=maybe", nil)
	// a full check finds the change, and what it found is what is answered from then on
	for _, p := range []string{path + "?full=true", path} {
		got := alice.must(http.StatusOK, "GET", p, nil)
		if b, _ := got["first_break"].(map[string]any); got["ok"] != false || b == nil || b["seq"] != float64(1) {
			t.Fatalf("%s: %v", p, got)
		}
	}
	all, err := st.AuditVerifications(ctx, store.Scope{Operator: true})
	if err != nil || all[uuid.MustParse(aid)].OK {
		t.Fatalf("the break a full check found was not kept: %+v %v", all[uuid.MustParse(aid)], err)
	}
	// a chain the worker has begun and not finished
	if _, err := su.Exec(ctx, `UPDATE audit_chain SET verified_seq = 0, verified_hash = repeat('0', 64),
		verified_ok = true, verified_break = NULL, verified_at = NULL WHERE chain = $1`, aid); err != nil {
		t.Fatal(err)
	}
	v = alice.must(http.StatusAccepted, "GET", path, nil)
	if v["complete"] != false || v["ok"] != false || v["first_break"] != nil || v["verified_seq"] != float64(0) {
		t.Fatalf("unfinished: %v", v)
	}
	op.must(http.StatusOK, "GET", "/admin/v1/audit:verify?full=true", nil)
}
