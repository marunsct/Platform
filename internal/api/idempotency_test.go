// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// keyed sends a POST with an Idempotency-Key and returns the response with its raw body.
func (c client) keyed(path, key, contentType, body string) (*http.Response, string) {
	c.t.Helper()
	req, _ := http.NewRequest("POST", c.srv.URL+path, strings.NewReader(body))
	req.Header.Set("X-Matura-Dev-User", c.user.String())
	req.Header.Set("X-Matura-Dev-Email", c.user.String()[24:]+"@example.test")
	if c.op {
		req.Header.Set("X-Matura-Dev-Operator", "true")
	}
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("Content-Type", contentType)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	var b bytes.Buffer
	_, _ = io.Copy(&b, res.Body)
	return res, b.String()
}

// TestIdempotencyKeepsNoSecrets: a response that holds a one-time secret is marked no-store, never reaches the
// idempotency table, and a retry gets 409 instead of running twice or replaying the secret.
func TestIdempotencyKeepsNoSecrets(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid
	inv := alice.must(http.StatusCreated, "POST", base+"/invitations", map[string]any{"email": "first@example.test"})

	cases := []struct {
		name, path, contentType, body string
		by                            client
		secret                        func(map[string]any) string
	}{
		{"scim token", base + "/scim/tokens", "application/json", `{"name":"idp"}`, alice,
			func(m map[string]any) string { return m["token"].(string) }},
		{"invitation link", base + "/invitations", "application/json", `{"email":"dave@example.test"}`, alice,
			func(m map[string]any) string { return m["accept_url"].(string) }},
		{"invitation resend", base + "/invitations/" + inv["id"].(string) + ":resend", "application/json", ``, alice,
			func(m map[string]any) string { return m["accept_url"].(string) }},
		{"bulk invitations", base + "/invitations:bulk", "text/csv", "email\nerin@example.test\n", alice,
			func(m map[string]any) string { return m["results"].([]any)[0].(map[string]any)["accept_url"].(string) }},
		{"audit sink", base + "/audit/sinks", "application/json", `{"url":"https://siem.example.test/in"}`, alice,
			func(m map[string]any) string { return m["secret"].(string) }},
		{"app secret", "/admin/v1/apps/devflow/secrets", "application/json", `{"label":"ci"}`, op,
			func(m map[string]any) string { return m["secret"].(string) }},
		{"owner invitation", "/v1/tenants", "application/json", `{"slug":"globex","name":"Globex","owner_email":"gina@example.test"}`, op,
			func(m map[string]any) string { return m["accept_url"].(string) }},
		{"webhook", "/admin/v1/apps/devflow/webhooks", "application/json", `{"url":"https://app.example.test/hook"}`, op,
			func(m map[string]any) string { return m["secret"].(string) }},
	}
	for i, c := range cases {
		key := "secret-" + string(rune('a'+i))
		res, body := c.by.keyed(c.path, key, c.contentType, c.body)
		if res.StatusCode/100 != 2 {
			t.Fatalf("%s: %d %s", c.name, res.StatusCode, body)
		}
		if res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", c.name, res.Header.Get("Cache-Control"))
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			t.Fatal(err)
		}
		secret := c.secret(m)
		if secret == "" {
			t.Fatalf("%s: no secret in %s", c.name, body)
		}
		var rows, holding int
		asOperator(t, pool, `SELECT count(*), count(*) FILTER (WHERE position(convert_to($2, 'UTF8') IN
			coalesce(response, ''::bytea)) > 0) FROM idempotency_key WHERE key = $1`,
			[]any{key, strings.ReplaceAll(secret, "&", `&`)}, &rows, &holding)
		if rows != 1 || holding != 0 {
			t.Errorf("%s: %d idempotency rows, %d holding the secret", c.name, rows, holding)
		}
		again, replay := c.by.keyed(c.path, key, c.contentType, c.body)
		if again.StatusCode != http.StatusConflict || !strings.Contains(replay, "urn:matura:problem:idempotency-not-replayable") ||
			strings.Contains(replay, secret) {
			t.Errorf("%s: retry got %d %s", c.name, again.StatusCode, replay)
		}
	}
	// the retries ran nothing
	if n := len(alice.must(http.StatusOK, "GET", base+"/scim/tokens", nil)["items"].([]any)); n != 1 {
		t.Errorf("%d SCIM tokens after a retry, want 1", n)
	}
	// a request without a secret still replays
	first, a := alice.keyed(base+"/workspaces", "plain", "application/json", `{"name":"Research"}`)
	again, b := alice.keyed(base+"/workspaces", "plain", "application/json", `{"name":"Research"}`)
	if first.StatusCode != http.StatusCreated || again.Header.Get("Idempotency-Replayed") != "true" || a != b {
		t.Errorf("plain replay: %d %s, then %d %s", first.StatusCode, a, again.StatusCode, b)
	}
}

