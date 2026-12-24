// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// TestBreakerCauses: what opens the breaker is a provider that does not work, not a caller that stopped waiting or a
// limit on the requests.
func TestBreakerCauses(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	try := func(ctx context.Context, p *scripted) *Breaker {
		b := NewBreaker(p, 3, time.Minute)
		b.now = func() time.Time { return now }
		for range 3 {
			if s, err := b.Stream(ctx, Request{}); err == nil {
				for s.Next() {
				}
			}
		}
		return b
	}
	open := func(b *Breaker) bool {
		_, err := b.Stream(context.Background(), Request{})
		var pe *Error
		return errors.As(err, &pe) && pe.Code == CodeUnavailable
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	late := &Error{Code: CodeTimeout}
	if open(try(ended, &scripted{err: late})) {
		t.Error("the turn's own end opened the breaker")
	}
	if open(try(ended, &scripted{events: []Event{{Kind: EventText, Text: "x"}}, streamErr: late})) {
		t.Error("the turn's own end in the middle of a stream opened the breaker")
	}
	if !open(try(context.Background(), &scripted{err: late})) {
		t.Error("a provider that does not answer in time did not open the breaker")
	}
	if open(try(context.Background(), &scripted{err: &Error{Code: CodeRateLimited, Status: 429}})) {
		t.Error("three 429s opened the breaker")
	}
}

// TestBreakerWaitsAsAsked: after a 429 with a Retry-After no request is sent until then, for a minute at most.
func TestBreakerWaitsAsAsked(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	for asked, want := range map[time.Duration]time.Duration{20 * time.Second: 20 * time.Second, time.Hour: time.Minute} {
		p := &scripted{err: &Error{Code: CodeRateLimited, Status: 429, RetryAfter: asked}}
		b := NewBreaker(p, 3, time.Minute)
		at := now
		b.now = func() time.Time { return at }
		_, _ = b.Stream(context.Background(), Request{})
		at = now.Add(5 * time.Second)
		_, err := b.Stream(context.Background(), Request{})
		var pe *Error
		if !errors.As(err, &pe) || pe.Code != CodeRateLimited || pe.RetryAfter != want-5*time.Second || p.calls != 1 {
			t.Fatalf("while waiting: %+v after %d requests", pe, p.calls)
		}
		p.err, p.events = nil, []Event{{Kind: EventDone, Stop: StopEnd}}
		at = now.Add(want)
		if _, err := b.Stream(context.Background(), Request{}); err != nil || p.calls != 2 {
			t.Fatalf("after waiting: %v after %d requests", err, p.calls)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	for v, want := range map[string]time.Duration{"": 0, "7": 7 * time.Second, " 7 ": 7 * time.Second, "-3": 0, "soon": 0,
		"Wed, 21 Oct 2015 07:28:00 GMT": 0} {
		if got := RetryAfter(http.Header{"Retry-After": {v}}); got != want {
			t.Errorf("%q: %s, want %s", v, got, want)
		}
	}
	in := time.Now().Add(time.Minute).UTC().Format(http.TimeFormat)
	if got := RetryAfter(http.Header{"Retry-After": {in}}); got < 50*time.Second || got > time.Minute {
		t.Errorf("%q: %s", in, got)
	}
}
