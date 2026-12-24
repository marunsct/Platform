// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// Instant revocation (technical specification §21). maturad refuses a bearer token a revocation covers within a
// second of the revocation being committed on any replica: it never uses a list read more than a second ago.

// revocationCache holds the recent revocations. One read of them runs at a time, outside the lock: from
// revocationRefresh after the last one, callers start the next and go on with the list they have, and they wait only
// when that list is older than revocationTTL, or this replica has written since it was read.
type revocationCache struct {
	mu     sync.Mutex
	list   []store.Revocation
	read   time.Time // when the read that gave list began; zero: none yet
	writes uint64    // forget calls so far
	listAt uint64    // writes when that read began
	flight *revocationRead
	// the last read that failed, which is not tried again for revocationRetry
	failed   error
	failedAt time.Time
	failedOn uint64
}

// revocationRead is one read under way; list and err are set before done is closed.
type revocationRead struct {
	done   chan struct{}
	began  time.Time
	writes uint64
	list   []store.Revocation
	err    error
}

const (
	revocationTTL     = time.Second
	revocationRefresh = revocationTTL / 2
	revocationRetry   = 250 * time.Millisecond
	// how long a read may take; it does not end with the request that started it, which others may be waiting for
	revocationTimeout = 10 * time.Second
)

type revocationLoader func(context.Context) ([]store.Revocation, error)

func (c *revocationCache) get(ctx context.Context, load revocationLoader) ([]store.Revocation, error) {
	c.mu.Lock()
	now := time.Now()
	failing := c.failed != nil && c.failedOn == c.writes && now.Sub(c.failedAt) < revocationRetry
	if age := now.Sub(c.read); !c.read.IsZero() && c.listAt == c.writes && age < revocationTTL {
		list := c.list
		if age >= revocationRefresh && !failing && c.flight == nil {
			c.start(ctx, load, now)
		}
		c.mu.Unlock()
		return list, nil
	}
	if failing {
		err := c.failed
		c.mu.Unlock()
		return nil, err
	}
	f := c.flight
	// a read begun before a write here, or too long ago, may not hold what this caller must be refused for
	if f == nil || f.writes != c.writes || now.Sub(f.began) >= revocationTTL {
		f = c.start(ctx, load, now)
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.list, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// start begins a read; the caller holds the lock.
func (c *revocationCache) start(ctx context.Context, load revocationLoader, now time.Time) *revocationRead {
	f := &revocationRead{done: make(chan struct{}), began: now, writes: c.writes}
	c.flight = f
	ctx = context.WithoutCancel(ctx)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, revocationTimeout)
		defer cancel()
		defer func() {
			if v := recover(); v != nil { // not on a request's goroutine: nothing else would catch it
				f.err = fmt.Errorf("reading revocations: %v", v)
			}
			c.mu.Lock()
			if c.flight == f {
				c.flight = nil
			}
			switch {
			case f.err != nil:
				c.failed, c.failedAt, c.failedOn = f.err, time.Now(), f.writes
			case f.began.After(c.read) && f.writes >= c.listAt:
				c.list, c.read, c.listAt, c.failed = f.list, f.began, f.writes, nil
			}
			c.mu.Unlock()
			close(f.done)
		}()
		f.list, f.err = load(ctx)
	}()
	return f
}

// forget makes the next check read the database again (after this replica wrote a revocation).
func (c *revocationCache) forget() {
	c.mu.Lock()
	c.writes++
	c.mu.Unlock()
}

// revoked says whether a revocation covers the caller's token. A token without iat is never covered: maturad only
// accepts tokens from its realm, which always sets iat.
func (s *Server) revoked(ctx context.Context, p Principal) (bool, error) {
	if p.IssuedAt.IsZero() {
		return false, nil
	}
	list, err := s.revocations.get(ctx, s.store.RecentRevocations)
	if err != nil {
		return false, err
	}
	var actor uuid.UUID
	if p.Actor != nil {
		actor = p.Actor.ID
	}
	for _, r := range list {
		if r.Revokes(p.UserID, actor, p.TokenTenant, p.SessionID, p.IssuedAt) {
			return true, nil
		}
	}
	return false, nil
}

