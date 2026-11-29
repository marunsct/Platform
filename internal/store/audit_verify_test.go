// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strconv"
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

// TestAuditEventSizeIsCapped: no caller can make one audit event hold more than the caps, and the chain still
// verifies.
func TestAuditEventSizeIsCapped(t *testing.T) {
	st, _ := setup(t)
	long := strings.Repeat("a", 1<<20)
	if err := st.RecordAudit(ctx, store.Scope{Operator: true}, uuid.Nil, "authz.denied", long,
		map[string]any{"reason": "forbidden", "path": long, "other": []string{long}}); err != nil {
		t.Fatal(err)
	}
	items, err := st.ListAudit(ctx, store.Scope{Operator: true}, store.AuditQuery{Installation: true, Limit: 1})
	if err != nil || len(items) != 1 {
		t.Fatalf("list: %v %v", items, err)
	}
	e := items[0]
	if len(e.Target) != 512 || len(e.Data) > 4<<10 {
		t.Fatalf("stored %d bytes of target and %d of data", len(e.Target), len(e.Data))
	}
	var data map[string]any
	if err := json.Unmarshal(e.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data["_truncated"] != true || data["reason"] != "forbidden" || data["_bytes"].(float64) < 2<<20 ||
		len(data["_sha256"].(string)) != 64 || data["path"] != nil || data["_omitted_count"] != float64(2) {
		t.Fatalf("data: %s", e.Data)
	}
	// data that is not an object, and many small fields
	many := map[string]any{}
	for i := range 20000 {
		many["k"+strconv.Itoa(i)] = "v"
	}
	for _, v := range []any{[]string{long}, many} {
		if err := st.RecordAudit(ctx, store.Scope{Operator: true}, uuid.Nil, "authz.denied", "t", v); err != nil {
			t.Fatal(err)
		}
		items, err := st.ListAudit(ctx, store.Scope{Operator: true}, store.AuditQuery{Installation: true, Limit: 1})
		if err != nil || len(items[0].Data) > 64<<10 {
			t.Fatalf("%d bytes stored (%v)", len(items[0].Data), err)
		}
	}
	if v, err := st.VerifyAudit(ctx, store.Scope{Operator: true}, uuid.Nil); err != nil || !v.OK {
		t.Fatalf("verify: %+v %v", v, err)
	}
}

func superConn(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	return connect(t, url)
}

// TestBackgroundAuditVerification: a chain is verified a budget at a time from where the last check stopped, a later
// change to verified events is found by the pass from the anchor, and retention moving the anchor restarts there.
func TestBackgroundAuditVerification(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	su := superConn(t, urls.Super)
	op := store.Scope{Operator: true}
	tid := tenant(t, st, user(t, st, "a@acme.test"), "acme").ID
	head := func() (seq int64) {
		t.Helper()
		if err := su.QueryRow(ctx, `SELECT seq FROM audit_chain WHERE chain = $1`, tid).Scan(&seq); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	for i := head(); i < 3000; i++ {
		if err := st.RecordAudit(ctx, op, tid, "test.event", "t", map[string]any{"i": i}); err != nil {
			t.Fatal(err)
		}
	}

	// three budgets of one page each
	var from int64
	var hash string
	for i, want := range []int64{1000, 2000, 3000} {
		v, err := st.VerifyAuditFrom(ctx, op, tid, from, hash, time.Nanosecond)
		if err != nil {
			t.Fatal(err)
		}
		if v.VerifiedSeq != want || v.Complete != (i == 2) || v.OK != (i == 2) || v.FirstBreak != nil || v.Events != want {
			t.Fatalf("budget %d: %+v", i+1, v)
		}
		from, hash = v.VerifiedSeq, v.VerifiedHash
	}
	check := store.AuditCheck{Budget: time.Nanosecond, Every: 0, Full: 7 * 24 * time.Hour}
	state := func() store.ChainVerification {
		t.Helper()
		all, err := st.AuditVerifications(ctx, op)
		if err != nil {
			t.Fatal(err)
		}
		return all[tid]
	}
	rounds := func(c store.AuditCheck, done func() bool) []store.ChainVerification {
		t.Helper()
		var broken []store.ChainVerification
		for range 40 {
			found, err := st.VerifyAuditChains(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			broken = append(broken, found...)
			if done() {
				return broken
			}
		}
		t.Fatalf("not done: %+v", state())
		return nil
	}
	// the worker keeps its place: a page a round, and not "checked" before the end
	var seen []int64
	rounds(check, func() bool {
		s := state()
		if s.Events > 0 && (len(seen) == 0 || seen[len(seen)-1] != s.Events) {
			seen = append(seen, s.Events)
			if (s.CheckedAt != nil) != (s.Events == 3000) {
				t.Fatalf("checked_at at %d events: %v", s.Events, s.CheckedAt)
			}
		}
		return s.CheckedAt != nil
	})
	if len(seen) != 3 || seen[0] != 1000 || seen[1] != 2000 || seen[2] != 3000 || !state().OK {
		t.Fatalf("positions %v, state %+v", seen, state())
	}

	var original []byte
	if err := su.QueryRow(ctx, `SELECT data::text::bytea FROM audit_event WHERE tenant_id = $1 AND seq = 1500`, tid).
		Scan(&original); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE audit_event SET data = '{"i": -1}' WHERE tenant_id = $1 AND seq = 1500`, tid); err != nil {
		t.Fatal(err)
	}
	// what was verified is not read again before a pass from the anchor is due
	whole := store.AuditCheck{Budget: time.Minute, Full: 7 * 24 * time.Hour}
	if found := rounds(whole, func() bool { return true }); len(found) != 0 || !state().OK {
		t.Fatalf("incremental check: %v %+v", found, state())
	}
	if _, err := su.Exec(ctx, `UPDATE audit_chain SET full_verified_at = now() - interval '8 days' WHERE chain = $1`, tid); err != nil {
		t.Fatal(err)
	}
	// the weekly pass finds it, in however small budgets
	found := rounds(check, func() bool { return !state().OK })
	if len(found) == 0 || found[len(found)-1].Chain != tid || found[len(found)-1].FirstBreak.Seq != 1500 {
		t.Fatalf("broken: %+v", found)
	}
	// and it stays broken
	for range 6 {
		if _, err := st.VerifyAuditChains(ctx, whole); err != nil {
			t.Fatal(err)
		}
		if s := state(); s.OK || s.FirstBreak == nil || s.FirstBreak.Seq != 1500 || s.Events != 1499 || s.CheckedAt == nil {
			t.Fatalf("after the break: %+v", s)
		}
	}
	if v, ok, err := st.StoredAuditVerification(ctx, op, tid); err != nil || !ok || v.OK || !v.Complete ||
		v.VerifiedSeq != 1499 || v.HeadSeq != 3000 {
		t.Fatalf("stored: %+v %v %v", v, ok, err)
	}
	// history restored: the next check clears it
	if _, err := su.Exec(ctx, `UPDATE audit_event SET data = $2::text::jsonb WHERE tenant_id = $1 AND seq = 1500`, tid,
		string(original)); err != nil {
		t.Fatal(err)
	}
	rounds(whole, func() bool { return state().OK && state().Events == 3000 })

	// retention moves the anchor past the stored position: the check starts again there
	if _, err := su.Exec(ctx, `INSERT INTO audit_retention (tenant_id, retention_days, legal_hold, version)
		VALUES ($1, 0, false, 1)`, tid); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordAudit(ctx, op, tid, "test.event", "t", nil); err != nil {
		t.Fatal(err)
	}
	p, err := st.PurgeAudit(ctx, tid)
	if err != nil || p.AnchorSeq != 3001 {
		t.Fatalf("purge: %+v %v", p, err)
	}
	if _, ok, err := st.StoredAuditVerification(ctx, op, tid); err != nil || ok {
		t.Fatalf("a result from before the anchor is still answered (%v)", err)
	}
	rounds(whole, func() bool { return state().Events == 1 })
	if v, ok, err := st.StoredAuditVerification(ctx, op, tid); err != nil || !ok || !v.OK || v.AnchorSeq != 3001 ||
		v.VerifiedSeq != 3002 {
		t.Fatalf("after the purge: %+v %v %v", v, ok, err)
	}

	// a removed tail is a break, not a shorter chain that verifies
	if _, err := su.Exec(ctx, `DELETE FROM audit_event WHERE tenant_id = $1`, tid); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE audit_chain SET seq = 3001, hash = anchor_hash WHERE chain = $1`, tid); err != nil {
		t.Fatal(err)
	}
	rounds(whole, func() bool { return !state().OK })
}

// rowsOf counts the rows queries holding a piece of text returned.
type rowsOf struct {
	text string
	rows atomic.Int64
}

type rowsKey struct{}

func (r *rowsOf) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, rowsKey{}, strings.Contains(d.SQL, r.text))
}

