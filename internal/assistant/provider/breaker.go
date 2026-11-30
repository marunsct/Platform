// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Breaker stops sending requests to a provider that failed several times in a row, for a while, so that a dead
// model server costs each user one quick "unavailable" instead of a long wait (section 10). Failures of the
// request itself (a bad request, a refusal) do not count.
type Breaker struct {
	p         Provider
	threshold int
	open      time.Duration
	now       func() time.Time

	mu        sync.Mutex
	failures  int
	openUntil time.Time
}

// NewBreaker wraps p: threshold consecutive failures open it for open.
func NewBreaker(p Provider, threshold int, open time.Duration) *Breaker {
	return &Breaker{p: p, threshold: threshold, open: open, now: time.Now}
}

func (b *Breaker) Stream(ctx context.Context, req Request) (Stream, error) {
	b.mu.Lock()
	if b.now().Before(b.openUntil) {
		b.mu.Unlock()
		return nil, &Error{Code: CodeUnavailable, Message: "the model server failed several times; trying again shortly"}
	}
	b.mu.Unlock()
	s, err := b.p.Stream(ctx, req)
	if err != nil {
		b.record(err)
		return nil, err
	}
	return &breakerStream{Stream: s, b: b}, nil
}

func (b *Breaker) record(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var pe *Error
	if err == nil || !errors.As(err, &pe) || !pe.CountsForBreaker() {
		if err == nil {
			b.failures = 0
		}
		return
	}
	b.failures++
	if b.failures >= b.threshold {
		b.openUntil = b.now().Add(b.open)
		b.failures = 0
	}
}

type breakerStream struct {
	Stream
	b    *Breaker
	done bool
}

func (s *breakerStream) Next() bool {
	ok := s.Stream.Next()
	if !s.done {
		if ok && s.Stream.Event().Kind == EventDone {
			s.done = true
			s.b.record(nil)
		} else if !ok {
			s.done = true
			s.b.record(s.Stream.Err())
		}
	}
	return ok
}
