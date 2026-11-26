// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// recorder keeps a copy of the response so it can be stored for replays.
type recorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (r *recorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	r.body.Write(b)
	return r.ResponseWriter.Write(b)
}

// keyOwner is whose idempotency keys a caller uses. A token that names an actor or a tenant has keys of its own for
// each combination of user, actor and token tenant: it may do less than the user's other tokens, and a replay is
// served before the handler checks that.
func keyOwner(principal uuid.UUID, p Principal) uuid.UUID {
	var actor uuid.UUID
	if p.Actor != nil {
		actor = p.Actor.ID
	}
	if actor == uuid.Nil && p.TokenTenant == uuid.Nil {
		return principal
	}
	return uuid.NewSHA1(principal, append(actor[:], p.TokenTenant[:]...))
}

// idempotent makes a POST with an Idempotency-Key safe to retry (technical specification §2): the first request
// runs, its response is stored for 24 hours, and a retry with the same key and body gets the same response
// (`Idempotency-Replayed: true`) without running again. A server error releases the key so the retry runs.
//
// A response sent with `Cache-Control: no-store` holds a one-time secret: it is never stored, and a retry gets 409
// `idempotency-not-replayable`. Keys belong to the caller (keyOwner), so replaying before the handler's tenant checks
// only ever returns a caller its own response.
func (s *Server) idempotent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if r.Method != http.MethodPost || key == "" {
			next.ServeHTTP(w, r)
			return
		}
		if len(key) > 255 {
			problem(w, http.StatusBadRequest, "bad-request", "Idempotency-Key is longer than 255 characters")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			problem(w, http.StatusRequestEntityTooLarge, "too-large", "request body over 1 MB")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		h := sha256.New()
		h.Write([]byte(r.Method + " " + r.URL.Path + "\n"))
		h.Write(body)
		p := principalFrom(r.Context())
		principal := p.UserID
		if principal == uuid.Nil {
			principal = p.AppID
		}
		if principal == uuid.Nil {
			principal = scimTokenFrom(r.Context()).ID
		}
		principal = keyOwner(principal, p)

		stored, err := s.store.ClaimIdempotencyKey(r.Context(), principal, key, h.Sum(nil))
		switch {
		case errors.Is(err, store.ErrIdempotencyInFlight):
			problem(w, http.StatusConflict, "idempotency-in-flight", err.Error())
			return
		case err != nil:
			s.fail(w, r, err)
			return
		case stored != nil && stored.Withheld:
			problemWith(w, http.StatusConflict, "idempotency-not-replayable", "this request already ran; its response "+
				"held a one-time secret and was not kept. Check what it made, and rotate or recreate it with a new "+
				"Idempotency-Key if the secret was lost", map[string]any{"original_status": stored.Status})
			return
		case stored != nil:
			if stored.ContentType != "" {
				w.Header().Set("Content-Type", stored.ContentType)
			}
			w.Header().Set("Idempotency-Replayed", "true")
			w.WriteHeader(stored.Status)
			_, _ = w.Write(stored.Body)
			return
		}

		rec := &recorder{ResponseWriter: w}
		ctx := context.WithoutCancel(r.Context())
		returned := false
		defer func() {
			if !returned { // a panic is a server error too: the retry runs
				_ = s.store.ReleaseIdempotencyKey(ctx, principal, key)
			}
		}()
		next.ServeHTTP(rec, r)
		returned = true
		if rec.status >= 500 || rec.status == 0 {
			_ = s.store.ReleaseIdempotencyKey(ctx, principal, key)
			return
		}
		if err := s.store.CompleteIdempotencyKey(ctx, principal, key, store.StoredResponse{
			Status: rec.status, Body: rec.body.Bytes(), ContentType: rec.Header().Get("Content-Type"),
			Withheld: strings.Contains(rec.Header().Get("Cache-Control"), "no-store"),
		}); err != nil {
			s.log.ErrorContext(ctx, "storing idempotent response", "err", err)
		}
	})
}
