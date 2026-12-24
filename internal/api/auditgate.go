// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Reading a whole audit chain is the most work one request can ask for, so a replica reads each chain for one request
// of a kind at a time, and at most maxChainReads chains.

const maxChainReads = 4

// how long a refused caller is told to wait: about what a verification takes at most, and a guess for an export
const (
	verifyRetry = fullCheckBudget
	exportRetry = 30 * time.Second
)

// chainGate holds the chains being read for one kind of work; the zero value is ready for use.
type chainGate struct {
	mu   sync.Mutex
	busy map[uuid.UUID]bool
}

// enter takes a place for the chain, which leave gives back, or answers 429.
func (g *chainGate) enter(w http.ResponseWriter, chain uuid.UUID, retry time.Duration) bool {
	g.mu.Lock()
	ok := !g.busy[chain] && len(g.busy) < maxChainReads
	if ok {
		if g.busy == nil {
			g.busy = map[uuid.UUID]bool{}
		}
		g.busy[chain] = true
	}
	g.mu.Unlock()
	if !ok {
		rateLimited(w, "audit", retry)
	}
	return ok
}

func (g *chainGate) leave(chain uuid.UUID) {
	g.mu.Lock()
	delete(g.busy, chain)
	g.mu.Unlock()
}
