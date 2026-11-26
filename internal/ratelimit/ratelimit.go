// SPDX-License-Identifier: Apache-2.0

// Package ratelimit holds in-memory token buckets, one per key (technical specification §9.4). Each replica counts
// on its own.
package ratelimit

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Limit is a sustained rate and how much of it may be used at once. The zero value means no limit.
type Limit struct {
	Rate  float64 // tokens added per second
	Burst int     // bucket size
}

// Parse reads "<requests per second>:<burst>", such as "10:40" or "0.5:20", or "off".
func Parse(s string) (Limit, error) {
	if strings.EqualFold(s, "off") {
		return Limit{}, nil
	}
	r, b, _ := strings.Cut(s, ":")
	rate, err1 := strconv.ParseFloat(r, 64)
	burst, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil || !(rate > 0) || math.IsInf(rate, 0) || burst < 1 {
		return Limit{}, fmt.Errorf(`want "<requests per second>:<burst>" such as 10:40, or off; got %q`, s)
	}
	return Limit{Rate: rate, Burst: burst}, nil
}

// maxKeys bounds the memory callers can make a Limiter use.
const maxKeys = 50_000

type bucket struct {
	tokens float64
	at     time.Time
}

// Limiter applies one Limit to each key. A nil Limiter allows everything.
type Limiter struct {
	limit Limit
	now   func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	swept   time.Time
}

// New returns a Limiter for l, or nil when l is no limit.
func New(l Limit) *Limiter {
	if l.Rate <= 0 {
		return nil
	}
	return &Limiter{limit: l, now: time.Now, buckets: map[string]*bucket{}}
}

// Take uses one of key's tokens. Without one it reports false and how long until there is one.
func (l *Limiter) Take(key string) (ok bool, retry time.Duration) {
	if l == nil {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[key]
	if b == nil {
		l.makeRoom(now)
		b = &bucket{tokens: float64(l.limit.Burst), at: now}
		l.buckets[key] = b
	}
	l.refill(b, now)
	if b.tokens < 1 {
		return false, time.Duration((1 - b.tokens) / l.limit.Rate * float64(time.Second))
	}
	b.tokens--
	return true, 0
}

// Return gives back a token taken for something that turned out not to count.
func (l *Limiter) Return(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.buckets[key]; b != nil {
		b.tokens = min(b.tokens+1, float64(l.limit.Burst))
	}
}

func (l *Limiter) refill(b *bucket, now time.Time) {
	if d := now.Sub(b.at); d > 0 {
		b.tokens = min(b.tokens+d.Seconds()*l.limit.Rate, float64(l.limit.Burst))
		b.at = now
	}
}

// makeRoom forgets full buckets (they are the same as new ones) once a minute, and keeps the map within maxKeys.
func (l *Limiter) makeRoom(now time.Time) {
	if len(l.buckets) < maxKeys && now.Sub(l.swept) < time.Minute {
		return
	}
	l.swept = now
	for k, b := range l.buckets {
		if l.refill(b, now); b.tokens >= float64(l.limit.Burst) {
			delete(l.buckets, k)
		}
	}
	// still full of active keys: drop a tenth, so that this does not run for every new key
	if len(l.buckets) >= maxKeys {
		n := maxKeys / 10
		for k := range l.buckets {
			if n == 0 {
				break
			}
			delete(l.buckets, k)
			n--
		}
	}
}
