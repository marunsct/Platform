// SPDX-License-Identifier: Apache-2.0

// Package audit streams tenants' audit logs, and the installation's own, to the destinations they configure (TS9,
// technical specification §13).
package audit

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/events"
	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/outbound"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

const streamLock = 7351006

// Streamer delivers each destination's new audit events in chain order, a batch per request, signed like
// webhooks. Every maturad replica runs one; an advisory lock makes exactly one of them active.
type Streamer struct {
	Store    *store.Store
	Keys     secrets.KeyManager
	Client   *http.Client // destinations are tenant-supplied: default outbound.Policy{} (public addresses), 10 s
	Log      *slog.Logger
	Interval time.Duration // between rounds; default 1 s
	Batch    int           // events per request; default 100
	Workers  int           // destinations delivered to at once; default 16, two per tenant
	Budget   time.Duration // the longest one delivery may take; default 10 s
	// KeyTTL is how long an opened signing secret is kept, so that a tenant's key service is not asked for every
	// batch; default events.DefaultKeyTTL, negative: not kept.
	KeyTTL time.Duration

	cache *events.KeyCache
}

func (s *Streamer) defaults() {
	if s.Client == nil {
		s.Client = outbound.Policy{}.Client(10 * time.Second)
	}
	if s.Interval == 0 {
		s.Interval = time.Second
	}
	if s.Batch == 0 {
		s.Batch = 100
	}
	if s.Workers == 0 {
		s.Workers = 16
	}
	if s.Budget == 0 {
		s.Budget = 10 * time.Second
	}
	if s.Log == nil {
		s.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if s.cache == nil && s.KeyTTL >= 0 {
		s.cache = events.NewKeyCache(cmp.Or(s.KeyTTL, events.DefaultKeyTTL))
	}
}

// keys is the key manager destinations' signing secrets are opened with: Keys, through the cache.
func (s *Streamer) keys() secrets.KeyManager {
	if s.cache == nil {
		return s.Keys
	}
	return s.cache.Wrap(s.Keys)
}

// Run loops until ctx ends, taking over when the active replica goes away.
func (s *Streamer) Run(ctx context.Context) {
	s.defaults()
	stats.Standing(stats.AuditStream)
	for ctx.Err() == nil {
		lctx, release, ok, err := s.Store.TryLeader(ctx, streamLock)
		if err != nil && ctx.Err() == nil {
			s.Log.Warn("audit stream: leader check failed", "err", err)
		}
		if ok {
			done := stats.Leading(stats.AuditStream)
			s.lead(lctx)
			done()
			release()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// lead delivers until ctx ends, and returns only when no delivery is in flight, so the next leader cannot deliver
// to a destination at the same time.
func (s *Streamer) lead(ctx context.Context) {
	pool := s.pool()
	defer pool.Wait()
	tick := time.NewTicker(s.Interval)
	defer tick.Stop()
	for {
		err := s.dispatch(ctx, pool, pool.TryGo)
		if ctx.Err() == nil {
			stats.Round(stats.AuditStream, err)
			if err != nil {
				s.Log.Warn("audit stream round failed", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Round makes one delivery pass over due destinations and waits for it. Tests call it directly.
func (s *Streamer) Round(ctx context.Context) error {
	s.defaults()
	pool := s.pool()
	defer pool.Wait()
	return s.dispatch(ctx, pool, func(receiver, group uuid.UUID, fn func()) bool {
		pool.Go(receiver, group, fn)
		return true
	})
}

func (s *Streamer) pool() *events.Pool { return events.NewPool(s.Workers, 2, 2*time.Second) }

// dispatch hands each due destination without a delivery in flight to start.
func (s *Streamer) dispatch(ctx context.Context, pool *events.Pool, start func(receiver, group uuid.UUID, fn func()) bool) error {
	due, err := s.Store.DueAuditSinks(ctx, pool.Busy(), 500)
	if err != nil {
		return err
	}
	events.Fair(pool, due, func(a store.AuditSink) uuid.UUID { return a.ID })
	for _, d := range due {
		start(d.ID, d.TenantID, func() {
			if err := s.deliver(ctx, d); err != nil && ctx.Err() == nil {
				s.Log.Warn("audit delivery or its bookkeeping failed", "sink", d.ID, "err", err)
			}
		})
	}
	return nil
}

func (s *Streamer) deliver(ctx context.Context, d store.AuditSink) error {
	key, err := s.Store.AuditSinkKey(ctx, s.keys(), d)
	if err != nil {
		return err
	}
	evs, err := s.Store.AuditChain(ctx, store.Scope{Operator: true}, d.TenantID, d.Cursor, s.Batch, nil, nil)
	if err != nil || len(evs) == 0 {
		return err
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	for _, e := range evs {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	first, last := evs[0].Seq, evs[len(evs)-1].Seq
	attempt, cancel := context.WithTimeout(ctx, s.Budget)
	defer cancel()
	status, err := s.post(attempt, d, key, first, last, body.Bytes())
	// what the receiver answered is recorded even when the streamer is stopping
	book, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer done()
	if err != nil {
		if ctx.Err() != nil {
			return nil // interrupted, not the receiver's failure
		}
		s.Log.Info("audit delivery failed", "sink", d.ID, "status", status, "err", err)
		// the tenant learns the class of failure only: dial and certificate errors would tell it about the network
		msg := "unreachable"
		if status != 0 {
			msg = fmt.Sprintf("receiver answered %d", status)
		}
		return s.Store.AuditSinkFailed(book, d.ID, status, msg)
	}
	return s.Store.AuditSinkDelivered(book, d.ID, last, len(evs))
}

// post sends one batch as NDJSON. Any 2xx acknowledges it; redirects are not followed. A destination of the
// installation log is sent no Matura-Audit-Tenant.
func (s *Streamer) post(ctx context.Context, d store.AuditSink, key []byte, first, last int64, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.URL, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	req.Header.Set("User-Agent", "matura-audit/1")
	req.Header.Set("Matura-Audit-Sink", d.ID.String())
	if d.TenantID != uuid.Nil {
		req.Header.Set("Matura-Audit-Tenant", d.TenantID.String())
	}
	req.Header.Set("Matura-Audit-Seq", strconv.FormatInt(first, 10)+"-"+strconv.FormatInt(last, 10))
	req.Header.Set("Matura-Signature", events.Sign(key, time.Now(), body))
	res, err := s.Client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return res.StatusCode, fmt.Errorf("receiver answered %d", res.StatusCode)
	}
	return res.StatusCode, nil
}
