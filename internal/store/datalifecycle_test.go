// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// The data lifecycle's tables and stored secrets (ADR 0012, W6). The counting itself, the hold and the vouch are in
// internal/placement/data_test.go, where a database to count in exists.

func dataApp(slug string, tables ...datamap.Table) store.Manifest {
	m := devflow
	m.Slug, m.Name, m.ClientID = slug, slug, slug
	m.Tenancy = store.Tenancy{Modes: []string{"shared"}, Managers: []string{"app"}}
	if len(tables) == 0 {
		tables = []datamap.Table{{Name: "notebook", Column: "org_id"}}
	}
	m.Data = &datamap.Data{Version: 1, Services: map[string]*datamap.Map{"main": {Tables: tables}}}
	return m
}

func goodLogin() store.NewDataLogin {
	return store.NewDataLogin{Host: "10.1.2.3", Database: "notes", Username: "matura_check", Password: "s3cret-pw", SSLMode: "require"}
}

// The logins and approvals are the installation's: no organisation's scope reads or writes them.
func TestDataRowSecurity(t *testing.T) {
	st, pool := setup(t)
	op := store.Scope{Operator: true}
	if _, _, err := st.ApplyApp(ctx, op, dataApp("notes")); err != nil {
		t.Fatal(err)
	}
	km := newKM(t)
	if _, err := st.PutDataLogin(ctx, op, km, "notes", "main", "check", ids.New(), goodLogin()); err != nil {
		t.Fatal(err)
	}
	app, _ := st.GetApp(ctx, "notes")
	if _, err := st.ApproveDataMap(ctx, op, "notes", "main", app.Manifest.Data.Services["main"].Hash(), ids.New()); err != nil {
		t.Fatal(err)
	}
	count := func(table, scope string) (n int) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', $1, true)`, scope); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, table := range []string{"app_data_login", "app_data_map_approval"} {
		if n := count(table, "tenant"); n != 0 {
			t.Errorf("a tenant's scope sees %d rows of %s", n, table)
		}
		if n := count(table, "operator"); n != 1 {
			t.Errorf("operator scope sees %d rows of %s, want 1", n, table)
		}
	}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO app_data_map_approval (app_id, service, map_hash, approved_by)
			SELECT id, 'x', 'sha256:x', gen_random_uuid() FROM app LIMIT 1`)
		return err
	})
	if err == nil {
		t.Error("a tenant transaction approved a map")
	}
}

func newKM(t *testing.T) secrets.KeyManager {
	t.Helper()
	km, err := secrets.NewLocal("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=")
	if err != nil {
		t.Fatal(err)
	}
	return km
}

// A login is registered by an operator for a service that has a map; its password is sealed and never shown; a new
// address or password makes it a different login, untested and unproven; every change is in the installation's log
// and none holds the password; link-local and metadata addresses are refused, and private ones are not.
func TestDataLoginRegistration(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	su, err := pgx.Connect(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { su.Close(ctx) })
	st, op, km := store.New(pool), store.Scope{Operator: true}, newKM(t)
	person := ids.New()

	if _, err := st.PutDataLogin(ctx, op, km, "notes", "main", "check", person, goodLogin()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a login for an app that is not there: %v", err)
	}
	plain := devflow
	plain.Tenancy = store.Tenancy{Modes: []string{"shared"}, Managers: []string{"app"}}
	if _, _, err := st.ApplyApp(ctx, op, plain); err != nil {
		t.Fatal(err)
	}
	var inv *store.InvalidError
	if _, err := st.PutDataLogin(ctx, op, km, "devflow", "main", "check", person, goodLogin()); !errors.As(err, &inv) ||
		!strings.Contains(inv.Msg, "no data map") {
		t.Fatalf("a login for a service with no data map: %v", err)
	}
	if _, _, err := st.ApplyApp(ctx, op, dataApp("notes")); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name string
		edit func(*store.NewDataLogin)
		want string
	}{
		{"metadata address", func(l *store.NewDataLogin) { l.Host = "169.254.169.254" }, "link-local, metadata"},
		{"link-local address", func(l *store.NewDataLogin) { l.Host = "169.254.10.10" }, "link-local, metadata"},
		{"ipv6 link-local", func(l *store.NewDataLogin) { l.Host = "[fe80::1]" }, "link-local"},
		{"aws ipv6 metadata", func(l *store.NewDataLogin) { l.Host = "fd00:ec2::254" }, "link-local, metadata"},
		{"google metadata name", func(l *store.NewDataLogin) { l.Host = "metadata.google.internal" }, "metadata"},
		{"unspecified", func(l *store.NewDataLogin) { l.Host = "0.0.0.0" }, "link-local, metadata"},
		{"a host with a path", func(l *store.NewDataLogin) { l.Host = "db/evil" }, "host name or IP address"},
		{"no password", func(l *store.NewDataLogin) { l.Password = "" }, "password is required"},
		{"a bad port", func(l *store.NewDataLogin) { l.Port = 70000 }, "port"},
		{"a bad sslmode", func(l *store.NewDataLogin) { l.SSLMode = "maybe" }, "sslmode"},
		{"no database", func(l *store.NewDataLogin) { l.Database = "" }, "database"},
		{"a control character", func(l *store.NewDataLogin) { l.Username = "a\nb" }, "username"},
	} {
		in := goodLogin()
		c.edit(&in)
		if _, err := st.PutDataLogin(ctx, op, km, "notes", "main", "check", person, in); !errors.As(err, &inv) ||
			!strings.Contains(inv.Msg, c.want) {
			t.Errorf("%s: %v, want a refusal containing %q", c.name, err, c.want)
		}
	}
	if _, err := st.PutDataLogin(ctx, op, km, "notes", "main", "backup", person, goodLogin()); !errors.As(err, &inv) {
		t.Errorf("a purpose that does not exist: %v", err)
	}
	for _, host := range []string{"10.1.2.3", "192.168.0.5", "localhost", "db.internal.example.test", "127.0.0.1", "[::1]"} {
		in := goodLogin()
		in.Host = host
		if _, err := st.PutDataLogin(ctx, op, km, "notes", "main", "check", person, in); err != nil {
			t.Errorf("a private address %s is refused: %v", host, err)
		}
	}

	l, err := st.PutDataLogin(ctx, op, km, "notes", "main", "check", person, goodLogin())
	if err != nil || l.Status != "untested" || l.Fingerprint == "" || l.ProvenAt != nil {
		t.Fatalf("register: %+v %v", l, err)
	}
	if raw, _ := json.Marshal(l); strings.Contains(string(raw), "s3cret-pw") {
		t.Fatalf("the login shows its password: %s", raw)
	}
	// sealed in the table, with the login's own associated data
	var sealed []byte
	if err := su.QueryRow(ctx, `SELECT secret FROM app_data_login WHERE id = $1`, l.ID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sealed), "s3cret-pw") {
		t.Fatal("the password is stored in the clear")
	}
	if pw, err := km.Open(sealed, "app_data_login:"+l.ID.String()); err != nil || string(pw) != "s3cret-pw" {
		t.Fatalf("open: %q %v", pw, err)
	}
	if _, err := km.Open(sealed, "app_data_login:"+uuid.NewString()); err == nil {
		t.Fatal("a sealed password opens under another login's name")
	}
	acc, _, _, err := st.OpenDataLogin(ctx, op, km, "notes", "main", "check")
	if err != nil || acc.Password != "s3cret-pw" || acc.Host != "10.1.2.3" {
		t.Fatalf("open login: %+v %v", acc, err)
	}

	// tested and proven, then replaced: it starts again
	tested, err := st.RecordDataLoginTest(ctx, op, l.ID, "ok", map[string]any{"ok": true}, "sha256:abc")
	if err != nil || tested.Status != "ok" || tested.ProvenAt == nil || *tested.ProvenHash != "sha256:abc" {
		t.Fatalf("test: %+v %v", tested, err)
	}
	in := goodLogin()
	in.Password = "another-pw"
	again, err := st.PutDataLogin(ctx, op, km, "notes", "main", "check", person, in)
	if err != nil || again.ID != l.ID || again.Status != "untested" || again.ProvenAt != nil || again.ProvenHash != nil ||
		again.Fingerprint == l.Fingerprint {
		t.Fatalf("replace: %+v %v", again, err)
	}

	if err := st.RemoveDataLogin(ctx, op, "notes", "main", "check"); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveDataLogin(ctx, op, "notes", "main", "check"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("remove again: %v", err)
	}
	// the installation's log names the changes, never the password nor its fingerprint
	rows, err := su.Query(ctx, `SELECT action, data::text FROM audit_event WHERE tenant_id IS NULL
		AND action LIKE 'app.data_login.%' ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for rows.Next() {
		var action, data string
		if err := rows.Scan(&action, &data); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(data, "s3cret-pw") || strings.Contains(data, "another-pw") {
			t.Errorf("%s: %s", action, data)
		}
		if strings.Contains(data, "fingerprint") || strings.Contains(data, l.Fingerprint) {
			t.Errorf("%s holds the fingerprint: %s", action, data)
		}
		actions = append(actions, action)
	}
	rows.Close()
	if !strings.Contains(strings.Join(actions, " "), "app.data_login.registered") ||
		!strings.Contains(strings.Join(actions, " "), "app.data_login.updated") ||
		!strings.Contains(strings.Join(actions, " "), "app.data_login.tested") ||
		!strings.Contains(strings.Join(actions, " "), "app.data_login.removed") {
		t.Errorf("audit entries: %v", actions)
	}
}

