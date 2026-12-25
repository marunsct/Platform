// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// The app's own actions in the organisation's audit log (technical specification §13.5).

// AuditEvent is one action of the app. Name people with For and never in ID, Summary or Data: once a person is erased,
// the audit log hides their name and address only where they are a whole value, not inside a sentence.
type AuditEvent struct {
	ID      string         `json:"id,omitempty"`      // the app's own id for what happened; an AuditQueue makes one
	Name    string         `json:"name"`              // one to four words joined by dots: note.exported
	Summary string         `json:"summary,omitempty"` // what happened, in a sentence of at most 200 characters
	For     string         `json:"for,omitempty"`     // the member who did it or, with Agent, for whom
	Agent   string         `json:"agent,omitempty"`   // the agent or service account that did it; without either, the app
	Outcome string         `json:"outcome,omitempty"` // ok (default), or refused: the app refused what was asked
	Time    time.Time      `json:"time,omitzero"`     // default: now
	Data    map[string]any `json:"data,omitempty"`    // anything else, at most 4,096 bytes
}

// RecordAudit writes the app's own actions into the organisation's audit log: 1 to 50 events, all or none. The same
// events sent again within 24 hours are recorded once. AuditQueue sends them beside the request.
func (c *Client) RecordAudit(ctx context.Context, app, tenant string, events []AuditEvent) error {
	raw := make([]json.RawMessage, len(events))
	for i, e := range events {
		var err error
		if raw[i], err = json.Marshal(e); err != nil {
			return err
		}
	}
	return c.recordAudit(ctx, app, tenant, raw)
}

func (c *Client) recordAudit(ctx context.Context, app, tenant string, events []json.RawMessage) error {
	body, err := json.Marshal(map[string]any{"events": events})
	if err != nil {
		return err
	}
	// made from the tenant and the body: the same events sent again are one request, and a corrected event is not taken
	// for the one refused
	sum := sha256.Sum256(append([]byte(tenant+"\n"), body...))
	return c.send(ctx, c.basic, call{method: http.MethodPost, path: "/v1/apps/" + seg(app) + "/tenants/" + seg(tenant) + "/audit",
		body: json.RawMessage(body), key: hex.EncodeToString(sum[:])}, nil)
}

const (
	auditBatch   = 50   // the most events one call takes
	auditWaiting = 1000 // the most events a queue holds
	// auditDropLog is how often dropped events are logged at most
	auditDropLog = time.Minute
)

// ErrAuditWaiting: an AuditQueue could not send every event.
var ErrAuditWaiting = errors.New("matura: audit events could not be sent")

// AuditQueue sends audit events beside the caller, in batches of up to 50 for each organisation: after 10 seconds, or
// at once when 50 wait. A batch that cannot be sent is tried again after 1, 5 and 30 seconds and then every minute. An
// event maturad refuses is dropped, and its id and the reason are logged; the others of its batch are sent. At most
// 1,000 events wait, in memory: a further one is dropped. Make one per process with NewAuditQueue and Close it when the
// app stops. It is safe for concurrent use.
type AuditQueue struct {
	Logger *slog.Logger // default slog.Default(); set it before the first Add

	client *Client
	app    string
	ctx    context.Context // ends when the queue is closed
	stop   context.CancelFunc
	// how long an event waits for others, the waits before a batch is tried again (the last repeats), and how long
	// Close tries
	interval, closing time.Duration
	pauses            []time.Duration

	mu      sync.Mutex
	lanes   map[string]*auditLane
	size    int
	dropped int
	logged  time.Time
	closed  bool
}

type queuedEvent struct {
	id  string
	raw json.RawMessage
}

// auditLane has the events of one organisation. batch was sent and is sent again as it is until maturad answers.
type auditLane struct {
	tenant         string
	waiting, batch []queuedEvent
	failures       int
	timer          *time.Timer
	running        chan struct{} // closed when the sending in progress ends; nil: none
}

