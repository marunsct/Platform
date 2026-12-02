// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturapg"
)

// routingWorld is what scripts/e2e_sdk_routing.py made on a real maturad: an app that lists pg_trgm, and two migrated
// tenants in each mode, each storage with a table note under row-level security.
type routingWorld struct {
	URL      string              `json:"url"`
	App      string              `json:"app"`
	ClientID string              `json:"client_id"`
	Secret   string              `json:"secret"`
	Tenants  map[string][]string `json:"tenants"`
	Operator map[string]string   `json:"operator"`
	Postgres string              `json:"postgres"` // the server's administrator
	Control  string              `json:"control"`  // maturad's database, to make a password change due
}

func (w routingWorld) act(t *testing.T, tenant, action string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, w.URL+"/admin/v1/tenants/"+tenant+":"+action,
		strings.NewReader(`{"reason": "routing check"}`))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range w.Operator {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("%s %s: %d %s", action, tenant, res.StatusCode, body)
	}
}

// TestRealControlPlane runs only under scripts/e2e-routing.sh: TenantPool and the contract tables against the real
// placement API and the storage the provisioner made.
func TestRealControlPlane(t *testing.T) {
	raw := os.Getenv("MATURA_ROUTING_E2E")
	if raw == "" {
		t.Skip("MATURA_ROUTING_E2E is not set; run scripts/e2e-routing.sh")
	}
	var w routingWorld
	if err := json.Unmarshal([]byte(raw), &w); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	client := matura.NewClient(w.URL, w.ClientID, w.Secret)
	tenants := maturapg.NewTenantPool(client, w.App, &maturapg.TenantPoolOptions{MaxConns: 1, SharedMaxConns: 1})
	defer tenants.Close()
	modes := []string{"shared", "schema", "database"}

	read := func(tid string) ([]string, error) {
		var got []string
		err := tenants.WithTenant(ctx, tid, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT body FROM note ORDER BY id`)
			if err != nil {
				return err
			}
			got, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		return got, err
	}
	mine := func(tid string) {
		t.Helper()
		if got, err := read(tid); err != nil || !slices.Equal(got, []string{"of " + tid}) {
			t.Fatalf("tenant %s read %q, %v", tid, got, err)
		}
	}

	for _, mode := range modes {
		for _, tid := range w.Tenants[mode] {
			if err := tenants.WithTenant(ctx, tid, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `INSERT INTO note (tenant_id, body) VALUES ($1, $2)`, tid, "of "+tid)
				return err
			}); err != nil {
				t.Fatalf("%s: %v", mode, err)
			}
		}
	}
	for range 3 {
		for _, mode := range modes {
			for _, tid := range w.Tenants[mode] {
				mine(tid)
			}
		}
	}
	for _, mode := range modes {
		for _, tid := range w.Tenants[mode] {
			var score float32
			var matches bool
			var schema, database string
			if err := tenants.WithTenant(ctx, tid, func(tx pgx.Tx) error {
				// unqualified: pg_trgm's function and operator resolve through the search_path
				return tx.QueryRow(ctx, `SELECT similarity(body, body), body % body, current_schema(),
					current_database() FROM note`).Scan(&score, &matches, &schema, &database)
			}); err != nil {
				t.Fatalf("%s: extension: %v", mode, err)
			}
			routed := map[string]bool{
				"shared":   schema == "public" && database == w.App+"_shared",
				"schema":   strings.HasPrefix(schema, "t_") && database == w.App+"_bridge",
				"database": schema == "public" && strings.HasPrefix(database, w.App+"_t_"),
			}[mode]
			if score != 1 || !matches || !routed {
				t.Fatalf("%s: %v %v in %s/%s", mode, score, matches, database, schema)
			}
			t.Logf("ok %s: %s/%s, own rows only, extension resolves", mode, database, schema)
		}
	}

	// the contract tables of every tenant's storage, from the real snapshot and change feed
	contract := maturapg.NewContract()
	directoryChecks(ctx, t, w, client, contract)

	// shared mode: the runtime role writes a new user's rows from the token
	one, two := w.Tenants["shared"][0], w.Tenants["shared"][1]
	newcomer := &matura.Principal{UserID: newUUID(), TenantID: one, Email: "new@example.test"}
	for range 2 {
		if err := tenants.WithTenant(ctx, one, func(tx pgx.Tx) error {
			return contract.ApplyPrincipal(ctx, tx, newcomer)
		}); err != nil {
			t.Fatalf("shared mode: a new user's rows from the token: %v", err)
		}
	}
	sees := func(tid string) (found bool) {
		t.Helper()
		if err := tenants.WithTenant(ctx, tid, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM matura_user WHERE id = $1)`, newcomer.UserID).
				Scan(&found)
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if !sees(one) || sees(two) {
		t.Fatalf("the new user is seen by its tenant: %v, by another: %v", sees(one), sees(two))
	}
	t.Log("ok shared: the runtime role applies a token")

	index, err := client.Snapshot(ctx, w.App, "")
	if err != nil {
		t.Fatal(err)
	}
	cursor := string(index.Cursor)
	events := func() {
		t.Helper()
		page, err := client.Changes(ctx, w.App, cursor, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Items {
			tenants.HandleEvent(e)
		}
		cursor = page.NextCursor
	}
	for _, mode := range modes {
		tid, neighbour := w.Tenants[mode][0], w.Tenants[mode][1]
		w.act(t, tid, "suspend")
		events()
		if _, err := read(tid); !errors.Is(err, matura.ErrTenantSuspended) {
			t.Fatalf("%s: a suspended tenant: %v", mode, err)
		}
		mine(neighbour)
		if mode != "shared" { // long enough for the provisioner to disable the role and end its sessions
			time.Sleep(4 * time.Second)
		}
		w.act(t, tid, "resume")
		events()
		// from the moment of resuming, a caller sees "not yet" or its data, never a failed login
		until := time.Now().Add(time.Minute)
		for {
			got, err := read(tid)
			if err == nil {
				if !slices.Equal(got, []string{"of " + tid}) {
					t.Fatalf("%s: after resuming: %q", mode, got)
				}
				break
			}
			if (!errors.Is(err, matura.ErrTenantNotReady) && !errors.Is(err, matura.ErrTenantSuspended)) ||
				time.Now().After(until) {
				t.Fatalf("%s: after resuming: %v", mode, err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Logf("ok %s: refused while suspended, served again after resuming", mode)
	}
	rotationLoad(ctx, t, w, client, slices.Concat(w.Tenants["shared"], w.Tenants["schema"], w.Tenants["database"]))
}

func (w routingWorld) addWorkspace(t *testing.T, tenant, name string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, w.URL+"/v1/tenants/"+tenant+"/workspaces",
		strings.NewReader(`{"name": "`+name+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range w.Operator {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("workspace in %s: %d %s", tenant, res.StatusCode, body)
	}
}

// allowConnections makes a tenant's database unreachable, or reachable again.
func (w routingWorld) allowConnections(ctx context.Context, t *testing.T, database string, allowed bool) {
	t.Helper()
	c, err := pgx.Connect(ctx, w.Postgres)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, "ALTER DATABASE "+pgx.Identifier{database}.Sanitize()+" ALLOW_CONNECTIONS "+
		strconv.FormatBool(allowed)); err != nil {
		t.Fatal(err)
	}
	if !allowed {
		if _, err := c.Exec(ctx, `SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE datname = $1`,
			database); err != nil {
			t.Fatal(err)
		}
	}
}

// rotate has maturad replace every password of the app now, and waits until it has.
func (w routingWorld) rotate(ctx context.Context, t *testing.T) {
	t.Helper()
	c, err := pgx.Connect(ctx, w.Control)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	const mine = `app_id = (SELECT id FROM app WHERE slug = $1) AND state <> 'deleted'`
	if _, err := c.Exec(ctx, `UPDATE placement SET password_changed_at = now() - interval '1000 days' WHERE `+mine,
		w.App); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Minute)
	for left := 1; left > 0; time.Sleep(100 * time.Millisecond) {
		if err := c.QueryRow(ctx, `SELECT count(*) FROM placement WHERE `+mine+` AND (pending_role_secret IS NOT NULL
			OR password_changed_at < now() - interval '1 day')`, w.App).Scan(&left); err != nil ||
			time.Now().After(until) {
			t.Fatalf("the passwords were not replaced: %v", err)
		}
	}
}

// rotationLoad: a load through three password changes with no failed transaction (plan 24 A9). Credentials are
// trusted for an hour and connections replaced every 300 ms, so each change is met by a refused login that the
// TenantPool must absorb.
func rotationLoad(ctx context.Context, t *testing.T, w routingWorld, client *matura.Client, all []string) {
	t.Helper()
	tenants := maturapg.NewTenantPool(client, w.App, &maturapg.TenantPoolOptions{MaxConns: 2, SharedMaxConns: 3,
		MaxAge: time.Hour, Configure: func(c *pgxpool.Config) { c.MaxConnLifetime = 300 * time.Millisecond }})
	defer tenants.Close()
	var done, failed atomic.Int64
	var first atomic.Value
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, tid := range all {
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					case <-time.After(10 * time.Millisecond):
					}
					var n int
					err := tenants.WithTenant(ctx, tid, func(tx pgx.Tx) error {
						return tx.QueryRow(ctx, `SELECT count(*) FROM note WHERE body = $1`, "of "+tid).Scan(&n)
					})
					if err != nil || n != 1 {
						failed.Add(1)
						first.CompareAndSwap(nil, fmt.Sprintf("%s: %d rows, %v", tid, n, err))
						continue
					}
					done.Add(1)
				}
			}()
		}
	}
	for range 3 {
		before, err := client.Credentials(ctx, w.App, all[len(all)-1], matura.PurposeRuntime)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		w.rotate(ctx, t)
		time.Sleep(2 * time.Second)
		after, err := client.Credentials(ctx, w.App, all[len(all)-1], matura.PurposeRuntime)
		if err != nil || after.Password == before.Password {
			t.Fatalf("the password was not replaced: %v", err)
		}
	}
	close(stop)
	wg.Wait()
	if failed.Load() != 0 || done.Load() < 100 {
		t.Fatalf("%d transactions, %d failed: %v", done.Load(), failed.Load(), first.Load())
	}
	t.Logf("ok three password changes under load in every mode: %d transactions, none failed", done.Load())
}

