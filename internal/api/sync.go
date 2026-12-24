// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/events"
	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/outbound"
	"github.com/marunsct/Platform/internal/store"
)

// --- profile ------------------------------------------------------------------------------------------------------

func (s *Server) myTenants(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	appID := uuid.Nil
	name := r.URL.Query().Get("app")
	if app, ok := tokenAppFrom(r.Context()); ok { // an app's own token asks about that app
		if name != "" && name != app.ClientID && name != app.Slug {
			problem(w, http.StatusForbidden, "forbidden", "an app's token asks about its own app only")
			return
		}
		appID, name = app.ID, ""
	}
	if name != "" {
		app, err := s.store.FindApp(r.Context(), name)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		appID = app.ID
	}
	q := r.URL.Query().Get("q")
	if !utf8.ValidString(q) || strings.ContainsRune(q, 0) {
		problem(w, http.StatusBadRequest, "bad-request", "q is not text")
		return
	}
	out, err := s.store.TenantChoices(r.Context(), p.UserID, appID, q)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !p.isPerson() { // an agent learns of its token's organisation only
		out = slices.DeleteFunc(out, func(t store.TenantChoice) bool { return t.ID != p.TokenTenant })
	}
	if _, ok := tokenAppFrom(r.Context()); ok {
		writeJSON(w, http.StatusOK, map[string]any{"items": forApp(out)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": s.choicesWithPortals(r.Context(), out)}) // portalapi.go
}

// appTenantChoice is all an app learns of its user's organisations: enough to offer a choice. The rest of a tenant's
// record (plan, support access, data placement default, …) is none of an app's business, least of all for an
// organisation that does not use it.
type appTenantChoice struct {
	ID          uuid.UUID `json:"id"`
	Slug        string    `json:"slug"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	TenantRole  string    `json:"tenant_role"`
	LastUsed    bool      `json:"last_used"`
	AppEnabled  bool      `json:"app_enabled"`
	Selectable  bool      `json:"selectable"`
	Reason      string    `json:"reason,omitempty"`
	RequiresMFA bool      `json:"requires_mfa"`
}

func forApp(in []store.TenantChoice) []appTenantChoice {
	out := make([]appTenantChoice, len(in))
	for i, c := range in {
		out[i] = appTenantChoice{ID: c.ID, Slug: c.Slug, Name: c.Name, Status: c.Status, TenantRole: c.TenantRole,
			LastUsed: c.LastUsed, AppEnabled: c.AppEnabled != nil && *c.AppEnabled, Selectable: c.Selectable,
			Reason: c.Reason, RequiresMFA: c.RequiresMFA}
	}
	return out
}

// --- operator: users ----------------------------------------------------------------------------------------------

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	q, ok := searchOf(w, r)
	if !ok {
		return
	}
	// the cursor is the last user's id; after is its name from before the list convention
	from := page.Cursor
	if from == "" {
		from = r.URL.Query().Get("after")
	}
	var after uuid.UUID
	if from != "" {
		var err error
		if after, err = uuid.Parse(from); err != nil {
			problem(w, http.StatusBadRequest, "bad-request", store.ErrBadCursor.Error())
			return
		}
	}
	out, err := s.store.ListUsers(r.Context(), operatorScope(r), q, after, page.Size()+1)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listPage(cutPage(out, page, func(u store.User) string { return u.ID.String() })))
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "uid")
	if !ok {
		return
	}
	u, err := s.store.GetUser(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tenants, err := s.store.TenantsOfUser(r.Context(), operatorScope(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		store.User
		Tenants []store.UserTenant `json:"tenants"`
	}{u, nonNil(tenants)})
}

func (s *Server) patchUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "uid")
	if !ok {
		return
	}
	var in struct {
		Status string `json:"status"`
	}
	if !decode(w, r, &in) {
		return
	}
	u, err := s.store.SetUserStatus(r.Context(), operatorScope(r), id, in.Status)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.seen.Delete(id) // the next request re-checks the status
	writeJSON(w, http.StatusOK, u)
}

// --- operator: app secrets and webhooks ---------------------------------------------------------------------------

func (s *Server) listAppSecrets(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.ListAppSecrets(r.Context(), operatorScope(r), r.PathValue("slug"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out)})
}

func (s *Server) createAppSecret(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Label string `json:"label"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.CreateAppSecret(r.Context(), operatorScope(r), r.PathValue("slug"), in.Label)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) revokeAppSecret(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.RevokeAppSecret(r.Context(), operatorScope(r), r.PathValue("slug"), id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listWebhooks(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.ListWebhooks(r.Context(), operatorScope(r), r.PathValue("slug"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out)})
}

func (s *Server) createWebhook(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL string `json:"url"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.CreateWebhook(r.Context(), operatorScope(r), s.keys, r.PathValue("slug"), in.URL)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) patchWebhook(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var in struct {
		URL    *string `json:"url"`
		Status *string `json:"status"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.UpdateWebhook(r.Context(), operatorScope(r), r.PathValue("slug"), id,
		store.WebhookPatch{URL: in.URL, Status: in.Status})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteWebhook(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.DeleteWebhook(r.Context(), operatorScope(r), r.PathValue("slug"), id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// webhookAction serves POST …/webhooks/{id}:restart: a failed endpoint starts again at the current end of the feed.
// The body must say that what it missed is skipped.
func (s *Server) webhookAction(w http.ResponseWriter, r *http.Request) {
	if raw, ok := strings.CutSuffix(r.PathValue("id"), ":rotate-secret"); ok {
		id, err := uuid.Parse(raw)
		if err != nil {
			problem(w, http.StatusNotFound, "not-found", "not found")
			return
		}
		s.rotateWebhookSecret(w, r, id) // webhooksecret.go
		return
	}
	raw, found := strings.CutSuffix(r.PathValue("id"), ":restart")
	id, err := uuid.Parse(raw)
	if !found || err != nil {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	var in struct {
		SkipMissedEvents bool `json:"skip_missed_events"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !in.SkipMissedEvents {
		problem(w, http.StatusUnprocessableEntity, "invalid", "a restart never sends the events the endpoint "+
			"missed; confirm with skip_missed_events: true")
		return
	}
	hook, skipped, err := s.store.RestartWebhook(r.Context(), operatorScope(r), r.PathValue("slug"), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"webhook": hook, "skipped": skipped})
}

// testWebhook sends a signed matura.ping event to the endpoint now and reports what the receiver answered.
func (s *Server) testWebhook(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	hooks, err := s.store.ListWebhooks(r.Context(), operatorScope(r), r.PathValue("slug"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var hook *store.Webhook
	for i := range hooks {
		if hooks[i].ID == id {
			hook = &hooks[i]
		}
	}
	if hook == nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	keys, err := s.store.WebhookKeys(r.Context(), s.keys, id) // signed as deliveries are, during a rotation too
	if err != nil {
		s.fail(w, r, err)
		return
	}
	payload, _ := json.Marshal(map[string]any{"endpoint_id": id})
	e := events.Envelope{SpecVersion: "1.0", ID: "evt_ping_" + uuid.NewString(), Source: s.source, Type: "matura.ping",
		Time: time.Now().UTC(), Subject: "apps/" + hook.App + "/webhooks/" + id.String(), Sequence: "0",
		DataContentType: "application/json", Data: events.Data{Object: "ping", Payload: payload}}
	body, _ := json.Marshal(e)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	client := s.outbound.Client(10 * time.Second)
	direct := http.Client{Transport: client.Transport}
	defer direct.CloseIdleConnections() // made for this call alone
	client.Transport = stats.Transport(stats.Webhook, client.Transport)
	status, err := events.PostAll(ctx, client, hook.URL, keys, e.ID, body)
	res := map[string]any{"ok": err == nil, "status": status}
	if err != nil {
		class := webhookErrorClass(status, err)
		switch {
		case principalFrom(r.Context()).OperatorTokenID != uuid.Nil:
			res["error"] = class // a pipeline's token learns nothing of the network from the test
		case class == "refused":
			res["error"] = err.Error() + ": the test reaches private addresses only when MATURA_OUTBOUND_ALLOW names " +
				"them; deliveries are not limited by it"
		default:
			res["error"] = err.Error()
		}
	}
	writeJSON(w, http.StatusOK, res)
}

// webhookErrorClass names what went wrong with a test delivery: status (the receiver answered, not 2xx), refused (the
// outbound policy does not let the test reach the address), timeout, tls or unreachable.
func webhookErrorClass(status int, err error) string {
	var timeout net.Error
	var cert *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	switch {
	case status != 0:
		return "status"
	case errors.Is(err, outbound.ErrRefused):
		return "refused"
	case errors.As(err, &cert), errors.As(err, &record), errors.As(err, &alert):
		return "tls"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	}
	return "unreachable"
}

// --- app backends: change feed and snapshot (contract §7) ----------------------------------------------------------

// ownApp returns the calling app if the path names it; any other app is reported as not found.
func ownApp(w http.ResponseWriter, r *http.Request) (store.App, bool) {
	a := appFrom(r.Context())
	if a.Slug == "" || r.PathValue("app") != a.Slug {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return a, false
	}
	return a, true
}

func (s *Server) appChanges(w http.ResponseWriter, r *http.Request) {
	app, ok := ownApp(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	var after int64
	if c := q.Get("cursor"); c != "" {
		var err error
		if after, err = strconv.ParseInt(c, 10, 64); err != nil || after < 0 {
			problem(w, http.StatusBadRequest, "bad-request", "cursor is not one this feed returned")
			return
		}
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	changes, next, more, err := s.store.ChangesPage(r.Context(), app, after, limit)
	if errors.Is(err, store.ErrGone) {
		problem(w, http.StatusGone, "cursor-expired", err.Error())
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	items := make([]events.Envelope, len(changes))
	for i, c := range changes {
		items[i] = events.FromChange(s.source, c)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": strconv.FormatInt(next, 10),
		"has_more": more})
}

// snapshotUsers reads the ids of ?users=.
func snapshotUsers(v string) ([]uuid.UUID, error) {
	parts := strings.SplitN(v, ",", store.SnapshotUsersCap+1)
	if len(parts) > store.SnapshotUsersCap {
		return nil, errors.New("too many ids")
	}
	ids := make([]uuid.UUID, len(parts))
	for i, p := range parts {
		var err error
		if ids[i], err = uuid.Parse(p); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// appSnapshot is GET /v1/apps/{app}/snapshot: the index (no tenant) or one tenant's state, a page at a time with
// ?limit= (at most store.SnapshotCap) and ?page= (the previous page's next_page). Without a limit the whole snapshot
// comes in one answer, or 422 too-many-rows when it holds more than store.SnapshotCap rows. ?users= (with a tenant,
// and alone) asks for the rows of those of its members only.
func (s *Server) appSnapshot(w http.ResponseWriter, r *http.Request) {
	app, ok := ownApp(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	q := store.SnapshotQuery{Page: query.Get("page")}
	if v := query.Get("tenant"); v != "" {
		var err error
		if q.Tenant, err = uuid.Parse(v); err != nil {
			problem(w, http.StatusNotFound, "not-found", "not found")
			return
		}
	}
	if l := query.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 {
			problem(w, http.StatusBadRequest, "bad-request", "limit must be a whole number from 1 to "+
				strconv.Itoa(store.SnapshotCap))
			return
		}
		q.Limit = n
	}
	if query.Has("users") {
		var err error
		if q.Users, err = snapshotUsers(query.Get("users")); err != nil || q.Tenant == uuid.Nil || q.Limit > 0 || q.Page != "" {
			problem(w, http.StatusBadRequest, "bad-request", "users is 1 to "+strconv.Itoa(store.SnapshotUsersCap)+
				" user ids separated by commas, with tenant and without limit and page")
			return
		}
	}
	snap, err := s.store.AppSnapshot(r.Context(), app, q)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := map[string]any{"cursor": strconv.FormatInt(snap.Cursor, 10), "as_of_version": snap.AsOfVersion,
		"tenant": snap.Tenant, "workspaces": nonNil(snap.Workspaces), "users": nonNil(snap.Users),
		"memberships": nonNil(snap.Members), "grants": nonNil(snap.Grants), "placement": snap.Placement,
		"roles": nonNil(snap.Roles)}
	if q.Tenant == uuid.Nil {
		out["tenants"], out["tenants_left"] = nonNil(snap.Tenants), nonNil(snap.TenantsLeft)
	} else {
		out["app_status"] = snap.AppStatus
	}
	if snap.NextPage != "" {
		out["next_page"] = snap.NextPage
	}
	writeJSON(w, http.StatusOK, out)
}
