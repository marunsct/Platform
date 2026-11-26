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

Tests: `matura.testing.FakeIssuer` mints tokens for any tenant, roles and permissions; pass `issuer.jwks` to
`Verifier(..., jwks=...)`.

Run the SDK's own tests: `uv run pytest` (set `MATURA_TEST_DATABASE_URL` to also test on PostgreSQL).
