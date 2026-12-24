// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// maxReplay is the largest response kept for replays.
const maxReplay = 1 << 20

// recorder keeps a copy of the response so it can be stored for replays, unless it is one that is never stored.
type recorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
	// withheld: the response is marked no-store or is over maxReplay, so no copy of it is kept
	withheld bool
}

func (r *recorder) WriteHeader(code int) {
	r.status = code
	r.withheld = r.withheld || strings.Contains(r.Header().Get("Cache-Control"), "no-store")
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.WriteHeader(http.StatusOK)
	}
	if !r.withheld && r.body.Len()+len(b) > maxReplay {
		r.withheld, r.body = true, bytes.Buffer{}
	}
	if !r.withheld {
		r.body.Write(b)
	}
	return r.ResponseWriter.Write(b)
}

// temporary says whether the response asks for the same request again later: it is not the request's outcome.
func (r *recorder) temporary() bool {
	switch r.status {
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return true
	}
	return r.status >= 400 && r.Header().Get("Retry-After") != ""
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

const (
	// idempotencyRetry is the Retry-After of a request whose first attempt is still running.
	idempotencyRetry = 5 * time.Second
	// how long one try at storing or releasing a key may take
	idempotencyWriteTimeout = 5 * time.Second
)

// the waits before each further try
var idempotencyBackoff = []time.Duration{100 * time.Millisecond, 400 * time.Millisecond, 1500 * time.Millisecond}

// idempotencyLease is how long this request's first attempt may still be running: a retry has the same method and
// path, so its own deadline is as long as the first attempt's was.
func idempotencyLease(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		return max(store.IdempotencyLease, time.Until(deadline)+time.Minute)
	}
	return store.IdempotencyLease
}

// keepKey writes what became of a claimed key, trying again after a failure: a key left unwritten answers
// idempotency-unknown once its lease is over. ctx does not end with the request.
func keepKey(ctx context.Context, write func(context.Context) error) (err error) {
	for attempt := 0; ; attempt++ {
		wctx, cancel := context.WithTimeout(ctx, idempotencyWriteTimeout)
		err = write(wctx)
		cancel()
		if err == nil || attempt == len(idempotencyBackoff) {
			return err
		}
		time.Sleep(idempotencyBackoff[attempt])
	}
}

// idempotent makes a POST with an Idempotency-Key safe to retry (technical specification §2): the first request
// runs, its response is stored for 24 hours, and a retry with the same key and body gets the same response
// (`Idempotency-Replayed: true`) without running again. A server error, and a refusal that asks to
// try again later (recorder.temporary), release the key so the retry runs.
//
// A response sent with `Cache-Control: no-store` holds a one-time secret: it is never stored, and a retry gets 409
// `idempotency-not-replayable`, as it does when the response was larger than maxReplay. A first attempt that ended without recording a response (the process stopped, or the
// database refused every try) answers 409 `idempotency-in-flight` with Retry-After while its lease lasts and 409
// `idempotency-unknown` after it; it never runs again under the same key. Keys belong to the caller (keyOwner), so replaying before the handler's tenant checks
// only ever returns a caller its own response.
func (s *Server) idempotent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		// the assistant's turn streams, which a recorder that buffers the response would hold back
		if r.Method != http.MethodPost || key == "" || assistantTurnPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if len(key) > 255 {
			problem(w, http.StatusBadRequest, "bad-request", "Idempotency-Key is longer than 255 characters")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyLimit(r)))
		if err != nil {
			bodyRefused(w, err)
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
			principal = p.OperatorTokenID
		}
		if principal == uuid.Nil {
			principal = scimTokenFrom(r.Context()).ID
		}
		principal = keyOwner(principal, p)

		stored, err := s.store.ClaimIdempotencyKey(r.Context(), principal, key, h.Sum(nil), idempotencyLease(r.Context()))
		switch {
		case errors.Is(err, store.ErrIdempotencyInFlight):
			w.Header().Set("Retry-After", strconv.Itoa(int(idempotencyRetry.Seconds())))
			problem(w, http.StatusConflict, "idempotency-in-flight", err.Error())
			return
		case errors.Is(err, store.ErrIdempotencyUnknown):
			problem(w, http.StatusConflict, "idempotency-unknown", err.Error())
			return
		case err != nil:
			s.fail(w, r, err)
			return
		case stored != nil && stored.Withheld:
			problemWith(w, http.StatusConflict, "idempotency-not-replayable", "this request already ran; its response "+
				"held a one-time secret, or was too large, and was not kept. Check what it made, and rotate or recreate it with a new "+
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
		release := func() {
			if err := keepKey(ctx, func(ctx context.Context) error {
				return s.store.ReleaseIdempotencyKey(ctx, principal, key)
			}); err != nil {
				s.log.ErrorContext(ctx, "releasing an idempotency key", "err", err)
			}
		}
		returned := false
		defer func() {
			if !returned { // a panic is a server error too: the retry runs
				release()
			}
		}()
		next.ServeHTTP(rec, r)
		returned = true
		if rec.status >= 500 || rec.status == 0 || rec.temporary() {
			release()
			return
		}
		response := store.StoredResponse{Status: rec.status, Body: rec.body.Bytes(),
			ContentType: rec.Header().Get("Content-Type"),
			Withheld:    rec.withheld}
		if err := keepKey(ctx, func(ctx context.Context) error {
			return s.store.CompleteIdempotencyKey(ctx, principal, key, response)
		}); err != nil {
			s.log.ErrorContext(ctx, "storing idempotent response", "err", err)
		}
	})
}
