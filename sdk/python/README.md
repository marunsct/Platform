# Matura SDK for Python

Verify Matura access tokens, check permissions, and keep the `matura_*` contract tables in sync
([app integration contract](../../docs/spec/03-app-integration-contract.md),
[designing an app for Matura](../../docs/guide/designing-apps-for-matura.md)).

Python 3.11 or later. The extras add the FastAPI helpers and the contract tables (SQLAlchemy):

The package is not published yet. Install it from your copy of the Matura repository (or from Git):

```sh
pip install "/path/to/matura/sdk/python[fastapi,sqlalchemy]"
pip install "matura[fastapi,sqlalchemy] @ git+https://github.com/marunsct/Platform#subdirectory=sdk/python"
```

Where this page names an extra such as `matura[cache]`, add it between the brackets of the same command.

```python
from matura import Verifier, Contract, MaturaAPI, Sync
from matura.fastapi import MaturaFastAPI, webhook_router

verifier = Verifier(issuer="https://id.example.com/realms/matura", audience="agentcanvas")
matura = MaturaFastAPI(verifier)

@app.post("/workflows")
async def create(p = matura.require_permission("workflow.write")):
    ...  # p.tenant_id, p.user_id, p.workspace_id, p.permissions

contract = Contract("postgresql")                       # or "sqlite"
app.include_router(webhook_router(WEBHOOK_SECRET, contract, engine.begin))
sync = Sync(MaturaAPI(MATURA_URL, "agentcanvas", CLIENT_ID, CLIENT_SECRET), contract, engine.begin)
await sync.catch_up()                                  # at start-up and hourly
```

The verifier accepts access tokens only: ID, refresh and logout tokens are refused, although they carry the same
audience ([contract §2.1](../../docs/spec/03-app-integration-contract.md)). It keeps the realm's signing keys for 5
minutes, and longer while the certs endpoint is unreachable.

