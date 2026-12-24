// SPDX-License-Identifier: Apache-2.0

// Package held keeps what maturad answered for each tenant, for the routers of the SDK (maturapg.TenantPool,
// matura.TenantKeys): credentials are renewed beside the callers, one fetch per tenant at a time, and a refusal is
// remembered for a moment.
package held

import (
	"context"
	"sync"
	"time"
)

const (
	// Retry is the pause after a refresh that failed because maturad could not be reached.
	Retry = 5 * time.Second
	// Remembered is the longest a refusal answers without asking maturad again.
	Remembered = 5 * time.Second
	// Limit is how long a value is used at most while maturad cannot be reached.
	Limit = time.Hour
	// patience is how long a caller waits for the refresh of a value older than MaxAge but still valid: a maturad that
	// has not answered by then counts as one that cannot be reached.
	patience = time.Second
	// fetchTime bounds one fetch, which no caller's context does.
	fetchTime = 10 * time.Second
	// swept is how many remembered refusals there are before the expired ones are cleared out.
	swept = 1000
)

// Cache holds one value for each tenant. Set the functions before the first Get. It is safe for concurrent use.
//
// A value is given at once until it is MaxAge old, and from three quarters of that on it is renewed beside the callers.
// So a tenant in steady use never waits, and what maturad decided meanwhile (a suspension) holds within MaxAge. An older
// one waits for its renewal, and is given only when maturad cannot be reached, until it expires or is Limit old.
type Cache[T any] struct {
	MaxAge time.Duration
	Now    func() time.Time
	// Fetch asks maturad; expires is when the value stops being valid. Its context is not the caller's.
	Fetch func(ctx context.Context, tenant string) (value T, expires time.Time, err error)
	// Judge says what a failed fetch means: the error callers get, whether it may pass (a value held is then still
	// used), and for how long to remember one that does not pass (0, or longer than Remembered: Remembered).
	Judge func(tenant string, err error) (answer error, passing bool, remember time.Duration)
	// Changing is the error for a tenant that was forgotten each time it was fetched.
	Changing func(tenant string) error
	// Refused, when set, is told of each tenant whose value was dropped because maturad refused it.
	Refused func(tenant string)
	// Kept is told of a refresh that failed while the value held is still used.
	Kept func(tenant string, err error)

	mu         sync.Mutex
	entries    map[string]*entry[T]
	refusals   map[string]refusal
	generation map[string]uint64
	flights    map[string]*flight[T]
}

type entry[T any] struct {
	value      T
	refreshAt  time.Time // renew beside the callers after this
	waitAt     time.Time // callers wait for the renewal after this
	validUntil time.Time
}

type refusal struct {
	err   error
	until time.Time
}

type flight[T any] struct {
	done  chan struct{}
	value T
	err   error
}

// Get returns the tenant's value, or why there is none.
func (c *Cache[T]) Get(ctx context.Context, tenant string) (T, error) {
	var none T
	c.mu.Lock()
	now := c.Now()
	if r, ok := c.refusals[tenant]; ok && now.Before(r.until) {
		c.mu.Unlock()
		return none, r.err
	}
	e := c.entries[tenant]
	valid := e != nil && now.Before(e.validUntil)
	if valid && now.Before(e.refreshAt) {
		defer c.mu.Unlock()
		return e.value, nil
	}
	f := c.flights[tenant]
	if f == nil {
		f = &flight[T]{done: make(chan struct{})}
		if c.flights == nil {
			c.flights = map[string]*flight[T]{}
		}
		c.flights[tenant] = f
		go c.fly(context.WithoutCancel(ctx), tenant, f)
	}
	if valid && now.Before(e.waitAt) {
		defer c.mu.Unlock()
		return e.value, nil
	}
	c.mu.Unlock()
	var enough <-chan time.Time
	if valid {
		timer := time.NewTimer(patience)
		defer timer.Stop()
		enough = timer.C
	}
	for {
		select {
		case <-f.done:
			return f.value, f.err
		case <-ctx.Done():
			return none, ctx.Err()
		case <-enough:
			c.mu.Lock()
			if c.entries[tenant] == e { // not forgotten meanwhile
				defer c.mu.Unlock()
				e.waitAt = c.Now().Add(Retry)
				return e.value, nil
			}
			c.mu.Unlock()
			enough = nil
		}
	}
}

// fly fetches until the answer does not predate a Forget, and gives it to everyone waiting.
func (c *Cache[T]) fly(ctx context.Context, tenant string, f *flight[T]) {
	refused := false
	for range 3 {
		c.mu.Lock()
		generation := c.generation[tenant]
		c.mu.Unlock()
		value, expires, err := c.fetch(ctx, tenant)
		c.mu.Lock()
		if c.generation[tenant] == generation {
			f.value, f.err, refused = c.settle(tenant, value, expires, err)
			delete(c.flights, tenant)
			c.mu.Unlock()
			if refused && c.Refused != nil {
				c.Refused(tenant)
			}
			close(f.done)
			return
		}
		c.mu.Unlock()
	}
	c.mu.Lock()
	delete(c.flights, tenant)
	c.mu.Unlock()
	f.err = c.Changing(tenant)
	close(f.done)
}

func (c *Cache[T]) fetch(ctx context.Context, tenant string) (T, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTime)
	defer cancel()
	return c.Fetch(ctx, tenant)
}

// settle keeps what a fetch brought and says what its callers get. c.mu is held.
func (c *Cache[T]) settle(tenant string, value T, expires time.Time, err error) (T, error, bool) {
	var none T
	now := c.Now()
	if err == nil {
		left := max(expires.Sub(now), 0)
		age := min(c.MaxAge, left)
		if c.entries == nil {
			c.entries = map[string]*entry[T]{}
		}
		c.entries[tenant] = &entry[T]{value: value, refreshAt: now.Add(age * 3 / 4), waitAt: now.Add(age),
			validUntil: now.Add(min(left, Limit))}
		delete(c.refusals, tenant)
		return value, nil, false
	}
	answer, passing, remember := c.Judge(tenant, err)
	if passing {
		if e := c.entries[tenant]; e != nil && now.Before(e.validUntil) {
			e.refreshAt, e.waitAt = now.Add(Retry), e.validUntil
			c.Kept(tenant, err)
			return e.value, nil, false
		}
		delete(c.entries, tenant)
		return none, answer, false
	}
	delete(c.entries, tenant)
	if remember <= 0 || remember > Remembered {
		remember = Remembered
	}
	if c.refusals == nil {
		c.refusals = map[string]refusal{}
	}
	if len(c.refusals) >= swept {
		for t, r := range c.refusals {
			if !now.Before(r.until) {
				delete(c.refusals, t)
			}
		}
	}
	c.refusals[tenant] = refusal{err: answer, until: now.Add(remember)}
	return none, answer, true
}

// Forget drops what is held of a tenant, a refusal included: the next Get asks maturad, and an answer under way that
// may predate this is not used.
func (c *Cache[T]) Forget(tenant string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, tenant)
	delete(c.refusals, tenant)
	if c.generation == nil {
		c.generation = map[string]uint64{}
	}
	c.generation[tenant]++
}

// Expire has the tenant's value asked for again before it is used, when it is one that match recognises.
func (c *Cache[T]) Expire(tenant string, match func(T) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[tenant]; e != nil && match(e.value) {
		e.refreshAt, e.waitAt = time.Time{}, time.Time{}
	}
}