// revokedIn says whether the tenant revoked the person's tokens after the caller's was issued. A person's token is
// good in every organisation of theirs, whichever it names, so the organisation's routes ask this besides revoked.
func (s *Server) revokedIn(ctx context.Context, p Principal, tid uuid.UUID) (bool, error) {
	if p.IssuedAt.IsZero() {
		return false, nil
	}
	list, err := s.revocations.get(ctx, s.store.RecentRevocations)
	if err != nil {
		return false, err
	}
	for _, r := range list {
		if r.RevokesInTenant(p.UserID, tid, p.IssuedAt) {
			return true, nil
		}
	}
	return false, nil
}

// revokeTokens records a revocation and makes this replica see it at once.
// A revocation everywhere also forgets the organisations launches recorded for the ended session, or for every session
// of the person (launch.go).
func (s *Server) revokeTokens(ctx context.Context, sc store.Scope, tenantID, userID uuid.UUID, sessionID, reason string) error {
	_, err := s.store.RevokeTokens(ctx, sc, tenantID, userID, sessionID, reason)
	s.revocations.forget()
	if err == nil && tenantID == uuid.Nil && userID != uuid.Nil {
		err = s.store.ForgetLaunchChoices(ctx, userID, sessionID)
	}
	return err
}

// --- API ---------------------------------------------------------------------------------------------------------

// GET /v1/apps/{app}/revocations: the revocations an app's SDK loads at start (and may poll); webhooks and the
// change feed carry each new one as matura.revocation.created.
func (s *Server) appRevocations(w http.ResponseWriter, r *http.Request) {
	app, ok := ownApp(w, r)
	if !ok {
		return
	}
	list, err := s.store.AppRevocations(r.Context(), app)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(list), "window_seconds": int(s.store.RevocationRetention().Seconds())})
}

// POST /v1/tenants/{tid}/members/{uid}:revoke-tokens: owners and admins make every token of a member stop at once
// for this tenant (their sessions elsewhere are not touched).
func (s *Server) revokeMemberTokens(w http.ResponseWriter, r *http.Request, tid, uid uuid.UUID) {
	sc, me, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	target, err := s.store.MembershipOf(r.Context(), tid, uid)
	if err == nil && target.TenantRole == "owner" && me.TenantRole != "owner" {
		// repeated, it would shut an owner out of the organisation
		err = &store.OwnerOnlyError{Msg: "only the organisation's owners revoke an owner's tokens"}
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.revokeTokens(r.Context(), sc, tid, uid, "", store.RevokeRequested); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /admin/v1/users/{uid}:revoke-tokens: operators make every token of a user stop at once, everywhere.
func (s *Server) userAction(w http.ResponseWriter, r *http.Request) {
	raw, ok := strings.CutSuffix(r.PathValue("uid"), ":revoke-tokens")
	id, err := uuid.Parse(raw)
	if !ok || err != nil {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	if !principalFrom(r.Context()).Operator {
		problem(w, http.StatusForbidden, "forbidden", "operators only")
		return
	}
	if _, err := s.store.GetUser(r.Context(), id); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.revokeTokens(r.Context(), store.Scope{Operator: true}, uuid.Nil, id, "", store.RevokeRequested); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /v1/me/tokens:revoke: a person stops every token of their own, everywhere (a lost device).
func (s *Server) revokeMyTokens(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	if p.Actor != nil || p.Kind != "human" {
		problem(w, http.StatusForbidden, "forbidden", "only people revoke their own tokens")
		return
	}
	if err := s.revokeTokens(r.Context(), store.Scope{Operator: true}, uuid.Nil, p.UserID, "", store.RevokeRequested); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
