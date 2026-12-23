// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/conformance/evidence"
)

// deleting is what the test app does for tenant.deleting: it removes the organisation's records, then says so with
// :deleted, the way a real app would, with the mistakes the leaks ask for. The caller holds a.mu.
func (a *notesApp) deleting(tenant string) {
	if a.leak.deletingIgnored {
		return
	}
	keep := func(owner string) bool { return owner != tenant && !a.leak.deletingWipesAll }
	a.notes = slices.DeleteFunc(a.notes, func(n note) bool { return !keep(n.TenantID) })
	a.projects = slices.DeleteFunc(a.projects, func(p project) bool { return !keep(p.TenantID) })
	a.tasks = slices.DeleteFunc(a.tasks, func(x task) bool { return !keep(x.TenantID) })
	if a.leak.refusesDeleting {
		a.suspended[tenant] = true
	}
	if a.leak.deletedSilent || a.maturaURL == "" {
		return
	}
	body := []byte(`{}`)
	if a.leak.deletedReportsRow {
		body = []byte(`{"report": {"counts": {"notes": 3}}}`)
	}
	go func() {
		req, _ := http.NewRequest(http.MethodPost, a.maturaURL+"/v1/apps/"+a.slug+"/placements/"+tenant+":deleted",
			bytes.NewReader(body))
		req.SetBasicAuth(a.audience, "conformance-secret")
		req.Header.Set("Content-Type", "application/json")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
}

func runDeletion(t *testing.T, leak leaks, manifest string, deletion bool) (Report, *notesApp) {
	t.Helper()
	iss, err := StartIssuer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = iss.Close() })
	m, err := ParseManifest([]byte(manifest))
	if err != nil {
		t.Fatal(err)
	}
	secret := GenerateSecret()
	app := newNotesApp(iss.URL(), m.Audience(), secret, leak)
	app.maturaURL, app.slug = iss.Base(), m.Slug
	srv := httptest.NewServer(app.routes())
	t.Cleanup(srv.Close)
	c, err := New(Config{App: srv.URL, Manifest: m, Issuer: iss, WebhookSecret: secret, Deletion: deletion,
		DeletionWait: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return c.Run(context.Background()), app
}

func status(rep Report, id string) string {
	for _, c := range rep.Checks {
		if c.ID == id {
			return c.Status
		}
	}
	return "missing"
}

// withService adds a service to a manifest, so that Matura would ask for :deleted.
func withService(manifest string) string {
	return strings.Replace(manifest, `"slug": "notes",`, `"slug": "notes", "services": [{"name": "db", "kind": "postgres"}],`, 1)
}

func TestDeletionIsOptIn(t *testing.T) {
	rep, app := runDeletion(t, leaks{}, withService(notesManifest), false)
	for _, c := range rep.Checks {
		if strings.HasPrefix(c.ID, "deletion/") {
			t.Fatalf("deletion off, but %s is in the report", c.ID)
		}
	}
	if slices.Contains(app.events, "matura.tenant.deleting") {
		t.Fatal("tenant.deleting was sent although the probe is off")
	}
}

func TestHonestAppPassesDeletion(t *testing.T) {
	for name, manifest := range map[string]string{"flat": notesManifest, "nested": nestedManifest} {
		t.Run(name, func(t *testing.T) {
			rep, app := runDeletion(t, leaks{}, withService(manifest), true)
			if !rep.OK {
				t.Fatalf("an honest app passes:\n%s", text(rep))
			}
			for _, id := range append(rep.Failures(), "deletion/event", "deletion/others-untouched", "deletion/confirmed") {
				if id != "" && status(rep, id) == Fail {
					t.Fatalf("%s failed", id)
				}
			}
			for _, id := range []string{"deletion/event", "deletion/others-untouched", "deletion/confirmed", "deletion/notes/records-gone"} {
				if name == "nested" && id == "deletion/notes/records-gone" {
					id = "deletion/projects/records-gone"
				}
				if got := status(rep, id); got != Pass {
					t.Errorf("%s is %q, want pass:\n%s", id, got, text(rep))
				}
			}
			if !slices.Contains(app.events, "matura.tenant.deleting") {
				t.Error("tenant.deleting was not sent")
			}
		})
	}
}

func TestDeletionOnlyTouchesTheKitsOwnOrganisation(t *testing.T) {
	rep, app := runDeletion(t, leaks{}, withService(notesManifest), true)
	if !rep.OK {
		t.Fatalf("%s", text(rep))
	}
	deleting := 0
	for _, e := range app.events {
		if e == "matura.tenant.deleting" {
			deleting++
		}
	}
	if deleting != 1 {
		t.Fatalf("tenant.deleting sent %d times, want once, for a fresh organisation", deleting)
	}
}

func TestDeletionMistakesFail(t *testing.T) {
	for name, c := range map[string]struct {
		leak leaks
		id   string
	}{
		"records stay":        {leaks{deletingIgnored: true}, "deletion/notes/records-gone"},
		"other organisations": {leaks{deletingWipesAll: true}, "deletion/others-untouched"},
		"no :deleted":         {leaks{deletedSilent: true}, "deletion/confirmed"},
		"report with rows":    {leaks{deletedReportsRow: true}, "deletion/confirmed"},
	} {
		t.Run(name, func(t *testing.T) {
			rep, _ := runDeletion(t, c.leak, withService(notesManifest), true)
			if got := status(rep, c.id); got != Fail || rep.OK {
				t.Fatalf("%s is %q (ok=%v), want fail:\n%s", c.id, got, rep.OK, text(rep))
			}
		})
	}
}

func TestDeletionNotCheckableIsNeverAPass(t *testing.T) {
	// the app turns the deleted organisation away: its records cannot be listed
	rep, _ := runDeletion(t, leaks{refusesDeleting: true}, withService(notesManifest), true)
	if got := status(rep, "deletion/notes/records-gone"); got != Skip {
		t.Fatalf("records-gone is %q, want skip:\n%s", got, text(rep))
	}
	// no webhook path: the event cannot be sent
	noHook := notesManifest
	for _, drop := range []string{`"webhook_path": "/matura/events",`, `"enforces_membership": true,`,
		`"enforces_suspension": true,`, `"enforces_revocation": true,`, `"revocation_bound_seconds": 2,`} {
		noHook = strings.Replace(noHook, drop, "", 1)
	}
	rep, _ = runDeletion(t, leaks{}, noHook, true)
	for _, c := range rep.Checks {
		if strings.HasPrefix(c.ID, "deletion/") && c.Status == Pass {
			t.Errorf("%s passed without a webhook path", c.ID)
		}
	}
	if got := status(rep, "deletion/records-gone"); got != Skip {
		t.Fatalf("no webhook: records-gone is %q, want skip", got)
	}
	// no service: Matura asks for no :deleted
	rep, _ = runDeletion(t, leaks{deletedSilent: true}, notesManifest, true)
	if got := status(rep, "deletion/confirmed"); got != Skip {
		t.Fatalf("no service: confirmed is %q, want skip", got)
	}
}

func TestDeletionRefusesOrganisationsTheKitDidNotMake(t *testing.T) {
	iss, err := StartIssuer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer iss.Close()
	m, _ := ParseManifest([]byte(notesManifest))
	c, err := New(Config{App: "http://127.0.0.1:1", Manifest: m, Issuer: iss, WebhookSecret: "s", Deletion: true})
	if err != nil {
		t.Fatal(err)
	}
	if c.ownTenant(c.newPrincipal("X")) {
		t.Fatal("an organisation the kit has not seeded counts as its own")
	}
	if c.ownTenant(&principal{tenantID: "someone-elses", slug: "acme"}) {
		t.Fatal("a foreign organisation counts as the kit's own")
	}
}

func TestDeletionInEvidenceAndJSON(t *testing.T) {
	rep, _ := runDeletion(t, leaks{}, withService(notesManifest), true)
	m, _ := ParseManifest([]byte(withService(notesManifest)))
	ev := rep.Evidence(m, "", time.Now())
	var ids []string
	for _, c := range ev.Details.Checks {
		ids = append(ids, c.ID)
	}
	for _, want := range []string{"deletion/event", "deletion/notes/records-gone", "deletion/others-untouched", "deletion/confirmed"} {
		if !slices.Contains(ids, want) {
			t.Errorf("evidence lacks %s", want)
		}
	}
	raw, _ := json.Marshal(ev.Details)
	if _, err := evidence.Parse(raw, ev.Passed, time.Now()); err != nil {
		t.Fatalf("evidence is refused: %v", err)
	}
}