func (r *rowsOf) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	if ctx.Value(rowsKey{}) == true {
		r.rows.Add(d.CommandTag.RowsAffected())
	}
}

// TestAuditReadsLoadOnlyTheErasedUsersTheyMention: an audit read does not load every erasure of the installation.
func TestAuditReadsLoadOnlyTheErasedUsersTheyMention(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	cfg, err := pgxpool.ParseConfig(urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	counter := &rowsOf{text: "FROM audit_redaction"}
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	su := superConn(t, urls.Super)
	if _, err := su.Exec(ctx, `INSERT INTO audit_redaction (user_id, pseudonym, email_hash)
		SELECT gen_random_uuid(), 'deleted-user-x', sha256(convert_to(i || '@gone.test', 'UTF8'))
		FROM generate_series(1, 1000) i`); err != nil {
		t.Fatal(err)
	}
	// erased users known by their id alone, by their address alone, and by a name next to their id
	byID, byEmail := ids.New(), ids.New()
	for _, u := range []struct {
		id          uuid.UUID
		email, name string
	}{{byID, "gone-by-id@x.test", "Quentin Quixote"}, {byEmail, "gone-by-mail@x.test", ""}} {
		e, n := sha256.Sum256([]byte(u.email)), sha256.Sum256([]byte(strings.ToLower(u.name)))
		if _, err := su.Exec(ctx, `INSERT INTO audit_redaction (user_id, pseudonym, email_hash, name_hash)
			VALUES ($1, $2, $3, $4)`, u.id, store.Pseudonym(u.id), e[:], n[:]); err != nil {
			t.Fatal(err)
		}
	}
	op := store.Scope{Operator: true}
	if err := st.RecordAudit(ctx, op, uuid.Nil, "test.event", "users/"+byID.String(),
		map[string]any{"list": []any{map[string]any{"to": "Gone-By-Mail@x.test", "name": "Quentin Quixote"}}}); err != nil {
		t.Fatal(err)
	}
	check := func(what string, events []store.AuditEvent, err error) {
		t.Helper()
		if err != nil || len(events) != 1 {
			t.Fatalf("%s: %v %v", what, events, err)
		}
		d := string(events[0].Data)
		if !events[0].Redacted || !strings.Contains(d, store.Pseudonym(byEmail)) ||
			!strings.Contains(d, store.Pseudonym(byID)) || strings.Contains(d, "Quixote") {
			t.Fatalf("%s not pseudonymised: %s", what, d)
		}
		if n := counter.rows.Swap(0); n > 3 {
			t.Fatalf("%s loaded %d erasures", what, n)
		}
	}
	events, err := st.ListAudit(ctx, op, store.AuditQuery{Installation: true})
	check("list", events, err)
	events, err = st.AuditChain(ctx, op, uuid.Nil, 0, 10, nil, nil)
	check("chain", events, err)
	if events, err := st.ListAudit(ctx, op, store.AuditQuery{Actor: "7@gone.test"}); err != nil || len(events) != 0 {
		t.Fatalf("an erased address finds events: %v %v", events, err)
	}
}
