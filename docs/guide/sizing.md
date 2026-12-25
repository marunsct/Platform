# Sizing

For operators. **Matura has not been load tested.** There are no measured figures for requests per second, latency,
tenants, users or storage growth, so this page gives none. It lists what the software is configured to do and the limits
that follow from the code. The throughput and latency figures in [doc 17](../plan/17-performance-and-concurrency.md)
are design targets, several of them for components that are not built; do not plan capacity on them. Load testing is
open work (item V5 of the [launch plan](../plan/22-launch-readiness-plan.md)).

## What the chart asks for by default

| Component | Replicas | CPU request | Memory request | Memory limit |
|---|---|---|---|---|
| maturad | 2 | 100m | 128Mi | 512Mi |
| Migration Job | 1, while installing or upgrading | 50m | 64Mi | 256Mi |
| Keycloak | 2 | 500m | 1Gi | 2Gi |
| OpenFGA (off by default) | 2 | 100m | 128Mi | 512Mi |

These let the pods start and are not a capacity recommendation. No CPU limit is set. PostgreSQL is not part of the
chart. Run at least two replicas of each component so a node can be drained.

## Database connections

Each `maturad` replica opens up to `max(4, CPUs) + 11` connections, where `CPUs` is the number the process sees, which
on a large node is not your CPU request. Eleven of them are for background loops. Cap it with `pool_max_conns` in the
database URL (then include the eleven yourself). With `MATURA_WORKER_DATABASE_URL` the loops use a second pool of the
same size rule, and up to eleven of its connections go to the loops' locks; set `pool_max_conns` there too.

`max_connections` must cover: all maturad replicas (including the extra ones during a rollout), Keycloak's pools,
OpenFGA's pools, the migration Job, backups and your own sessions.

