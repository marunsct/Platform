// SPDX-License-Identifier: Apache-2.0

// Package metrics exposes maturad's request and queue metrics in the Prometheus text format (TS20).
//
// It is a small implementation on purpose: request counts and latency histograms by method, route and status class,
// the counts of package stats (background loops, calls to other services, refused requests), the database pools, the
// Go runtime, and queue gauges read from the database on each scrape. Serve it on a separate listener
// (MATURA_METRICS_ADDR) so it is not reachable from the internet.
package metrics

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"runtime/debug"
	runtimemetrics "runtime/metrics"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/reqinfo"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/version"
)

// BacklogAge is how old the queue sizes a scrape reports may be: several scrapers, or a short interval, share one read.
const BacklogAge = 15 * time.Second

// backlogTimeout bounds the database's part of one scrape; it is below Prometheus's default 10 s scrape timeout.
var backlogTimeout = 5 * time.Second

var buckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

type key struct{ method, route, class string }

type series struct {
	count  uint64
	sum    float64
	bucket []uint64
}

// Registry collects request metrics.
type Registry struct {
	mu    sync.Mutex
	reqs  map[key]*series
	start time.Time
	// Backlog reads queue sizes; nil leaves the queue gauges out.
	Backlog func(context.Context) (store.Backlog, error)
	// Ping asks the database for next to nothing, for matura_database_up; nil: that Backlog worked says it.
	Ping func(context.Context) error
	// Pools are the database pools to report, by the value of the label pool.
	Pools map[string]*pgxpool.Pool
	// PermissionSync: OpenFGA is in use, so the state of its mirror is reported.
	PermissionSync bool
	// SchemaCompatible says whether this build may still serve the database (matura_schema_compatible); nil leaves
	// the gauge out.
	SchemaCompatible func() bool
}

func New() *Registry { return &Registry{reqs: map[key]*series{}, start: time.Now()} }

// knownMethods are the methods that get a label of their own; a caller can send any other token.
var knownMethods = map[string]bool{
	http.MethodGet: true, http.MethodHead: true, http.MethodPost: true, http.MethodPut: true, http.MethodPatch: true,
	http.MethodDelete: true, http.MethodOptions: true,
}

// Cached is read, asked again only when its last answer, an error too, is older than age. Callers that come while it is
// being asked wait for that answer.
func Cached(age time.Duration, read func(context.Context) (store.Backlog, error)) func(context.Context) (store.Backlog, error) {
	turn := make(chan struct{}, 1)
	var last store.Backlog
	var lastErr error
	var at time.Time
	return func(ctx context.Context) (store.Backlog, error) {
		select {
		case turn <- struct{}{}:
			defer func() { <-turn }()
		case <-ctx.Done():
			return store.Backlog{}, ctx.Err()
		}
		if at.IsZero() || time.Since(at) >= age {
			b, err := read(ctx)
			if errors.Is(ctx.Err(), context.Canceled) { // this caller left; that says nothing for the next one
				return b, err
			}
			last, lastErr, at = b, err, time.Now()
		}
		return last, lastErr
	}
}

type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Wrap counts and times every request next serves, labelled with the pattern its router matched, never with the
// path: the number of series stays bounded whatever callers send.
func (m *Registry) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w}
		r, info := reqinfo.Ensure(r)
		next.ServeHTTP(rec, r)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		route := info.Route
		if route == "" {
			route = reqinfo.Route(r.Pattern)
		}
		method := r.Method
		if !knownMethods[method] {
			method = "other"
		}
		m.observe(key{method, route, fmt.Sprintf("%dxx", rec.status/100)}, time.Since(start).Seconds())
	})
}

func (m *Registry) observe(k key, secs float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.reqs[k]
	if s == nil {
		s = &series{bucket: make([]uint64, len(buckets))}
		m.reqs[k] = s
	}
	s.count++
	s.sum += secs
	for i, b := range buckets {
		if secs <= b {
			s.bucket[i]++
		}
	}
}

