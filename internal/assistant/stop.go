// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// Stopping a turn: a dropped connection does not end it, the person's Stop does. The request marks the turn's lease;
// the replica that runs the turn is told at once when the request arrived there, and otherwise reads the mark every
// stopPoll. Its context then ends, and with it the request to the model or the read that is running.

const (
	stopPoll = time.Second
	// stopWait is how long StopTurn waits for the turn to store what it has and give its lease back.
	stopWait = 5 * time.Second
)

var errStopped = errors.New("the person stopped this answer")

// running are the turns of this replica that can be stopped, by their lease's token.
type running struct {
	mu sync.Mutex
	of map[uuid.UUID]chan struct{}
}

// add returns the channel that is closed when the turn is asked to stop.
func (r *running) add(token uuid.UUID) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.of == nil {
		r.of = map[uuid.UUID]chan struct{}{}
	}
	c := make(chan struct{})
	r.of[token] = c
	return c
}

func (r *running) stop(token uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.of[token]; ok {
		close(c)
		delete(r.of, token)
	}
}

func (r *running) remove(token uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.of, token)
}

// StopTurn ends the person's running answer in the conversation, on whichever replica it runs. It returns once the
// answer has ended (what there is of it is stored, its use is counted, and the next message is taken), or after
// stopWait. False means that no answer was running there.
func (s *Service) StopTurn(ctx context.Context, p Principal, conversation uuid.UUID) (bool, error) {
	token, err := s.o.Store.StopTurn(ctx, p, conversation)
	if errors.Is(err, store.ErrNotFound) {
		return false, problem(http.StatusNotFound, CodeNotFound, "no such conversation")
	}
	if err != nil || token == uuid.Nil {
		return false, err
	}
	s.running.stop(token)
	ctx, cancel := context.WithTimeout(ctx, stopWait)
	defer cancel()
	for ctx.Err() == nil {
		if held, _, err := s.o.Store.TurnState(ctx, p, token); err == nil && !held {
			break
		}
		pause(ctx, 50*time.Millisecond)
	}
	return true, nil
}

// watch ends the turn's context with errStopped when the turn is asked to stop. The function it returns ends the watch
// and waits for it.
func (t *Turn) watch(ctx context.Context, cancel context.CancelCauseFunc) func() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(t.s.stopPoll)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.stop:
				cancel(errStopped)
				return
			case <-tick.C:
				if t.marked(ctx) {
					cancel(errStopped)
					return
				}
			}
		}
	}()
	return func() {
		cancel(nil)
		<-done
	}
}

// marked says whether the turn's lease is marked to stop.
func (t *Turn) marked(ctx context.Context) bool {
	_, stop, err := t.s.o.Store.TurnState(ctx, t.req.Principal, t.lease)
	return err == nil && stop
}

// stopped says whether the turn was asked to stop, before it does something more, and then ends its context.
func (t *Turn) stopped(ctx context.Context, cancel context.CancelCauseFunc) bool {
	select {
	case <-t.stop:
	default:
		if ctx.Err() != nil {
			return wasStopped(ctx)
		}
		if !t.marked(ctx) {
			return false
		}
	}
	cancel(errStopped)
	return wasStopped(ctx)
}

func wasStopped(ctx context.Context) bool { return errors.Is(context.Cause(ctx), errStopped) }

// cutShort ends the answer of a turn whose context ended: the person stopped it, or its time ran out.
func cutShort(ctx context.Context, text *strings.Builder, emit func(Event)) string {
	stop, why := StopTimeout, timeoutText
	if wasStopped(ctx) {
		stop, why = StopStopped, stoppedText
	}
	text.WriteString(why)
	emit(Event{EventText, map[string]string{"text": why}})
	return stop
}