// NewAuditQueue returns a queue for the app's events.
func NewAuditQueue(client *Client, app string) *AuditQueue {
	ctx, stop := context.WithCancel(WithoutRetry(context.Background()))
	return &AuditQueue{client: client, app: app, ctx: ctx, stop: stop, interval: 10 * time.Second, closing: 5 * time.Second,
		pauses: []time.Duration{time.Second, 5 * time.Second, 30 * time.Second, time.Minute}, lanes: map[string]*auditLane{}}
}

func (q *AuditQueue) log() *slog.Logger {
	if q.Logger != nil {
		return q.Logger
	}
	return slog.Default()
}

// Add puts an event in the queue and returns at once. The event gets an id and the time when it has none, and is
// copied. One that cannot be written as JSON is dropped and logged.
func (q *AuditQueue) Add(tenant string, e AuditEvent) {
	if e.ID == "" {
		e.ID = rand.Text()
	}
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	raw, err := json.Marshal(e)
	if err == nil && tenant == "" {
		err = errors.New("a tenant id is required")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if err != nil {
		q.dropped++
		q.log().Error("matura: an audit event was dropped", "id", e.ID, "err", err)
		return
	}
	if q.closed || q.size >= auditWaiting {
		q.dropped++
		if time.Since(q.logged) >= auditDropLog {
			q.logged = time.Now()
			q.log().Error("matura: an audit event was dropped, as the queue is full or closed", "closed", q.closed,
				"dropped", q.dropped)
		}
		return
	}
	lane := q.lanes[tenant]
	if lane == nil {
		lane = &auditLane{tenant: tenant}
		q.lanes[tenant] = lane
	}
	lane.waiting = append(lane.waiting, queuedEvent{e.ID, raw})
	q.size++
	if len(lane.waiting) >= auditBatch && lane.failures == 0 {
		q.start(lane)
	} else if lane.timer == nil && lane.running == nil {
		q.later(lane, q.interval)
	}
}

// Dropped is how many events were not recorded: refused by maturad, or without room in the queue.
func (q *AuditQueue) Dropped() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.dropped
}

// Flush sends what waits now and returns when each batch was sent, was refused or could not be sent. The error wraps
// ErrAuditWaiting while events are left waiting, which are tried again, or is ctx's.
func (q *AuditQueue) Flush(ctx context.Context) error {
	q.mu.Lock()
	lanes := make([]*auditLane, 0, len(q.lanes))
	for _, lane := range q.lanes {
		lanes = append(lanes, lane)
	}
	// what is being sent now, then what waited behind it
	for _, start := range []bool{false, true} {
		var running []chan struct{}
		for _, lane := range lanes {
			if start && lane.running == nil && len(lane.batch)+len(lane.waiting) > 0 {
				q.start(lane)
			}
			if lane.running != nil {
				running = append(running, lane.running)
			}
		}
		q.mu.Unlock()
		for _, done := range running {
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		q.mu.Lock()
	}
	defer q.mu.Unlock()
	if q.size > 0 {
		return fmt.Errorf("%w: %d wait", ErrAuditWaiting, q.size)
	}
	return nil
}

// Close sends what waits, for at most 5 seconds or until ctx ends. What could not be sent by then is lost, and logged;
// the error then wraps ErrAuditWaiting. Events added from now on are dropped.
func (q *AuditQueue) Close(ctx context.Context) error {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, q.closing)
	defer cancel()
	for q.Flush(ctx) != nil && wait(ctx, q.pauses[0]) {
	}
	q.stop()
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, lane := range q.lanes {
		if lane.timer != nil {
			lane.timer.Stop()
		}
	}
	lost := q.size
	q.lanes, q.size = map[string]*auditLane{}, 0
	if lost == 0 {
		return nil
	}
	q.dropped += lost
	q.log().Error("matura: audit events could not be sent before the queue closed", "events", lost)
	return fmt.Errorf("%w: %d are lost", ErrAuditWaiting, lost)
}

