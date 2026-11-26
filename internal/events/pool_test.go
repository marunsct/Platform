// SPDX-License-Identifier: Apache-2.0

package events

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestPool: one turn at a time per receiver, bounded in all, per group and for receivers that were slow.
func TestPool(t *testing.T) {
	p := NewPool(4, 2, 20*time.Millisecond)
	id := func(n byte) uuid.UUID { return uuid.UUID{n} }
	hold := make(chan struct{})
	block := func() { <-hold }
	if !p.TryGo(id(1), id(100), block) || p.TryGo(id(1), id(101), block) {
		t.Fatal("a receiver had two turns at once")
	}
	if !p.TryGo(id(2), id(100), block) || p.TryGo(id(3), id(100), block) {
		t.Fatal("a group held more than its share")
	}
	if !p.TryGo(id(4), id(104), block) || !p.TryGo(id(5), id(105), block) || p.TryGo(id(6), id(106), block) {
		t.Fatal("the worker bound does not hold")
	}
	if len(p.Busy()) != 4 {
		t.Fatalf("busy: %v", p.Busy())
	}
	time.Sleep(30 * time.Millisecond)
	close(hold) // all four turns were slow
	p.Wait()
	hold = make(chan struct{})
	if !p.TryGo(id(1), id(1), block) || !p.TryGo(id(2), id(2), block) || p.TryGo(id(4), id(4), block) {
		t.Fatal("slow receivers took more than half the workers")
	}
	if !p.TryGo(id(7), id(7), block) || !p.TryGo(id(8), id(8), block) {
		t.Fatal("no room left for others")
	}
	close(hold)
	p.Wait()
	p.Go(id(1), id(1), func() {}) // a quick turn clears the mark
	p.Wait()
	due := []uuid.UUID{id(1), id(8), id(9)}
	Fair(p, due, func(u uuid.UUID) uuid.UUID { return u })
	if due[0] != id(9) || due[1] != id(8) || due[2] != id(1) {
		t.Fatalf("order: %v", due)
	}
}
