// SPDX-License-Identifier: Apache-2.0

package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/reqinfo"
)

// statusWriter remembers the status a handler answered with; 0 means nothing was written yet.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Flush keeps streaming handlers (the audit export) able to push what they have written.
func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// observe gives every request its id, turns a panic into a 500 problem and logs one line per request (technical
// specification §9.3). The line names the route pattern, never the path's values, the query, headers or the body.
func (s *Server) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		r, info := reqinfo.Ensure(r)
		info.RequestID = requestID(r)
		w.Header().Set("X-Request-Id", info.RequestID)
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			var panicked []slog.Attr
			abort := false
			if v := recover(); v != nil {
				abort = v == http.ErrAbortHandler || sw.status != 0 // too late for an error response
				if v != http.ErrAbortHandler {
					panicked = []slog.Attr{slog.String("panic", fmt.Sprint(v)), slog.String("stack", string(debug.Stack()))}
					if !abort {
						problem(sw, http.StatusInternalServerError, "internal", "something went wrong")
					}
				}
				if abort {
					panicked = append(panicked, slog.Bool("aborted", true))
				}
			}
			s.logRequest(r, info, sw.status, time.Since(start), panicked)
			if abort {
				panic(http.ErrAbortHandler) // drops the connection, so a cut-off response is not taken as whole
			}
		}()
		next.ServeHTTP(sw, r)
	})
}

func (s *Server) logRequest(r *http.Request, info *reqinfo.Info, status int, took time.Duration, extra []slog.Attr) {
	if status == 0 && extra == nil {
		status = http.StatusOK // the handler wrote nothing: net/http answers 200
	}
	route := info.Route
	if route == "" {
		route = reqinfo.Unmatched
	}
	level := slog.LevelInfo
	switch {
	case status >= http.StatusInternalServerError || extra != nil:
		level = slog.LevelError
	case status < http.StatusBadRequest && strings.HasPrefix(route, "/healthz/"):
		level = slog.LevelDebug // probes every few seconds would drown the log
	}
	method := r.Method
	if len(method) > 16 {
		method = method[:16]
	}
	attrs := []slog.Attr{slog.String("method", method), slog.String("route", route), slog.Int("status", status),
		slog.Float64("duration_ms", float64(took.Microseconds())/1000)}
	for _, a := range [][2]string{{"tenant", info.Tenant}, {"principal_kind", info.PrincipalKind},
		{"principal_id", info.PrincipalID}, {"on_behalf_of", info.OnBehalfOf}} {
		if a[1] != "" {
			attrs = append(attrs, slog.String(a[0], a[1]))
		}
	}
	s.log.LogAttrs(r.Context(), level, "request", append(attrs, extra...)...) // request_id comes from the context
}

// noteCaller records the authenticated caller for the request's log line.
func noteCaller(r *http.Request, kind string, id uuid.UUID) {
	if info := reqinfo.From(r.Context()); info != nil {
		info.PrincipalKind, info.PrincipalID = kind, ""
		if id != uuid.Nil {
			info.PrincipalID = id.String()
		}
	}
}

// noteTenant records the tenant a request is about; only an id is ever logged, not whatever else was sent.
func noteTenant(info *reqinfo.Info, raw string) {
	raw, _, _ = strings.Cut(raw, ":") // {tid}:restore
	if id, err := uuid.Parse(raw); err == nil && id != uuid.Nil {
		info.Tenant = id.String()
	}
}
