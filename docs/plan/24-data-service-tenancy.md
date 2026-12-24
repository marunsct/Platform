# 24 — Data-service tenancy: linking Postgres, Valkey, Celery and other services to an app

> **Built and merged on 2026-11-27.** Sections 1 to 3 describe the state before that work. What is built now:
> [specification §7.9](../spec/02-technical-specification.md#79-services-bindings-and-drivers) and
> [designing apps §7.3](../guide/designing-apps-for-matura.md#73-storage-modes). Of decision D7 the API answer is
> built; writing credentials as files (`matura bind`, §4.5) comes after 1.0.

Research and plan of 2026-11-26 on branch `launch-readiness` (commit `769065c`). Nothing was changed in code.

The request: "where for example postgres db is used in app i want the db to be part of the matura and the platform
should handle the multitenancy accordingly, also it should support both same db and different db tenancy … for
services like postgres, redis, celery etc via platform and just link them to the app."

How to read the marks:

- **[C]** read in the code or migrations of this repository (file given).
- **[S]** stated by a primary source fetched on 2026-11-26 (link given).
- **[J]** my judgement, or a fact I could not confirm from a primary source today.

## 1. Answer

| Question | Answer |
|---|---|
| Is Postgres "part of Matura" today? | **Partly.** Matura creates the database, schema and roles on a Postgres server an operator registers, in three modes, and drops them when the tenant is deleted. The app still has to fetch credentials, build its own connection routing, run migrations and call back. The SDK routing the specification promises is not built. |
| Same database and different database? | **Same database: yes** (`shared`, `schema`). **Different database on the same server: yes** (`database`). **Different server: no.** A server can be flagged `dedicated`, but no code path ever places a tenant on one. |
| Redis, Celery, queues, object storage? | **Nothing is built.** Doc 04 §4 and the manifest sketch in doc 06 §2 described them in October; they were never specified, scheduled or built. |
| What should be built? | One general model: an app declares **services** in its manifest, Matura creates a **binding** per tenant and service through a small **driver** per engine, and the SDK turns a binding into a ready client. Keep the Postgres work, generalise it, add Valkey and a Celery integration first. |

## 2. What exists

### 2.1 Postgres placement, as built

| Area | What it does | Where |
|---|---|---|
| Server registry | Operators register Postgres servers (host, port, admin user and password sealed, region, labels, `dedicated`, status) and test the connection. Delete is refused while placements use the server. | **[C]** `internal/api/server.go:193-197`, `internal/store/operator.go:96-271`, `migrations/0001_core.sql:137`, `0003` |
| Placement record | One row per (tenant, app): mode, manager, server, database, schema, role, sealed passwords, state. `UNIQUE (tenant_id, app_id)`. | **[C]** `migrations/0001_core.sql:153-170`, `0006_placement_provisioning.sql` |
| Choosing the mode | When a tenant enables an app: the plan's required mode, else the tenant's default, else the app's default. The manager is always the app's default. | **[C]** `internal/store/apps.go:113-133,185` |
| `shared` | Database `<app>_shared` once per server; role `<app>_owner` owns it; role `<app>_app` has DML only and no `BYPASSRLS`. All shared tenants of the app use the same two roles and passwords. Matura does not create or check the row-level security policies; the app does. | **[C]** `internal/placement/provisioner.go:233-272` |
| `schema` | Database `<app>_bridge` once per server; schema `t_<tenant>` owned by a role per tenant whose `search_path` is that schema; `public` closed. | **[C]** `provisioner.go:273-304` |
| `database` | Database `<app>_t_<tenant>` owned by a role per tenant; `CONNECT` revoked from `PUBLIC`. | **[C]** `provisioner.go:305-312` |
| Reconciling | A loop in every `maturad`, one active by advisory lock; each step checks before it creates; failures retry from 1 minute to 1 hour. | **[C]** `provisioner.go:56-108`, `internal/store/placements.go:410-420` |
| Credentials | `POST /v1/apps/{app}/placements/{tid}/credentials` returns host, port, sslmode, database, user, password, search_path, mode, `expires_at`. `purpose: migrate` returns the owner role in shared mode. | **[C]** `internal/api/placements.go:115-141`, `internal/store/placements.go:184-244` |
| App-managed storage | The app creates storage itself and registers a label; Matura holds no credentials. | **[C]** `internal/store/placements.go:96-118` |
| Delete | Tenant deletion sets placements `retiring`; the app deletes its data and calls `:deleted`; the provisioner drops the schema or database and the role. Shared mode drops nothing. | **[C]** `internal/store/placements.go:135-181`, `provisioner.go:325-372` |
| Tests | All three modes are provisioned on a real Postgres and one tenant's role is shown unable to reach another's schema or database. Coverage of `internal/placement` was 2.4% in the doc 22 review. | **[C]** `internal/api/placements_test.go:52`, `internal/placement/lifecycle_test.go:20`; doc 22 (coverage paragraph) |
| SDK | Go, Python and TypeScript have thin clients for the five placement calls. Go also has `SetTenant` / `WithTenant` (one `set_config` per transaction, shared mode only). | **[C]** `sdk/go/client.go:173-260`, `sdk/go/rls.go`, `sdk/python/src/matura/feed.py:52-81`, `sdk/typescript/src/feed.ts:132-163` |
| Portal | A badge "mode · state" per app. No operator screen for servers or placements (doc 23). | **[C]** `web/portal/src/pages/Apps.tsx:147` |
| Deployment | Compose runs one `postgres:16` for Matura's own databases; the Helm chart expects existing databases. Neither ships Valkey, a broker or a pooler. | **[C]** `deploy/compose/compose.yaml:14-90`, `deploy/helm/matura/values.yaml:106-130` |

### 2.2 Lifecycle coverage

| Event | Handled? | Evidence |
|---|---|---|
| Create | Yes | above |
| App migrations | The event and the `:ready` call exist. The app writes everything else. `matura migrate --all-tenants` (spec 02 §7.6, guide §7.4) does not exist: `cmd/matura` has `check`, `import`, `version`. | **[C]** `cmd/matura/main.go:35-42` |
| Suspend | **No.** Nothing in `internal/placement` or `placements.go` reacts to suspension; the credentials call checks the placement's state, not the tenant's. A suspended tenant's role can still log in. | **[C]** `internal/store/placements.go:204-218` |
| Disable app | Placement and data are kept on purpose; roles stay usable. | **[C]** `internal/store/apps.go:200-220` |
| Delete | Yes, for `schema` and `database`; shared mode trusts the app. | above |
| Export | The tenant export lists placements, never app data. | **[C]** spec 02 §"exports", line 911 |
| Backup | The guide and `scripts/backup.sh` cover Matura's own three databases. Tenant databases Matura created are not backed up or listed for backup. | **[C]** `docs/guide/backup.md:3-6` |
| Credential rotation | **No.** The stored password is returned every time; `expires_at` is always now + 1 hour and nothing changes at that time. | **[C]** `internal/store/placements.go:242` |
| Move between modes or servers | **No.** State `moving` exists only in the table's check constraint. A plan change does not move an existing placement. | **[C]** `migrations/0001_core.sql:165`, `apps.go:168-176` |
| Dedicated server | **No.** `PickDBServer` only selects `NOT s.dedicated`, and nothing else sets `db_server_id`. | **[C]** `internal/store/placements.go:280-304` |
| Quotas | None: no connection limit, statement timeout or size check on created roles or databases. | **[C]** `provisioner.go:176-191` |

### 2.3 What was asked for earlier and not delivered

| Asked or promised | Where | State |
|---|---|---|
| "The SDK gives the app a database session already routed and scoped to the request's tenant in every mode" (DP-7); `matura.tenant_session(principal)` with an engine cache | spec 01 DP-7, spec 02 §7.5, doc 21 slice 8, guide §7.3 | **Not built** in any SDK. Python has no `set_config` helper at all. **[C]** |
| "SDK connection router; migration hand-off" in sprint TS7b | doc 20 line 50 | Router and `matura migrate` not built. **[C]** |
| Requests for a tenant that is not ready get `503 tenant-not-ready` from the SDK | spec 02 §7.3 step 4 | Not in any SDK. **[C]** (no match for the string in `sdk/`) |
| Database on a dedicated server for silo tenants | ADR 0006, spec 02 §7.1 | Unreachable, see above. Spec says "assigned by operators (M5 moves)". |
| Rotation every 30 days (DP-9), moves (DP-8) | spec 01 | Planned for M5; not built. Stated honestly in the spec. |
| Cache with tenant key prefix and ACL user per app, object storage per tenant, search, NATS subjects per tenant | doc 04 §4 | Never specified or built. |
| Manifest `databases`, `objectStorage`, `cache: true` | doc 06 §2 | Part of the hosting module, which doc 16 dropped. The data-service part was dropped with it, without a decision of its own. |
| Background jobs | doc 06 §3 ("Temporal namespace") | Not built; Celery was never mentioned before this request. |

Smaller findings **[C]**:

- An app can have exactly one Postgres service and no other kind (`UNIQUE (tenant_id, app_id)`).
- The shared database is per app, so two apps never share a database. "Same database" means the tenants of one app.
- In shared mode every tenant's credentials call returns the same role and password. The tenant boundary there is
  the app's row-level security and nothing else.
- The provisioner has only been run against the local test Postgres. Its statements (`GRANT role TO CURRENT_USER`,
  `DROP DATABASE … WITH (FORCE)`) are untested on RDS, Cloud SQL or Azure. **[J]**
- Names can collide across apps in one corner (app `foo-t` shared database and app `foo` tenant `shared` are both
  `foo_t_shared`). `ensureDatabase` then refuses because the owner differs, so it fails closed.
  `provisioner.go:195-215`.

## 3. Current practice

Facts were fetched from the linked pages by research passes on 2026-11-26. Where a pass could not confirm a point
it is marked **[J]**.

### 3.1 PostgreSQL

- Versions: 19.0 released 2026-11-19; 18 is at 18.7; 17 at 17.12; 14 is out of support. **[S]**
  [versioning](https://www.postgresql.org/support/versioning/). Compose pins `postgres:16`. **[C]**
- Row-level security: superusers and `BYPASSRLS` roles always bypass; table owners bypass unless `FORCE ROW LEVEL
  SECURITY`; unique, primary-key and foreign-key checks bypass it and can reveal that a value exists. **[S]**
  [row security](https://www.postgresql.org/docs/current/ddl-rowsecurity.html). Views apply the owner's policies
  unless `security_invoker`. **[S]** [CREATE VIEW](https://www.postgresql.org/docs/current/sql-createview.html)
- `set_config(…, true)` lasts for the transaction only. **[S]**
  [SET](https://www.postgresql.org/docs/current/sql-set.html). That is what makes shared mode safe behind a
  transaction pooler; PgBouncer's own pages do not say so. **[J]**
- No per-tenant CPU, memory or I/O quota exists in 17 to 19. What exists: `CONNECTION LIMIT` per role and database
  (approximate), per-role `statement_timeout`, `transaction_timeout` (17). **[S]**
  [CREATE ROLE](https://www.postgresql.org/docs/current/sql-createrole.html),
  [ALTER ROLE](https://www.postgresql.org/docs/current/sql-alterrole.html),
  [17 notes](https://www.postgresql.org/docs/17/release-17.html). The quota absence is from reading the notes. **[J]**
- Many schemas or databases: the hard limits are far away; the practical cost is catalog size, which slows vacuum,
  upgrade and dump at "millions" of relations. **[S]**
  [AWS high object count](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/PostgreSQL.HighObjectCount.html).
  Citus puts schema-per-tenant at about 1 to 10 thousand tenants. **[S]**
  [Citus concepts](https://docs.citusdata.com/en/stable/get_started/concepts.html). Neon advises a project per
  tenant and against schema per tenant. **[S]** [Neon](https://neon.com/docs/guides/multitenancy)
- PgBouncer 1.26.1 (2026-10-14, ISC licence); pools are per user and database pair, so database-per-tenant
  multiplies pools; transaction mode never supports `SET`, `LISTEN` or session advisory locks; prepared statements
  work since 1.21. **[S]** [config](https://www.pgbouncer.org/config.html),
  [features](https://www.pgbouncer.org/features.html), [changelog](https://www.pgbouncer.org/changelog.html).
  Each of its last four releases fixed a CVE. Supavisor (Apache-2.0) is the tenant-aware alternative. **[S]**
  [Supavisor](https://github.com/supabase/supavisor). PgCat has had no commit since February 2025. **[S]**
  [PgCat](https://github.com/postgresml/pgcat)
- Credentials: OpenBao 2.7.3 (MPL-2.0) issues a role per request with `VALID UNTIL`, or rotates a static role;
  Vault 2.2.2 is BUSL. **[S]** [OpenBao database engine](https://openbao.org/docs/secrets/databases/),
  [Vault licence](https://github.com/hashicorp/vault/blob/main/LICENSE). Cloud tokens: RDS 15 minutes, Cloud SQL
  1 hour. **[S]** [RDS IAM](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/UsingWithRDS.IAMDBAuth.html),
  [Cloud SQL IAM](https://docs.cloud.google.com/sql/docs/postgres/iam-authentication)
- Moving a tenant out of shared tables: logical replication row filters copy only matching rows, but DDL is not
  replicated and sequences need care. **[S]**
  [row filters](https://www.postgresql.org/docs/current/logical-replication-row-filter.html),
  [restrictions](https://www.postgresql.org/docs/current/logical-replication-restrictions.html). `pg_dump -n`
  dumps one schema without its dependencies. **[S]** [pg_dump](https://www.postgresql.org/docs/current/app-pgdump.html)
- Citus (schema-based sharding, tenant moves) is AGPL-3.0. **[S]** [Citus](https://github.com/citusdata/citus/releases)
- Operators: CloudNativePG 1.30.2, Apache-2.0, CNCF Incubating since 2026-11-02, has `Database`, `DatabaseRole`
  (new in 1.30) and `Pooler` resources. **[S]** [CNPG](https://github.com/cloudnative-pg/cloudnative-pg),
  [database management](https://github.com/cloudnative-pg/cloudnative-pg/blob/release-1.30/docs/src/declarative_database_management.md).
  StackGres is AGPL; Crunchy's default images carry extra terms. **[S]**
  [StackGres](https://github.com/ongres/stackgres), [PGO](https://github.com/CrunchyData/postgres-operator)

### 3.2 Redis and Valkey

- Licences: Redis 8 is RSALv2, SSPLv1 or AGPLv3; Valkey is BSD-3. **[S]**
  [Redis licences](https://redis.io/legal/licenses/), [Valkey](https://github.com/valkey-io/valkey/releases). Valkey
  is at 9.2.1. Connecting to Redis as a client does not bind an Apache-2.0 product. **[J]** (not legal advice)
- ACLs restrict keys by pattern (`~app:tenant:*`, `%R~`/`%W~` since 7.0) and pub/sub channels (`&pattern`); new
  users have no channel access by default since 7.0. Key patterns do **not** restrict commands without key
  arguments: a user with `~tenant1:* +@all` can still run `FLUSHALL`, so dangerous commands must be denied by
  name or category. **[S]** [Redis ACL](https://redis.io/docs/latest/operate/oss_and_stack/management/security/acl/),
  [Valkey ACL](https://valkey.io/topics/acl/)
- Valkey 9.0 allows numbered databases in cluster mode; 9.1 adds ACL rules per database (`db=`); 9.2 adds ACL roles.
  Redis has none of these. Numbered databases "do not provide any form of resource isolation". **[S]**
  [9.1](https://valkey.io/blog/valkey-9-1-delivers-improvements-in-security-performance-and-more/),
  [numbered databases](https://valkey.io/blog/numbered-databases/)
- Cluster mode: multi-key commands need all keys in one slot, so a tenant prefix must be a hash tag
  (`{app:tenant}:key`) if the app uses them. Classic pub/sub is broadcast to all nodes. **[S]**
  [cluster spec](https://valkey.io/topics/cluster-spec/)
- There is no memory quota per user, prefix or database; memory limit and eviction policy are per instance. **[J]**
  (no primary page fetched; nothing in the 9.2 notes contradicts it)
- No proxy enforces a tenant prefix. Envoy's Redis proxy routes by prefix but does not enforce or strip one. **[S]**
  [Envoy](https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/other_protocols/redis)
- Kubernetes: the official Valkey operator is v0.9.0, `v1alpha1`, "not ready for production use"; the official Helm
  chart reached 1.0.0 on 2026-11-13. Bitnami stopped publishing free versioned images in August 2025. **[S]**
  [operator](https://github.com/valkey-io/valkey-operator), [chart](https://github.com/valkey-io/valkey-helm),
  [Bitnami notice](https://github.com/bitnami/charts/issues/35164)

### 3.3 Celery and RabbitMQ

- Celery 5.7.0, BSD-3. Stable brokers: RabbitMQ, Redis, SQS. **[S]** [PyPI](https://pypi.org/project/celery/),
  [brokers](https://docs.celeryq.dev/en/stable/getting-started/backends-and-brokers/index.html)
- Celery has no tenant concept. The supported hooks: `before_task_publish` can add headers in the sender, and the
  worker reads them from the request. **[S]** [signals](https://docs.celeryq.dev/en/stable/userguide/signals.html)
- The Redis transport has `global_keyprefix`, set separately for broker and result backend. An ACL-restricted user
  also needs `EVALSHA`, `SCRIPT LOAD`, `SISMEMBER` and `SADD`. **[S]**
  [Redis broker](https://docs.celeryq.dev/en/stable/getting-started/backends-and-brokers/redis.html). Whether every
  key and channel is prefixed under a strict ACL must be tested. **[J]**
- No fairness: `rate_limit` is per worker and per task type; Redis priorities are "approximate at best". **[S]**
  [tasks](https://docs.celeryq.dev/en/stable/userguide/tasks.html),
  [routing](https://docs.celeryq.dev/en/stable/userguide/routing.html)
- Beat: one scheduler per schedule at a time. **[S]**
  [periodic tasks](https://docs.celeryq.dev/en/stable/userguide/periodic-tasks.html)
- One Celery app has one broker URL, so a vhost per tenant means a worker set per tenant. **[J]**
- RabbitMQ 4.4.1, MPL-2.0. Vhosts separate names and permissions, "separation of physical resources is not a goal";
  memory and disk alarms block every connection in the cluster. Limits exist per vhost (connections, queues) and
  per user (connections, channels). **[S]** [vhosts](https://www.rabbitmq.com/docs/vhosts),
  [alarms](https://www.rabbitmq.com/docs/alarms), [user limits](https://www.rabbitmq.com/docs/user-limits)
- RabbitMQ accepts OAuth 2 tokens whose scopes name vhost and resource patterns, so a Matura-issued token could
  carry a tenant's broker permissions. **[S]** [OAuth 2](https://www.rabbitmq.com/docs/oauth2)
- Fair queues exist elsewhere: Temporal fairness keys (GA 2026-05-05, MIT) and Hatchet concurrency keys (MIT). **[S]**
  [Temporal](https://temporal.io/changelog/priority-fairness-generally-available),
  [Hatchet](https://docs.hatchet.run/home/concurrency)

### 3.4 Bindings, brokers and other platforms

- Open Service Broker API: last dated release 2019. Kubernetes Service Catalog: archived 2022. Red Hat Service
  Binding Operator: archived 2024. **[S]**
  [OSB](https://github.com/openservicebrokerapi/servicebroker/blob/master/release-notes.md),
  [catalog](https://github.com/kubernetes-retired/service-catalog),
  [SBO](https://github.com/redhat-developer/service-binding-operator)
- Service Binding Specification 1.1.0 is alive as a **format**: one directory per binding under
  `$SERVICE_BINDING_ROOT` with files `type`, `provider`, `host`, `port`, `uri`, `username`, `password`. Spring,
  Quarkus, Python, Node and Go libraries read it, and Cloud Foundry now offers it. **[S]**
  [spec](https://servicebinding.io/spec/core/1.1.0/),
  [Cloud Foundry](https://docs.cloudfoundry.org/devguide/deploy-apps/environment-variable.html)
- Crossplane 2.5.0, CNCF Graduated. In v2 composite resources have no built-in connection details. **[S]**
  [what's new](https://docs.crossplane.io/latest/whats-new/)
- Kubernetes resource claims (DRA) are for devices, not data services. **[S]**
  [DRA](https://kubernetes.io/docs/concepts/scheduling-eviction/dynamic-resource-allocation/)
- Dapr scopes components per app; there is no tenant level below the app. **[S]**
  [scopes](https://docs.dapr.io/operations/components/component-scopes/)
- KubeBlocks covers many engines but is AGPL-3.0. **[S]** [KubeBlocks](https://github.com/apecloud/kubeblocks)
- Heroku, Vercel, Railway, Render and Encore link a service per app or environment and inject variables. Of the
  platforms checked only Nile has a tenant primitive. **[S]** [Heroku](https://devcenter.heroku.com/articles/add-ons),
  [Nile](https://www.thenile.dev/docs/tenant-virtualization/tenant-isolation)
- AWS names the three shapes silo, pool and bridge, under one shared onboarding and identity. **[S]**
  [SaaS Lens](https://docs.aws.amazon.com/wellarchitected/latest/saas-lens/silo-pool-and-bridge-models.html)

Conclusion **[J]**: nobody offers per-tenant binding as a standard. Matura should adopt the Service Binding
key names for credentials, use engine operators only to create whole instances, and build the per-tenant part itself.

### 3.5 Other services, in priority order

| # | Service | Tenancy unit | Notes |
|---|---|---|---|
| 1 | Object storage | prefix per tenant with scoped credentials; bucket per tenant for dedicated | S3 allows 10,000 buckets by default. MinIO's community repository was archived on 2026-04-25; SeaweedFS (Apache-2.0) has STS. **[S]** [S3](https://aws.amazon.com/about-aws/whats-new/2024/11/amazon-s3-up-1-million-buckets-per-aws-account), [MinIO](https://github.com/minio/minio), [SeaweedFS](https://github.com/seaweedfs/seaweedfs) |
| 2 | RabbitMQ | vhost per app; vhost per tenant for dedicated | §3.3. Topology operator has `Vhost`, `User`, `Permission` kinds. **[S]** [operator](https://github.com/rabbitmq/messaging-topology-operator) |
| 3 | Vectors | pgvector inside the Postgres binding | No new driver; needs an extension allow-list (§6, A8). pgvector 0.8.7. **[S]** [pgvector](https://github.com/pgvector/pgvector) |
| 4 | Search | index per tenant, or shared index with a tenant filter | OpenSearch 3.10.0. **[S]** [releases](https://opensearch.org/releases/). Its document-level security was not checked. **[J]** |
| 5 | Kafka | topic prefix with prefixed ACLs and per-user quotas | Kafka 4.4.0; Strimzi 1.3.1 (CNCF Incubating). **[S]** [multi-tenancy](https://kafka.apache.org/43/operations/multi-tenancy/), [Strimzi](https://github.com/strimzi/strimzi-kafka-operator/releases) |
| 6 | NATS | account per app or tenant, with JetStream limits per account | Apache-2.0, CNCF Graduated 2026-11-02. **[S]** [accounts](https://docs.nats.io/running-a-nats-service/configuration/securing_nats/accounts) |

## 4. Recommended architecture

All of this section is **[J]** unless marked.

### 4.1 Four terms

| Term | Meaning | Today |
|---|---|---|
| **Service instance** | A running engine an operator registers with admin credentials: kind (`postgres`, `valkey`, later `rabbitmq`, `s3`), endpoint, region, `dedicated`, labels. May be a managed service. | `db_server`, Postgres only |
| **Service** | What an app declares it needs, by name, in its manifest. | `spec.tenancy`, one implicit Postgres |
| **Binding** | What Matura created for one (tenant, app, service): mode, instance, namespace (database, schema, key prefix, vhost, bucket), credentials, state. An **app binding** has no tenant and carries what all shared tenants use. | `placement` |
| **Driver** | Code in `maturad` that knows one engine: check an instance, ensure, suspend, resume, rotate, drop, measure. | `internal/placement`, not an interface |

Matura registers instances; it does not run them. Doc 16 dropped hosting, and managed services must work. Creating
whole instances through Kubernetes operators is an optional later step (phase C).

### 4.2 Manifest

```yaml
spec:
  services:
    - name: main                      # the app's name for it; becomes the binding name
      kind: postgres
      modes: [shared, schema, database]
      default: shared
      manager: platform               # or app (the app creates it and registers a label, as today)
      extensions: [vector]            # created by Matura; must be on the operator's allow-list
    - name: cache
      kind: valkey
      modes: [shared, tenant]
      default: shared
    - name: jobs
      kind: celery                    # not an engine: a recipe over two other services
      broker: cache                   # or a rabbitmq service
      results: cache
      database: main                  # the session a task gets
```

`spec.tenancy` stays valid and means a Postgres service named `main`. A plan can require a mode per kind
(`plan.limits.services.postgres.mode: database`, `…dedicated: true`).

### 4.3 Modes

One ladder for every kind; the owner's "same DB" is the first two rungs and "different DB" the last two.

| Rung | Postgres | Valkey / Redis | RabbitMQ (phase C) | Object storage (phase C) | Engine enforces the tenant boundary? |
|---|---|---|---|---|---|
| Shared | `shared`: one database, row-level security | `shared`: one ACL user per app, keys `{app}:{tenant}:…` set by the SDK | one vhost per app, tenant in message headers | one bucket per app, prefix per tenant | Postgres: yes, if the app's policies are right. Others: **no**, the SDK does |
| Own namespace, shared instance | `schema`, `database` | `tenant`: an ACL user per tenant limited to its key and channel prefix | vhost and user per tenant | prefix with scoped credentials, or bucket per tenant | Yes |
| Dedicated instance | `database` on a `dedicated` server | `tenant` on a `dedicated` instance | dedicated cluster | separate account or endpoint | Yes, and resources too |

The app binding in shared rungs is always confined to the app (`~{app}:*`, its own database), so one app can never
read another app's data whatever the app's code does.

### 4.4 Provisioning and reconciling

- Generalise the existing loop; do not replace it. Same leader lock, check-before-create steps, backoff and states.
- Driver interface: `Check(instance)`, `Ensure(binding)`, `Suspend`, `Resume`, `Rotate`, `Drop`, `Observe`. Drivers
  speak the engine's own protocol (SQL, `ACL SETUSER`, RabbitMQ HTTP API, S3 API), so they work on Compose, VMs,
  Kubernetes and managed services alike.
- Add a slow drift pass (hourly): the role, database, ACL user still exist and are still closed. Drift is repaired
  and recorded in the audit log.
- Enabling an app creates one binding per declared service. The tenant is `ready` for the app when every binding is.

### 4.5 Credentials

- One call: `POST /v1/apps/{app}/bindings/{service}/credentials` with `{tenant, purpose}`. The answer uses the
  Service Binding key names (`type`, `provider`, `host`, `port`, `username`, `password`, `uri`, plus `database`,
  `search_path`, `key_prefix`, `mode`) and a true `expires_at`.
- App bindings can also be written as files under `$SERVICE_BINDING_ROOT/<name>/` by a `matura bind` command or
  init container, so frameworks that read that format need no SDK. Tenant bindings need the API.
- Rotation at 1.0: Matura changes the password in place on a schedule; `expires_at` is the next change; the SDK
  fetches again on an authentication failure. Open connections are not affected by a password change. Later:
  OpenBao's database engine issues a role per request (already planned for M5).
- Secrets stay sealed under the tenant key as today **[C]** (`internal/store/placements.go:359-372`).

### 4.6 SDK surface

| Language | Postgres | Cache | Jobs |
|---|---|---|---|
| Python | `matura.tenant_session(principal)` for SQLAlchemy, sync and async: shared pool with `set_config`, `search_path` for schema mode, LRU of small pools for database mode, `503 tenant-not-ready`, `application_name` set to app and tenant | `matura.cache.for_tenant(principal)`: a client plus `key()` that adds the prefix (hash-tagged when the instance is a cluster) | `matura.celery.MaturaCelery` (below) |
| Go | `matura.TenantPool` over pgx, same rules | `matura.TenantKeys` | none |
| TypeScript | `tenantClient(principal)` for `pg` | key helper | none |

`MaturaCelery`:

1. Configures broker and result backend from the app binding, with `global_keyprefix` inside the app's key space.
2. On publish, copies the current tenant, workspace and user into task headers (`before_task_publish`). A task
   published with no tenant is refused unless declared `tenantless=True`.
3. On the worker, sets the same context before the task runs, gives the task `tenant_session`, and clears it after.
   Tasks for a suspended or deleted tenant (read from `matura_tenant`) are dropped with a log line, not run.
4. Routes tasks of tenants on a dedicated rung to queue `t.<tenant>`, so the operator can give them their own
   workers. Everyone else shares the default queues.
5. `for_each_tenant(task)`: beat fires one entry; the helper enqueues one task per active tenant. No per-tenant
   beat entries, so the single-scheduler rule stays simple.
6. A test mode that runs eagerly with a fake principal.

Task headers are trusted because only the app's own credentials can publish to its broker. A worker never takes a
tenant from task arguments.

### 4.7 What is guaranteed and what is not

| Guaranteed (and tested) | Not guaranteed |
|---|---|
| App A's credentials cannot reach app B's data, in every kind and mode. | Shared rung, Valkey and Celery: tenant separation inside one app depends on the app using the SDK helpers. A raw client call with a hand-built key crosses tenants. |
| Own-namespace and dedicated rungs: tenant A's credentials cannot read, write, list or subscribe to tenant B's. | Shared Postgres: correct only if every table has a forced policy. Matura can check this (conformance) but the app writes the policies. Unique and foreign-key errors can reveal that a value exists **[S]**. |
| A suspended or deleted tenant's own credentials stop working. | Any rung on a shared instance: no CPU, memory or I/O fairness. A heavy tenant slows the others; a full Valkey evicts or refuses for everyone; a RabbitMQ alarm blocks every vhost **[S]**. Only a dedicated instance fixes this. |
| Dropping a binding removes the namespace and the credentials. | Names are visible: a Postgres role can list other schema and role names in the catalog. |
| | Fair task scheduling between tenants. Celery cannot do it **[S]**; dedicated queues are the only lever. |

### 4.8 Quotas

| Kind | Enforced by the engine | Measured, then acted on |
|---|---|---|
| Postgres | `CONNECTION LIMIT`, `statement_timeout`, `idle_in_transaction_session_timeout` per role, from plan limits | size of database or schema; alert, then entitlement refusal in the app |
| Valkey | connection limits only at instance level | sampled key count and memory per prefix; alert; move the tenant to a dedicated instance |
| RabbitMQ | vhost and user limits, queue length policies | queue depth per tenant queue |

### 4.9 Lifecycle

| Event | Behaviour |
|---|---|
| Enable app | bindings `requested` → `provisioned` → app migrates → `ready` (as today, per service) |
| Suspend / resume | own-namespace rungs: credentials disabled in the engine and open connections ended; shared rung: SDK refuses from `matura_tenant.status`; the credentials call answers `409 tenant-suspended` |
| Rotate | §4.5 |
| Delete | as today for Postgres; Valkey: delete the ACL user and unlink the prefix; shared rungs: the app confirms, then Matura sweeps the tenant prefix as a second line |
| Migrations | the app's own; the SDK walks every binding and reports `ready` |
| Backup | the operator backs up instances; Matura lists every database, schema and prefix it created so the backup can be checked against it; per-tenant restore only where a tenant has its own database |
| Export | after 1.0: `pg_dump` of a tenant's schema or database as an operator action; shared rung stays the app's job |
| Move | after 1.0: freeze writes for the tenant, copy, verify counts, switch the binding, keep the old copy 7 days (DP-8) |

### 4.10 Observability

- Metrics: bindings by kind, mode and state; provisioning time; failures; drift repairs; credentials issued;
  password age; per-tenant size and connections where the engine reports them.
- Audit: every provision, credential issue, rotation, suspension and drop, with the app and tenant.
- SDK: `application_name` on Postgres connections and the tenant in Celery task logs, so the operator's own
  database and worker dashboards can be split by tenant.
- Readiness module: a control per kind ("every tenant binding is closed to other tenants", "no password older than
  the rotation period").

## 5. Alternatives considered

| Alternative | Why not |
|---|---|
| Kubernetes resources only (Crossplane, CNPG `Database`, topology operator) | Excludes Compose, VM and managed-service installs, which the product supports. Crossplane v2 composites carry no connection details **[S]**. Operators stay useful for creating whole instances. |
| Implement the Open Service Broker API | Frozen since 2019 **[S]**; models a binding per app, not per tenant. |
| Put Dapr between app and services | No tenant level below the app **[S]**; apps would have to give up their native clients. |
| A Matura proxy in the data path (tenant-aware pooler, key-prefix proxy) | Breaks "the app never waits on Matura" (doc 17), adds a failure point, and no existing proxy enforces prefixes **[S]**. |
| An ACL user per tenant in Valkey for everyone | Needs a connection per tenant in the app. Kept as the `tenant` mode for those who need it. |
| A RabbitMQ vhost per tenant as the Celery default | One broker URL per Celery app means a worker set per tenant **[J]**. Kept for dedicated tenants. |
| Numbered databases as the Redis tenant unit | No resource isolation **[S]**; per-database ACLs exist only in Valkey 9.1+ **[S]**. |
| Citus or a "tenant virtualisation" database | Citus is AGPL **[S]**; both replace the app's database rather than link it. |
| KubeBlocks as the single operator | AGPL-3.0 **[S]**. |
| Matura runs the engines itself | Hosting was dropped in doc 16; it would make Matura responsible for every customer's data durability. |
| Replace Celery with Temporal or Hatchet | Apps already use Celery. Worth offering later for tenants who need fairness. |

## 6. Build plan

Sizes: **S** under half a session, **M** one session, **L** one full session with little margin. Each item ends
with its acceptance test. Every item updates spec 02, the OpenAPI file and the changelog.

### Phase A — make the Postgres promise true (before 1.0)

| # | Item | Size | Acceptance test |
|---|---|---|---|
| A1 | Correct spec 02 §7, spec 03 §10 and the guide so they say what is built and what is not | S | every statement in §7 has a test or is marked planned |
| A2 | Dedicated servers: plan flag `dedicated`; operator call to assign a server to a tenant's placement; the provisioner honours it and never puts a dedicated tenant on a shared server | M | a tenant on such a plan stays `requested` with a clear message until assigned, then lands on that server only |
| A3 | Suspend and resume: `NOLOGIN` plus ending connections for per-tenant roles; `409 tenant-suspended` from the credentials call; the reverse on resume | M | a suspended tenant's role cannot connect; after resume it can; shared tenants are untouched |
| A4 | Python `tenant_session` for the three modes, sync and async, with credential cache, engine LRU and `tenant-not-ready` | L | one FastAPI handler passes the cross-tenant suite in all three modes (DP-7) |
| A5 | Go `TenantPool` | M | same suite in Go |
| A6 | TypeScript `tenantClient` | M | same suite in TypeScript |
| A7 | Python migration helper: walk every placement, run Alembic, report `ready`; hook for `placement.provisioned` | M | three tenants in three modes are migrated by one command; a failing tenant does not stop the others |
| A8 | Role limits from the plan (connection limit, timeouts) and an extension allow-list created by the provisioner | M | limits are visible in `pg_roles`; a listed extension exists in a new tenant database; an unlisted one is refused |
| A9 | Rotation in place with a true `expires_at`; SDKs fetch again on an authentication failure | M | a load test runs through a rotation with no failed request |
| A10 | Run the provisioner tests on password-auth Postgres 16 and 18 in CI (with doc 22 items T1 and V1) | S | CI green on both |

### Phase B — linked services, Valkey and Celery (recommended before 1.0, decision D1)

| # | Item | Size | Acceptance test |
|---|---|---|---|
| B1 | ADR 0010 and specification text for services, bindings, drivers and the credential format | S | owner approves |
| B2 | Migration: `service_instance` and `binding` generalise `db_server` and `placement`; old tables become views or are renamed with the API unchanged | L | every existing placement and db-server test passes unchanged |
| B3 | Driver interface; Postgres moved behind it with no behaviour change | M | same tests pass; a fake driver proves the loop is engine-neutral |
| B4 | Manifest `services`, with `tenancy` as an alias; enabling an app creates a binding per service; `binding.*` events (`placement.*` kept for the Postgres service) | M | an app with two services gets two bindings; an old manifest behaves as before |
| B5 | Bindings API, credentials in Service Binding key names, OpenAPI, clients in three SDKs; drift pass | M | contract test vectors for the new calls pass in all three SDKs |
| B6 | Valkey driver: register instance, `shared` and `tenant` modes, suspend, rotate, drop, dedicated assignment | L | on Valkey 8 and 9 and Redis 7: a tenant user cannot read, scan, subscribe to or flush another tenant's keys; an app user cannot reach another app's |
| B7 | Python cache helper and Go/TypeScript key helpers; hash-tagged prefix on clusters | M | the cross-tenant suite passes for cache reads and pub/sub in both modes |
| B8 | `matura.celery`: configuration from the binding, header propagation, worker context and session, refusal of tenantless tasks, suspended-tenant drop, dedicated queues, `for_each_tenant`, test mode | L | a task enqueued in tenant A's request runs with A's session; a task with no tenant is refused; a suspended tenant's task is not run; Celery works under the app's restricted ACL user |
| B9 | Compose profile with Valkey and a sample FastAPI + Celery app in the end-to-end suite; Helm values for an existing Valkey (no bundled chart) | M | `scripts/e2e.sh` runs the sample for two tenants |
| B10 | Portal: bindings per app for tenant admins; service instances and bindings for operators (with doc 23) | M | browser test shows both |
| B11 | Conformance kit: level 3 checks for cache keys and tasks | M | a deliberately leaky sample fails |

### Phase C — after 1.0

| # | Item | Size |
|---|---|---|
| C1 | RabbitMQ driver (vhost per app and per tenant, limits), Celery on it; later OAuth 2 tokens from Matura | L + M |
| C2 | Object storage driver (prefix and bucket modes, scoped or presigned access), SDK helpers | L + M |
| C3 | Postgres moves between modes and servers (DP-8) | 3 × L |
| C4 | OpenBao dynamic credentials; delivery through External Secrets on Kubernetes | L |
| C5 | Create dedicated instances on Kubernetes through CloudNativePG, the RabbitMQ operators and the Valkey chart | 3 × M |
| C6 | Per-tenant export and backup evidence for schema and database modes | L |
| C7 | Usage metering per binding into billing | M |
| C8 | Pooler guidance and tests with PgBouncer (with doc 22 item D6) | M |
| C9 | Fair job execution: evaluate Temporal fairness keys and Hatchet | M |
| C10 | Search, Kafka, NATS drivers, in the order of §3.5, when an app needs them | L each |

Phase A is about 9 sessions, phase B about 11.

**Status 2026-11-27:** everything planned before 1.0 is built and merged (A1 to A10, B1 to B11, and
`TenantSync`), except the files of decision D7, which come after 1.0.

## 7. Decisions for the owner

**Decided by the owner on 2026-11-26: every recommendation below is accepted.** Phases A and B are in 1.0.

| # | Decision | Recommendation |
|---|---|---|
| D1 | What goes into 1.0: phase A only, or A and B | **A and B.** A closes promises the specification already makes. B is what this request asks for, and it settles the manifest and API shape before 1.0 freezes them. If time is short, ship A, B1 to B5 (the model) and move B6 to B11 to 1.1. |
| D2 | Does Matura run the engines or only use registered ones | **Register only** at 1.0, including managed services. A Compose profile for development. Creating instances on Kubernetes later (C5). |
| D3 | Which cache engine is the default and which are supported | **Valkey** as the documented and tested default (BSD-3). Redis 7+ supported as a client target. Per-database ACLs are not used, so both behave the same. |
| D4 | First Celery broker | **Valkey**, because its driver is built in phase B. RabbitMQ in C1 for those who want stronger delivery and priorities. |
| D5 | Accept that the shared rung for cache and jobs is enforced by the SDK, not the engine | **Yes**, stated plainly in the guide, with the `tenant` mode and dedicated instances for tenants that need engine enforcement. |
| D6 | Names: keep `placement` and `tenancy`, or move to `binding` and `services` | **Add** `services` and `bindings`; keep the old names as aliases through 1.x. |
| D7 | Credential format | **Service Binding Specification key names**, in the API answer and as files. *Built: the API answer; files after 1.0.* |
| D8 | Rotation at 1.0 | **In place with SDK retry** (A9). Dynamic credentials with OpenBao after 1.0. |
| D9 | Postgres versions for registered servers | **15 and newer**; test 16 and 18 in CI; add 19 when it has a few minor releases. |
| D10 | Moves between modes | **After 1.0.** Until then say clearly that a tenant's mode is fixed when it enables the app and a plan change does not move data. |
