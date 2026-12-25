// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
)

const projectsManifest = "testdata/data/projects.json"

// fakeMatura is the part of maturad the agent talks to, with the app's credentials.
type fakeMatura struct {
	mu        sync.Mutex
	srv       *httptest.Server
	state     string // the binding's state
	deleteBy  string
	approved  bool
	hash      string // what /data declares; "" is the map's own
	mp        datamap.Map
	events    []map[string]any // the change feed, served once from the cursor
	tenants   []string
	retiring  []string // organisations listed as retiring
	posted    []map[string]any
	badAuth   int
	forgetAll bool
	answerFor string // when set, the organisation a binding is answered for, whatever was asked
	// erasures are the erase runs listed as due (W11), until a report ends them; reports are what the agent sent
	erasures []map[string]any
	reports  []map[string]any
}

func newFakeMatura(t *testing.T, org uuid.UUID) *fakeMatura {
	t.Helper()
	m, err := loadManifest(projectsManifest, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, mp, err := pickMap(m, "")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeMatura{state: "retiring", deleteBy: "agent", approved: true, mp: mp, retiring: []string{org.String()}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeMatura) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id, secret, ok := r.BasicAuth(); !ok || id != "projects" || secret != "app-secret-w8" {
		f.badAuth++
		http.Error(w, `{"detail":"no"}`, http.StatusUnauthorized)
		return
	}
	enc := json.NewEncoder(w)
	path := strings.TrimPrefix(r.URL.Path, "/v1/apps/projects")
	switch {
	case path == "/changes":
		items := f.events
		if r.URL.Query().Get("cursor") == "7" {
			items = nil
		}
		_ = enc.Encode(map[string]any{"items": items, "next_cursor": 7, "has_more": false})
	case path == "/snapshot":
		_ = enc.Encode(map[string]any{"cursor": 3, "tenants": f.tenants})
	case path == "/data":
		hash := f.hash
		if hash == "" {
			hash = f.mp.Hash()
		}
		_ = enc.Encode(map[string]any{"services": []any{map[string]any{"service": "main", "hash": hash,
			"delete_by": f.deleteBy, "approved": f.approved, "map": f.mp}}})
	case path == "/bindings" && r.URL.Query().Get("state") == "retiring":
		items := []any{}
		for _, o := range f.retiring {
			items = append(items, map[string]any{"tenant_id": o, "service": "main", "state": "retiring"})
		}
		_ = enc.Encode(map[string]any{"items": items})
	case path == "/bindings/main" && r.Method == http.MethodGet:
		tenant := r.URL.Query().Get("tenant")
		if f.answerFor != "" {
			tenant = f.answerFor
		}
		_ = enc.Encode(map[string]any{"tenant_id": tenant, "service": "main", "state": f.state})
	case path == "/bindings/main:deleted" && r.Method == http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.posted = append(f.posted, body)
		if !f.forgetAll {
			f.state = "deleted"
		}
		_ = enc.Encode(map[string]any{"tenant_id": body["tenant"], "service": "main", "state": f.state})
	case path == "/data/erasures" && f.erasures != nil:
		_ = enc.Encode(map[string]any{"items": f.erasures})
	case strings.HasPrefix(path, "/data/erasures/") && strings.HasSuffix(path, ":report") && r.Method == http.MethodPost:
		var body struct {
			Report map[string]any `json:"report"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.reports = append(f.reports, body.Report)
		if body.Report["result"] == "erased" {
			f.erasures = []map[string]any{}
		}
		_ = enc.Encode(map[string]any{"id": strings.TrimSuffix(strings.TrimPrefix(path, "/data/erasures/"), ":report")})
	default:
		http.Error(w, `{"detail":"not found"}`, http.StatusNotFound)
	}
}

// agentWorld is a sample app: projects, each with a folder on disk, for two organisations.
type agentWorld struct {
	t          *testing.T
	orgA, orgB uuid.UUID
	app        *pgx.Conn
	deleteURL  string
	base       string // the disk: base/projects, base/tenants, base/outside
	fake       *fakeMatura
	state      string
}

func newAgentWorld(t *testing.T) *agentWorld {
	t.Helper()
	admin := os.Getenv("MATURA_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	su, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer su.Close(ctx)
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	db, role := "w8_agent_"+suffix, "w8_agent_"+suffix
	if _, err := su.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)")
		_, _ = c.Exec(context.Background(), "DROP ROLE IF EXISTS "+role)
	})
	u, _ := url.Parse(admin)
	u.Path = "/" + db
	ownerURL := u.String()
	u.User = url.UserPassword(role, "secret-pw-w8")
	w := &agentWorld{t: t, orgA: uuid.New(), orgB: uuid.New(), deleteURL: u.String(), base: t.TempDir(),
		state: t.TempDir()}
	if w.app, err = pgx.Connect(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.app.Close(context.Background()) })
	if _, err := w.app.Exec(ctx, `
CREATE TABLE schema_version (v int);
CREATE TABLE project (id uuid PRIMARY KEY, org_id uuid NOT NULL, folder text UNIQUE);
CREATE INDEX project_org ON project (org_id);
CREATE TABLE task (id uuid PRIMARY KEY, project_id uuid NOT NULL REFERENCES project(id), body text);
CREATE INDEX task_project ON task (project_id);
ALTER TABLE project ENABLE ROW LEVEL SECURITY; ALTER TABLE project FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON project USING (org_id = nullif(current_setting('app.tenant_id', true), '')::uuid);
INSERT INTO project VALUES (gen_random_uuid(), '`+w.orgA.String()+`', 'pa1'), (gen_random_uuid(), '`+w.orgA.String()+
		`', 'pa2'), (gen_random_uuid(), '`+w.orgA.String()+`', '..'), (gen_random_uuid(), '`+w.orgA.String()+
		`', 'a/b'), (gen_random_uuid(), '`+w.orgB.String()+`', 'pb1'), (gen_random_uuid(), '`+w.orgB.String()+`', 'pa1x');
INSERT INTO task SELECT gen_random_uuid(), id, 't' FROM project, generate_series(1, 3);
CREATE ROLE `+role+` LOGIN PASSWORD 'secret-pw-w8' NOSUPERUSER NOBYPASSRLS NOINHERIT;`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("W8_OWNER", ownerURL)
	code, grants, errs := runData(t, "grants", "--manifest", projectsManifest, "--role", role, "--purpose", "delete",
		"--from-database", "--database-url-env", "W8_OWNER")
	if code != 0 || !strings.Contains(grants, `"folder"`) {
		t.Fatalf("grants: %d %s %s", code, grants, errs)
	}
	var stmts []string
	for _, l := range strings.Split(grants, "\n") {
		if strings.HasPrefix(l, "GRANT") {
			stmts = append(stmts, l)
		}
	}
	if _, err := w.app.Exec(ctx, strings.Join(stmts, "\n")); err != nil {
		t.Fatalf("%v\n%s", err, grants)
	}
	for _, d := range []string{"projects/pa1", "projects/pa2/sub", "projects/pb1", "projects/pa1x", "projects/stranger",
		"tenants/" + w.orgA.String(), "tenants/" + w.orgB.String(), "outside"} {
		if err := os.MkdirAll(filepath.Join(w.base, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.base, d, "f.txt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// a link out of the root, in the place a row's value names
	if err := os.WriteFile(filepath.Join(w.base, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("W8_DB", w.deleteURL)
	t.Setenv("MATURA_CLIENT_SECRET", "app-secret-w8")
	w.fake = newFakeMatura(t, w.orgA)
	w.fake.tenants = []string{w.orgA.String(), w.orgB.String()}
	return w
}

func (w *agentWorld) exists(rel string) bool {
	_, err := os.Lstat(filepath.Join(w.base, rel))
	return err == nil
}

func (w *agentWorld) rows(org uuid.UUID) (n int) {
	_ = w.app.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM project WHERE org_id = $1) +
		(SELECT count(*) FROM task JOIN project p ON p.id = task.project_id WHERE p.org_id = $1)`, org).Scan(&n)
	return n
}

// agent runs `matura data agent` once and returns its exit status and what it printed.
func (w *agentWorld) agent(args ...string) (int, string, string) {
	w.t.Helper()
	base := []string{"agent", "--url", w.fake.srv.URL, "--app", "projects", "--database-url-env", "W8_DB",
		"--root", "projects=" + filepath.Join(w.base, "projects"), "--root", "tenants=" + filepath.Join(w.base, "tenants"),
		"--state-dir", w.state, "--pause", "0"}
	var out, errb bytes.Buffer
	code := run(append([]string{"data"}, append(base, args...)...), &out, &errb)
	return code, out.String(), errb.String()
}

func TestAgentDeletesFoldersAndRows(t *testing.T) {
	w := newAgentWorld(t)
	bBefore := w.rows(w.orgB)
	code, out, errs := w.agent("--once")
	if code != 0 {
		t.Fatalf("agent: %d\n%s\n%s", code, out, errs)
	}
	if w.rows(w.orgA) != 0 || w.rows(w.orgB) != bBefore {
		t.Fatalf("rows: A %d, B %d (was %d)", w.rows(w.orgA), w.rows(w.orgB), bBefore)
	}
	for _, gone := range []string{"projects/pa1", "projects/pa2", "tenants/" + w.orgA.String()} {
		if w.exists(gone) {
			t.Errorf("%s is still there", gone)
		}
	}
	// the other organisation's folders, a stranger's, and what lies outside the root, are untouched (a value of ".."
	// and "a/b" in A's rows named nothing)
	for _, stay := range []string{"projects/pb1/f.txt", "projects/pa1x/f.txt", "projects/stranger/f.txt",
		"tenants/" + w.orgB.String() + "/f.txt", "outside/f.txt", "secret.txt", "projects"} {
		if !w.exists(stay) {
			t.Errorf("%s was removed", stay)
		}
	}
	if len(w.fake.posted) != 1 {
		t.Fatalf("confirmations: %v", w.fake.posted)
	}
	p := w.fake.posted[0]
	rep, _ := p["report"].(map[string]any)
	counts, _ := rep["counts"].(map[string]any)
	if p["tenant"] != w.orgA.String() || rep["runner"] != "agent" || rep["map_hash"] != w.fake.mp.Hash() ||
		counts["public.project"] != 4.0 || counts["public.task"] != 12.0 || counts["files.projects"] != 2.0 ||
		counts["files.tenants"] != 1.0 {
		t.Fatalf("the report: %v", p)
	}
	// the address and the password never appear, nor does the app's secret
	for _, secret := range []string{"secret-pw-w8", w.deleteURL, "app-secret-w8"} {
		if strings.Contains(out+errs, secret) {
			t.Fatalf("a secret was printed: %q", secret)
		}
	}
	u, _ := url.Parse(w.deleteURL)
	if strings.Contains(out+errs, u.Host) {
		t.Fatal("the database host was printed")
	}
	// a repeated event or a restart: nothing is left, the engine is told again and says the same
	w.fake.state = "retiring"
	if code, out, errs = w.agent("--once"); code != 0 || len(w.fake.posted) != 2 || w.rows(w.orgB) != bBefore {
		t.Fatalf("again: %d\n%s\n%s", code, out, errs)
	}
}

func TestAgentRefusesWhatItShouldNotRun(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*agentWorld)
		args  []string
		want  int
	}{
		{"a hash that differs from the declared one", func(w *agentWorld) { w.fake.hash = "sha256:" + strings.Repeat("0", 64) }, nil, 1},
		{"an unapproved map", func(w *agentWorld) { w.fake.approved = false }, nil, 1},
		{"a map that is not the agent's", func(w *agentWorld) { w.fake.deleteBy = "matura" }, nil, 1},
		// listed as retiring by a stale answer, while the binding itself says ready: nothing to do, and nothing done
		{"a binding that is not retiring", func(w *agentWorld) { w.fake.state = "ready" }, nil, 0},
		{"a map that differs from the manifest", nil, []string{"--manifest", "testdata/data/notes.json"}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newAgentWorld(t)
			if c.setup != nil {
				c.setup(w)
			}
			if code, out, errs := w.agent(append([]string{"--once"}, c.args...)...); code != c.want {
				t.Fatalf("exit %d, want %d\n%s\n%s", code, c.want, out, errs)
			}
			w.untouched(t)
		})
	}
}

// untouched says that nothing of the organisations' was deleted, removed or confirmed.
func (w *agentWorld) untouched(t *testing.T) {
	t.Helper()
	if w.rows(w.orgA) != 16 || w.rows(w.orgB) != 8 || !w.exists("projects/pa1/f.txt") ||
		!w.exists("tenants/"+w.orgA.String()+"/f.txt") || len(w.fake.posted) != 0 {
		t.Fatalf("something was deleted or confirmed: A %d rows, B %d, posted %v", w.rows(w.orgA), w.rows(w.orgB),
			w.fake.posted)
	}
}

// A deletion longer than one turn of the engine, with no state directory and no other organisation to look at: the
// tables an earlier turn emptied are proven by that turn's counts, which the agent keeps in memory (review of W8).
func TestAgentProvesALongDeletionWithoutAStateDirectory(t *testing.T) {
	w := newAgentWorld(t)
	// tasks are under row-level security too, so a turn that finds them gone must be shown that the login saw them
	if _, err := w.app.Exec(context.Background(), `ALTER TABLE task ENABLE ROW LEVEL SECURITY;
		ALTER TABLE task FORCE ROW LEVEL SECURITY;
		CREATE POLICY own ON task USING (EXISTS (SELECT 1 FROM project p WHERE p.id = task.project_id))`); err != nil {
		t.Fatal(err)
	}
	w.fake.tenants = []string{w.orgA.String()} // nobody else to prove with
	bBefore := w.rows(w.orgB)
	var out, errb bytes.Buffer
	code := run([]string{"data", "agent", "--url", w.fake.srv.URL, "--app", "projects", "--database-url-env", "W8_DB",
		"--root", "projects=" + filepath.Join(w.base, "projects"), "--root", "tenants=" + filepath.Join(w.base, "tenants"),
		"--once", "--batch", "1", "--pause", "30ms", "--budget", "150ms"}, &out, &errb)
	if code != 0 || w.rows(w.orgA) != 0 || w.rows(w.orgB) != bBefore || len(w.fake.posted) != 1 {
		t.Fatalf("agent: %d, A %d rows, B %d (was %d), posted %d\n%s", code, w.rows(w.orgA), w.rows(w.orgB), bBefore,
			len(w.fake.posted), errb.String())
	}
	if !strings.Contains(errb.String(), "a turn of the engine ended") {
		t.Fatalf("the deletion took one turn; the test proves nothing:\n%s", errb.String())
	}
}

// A column of folder names that is not unique could hold, in a row of this organisation, the name of another
// organisation's folder: nothing is removed, no row is deleted, and the log says why.
func TestAgentRefusesFolderNamesThatAreNotUnique(t *testing.T) {
	w := newAgentWorld(t)
	if _, err := w.app.Exec(context.Background(), `ALTER TABLE project DROP CONSTRAINT project_folder_key;
		UPDATE project SET folder = 'pb1' WHERE folder = 'pa2'`); err != nil {
		t.Fatal(err)
	}
	code, out, errs := w.agent("--once")
	if code != 1 || !strings.Contains(errs, "column-not-unique") {
		t.Fatalf("agent: %d\n%s\n%s", code, out, errs)
	}
	w.untouched(t)
	if !w.exists("projects/pb1/f.txt") {
		t.Fatal("the other organisation's folder was removed")
	}
}

// maturad answers for another organisation than the one asked about: nothing is touched.
func TestAgentRefusesABindingOfAnotherOrganisation(t *testing.T) {
	w := newAgentWorld(t)
	w.fake.answerFor = w.orgB.String()
	code, out, errs := w.agent("--once")
	if code != 1 || !strings.Contains(errs, "mismatch") {
		t.Fatalf("agent: %d\n%s\n%s", code, out, errs)
	}
	w.untouched(t)
}

// A root the agent was not told the place of stops the run before it connects or removes anything.
func TestAgentNeedsEveryDeclaredRoot(t *testing.T) {
	w := newAgentWorld(t)
	var out, errb bytes.Buffer
	code := run([]string{"data", "agent", "--url", w.fake.srv.URL, "--app", "projects", "--database-url-env", "W8_DB",
		"--root", "projects=" + filepath.Join(w.base, "projects"), "--once", "--pause", "0"}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "root-missing") {
		t.Fatalf("exit %d\n%s", code, errb.String())
	}
	w.untouched(t)
}

func TestAgentDryRunChangesNothing(t *testing.T) {
	w := newAgentWorld(t)
	code, out, errs := w.agent("--once", "--dry-run")
	if code != 0 || !strings.Contains(out, "dry run of a delete") || !strings.Contains(out, "result: counted") ||
		!strings.Contains(out, "files projects:") {
		t.Fatalf("dry run: %d\n%s\n%s", code, out, errs)
	}
	w.untouched(t)
}

// Rows that cannot be deleted leave the folders' names in place: the agent stops before the rows, and tries again.
func TestAgentStopsWhenAFolderCannotBeRemoved(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes anything")
	}
	w := newAgentWorld(t)
	locked := filepath.Join(w.base, "projects/pa2")
	if err := os.Chmod(locked+"/sub", 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked+"/sub", 0o755)
	if err := os.WriteFile(filepath.Join(locked, "sub", "x"), nil, 0o600); err == nil {
		t.Skip("the disk does not enforce permissions")
	}
	code, out, errs := w.agent("--once")
	if code != 1 || w.rows(w.orgA) != 16 || len(w.fake.posted) != 0 {
		t.Fatalf("agent: %d, %d rows\n%s\n%s", code, w.rows(w.orgA), out, errs)
	}
	if !strings.Contains(errs, "remove-failed") {
		t.Fatalf("the log does not say why:\n%s", errs)
	}
}

// The change feed names an organisation; the agent asks maturad what is the case, reads the cursor from its state
// directory after a restart, and queues nothing for events that are none of its business.
func TestAgentFeedAndCatchUp(t *testing.T) {
	org := uuid.New()
	other := uuid.New()
	f := newFakeMatura(t, org)
	f.events = []map[string]any{
		{"type": "matura.membership.added", "tenantid": other.String()},
		{"type": "matura.tenant.deleting", "tenantid": org.String()},
		{"type": "matura.binding.retiring", "tenantid": org.String()},
		{"type": "matura.tenant.deleting", "tenantid": "not-an-id"},
	}
	f.retiring = []string{other.String()}
	state := t.TempDir()
	t.Setenv("DATABASE_URL", "postgres://nobody@127.0.0.1:1/none")
	o := agentOpts{base: f.srv.URL, app: "projects", clientID: "projects", secret: "app-secret-w8", stateDir: state,
		catchUp: 3600e9, interval: 30e9, dbURL: func() (string, error) { return "x", nil }}
	a, err := newAgent(o, slogDiscard())
	if err != nil {
		t.Fatal(err)
	}
	cursor := a.readFeed(context.Background(), "")
	if cursor != "7" || a.pendingCount() != 1 {
		t.Fatalf("after the feed: cursor %q, pending %d", cursor, a.pendingCount())
	}
	if _, ok := a.pending[org]; !ok {
		t.Fatal("the organisation was not queued")
	}
	// a restart resumes at the saved cursor
	b, _ := newAgent(o, slogDiscard())
	if got := b.loadCursor(); got != "7" {
		t.Fatalf("the saved cursor: %q", got)
	}
	// catching up queues the retiring bindings of the service
	a.catchUpNow(context.Background())
	if a.pendingCount() != 2 {
		t.Fatalf("after catching up: %d", a.pendingCount())
	}
	// the same event twice queues once
	a.enqueue(org, "event")
	if a.pendingCount() != 2 {
		t.Fatal("queued twice")
	}
}

func TestAgentNeedsItsSettings(t *testing.T) {
	for _, c := range []struct {
		name, secret string
		args         []string
	}{
		{"no app", "s", nil},
		{"no secret", "", []string{"--app", "x"}},
		{"a login that is not for deleting", "s", []string{"--app", "x", "--login", "check"}},
		{"an organisation that is no id", "s", []string{"--app", "x", "--prove-with", "nope"}},
		{"a root with no place", "s", []string{"--app", "x", "--root", "projects"}},
		{"no database address", "s", []string{"--app", "x", "--database-url-env", "W8_NO_URL"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("MATURA_APP", "")
			t.Setenv("MATURA_APP_SECRET", "")
			t.Setenv("MATURA_CLIENT_SECRET", c.secret)
			t.Setenv("W8_NO_URL", "")
			t.Setenv("DATABASE_URL", "postgres://x@127.0.0.1:1/x")
			var out, errb bytes.Buffer
			if code := run(append([]string{"data", "agent"}, c.args...), &out, &errb); code != 2 {
				t.Fatalf("exit %d\n%s", code, errb.String())
			}
		})
	}
}

func TestAgentReadsTheAppsOwnSecret(t *testing.T) {
	for _, c := range []struct{ own, client, want string }{
		{"own", "the sign-in client's", "own"}, {"", "older name", "older name"}, {"own", "", "own"}, {"", "", ""},
	} {
		t.Setenv("MATURA_APP_SECRET", c.own)
		t.Setenv("MATURA_CLIENT_SECRET", c.client)
		if got := appSecret(); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

func slogDiscard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
