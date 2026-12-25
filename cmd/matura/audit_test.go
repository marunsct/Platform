// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

var auditStart = time.Date(2026, 12, 1, 0, 0, 0, 123456000, time.UTC)

// chainOf is a log of n events, a minute apart. tenant uuid.Nil is the installation's.
func chainOf(t *testing.T, tenant uuid.UUID, n int) []store.AuditEvent {
	t.Helper()
	out := make([]store.AuditEvent, n)
	for i := range out {
		who := uuid.New()
		out[i] = store.AuditEvent{ID: int64(i + 7), Seq: int64(i + 1), Time: auditStart.Add(time.Duration(i) * time.Minute),
			Actor:  store.AuditActor{Kind: "user", ID: &who, Email: "ana@acme.test"},
			Action: "membership.added", Target: "tenants/x", IP: "192.0.2.1", UserAgent: "<agent> & co",
			Data: json.RawMessage(fmt.Sprintf(`{"i":%d,"text":"é <b> \u2028"}`, i))}
		if tenant != uuid.Nil {
			out[i].TenantID = &tenant
		}
	}
	relink(t, out, 0)
	return out
}

// relink computes the links and hashes from an event on, as someone who rewrites the log does.
func relink(t *testing.T, events []store.AuditEvent, from int) {
	t.Helper()
	for i := from; i < len(events); i++ {
		events[i].PrevHash = noHash
		if i > 0 {
			events[i].PrevHash = events[i-1].Hash
		}
		h, err := events[i].ComputeHash()
		if err != nil {
			t.Fatal(err)
		}
		events[i].Hash = h
	}
}

