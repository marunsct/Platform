# Monitoring and alert runbooks

For operators. `maturad` serves Prometheus metrics on its own listener (`MATURA_METRICS_ADDR`, default `:6006`, path
`/metrics`). The Helm chart can install a `ServiceMonitor`, alert rules and a Grafana dashboard; all three are off
unless you turn them on:

```yaml
metrics:
  serviceMonitor: { enabled: true }                     # needs the Prometheus Operator
  prometheusRule:
    enabled: true
    labels: { release: kube-prometheus }                # whatever your Prometheus selects rules by
  grafanaDashboard: { enabled: true }                   # a ConfigMap for Grafana's dashboard sidecar
```

Prometheus must be allowed to reach port 6006: `networkPolicy.metricsFrom` (default: the `monitoring` namespace). The
rules select `namespace="<release namespace>",job="<service name>"`, which is what a `ServiceMonitor` produces. With
your own scrape configuration set `metrics.prometheusRule.selector`. Without the Operator, render the template and give
Prometheus the content of `spec`.

**The thresholds are starting points, not measurements.** Change them under `metrics.prometheusRule.thresholds`.

## Metrics

| Metric | Type | Meaning |
|---|---|---|
| `matura_http_requests_total{method,route,code}` | counter | requests; `route` is the router's pattern or `unmatched`, `code` is `2xx` to `5xx` |
| `matura_http_request_duration_seconds` | histogram | same labels |
| `matura_uptime_seconds` | gauge | seconds since this replica started |
| `matura_database_up` | gauge | 1 when this scrape's database query worked |
| `matura_events_unsequenced` | gauge | changes without a change-feed position |
| `matura_webhook_lag_events` | gauge | events the furthest-behind active or failing endpoint still has to pass |
| `matura_webhooks_failing` | gauge | endpoints in the `failing` state |
| `matura_webhooks_failed` | gauge | endpoints in the `failed` state: stopped until an operator acts |
| `matura_emails_pending` | gauge | emails waiting to be sent |
| `matura_email_oldest_pending_seconds` | gauge | age of the oldest of them |
| `matura_billing_dead_letters` | gauge | usage the billing provider refused, awaiting replay |

The last seven come from the database, so every replica reports the same value (aggregate with `max`). They are missing
from a scrape when `matura_database_up` is 0.

### What these alerts do not cover

There is no metric for failing audit streams, emails given up on, a billing export that is stuck, failed data
placements, failed tenant exports, or certificate expiry. Check them with `matura check` ([readiness](readiness.md)),
the API and the log (below). Monitor PostgreSQL, Keycloak, OpenFGA and the ingress with their own tools.

Log messages worth alerting on in your log system: `refusing to start`, `relay round failed`, `audit delivery failed`,
`billing export failed`, `tenant export given up on`, `placement step failed`, `changing a database password failed`,
`changing a placement's role failed`, `drift check failed`, `audit retention failed`,
`a background loop lost its lock`. `audit delivery failed` is logged at level `INFO`, so a filter on `WARN` and
`ERROR` misses it.

## How these runbooks were checked

Every rule is checked with `promtool` (syntax, and a unit test that makes each alert fire) by
`deploy/helm/matura/ci/test-alerts.sh`. Runbook steps marked "exercised" were run on 2026-11-26 against one `maturad`
with a real Prometheus and PostgreSQL. **The `kubectl` commands are untested**, and no alert has been handled on a real
installation.

First steps for any alert:

```sh
kubectl get pods -l app.kubernetes.io/instance=matura      # the release name
kubectl logs deploy/matura --since=30m | grep -E '"level":"(WARN|ERROR)"'
curl -s -o /dev/null -w '%{http_code}\n' "$MATURA/healthz/ready"     # 204 ready, 503 draining or no database
```

Request lines carry `request_id`, `route` and `status`; a client sees the same id in `X-Request-Id`.

## MaturaDown

Critical. No replica has answered a scrape for 5 minutes. Either maturad is down or Prometheus cannot reach it.

1. Is `$MATURA/healthz/ready` answering? If yes, the problem is scraping: the `ServiceMonitor`, the network policy
   (`networkPolicy.metricsFrom`) or the selector in the rule.
