// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"context"
	"sync"
	"time"
)

// Store keeps sessions on the server, so that several processes can share them and a sign-out ends them at once. The kit
// has one in memory (NewMemoryStore); the README shows one over PostgreSQL. contents are sealed: the store learns nothing
// from them but their size. It must be safe for concurrent use. While it returns errors, requests get 503 and nobody is
// signed out.
type Store interface {
	// Get returns the contents of a session, or nil when there is none or its time is over.
	Get(ctx context.Context, id string) ([]byte, error)
	// Set writes a session, replacing what was there, for ttl. sid is its Keycloak session, for DeleteBySID; it may be "".
	Set(ctx context.Context, id, sid string, contents []byte, ttl time.Duration) error
	// Delete removes a session; one that is not there is no error.
	Delete(ctx context.Context, id string) error
	// DeleteBySID removes every session of a Keycloak session.
	DeleteBySID(ctx context.Context, sid string) error
	// Lock waits for an exclusive lock on the session, across processes, until ctx ends. The kit holds it for one call to
	// the realm: a lock that ends by itself must last 15 seconds or more.
	Lock(ctx context.Context, id string) (unlock func(), err error)
}

// NewMemoryStore returns a store in this process's memory: for tests, and for an app that runs as a single process and
// may forget its sessions when it restarts.
func NewMemoryStore() Store { return &memoryStore{sessions: map[string]stored{}} }

type stored struct {
	sid      string
	contents []byte
	until    time.Time
}

type memoryStore struct {
	locks locks

	mu       sync.Mutex
	sessions map[string]stored
	swept    time.Time
}

func (m *memoryStore) Get(_ context.Context, id string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok && time.Now().Before(s.until) {
		return s.contents, nil
	}
	return nil, nil
}

func (m *memoryStore) Set(_ context.Context, id, sid string, contents []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if now.Sub(m.swept) > time.Minute {
		m.swept = now
		for k, s := range m.sessions {
			if !now.Before(s.until) {
				delete(m.sessions, k)
			}
		}
	}
	m.sessions[id] = stored{sid, contents, now.Add(ttl)}
	return nil
}

func (m *memoryStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, id)
	return nil
}

func (m *memoryStore) DeleteBySID(_ context.Context, sid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, s := range m.sessions {
		if s.sid == sid && sid != "" {
			delete(m.sessions, k)
		}
	}
	return nil
}

func (m *memoryStore) Lock(ctx context.Context, id string) (func(), error) {
	return m.locks.lock(ctx, id)
}

// locks is one exclusive lock for each id, kept only while somebody holds or waits for it.
type locks struct {
	mu   sync.Mutex
	held map[string]*idLock
}

type idLock struct {
	turn  chan struct{} // holds one value while the lock is taken
	users int
}

func (l *locks) lock(ctx context.Context, id string) (unlock func(), err error) {
	l.mu.Lock()
	if l.held == nil {
		l.held = map[string]*idLock{}
	}
	e := l.held[id]
	if e == nil {
		e = &idLock{turn: make(chan struct{}, 1)}
		l.held[id] = e
	}
	e.users++
	l.mu.Unlock()
	leave := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if e.users--; e.users == 0 {
			delete(l.held, id)
		}
	}
	select {
	case e.turn <- struct{}{}:
		return sync.OnceFunc(func() { <-e.turn; leave() }), nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}