// later starts the lane after d. q.mu is held.
func (q *AuditQueue) later(lane *auditLane, d time.Duration) {
	lane.timer = time.AfterFunc(d, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.lanes[lane.tenant] == lane {
			q.start(lane)
		}
	})
}

// start sends the lane's events unless that is going on. q.mu is held.
func (q *AuditQueue) start(lane *auditLane) {
	if lane.timer != nil {
		lane.timer.Stop()
		lane.timer = nil
	}
	if lane.running == nil {
		lane.running = make(chan struct{})
		go q.drain(lane)
	}
}

// drain sends what waited when it began, and what comes meanwhile only by whole batches.
func (q *AuditQueue) drain(lane *auditLane) {
	q.mu.Lock()
	defer q.mu.Unlock()
	left, pause := len(lane.batch)+len(lane.waiting), time.Duration(0)
	for pause == 0 && q.ctx.Err() == nil &&
		(len(lane.batch) > 0 || (len(lane.waiting) > 0 && (left > 0 || len(lane.waiting) >= auditBatch))) {
		if len(lane.batch) == 0 {
			n := min(len(lane.waiting), auditBatch)
			lane.batch = append([]queuedEvent(nil), lane.waiting[:n]...)
			lane.waiting = append([]queuedEvent(nil), lane.waiting[n:]...)
		}
		events := make([]json.RawMessage, len(lane.batch))
		for i, e := range lane.batch {
			events[i] = e.raw
		}
		q.mu.Unlock()
		err := q.client.recordAudit(q.ctx, q.app, lane.tenant, events)
		q.mu.Lock()
		if q.lanes[lane.tenant] != lane { // closed meanwhile, which counted what was left
			break
		}
		before := len(lane.batch)
		pause = q.settle(lane, err)
		left -= before - len(lane.batch)
		q.size -= before - len(lane.batch)
	}
	close(lane.running)
	lane.running = nil
	switch {
	case q.lanes[lane.tenant] != lane:
	case len(lane.batch)+len(lane.waiting) == 0:
		delete(q.lanes, lane.tenant)
	case pause > 0:
		q.later(lane, pause)
	default:
		q.later(lane, q.interval)
	}
}

// settle takes from the batch what maturad's answer settled, and returns how long to wait when it has to be sent
// again. q.mu is held.
func (q *AuditQueue) settle(lane *auditLane, err error) time.Duration {
	var api *APIError
	refused := errors.As(err, &api) && !temporary(api)
	if err != nil && !refused {
		pause := q.pauses[min(lane.failures, len(q.pauses)-1)]
		if api != nil {
			pause = max(pause, api.RetryAfter)
		}
		if lane.failures++; lane.failures == 1 {
			q.log().Warn("matura: audit events could not be sent and are tried again", "events", len(lane.batch), "err", err)
		}
		return pause
	}
	lane.failures = 0
	if err == nil {
		lane.batch = nil
		return 0
	}
	out := lane.batch
	if at, ok := refusedEvent(api, len(out)); ok {
		lane.batch, out = append(append([]queuedEvent(nil), out[:at]...), out[at+1:]...), out[at:at+1]
	} else {
		lane.batch = nil
	}
	ids := make([]string, len(out))
	for i, e := range out {
		ids[i] = e.id
	}
	q.dropped += len(out)
	q.log().Error("matura: maturad refused audit events, which are dropped", "tenant", lane.tenant, "ids", ids, "err", err)
	return 0
}

// temporary: the same batch may be taken later.
func temporary(e *APIError) bool {
	switch e.Status {
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return true
	}
	return e.Status >= 500 || e.Problem == "idempotency-in-flight"
}

// refusedEvent is the place in the batch of the one event maturad refused it for.
func refusedEvent(e *APIError, size int) (int, bool) {
	var p struct {
		Event *int `json:"event"`
	}
	if e.Status != http.StatusUnprocessableEntity || json.NewDecoder(bytes.NewReader(e.Body)).Decode(&p) != nil ||
		p.Event == nil || *p.Event < 0 || *p.Event >= size {
		return 0, false
	}
	return *p.Event, true
}