2. A database that hangs does not cause this: the metrics query gives up after 5 s, the scrape reports
   `matura_database_up` 0, and `MaturaDatabaseUnreachable` is raised instead.
3. Pods not running: `kubectl describe pod` and `kubectl logs --previous`. A start-up refusal names the setting.
   `refusing to start: the database schema is behind` means the migration did not run ([upgrading](upgrade.md)).
4. A failed upgrade: [roll back](upgrade.md#roll-back).

## MaturaReplicaDown

Warning. One target has not answered for 10 minutes while the rule's series exists. Check that pod
(`kubectl describe pod`, `kubectl logs`), its node, and resource limits (`OOMKilled`). Delete the pod if it is stuck.
The other replicas serve requests and take over background work.

## MaturaRestarting

Warning. A replica's uptime fell more than twice in 30 minutes. It sees restarts that keep the same `instance` label,
that is, container restarts inside a pod; replaced pods get a new label.

1. `kubectl logs <pod> --previous` and `kubectl describe pod <pod>` (last state, exit code, `OOMKilled`).
2. A configuration or database error is logged as `maturad stopped` with the reason.
3. A metrics listener that cannot open or stops is fatal on purpose.
4. Out of memory: raise `maturad.resources.limits.memory` and note what was running (a large export, a bulk request).

## MaturaDatabaseUnreachable

Critical. A replica's metrics query fails. Requests answer 500 and readiness answers 503 (exercised: database stopped).

1. Is PostgreSQL up, and reachable from the pods? Check its log, disk space and `max_connections`
   ([sizing](sizing.md#database-connections)).
2. Check `MATURA_DATABASE_URL` after a password rotation or failover.
3. `maturad` reconnects by itself when the database returns (exercised). Background loops stand for election again.
4. If the database is lost, [restore it](backup.md#restore).

## MaturaHighErrorRate

Critical. More than 5% of requests, health probes aside, ended in 5xx for 10 minutes.

1. Find the routes: `sum by (route) (rate(matura_http_requests_total{code="5xx"}[5m]))`.
2. Read the errors: log lines `request failed`, and `request` lines with `"status":500` (a panic adds `panic` and
   `stack`).
3. Common causes: the database; a secret that no configured key opens ([key rotation](key-rotation.md)); Keycloak,
   OpenFGA or a tenant's key service not answering (503).
4. If it started with an upgrade, [roll back](upgrade.md#roll-back).

## MaturaHighLatency

Warning. The 95th percentile of all requests, health probes aside, has been above 1 s for 15 minutes.

1. Find the routes: the dashboard panel "p95 duration by route". Exports, bulk requests and `keys:rewrap` are slow by
   nature; raise the threshold if they dominate.
2. Check database load and slow queries, CPU throttling of the pods, and whether the connection pool is exhausted.
3. Check Keycloak and OpenFGA for routes that call them.
4. Add replicas (`replicaCount` or `autoscaling`) only if the database has headroom.

## MaturaEventsNotSequenced

Critical. Changes are waiting for a change-feed position, so apps' feeds, webhooks and revocations are late. The relay
on one replica assigns positions.

1. Look for `relay round failed` or `relay: leader check failed` in the log.
2. See which replica leads (lock `7351003`, exercised):

   ```sql
   SELECT a.pid, a.client_addr, a.state, a.backend_start FROM pg_locks l JOIN pg_stat_activity a USING (pid)
   WHERE l.locktype = 'advisory' AND l.granted AND l.objid = 7351003;
   ```

   No row: no replica holds it. Check the logs for the reason. Behind a transaction pooler set
   `MATURA_WORKER_DATABASE_URL` to a direct connection.
3. A leader that is stuck: restart that pod. Another takes over.
4. A count that falls steadily after a bulk import is catching up (5000 per round).

## MaturaWebhooksFailing

Warning. An endpoint is `failing`: either it refused one event for 24 hours and that event was dropped, or its signing
secret does not open.

1. `curl -s -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/apps/$APP/webhooks"`: read `last_error`,
   `last_status` and `dropped` for each endpoint.
2. `signing secret unavailable`: a key problem ([key rotation](key-rotation.md)); no events are dropped for it.
3. Otherwise fix the receiver or its address, then (exercised):

   ```sh
   curl -sX PATCH -H "Authorization: Bearer $OPERATOR_TOKEN" -H 'Content-Type: application/json' \
        -d '{"url":"https://app.example.com/hooks","status":"active"}' "$MATURA/admin/v1/apps/$APP/webhooks/$ID"
   curl -sX POST -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/apps/$APP/webhooks/$ID/test"
   ```

4. Dropped events are still in the change feed for 30 days: the app reads them with its next catch-up.
5. An endpoint that takes nothing for 30 days becomes `failed` ([below](#maturawebhooksfailed)).

## MaturaWebhooksFailed

Warning. An endpoint is `failed`: maturad sends it nothing until you act. Either events it had not received are older
than the change feed keeps (30 days) and were pruned, or nothing could be delivered to it for 30 days. The app is
missing changes, removals among them, unless it reads the change feed itself.

1. `curl -s -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/apps/$APP/webhooks"`: read `failed_reason`,
   `failed_at`, `last_error` and `cursor`.
2. Fix the receiver, its address or the key first, and check it with `POST …/webhooks/$ID/test`.
3. Try to resume where it stopped, which loses nothing more:

   ```sh
   curl -sX PATCH -H "Authorization: Bearer $OPERATOR_TOKEN" -H 'Content-Type: application/json' \
        -d '{"status":"active"}' "$MATURA/admin/v1/apps/$APP/webhooks/$ID"
   ```

4. A 409 means the feed no longer reaches that far. Restart from the current end of the feed. **This skips the missed
   events: they are never sent to the endpoint.**

   ```sh
   curl -sX POST -H "Authorization: Bearer $OPERATOR_TOKEN" -H 'Content-Type: application/json' \
        -d '{"skip_missed_events":true}' "$MATURA/admin/v1/apps/$APP/webhooks/$ID:restart"
   ```

   The answer's `skipped` says how far it went: `from_cursor`, `to_cursor`, `positions` (of all apps),
   `retained_events` (the app's events among them still in its feed) and `history_pruned`.
5. Tell the app's owner. With `history_pruned`, the app takes a snapshot of each tenant
   (`GET /v1/apps/{app}/snapshot`) and removes what the snapshot no longer has. Otherwise reading its change feed from
   `from_cursor` is enough.
6. If the endpoint is no longer wanted, disable or delete it.

The restart is in the installation audit log (`app.webhook.restarted`), as is the failure (`app.webhook.failed`).
These steps have tests in maturad but have not been exercised against a running installation.

## MaturaWebhookLag

Warning. An endpoint has more than 100 events to receive for 30 minutes. This is the **early** sign of a broken
receiver: `MaturaWebhooksFailing` follows only after 24 hours. Failed and disabled endpoints are not counted. On a quiet installation a broken endpoint may stay under
the threshold, so lower it if every event matters.

1. List the endpoints (above): the one with a low `cursor` and `last_error` is behind.
2. Fix it as above. Setting `status` to `active` retries at once. Delivery resumes where it stopped (exercised: the lag
   returned to 0).
3. If the endpoint is no longer wanted, disable it (`"status":"disabled"`).
4. Healthy receivers that cannot keep up: each endpoint gets one event at a time, so make the receiver answer faster.

## MaturaEmailBacklog

Warning. The oldest unsent email has waited more than 30 minutes. Invitations and notices are not arriving.

1. `MATURA_SMTP_ADDR` unset: emails queue and are never sent (the start-up log says so). Set `smtp.addr`.
2. Otherwise read the log lines `email not sent` (id, attempt, the relay's answer; exercised) and fix the relay, the
   credentials or the sender address.
3. Delivery retries by itself after 1, 2, 4, 8, 16, 32 and 64 minutes. After the eighth failed attempt the message is
   marked failed and its content erased; it is not counted here any more. Resend such invitations from the portal or
   with `POST /v1/tenants/{tid}/invitations/{id}:resend`.

## MaturaBillingDeadLetters

Warning. The billing provider refused usage events for good. Other usage is still exported.

```sh
curl -s -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/billing/dead-letters"     # status and error
# fix the cause: a meter the provider does not know, a wrong customer id, MATURA_BILLING_METERS
curl -sX POST -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/billing/dead-letters:replay"
curl -s -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/billing/exports"          # pending, last_error
```

Exercised against a stand-in provider, not a live one. More: [billing](billing.md#refused-usage).
