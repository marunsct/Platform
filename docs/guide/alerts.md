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
Prometheus the content of `spec`. Keycloak's metrics and alerts are [set apart](#keycloak).

**The thresholds are starting points, not measurements.** Change them under `metrics.prometheusRule.thresholds`.

## Metrics

| Metric | Type | Meaning |
|---|---|---|
| `matura_http_requests_total{method,route,code}` | counter | requests; `route` is the router's pattern or `unmatched`, `code` is `2xx` to `5xx` |
| `matura_http_request_duration_seconds` | histogram | same labels |
| `matura_uptime_seconds` | gauge | seconds since this replica started |
| `matura_database_up` | gauge | 1 when the database answered this scrape |
| `matura_metrics_query_ok` | gauge | 1 when the queue sizes could be read |
| `matura_schema_compatible` | gauge | 0 when a newer migration stopped this replica's version; in process, not from the database |
| `matura_events_unsequenced` | gauge | changes without a change-feed position |
| `matura_webhook_lag_events` | gauge | events the furthest-behind active or failing endpoint still has to pass |
| `matura_webhook_oldest_undelivered_seconds` | gauge | age of the oldest event an active or failing endpoint has not passed; 0 when all are up to date. Endpoints of disabled apps are left out |
| `matura_webhooks_failing` | gauge | endpoints in the `failing` state |
| `matura_webhooks_failed` | gauge | endpoints in the `failed` state: stopped until an operator acts |
| `matura_emails_pending` | gauge | emails waiting to be sent |
| `matura_email_oldest_pending_seconds` | gauge | age of the oldest of them |
| `matura_billing_dead_letters` | gauge | usage the billing provider refused, or may have counted without saying so; it waits for an operator |

### Work waiting or failed (from the database)

