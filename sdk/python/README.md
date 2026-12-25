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
sync = Sync(MaturaAPI(MATURA_URL, "agentcanvas", CLIENT_ID, MATURA_APP_SECRET), contract, engine.begin)
await sync.catch_up()                                  # at start-up and hourly
```

`MATURA_APP_SECRET` is [the app's own secret](../../docs/user-guide/developers.md#how-to-get-your-apps-secret), for its
calls to Matura. It is not `MATURA_CLIENT_SECRET`, the sign-in client's, which [the sign-in kit](#sign-people-in) reads.

The verifier accepts access tokens only: ID, refresh and logout tokens are refused, although they carry the same
audience ([contract §2.1](../../docs/spec/03-app-integration-contract.md)). It keeps the realm's signing keys for 5
minutes, and longer while the certs endpoint is unreachable.

Access to an app is only through roles. Your manifest's `owner_role` is the role an organisation's **owners** hold
without a grant; `default_role` is only the role Matura suggests when an admin gives one, never granted by itself. A
member who was given nothing gets a valid token with empty `p.roles` and `p.permissions`: `require_permission`
answers 403, so show such a person a "no access" page rather than an error
([contract §2](../../docs/spec/03-app-integration-contract.md#2-the-access-token)).

A token with over 40 permissions carries `perms_ref` instead of `perms`. Give the verifier a source for them, or
`require_permission` answers 500 for such a token. `RolePermissions` reads `matura_app_role` and keeps it for 60 seconds;
while it cannot be read the answer is 503:

```python
Verifier(..., role_permissions=RolePermissions(engine.begin))   # SyncRolePermissions for verify() and a sync engine;
                                                                # or your own function from roles to permissions
```

`on_principal` of `MaturaFastAPI` may also return a principal of its own, which replaces the token's.

To refuse revoked tokens before they expire, give the verifier a set and keep it current in every process (the set is
per process and fail-open: contract §2.2):

```python
revs = Revocations()                                    # Verifier(..., revocations=revs)
api = MaturaAPI(MATURA_URL, "agentcanvas", CLIENT_ID, MATURA_APP_SECRET)
task = asyncio.create_task(revs.poll(api))              # loads now, then every 5 s; task.cancel() at shutdown

# without an event loop (Flask, Django, Celery), in each worker process:
stop = revs.poll_in_thread(SyncMaturaAPI(MATURA_URL, "agentcanvas", CLIENT_ID, MATURA_APP_SECRET))   # stop.set() ends it
```

A revocation covers tokens issued up to 5 seconds after it, and with a set a token without `iat` is refused. The set keeps
revocations for 15 minutes, or longer when the loaded list says so.

Resource permissions, with an authorization model in the manifest (contract §11; 501 without OpenFGA):

```python
api = MaturaAPI(MATURA_URL, "agentcanvas", CLIENT_ID, MATURA_APP_SECRET)
await api.write_relations(p.tenant_id, writes=[(f"user:{p.user_id}", "owner", f"canvas:{canvas_id}")])
allowed = await api.check(p.tenant_id, f"user:{p.user_id}", "editor", f"canvas:{canvas_id}")
results = await api.batch_check(p.tenant_id, [(f"user:{p.user_id}", "viewer", f"canvas:{c}") for c in ids])
```

## Sign people in

`matura.signin` is the backend of a FastAPI app's sign-in: it sends people to Matura, keeps the tokens on the server and
gives the browser a cookie it cannot read ([contract §13](../../docs/spec/03-app-integration-contract.md#13-the-sign-in-kit)).

```python
from fastapi import Depends, FastAPI
from matura.signin import Session, SignIn

app = FastAPI()
signin = SignIn.from_env()      # MATURA_ISSUER, _CLIENT_ID, _CLIENT_SECRET, _APP_URL, _SESSION_SECRET, _URL
signin.install(app)             # /auth/sign-in, /callback, /sign-out, /switch, /me, /organisations, and the cookies

@app.get("/notes")
async def notes(s: Session = Depends(signin.require())): ...            # s.principal, s.access_token, s.expires_at

@app.delete("/notes/{id}")
async def drop(id: str, s: Session = Depends(signin.require(permission="note.write", step_up=True))): ...

