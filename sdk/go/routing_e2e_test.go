// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	matura "github.com/marunsct/Platform/sdk/go"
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
	tenants := matura.NewTenantPool(client, w.App, &matura.TenantPoolOptions{MaxConns: 1, SharedMaxConns: 1})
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

	// shared mode: the owner role applies the feed, the runtime role writes a new user's rows from the token
	one, two := w.Tenants["shared"][0], w.Tenants["shared"][1]
	cr, err := client.Credentials(ctx, w.App, one, matura.PurposeMigrate)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := pgxpool.New(ctx, (&url.URL{Scheme: "postgres", User: url.UserPassword(cr.User, cr.Password),
		Host: net.JoinHostPort(cr.Host, strconv.Itoa(cr.Port)), Path: "/" + cr.Database,
		RawQuery: "sslmode=" + cr.SSLMode}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	contract := matura.NewContract()
	if err := contract.Create(ctx, owner, true); err != nil {
		t.Fatalf("contract tables: %v", err)
	}
	sync := &matura.Sync{Client: client, App: w.App, Contract: contract, DB: owner}
	if _, err := sync.CatchUp(ctx, 0); err != nil {
		t.Fatalf("shared mode: the owner applies the feed: %v", err)
	}
	var n int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM matura_tenant`).Scan(&n); err != nil || n != 6 {
		t.Fatalf("the feed gave %d tenants, %v", n, err)
	}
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
	t.Log("ok shared: the owner applies the feed, the runtime role applies a token")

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
}