// ServeHTTP writes the metrics.
func (m *Registry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	var b strings.Builder
	m.mu.Lock()
	keys := make([]key, 0, len(m.reqs))
	for k := range m.reqs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, c := keys[i], keys[j]
		return a.route+a.method+a.class < c.route+c.method+c.class
	})
	b.WriteString("# HELP matura_http_requests_total HTTP requests served.\n# TYPE matura_http_requests_total counter\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "matura_http_requests_total{%s} %d\n", k.labels(), m.reqs[k].count)
	}
	b.WriteString("# HELP matura_http_request_duration_seconds Time to serve a request.\n" +
		"# TYPE matura_http_request_duration_seconds histogram\n")
	for _, k := range keys {
		s := m.reqs[k]
		for i, le := range buckets {
			fmt.Fprintf(&b, "matura_http_request_duration_seconds_bucket{%s,le=\"%g\"} %d\n", k.labels(), le, s.bucket[i])
		}
		fmt.Fprintf(&b, "matura_http_request_duration_seconds_bucket{%s,le=\"+Inf\"} %d\n", k.labels(), s.count)
		fmt.Fprintf(&b, "matura_http_request_duration_seconds_sum{%s} %g\n", k.labels(), s.sum)
		fmt.Fprintf(&b, "matura_http_request_duration_seconds_count{%s} %d\n", k.labels(), s.count)
	}
	m.mu.Unlock()
	gauge(&b, "matura_uptime_seconds", "Seconds since maturad started.", time.Since(m.start).Seconds())
	m.process(&b)
	if m.SchemaCompatible != nil {
		compatible := 0.0
		if m.SchemaCompatible() {
			compatible = 1
		}
		gauge(&b, "matura_schema_compatible", "0 when a newer maturad has migrated the database past what this one can "+
			"work beside: it then fails readiness and runs no background work.", compatible)
	}
	m.pools(&b)
	stats.Write(&b)
	if m.Backlog != nil {
		// a frozen database must show up as matura_database_up 0, not hang the scrape
		ctx, cancel := context.WithTimeout(r.Context(), backlogTimeout)
		defer cancel()
		var bl store.Backlog
		var down, err error
		if m.Ping != nil {
			down = m.Ping(ctx)
		}
		if err = down; err == nil {
			bl, err = m.Backlog(ctx)
		}
		if m.Ping == nil {
			down = err
		}
		gauge(&b, "matura_database_up", "1 when the database answered this scrape.", is(down == nil))
		gauge(&b, "matura_metrics_query_ok", "1 when the queue sizes could be read; without them their series are missing.",
			is(err == nil))
		if err == nil {
			m.backlog(&b, bl)
		}
	}
	_, _ = w.Write([]byte(b.String()))
}

