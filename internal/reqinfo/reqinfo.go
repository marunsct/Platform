// SPDX-License-Identifier: Apache-2.0

// Package reqinfo carries what the layers of a request learn about it (id, route, tenant, caller) back to the
// handlers around them, for metrics and logs. Inner routers and context copies cannot set that on the outer
// *http.Request.
package reqinfo

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
)

// Info is what is known about one request. Only the goroutine serving it touches it.
type Info struct {
	Route     string // the matched router pattern without its method, or Unmatched; empty until known
	RequestID string
	Tenant    string // the tenant's id, from the path or else the caller's token
	// the authenticated caller; empty before (or without) authentication
	PrincipalKind string // user, operator, app, agent, service, directory or internal
	PrincipalID   string
	OnBehalfOf    string // the person an agent acts for
}

// Unmatched labels every request no route matches, so callers cannot make up labels.
const Unmatched = "unmatched"

type key struct{}

// Ensure returns r carrying an Info, adding one when no outer layer did.
func Ensure(r *http.Request) (*http.Request, *Info) {
	if i := From(r.Context()); i != nil {
		return r, i
	}
	i := &Info{}
	return r.WithContext(context.WithValue(r.Context(), key{}, i)), i
}

// From is the request's Info; nil without one.
func From(ctx context.Context) *Info {
	i, _ := ctx.Value(key{}).(*Info)
	return i
}

// Route turns a router pattern ("GET /v1/tenants/{tid}") into a route label ("/v1/tenants/{tid}").
func Route(pattern string) string {
	if _, path, ok := strings.Cut(pattern, " "); ok {
		return path
	}
	if pattern == "" {
		return Unmatched
	}
	return pattern
}

// LogHandler adds request_id to every record logged with a request's context (the *Context methods of slog).
func LogHandler(next slog.Handler) slog.Handler { return logHandler{next} }

type logHandler struct{ slog.Handler }

func (h logHandler) Handle(ctx context.Context, r slog.Record) error {
	if i := From(ctx); i != nil && i.RequestID != "" {
		r = r.Clone()
		r.AddAttrs(slog.String("request_id", i.RequestID))
	}
	return h.Handler.Handle(ctx, r)
}

func (h logHandler) WithAttrs(a []slog.Attr) slog.Handler { return logHandler{h.Handler.WithAttrs(a)} }

func (h logHandler) WithGroup(name string) slog.Handler { return logHandler{h.Handler.WithGroup(name)} }
