// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

// launchAt opens a launch address the way a browser does, without following the redirect.
func launchAt(t *testing.T, srv string, address string, header map[string]string) (int, http.Header) {
	t.Helper()
	path := strings.TrimPrefix(address, "http://matura.test")
	method := "GET"
	if m, ok := header["method"]; ok {
		method = m
		delete(header, "method")
	}
	req, _ := http.NewRequest(method, srv+path, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	c := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode, res.Header
}

// chosenFor is what tenant-choices says a launch recorded for the person, sign-in session and client ("" for none).
func chosenFor(t *testing.T, srv string, user uuid.UUID, session, clientID string) string {
	t.Helper()
	body := map[string]any{"user_id": user, "client_id": clientID}
	if session != "" {
		body["session_id"] = session
	}
	code, out := internalPost(t, srv, "/internal/v1/tenant-choices", body)
	if code != http.StatusOK {
		t.Fatalf("tenant-choices: %d %v", code, out)
	}
	c, _ := out["chosen"].(string)
	if (c == "") != (out["chosen_at"] == nil) {
		t.Errorf("chosen %v without chosen_at %v, or the other way round", out["chosen"], out["chosen_at"])
	}
	return c
}

// signTicket makes a ticket as maturad does, with the installation's own launch key: what an attacker cannot do.
func signTicket(t *testing.T, st *store.Store, keys secrets.KeyManager, fields map[string]any) string {
	t.Helper()
	ks, err := st.LaunchKeys(context.Background(), keys)
	if err != nil || len(ks) == 0 {
		t.Fatalf("launch keys: %v", err)
	}
	fields["k"] = ks[0].ID
	if _, ok := fields["n"]; !ok {
		fields["n"] = base64.RawURLEncoding.EncodeToString([]byte(ids.New().String()))
	}
	return macTicket(fields, ks[0].Secret)
}

func macTicket(fields map[string]any, key []byte) string {
	raw, _ := json.Marshal(fields)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	m := hmac.New(sha256.New, key)
	m.Write([]byte("matura-launch-v1." + payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// asOperatorScope runs SQL as maturad's purger does: the launch tables are operator-only.
func asOperatorScope(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), sql, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestLaunchWithTheOrganisationChosen (docs/review/2026-12-03-launch-with-organisation.md §5, §7): the tile's ticket
// records the organisation for the person's sign-in session and the app's client, which the chooser reads through
// tenant-choices; a forged, expired, replayed or misused ticket moves nothing, and no token is ever decided by it.
func TestLaunchWithTheOrganisationChosen(t *testing.T) {
	srv, st, keys, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	const start = "https://notes.example.com/oauth2/authorization/matura"
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", launchable("notes", start))
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/docs", launchable("docs", "https://docs.example.com/login?org={tenant}"))
	// a standard OIDC app whose launch address is its home page is warned about, not refused
	home := launchable("home", "https://home.example.com/")
	home["integration"] = map[string]any{"profile": "oidc"}
	if w, _ := op.must(http.StatusOK, "PUT", "/admin/v1/apps/home?dry_run=true", home)["warnings"].([]any); len(w) != 1 {
		t.Errorf("warnings for a home page as an oidc app's launch address: %v", w)
	}

	// the person owns two organisations, so both list both apps; their portal token names sign-in session sid-1
	ann := client{t: t, srv: srv, user: ids.New(), session: "sid-1"}
	tid := map[string]string{}
	for _, slug := range []string{"acme", "beta"} {
		tid[slug] = ann.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": slug})["id"].(string)
		for _, app := range []string{"notes", "docs"} {
			ann.must(http.StatusOK, "PUT", "/v1/tenants/"+tid[slug]+"/apps/"+app, nil)
		}
	}
	bob := client{t: t, srv: srv, user: ids.New(), session: "sid-bob"}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	ticketFor := func(c client, slug string) string {
		t.Helper()
		it := launcherItems(c, tid[slug])["notes"]
		u, _ := it["url"].(string)
		if !strings.HasPrefix(u, "http://matura.test/v1/launch?t=") || it["app_url"] != start {
			t.Fatalf("the launcher's address for notes in %s: %v", slug, it)
		}
		return u
	}
	chosen := func(session, clientID string) string { return chosenFor(t, srv.URL, ann.user, session, clientID) }

	// without a session in the token (a service account, an agent), the tile opens the app's own address as before
	plain := ann
	plain.session = ""
	if it := launcherItems(plain, tid["acme"])["notes"]; it["url"] != start || it["app_url"] != nil {
		t.Errorf("no sid: %v", it)
	}
	code, _, out := raw(t, srv, "GET", "/v1/tenants/"+tid["acme"]+"/launcher", map[string]string{
		"X-Matura-Dev-User": ann.user.String(), "X-Matura-Dev-Session": "sid-1", "X-Matura-Dev-Service-Account": "true"}, nil)
	if listed, _ := json.Marshal(out); code != http.StatusOK || strings.Contains(string(listed), "/v1/launch") {
		t.Errorf("a service account's token: %d %s", code, listed)
	}
	if got := chosen("sid-1", "notes"); got != "" {
		t.Fatalf("chosen before any launch: %s", got)
	}

	// a good ticket records the organisation and sends the browser to the manifest's address, nothing else
	acmeTicket := ticketFor(ann, "acme")
	code, h := launchAt(t, srv.URL, acmeTicket, nil)
	if code != http.StatusSeeOther || h.Get("Location") != start || h.Get("Cache-Control") != "no-store" ||
		h.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("launch: %d %v", code, h)
	}
	if got := chosen("sid-1", "notes"); got != tid["acme"] {
		t.Fatalf("chosen after the launch: %q", got)
	}
	// only for the same person, sign-in session and client, and only for an extension that sends the session
	for what, got := range map[string]string{
		"another session":            chosen("sid-2", "notes"),
		"another client":             chosen("sid-1", "docs"),
		"no session (old extension)": chosen("", "notes"),
		"another person, same sid":   chosenFor(t, srv.URL, bob.user, "sid-1", "notes"),
	} {
		if got != "" {
			t.Errorf("%s: chosen %s", what, got)
		}
	}

	// replayed: the same ticket twice records nothing more and asks again in the portal
	betaTicket := ticketFor(ann, "beta") // a second portal tab, open on beta
	code, h = launchAt(t, srv.URL, acmeTicket, nil)
	if loc := h.Get("Location"); code != http.StatusSeeOther ||
		loc != "http://matura.test/portal/t/"+tid["acme"]+"/?launch=used&open=notes" {
		t.Fatalf("a used ticket: %d %s", code, loc)
	}
	// two tabs: the later click wins; then a replay of the earlier ticket moves nothing back
	acmeAgain := ticketFor(ann, "acme")
	if code, _ := launchAt(t, srv.URL, betaTicket, nil); code != http.StatusSeeOther || chosen("sid-1", "notes") != tid["beta"] {
		t.Fatalf("the beta tab: %d %s", code, chosen("sid-1", "notes"))
	}
	if code, _ := launchAt(t, srv.URL, acmeAgain, nil); code != http.StatusSeeOther || chosen("sid-1", "notes") != tid["acme"] {
		t.Fatalf("the acme tab after: %d %s", code, chosen("sid-1", "notes"))
	}
	if code, _ := launchAt(t, srv.URL, betaTicket, nil); code != http.StatusSeeOther || chosen("sid-1", "notes") != tid["acme"] {
		t.Fatalf("a replay of the beta tab's ticket moved the choice: %s", chosen("sid-1", "notes"))
	}

	// forged: every change of a byte, another key, another organisation, garbage: 400 and nothing recorded
	fresh := ticketFor(ann, "beta")
	tk := strings.TrimPrefix(fresh, "http://matura.test/v1/launch?t=")
	payload, sig, _ := strings.Cut(tk, ".")
	body, _ := base64.RawURLEncoding.DecodeString(payload)
	var fields map[string]any
	_ = json.Unmarshal(body, &fields)
	fields["t"] = tid["acme"]
	swapped, _ := json.Marshal(fields)
	fields["t"] = tid["beta"]
	flip := func(s string) string {
		b := []byte(s)
		if b[3] == 'A' {
			b[3] = 'B'
		} else {
			b[3] = 'A'
		}
		return string(b)
	}
	for what, ticket := range map[string]string{
		"signature changed":    payload + "." + flip(sig),
		"payload changed":      flip(payload) + "." + sig,
		"organisation changed": base64.RawURLEncoding.EncodeToString(swapped) + "." + sig,
		"another key":          macTicket(fields, []byte("0123456789abcdef0123456789abcdef")),
		"unknown key id":       macTicket(map[string]any{"k": ids.New(), "u": ann.user, "s": "sid-1", "c": "notes", "t": tid["beta"], "e": time.Now().Add(time.Minute).Unix(), "n": "nonce-nonce-nonce-1"}, []byte("x")),
		"no signature":         payload,
		"garbage":              "not-a-ticket",
		"empty":                "",
		"too long":             strings.Repeat("a", 3000) + "." + sig,
	} {
		if code, h := launchAt(t, srv.URL, "/v1/launch?t="+url.QueryEscape(ticket), nil); code != http.StatusBadRequest ||
			h.Get("Location") != "" {
			t.Errorf("%s: %d %v", what, code, h)
		}
	}
	if got := chosen("sid-1", "notes"); got != tid["acme"] {
		t.Fatalf("forged tickets moved the choice to %s", got)
	}

	// prefetch and HEAD record nothing and leave the ticket usable
	for _, hdr := range []map[string]string{{"Sec-Purpose": "prefetch"}, {"Purpose": "prefetch"}, {"method": "HEAD"}} {
		if code, _ := launchAt(t, srv.URL, fresh, hdr); code != http.StatusNoContent {
			t.Errorf("%v: %d", hdr, code)
		}
	}
	if chosen("sid-1", "notes") != tid["acme"] {
		t.Fatal("a prefetch recorded")
	}
	if code, _ := launchAt(t, srv.URL, fresh, nil); code != http.StatusSeeOther || chosen("sid-1", "notes") != tid["beta"] {
		t.Fatalf("the ticket after a prefetch: %d", code)
	}

	// expired: nothing recorded, the portal asks again with one click
	expired := signTicket(t, st, keys, map[string]any{"u": ann.user, "s": "sid-1", "c": "notes", "t": tid["acme"],
		"e": time.Now().Add(-time.Second).Unix()})
	code, h = launchAt(t, srv.URL, "/v1/launch?t="+expired, nil)
	if loc := h.Get("Location"); code != http.StatusSeeOther ||
		loc != "http://matura.test/portal/t/"+tid["acme"]+"/?launch=expired&open=notes" || chosen("sid-1", "notes") != tid["beta"] {
		t.Fatalf("an expired ticket: %d %s %s", code, loc, chosen("sid-1", "notes"))
	}

	// another person's ticket opened in Ann's browser records for that person only (their user and session)
	bobs := signTicket(t, st, keys, map[string]any{"u": bob.user, "s": "sid-bob", "c": "notes", "t": tid["acme"],
		"e": time.Now().Add(time.Minute).Unix()})
	if code, h := launchAt(t, srv.URL, "/v1/launch?t="+bobs, nil); code != http.StatusSeeOther ||
		!strings.Contains(h.Get("Location"), "launch=not_a_member") {
		t.Errorf("a ticket for an organisation its person is not in: %d %v", code, h)
	}
	if chosenFor(t, srv.URL, bob.user, "sid-bob", "notes") != "" || chosen("sid-1", "notes") != tid["beta"] {
		t.Error("a ticket for a non-member recorded something")
	}

	// the substitution test: token-context never reads the record. Beta is recorded; a token that names acme is for
	// acme, and one that names none is for the organisation used last, not the record
	tokenFor := func(tenant string) string {
		t.Helper()
		code, out := tokenContext(t, srv.URL, internalToken, map[string]any{"user_id": ann.user,
			"email": ann.user.String()[24:] + "@example.test", "client_id": "notes", "tenant": tenant})
		if code != http.StatusOK {
			t.Fatalf("token-context %q: %d %v", tenant, code, out)
		}
		return out["tid"].(string)
	}
	if got := tokenFor("acme"); got != tid["acme"] {
		t.Fatalf("named acme, got %s", got)
	}
	if got := tokenFor(""); got != tid["acme"] {
		t.Fatalf("named none: the token is for %s, not the one used last", got)
	}

	// after the launch: the app switched off in beta, then beta suspended. The record is no answer any more, and a
	// ticket for it records nothing
	betaLate := ticketFor(ann, "beta")
	ann.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid["beta"]+"/apps/notes", nil)
	if got := chosen("sid-1", "notes"); got != "" {
		t.Errorf("the app is off in the recorded organisation: chosen %s", got)
	}
	if code, h := launchAt(t, srv.URL, betaLate, nil); code != http.StatusSeeOther ||
		!strings.Contains(h.Get("Location"), "launch=app_unavailable") {
		t.Errorf("a ticket for an app switched off since: %d %v", code, h)
	}
	ann.must(http.StatusOK, "PUT", "/v1/tenants/"+tid["beta"]+"/apps/notes", nil)
	betaLate = ticketFor(ann, "beta")
	if chosen("sid-1", "notes") != tid["beta"] {
		t.Fatal("the record for beta is an answer again once the app is on")
	}
	op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+tid["beta"]+":suspend", map[string]any{"reason": "unpaid"})
	if got := chosen("sid-1", "notes"); got != "" {
		t.Errorf("a suspended organisation: chosen %s", got)
	}
	if code, h := launchAt(t, srv.URL, betaLate, nil); code != http.StatusSeeOther ||
		!strings.Contains(h.Get("Location"), "launch=tenant_inactive") {
		t.Errorf("a ticket for an organisation suspended since: %d %v", code, h)
	}

	// a choice older than 12 hours counts no more, and the purger removes it
	if code, _ := launchAt(t, srv.URL, ticketFor(ann, "acme"), nil); code != http.StatusSeeOther || chosen("sid-1", "notes") != tid["acme"] {
		t.Fatal("launching acme")
	}
	asOperatorScope(t, pool, `UPDATE launch_choice SET chosen_at = now() - interval '13 hours' WHERE user_id = $1`, ann.user)
	if got := chosen("sid-1", "notes"); got != "" {
		t.Errorf("a choice 13 hours old: %s", got)
	}
	if n, err := st.PruneLaunchChoices(context.Background()); err != nil || n < 1 {
		t.Errorf("pruning: %d %v", n, err)
	}

	// the person's sessions ended everywhere: the record goes with them
	if code, _ := launchAt(t, srv.URL, ticketFor(ann, "acme"), nil); code != http.StatusSeeOther || chosen("sid-1", "notes") != tid["acme"] {
		t.Fatal("launching acme again")
	}
	op.must(http.StatusNoContent, "POST", "/admin/v1/users/"+ann.user.String()+":revoke-tokens", nil)
	if got := chosen("sid-1", "notes"); got != "" {
		t.Errorf("after the person's tokens were revoked everywhere: chosen %s", got)
	}

	// an organisation's own portal gives the same tickets
	apps := ann.must(http.StatusOK, "GET", "/v1/portal/acme/apps", nil)["items"].([]any)
	for _, a := range apps {
		a := a.(map[string]any)
		if a["app"] == "notes" && (!strings.HasPrefix(a["url"].(string), "http://matura.test/v1/launch?t=") || a["app_url"] != start) {
			t.Errorf("the portal API's notes: %v", a)
		}
	}
}
