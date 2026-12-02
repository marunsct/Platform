// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant"
	"github.com/marunsct/Platform/internal/assistant/catalogue"
	"github.com/marunsct/Platform/internal/store"
)

// The assistant's Dispatcher (docs/review/2026-11-29-assistant.md §5.1): every call the assistant makes, a read
// during a turn or a confirmed change, is an ordinary request to this server's own handler, with the token of the
// request it was made for. Authentication, the organisation's rules, rate limits and the audit apply as to any other
// call, so the assistant can never do more than the person can.
//
// The via mark is a context value only package api can set: authenticate copies it into store.Actor.Via, so that
// audit events say the change came through the assistant. A header could be sent by anyone; this cannot.

// viaKey carries a store.Via on the requests the dispatcher makes.
type viaKey struct{}

// viaFrom is the via mark of a request the dispatcher made, or nil.
func viaFrom(ctx context.Context) *store.Via {
	if v, ok := ctx.Value(viaKey{}).(store.Via); ok && v.Kind != "" {
		return &v
	}
	return nil
}

// callContext is the context of one call the dispatcher makes: the deadline and cancellation of the turn or
// confirmation it is for, and none of that request's values (its principal, actor, request info), so that the inner
// request is authenticated and logged as a request of its own.
type callContext struct {
	parent context.Context
	via    store.Via
}

func (c callContext) Deadline() (time.Time, bool) { return c.parent.Deadline() }
func (c callContext) Done() <-chan struct{}       { return c.parent.Done() }
func (c callContext) Err() error                  { return c.parent.Err() }
func (c callContext) Value(key any) any {
	if key == (viaKey{}) {
		return c.via
	}
	return nil
}

// maxDispatchBody bounds a response the dispatcher reads; a list longer than this is no use to the model anyway.
const maxDispatchBody = 4 << 20

// handlerBox holds the handler Handler built first, which the dispatcher calls.
type handlerBox struct{ h http.Handler }

// errDispatch is a call the dispatcher refuses to make.
var errDispatch = errors.New("assistant dispatcher")

// dispatcher makes the assistant's calls as the user of r.
type dispatcher struct {
	s     *Server
	h     http.Handler
	cat   *catalogue.Catalogue
	outer *http.Request
	base  string // the request id the calls' ids are made from
	n     atomic.Int32
}

func (s *Server) dispatcher(r *http.Request) *dispatcher {
	d := &dispatcher{s: s, outer: r, cat: s.assistant.cat, base: requestID(r)}
	if b := s.dispatchTo.Load(); b != nil {
		d.h = b.h
	}
	if len(d.base) > 112 {
		d.base = d.base[:112]
	}
	return d
}

// refuse is a call the dispatcher will not make.
func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errDispatch, fmt.Sprintf(format, args...))
}

// check refuses what the assistant may never call, whatever the orchestrator asks: anything outside /v1/ and
// /admin/v1/, the assistant's own routes, a path that is not in its plain form, and a call that is not the operation
// it names or that the catalogue does not allow for its method.
func (d *dispatcher) check(c assistant.Call) error {
	p := c.Path
	switch {
	case !strings.HasPrefix(p, "/v1/") && !strings.HasPrefix(p, "/admin/v1/"):
		return refuse("%s is outside the API", p)
	case strings.Contains(strings.ToLower(p), "/assistant"):
		return refuse("the assistant's own routes are never called")
	case strings.ContainsAny(p, "?#%\\") || strings.ContainsFunc(p, func(r rune) bool { return r <= ' ' || r == 0x7f }) ||
		path.Clean(p) != p:
		return refuse("%q is not a plain path", p)
	}
	switch c.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return refuse("method %q", c.Method)
	}
	e, _, ok := d.cat.Match(c.Method, p)
	if !ok || e.ID != c.OperationID {
		return refuse("%s %s is not %s", c.Method, p, c.OperationID)
	}
	var body map[string]any
	if len(c.Body) > 0 {
		if err := json.Unmarshal(c.Body, &body); err != nil {
			return refuse("the body is not a JSON object")
		}
	}
	class := e.ClassFor(body)
	if c.Method == http.MethodGet {
		if class != catalogue.Read {
			return refuse("%s is not a read the assistant may make", e.ID)
		}
		return nil
	}
	// a change is only ever the execution of a confirmed proposal
	if !class.Proposable() || c.ActionID == uuid.Nil {
		return refuse("%s is not a change the assistant may make", e.ID)
	}
	return nil
}

// Do makes the call through the API's handler, as the user of the request the dispatcher was made for.
func (d *dispatcher) Do(ctx context.Context, c assistant.Call) (assistant.Response, error) {
	if err := d.check(c); err != nil {
		return assistant.Response{}, err
	}
	if d.h == nil {
		return assistant.Response{}, refuse("no handler is built")
	}
	target := c.Path
	if len(c.Query) > 0 {
		target += "?" + c.Query.Encode()
	}
	via := store.Via{Kind: store.ViaAssistant, Conversation: c.ConversationID.String()}
	if c.ActionID != uuid.Nil {
		via.Action = c.ActionID.String()
	}
	var body *bytes.Reader
	if c.Body != nil {
		body = bytes.NewReader(c.Body)
	} else {
		body = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(callContext{parent: ctx, via: via}, c.Method, target, body)
	if err != nil {
		return assistant.Response{}, err
	}
	req.RemoteAddr, req.Host = d.outer.RemoteAddr, d.outer.Host
	req.Header.Set("Authorization", d.outer.Header.Get("Authorization"))
	if _, dev := d.s.auth.(DevAuthenticator); dev { // development sign-in is these headers
		for name, v := range d.outer.Header {
			if strings.HasPrefix(name, "X-Matura-Dev-") {
				req.Header[name] = v
			}
		}
	}
	if v := d.outer.Header.Values("X-Forwarded-For"); len(v) > 0 {
		req.Header["X-Forwarded-For"] = v
	}
	req.Header.Set("User-Agent", d.outer.UserAgent())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Request-Id", d.base+".a"+strconv.Itoa(int(d.n.Add(1))))
	if c.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Method == http.MethodPost && c.IdempotencyKey != "" {
		req.Header.Set("Idempotency-Key", c.IdempotencyKey)
	}
	rec := &dispatchRecorder{header: http.Header{}}
	d.h.ServeHTTP(rec, req)
	if rec.over {
		return assistant.Response{}, refuse("the response is larger than %d bytes", maxDispatchBody)
	}
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	return assistant.Response{Status: rec.status, Header: rec.header, Body: rec.body.Bytes(),
		RequestID: rec.header.Get("X-Request-Id")}, nil
}

// dispatchRecorder keeps an inner response in memory.
type dispatchRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
	over   bool
}

func (r *dispatchRecorder) Header() http.Header { return r.header }

func (r *dispatchRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}

func (r *dispatchRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.body.Len()+len(b) > maxDispatchBody {
		r.over = true
		return 0, errors.New("response too large")
	}
	return r.body.Write(b)
}

func (r *dispatchRecorder) Flush() {}