// A person approves one map by its hash; a manifest that changes the map removes the approval, and one that does not
// leaves it.
func TestApproveDataMap(t *testing.T) {
	st, _ := setup(t)
	op := store.Scope{Operator: true}
	app, _, err := st.ApplyApp(ctx, op, dataApp("notes"))
	if err != nil {
		t.Fatal(err)
	}
	hash := app.Manifest.Data.Services["main"].Hash()
	person := ids.New()
	if _, err := st.ApproveDataMap(ctx, op, "notes", "main", "sha256:not-it", person); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("a hash that is not the current one: %v", err)
	}
	if _, err := st.ApproveDataMap(ctx, op, "notes", "other", hash, person); err == nil {
		t.Fatal("approved a service that has no map")
	}
	if _, err := st.ApproveDataMap(ctx, op, "notes", "main", hash, person); err != nil {
		t.Fatal(err)
	}
	info := func() store.DataService {
		t.Helper()
		d, err := st.AppDataInfo(ctx, op, "notes")
		if err != nil || len(d.Services) != 1 {
			t.Fatalf("info: %+v %v", d, err)
		}
		return d.Services[0]
	}
	if s := info(); !s.Approved || s.Approval == nil || s.Approval.ApprovedBy != person || s.Hash != hash {
		t.Fatalf("approved: %+v", s)
	}
	// the same manifest again, and a change that is not the map's
	renamed := dataApp("notes")
	renamed.Name = "Notes 2"
	if _, _, err := st.ApplyApp(ctx, op, renamed); err != nil {
		t.Fatal(err)
	}
	if !info().Approved {
		t.Fatal("a change outside the map removed the approval")
	}
	// the map changes: the approval goes
	changed := dataApp("notes", datamap.Table{Name: "notebook", Column: "org_id"}, datamap.Table{Name: "note", Column: "org_id"})
	if _, _, err := st.ApplyApp(ctx, op, changed); err != nil {
		t.Fatal(err)
	}
	if s := info(); s.Approved || s.Approval != nil || s.Hash == hash {
		t.Fatalf("after the change: %+v", s)
	}
	// and the app's own view says so
	got, _ := st.GetApp(ctx, "notes")
	maps, err := st.AppMaps(ctx, got)
	if err != nil || len(maps) != 1 || maps[0].Approved {
		t.Fatalf("the app's maps: %+v %v", maps, err)
	}
}