Access to an app is only through roles. Your manifest's `owner_role` is the role an organisation's **owners** hold
without a grant; `default_role` is only the role Matura suggests when an admin gives one, never granted by itself. A
member who was given nothing gets a valid token with empty `p.roles` and `p.permissions`: `require_permission`
answers 403, so show such a person a "no access" page rather than an error
([contract §2](../../docs/spec/03-app-integration-contract.md#2-the-access-token)).

To refuse revoked tokens before they expire, give the verifier a set and keep it current in every process (the set is
per process and fail-open: contract §2.2):

```python
revs = Revocations()                                    # Verifier(..., revocations=revs)
api = MaturaAPI(MATURA_URL, "agentcanvas", CLIENT_ID, CLIENT_SECRET)
task = asyncio.create_task(revs.poll(api))              # loads now, then every 5 s; task.cancel() at shutdown
```

Resource permissions, with an authorization model in the manifest (contract §11; 501 without OpenFGA):

```python
api = MaturaAPI(MATURA_URL, "agentcanvas", CLIENT_ID, CLIENT_SECRET)
await api.write_relations(p.tenant_id, writes=[(f"user:{p.user_id}", "owner", f"canvas:{canvas_id}")])
allowed = await api.check(p.tenant_id, f"user:{p.user_id}", "editor", f"canvas:{canvas_id}")
results = await api.batch_check(p.tenant_id, [(f"user:{p.user_id}", "viewer", f"canvas:{c}") for c in ids])
```

## The user's organisations

An app that draws its own switcher lists them from its backend with the user's access token (contract §2.4):

```python
orgs = await api.my_tenants(user_token)   # orgs[i]["slug"], ["name"], ["selectable"], ["reason"]
```

It answers for the token's app and user only; the app's secret is not sent. `SyncMaturaAPI` has it too.

## Database sessions per tenant

An app with more than one service (technical specification §7.9) uses `bindings`, `binding`, `register_binding`,
`binding_ready`, `binding_deleted` and `binding_credentials(tenant, service)` of `MaturaAPI` or `SyncMaturaAPI`; the
placement calls are those of the service `main`, which is also the one `matura.db` routes.
`app_binding_credentials(service)` returns the login the app's shared tenants use, which no tenant narrows.

With platform-managed placements (technical specification §7), `matura.db` gives a SQLAlchemy session that is already
routed to the tenant's database and scoped to it, in all three modes. Install the `postgres` extra
(`pip install "matura[fastapi,postgres]"`: SQLAlchemy, asyncpg and psycopg).

```python
from sqlalchemy.ext.asyncio import AsyncSession
from matura import MaturaAPI
from matura.db import TenantRouter

tenants = TenantRouter(MaturaAPI(MATURA_URL, "agentcanvas", CLIENT_ID, CLIENT_SECRET))   # one per process
matura = MaturaFastAPI(verifier, tenants=tenants)
matura.install(app)                                       # refusals as problem+json

@app.get("/runs")
async def runs(db: AsyncSession = Depends(matura.tenant_session)):
    return (await db.execute(select(Run))).scalars().all()  # this tenant's rows only

async with tenants.tenant_session(tenant_id) as db:        # a background job: the id from its payload
    ...
# at shutdown: await tenants.aclose()
```

Synchronous code uses `SyncTenantRouter(SyncMaturaAPI(...))` and `with tenants.tenant_session(p) as db:`.

- The session commits when the block (or the handler, before the response is sent) ends, rolls back when it raises, and
  cannot be used afterwards. Every transaction, also one after your own `commit()`, starts with `matura.tenant_id`,
  `matura.workspace_id`, `matura.user_id`, `application_name` (`<app>:<tenant>`) and, in schema mode, `search_path` (the tenant's schema, then `public`, for extensions).
- Shared mode relies on your row-level security policies; write them with
  `nullif(current_setting('matura.tenant_id', true), '')::uuid`, so a statement outside a tenant session sees nothing.
  Connections of the shared pool are reset (settings, temporary tables, cursors, listens, advisory locks) before the
  next tenant gets them.
- Schema tenants share a database (as shared tenants do): `NOTIFY` and advisory locks cross tenants, and table names
  and sizes can be read. Put the tenant in channel names and lock keys, and use database mode where a tenant needs
  that separation ([guide](../../docs/guide/designing-apps-for-matura.md#73-storage-modes)).
- `TenantNotReady` (503 with `Retry-After`, problem type `tenant-not-ready`) until the placement is `ready`;
  `TenantSuspended` (403, `tenant-suspended`) while the tenant is suspended.
- Credentials are kept in memory and asked for again after `max_age` (60 s). Pass every event your webhook or feed
  receives to `tenants.handle_event(event)` and a change takes effect at once in that process. While maturad cannot be
  reached, a tenant already served is served until its credentials' `expires_at`, at most an hour.
- Matura replaces database passwords in place (`expires_at`). A refused login is not passed on: the password is asked
  for again and the connection retried before your code runs, so a rotation fails no request.
- Pools: one for all shared tenants (`shared_pool_size`), one small one per schema or database tenant (`pool_size`,
  `max_overflow`), at most `max_engines` kept (200; one in use is never closed), unused ones closed after
  `idle_seconds` (10 minutes).
- The app-managed manager is not routed (`RoutingError`): connect to storage you created with your own code.

## A cache per tenant (Valkey or Redis 7+)

For a service of kind `valkey` in the manifest (`pip install matura[cache]`):

```python
from matura.cache import TenantCaches          # SyncTenantCaches for synchronous code

caches = TenantCaches(api, service="cache")    # one per process

async with caches.for_tenant(principal) as cache:
    await cache.client.set(cache.key("greeting"), "hello", ex=60)
    await cache.client.publish(cache.channel("events"), "changed")
```

Start **every** key and channel with `cache.key()` and `cache.channel()`. In the `shared` mode all shared tenants log
in as one user and this prefix is the only thing that keeps them apart; in the `tenant` mode the server refuses
anything outside it. Your logins cannot `SCAN`, `KEYS` or flush, and only a `tenant` login can subscribe by pattern
(`cache.pattern()`). Pass your events to `caches.handle_event`; a suspended tenant raises `TenantSuspended`.

## Celery for many tenants

With a `celery` service in the manifest (`pip install matura[celery]`):

```python
from matura.celery import MaturaCelery

jobs = MaturaCelery("notes", api=api, broker="queue", results="queue", database=router)  # sync API and router

@jobs.task
def digest() -> None:
    with jobs.session() as db:
        ...

with jobs.acting_for(principal):
    digest.delay()
```

The broker and result backend come from the app binding; the tenant, workspace and user travel in message headers and
are set again around the task. A task without a tenant is refused unless `tenantless=True`; tasks of suspended or
deleted tenants are not run. `for_each_tenant`, `dedicated_queues=True` and `with jobs.eager(principal):` for tests are
there too. The headers are not signed: whoever holds the app's broker login can publish for any of its tenants
(technical specification §7.9.8).

## Migrations

Run your Alembic migrations in every tenant's storage and report new placements ready, with the `migrate` extra:

```sh
MATURA_API=https://id.example.com MATURA_APP=agentcanvas MATURA_CLIENT_SECRET=… \
    python -m matura.migrate --all-tenants --alembic alembic.ini     # or: matura-migrate …; --tenant <id>
```

`env.py` must migrate on the connection it is given (the command refuses to report a tenant ready otherwise):

```python
connection = config.attributes.get("connection")
if connection is None:
    ...                                   # your usual engine, for development
else:
    context.configure(connection=connection, target_metadata=target_metadata)
    with context.begin_transaction():
        context.run_migrations()
```

- Each tenant is migrated as the role that owns its tables, after the contract tables (with row-level security in
  shared mode). The shared database is migrated once per run. A failing tenant is reported and the others go on; exit
  status 1. Tenants not provisioned, suspended or being deleted are skipped.
- A plan may give a tenant's role a `statement_timeout` and an idle-in-transaction timeout, and that role also
  migrates. The migrating session sets its own: none, or `--statement-timeout-ms` / `statement_timeout_ms=`.
- In shared mode the owner is subject to your tables' forced row-level security: a data migration sets
  `matura.tenant_id` tenant by tenant, or it changes nothing. The contract tables do not force it on the owner, which
  applies events, the feed and snapshots for every tenant: connect `webhook_router` and `Sync` as the owner
  (`credentials(tenant, migrate=True)` for platform-managed storage), and requests as the runtime role.
- New tenants: `webhook_router(secret, contract, begin, after_commit=migrator.handle_event)`, with
  `migrator = Migrator(SyncMaturaAPI(...), alembic_upgrade("alembic.ini"))`. Not from a `contract.on` hook: that runs
  inside the event's transaction. A failure there is logged; the next run of the command picks the tenant up.
- App-managed storage: `Migrator(..., app_managed=lambda placement: url)`.
- With `after_commit` taken, give a tenant router the events too:
  `after_commit=lambda e: (tenants.handle_event(e), migrator.handle_event(e))`.

## Contract tables in every tenant's storage

`Sync` and `webhook_router` write one database. With tenants in `schema` or `database` mode the `matura_*` tables are in
each tenant's storage; `matura.tenantsync.TenantSync` keeps them all (technical specification §7.8; the `postgres`
extra):

```python
from matura.fastapi import tenant_webhook_router
from matura.tenantsync import TenantSync

sync = TenantSync(MaturaAPI(MATURA_URL, "agentcanvas", CLIENT_ID, CLIENT_SECRET), contract,
                  on_event=tenants.handle_event)                  # one per process
app.include_router(tenant_webhook_router(WEBHOOK_SECRET, sync))
report = await sync.catch_up()                                    # at start-up and at least hourly
```

- It writes as the owner of each storage, after the migration created the tables. Hooks on `contract` run once in each
  storage an event is written to.
- Each storage keeps its own place in the feed: one that is unreachable, suspended, not migrated or whose hook fails is
  in `report.waiting` or `report.failed`, holds nobody back, and gets the same changes later. New and moved storage
  gets a full copy.
- The webhook receiver answers 204 although a storage could not be written: **run `catch_up` periodically**, or that
  event is lost.
- `report.retiring` lists tenants being deleted: delete their data and call `placement_deleted`.
- App-managed storage: `TenantSync(..., app_managed=lambda placement: url)` with an async driver's URL.

Tests: `matura.testing.FakeIssuer` mints tokens for any tenant, roles and permissions; pass `issuer.jwks` to
`Verifier(..., jwks=...)`.

Run the SDK's own tests: `uv run pytest` (set `MATURA_TEST_DATABASE_URL`, a PostgreSQL superuser, to also test on
PostgreSQL, tenant routing and migrations included).

## Limits to know about

- When no signing keys can be loaded, verification fails with `KeysUnavailable`: answer 503, not 401.
- The webhook receiver refuses bodies over 1 MiB (`max_bytes`).
- A snapshot adds and updates rows but removes none, so after missed changes an app reconciles removed roles and
  organisations itself (contract §7, "What a snapshot does not repair").