// ndjson is events as the export and the sinks write them.
func ndjson(t *testing.T, events ...store.AuditEvent) string {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, e := range events {
		if err := enc.Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	return b.String()
}

func headLine(at time.Time, e store.AuditEvent) string {
	log := installationLog
	if e.TenantID != nil {
		log = e.TenantID.String()
	}
	return fmt.Sprintf("%s %s %d %s\n", at.UTC().Format(time.RFC3339), log, e.Seq, e.Hash)
}

// verifies runs matura audit verify and checks its exit status and what it says.
func verifies(t *testing.T, want int, says []string, args ...string) string {
	t.Helper()
	code, out, errs := runMatura(append([]string{"audit", "verify"}, args...)...)
	if code != want {
		t.Fatalf("exit %d, want %d\n%s%s", code, want, out, errs)
	}
	for _, s := range says {
		if !strings.Contains(out+errs, s) {
			t.Fatalf("lacks %q:\n%s%s", s, out, errs)
		}
	}
	return out
}

const provesLittle = "It cannot show that the database was not rewritten before"

func TestAuditVerifyHolds(t *testing.T) {
	acme := uuid.New()
	a, b := chainOf(t, acme, 1000), chainOf(t, uuid.Nil, 1000)
	var mixed []store.AuditEvent
	for i := range a {
		mixed = append(mixed, a[i], b[i])
	}
	file := writeFile(t, "a.ndjson", ndjson(t, mixed...))
	verifies(t, 0, []string{acme.String() + "  events 1 to 1,000  holds", "installation  events 1 to 1,000  holds", provesLittle}, file)

	// batches as a sink's receiver stores them, one delivered twice, in files read in order
	one, two := writeFile(t, "1", ndjson(t, a[:200]...)), writeFile(t, "2", ndjson(t, a[100:]...))
	verifies(t, 0, []string{"100 delivered more than once"}, one, two)
	var got struct {
		Holds bool
		Logs  []auditLog
	}
	if err := json.Unmarshal([]byte(verifies(t, 0, nil, one, two, "--json")), &got); err != nil || !got.Holds || len(got.Logs) != 1 ||
		got.Logs[0].Events != 1000 || got.Logs[0].Repeated != 100 || !got.Logs[0].Holds {
		t.Fatalf("%v %+v", err, got)
	}
	verifies(t, 3, []string{"event 101 comes after event 1,000"}, two, writeFile(t, "3", ndjson(t, a[100:]...)))

	var stdout, stderr bytes.Buffer
	if code := auditCmd([]string{"verify", "-"}, strings.NewReader(ndjson(t, a...)), &stdout, &stderr); code != 0 {
		t.Fatalf("standard input: %d %s", code, stderr.String())
	}
}

func TestAuditVerifyFindsEach(t *testing.T) {
	whole := chainOf(t, uuid.New(), 30)
	change := func(fn func(e []store.AuditEvent) []store.AuditEvent) string {
		return ndjson(t, fn(slices.Clone(whole))...)
	}
	forged := func(fn func(e *store.AuditEvent)) string {
		return change(func(e []store.AuditEvent) []store.AuditEvent { fn(&e[9]); return e })
	}
	other := uuid.New()
	for name, c := range map[string]struct{ content, says string }{
		"action":       {forged(func(e *store.AuditEvent) { e.Action = "x" }), "event 10: its hash is not what its fields give"},
		"target":       {forged(func(e *store.AuditEvent) { e.Target = "x" }), "event 10: its hash"},
		"time":         {forged(func(e *store.AuditEvent) { e.Time = e.Time.Add(time.Microsecond) }), "event 10: its hash"},
		"actor":        {forged(func(e *store.AuditEvent) { e.Actor.ID = &other }), "event 10: its hash"},
		"on behalf of": {forged(func(e *store.AuditEvent) { e.Actor.OnBehalfOf = &other }), "event 10: its hash"},
		"via":          {forged(func(e *store.AuditEvent) { e.Actor.Via = &store.Via{Kind: "assistant"} }), "event 10: its hash"},
		"data":         {forged(func(e *store.AuditEvent) { e.Data = json.RawMessage(`{"i":10}`) }), "event 10: its hash"},
		"hash":         {forged(func(e *store.AuditEvent) { e.Hash = noHash }), "event 10: its hash"},
		"link":         {forged(func(e *store.AuditEvent) { e.PrevHash = noHash }), "event 10 does not follow 9"},
		"missing": {change(func(e []store.AuditEvent) []store.AuditEvent { return slices.Delete(e, 9, 10) }),
			"event 10 is missing"},
		"several missing": {change(func(e []store.AuditEvent) []store.AuditEvent { return slices.Delete(e, 9, 12) }),
			"events 10 to 12 are missing"},
		"swapped": {change(func(e []store.AuditEvent) []store.AuditEvent { e[9], e[10] = e[10], e[9]; return e }),
			"event 10 is missing"},
		"twice": {change(func(e []store.AuditEvent) []store.AuditEvent {
			again := e[9]
			again.Action = "x"
			again.Hash, _ = again.ComputeHash()
			return slices.Insert(e, 10, again)
		}), "event 10 is there twice, with different hashes"},
		"first": {change(func(e []store.AuditEvent) []store.AuditEvent {
			e[0].PrevHash = e[3].Hash
			e[0].Hash, _ = e[0].ComputeHash()
			return e
		}), "event 1 does not start the log"},
		"cut": {strings.TrimSuffix(ndjson(t, whole...), "}\n"), "the file ends in the middle of an event"},
	} {
		t.Run(name, func(t *testing.T) {
			verifies(t, 3, []string{c.says}, writeFile(t, "f", c.content))
			if out := verifies(t, 3, nil, writeFile(t, "f", c.content), "--json"); !strings.Contains(out, `"holds": false`) {
				t.Fatal(out)
			}
		})
	}
}

// TestAuditVerifyRefusesOtherFiles: what is no export, and what no hash covers, is not passed over.
func TestAuditVerifyRefusesOtherFiles(t *testing.T) {
	line := ndjson(t, chainOf(t, uuid.Nil, 1)...)
	for name, c := range map[string]struct{ content, says string }{
		"empty":         {"", "no audit events"},
		"text":          {"hello\n", "line 1: is not an audit event"},
		"another file":  {line + `{"seq": 2}` + "\n", "line 2: is not an audit event"},
		"added field":   {strings.Replace(line, `{"id"`, `{"note":"x","id"`, 1), `has the field "note"`},
		"added inside":  {strings.Replace(line, `"kind"`, `"note":"x","kind"`, 1), `has the field "note"`},
		"other case":    {strings.Replace(line, `"action"`, `"ACTION":"x","action"`, 1), `has the field "ACTION"`},
		"field twice":   {strings.Replace(line, `"action"`, `"action":"x","action"`, 1), `has the field "action" twice`},
		"twice in data": {strings.Replace(line, `"data":{`, `"data":{"i":5,`, 1), `has the field "i" twice`},
		"long line":     {strings.Repeat("x", maxAuditLine+2) + "\n", "longer than 8 MiB"},
	} {
		t.Run(name, func(t *testing.T) { verifies(t, 1, []string{c.says}, writeFile(t, "f", c.content)) })
	}
	verifies(t, 1, nil, filepath.Join(t.TempDir(), "none"))
	verifies(t, 2, nil)
	verifies(t, 2, []string{"only one"}, "-", "--heads", "-")
	good := writeFile(t, "good", line)
	verifies(t, 1, []string{"holds no heads"}, good, "--heads", writeFile(t, "h", "\n"))
	verifies(t, 1, []string{"line 1: is not a head"}, good, "--heads", writeFile(t, "h", "2026-12-01 x 5\n"))

	many := chainOf(t, uuid.New(), 1)[0]
	var b strings.Builder
	for range maxAuditChains + 1 {
		id := uuid.New()
		many.TenantID = &id
		many.Hash, _ = many.ComputeHash()
		b.WriteString(ndjson(t, many))
	}
	verifies(t, 1, []string{"more than 10,000 logs"}, writeFile(t, "many", b.String()))
}

// TestAuditFieldsAreKnown: a field added to the export must be added to what the command knows.
func TestAuditFieldsAreKnown(t *testing.T) {
	names := func(v any) (out []string) {
		typ := reflect.TypeOf(v)
		for i := range typ.NumField() {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			out = append(out, name)
		}
		return out
	}
	for path, v := range map[string]any{"": store.AuditEvent{}, "actor": store.AuditActor{}, "actor.via": store.Via{}} {
		if got := names(v); !slices.Equal(got, auditFields[path]) {
			t.Errorf("%q: the export has %v, the command knows %v", path, got, auditFields[path])
		}
	}
}

func TestAuditVerifyRedacted(t *testing.T) {
	events := chainOf(t, uuid.New(), 30)
	events[9].Actor.Email = "deleted-user-0123456789ab"
	verifies(t, 3, []string{"event 10: its hash"}, writeFile(t, "f", ndjson(t, events...)))
	events[9].Redacted = true
	verifies(t, 0, []string{"holds", "1 shown with a pseudonym, checked by their links only"}, writeFile(t, "f", ndjson(t, events...)))
	events[9].PrevHash = noHash
	verifies(t, 3, []string{"event 10 does not follow 9"}, writeFile(t, "f", ndjson(t, events...)))
}

func TestAuditVerifyRewrittenChain(t *testing.T) {
	before := chainOf(t, uuid.New(), 100)
	after := slices.Clone(before)
	after[49].Action = "nothing.happened"
	relink(t, after, 49)
	file, older := writeFile(t, "after", ndjson(t, after...)), writeFile(t, "before", ndjson(t, before...))
	// The hashes have no secret in them: whoever can write the database can write a log that holds by itself. This is the
	// limit of a check without something kept elsewhere, and the command says so.
	verifies(t, 0, []string{"holds", provesLittle}, file)

	at := func(seq int) string { return headLine(before[seq-1].Time, before[seq-1]) }
	early, late := writeFile(t, "early", at(40)), writeFile(t, "late", at(40)+at(60))
	verifies(t, 3, []string{"head recorded on 2026-12-01T00:59:00Z at 60 says " + before[59].Hash[:8] + "…, the file has " +
		after[59].Hash[:8] + "…: the log was changed after that head was taken"}, file, "--heads", late)
	out := verifies(t, 0, []string{"heads: 1 agree", "compared up to event 40"}, file, "--heads", early)
	if strings.Contains(out, provesLittle) {
		t.Fatal(out)
	}
	verifies(t, 3, []string{"event 50 is " + before[49].Hash[:8]}, file, "--against", older)
	verifies(t, 0, []string{"older copy: 100 agree"}, older, "--against", older)
	verifies(t, 0, []string{"heads: 2 agree"}, "--heads", late, older)

	// an older copy that was changed proves nothing
	bad := slices.Clone(before)
	bad[5].Target = "x"
	verifies(t, 3, []string{"The older copy itself does not hold"}, older, "--against", writeFile(t, "bad", ndjson(t, bad...)))
	// nor does one, or a head, of another log: that is no success
	other := chainOf(t, uuid.New(), 3)
	verifies(t, 1, []string{"nothing was compared", "1 logs in the older copy"}, file, "--against", writeFile(t, "o", ndjson(t, other...)))
	verifies(t, 1, []string{"nothing was compared"}, file, "--heads", writeFile(t, "o", headLine(auditStart, other[2])))
}

// TestAuditVerifyRemovedEnd: a log whose last events were taken away holds by itself as well.
func TestAuditVerifyRemovedEnd(t *testing.T) {
	before := chainOf(t, uuid.New(), 100)
	short := writeFile(t, "short", ndjson(t, before[:80]...))
	head := writeFile(t, "head", headLine(before[59].Time, before[59])+headLine(before[89].Time, before[89]))
	// an export from before the last head is no fault
	verifies(t, 0, []string{"heads: 1 agree, 1 after this file"}, short, "--heads", head)
	verifies(t, 3, []string{"the file ends at event 80 and the older copy at 100"}, short, "--against",
		writeFile(t, "older", ndjson(t, before...)))
	// one that goes on after it, without its event, is
	went := append(slices.Clone(before[:80]), before[80])
	went[80].Time = before[89].Time.Add(time.Hour)
	relink(t, went, 80)
	verifies(t, 3, []string{"event 90 is missing: a head recorded on"}, writeFile(t, "went", ndjson(t, went...)), "--heads", head)
}

// TestAuditVerifyHeadsAndPseudonyms: the hash of an event with a pseudonym cannot be computed, so whoever rewrites the
// log can hang other events in front of it. A head behind it does not speak for those, and the command must not say so.
func TestAuditVerifyHeadsAndPseudonyms(t *testing.T) {
	before := chainOf(t, uuid.New(), 100)
	after := slices.Clone(before)
	after[69].Redacted = true
	after[49].Action = "nothing.happened"
	relink(t, after[:69], 49)
	after[69].PrevHash = after[68].Hash
	file := writeFile(t, "after", ndjson(t, after...))
	head := func(seqs ...int) string {
		var b strings.Builder
		for _, s := range seqs {
			b.WriteString(headLine(before[s-1].Time, before[s-1]))
		}
		return writeFile(t, "heads", b.String())
	}
	verifies(t, 0, []string{"heads: 1 agree", "69 events before that are not proven"}, file, "--heads", head(80))
	verifies(t, 0, []string{"heads: 2 agree", "29 events before that are not proven"}, file, "--heads", head(40, 80))
	verifies(t, 3, []string{"head recorded on"}, file, "--heads", head(60, 80))
	verifies(t, 3, []string{"event 50 is"}, file, "--against", writeFile(t, "before", ndjson(t, before...)))
}

func TestAuditVerifyStartsAfterRetention(t *testing.T) {
	events := chainOf(t, uuid.New(), 500)
	file := writeFile(t, "f", ndjson(t, events[399:]...))
	verifies(t, 0, []string{"events 400 to 500  holds", "starts at 400", provesLittle}, file)
	heads := func(seqs ...int) string {
		var b strings.Builder
		for _, s := range seqs {
			b.WriteString(headLine(events[s-1].Time, events[s-1]))
		}
		return writeFile(t, "h", b.String())
	}
	verifies(t, 0, []string{"heads: 2 agree, 1 not covered (before this file)", "compared up to event 450"}, file,
		"--heads", heads(300, 399, 450))
	// the hash of the event just before is known from the first one: that is agreement, but proves no event here
	verifies(t, 0, []string{"heads: 1 agree", provesLittle}, file, "--heads", heads(399))
	verifies(t, 1, []string{"nothing was compared"}, file, "--heads", heads(300))
	verifies(t, 0, []string{"older copy: 52 agree, 398 not covered (before this file)"}, file, "--against",
		writeFile(t, "o", ndjson(t, events[:450]...)))
}

// --- against maturad ------------------------------------------------------------------------------------------------

// auditInstallation is maturad on a test database, with its store and a superuser's connection to it.
type auditInstallation struct {
	t   *testing.T
	st  *store.Store
	url string
	su  *pgx.Conn
}

func newAuditInstallation(t *testing.T) *auditInstallation {
	t.Helper()
	pool := testdb.New(t)
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	srv := httptest.NewServer(api.New(st, api.DevAuthenticator{}, secrets.NewRing(local),
		slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	t.Cleanup(srv.Close)
	admin, err := url.Parse(os.Getenv("MATURA_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	admin.Path = "/" + pool.Config().ConnConfig.Database
	su, err := pgx.Connect(context.Background(), admin.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = su.Close(context.Background()) })
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "")
	return &auditInstallation{t: t, st: st, url: srv.URL, su: su}
}

// ask is a request as user, an operator or not.
func (i *auditInstallation) ask(user uuid.UUID, operator bool, method, path, body string) string {
	i.t.Helper()
	req, _ := http.NewRequest(method, i.url+path, strings.NewReader(body))
	req.Header.Set("X-Matura-Dev-User", user.String())
	if operator {
		req.Header.Set("X-Matura-Dev-Operator", "true")
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		i.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode/100 != 2 {
		i.t.Fatalf("%s %s: %d %s %v", method, path, res.StatusCode, raw, err)
	}
	return string(raw)
}

func (i *auditInstallation) tenant(owner uuid.UUID, slug string) uuid.UUID {
	i.t.Helper()
	var made struct{ ID uuid.UUID }
	if err := json.Unmarshal([]byte(i.ask(owner, false, "POST", "/v1/tenants", `{"slug":"`+slug+`","name":"`+slug+`"}`)), &made); err != nil {
		i.t.Fatal(err)
	}
	return made.ID
}

func TestAuditHeadPrintsWhatVerifyReads(t *testing.T) {
	i := newAuditInstallation(t)
	owner, op := uuid.New(), uuid.New()
	acme := i.tenant(owner, "acme")
	globex := i.tenant(owner, "globex")
	i.ask(op, true, "PUT", "/admin/v1/plans/small", `{"name":"Small"}`) // an event of the installation's
	t.Setenv("MATURA_DEV_USER", op.String())
	heads := func(want int, args ...string) string {
		t.Helper()
		code, out, errs := runMatura(append([]string{"audit", "head"}, args...)...)
		if code != want {
			t.Fatalf("%v: exit %d, want %d\n%s%s", args, code, want, out, errs)
		}
		return out + errs
	}
	all := heads(0, "--all")
	if lines := strings.Split(strings.TrimSpace(all), "\n"); len(lines) != 3 || !strings.Contains(lines[0], " installation ") ||
		!strings.Contains(all, " "+acme.String()+" ") || !strings.Contains(all, " "+globex.String()+" ") {
		t.Fatal(all)
	}
	if one := heads(0, "--tenant", "acme"); strings.Fields(one)[1] != acme.String() ||
		strings.Fields(one)[3] != strings.Fields(heads(0, "--tenant", acme.String()))[3] {
		t.Fatal(one)
	}
	heads(1, "--tenant", "acm")
	heads(1, "--tenant", uuid.NewString())
	heads(2)
	heads(2, "--all", "--installation")

	kept := writeFile(t, "heads", all)
	i.ask(owner, false, "PATCH", "/v1/tenants/"+acme.String(), `{"name":"Acme 2"}`)
	export := i.ask(owner, false, "GET", "/v1/tenants/"+acme.String()+"/audit/export", "")
	verifies(t, 0, []string{"heads: 1 agree", "2 logs in the file of heads are not in these files"}, writeFile(t, "acme", export), "--heads", kept)
	verifies(t, 0, []string{"installation", "heads: 1 agree"},
		writeFile(t, "inst", i.ask(op, true, "GET", "/admin/v1/audit/export", "")), "--heads", kept)

	// a break maturad knows of is said, and the head is kept all the same
	if _, err := i.su.Exec(context.Background(), `UPDATE audit_event SET target = 'x' WHERE tenant_id = $1 AND seq = 1`, acme); err != nil {
		t.Fatal(err)
	}
	if out := heads(3, "--tenant", "acme"); !strings.Contains(out, "finds the log broken at event 1") || !strings.Contains(out, acme.String()+" ") {
		t.Fatal(out)
	}
}

// TestAuditHeadAsAnAdmin: someone who is no operator is sent to their own organisation, and nothing they ask is refused
// and recorded.
func TestAuditHeadAsAnAdmin(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	id := uuid.New()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		switch r.URL.Path {
		case "/v1/me":
			_, _ = io.WriteString(w, `{"operator": false}`)
		case "/v1/tenants":
			if r.URL.Query().Get("cursor") == "" {
				_, _ = fmt.Fprintf(w, `{"items": [{"id": %q, "slug": "a"}], "next_cursor": "n"}`, uuid.New())
				return
			}
			_, _ = fmt.Fprintf(w, `{"items": [{"id": %q, "slug": "acme"}]}`, id)
		case "/v1/tenants/" + id.String() + "/audit:verify":
			_, _ = fmt.Fprintf(w, `{"ok": true, "head_seq": 5, "head_hash": %q}`, hash)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer srv.Close()
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "a-person's")
	if code, out, errs := runMatura("audit", "head", "--tenant", "acme"); code != 0 || !strings.HasSuffix(out, " "+id.String()+" 5 "+hash+"\n") {
		t.Fatalf("%d %s%s", code, out, errs)
	}
	if code, _, errs := runMatura("audit", "head", "--all"); code != 1 || !strings.Contains(errs, "only an operator") {
		t.Fatalf("%d %s", code, errs)
	}
	for _, p := range asked {
		if strings.HasPrefix(p, "/admin/") {
			t.Errorf("asked %s", p)
		}
	}
	// an operator token is nobody's account
	asked = nil
	t.Setenv("MATURA_TOKEN", store.OperatorTokenPrefix+"x")
	runMatura("audit", "head", "--installation")
	if !slices.Equal(asked, []string{"/admin/v1/audit:verify"}) {
		t.Errorf("asked %v", asked)
	}
}

// oddNumbers are spellings that PostgreSQL's jsonb gives back in another way, or that lie at the edges of what the
// canonical form writes.
var oddNumbers = []string{"1e6", "1E+6", "1000000.0", "1234567.0", "-1e6", "-0.0", "-0", "0.0", "-1e-400", "1.50", "1e18", "1e19", "1e21",
	"1e300", "5e-324", "1e-7", "0.000001", "123456789.125", "9007199254740993", "9223372036854775807", "-9223372036854775808",
	"9223372036854775808", "9223372036854775807.0", "-9223372036854775808.0", "0.1000000000000000000001"}

// TestAuditVerifyReadsAServerExport: maturad's check and the one outside must say the same of whatever maturad writes. (A
// sink is sent the same lines.)
func TestAuditVerifyReadsAServerExport(t *testing.T) {
	i := newAuditInstallation(t)
	ctx, op := context.Background(), store.Scope{Operator: true}
	owner := uuid.New()
	acme := i.tenant(owner, "acme")
	agent, person := uuid.New(), uuid.New()
	record := func(tenant uuid.UUID, a store.Actor, target string, data any) {
		t.Helper()
		if err := i.st.RecordAudit(store.WithActor(ctx, a), op, tenant, "test.event", target, data); err != nil {
			t.Fatalf("%s: %v", target, err)
		}
	}
	for _, tenant := range []uuid.UUID{acme, uuid.Nil} {
		for _, n := range oddNumbers {
			record(tenant, store.Actor{}, n, map[string]any{"n": json.RawMessage(n), "in": []any{map[string]any{"n": json.RawMessage(n)}}})
		}
		for _, f := range []float64{1e6, 1e18, 1e21, 0.1, 1.0 / 3} {
			record(tenant, store.Actor{}, "float", map[string]any{"n": f})
		}
		record(tenant, store.Actor{}, "nothing", nil)
		record(tenant, store.Actor{}, "list", []any{nil, true, "x"})
		record(tenant, store.Actor{}, "keys", json.RawMessage(`{"b":1,"a":2,"b":3,"é":"","":0,"A":{}}`))
		record(tenant, store.Actor{}, "text <&> \u2028 é 😀 \"\\ \t", map[string]any{"text": "<script>&\u2028\u2029\x7f\ufffd", "s": json.RawMessage(`"\ud800 \/ \u0041"`)})
		record(tenant, store.Actor{Kind: "user", ID: person, Email: "ana@acme.test", IP: "2001:db8::1", RequestID: "r",
			UserAgent: strings.Repeat("é", 400)}, strings.Repeat("é", 400), map[string]any{"text": strings.Repeat("x", 70<<10)})
		record(tenant, store.Actor{Kind: "agent", ID: agent, OnBehalfOf: person}, "delegated", nil)
		record(tenant, store.Actor{Kind: "user", ID: person, Via: &store.Via{Kind: store.ViaAssistant, Conversation: "c"}}, "via", nil)
	}
	// labels of a server are kept as an operator wrote them
	i.ask(owner, true, "POST", "/admin/v1/db-servers", `{"name":"pg","host":"db.example.test","port":5432,"admin_user":"m",
		"admin_password":"p","sslmode":"disable","labels":{"weight":1000000.0,"other":2.5e7,"zero":-0.0}}`)

	exports := map[uuid.UUID]string{
		acme:     i.ask(owner, false, "GET", "/v1/tenants/"+acme.String()+"/audit/export", ""),
		uuid.Nil: i.ask(owner, true, "GET", "/admin/v1/audit/export", ""),
	}
	for tenant, export := range exports {
		v, err := i.st.VerifyAudit(ctx, op, tenant)
		if err != nil || !v.OK {
			t.Fatalf("maturad's own check: %+v %+v %v", v, v.FirstBreak, err)
		}
		file := writeFile(t, "export", export)
		verifies(t, 0, []string{fmt.Sprintf("events 1 to %d  holds", v.HeadSeq)}, file)
	}

	// a person's account is erased: the export shows their pseudonym, which the stored hash is not of
	if _, err := i.su.Exec(ctx, `INSERT INTO audit_redaction (user_id, pseudonym, email_hash)
		VALUES ($1, $2, sha256('ana@acme.test'))`, person, store.Pseudonym(person)); err != nil {
		t.Fatal(err)
	}
	hidden := i.ask(owner, false, "GET", "/v1/tenants/"+acme.String()+"/audit/export", "")
	if strings.Contains(hidden, "ana@acme.test") {
		t.Fatal("the export names the erased person")
	}
	verifies(t, 0, []string{"holds", "1 shown with a pseudonym", "agree"}, writeFile(t, "hidden", hidden),
		"--against", writeFile(t, "older", exports[acme]))

	// what an earlier maturad wrote with the hash of 1e+06 and the database keeps as 1000000: both say the same
	if _, err := i.su.Exec(ctx, `UPDATE audit_event SET hash = sha256('1e+06') WHERE tenant_id = $1 AND target = '1e6'`, acme); err != nil {
		t.Fatal(err)
	}
	v, err := i.st.VerifyAudit(ctx, op, acme)
	if err != nil || v.FirstBreak == nil {
		t.Fatalf("%+v %v", v, err)
	}
	verifies(t, 3, []string{fmt.Sprintf("event %d: its hash", v.FirstBreak.Seq)},
		writeFile(t, "export", i.ask(owner, false, "GET", "/v1/tenants/"+acme.String()+"/audit/export", "")))
}