// TestIdempotencyKeyIsPerCaller: a stored response is replayed only to a token with the same user, actor and token
// tenant. An agent acting for a person, or a token bound to a tenant, does not get what the person's own token got.
func TestIdempotencyKeyIsPerCaller(t *testing.T) {
	srv := setup(t)
	user, agent, tenant, other := ids.New(), ids.New(), ids.New(), ids.New()
	client{t: t, srv: srv, user: agent}.must(http.StatusOK, "GET", "/v1/me", nil)
	post := func(actor, tid uuid.UUID) (*http.Response, string) {
		req, _ := http.NewRequest("POST", srv.URL+"/v1/tenants", strings.NewReader(`{"slug":"initech","name":"Initech"}`))
		req.Header.Set("X-Matura-Dev-User", user.String())
		req.Header.Set("X-Matura-Dev-Email", user.String()[24:]+"@example.test")
		req.Header.Set("Idempotency-Key", "k")
		if actor != uuid.Nil {
			req.Header.Set("X-Matura-Dev-Act", actor.String())
		}
		if tid != uuid.Nil {
			req.Header.Set("X-Matura-Dev-Tenant", tid.String())
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, string(b)
	}
	if res, body := post(uuid.Nil, uuid.Nil); res.StatusCode != http.StatusCreated {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	for _, c := range []struct {
		name       string
		actor, tid uuid.UUID
	}{
		{"an agent acting for the person", agent, uuid.Nil},
		{"a token bound to a tenant", uuid.Nil, tenant},
		{"a token bound to another tenant", uuid.Nil, other},
		{"an agent with a tenant token", agent, tenant},
		// the same value as actor and as tenant must not collide
		{"a tenant equal to the agent's id", uuid.Nil, agent},
	} {
		if res, body := post(c.actor, c.tid); res.Header.Get("Idempotency-Replayed") != "" {
			t.Errorf("%s got the person's stored response: %d %s", c.name, res.StatusCode, body)
		}
		if res, body := post(c.actor, c.tid); res.Header.Get("Idempotency-Replayed") != "true" {
			t.Errorf("%s does not get its own response again: %d %s", c.name, res.StatusCode, body)
		}
	}
}

// TestAbandonedIdempotencyKey: a key whose request never recorded a response answers in-flight with Retry-After for
// its lease and idempotency-unknown after it, and the request is not run again. A route that may take longer than an
// ordinary one has a longer lease.
func TestAbandonedIdempotencyKey(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid
	cut := func(key string, age time.Duration) {
		t.Helper()
		if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(context.Background(), `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
				return err
			}
			tag, err := tx.Exec(context.Background(), `UPDATE idempotency_key SET status = NULL, response = NULL,
				created_at = now() - make_interval(secs => $2) WHERE key = $1`, key, age.Seconds())
			if err == nil && tag.RowsAffected() != 1 {
				err = fmt.Errorf("%d rows", tag.RowsAffected())
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	send := func(path, key, contentType, body string, age time.Duration, want, retryAfter string) {
		t.Helper()
		cut(key, age)
		res, out := alice.keyed(path, key, contentType, body)
		if res.StatusCode != http.StatusConflict || !strings.Contains(out, `urn:matura:problem:`+want+`"`) ||
			res.Header.Get("Retry-After") != retryAfter {
			t.Fatalf("%s at %v: %d Retry-After %q %s", path, age, res.StatusCode, res.Header.Get("Retry-After"), out)
		}
	}
	const ws = `{"name":"Research"}`
	if res, body := alice.keyed(base+"/workspaces", "plain", "application/json", ws); res.StatusCode != http.StatusCreated {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	send(base+"/workspaces", "plain", "application/json", ws, time.Minute, "idempotency-in-flight", "5")
	send(base+"/workspaces", "plain", "application/json", ws, 3*time.Minute, "idempotency-unknown", "")
	if n := len(alice.must(http.StatusOK, "GET", base+"/workspaces", nil)["items"].([]any)); n != 2 {
		t.Fatalf("%d workspaces: the retry ran", n)
	}
	const csv = "email\nerin@example.test\n"
	if res, body := alice.keyed(base+"/invitations:bulk", "bulk", "text/csv", csv); res.StatusCode/100 != 2 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	send(base+"/invitations:bulk", "bulk", "text/csv", csv, 3*time.Minute, "idempotency-in-flight", "5")
	send(base+"/invitations:bulk", "bulk", "text/csv", csv, 12*time.Minute, "idempotency-unknown", "")
}