Behind a transaction-mode pooler, the background loops need a direct connection
([Kubernetes guide](kubernetes.md#install)).

### Connections of your apps

Each process of an app that routes with an SDK opens up to 10 connections for all its `shared` tenants together, and up
to 5 for each `schema` or `database` tenant in use (closed after 60 s without use). So a data server's `max_connections`
must cover, for each app: processes × (10 + 5 × the `schema` and `database` tenants active in the same minute). With
hundreds of them lower the pool size, or put a pooler in front.

A plan's `postgres.connection_limit` bounds one tenant over all processes. The SDK gives each process the limit divided by
its option `replicas` (default 1), so set that to the number of processes. Leave one or two connections above that for
migrations and `TenantSync`. A database that takes no more connections is answered 503 `tenant-not-ready` with
`Retry-After`.

maturad gets about two calls every 45 s from each process for each tenant in steady use.

## Limits built into this version

| What | Limit | Where it comes from |
|---|---|---|
| Rate limits | per replica, defaults in [specification §9.4](../spec/02-technical-specification.md#94-rate-limits) | `MATURA_RATE_LIMIT_*` |
| Request time | 30 s to read a request, 30 s to write a response. A request is stopped after 25 s (503 `timeout`); the long calls below have 10 minutes, and may write their answer until 30 s after that. The audit export extends its time while the receiver reads | fixed |
| Long calls | user import, `keys:rewrap`, bulk invitations, SCIM Bulk and group writes, role renames and deletions, export downloads, app snapshots | fixed. A proxy or load balancer in front has its own timeout, often 60 s: raise it for these paths, or send smaller batches (`matura import --batch`) |
| SCIM Bulk | 100 operations and 1 MB a request; operations not started within 20 s are answered 503 | fixed |
| SCIM request size | 1 MB, and 8 MB for a group (about 75,000 members) | fixed |
| Access reviews | 500 grants a transaction, each due review in turn; items are answered inline up to 1,000 | fixed, one leader |
| Database statements | 30 s a statement and 5 s a wait for a lock; background loops and the long calls above may run a statement for 10 minutes | `MATURA_DB_STATEMENT_TIMEOUT`, `MATURA_DB_LOCK_TIMEOUT` ([below](#database-time-limits)) |
| Billing export | batches of 500 usage events, one after the other; Stripe: one event a request, four at once | fixed, one leader |
| Change feed sequencing | 5000 changes per round, a round every 500 ms | fixed, one leader |
| Webhooks | 16 endpoints at once, each one event at a time, without a pause while more wait | fixed |
| Audit streaming | 16 destinations at once, two per tenant, 100 events per request | fixed |
| Email | one at a time, up to 50 per round, a round every 2 s | fixed, one leader |
| Tenant export | 64 MiB per bundle | fixed |
| Provisioning (storage, logins, passwords) | one loop, up to about 100 jobs a round with 2 s between rounds; while all are waiting, up to four logins, then one password, then one storage job in turn | fixed, one leader |

"At most" figures are ceilings read from the code, not rates anyone has reached. Background loops run on one replica at
a time, so adding replicas does not raise their throughput.

## Database time limits

`maturad` bounds what it asks of the control-plane database, so that one session that keeps a lock cannot tie up the
connection pool.

- `MATURA_DB_STATEMENT_TIMEOUT` (default `30s`): how long one statement may run. Background loops (purging, exports,
  the change feed, billing, audit streaming, provisioning, mail) and the long calls above may run a statement for 10
  minutes, or longer if you set the variable higher.
- `MATURA_DB_LOCK_TIMEOUT` (default `5s`): how long a statement waits for a lock. It is the same for background work,
  which tries again. The one exception is the lock that makes replicas take turns at an app's Keycloak client, which is
  waited for while Keycloak answers, at most 2 minutes.
- `0` means no limit. Each transaction sets both for itself, so they work behind a transaction pooler and take the
  place of any `statement_timeout` or `lock_timeout` set on the server, the role or the database URL.
- They do not apply to `maturad migrate` (see `MATURA_MIGRATE_LOCK_TIMEOUT`), to the connections the background loops
  hold their leader locks on, or to registered database servers (`MATURA_PROVISIONER_STATEMENT_TIMEOUT`).

A request that reaches either limit answers 503 `timeout` with `Retry-After`, and what it had not committed is rolled
back. If these appear, look for the session that holds the lock (`pg_stat_activity`, `pg_blocking_pids`) before raising
a limit. `maturad` sets no `idle_in_transaction_session_timeout`; set one on the runtime role if you want sessions that
sit in a transaction ended.

## What grows in the database

| Data | Kept |
|---|---|
| Audit log | each tenant's retention (400 days unless set, 30 to 3650; at least 183 days for a tenant with agents), or for ever under a legal hold. The installation's own events are kept for ever unless you set `MATURA_INSTALLATION_AUDIT_RETENTION` (at least `400d`). Plan for this to be the largest table, and measure it |
| Change feed (`outbox`) | 30 days |
| Email outbox | 30 days; message bodies are erased once sent or given up on |
| Idempotency keys | 24 hours |
| Tenant export bundles | 24 hours after they are ready |
| Usage events (metering) | 400 days, or `MATURA_USAGE_RETENTION` (at least `35d`) |

The hourly audit retention costs one short lookup per organisation when nothing is due. A page of an audit log (exports,
streaming, verification) reads the events it returns, wherever in the log it starts; one narrowed by time may read the
rest of that organisation's log.

## Work over the whole installation

A full sync of permissions to OpenFGA (the first start, a lost store, `maturad reconcile`), the key status and a rewrap
read the database in pages of 500 to 1,000 records, each in a transaction of its own, so the memory they take does not
grow with the installation. Reading 1.1 million memberships, workspaces, grants and group memberships took 9 s and 18 MB
on a test machine; writing them to OpenFGA, 100 at a time, takes longer and was not measured. A full sync also reads
every tuple in OpenFGA once. Until it is over, no change made since reaches OpenFGA: a role revoked meanwhile still
passes apps' permission checks.

Deleting an organisation removes Matura's own tuples at once. What its apps wrote goes in a pass over the whole OpenFGA
store, at most one an hour for all organisations deleted since, which takes at most about half a second of each round of
the sync. maturad refuses apps' permission questions about the organisation from the moment it is being deleted.

Backups grow with the same data. The only restore time measured so far is for an 11 MB database
([backups](backup.md#how-long-a-restore-takes)).

## When maturad or its database is away

Keycloak asks maturad before every token. While maturad or its database is away:

- Nobody new can sign in, and the portal and Matura's API do not work.
- People who are signed in keep their session. An access token lasts 5 minutes; after that, apps built with the sign-in
  kits answer 503, and carry on by themselves when maturad is back. An app with another OpenID Connect library does what
  that library does with a 503.
- 30 minutes after its last token a session ends, and the person signs in again.
- API keys are checked through maturad: within a minute, requests with one get 503 too.
- Nobody gets more access than they had: without maturad's answer there is no token.
- What was saved stays. Keycloak reports sign-ins later; those it could not report for 10 minutes, or when it restarts,
  are missing from Matura's audit log, but not from Keycloak's own events.

To shorten outages, give PostgreSQL a standby and run two maturad replicas (the chart's default). On one server a
restart takes seconds; Keycloak uses the same PostgreSQL there, so when that is away the sign-in pages are too.

## How to size your installation

1. Start with the defaults and two replicas.
2. Turn on [monitoring](alerts.md) and watch `matura_http_request_duration_seconds`, the queue gauges, pod CPU and
   memory, and the database.
3. Load test your own traffic shape on a staging installation before relying on it. Sign-in load falls on Keycloak and
   its password hashing; token issuing also calls maturad; permission checks fall on OpenFGA.
4. Scale maturad for request load, the database for everything. Re-test.
