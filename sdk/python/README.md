# Matura SDK for Python

Verify Matura access tokens, check permissions, and keep the `matura_*` contract tables in sync
([app integration contract](../../docs/spec/03-app-integration-contract.md),
[designing an app for Matura](../../docs/guide/designing-apps-for-matura.md)).

Python 3.11 or later. The extras add the FastAPI helpers and the contract tables (SQLAlchemy):

```sh
pip install "matura[fastapi,sqlalchemy]"
# until the package is published, from the repository:
pip install "matura[fastapi,sqlalchemy] @ git+https://github.com/marunsct/Platform#subdirectory=sdk/python"
```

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

## Database sessions per tenant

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
  `matura.workspace_id`, `matura.user_id`, `application_name` (`<app>:<tenant>`) and, in schema mode, `search_path`.
- Shared mode relies on your row-level security policies; write them with
  `nullif(current_setting('matura.tenant_id', true), '')::uuid`, so a statement outside a tenant session sees nothing.
  Connections of the shared pool are reset (settings, temporary tables, cursors, listens, advisory locks) before the
  next tenant gets them.
- `TenantNotReady` (503 with `Retry-After`, problem type `tenant-not-ready`) until the placement is `ready`;
  `TenantSuspended` (403, `tenant-suspended`) while the tenant is suspended.
- Credentials are kept in memory and asked for again after `max_age` (60 s). Pass every event your webhook or feed
  receives to `tenants.handle_event(event)` and a change takes effect at once in that process. While maturad cannot be
  reached, a tenant already served is served until its credentials' `expires_at` (one hour).
- Pools: one for all shared tenants (`shared_pool_size`), one small one per schema or database tenant (`pool_size`,
  `max_overflow`), at most `max_engines` kept (200; one in use is never closed), unused ones closed after
  `idle_seconds` (10 minutes).
- The app-managed manager is not routed (`RoutingError`): connect to storage you created with your own code.

Tests: `matura.testing.FakeIssuer` mints tokens for any tenant, roles and permissions; pass `issuer.jwks` to
`Verifier(..., jwks=...)`.

Run the SDK's own tests: `uv run pytest` (set `MATURA_TEST_DATABASE_URL` to also test on PostgreSQL).