// backlog writes what the database says waits or has failed. Every replica reads the same rows.
func (m *Registry) backlog(b *strings.Builder, bl store.Backlog) {
	count := func(name, help string, v int64) { gauge(b, name, help, float64(v)) }
	count("matura_events_unsequenced", "Changes not yet given a change-feed position.", bl.UnsequencedEvents)
	count("matura_webhook_lag_events", "Events the furthest-behind active webhook endpoint has not received.",
		bl.WebhookLag)
	gauge(b, "matura_webhook_oldest_undelivered_seconds",
		"Age of the oldest event an active or failing webhook endpoint has not passed; 0 when all are up to date.",
		bl.OldestWebhookAge)
	count("matura_webhooks_failing", "Webhook endpoints in the failing state.", bl.WebhooksFailing)
	count("matura_webhooks_failed", "Webhook endpoints stopped until an operator restarts them.", bl.WebhooksFailed)
	count("matura_emails_pending", "Emails waiting to be sent.", bl.EmailsPending)
	gauge(b, "matura_email_oldest_pending_seconds", "Age of the oldest email waiting to be sent.", bl.OldestEmailAge)
	count("matura_emails_failed_24h", "Emails given up on in the last 24 hours.", bl.EmailsFailed)
	count("matura_billing_dead_letters", "Usage events the billing provider refused, waiting for a replay.",
		bl.BillingDeadLetters)

	count("matura_bindings_failed", "Bindings whose provisioning failed.", bl.BindingsFailed)
	gauge(b, "matura_binding_oldest_requested_seconds",
		"Longest a binding maturad provisions has been waiting to be provisioned.", bl.OldestRequestedBindingAge)
	gauge(b, "matura_role_change_oldest_seconds", "Longest an organisation's own login to its storage has not been what "+
		"its status asks for: a suspension, or the return from one, that has not taken effect.", bl.OldestRoleChangeAge)
	gauge(b, "matura_app_binding_oldest_waiting_seconds",
		"Longest a binding an app manages has been waiting for the app: to confirm its storage, or in a deleted "+
			"organisation to confirm its data is deleted.", bl.OldestAppBindingWaitAge)
	count("matura_app_data_held", "Deletions held: the app said an organisation's data is gone and Matura's count "+
		"disagrees or could not be made.", bl.DataHeld)
	gauge(b, "matura_app_data_held_oldest_seconds", "Longest a held deletion has waited since the app's claim.",
		bl.OldestDataHeldAge)
	m.isolation(b, bl.Isolation)
	count("matura_password_changes_failing", "Bindings whose password change failed and is being tried again.",
		bl.PasswordChangesFailing)
	count("matura_drift_findings", "Bindings whose last drift check found something it could not repair.",
		bl.DriftFindings)
	count("matura_drift_checks_overdue", "Bindings whose drift check is more than an hour late.", bl.DriftChecksOverdue)

	count("matura_audit_sinks_failing", "Audit destinations in the failing state.", bl.AuditSinksFailing)
	count("matura_audit_sink_lag_events", "Events the furthest-behind audit destination has still to receive.",
		bl.AuditSinkLag)
	count("matura_audit_chains_broken", "Audit chains whose verification found that history was changed.",
		bl.AuditChainsBroken)

	count("matura_exports_pending", "Tenant exports queued or being built.", bl.ExportsPending)
	count("matura_exports_failed_24h", "Tenant exports that failed in the last 24 hours.", bl.ExportsFailed)
	count("matura_tenants_deleting", "Tenants waiting for their apps to delete data.", bl.TenantsDeleting)
	gauge(b, "matura_tenant_oldest_deleting_seconds", "Longest a tenant has been in the deleting state.",
		bl.OldestDeletingTenantAge)

	count("matura_directory_deletions_pending", "Sign-in accounts still to be deleted in the identity provider.",
		bl.DirectoryDeletions)
	gauge(b, "matura_directory_deletion_oldest_seconds", "Longest a sign-in account has been waiting to be deleted.",
		bl.OldestDirectoryDeletionAge)
	count("matura_directory_deletion_max_attempts", "Most failed attempts at deleting one waiting sign-in account.",
		bl.DirectoryDeletionMaxAttempts)

	if m.PermissionSync {
		gauge(b, "matura_fga_sync_lag_seconds",
			"Age of the oldest change not yet mirrored into OpenFGA; 0 when caught up.", bl.PermissionSyncLag)
		counter(b, "matura_fga_sync_skipped_total", "Changes the permission sync gave up on.",
			float64(bl.PermissionSyncSkipped))
	}
	// without a billing provider these stay 0
	count("matura_billing_export_pending_events", "Usage events the billing provider has not had (counted to 100000).",
		bl.BillingPending)
	gauge(b, "matura_billing_export_oldest_pending_seconds", "Longest one of those events has been waiting.",
		bl.BillingPendingAge)
	failing := 0.0
	if bl.BillingFailing {
		failing = 1
	}
	gauge(b, "matura_billing_export_failing", "1 when the last export to the billing provider ended in an error.",
		failing)
}

// isolation writes the latest isolation check of each app's service that has a map and a check login (ADR 0012 §8):
// whether it found a problem, whether it could show nothing, and how long ago one passed (or, for a service that never
// did, how long ago its login was registered). Apps are few, and their names are the operator's own.
func (m *Registry) isolation(b *strings.Builder, states []store.IsolationState) {
	failing, unproven, age := 0, 0, 0.0
	type line struct {
		labels            string
		failing, unproven float64
		sincePass         float64
	}
	lines := make([]line, 0, len(states))
	for _, st := range states {
		l := line{labels: fmt.Sprintf("app=%q,service=%q", st.App, st.Service)}
		switch st.Result {
		case "findings":
			l.failing = 1
			failing++
		case "unproven", "failed":
			l.unproven = 1
			unproven++
		}
		since := st.Since
		if st.LastPassedAt != nil {
			since = *st.LastPassedAt
		}
		l.sincePass = max(time.Since(since).Seconds(), 0)
		age = max(age, l.sincePass)
		lines = append(lines, l)
	}
	count := func(name, help string, v int) { gauge(b, name, help, float64(v)) }
	count("matura_app_isolation_checked", "App services with a data map and a check login, which are checked for the "+
		"separation of organisations.", len(states))
	count("matura_app_isolation_checks_failing", "App services whose latest isolation check found a problem.", failing)
	count("matura_app_isolation_checks_unproven", "App services whose latest isolation check could not show the "+
		"separation or could not be made.", unproven)
	gauge(b, "matura_app_isolation_oldest_pass_seconds", "Longest since an app service's isolation check last passed; "+
		"for one that never has, since its check login was registered.", age)
	series := func(name, help string, value func(line) float64) {
		fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s gauge\n", name, help, name)
		for _, l := range lines {
			fmt.Fprintf(b, "%s{%s} %g\n", name, l.labels, value(l))
		}
	}
	series("matura_app_isolation_failing", "1 when the app service's latest isolation check found a problem.",
		func(l line) float64 { return l.failing })
	series("matura_app_isolation_unproven", "1 when the app service's latest isolation check could not show the "+
		"separation or could not be made.", func(l line) float64 { return l.unproven })
	series("matura_app_isolation_last_pass_age_seconds", "Seconds since the app service's isolation check last passed; "+
		"for a service that never has, since its check login was registered.", func(l line) float64 { return l.sincePass })
}

