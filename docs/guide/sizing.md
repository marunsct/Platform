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

Each `maturad` replica opens up to `max(4, CPUs) + 9` connections, where `CPUs` is the number the process sees, which
on a large node is not your CPU request. Nine of them are for background loops. Cap it with `pool_max_conns` in the
database URL (then include the nine yourself). With `MATURA_WORKER_DATABASE_URL` the loops use a second pool of the
same size rule, and up to eight of its connections go to the loops' locks; set `pool_max_conns` there too.

`max_connections` must cover: all maturad replicas (including the extra ones during a rollout), Keycloak's pools,
OpenFGA's pools, the migration Job, backups and your own sessions.

Behind a transaction-mode pooler, the background loops need a direct connection
([Kubernetes guide](kubernetes.md#install)).

## Limits built into this version

| What | Limit | Where it comes from |
|---|---|---|
| Rate limits | per replica, defaults in [specification §9.4](../spec/02-technical-specification.md#94-rate-limits) | `MATURA_RATE_LIMIT_*` |
| Request time | 30 s to read a request, 30 s to write a response | fixed. Not checked against large audit exports, tenant exports, SCIM bulk or `keys:rewrap` |
| Billing export | at most 500 usage events every 30 s for the whole installation (about 16 a second); more than that queues up | fixed: one batch per round, one leader |
| Change feed sequencing | 5000 changes per round, a round every 500 ms | fixed, one leader |
| Webhooks | 16 endpoints at once, each one event at a time | fixed |
| Audit streaming | 16 destinations at once, two per tenant, 100 events per request | fixed |
| Email | one at a time, up to 50 per round, a round every 2 s | fixed, one leader |
| Tenant export | 64 MiB per bundle | fixed |
| Provisioning (storage, logins, passwords) | one loop, up to about 100 jobs a round with 2 s between rounds; while all are waiting, up to four logins, then one password, then one storage job in turn | fixed, one leader |

"At most" figures are ceilings read from the code, not rates anyone has reached. Background loops run on one replica at
a time, so adding replicas does not raise their throughput.

## What grows in the database

| Data | Kept |
|---|---|
| Audit log | each tenant's retention (400 days unless set, 30 to 3650; at least 183 days for a tenant with agents), or for ever under a legal hold. Installation events are not removed. Plan for this to be the largest table, and measure it |
| Change feed (`outbox`) | 30 days |
| Email outbox | 30 days; message bodies are erased once sent or given up on |
| Idempotency keys | 24 hours |
| Tenant export bundles | 24 hours after they are ready |
| Usage events (metering) | not pruned by this version |

Backups grow with the same data. The only restore time measured so far is for an 11 MB database
([backups](backup.md#how-long-a-restore-takes)).

## How to size your installation

1. Start with the defaults and two replicas.
2. Turn on [monitoring](alerts.md) and watch `matura_http_request_duration_seconds`, the queue gauges, pod CPU and
   memory, and the database.
3. Load test your own traffic shape on a staging installation before relying on it. Sign-in load falls on Keycloak and
   its password hashing; token issuing also calls maturad; permission checks fall on OpenFGA.
4. Scale maturad for request load, the database for everything. Re-test.