// What an app says it deleted is its own words, in a shape that is checked.
func TestAppDataReport(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"absent", ``, ""},
		{"null", `null`, ""},
		{"counts", `{"counts": {"conversations": 12, "projects.v2": 3}}`, ""},
		{"a string value", `{"counts": {"conversations": "12"}}`, "report must be"},
		{"a fraction", `{"counts": {"conversations": 1.5}}`, "report must be"},
		{"a negative value", `{"counts": {"conversations": -1}}`, "zero or more"},
		{"a bad key", `{"counts": {"Conversations": 1}}`, "keys are"},
		{"a long key", `{"counts": {"` + strings.Repeat("a", 65) + `": 1}}`, "keys are"},
		{"an unknown field", `{"counts": {}, "free": "text"}`, "report must be"},
		{"the agent's words", `{"counts": {"notes": 2}, "runner": "agent", "map_hash": "sha256:` +
			strings.Repeat("a", 64) + `"}`, ""},
		{"a bad hash", `{"counts": {}, "map_hash": "abc"}`, "map_hash"},
		{"a bad runner", `{"counts": {}, "runner": "matura"}`, "runner"},
		{"not an object", `[1]`, "report must be"},
	} {
		_, err := store.ParseAppDataReport(json.RawMessage(c.in))
		var inv *store.InvalidError
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (!errors.As(err, &inv) || !strings.Contains(inv.Msg, c.want)):
			t.Errorf("%s: %v, want a refusal containing %q", c.name, err, c.want)
		}
	}
	many := map[string]int64{}
	for i := 0; i < 201; i++ {
		many["k"+strings.Repeat("a", i%5)+string(rune('a'+i%26))+strings.Repeat("b", i/26)] = 1
	}
	raw, _ := json.Marshal(map[string]any{"counts": many})
	if _, err := store.ParseAppDataReport(raw); err == nil {
		t.Error("201 entries")
	}
}

