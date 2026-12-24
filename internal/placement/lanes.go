// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"context"
	"sync"

	"github.com/google/uuid"
)

// The leading provisioner works in two lanes: one changes organisations' logins (a suspension, the return from one, new
// limits), the other does everything else. A suspension therefore waits neither behind storage that is slow to make or
// to drop nor behind a long deletion, on the same instance or another. What the lanes must never do is work on one
// organisation's storage at once: a login changed while its role is dropped, or given a password. lanes says which
// organisations are being worked on.
//
// Not an organisation's storage, and so not held: the logins that the app's shared tenants have in common, which the
// first lane never touches, and an isolation check, which only reads the app's own database.
type lanes struct {
	mu   sync.Mutex
	held map[uuid.UUID]chan struct{} // closed when the organisation is let go
	// freed has room for one word that an organisation was let go: its login may have waited for that
	freed chan struct{}
}

func (l *lanes) init() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.freed == nil {
		l.held, l.freed = map[uuid.UUID]chan struct{}{}, make(chan struct{}, 1)
	}
}

// next has pick choose a job of an organisation that is not held, and holds that organisation (none when pick names
// uuid.Nil) until done is called. No organisation is let go or held while pick chooses: what it reads of one that is
// free is what the last work on it recorded.
func (l *lanes) next(pick func(held []uuid.UUID) (uuid.UUID, error)) (done func(), err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	held := make([]uuid.UUID, 0, len(l.held))
	for id := range l.held {
		held = append(held, id)
	}
	org, err := pick(held)
	if err != nil {
		return nil, err
	}
	return l.hold(org), nil
}

// wait holds an organisation as soon as nobody else does. A lane waits only while it holds none itself.
func (l *lanes) wait(ctx context.Context, org uuid.UUID) (done func(), err error) {
	for {
		l.mu.Lock()
		other, taken := l.held[org]
		if !taken {
			defer l.mu.Unlock()
			return l.hold(org), nil
		}
		l.mu.Unlock()
		select {
		case <-other:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// hold is called with mu locked.
func (l *lanes) hold(org uuid.UUID) (done func()) {
	if org == uuid.Nil {
		return func() {}
	}
	gone := make(chan struct{})
	l.held[org] = gone
	return func() {
		l.mu.Lock()
		delete(l.held, org)
		l.mu.Unlock()
		close(gone)
		select {
		case l.freed <- struct{}{}:
		default: // it is said already
		}
	}
}