// directoryChecks: TenantSync keeps each tenant's contract tables in that tenant's storage, one storage that cannot be
// written neither blocks the others nor loses its changes.
func directoryChecks(ctx context.Context, t *testing.T, w routingWorld, client *matura.Client,
	contract *maturapg.Contract) {
	t.Helper()
	sync := &maturapg.TenantSync{Client: client, App: w.App, Contract: contract, RetryAfter: time.Millisecond}
	all := slices.Concat(w.Tenants["shared"], w.Tenants["schema"], w.Tenants["database"])
	catchUp := func() *maturapg.SyncReport {
		t.Helper()
		r, err := sync.CatchUp(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	column := func(tid, sql string) []string {
		t.Helper()
		cr, err := client.Credentials(ctx, w.App, tid, matura.PurposeMigrate)
		if err != nil {
			t.Fatal(err)
		}
		c, err := pgx.Connect(ctx, (&url.URL{Scheme: "postgres", User: url.UserPassword(cr.User, cr.Password),
			Host: net.JoinHostPort(cr.Host, strconv.Itoa(cr.Port)), Path: "/" + cr.Database,
			RawQuery: "sslmode=" + cr.SSLMode}).String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(ctx)
		if cr.SearchPath != "" {
			if _, err := c.Exec(ctx, "SET search_path = "+pgx.Identifier{cr.SearchPath}.Sanitize()); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := c.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	has := func(tid, name string) bool {
		return slices.Contains(column(tid, `SELECT name FROM matura_workspace`), name)
	}

	if r := catchUp(); !r.OK() || len(r.Waiting) != 0 || len(r.Copied) != len(all) {
		t.Fatalf("the first catch-up: copied %v, waiting %v, failed %v", r.Copied, r.Waiting, r.Failed)
	}
	for _, tid := range all {
		mine := []string{tid}
		if slices.Contains(w.Tenants["shared"], tid) {
			mine = slices.Sorted(slices.Values(w.Tenants["shared"]))
		}
		for _, sql := range []string{`SELECT id::text FROM matura_tenant`,
			`SELECT tenant_id::text FROM matura_membership`, `SELECT tenant_id::text FROM matura_workspace`} {
			if got := column(tid, sql); !slices.Equal(got, mine) {
				t.Fatalf("CROSSED: the storage of %s: %s = %v", tid, sql, got)
			}
		}
	}
	t.Log("ok every storage holds its own tenants' directory and nobody else's")

	unreachable, asleep := w.Tenants["database"][1], w.Tenants["schema"][1]
	pl, err := client.Placement(ctx, w.App, unreachable)
	if err != nil {
		t.Fatal(err)
	}
	w.allowConnections(ctx, t, pl.DatabaseName, false)
	defer w.allowConnections(ctx, t, pl.DatabaseName, true)
	w.addWorkspace(t, asleep, "before "+asleep)
	w.act(t, asleep, "suspend")
	for _, tid := range all {
		if tid != asleep {
			w.addWorkspace(t, tid, "during "+tid)
		}
	}
	r := catchUp()
	if r.Failed[unreachable] == "" || !strings.Contains(r.Waiting[asleep], "tenant-suspended") {
		t.Fatalf("waiting %v, failed %v", r.Waiting, r.Failed)
	}
	for _, tid := range all {
		if tid != unreachable && tid != asleep && !has(tid, "during "+tid) {
			t.Fatalf("%s was held back", tid)
		}
	}
	w.allowConnections(ctx, t, pl.DatabaseName, true)
	w.act(t, asleep, "resume")
	until := time.Now().Add(time.Minute)
	for {
		if r = catchUp(); r.OK() && len(r.Waiting) == 0 {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("not caught up: waiting %v, failed %v", r.Waiting, r.Failed)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if len(r.Copied) != 0 || !has(unreachable, "during "+unreachable) || !has(asleep, "before "+asleep) {
		t.Fatalf("lost, or copied instead of replayed: %v", r.Copied)
	}
	t.Log("ok an unreachable and a suspended storage hold nobody back and miss nothing")

	index, err := client.Snapshot(ctx, w.App, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tid := range all {
		w.addWorkspace(t, tid, "pushed "+tid)
	}
	// a change just committed may not be in the feed yet, while maturad's relay is giving it its position
	var page *matura.ChangesPage
	for until := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		if page, err = client.Changes(ctx, w.App, string(index.Cursor), 0); err != nil {
			t.Fatal(err)
		}
		added := 0
		for _, e := range page.Items {
			if e.Type == "matura.workspace.created" {
				added++
			}
		}
		if added >= len(all) {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("the feed has %d of %d new workspaces", added, len(all))
		}
	}
	for _, e := range page.Items {
		if r, err := sync.Apply(ctx, e); err != nil || !r.OK() || len(r.Waiting) != 0 {
			t.Fatalf("webhook %s: %v, %v %v", e.Type, err, r.Waiting, r.Failed)
		}
	}
	for _, tid := range all {
		if !has(tid, "pushed "+tid) {
			t.Fatalf("the webhook for %s did not arrive", tid)
		}
	}
	if r := catchUp(); !r.OK() || r.Applied != 0 {
		t.Fatalf("after the webhooks: applied %d, failed %v", r.Applied, r.Failed)
	}
	t.Log("ok webhook events land in their tenant's storage, once")
}