// The login's password is rewrapped with the other sealed secrets, so that a previous key can be removed.
func TestDataLoginSecretIsRewrapped(t *testing.T) {
	s := newSwitched(t)
	if _, _, err := s.st.ApplyApp(ctx, operator, dataApp("notes")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.st.PutDataLogin(ctx, operator, s.ring, "notes", "main", "check", ids.New(), goodLogin()); err != nil {
		t.Fatal(err)
	}
	both := secrets.NewRing(s.now, s.was)
	r, _ := s.replica(both)
	res, err := r.RewrapSecrets(ctx, both)
	if err != nil || res.Rewrapped != stored+1 {
		t.Fatalf("rewrap: %+v %v", res, err)
	}
	if st := s.status(both); st.PreviousKeyItems != 0 {
		t.Fatalf("still on the previous key: %+v", st)
	}
	only := secrets.NewRing(s.now)
	r2, _ := s.replica(only)
	acc, _, _, err := r2.OpenDataLogin(ctx, operator, only, "notes", "main", "check")
	if err != nil || acc.Password != "s3cret-pw" {
		t.Fatalf("open with the new key only: %+v %v", acc, err)
	}
}

// Runs are kept 90 days, except what proves a deletion: a final run and the latest claim, vouch and check.
func TestDataRunsExpireButEvidenceStays(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	su, err := pgx.Connect(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { su.Close(ctx) })
	st, op := store.New(pool), store.Scope{Operator: true}
	app, _, err := st.ApplyApp(ctx, op, dataApp("notes"))
	if err != nil {
		t.Fatal(err)
	}
	owner := user(t, st, "o@x.test")
	tn := tenant(t, st, owner, "acme")
	if _, err := st.EnableApp(ctx, op, tn.ID, "notes"); err != nil {
		t.Fatal(err)
	}
	var binding uuid.UUID
	if err := su.QueryRow(ctx, `SELECT id FROM binding WHERE tenant_id = $1`, tn.ID).Scan(&binding); err != nil {
		t.Fatal(err)
	}
	add := func(kind string, age int, final bool) uuid.UUID {
		id := ids.New()
		if _, err := su.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, state, result,
				runner, actor, final, created_at, finished_at, expires_at)
			VALUES ($1, $2, $3, 'main', $4, $5, 'succeeded', 'x', 'matura', '{}', $6,
				now() - make_interval(days => $7), now() - make_interval(days => $7),
				now() - make_interval(days => $7) + interval '90 days')`, id, tn.ID, app.ID, binding, kind, final, age); err != nil {
			t.Fatal(err)
		}
		return id
	}
	oldCheck, newestCheck := add("check", 200, false), add("check", 150, false)
	oldPlan, young := add("plan", 150, false), add("plan", 10, false)
	oldClaim, finalRun := add("claim", 300, false), add("check", 400, true)
	if n, err := st.PruneDataRuns(ctx); err != nil || n != 2 {
		t.Fatalf("pruned %d: %v", n, err)
	}
	for id, want := range map[uuid.UUID]bool{oldCheck: false, newestCheck: true, oldPlan: false, young: true, oldClaim: true, finalRun: true} {
		var n int
		if err := su.QueryRow(ctx, `SELECT count(*) FROM data_run WHERE id = $1`, id).Scan(&n); err != nil || (n == 1) != want {
			t.Errorf("run %s kept: %d, want %v", id, n, want)
		}
	}
}