@app.get("/api/notes")
async def api(s: Session = Depends(signin.require(bearer=True))): ...   # or Authorization: Bearer, for agents
```

With `MATURA_URL` and `MATURA_APP_SECRET` set, a route with `bearer=True` takes [API keys](../../docs/guide/api-keys.md) too;
`s.principal.api_key` then says which. Without the kit: `await ApiKeys(MaturaAPI(…)).verify(value)`.

`MATURA_SESSION_SECRET` is `openssl rand -base64 32`; to change it, put the new one first and the old one after a comma for
12 hours. The manifest needs `auth.redirect_uris: [<app>/auth/callback]` and `auth.post_logout_redirect_uris: [<app>/]`.
Without a session a page goes to sign-in and comes back; other requests get 401 with `sign_in_url`. Sign out and switch
with a form of your page (`method="post"`), or `fetch` with `URLSearchParams`: a request that changes something is refused
unless it comes from the app itself. `error_page=` replaces the kit's error page; a route that catches
`matura.signin.Refused` (as from `s.organisations()` when Matura does not answer) shows its own. `revocations=` and
`role_permissions=` are those of the `Verifier`.

An app of **several processes** needs sticky sessions or `store=`, which also lets Keycloak end a session at once
(`auth.backchannel_logout_uri: <app>/auth/backchannel-logout`). `MemoryStore` serves tests and a single process; this one
is for Valkey or Redis:

```python
class ValkeyStore:                                      # SignIn.from_env(store=ValkeyStore(redis.asyncio.from_url(…)))
    def __init__(self, client):
        self.db = client                                # with decode_responses=True

    async def get(self, id):
        return await self.db.get(f"session:{id}")

    async def set(self, id, sid, contents, ttl):
        async with self.db.pipeline() as p:
            p.set(f"session:{id}", contents, ex=ttl)
            p.sadd(f"sid:{sid}", id).expire(f"sid:{sid}", 12 * 3600)
            await p.execute()

    async def delete(self, id):
        await self.db.delete(f"session:{id}")

    async def delete_by_sid(self, sid):
        for id in await self.db.smembers(f"sid:{sid}"):
            await self.delete(id)
        await self.db.delete(f"sid:{sid}")

    def lock(self, id):
        return self.db.lock(f"lock:{id}", timeout=30)   # ends by itself when a process dies
