// SPDX-License-Identifier: Apache-2.0

package events

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

const relayLock = 7351003

// Relay sequences the outbox, delivers webhooks in order per endpoint, and prunes rows past the feed horizon.
// Every maturad replica runs one; an advisory lock makes exactly one of them active.
type Relay struct {
	Store    *store.Store
	Keys     secrets.KeyManager
	Source   string       // CloudEvents source, e.g. matura://installation/main
	Client   *http.Client // 10 s timeout by default
	Log      *slog.Logger
	Interval time.Duration // between rounds; default 500 ms
	GiveUp   time.Duration // retry one event this long, then skip it; default 24 h
	// Keep is the outbox retention (feed horizon), default 30 days. An endpoint the feed has pruned past, or to which
	// nothing could be delivered for this long, is marked failed.
	Keep    time.Duration
	Workers int // endpoints delivered to at once; default 16
	// Budget is how long one turn may go on starting deliveries to an endpoint before it gives up its worker;
	// default 10 s.
	Budget time.Duration
}

func (r *Relay) defaults() {
	if r.Client == nil {
		r.Client = &http.Client{Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if r.Interval == 0 {
		r.Interval = 500 * time.Millisecond
	}
	if r.GiveUp == 0 {
		r.GiveUp = 24 * time.Hour
	}
	if r.Keep == 0 {
		r.Keep = 30 * 24 * time.Hour
	}
	if r.Workers == 0 {
		r.Workers = 16
	}
	if r.Budget == 0 {
		r.Budget = 10 * time.Second
	}
	if r.Source == "" {
		r.Source = "matura://installation/main"
	}
	if r.Log == nil {
		r.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
}

// Run loops until ctx ends, taking over when the active replica goes away.
func (r *Relay) Run(ctx context.Context) {
	r.defaults()
	for ctx.Err() == nil {
		lctx, release, ok, err := r.Store.TryLeader(ctx, relayLock)
		if err != nil && ctx.Err() == nil {
			r.Log.Warn("relay: leader check failed", "err", err)
		}
		if ok {
			r.lead(lctx)
			release()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// lead sequences and delivers until ctx ends, and returns only when no delivery is in flight, so the next leader
// cannot deliver to an endpoint at the same time.
func (r *Relay) lead(ctx context.Context) {
	pool := r.pool()
	defer pool.Wait()
	// pruning has a loop of its own: however long it takes, deliveries go on
	var pruning sync.WaitGroup
	pruning.Add(1)
	go func() {
		defer pruning.Done()
		r.pruneHourly(ctx)
	}()
	defer pruning.Wait()
	tick := time.NewTicker(r.Interval)
	defer tick.Stop()
	for {
		if err := r.dispatch(ctx, pool, pool.TryGo); err != nil && ctx.Err() == nil {
			r.Log.Warn("relay round failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// pruneHourly drops what the feed and the revocation list no longer keep, at once and then every hour.
func (r *Relay) pruneHourly(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		n, err := r.Store.PruneOutbox(ctx, r.Keep)
		if n > 0 {
			r.Log.Info("outbox pruned", "rows", n)
		}
		if err != nil && ctx.Err() == nil {
			r.Log.Warn("outbox prune failed", "err", err)
		}
		if n, err := r.Store.PruneRevocations(ctx); err != nil {
			if ctx.Err() == nil {
				r.Log.Warn("revocation prune failed", "err", err)
			}
		} else if n > 0 {
			r.Log.Info("revocations pruned", "rows", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Round sequences new outbox rows, makes one delivery pass over due endpoints and waits for it. Tests call it
// directly.
func (r *Relay) Round(ctx context.Context) error {
	r.defaults()
	pool := r.pool()
	defer pool.Wait()
	return r.dispatch(ctx, pool, func(receiver, group uuid.UUID, fn func()) bool {
		pool.Go(receiver, group, fn)
		return true
	})
}

func (r *Relay) pool() *Pool { return NewPool(r.Workers, 0, 2*time.Second) }

// dispatch sequences new outbox rows and hands each due endpoint without a delivery in flight to start. It never
// waits for a receiver, so a slow one delays neither sequencing nor other endpoints.
func (r *Relay) dispatch(ctx context.Context, pool *Pool, start func(receiver, group uuid.UUID, fn func()) bool) error {
	if _, err := r.Store.Sequence(ctx); err != nil {
		return err
	}
	lost, err := r.Store.FailLostWebhooks(ctx, pool.Busy())
	if err != nil {
		return err
	}
	for _, id := range lost {
		r.Log.Error("webhook endpoint failed: events it had not received were pruned from the change feed", "endpoint", id)
	}
	due, err := r.Store.DueWebhooks(ctx, pool.Busy(), 500)
	if err != nil {
		return err
	}
	Fair(pool, due, func(h store.DueWebhook) uuid.UUID { return h.ID })
	for _, h := range due {
		start(h.ID, h.ID, func() {
			if err := r.deliver(ctx, h); err != nil && ctx.Err() == nil {
				r.Log.Warn("webhook delivery or its bookkeeping failed", "endpoint", h.ID, "err", err)
			}
		})
	}
	return nil
}

// deliver sends an endpoint its next events, one at a time and in order.
func (r *Relay) deliver(ctx context.Context, h store.DueWebhook) error {
	key, err := r.Store.DueWebhookKey(ctx, r.Keys, h, r.Keep)
	if err != nil {
		return err
	}
	changes, next, err := r.Store.Changes(ctx, h.AppRef, h.Cursor, 100)
	if err != nil {
		return err
	}
	// what the receiver answered is recorded even when the relay is stopping
	keep := context.WithoutCancel(ctx)
	began := time.Now()
	done := 0
	for _, c := range changes {
		if done > 0 && (ctx.Err() != nil || time.Since(began) > r.Budget) {
			next = changes[done-1].Seq // the rest in a later turn
			break
		}
		status, err := r.post(ctx, h.URL, key, FromChange(r.Source, c))
		if err != nil {
			if done > 0 {
				if err := r.Store.WebhookDelivered(keep, h.ID, changes[done-1].Seq, done, time.Now()); err != nil {
					return err
				}
			}
			if ctx.Err() != nil {
				return nil // interrupted, not the receiver's failure
			}
			r.Log.Info("webhook delivery failed", "endpoint", h.ID, "event", c.ID, "status", status, "err", err)
			return r.Store.WebhookFailed(keep, h.ID, c.Seq, status, err.Error(), r.GiveUp, r.Keep)
		}
		done++
	}
	if next == h.Cursor && done == 0 {
		return nil // nothing new; stays due and is looked at next round
	}
	return r.Store.WebhookDelivered(keep, h.ID, next, done, time.Now())
}

// post sends one event. Any 2xx is success; redirects are not followed.
func (r *Relay) post(ctx context.Context, url string, key []byte, e Envelope) (int, error) {
	body, err := json.Marshal(e)
	if err != nil {
		return 0, err
	}
	return Post(ctx, r.Client, url, key, e.ID, body)
}

// Post delivers a signed body to a webhook URL.
func Post(ctx context.Context, c *http.Client, url string, key []byte, eventID string, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/cloudevents+json")
	req.Header.Set("User-Agent", "matura-webhooks/1")
	req.Header.Set("Matura-Event-Id", eventID)
	req.Header.Set("Matura-Signature", Sign(key, time.Now(), body))
	res, err := c.Do(req)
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
