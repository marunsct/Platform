// Package reqinfo carries what the layers of a request learn about it (its route, so far) back to the handlers
// around them, for metrics and logs. Inner routers and context copies cannot set that on the outer *http.Request.
package reqinfo

import (
	"context"
	"net/http"
	"strings"
)

// Info is what is known about one request. Only the goroutine serving it touches it.
type Info struct {
	Route string // the matched router pattern without its method, or Unmatched; empty until known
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