```

Prove it: `matura-conformance signin --app http://localhost:8000`
([guide](../../docs/guide/conformance.md#the-sign-in-kit)).

## The user's organisations

An app that draws its own switcher lists them from its backend with the user's access token (contract §2.4):

```python
orgs = await api.my_tenants(user_token)   # orgs[i]["slug"], ["name"], ["selectable"], ["reason"]
```

It answers for the token's app and user only; the app's secret is not sent. `SyncMaturaAPI` has it too.

## Calls to maturad: errors and retries

An error answer raises `matura.MaturaAPIError`, which is also an `httpx.HTTPStatusError`. It has `status`, `problem`
(the problem document's `type` without its `urn:matura:problem:` prefix: `"tenant-suspended"`, `"tenant-not-ready"`,
`"rate-limited"`, …; `matura.problem_name` also reads the earlier form, `https://matura.dev/problems/<name>`),
`detail` and `retry_after` (seconds, or `None`):

```python
try:
    await api.placement(tenant_id)
except MaturaAPIError as e:
    if e.problem == "tenant-suspended":
        ...
```

Calls that are safe to repeat are made up to 3 more times after 429, 502, 503, 504 and failed connections (not after a
timeout), waiting as `Retry-After` says or a short, growing time; a call gives up rather than wait over 30 seconds in
all, and cancelling the task ends the waiting. That covers every GET and PUT, the POSTs that only read or repeat
harmlessly (credentials, data keys, permission checks and relation writes, usage and quotas), and the other POSTs,
which carry an `Idempotency-Key` made for each call. `MaturaAPI(..., retries=0)` makes each request once, as does a
`with matura.no_retry():` block; the tenant routers do so, as they serve held credentials instead. Requests are sent
with `User-Agent: matura-sdk-python/<version>`.

## Plan entitlements, usage and quotas

```python
from matura import EntitlementCache, Usage

features = EntitlementCache(api)                                   # one per process
if await features.has(p.tenant_id, "export"):
    ...
quota = await api.consume_quota(p.tenant_id, Usage(id=run_id, meter="runs", quantity=1))   # before the work
if not quota.allowed:
    ...                                                            # quota.used, quota.limit
await api.record_usage(p.tenant_id, [Usage(id=run_id, meter="tokens", quantity=812)])      # after it
```

Use ids that name the work (a run or job id): usage with an id seen before counts nothing. `EntitlementCache` keeps a
tenant's entitlements for 30 s (`ttl`). Older ones are returned at once and refreshed in the background, so only a
tenant it does not hold waits for maturad; while maturad cannot be reached `get` returns the older entry
(`last_error` says why) and asks again after 5 s at the earliest. It holds at most 10,000 tenants (`max_tenants`).
Call `forget(tenant_id)` on `matura.tenant.updated`. Synchronous code: `SyncEntitlementCache(SyncMaturaAPI(...))`.

## The app's own actions in the audit log

```python
from matura import AuditEvent, AuditQueue

audit = AuditQueue(api)                                            # one per process, made when the app starts
audit.add(p.tenant_id, AuditEvent("note.exported", summary="Exported 3 notes", person=p.user_id))
await audit.close()                                                # when the app stops
```

The queue sends batches beside your requests and tries again while maturad is away; `dropped` counts what was refused or
had no room. For an agent's action give `agent=p.actor.sub` too, or
`agent=p.user_id` alone when `p.kind` is not `human`. `await api.record_audit(tenant, events)` writes at once
(synchronous code: `SyncMaturaAPI.record_audit`). Name people with `person`, never in the summary or data. More:
[agents guide §6](../../docs/guide/agents.md#6-human-oversight-and-your-apps-own-actions).

**A person approves what an agent wants to do**: `await api.request_approval(tenant, id=…, person=…, agent=…, permission=…, summary=…)`, then act only when
`await api.approved(tenant, id)` is true (synchronous code: `SyncMaturaAPI`). More in the same section of the guide.

## Encrypted fields (crypto-shredding)

```python
from matura import FieldCipher                                     # SyncFieldCipher for synchronous code

cipher = FieldCipher(api)                                          # one per process
sealed = await cipher.encrypt(p.tenant_id, email, f"users.email:{user_id}")     # a text value "mfe1:…"
email = (await cipher.decrypt(p.tenant_id, sealed, f"users.email:{user_id}")).decode()
```

Values are encrypted here (AES-256-GCM) under a data key sealed with the tenant's key, and every Matura SDK reads
them. The last argument binds a value to its place: decrypting needs the same. Once a tenant is deleted its values
cannot be opened again (`TenantKeyDestroyed`); `TenantKeyUnavailable` means the tenant's own key refused (try
later), and `FieldError` a value that was changed or belongs elsewhere. Plaintext data keys are kept in memory only: a
tenant's key for new values for an hour (`max_age`), keys that opened values for 5 minutes, at most 10,000
(`max_keys`). Call `cipher.forget(tenant_id)` on `matura.tenant.deleted`.

## The webhook receiver and the feed

`webhook_router` answers 204, 401 (bad signature), 400 (not a Matura event, or one that lacks a needed field:
`matura.InvalidEvent`) or 413, and 500 when the database or a hook fails, so Matura retries. An empty secret raises
`ValueError` when the router is made.

In `Sync`, an event of a tenant that cannot be applied (its hook fails) holds back that tenant only; the next run starts
with it. An invalid event is skipped. `catch_up` logs both; `catch_up_report` returns them (`applied`, `skipped`,
`blocked`). What concerns every tenant is raised.

## Two database roles in shared mode

Shared mode needs two roles: the owner of the tables (migrations, webhooks, `Sync`) and a runtime role that owns nothing and
has no `BYPASSRLS`. With one role for both, row-level security binds nobody and every query sees every tenant's rows.

```python
async with owner_engine.begin() as conn:
    await contract.create(conn, rls=True)
async with app_engine.connect() as conn:
    await check_runtime_role(conn)        # at start-up: RuntimeRoleError if the policies do not bind this role
```

## The inbox of applied events

`contract.apply` records each event id in `matura_inbox`. `Sync.catch_up` and `TenantSync.catch_up` delete ids older
than 7 days, at most once an hour per object, in transactions of their own (at most 100,000 ids a time). An app that
runs neither calls `await contract.prune_inbox(conn)` itself (10,000 ids a call; it returns how many).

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

tenants = TenantRouter(MaturaAPI(MATURA_URL, "agentcanvas", CLIENT_ID, MATURA_APP_SECRET))   # one per process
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

- The session commits when the block ends (in FastAPI: after the handler, before the response is sent, so a failed
  commit is a 500), rolls back when it raises, and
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
- Credentials are kept in memory and used for `max_age` (60 s) at most without maturad confirming them; a tenant in
  steady use never waits for that, since they are renewed beside the requests from 45 s on. A refusal (suspended, not
  ready) is remembered for 5 s. Pass every event your webhook or feed receives to `tenants.handle_event(event)` and a
  change takes effect at once in that process. While maturad cannot be reached, a tenant already served is served until
  its credentials' `expires_at`, at most an hour.
- Matura replaces database passwords in place (`expires_at`). A refused login is not passed on: the password is asked
  for again and the connection retried before your code runs, so a rotation fails no request.
- Pools: one for all shared tenants (`shared_pool_size` 10, `shared_max_overflow` 0), one small one per schema or
  database tenant (`pool_size` 2 + `max_overflow` 3), at most `max_engines` kept (200; one in use is never closed),
  unused ones closed after `idle_seconds` (60 s, and 10 minutes for the shared one). Set `replicas` to the number of
  processes of your app: when a tenant's plan has a `connection_limit`, each pool then keeps to its part of it. A session
  that gets no connection within `acquire_timeout` (5 s), or whose database takes no more, raises `TenantNotReady` (503).
  [Sizing](../../docs/guide/sizing.md#connections-of-your-apps).
- After the first session of a shared tenant the router checks the role as `check_runtime_role` does and logs an error
  when row-level security does not bind it. `allow_owner_role=True` leaves that out.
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
Credentials are renewed and refusals remembered as in the tenant routers.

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
deleted tenants are not run. `for_each_tenant` publishes a task for every tenant that has the app and leaves that check to
the worker, so its count includes suspended tenants. `dedicated_queues=True` and `with jobs.eager(principal):` for tests are
there too. The headers are not signed: whoever holds the app's broker login can publish for any of its tenants
(technical specification §7.9.8).

## Migrations

Run your Alembic migrations in every tenant's storage and report new placements ready, with the `migrate` extra:

```sh
MATURA_API=https://id.example.com MATURA_APP=agentcanvas MATURA_APP_SECRET=… \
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

sync = TenantSync(MaturaAPI(MATURA_URL, "agentcanvas", CLIENT_ID, MATURA_APP_SECRET), contract,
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
- A run that ends early, in a long first copy too, is continued by the next. `timeout` (30 s) bounds each step (a page of
  a tenant's copy, a storage's part of a feed page), not a whole copy. A catch-up stays connected to up to `connections`
  (32) storages while it runs. Webhooks go by placements asked for at most a minute ago; the tenant's own events end that.
- With `asyncio.run` for each run, give the object a new `MaturaAPI` each time (`sync.api = …`): an `httpx` client
  belongs to one event loop.
- `report.retiring` lists tenants being deleted: delete their data and call `placement_deleted`.
- App-managed storage: `TenantSync(..., app_managed=lambda placement: url)` with an async driver's URL.

Tests: `matura.testing.FakeIssuer` mints tokens for any tenant, roles and permissions; pass `issuer.jwks` to
`Verifier(..., jwks=...)`.

Run the SDK's own tests: `uv run pytest` (set `MATURA_TEST_DATABASE_URL`, a PostgreSQL superuser, to also test on
PostgreSQL, tenant routing and migrations included).

## Limits to know about

- When no signing keys can be loaded, verification fails with `KeysUnavailable`: answer 503, not 401.
- The webhook receiver refuses bodies over 1 MiB (`max_bytes`).
- Snapshots are read a page at a time (`snapshot_pages`, `index`, `tenants`, 1,000 rows a page); after the whole snapshot the bootstrap
  repairs what it cannot carry as rows: deleted roles and their grants, tenants that turned the app off or were deleted
  or purged, with the app's hooks (`Contract.apply_left`, `Contract.reconcile`; contract §7). Hooks must be idempotent.