// process writes what this process is and uses.
func (m *Registry) process(b *strings.Builder) {
	build := version.Get()
	fmt.Fprintf(b, "# HELP matura_build_info The build that is running.\n# TYPE matura_build_info gauge\n"+
		"matura_build_info{version=%q,commit=%q,goversion=%q} 1\n", build.Version, build.Commit, runtime.Version())
	gauge(b, "process_start_time_seconds", "When maturad started, in seconds since 1970.",
		float64(m.start.UnixMilli())/1000)
	gauge(b, "go_goroutines", "Goroutines that exist.", float64(runtime.NumGoroutine()))
	heap := []runtimemetrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	runtimemetrics.Read(heap)
	gauge(b, "go_memstats_heap_alloc_bytes", "Heap memory held by objects.", float64(heap[0].Value.Uint64()))
	var gc debug.GCStats
	debug.ReadGCStats(&gc)
	counter(b, "go_gc_pause_seconds_total", "Time garbage collection has stopped the program.", gc.PauseTotal.Seconds())
}

// pools writes the database pools' statistics.
func (m *Registry) pools(b *strings.Builder) {
	if len(m.Pools) == 0 {
		return
	}
	names := make([]string, 0, len(m.Pools))
	stat := map[string]*pgxpool.Stat{}
	for n, p := range m.Pools {
		names = append(names, n)
		stat[n] = p.Stat()
	}
	slices.Sort(names)
	for _, f := range []struct {
		name, kind, help string
		value            func(*pgxpool.Stat) float64
	}{
		{"matura_db_pool_acquired_conns", "gauge", "Database connections in use.",
			func(s *pgxpool.Stat) float64 { return float64(s.AcquiredConns()) }},
		{"matura_db_pool_idle_conns", "gauge", "Database connections that are open and free.",
			func(s *pgxpool.Stat) float64 { return float64(s.IdleConns()) }},
		{"matura_db_pool_max_conns", "gauge", "Most connections the pool may have.",
			func(s *pgxpool.Stat) float64 { return float64(s.MaxConns()) }},
		{"matura_db_pool_acquire_wait_seconds_total", "counter",
			"Time callers waited for a connection because none was free.",
			func(s *pgxpool.Stat) float64 { return s.EmptyAcquireWaitTime().Seconds() }},
		{"matura_db_pool_empty_acquire_total", "counter", "Times a caller found no free connection.",
			func(s *pgxpool.Stat) float64 { return float64(s.EmptyAcquireCount()) }},
	} {
		fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n", f.name, f.help, f.name, f.kind)
		for _, n := range names {
			fmt.Fprintf(b, "%s{pool=%q} %g\n", f.name, n, f.value(stat[n]))
		}
	}
}

func is(yes bool) float64 {
	if yes {
		return 1
	}
	return 0
}

func gauge(b *strings.Builder, name, help string, v float64) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s gauge\n%s %g\n", name, help, name, name, v)
}

func counter(b *strings.Builder, name, help string, v float64) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s counter\n%s %g\n", name, help, name, name, v)
}

func (k key) labels() string {
	return fmt.Sprintf(`method=%q,route=%q,code=%q`, k.method, k.route, k.class)
}