| Metric | Type | Meaning |
|---|---|---|
| `matura_emails_failed_24h` | gauge | emails given up on in the last 24 hours |
| `matura_bindings_failed` | gauge | bindings whose provisioning failed (it is retried) |
| `matura_binding_oldest_requested_seconds` | gauge | longest a binding `maturad` provisions has waited in `requested`; one that waits for an operator to assign a dedicated server is not counted |
| `matura_role_change_oldest_seconds` | gauge | longest an organisation's own login to its storage has not been what the organisation's status asks for: a suspension, or the return from one, that has not taken effect there. A change of limits alone is not counted |
| `matura_app_binding_oldest_waiting_seconds` | gauge | longest a binding an app manages has waited for the app: to confirm its storage (`requested`) or, for a deleted organisation, its data's deletion (`retiring`) |
| `matura_app_data_held` | gauge | deletions held: the app said an organisation's data is gone and Matura's count of its rows disagrees, or could not be made (a binding in `retiring` that waits for the app or an operator by Matura's own check) |
| `matura_app_data_held_oldest_seconds` | gauge | longest a held deletion has waited since the app's claim; for a deletion by Matura itself, since its first turn that was held |
| `matura_app_isolation_checked` | gauge | app services that have a data map and a registered check login, and so are checked for the separation of organisations ([data map](data-map.md#13-isolation-checks)) |
| `matura_app_isolation_checks_failing` | gauge | those whose latest isolation check found a problem |
| `matura_app_isolation_checks_unproven` | gauge | those whose latest check could not show the separation (for example fewer than two organisations hold rows) or could not be made |
| `matura_app_isolation_oldest_pass_seconds` | gauge | longest since an app service's isolation check last passed; for a service that never has, since its check login was registered |
| `matura_app_isolation_failing` | gauge | per `app` and `service`: 1 when the latest isolation check found a problem |
| `matura_app_isolation_unproven` | gauge | per `app` and `service`: 1 when the latest check could not show the separation or could not be made |
| `matura_app_isolation_last_pass_age_seconds` | gauge | per `app` and `service`: seconds since the check last passed (or since the login was registered) |
| `matura_password_changes_failing` | gauge | bindings whose database password change failed and is being retried |
| `matura_drift_findings` | gauge | bindings whose last drift check found something it could not repair |
| `matura_drift_checks_overdue` | gauge | bindings whose hourly drift check is more than an hour late |
| `matura_audit_sinks_failing` | gauge | audit destinations, tenants' and the installation's, in `failing` |
| `matura_audit_sink_lag_events` | gauge | events the furthest-behind destination that is not disabled has still to receive |
| `matura_audit_chains_broken` | gauge | audit chains whose background verification found a break |
| `matura_exports_pending` | gauge | tenant exports queued or being built |
| `matura_exports_failed_24h` | gauge | tenant exports that failed in the last 24 hours |
| `matura_tenants_deleting` | gauge | tenants in `deleting`, waiting for apps to delete data |
| `matura_tenant_oldest_deleting_seconds` | gauge | longest one of them has been there |
| `matura_directory_deletions_pending` | gauge | sign-in accounts still to be deleted in Keycloak |
| `matura_directory_deletion_oldest_seconds` | gauge | longest one of them has waited |
| `matura_directory_deletion_max_attempts` | gauge | most failed attempts at one of them |
| `matura_fga_sync_lag_seconds` | gauge | age of the oldest change not mirrored into OpenFGA, 0 when caught up. Only with `MATURA_OPENFGA_URL` |
| `matura_fga_sync_skipped_total` | counter | changes the permission sync gave up on, since the installation began. Only with `MATURA_OPENFGA_URL` |
| `matura_billing_export_pending_events` | gauge | usage events the billing provider has not had, counted up to 100000; 0 without `MATURA_BILLING_PROVIDER` |
| `matura_billing_export_oldest_pending_seconds` | gauge | longest one of them has waited since it was reported |
| `matura_billing_export_failing` | gauge | 1 when the last export ended in an error |

All the metrics above except the HTTP ones and `matura_uptime_seconds` come from the database, so every replica reports
the same value (aggregate with `max`). They are read at most every 15 s, so several
scrapers share one read, and are missing from a scrape when `matura_metrics_query_ok` is 0.

### What one replica does (in process)

These start at zero when a replica starts, and a series with a label appears with its first event unless noted.

| Metric | Type | Meaning |
|---|---|---|
| `matura_leader{loop}` | gauge | 1 on the replica that leads the loop, 0 on the others |
| `matura_background_rounds_total{loop,result}` | counter | rounds finished, `result` is `success` or `error` |
| `matura_background_last_round_timestamp_seconds{loop}` | gauge | when this replica last finished a round |
| `matura_background_last_success_timestamp_seconds{loop}` | gauge | when it last finished one without an error |
| `matura_background_consecutive_failures{loop}` | gauge | failed rounds in a row; 0 on a replica that no longer runs the loop |
| `matura_outbound_requests_total{target,code}` | counter | calls to `keycloak`, `openfga`, `kms`, `smtp`, `webhook`, `audit_sink` and `billing`; `code` is `2xx` to `5xx`, `ok` (mail) or `error` (no answer) |
| `matura_outbound_request_duration_seconds{target}` | histogram | time until the answer began |
| `matura_key_service_errors_total{provider}` | counter | failed calls to a key service or for its credentials, tenants' own key services included |
| `matura_rate_limited_total{kind}` | counter | requests refused by a rate limit: `public`, `auth`, `app`, `scim`, `user`, `signup`, `signin_events`, `assistant_test` |
| `matura_auth_failures_total{kind}` | counter | refused credentials: `token`, `revoked_token`, `app`, `scim`, `operator_token`, `internal` |
| `matura_token_context_total{result}` | counter | Keycloak's questions about a token's content: `issued`, `refused`, `error` |
| `matura_denied_requests_total{reason}` | counter | requests refused for lack of permission, also those the audit log's limit left out of the log |
| `matura_untrusted_forwarded_requests_total` | counter | requests with `X-Forwarded-For` from an address not in `MATURA_TRUSTED_PROXIES`. Behind a proxy, a rising count means the setting is wrong: every client shares the proxy's address |
| `matura_signin_events_lost_total` | counter | sign-in events Keycloak could not deliver, as it reported them. Any increase is a gap in the audit log, recorded there as `signin.events_lost`; Keycloak's own event store still has the events |
| `matura_db_pool_acquired_conns{pool}`, `…_idle_conns`, `…_max_conns` | gauge | database connections in use, free and allowed; `pool` is `main`, or `worker` with `MATURA_WORKER_DATABASE_URL` |
| `matura_db_pool_acquire_wait_seconds_total{pool}` | counter | time callers waited because no connection was free |
| `matura_db_pool_empty_acquire_total{pool}` | counter | times a caller found no free connection |
| `matura_build_info{version,commit,goversion}` | gauge | always 1 |
| `process_start_time_seconds`, `go_goroutines`, `go_memstats_heap_alloc_bytes`, `go_gc_pause_seconds_total` | | the process and the Go runtime |

The loops are `relay`, `provisioner`, `role_changes`, `purger`, `audit_stream`, `privacy`, `directory_deletions`, `permission_sync`,
`role_collections`, `mailer`, `billing_export`, `social_sign_in` and `jobs` (operators' imports and rewraps run as
jobs; a round ends after each job, or after two seconds without one). A loop that is switched off reports nothing.
`billing_export` takes its lock until no usage waits and `social_sign_in` for one round at a time, `directory_deletions` runs under the
`privacy` leader and `role_changes` (organisations' logins) under the `provisioner` leader, so those four have no
`matura_leader`.

### What these alerts do not cover

Certificate expiry; sign-in itself (Keycloak's own metrics are not scraped by the chart); a loop that hangs inside one
round while it keeps its lock (see the dashboard's "Time since a loop finished a round"); and single failures inside a
round that succeeds, such as one tenant's audit retention. Check readiness with `matura check`
([readiness](readiness.md)), and monitor PostgreSQL, Keycloak, OpenFGA and the ingress with their own tools.

Log messages worth alerting on in your log system: `refusing to start`, `audit retention failed`,
`a background loop lost its lock`, `a change cannot be applied and is skipped`; in Keycloak's log,
`because maturad could not be asked`.

The thresholds are under `metrics.prometheusRule.thresholds`: `errorRatio`, `errorMinRequestRate`,
`latencyP95Seconds`, `unsequencedEvents`, `webhookLagEvents`, `webhookAgeSeconds` (1800), `emailAgeSeconds`, `poolSaturationRatio` (0.9),
`dependencyErrorRatio` (0.2), `dependencyMinRequestRate` (0.02 a second), `keyServiceErrors` (5 in 15 minutes),
`bindingRequestedSeconds` (1800), `roleChangeAgeSeconds` (600), `appBindingWaitingSeconds` (3600), `appDataHeldSeconds` (3600), `isolationCheckStaleSeconds` (259200, three days: set it to three times `MATURA_ISOLATION_CHECK_EVERY`), `auditSinkLagEvents` (1000), `tenantDeletingSeconds` (604800),
`directoryDeletionAgeSeconds` (3600), `permissionSyncLagSeconds` (300) and `billingExportAgeSeconds` (3600).

## How these runbooks were checked

Every rule is checked with `promtool` (syntax, and a unit test that makes each alert fire) by
`deploy/helm/matura/ci/test-alerts.sh`. Runbook steps marked "exercised" were run on 2026-11-26 against one `maturad`
with a real Prometheus and PostgreSQL. The runbooks from `MaturaNoLeader` on were added later and **none of their steps
has been exercised**. **The `kubectl` commands are untested**, and no alert has been handled on a real installation.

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

Critical. The database does not answer a replica. Requests answer 500 and readiness answers 503 (exercised: database stopped).

1. Is PostgreSQL up, and reachable from the pods? Check its log, disk space and `max_connections`
   ([sizing](sizing.md#database-connections)).
2. Check `MATURA_DATABASE_URL` after a password rotation or failover.
3. `maturad` reconnects by itself when the database returns (exercised). Background loops stand for election again.
4. If the database is lost, [restore it](backup.md#restore).

## MaturaQueueMetricsMissing

Warning. The database answers, but the query for the queue sizes failed or took more than 5 s, for 5 minutes. The metrics
that come from the database are missing, so the alerts on them cannot be raised.

1. Look for what keeps the database busy: `SELECT pid, now() - query_start, query FROM pg_stat_activity WHERE state =
   'active' ORDER BY 2 DESC`.
2. After an upgrade, check that the migrations finished (`maturad migrate --check`) and run `ANALYZE` once.
3. Check the sizes of `outbox`, `email_outbox`, `binding` and `usage_event`.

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

Warning. An endpoint is `failing`: nothing has gone through to it for more than five minutes, or its signing secret does
not open. Events wait in order behind the one that fails, removals and suspensions among them. That one is dropped after
24 hours (`MATURA_WEBHOOK_GIVE_UP`), or after one hour when the receiver answers 400, 404, 410 or 422.

1. `curl -s -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/apps/$APP/webhooks"`: read `last_error`,
   `last_status` and `dropped` for each endpoint.
2. `signing secret unavailable`: a key problem ([key rotation](key-rotation.md)); no events are dropped for it.
3. Otherwise fix the receiver or its address, then (exercised):

   ```sh
   curl -sX PATCH -H "Authorization: Bearer $OPERATOR_TOKEN" -H 'Content-Type: application/json' \
        -d '{"url":"https://app.example.com/hooks","status":"active"}' "$MATURA/admin/v1/apps/$APP/webhooks/$ID"
   curl -sX POST -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/apps/$APP/webhooks/$ID/test"
   ```

   The test answers `refused` for a private address that `MATURA_OUTBOUND_ALLOW` does not name; deliveries still go there.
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

Warning. An endpoint has more than 100 events to receive for 30 minutes: a receiver that is too slow, or a broken one, for
which `MaturaWebhooksFailing` fires too. Failed and disabled endpoints are not counted. On a quiet installation a broken endpoint may stay under
the threshold, so lower it if every event matters; `MaturaWebhookOldestUndelivered` watches the time instead.

1. List the endpoints (above): the one with a low `cursor` and `last_error` is behind.
2. Fix it as above. Setting `status` to `active` retries at once. Delivery resumes where it stopped (exercised: the lag
   returned to 0).
3. If the endpoint is no longer wanted, disable it (`"status":"disabled"`).
4. Healthy receivers that cannot keep up: each endpoint gets one event at a time, so make the receiver answer faster. An
   endpoint with more to receive starts its next page at once, so the receiver's answer time sets the rate.

## MaturaWebhookOldestUndelivered

Warning. For 10 minutes, the oldest event an active or failing endpoint has not received has been more than 30 minutes
old. The app works with old memberships and roles: somebody removed since may still have access in it, unless the app
reads the change feed itself. It fires also when only a few events wait, which `MaturaWebhookLag` does not see.

1. List the endpoints as for [MaturaWebhooksFailing](#maturawebhooksfailing): the active or failing one with the lowest
   `cursor` is the one that waits; `last_error` says why.
2. With an error, fix the receiver and set `status` to `active`, which retries at once. Without one, the receiver is too
   slow for what it is sent: see [MaturaWebhookLag](#maturawebhooklag).
3. If no endpoint has an error and `matura_events_unsequenced` or the time since the relay's last round grows, the relay
   is not working: see [MaturaEventsNotSequenced](#maturaeventsnotsequenced).

## MaturaEmailBacklog

Warning. The oldest unsent email has waited more than 30 minutes. Invitations and notices are not arriving.

1. `MATURA_SMTP_ADDR` unset: emails queue and are never sent (the start-up log says so). Set `smtp.addr`.
2. Otherwise read the log lines `email not sent` (id, attempt, the relay's answer; exercised) and fix the relay, the
   credentials or the sender address.
3. Delivery retries by itself after 1, 2, 4, 8, 16, 32 and 64 minutes. After the eighth failed attempt the message is
   marked failed and its content erased; it is not counted here any more. Resend such invitations from the portal or
   with `POST /v1/tenants/{tid}/invitations/{id}:resend`.

## MaturaBillingDeadLetters

Warning. The billing provider refused usage events for good, or it gave no clear answer and it is too late to ask again.
These events are not billed. Other usage is still exported.

```sh
curl -s -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/billing/dead-letters"     # status and error
# fix the cause: a meter the provider does not know, a wrong customer id, MATURA_BILLING_METERS
curl -sX POST -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/billing/dead-letters:replay"
# this leaves out those with "may_be_counted": true. Look each up at the provider, and replay by id what it does not have
curl -s -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/billing/exports"          # pending, last_error
```

Exercised against a stand-in provider, not a live one. More: [billing](billing.md#refused-usage).

## MaturaSchemaIncompatible

Critical. The replica in `instance` runs a version that a newer migration stopped: it fails readiness and does no
background work ([which versions can serve a database](upgrade.md#which-versions-can-serve-a-database)).

1. An upgrade is under way or its rollout stalled: `kubectl rollout status deploy/<release>-matura`. Fix what keeps the
   new pods from starting; do not roll back.
2. If you meant to go back to the older version, restore the databases from before the upgrade
   ([roll back](upgrade.md#roll-back)).

Not exercised on a cluster.

## MaturaNoLeader

Warning. No replica has led the loop named in `loop` for 10 minutes, so its work waits.

1. Look for `leader check failed` and `a background loop lost its lock` in the log.
2. Behind a transaction pooler set `MATURA_WORKER_DATABASE_URL` to a direct connection: a session lock does not survive
   the pooler.
3. A pool with no free connection cannot stand for election (`MaturaDatabasePoolSaturated`).
4. A lock may be held by a connection that is gone but not yet noticed by PostgreSQL: look in `pg_locks` for advisory
   locks ([below](#maturaeventsnotsequenced)) and end that backend with `pg_terminate_backend`.

## MaturaBackgroundLoopFailing

Warning. Every round of the loop has ended in an error for 15 minutes. The replica that leads it logs the error as
`<loop> round failed` or similar (`relay round failed`, `purger round failed`, `permissions sync round failed`,
`billing export failed`, `privacy worker: … failed`). One tenant or one domain that always fails is enough, since the
purger reports it with its round. Fix the cause named; the loop retries by itself.

## MaturaDatabasePoolSaturated

Warning. A replica has used more than 90% of a pool's connections for 10 minutes; requests wait for one.

1. `matura_db_pool_acquire_wait_seconds_total` says how long they wait.
2. Look for slow or blocked statements in `pg_stat_activity`.
3. Raise `pool_max_conns` in the database URL if the server has room ([sizing](sizing.md#database-connections)), or add
   replicas. Count the connections the background loops keep.

## MaturaDependencyErrors

Critical. More than a fifth of maturad's calls to Keycloak or OpenFGA got no answer or a 5xx for 10 minutes. With
Keycloak down, nobody signs in and sessions cannot be managed; with OpenFGA down, permission checks fail.

1. Check that service's health, its database and its logs.
2. Check the address maturad uses (`MATURA_KEYCLOAK_URL`, `MATURA_OPENFGA_URL`) and the network policy.

## MaturaKeyServiceErrors

Warning. Calls to a key service keep failing. `provider` names it.

1. Read the log lines with the provider's answer: expired credentials, a revoked key, a network rule.
2. `GET /admin/v1/keys` shows whether stored secrets open ([key rotation](key-rotation.md)).
3. The count includes tenants' own key services: a single tenant's broken key raises it too.

## MaturaPlacementsFailing

Warning. Bindings are `failed`. They are retried with backoff.

1. `GET /v1/tenants/{tid}/bindings` shows each binding's `error`; the log has `placement step failed`.
2. Common causes: the database server's administrator password expired, the server is full or unreachable, an extension
   is not allowed.
3. Fix the server ([kubernetes](kubernetes.md)); the next attempt clears the state.

## MaturaProvisioningStuck

Warning. A binding has waited more than 30 minutes to be provisioned. Check `MaturaNoLeader` for `provisioner`, whether
any database server is `active` and has room, and the log for `provisioner round failed`.

## MaturaSuspensionNotApplied

Warning. An organisation was suspended (or resumed) more than 10 minutes ago and its own login to its storage has not
followed: a suspended organisation's app may still reach its data, or a resumed one's cannot. Matura's API refuses the
credentials of a suspended organisation at once; this is about sessions and passwords an app already has.

1. The log has `changing a placement's role failed` with the reason, and the binding's `error` shows it
   (`GET /v1/tenants/{tid}/bindings`). It is tried again after 1 minute, doubling to 5.
2. The usual cause is the database or Valkey server: unreachable, or its administrator's password changed.
3. With no such line, check `MaturaNoLeader` for `provisioner`. Work on the same organisation's storage that is under
   way (a placement, a count, an erasure) is let finish first; another organisation's is not waited for.
4. If it cannot wait, disable the organisation's role on the server yourself; Matura finds it as it should be.

## MaturaAppBindingWaiting

Warning. A binding that an app manages has waited more than an hour for its app. Open the organisation's apps in the
portal (or `GET /v1/tenants/{tid}/bindings`): `waiting_for` says who must act and `waiting` says what for. Two cases:

- The binding is `requested`: the app has not registered its storage and called `:ready`. Check that the app runs and
  uses the right credentials; if the app keeps its data in shared tables and has nothing to prepare, set `ready: auto`
  for the service in its manifest ([designing apps](designing-apps-for-matura.md)). For an app registered before the
  setting existed (its manifest has no `ready`), Matura marks the binding ready by itself after `MATURA_APP_READY_GRACE`
  (default one hour), labelled "assumed ready"; an alert for it can only be about `ready: app`, or about the period being
  set to `off` or longer than the alert's threshold.
- The binding is `retiring`: the organisation is deleted and the app has not called `:deleted` (or Matura's count after
  the claim disagrees: see [MaturaAppDataHeld](#maturaappdataheld)). Matura does not assume the data is gone. If you know it is, confirm it on the portal's operator page for deleted organisations or with
  `POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}:data-deleted`; the operator is recorded in the audit log.

## MaturaAppDataHeld

Warning. An app said it deleted an organisation's data, and Matura's own count of the organisation's rows in the app's
database still disagrees (or could not be made) after an hour; or Matura's own deletion of the rows (`delete.by:
matura`) has stopped for an hour. The deletion is held: the binding stays `retiring` and the
organisation is not finished. Open the **Deletions** page, or `matura data runs --held`; the latest report says what was
counted. The cases:

- **Rows remain** (`rows_remain`): the app has not finished deleting. Ask its maker. Matura counts again after a minute,
  then at longer distances up to an hour, so a later finish releases the hold by itself.
- **The database could not be reached** or the login was refused (`failed`): check the network path from maturad to the
  app's database and the registered check login (`matura data login test --app …`).
- **`incomplete`**: the data map does not name a table the database has. Ask the app's maker to add it to `tables` or
  `shared`.
- **`unproven`**: nothing in the run showed that the check login sees the rows of a table the report names
  (`unproven_tables`), or the login saw no live organisation's row at all, so a zero proves nothing. Make sure the map's
  `session` settings match the app's row-level security and that the policies apply to the check login; a table no
  other organisation uses yet stays unproven until one does. With `error.code: budget` the database is too large for
  `MATURA_DATA_CHECK_BUDGET`: the next check, an hour or more later, goes on where this one stopped; raise the budget to
  finish sooner.
- **`unapproved`**: nothing is left, by a map no operator has approved. Read the map and approve it.
- **The login was removed, or never tested, or the map was removed** (`failed` with `no-login`, `login-not-tested`,
  `login-refused-by-test` or `no-map`): register and test the login again; a removed map leaves only the operator's word.
- **Matura's own deletion stopped** (`delete.by: matura`; the latest run is of kind `delete`, and the binding's error
  says why): the map awaits approval or changed since (`unapproved`, `map-changed`: approve it), no delete login is
  registered or tested (`no-delete-login`, `login-not-tested`, `login-refused-by-test`), the database refused a
  statement (`sqlstate` with the table and constraint: often a row of another table the map does not cover still points
  at the organisation's rows), the app still writes for the organisation (`rows_remain`, `count-guard`), or another
  deletion holds the organisation's lock (`busy`). Matura tries again after 1 to 60 minutes; rows already deleted stay
  deleted ([data map guide](data-map.md#15-matura-deletes-deleteby-matura)).

If you know the data is gone (the app was removed), give the operator's word on purpose from your own sign-in:
**Confirm data is gone** on the Deletions page, typing the organisation's name and a reason, or
`POST …/bindings/{service}:data-deleted` with `{"override_hold": true, "reason": "…"}` (an operator token cannot). What
was counted is recorded in the audit logs.

## MaturaIsolationCheckFailing

Critical. The isolation check of an app's database found that organisations are not kept apart where the app's data map
says the database does it, or that the map does not cover the database. The check reads only: it changes nothing in the
app's database. Find the app: the series `matura_app_isolation_failing` with the value 1 carries its `app` and `service`
labels. Then read the result with `matura data isolation --app NAME` (or `GET /admin/v1/apps/{slug}/isolation`); each
finding names a table and what is wrong. The common ones:

- **`rls-leak` or `rls-open`**: a policy shows an organisation's rows to a session set to another, or to a session that
  names none. This is the serious one: tell the app's maker at once, and consider taking the app out of use for
  organisations with confidential data until it is fixed. The finding names the table; the policy is that table's.
- **`rls-off`, `rls-not-forced`, `no-policy`**: row-level security is missing on a table the map says it protects. The
  app's maker turns it on (`ALTER TABLE … ENABLE ROW LEVEL SECURITY`, `FORCE ROW LEVEL SECURITY`) and adds the policy.
- **`runtime-superuser`, `runtime-bypassrls`, `runtime-owner`**: the login the app uses (the map's `runtime_role`) can
  see past every policy. The app should connect with a login that owns no table and has neither attribute.
- **`unmapped-tenant-table`, `unmapped-table`, `map-mismatch`**: a table appeared in the database that the map does not
  name, or the map names one the database does not have. Ask the app's maker for a new manifest, then apply it
  (`matura app apply`); the next check runs at once.
- **`cross-tenant-parent`**: a row points at a row of another organisation: a bug in the app's writes, not a missing
  protection.

When the problem is fixed, queue a new check instead of waiting for the next one (`matura data isolation --app NAME
--run --wait`). If the finding is wrong because the map is (a table the app protects by its own code), the map's
`protection: app` for that table, with its reason, is the way to say so; it then appears among the exceptions the
customer is shown.

## MaturaIsolationCheckStale

Warning. No isolation check of some app service has passed for three days (`isolationCheckStaleSeconds`): the check
cannot be made, could not show the separation, or keeps finding a problem. The series `matura_app_isolation_unproven`
and `matura_app_isolation_failing` say which of the last two; the report says why.

- **`failed`** (the check could not be made): the same as for [MaturaAppDataHeld](#maturaappdataheld): the network path
  from maturad to the app's database, the registered check login (`matura data login test --app …`), its password.
- **`unproven`**: nothing wrong was found and nothing could be shown. Either the map names tables the database protects
  and the app's `runtime_role` is not written in it (add it), or fewer than two of the app's organisations hold rows in
  those tables (it passes by itself once two do), or the check login bypasses row-level security (it must not: use the
  login of `matura data grants`).
- Matura's own check runs once a period (`MATURA_ISOLATION_CHECK_EVERY`, a day by default). If it has been switched off
  (`off`), only checks an operator queues run, and this alert is the reminder.

## MaturaPasswordChangesFailing

Warning. A database password change has been failing for an hour. The binding keeps working with the password it has,
or with the new one if the server already took it. Read the log lines `changing a database password failed` and fix the
server's administrator login or the tenant's key.

## MaturaDriftFindings

Warning. A drift check found something on a database server that differs from maturad's records and could not repair it.
The binding's `drift` field and the installation audit log say what.

## MaturaDriftChecksOverdue

Warning. Hourly drift checks are more than an hour late: the provisioner is behind or cannot reach a server. Look for
`drift check failed`.

## MaturaAuditChainBroken

Critical. An audit chain does not verify: stored events were changed or removed outside maturad. Treat it as a security
incident.

1. The log line `audit chain is broken` names the chain, the position and the reason. `matura check` and
   `GET /admin/v1/audit:verify` (or the tenant's `audit:verify`) show it.
2. Keep the database as it is, take a backup, and compare with the copies your audit destinations received.
3. Find who had write access to the database. A restore from a dump that mixed two moments also breaks a chain
   ([backups](backup.md)).
4. The count stays until the events are as they were.

## MaturaAuditSinksFailing

Warning. An audit destination is refusing events. Nothing is skipped; delivery retries at most hourly.

1. `GET /admin/v1/audit/sinks` (the installation's) and each tenant's `audit/sinks` show `last_status` and `last_error`.
2. Fix the receiver; set `status` to `active` to retry at once.

## MaturaAuditSinkLag

Warning. A destination has more than 1000 events to receive. A new destination with `backfill` catches up and clears the
alert by itself; otherwise treat it as a failing receiver.

## MaturaExportsFailed

Warning. A tenant's export failed. The log has `tenant export failed` or `tenant export given up on`; the tenant sees the
reason on the export and can ask again.

## MaturaEmailsFailed

Warning. Emails were given up on after eight attempts, and their content erased. Fix the mail server (see
`MaturaEmailBacklog`), then resend invitations from the portal or with
`POST /v1/tenants/{tid}/invitations/{id}:resend`.

## MaturaTenantDeletionStuck

Warning. A tenant has been `deleting` for more than 7 days: an app has not confirmed that it deleted the tenant's data,
so the tenant's keys are not destroyed.

1. List its bindings (`GET /v1/tenants/{tid}/bindings`) and ask the owner of the app whose binding is
   still `retiring` to confirm.
2. If the app is gone and you know its data is deleted, an operator can confirm in its place with
   `POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}:data-deleted`. That is a statement that the data is gone;
   it is audited.
3. A platform-managed binding that stays `retiring` is a provisioning failure: see the log.

## MaturaDirectoryDeletionsWaiting

Warning. A sign-in account has waited more than an hour to be deleted in Keycloak: an erased person's name, address and
credentials are still there.

1. Without `MATURA_KEYCLOAK_CLIENT_SECRET` nothing deletes them and the rows wait for ever: set it, or delete the
   accounts in Keycloak yourself and then remove their rows from `directory_deletion`.
2. Otherwise read `deleting a sign-in account in the identity provider failed` in the log. Check Keycloak and the
   client's permission to manage users. As the database owner, this lists them:

   ```sql
   BEGIN;
   SELECT set_config('matura.scope', 'operator', true);
   SELECT user_id, requested_at, attempts, last_error FROM directory_deletion ORDER BY requested_at;
   COMMIT;
   ```
3. Attempts back off to one an hour and never stop.

## MaturaPermissionSyncBehind

Warning. A change older than 5 minutes is not in OpenFGA: permission checks may still allow what was taken away.

1. Look for `permissions sync round failed` and check OpenFGA (`MaturaDependencyErrors`).
2. Check `MaturaNoLeader` for `permission_sync`.
3. A first full sync of a large installation can take longer than the threshold.

## MaturaPermissionChangeSkipped

Warning. The sync gave up on a change OpenFGA refuses, or maturad cannot read. The installation audit log
(`fga.change_skipped`) names it. OpenFGA may now differ from maturad's records. Fix the cause, then start a full sync,
which writes what is true and removes stale tuples, with [`maturad reconcile --repair`](backup.md#reconcile-after-a-restore)
or by clearing the cursor as the database owner:

```sql
BEGIN;
SELECT set_config('matura.scope', 'operator', true);
UPDATE fga_state SET cursor = NULL;
COMMIT;
```

The alert clears an hour after the last skip.

## MaturaBillingExportStuck

Warning. Usage reported more than an hour ago has not reached the billing provider.

1. `GET /admin/v1/billing/exports` shows `pending` and `last_error`.
2. Check the API key, the URL and the provider's status. Refused events become dead letters and do not block the rest.

## Keycloak

`keycloak.metrics.serviceMonitor.enabled: true` has Prometheus scrape Keycloak's management port (9000) through the
headless Service `<release>-matura-keycloak-metrics`, and opens that port to `networkPolicy.metricsFrom`. That port
also answers Keycloak's health checks. With `metrics.prometheusRule.enabled` the two alerts below are added; they
select `namespace="<release namespace>",job="<release>-matura-keycloak"`
(`metrics.prometheusRule.keycloakSelector`). `MaturaSignInErrors` reads `keycloak_user_events_total`, which Matura's
Keycloak image from this release counts; with your own image build it with `--event-metrics-user-enabled=true`, or the
alert never fires. Your own Keycloak (`keycloak.enabled: false`) is not covered. The rules are tested with `promtool`;
**the scrape has not been run on a cluster**.

## MaturaKeycloakDown

Critical. No Keycloak replica has answered a scrape for 5 minutes: nobody can sign in, or Prometheus cannot reach port
9000.

1. `kubectl get pods -l app.kubernetes.io/component=keycloak` and the pods' log. A pod waiting in the init container
   `wait-for-maturad` means no maturad answers.
2. Sign in once yourself: if that works, look at the ServiceMonitor and the network policy.

## MaturaSignInErrors

Critical. More than half of sign-ins and token requests have ended in an error for 10 minutes
(`keycloakSignInErrorRatio`, `keycloakSignInMinRequestRate`).

1. `sum by (error, event) (rate(keycloak_user_events_total{error!=""}[5m]))` says which errors.
2. Errors at `code_to_token` or `refresh_token` together with `MaturaDown` or a changed internal token: Keycloak cannot
   ask maturad what to put in tokens ([the internal token](key-rotation.md#the-internal-token)). Keycloak's log says why,
   once a minute: look for lines with `Matura:` at `ERROR`.
3. `invalid_user_credentials` from few addresses is someone guessing passwords: see the sign-in events in the audit log.
