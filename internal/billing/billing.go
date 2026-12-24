// SPDX-License-Identifier: Apache-2.0

// Package billing exports metered usage to a billing system (TS18, technical specification §22.3): Stripe Billing
// meter events, Lago events or OpenMeter CloudEvents. Matura never handles payment data; the billing system prices
// usage, invoices and collects. Each adapter is a plain HTTP client; the exporter sends usage in order from a cursor
// with one leader, so each event reaches the provider at least once and the event id makes it count once there. An
// event the provider refuses for good is set aside as a dead letter, so it does not hold back the others. An event is
// sent to one provider only, also after a change of provider; where it cannot be told whether it was counted and
// sending it again could count it twice, it is not sent, and an operator is told.
package billing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/store"
)

// Adapter sends usage to one billing system.
type Adapter interface {
	Name() string // stripe, lago or openmeter: billing_customer.provider
	// Send delivers records; it returns how many, from the first, were delivered before the first failure. Of the others
	// some may have been delivered too: *partial says which.
	Send(ctx context.Context, records []store.BillableUsage) (int, error)
}

// Error is a provider's refusal or failure.
type Error struct {
	Provider string
	Status   int
	Body     string
	Records  int // how many records the refused request held
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: HTTP %d: %s", e.Provider, e.Status, e.Body)
}

// Rejected reports whether the provider refused the records themselves, so that sending them again cannot work: a 4xx
// other than those that are about the installation (the API key, the URL, rate limits, timeouts), which are retried.
func (e *Error) Rejected() bool {
	switch e.Status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound,
		http.StatusMethodNotAllowed, http.StatusProxyAuthRequired, http.StatusRequestTimeout,
		http.StatusMisdirectedRequest, http.StatusLocked, http.StatusTooEarly, http.StatusTooManyRequests:
		return false
	}
	return e.Status >= 400 && e.Status < 500
}

// refused records how many records the request that err answers held.
func refused(err error, records int) error {
	var e *Error
	if errors.As(err, &e) {
		e.Records = records
	}
	return err
}

// partial is a failure of Send that says which of the records it does not report delivered the provider may have
// counted all the same, by their index. The others were not sent, or refused.
type partial struct {
	error
	maybe []int
}

func (p *partial) Unwrap() error { return p.error }

// uncounted reports whether err is certain to mean that the provider counted nothing of the request: it answered with
// a refusal, or there was no connection to send it on. Any other failure may have come after it was counted.
func uncounted(err error) bool {
	var e *Error
	if errors.As(err, &e) {
		return e.Status >= 400 && e.Status < 500 && e.Status != http.StatusRequestTimeout && e.Status != http.StatusConflict
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// batchFailed is the failure of a request that held the n records from index from on.
func batchFailed(err error, from, n int) error {
	p := &partial{error: refused(err, n)}
	if !uncounted(err) {
		for i := from; i < from+n; i++ {
			p.maybe = append(p.maybe, i)
		}
	}
	return p
}

func send(ctx context.Context, c *http.Client, provider string, req *http.Request) error {
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	start := time.Now()
	res, err := c.Do(req.WithContext(ctx))
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
			stats.Outbound(stats.Billing, "error", time.Since(start))
		}
		return fmt.Errorf("%s: %w", provider, err)
	}
	stats.Outbound(stats.Billing, stats.Status(res.StatusCode), time.Since(start))
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode/100 != 2 {
		return &Error{Provider: provider, Status: res.StatusCode, Body: strings.TrimSpace(string(body))}
	}
	return nil
}

// --- Stripe Billing -----------------------------------------------------------------------------------------------

// Stripe sends each record as a billing meter event (POST /v1/billing/meter_events): event_name is the Stripe
// meter's event name, payload[stripe_customer_id] the tenant's customer, identifier the record's id, so Stripe
// counts a retried event once.
type Stripe struct {
	APIKey  string            // sk_live_… or sk_test_… (a restricted key with meter-event write is enough)
	BaseURL string            // default https://api.stripe.com
	Events  map[string]string // Matura meter (devflow.runs) → Stripe event name; default: the meter with . as _
	Client  *http.Client
	Version string // Stripe-Version header, optional
	// Workers is how many requests are in flight at once, for Stripe takes one event a request; default 1. The order
	// events arrive in does not matter to Stripe.
	Workers int
}

func (s *Stripe) Name() string { return "stripe" }

func (s *Stripe) eventName(meter string) string {
	if n, ok := s.Events[meter]; ok {
		return n
	}
	return strings.ReplaceAll(meter, ".", "_")
}

