// SPDX-License-Identifier: Apache-2.0

package events

import (
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Pool runs deliveries to many receivers at once, and one at a time to each, so a receiver's deliveries stay in
// order and a slow receiver holds up only itself. A bound on the workers a group (a tenant) may hold, and on those
// that go to receivers whose last turn was slow, keeps a few of them from taking every worker.
type Pool struct {
	workers, perGroup int
	slowAfter         time.Duration

	mu      sync.Mutex
	freed   *sync.Cond
	busy    map[uuid.UUID]uuid.UUID // receiver -> group
	groups  map[uuid.UUID]int
	slow    map[uuid.UUID]bool
	started map[uuid.UUID]uint64 // order of the last start, for fairness
	starts  uint64
	slowNow int
	again   map[uuid.UUID]bool // busy receivers that have more to be sent
	more    chan struct{}
}

// NewPool returns a pool of workers; perGroup bounds the workers one group holds (0: no bound), and receivers whose
// last turn took longer than slowAfter share at most half the workers.
func NewPool(workers, perGroup int, slowAfter time.Duration) *Pool {
	p := &Pool{workers: max(workers, 1), perGroup: perGroup, slowAfter: slowAfter, busy: map[uuid.UUID]uuid.UUID{},
		groups: map[uuid.UUID]int{}, slow: map[uuid.UUID]bool{}, started: map[uuid.UUID]uint64{},
		again: map[uuid.UUID]bool{}, more: make(chan struct{}, 1)}
	p.freed = sync.NewCond(&p.mu)
	return p
}

// Again says, from within a receiver's turn, that there is more for it: More is signalled once the turn has ended and
// the receiver can start again.
func (p *Pool) Again(receiver uuid.UUID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.again[receiver] = true
}

// More is signalled when a turn that called Again has ended.
func (p *Pool) More() <-chan struct{} { return p.more }

// Busy lists the receivers with a delivery in flight. Read what is due after calling it, leaving these out: a
// receiver not listed cannot start before the caller starts it, so what was read about it is current.
func (p *Pool) Busy() []uuid.UUID {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]uuid.UUID, 0, len(p.busy))
	for id := range p.busy {
		out = append(out, id)
	}
	return out
}

// Fair orders due receivers so those that waited longest for a worker come first.
func Fair[T any](p *Pool, due []T, id func(T) uuid.UUID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	slices.SortStableFunc(due, func(a, b T) int {
		x, y := p.started[id(a)], p.started[id(b)]
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
		return 0
	})
}

// TryGo runs fn for the receiver if it is idle and there is room, and says whether it did.
func (p *Pool) TryGo(receiver, group uuid.UUID, fn func()) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.start(receiver, group, fn)
}

// Go is TryGo, waiting for room. It must not be called for a receiver that is busy.
func (p *Pool) Go(receiver, group uuid.UUID, fn func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for !p.start(receiver, group, fn) {
		p.freed.Wait()
	}
}

// start is called with p.mu held.
func (p *Pool) start(receiver, group uuid.UUID, fn func()) bool {
	slow := p.slow[receiver]
	if _, busy := p.busy[receiver]; busy || len(p.busy) >= p.workers ||
		p.perGroup > 0 && p.groups[group] >= p.perGroup || slow && p.slowNow >= max(p.workers/2, 1) {
		return false
	}
	p.busy[receiver] = group
	p.groups[group]++
	if slow {
		p.slowNow++
	}
	p.starts++
	p.started[receiver] = p.starts
	go func() {
		begin := time.Now()
		defer func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			delete(p.busy, receiver)
			if p.groups[group]--; p.groups[group] == 0 {
				delete(p.groups, group)
			}
			if slow {
				p.slowNow--
			}
			if time.Since(begin) > p.slowAfter {
				p.slow[receiver] = true
			} else {
				delete(p.slow, receiver)
			}
			if p.again[receiver] {
				delete(p.again, receiver)
				select {
				case p.more <- struct{}{}:
				default: // signalled already, and not looked at yet
				}
			}
			p.freed.Broadcast()
		}()
		fn()
	}()
	return true
}

// Wait returns when no delivery is in flight.
func (p *Pool) Wait() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.busy) > 0 {
		p.freed.Wait()
	}
}
