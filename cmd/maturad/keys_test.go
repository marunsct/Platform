// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

func keyOf(b byte) string { return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)) }

// keysSetup is a production installation whose one stored secret, a database server's password, is sealed under old.
func keysSetup(t *testing.T, old string) testdb.URLs {
	t.Helper()
	ctx := context.Background()
	db := testdb.NewURLs(t, true)
	productionEnv(t, db.Runtime)
	pool, err := store.Open(ctx, db.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ring, err := secrets.RingFromConfig(secrets.RingConfig{LocalKEK: old})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.New(pool).CreateDBServer(ctx, store.Scope{Operator: true}, ring, store.NewDBServer{Name: "pg",
		Host: "db.example.test", AdminUser: "admin", AdminPassword: "the-password"}); err != nil {
		t.Fatal(err)
	}
	return db
}

// keys runs `maturad keys args` and returns its status and what it wrote.
func keys(t *testing.T, args ...string) (status int, out, errOut string) {
	t.Helper()
	log := slog.Default()
	defer slog.SetDefault(log)
	var o, e bytes.Buffer
	err := keysCommand(context.Background(), &o, &e, args)
	var told exitStatus
	if err != nil && !errors.As(err, &told) {
		t.Fatalf("keys %q: %v", args, err)
	}
	return int(told), o.String(), e.String()
}

func TestKeysRewrapCommand(t *testing.T) {
	old, now := keyOf(1), keyOf(2)
	db := keysSetup(t, old)
	t.Setenv("MATURA_KEK", now)
	t.Setenv("MATURA_KEK_PREVIOUS", old)
	if status, out, errOut := keys(t, "rewrap"); status != 0 || !strings.Contains(out, "rewrapped 1, unchanged 0, failed none") {
		t.Fatalf("status %d: %s%s", status, out, errOut)
	}
	if status, out, _ := keys(t, "rewrap"); status != 0 || !strings.Contains(out, "rewrapped 0, unchanged 1, failed none") {
		t.Fatalf("again: status %d: %s", status, out)
	}
	if status, out, _ := keys(t, "status"); status != 0 || !strings.Contains(out, "previous") || !strings.Contains(out, "can be removed") {
		t.Fatalf("with the earlier key: status %d: %s", status, out)
	}
	t.Setenv("MATURA_KEK_PREVIOUS", "")
	if status, out, errOut := keys(t, "status"); status != 0 || !strings.Contains(out, "1 item") {
		t.Fatalf("without the earlier key: status %d: %s%s", status, out, errOut)
	}
	status, out, _ := keys(t, "status", "--json")
	var res store.KeyStatus
	if err := json.Unmarshal([]byte(out), &res); status != 0 || err != nil || res.UnopenableItems != 0 || len(res.Keys) != 1 {
		t.Fatalf("--json: status %d, %v: %s", status, err, out)
	}
	conn, err := pgx.Connect(context.Background(), db.Super)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var recorded int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM audit_event WHERE tenant_id IS NULL
		AND action = 'keys.rewrapped' AND actor_kind = 'system'`).Scan(&recorded); err != nil || recorded != 2 {
		t.Errorf("%d events keys.rewrapped, want one for each run (%v)", recorded, err)
	}
}

func TestKeysStatusFailsOnAMissingKey(t *testing.T) {
	old, now := keyOf(1), keyOf(2)
	keysSetup(t, old)
	t.Setenv("MATURA_KEK", now)
	status, out, _ := keys(t, "status")
	if status != 1 || !strings.Contains(out, "db_server.admin_secret") || !strings.Contains(out, "not configured") {
		t.Fatalf("status %d: %s", status, out)
	}
	if status, out, _ := keys(t, "status", "--json"); status != 1 || !strings.Contains(out, `"unopenable_items": 1`) {
		t.Fatalf("--json: status %d: %s", status, out)
	}
	if status, out, _ := keys(t, "rewrap"); status != 1 || !strings.Contains(out, "failed db_server.admin_secret: 1") {
		t.Fatalf("rewrap: status %d: %s", status, out)
	}
}

func TestKeysCommandsNeverPrintAKey(t *testing.T) {
	old, now := keyOf(1), keyOf(2)
	keysSetup(t, old)
	t.Setenv("MATURA_KEK", now)
	var all strings.Builder
	run := func(args ...string) {
		_, out, errOut := keys(t, args...)
		all.WriteString(out + errOut)
	}
	run("status")
	run("rewrap") // fails: the log says why
	t.Setenv("MATURA_KEK_PREVIOUS", old)
	run("rewrap")
	run("status", "--json")
	run("sideways")
	t.Setenv("MATURA_KEK_PREVIOUS", old+"x") // not a key
	run("status")
	for _, secret := range []string{old, now, "the-password"} {
		if strings.Contains(all.String(), secret) {
			t.Errorf("%q was printed: %s", secret, all.String())
		}
	}
}

func TestKeysRefusesWhatItDoesNotKnow(t *testing.T) {
	for _, args := range [][]string{{}, {"sideways"}, {"rewrap", "now"}, {"rewrap", "--json"}, {"status", "x"}} {
		if status, _, errOut := keys(t, args...); status != 2 || !strings.Contains(errOut, "usage: maturad keys") {
			t.Errorf("keys %q: status %d: %s", args, status, errOut)
		}
	}
	if err := command(context.Background(), slog.New(slog.DiscardHandler), []string{"keys"}); !errors.Is(err, exitStatus(2)) {
		t.Errorf("maturad keys: %v, want status 2", err)
	}
}