func (s *Stripe) Send(ctx context.Context, records []store.BillableUsage) (int, error) {
	errs := make([]error, len(records))
	var next atomic.Int64 // how many records were taken by a worker: always the first ones
	var stop atomic.Bool
	var wg sync.WaitGroup
	for range min(max(s.Workers, 1), len(records)) {
		wg.Go(func() {
			for !stop.Load() {
				i := int(next.Add(1)) - 1
				if i >= len(records) {
					return
				}
				if errs[i] = s.sendOne(ctx, records[i]); errs[i] != nil {
					stop.Store(true)
				}
			}
		})
	}
	wg.Wait()
	taken := min(int(next.Load()), len(records))
	for n, err := range errs {
		if err == nil {
			continue
		}
		p := &partial{error: refused(err, 1)}
		for i := n; i < taken; i++ {
			if errs[i] == nil || !uncounted(errs[i]) {
				p.maybe = append(p.maybe, i)
			}
		}
		return n, p
	}
	return len(records), nil
}

func (s *Stripe) sendOne(ctx context.Context, r store.BillableUsage) error {
	id := stripeIdentifier(r)
	form := url.Values{
		"event_name":                  {s.eventName(r.Meter)},
		"payload[stripe_customer_id]": {r.CustomerID},
		"payload[value]":              {strconv.FormatInt(r.Quantity, 10)},
		"identifier":                  {id},
		"timestamp":                   {strconv.FormatInt(r.Time.Unix(), 10)},
	}
	base := strings.TrimRight(orDefault(s.BaseURL, "https://api.stripe.com"), "/")
	req, err := http.NewRequest(http.MethodPost, base+"/v1/billing/meter_events", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.APIKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Idempotency-Key", id)
	if s.Version != "" {
		req.Header.Set("Stripe-Version", s.Version)
	}
	err = send(ctx, s.Client, "stripe", req)
	var e *Error
	// Stripe answers 400 for an identifier it already has: the event was counted
	if errors.As(err, &e) && e.Status == http.StatusBadRequest && strings.Contains(e.Body, "identifier") &&
		strings.Contains(strings.ToLower(e.Body), "already") {
		return nil
	}
	return err
}

// stripeIdentifier fits Stripe's 100-character identifier. Of an id (<tenant>:<app>:<event id>) up to 124 characters
// long the last 100 do: they hold the app, the event id and the last 12 digits of the tenant or more, which are random.
// A longer one is replaced by its SHA-256, in hex. An earlier maturad used the last 100 characters whatever the length;
// an event it may have sent keeps that form, or Stripe would count it again.
func stripeIdentifier(r store.BillableUsage) string {
	id := r.EventID
	if len(id) <= 100 {
		return id
	}
	if r.EarlierID || len(id) <= 124 {
		return id[len(id)-100:]
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// --- Lago ---------------------------------------------------------------------------------------------------------

// Lago sends records in batches of 100 (POST /api/v1/events/batch): code is the billable metric code,
// external_subscription_id the tenant's subscription (or customer id when none is set), transaction_id the record's
// id, so Lago counts a retried event once.
type Lago struct {
	APIKey  string
	BaseURL string            // default https://api.getlago.com
	Codes   map[string]string // Matura meter → Lago billable metric code; default: the meter with . as _
	Client  *http.Client
}

func (l *Lago) Name() string { return "lago" }

func (l *Lago) Send(ctx context.Context, records []store.BillableUsage) (int, error) {
	base := strings.TrimRight(orDefault(l.BaseURL, "https://api.getlago.com"), "/")
	done := 0
	for start := 0; start < len(records); start += 100 {
		batch := records[start:min(start+100, len(records))]
		events := make([]map[string]any, 0, len(batch))
		for _, r := range batch {
			code, ok := l.Codes[r.Meter]
			if !ok {
				code = strings.ReplaceAll(r.Meter, ".", "_")
			}
			sub := r.SubscriptionID
			if sub == "" {
				sub = r.CustomerID
			}
			events = append(events, map[string]any{"transaction_id": r.EventID, "external_subscription_id": sub,
				"external_customer_id": r.CustomerID, "code": code, "timestamp": r.Time.Unix(),
				"properties": map[string]any{"value": r.Quantity}})
		}
		body, _ := json.Marshal(map[string]any{"events": events})
		req, err := http.NewRequest(http.MethodPost, base+"/api/v1/events/batch", bytes.NewReader(body))
		if err != nil {
			return done, err
		}
		req.Header.Set("Authorization", "Bearer "+l.APIKey)
		req.Header.Set("Content-Type", "application/json")
		if err := send(ctx, l.Client, "lago", req); err != nil {
			return done, batchFailed(err, done, len(batch))
		}
		done += len(batch)
	}
	return done, nil
}

// --- OpenMeter ----------------------------------------------------------------------------------------------------

// OpenMeter sends records as a CloudEvents batch (POST /api/v1/events, application/cloudevents-batch+json): type is
// the meter's event type, subject the tenant's customer (subject) key, id the record's id (OpenMeter de-duplicates
// by id and source).
type OpenMeter struct {
	APIKey  string // token for OpenMeter Cloud; empty for a self-hosted one without auth
	BaseURL string // default https://openmeter.cloud
	Source  string // CloudEvents source (default matura)
	Types   map[string]string
	Client  *http.Client
}

func (o *OpenMeter) Name() string { return "openmeter" }

func (o *OpenMeter) Send(ctx context.Context, records []store.BillableUsage) (int, error) {
	base := strings.TrimRight(orDefault(o.BaseURL, "https://openmeter.cloud"), "/")
	done := 0
	for start := 0; start < len(records); start += 500 {
		batch := records[start:min(start+500, len(records))]
		events := make([]map[string]any, 0, len(batch))
		for _, r := range batch {
			typ, ok := o.Types[r.Meter]
			if !ok {
				typ = r.Meter
			}
			events = append(events, map[string]any{"specversion": "1.0", "id": r.EventID,
				"source": orDefault(o.Source, "matura"), "type": typ, "subject": r.CustomerID,
				"time": r.Time.UTC().Format(time.RFC3339Nano), "datacontenttype": "application/json",
				"data": map[string]any{"value": r.Quantity, "tenant_id": r.TenantID}})
		}
		body, _ := json.Marshal(events)
		req, err := http.NewRequest(http.MethodPost, base+"/api/v1/events", bytes.NewReader(body))
		if err != nil {
			return done, err
		}
		if o.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+o.APIKey)
		}
		req.Header.Set("Content-Type", "application/cloudevents-batch+json")
		if err := send(ctx, o.Client, "openmeter", req); err != nil {
			return done, batchFailed(err, done, len(batch))
		}
		done += len(batch)
	}
	return done, nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// --- the exporter -------------------------------------------------------------------------------------------------

// Exporter moves usage to the adapter in rounds: one leader across replicas (advisory lock), in seq order, from the
// provider's cursor. Usage of tenants not linked to a customer of that provider is skipped (counted, not sent).
type Exporter struct {
	Store    *store.Store
	Adapter  Adapter
	Interval time.Duration // default 30s
	Batch    int           // default 500
	Log      *slog.Logger
}

const exportLock = 7351017

// Run exports until ctx ends.
func (e *Exporter) Run(ctx context.Context) {
	if e.Interval <= 0 {
		e.Interval = 30 * time.Second
	}
	t := time.NewTicker(e.Interval)
	defer t.Stop()
	for {
		lctx, release, ok, err := e.Store.TryLeader(ctx, exportLock)
		if err == nil && ok {
			// the lock is held until nothing more waits, or a round fails, so the loop has no standing leader to report
			for more := true; more && lctx.Err() == nil; {
				_, more, err = e.round(lctx)
				if lctx.Err() == nil {
					stats.Round(stats.BillingExport, err)
					if err != nil && e.Log != nil {
						e.Log.Warn("billing export failed", "provider", e.Adapter.Name(), "err", err)
					}
				}
			}
			release()
		} else if err == nil {
			stats.Idle(stats.BillingExport)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Round exports one batch and returns how many events reached the provider. Events it refuses for good are set aside
// as dead letters and passed over.
func (e *Exporter) Round(ctx context.Context) (int, error) {
	n, _, err := e.round(ctx)
	return n, err
}

// round is Round, and whether the next one may have something to do at once.
func (e *Exporter) round(ctx context.Context) (exported int, more bool, err error) {
	batch := e.Batch
	if batch <= 0 {
		batch = 500
	}
	provider := e.Adapter.Name()
	log := e.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	began, err := e.Store.StartBillingExport(ctx, provider)
	if err != nil {
		return 0, false, err
	}
	if began != nil && began.Unbilled > 0 {
		log.Warn("usage is billed from now on; what was reported before and no provider is known to have had is billed "+
			"by nobody unless the export is rewound (docs/guide/billing.md)", "provider", provider,
			"events", began.Unbilled, "since", began.Since)
	}
	items, cursor, err := e.Store.PendingUsage(ctx, provider, batch)
	if err != nil || len(items) == 0 {
		return 0, false, err
	}
	var send []store.BillableUsage
	for _, it := range items {
		if it.CustomerID != "" && it.Doubt == "" && !it.Elsewhere {
			send = append(send, it)
		}
	}
	maybe := make([]bool, len(send)) // which of them the provider may have counted without having said so
	settled, refusals, sendErr := e.deliver(ctx, send, maybe)
	refusal := map[int64]store.RejectedUsage{}
	for _, r := range refusals {
		refusal[r.Seq] = r
	}
	// advance past everything up to the first unsettled record (skipped ones before it included)
	next, skipped, elsewhere, i := cursor, 0, 0, 0
	var rejected, doubt []store.RejectedUsage
	for _, it := range items {
		switch {
		case it.Elsewhere:
			skipped++
			elsewhere++
		case it.Doubt != "":
			doubt = append(doubt, store.RejectedUsage{Seq: it.Seq, Counted: true, Error: "not sent again: " + provider +
				" may have counted it already, and " + it.Doubt + ". Look it up there before you replay it"})
		case it.CustomerID == "":
			skipped++
		case i < settled:
			if r, ok := refusal[it.Seq]; ok {
				r.Counted = maybe[i] || it.Handed || it.EarlierID
				rejected = append(rejected, r)
			}
			i++
		default:
			i = len(send) + 1
		}
		if i > len(send) {
			break
		}
		next = it.Seq
	}
	var unsent []int64
	for k := settled; k < len(send); k++ {
		if !maybe[k] && !send[k].Handed && !send[k].EarlierID {
			unsent = append(unsent, send[k].Seq)
		}
	}
	exported = settled - len(refusals)
	recorded := sendErr
	if ctx.Err() != nil {
		recorded = nil // interrupted, not the provider's failure
	}
	// what the provider answered is recorded even when the exporter is stopping
	if err := e.Store.UsageExported(context.WithoutCancel(ctx), provider, next, exported, skipped,
		append(rejected, doubt...), unsent, recorded); err != nil {
		return exported, false, err
	}
	if len(rejected) > 0 {
		log.Error("billing provider refused usage; it is kept as dead letters", "provider", provider,
			"events", len(rejected), "status", rejected[0].Status, "err", rejected[0].Error)
	}
	if len(doubt) > 0 {
		log.Error("usage is not billed until an operator has looked: the provider may have counted it already; it is "+
			"kept as dead letters", "provider", provider, "events", len(doubt), "err", doubt[0].Error)
	}
	if elsewhere > 0 {
		log.Warn("usage is passed over, because another billing provider may have counted it", "provider", provider,
			"events", elsewhere)
	}
	return exported, sendErr == nil && len(items) == batch, sendErr
}

// deliver sends records in order. It returns how many, from the first, are settled: delivered, or listed in rejected.
// A refused request of several records is halved until the refused record is alone, so the others still go. Any
// other failure stops it. In maybe, as long as records, it marks those the provider may have counted without having
// said so.
func (e *Exporter) deliver(ctx context.Context, records []store.BillableUsage, maybe []bool) (settled int,
	rejected []store.RejectedUsage, err error) {
	for settled < len(records) {
		n, err := e.Adapter.Send(ctx, records[settled:])
		if err == nil {
			return settled + n, rejected, nil
		}
		var p *partial
		if errors.As(err, &p) {
			for _, i := range p.maybe {
				maybe[settled+i] = true
			}
		} else if !uncounted(err) {
			for i := settled + n; i < len(records); i++ {
				maybe[i] = true
			}
		}
		settled += n
		var pe *Error
		if !errors.As(err, &pe) || !pe.Rejected() || settled >= len(records) {
			return settled, rejected, err
		}
		rest := records[settled:]
		held := len(rest)
		if pe.Records > 0 {
			held = min(pe.Records, held)
		}
		if held == 1 {
			rejected = append(rejected, store.RejectedUsage{Seq: rest[0].Seq, Status: pe.Status, Error: pe.Error()})
			settled++
			continue
		}
		n, r, err := e.deliver(ctx, rest[:held/2], maybe[settled:settled+held/2])
		settled += n
		rejected = append(rejected, r...)
		if err != nil {
			return settled, rejected, err
		}
	}
	return settled, rejected, nil
}
