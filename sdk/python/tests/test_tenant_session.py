# SPDX-License-Identifier: Apache-2.0
"""The cross-tenant suite (spec DP-7, plan 24 A4): the same code against shared, schema and database tenants on a real
PostgreSQL, sync and async. No cached connection or credential may serve another tenant."""

import asyncio
import contextlib
import random
import socket
import threading
import time
import uuid
from concurrent.futures import ThreadPoolExecutor

import httpx
import pytest
from fake_matura import FakeMatura, admin_url, seed
from sqlalchemy import create_engine, text
from sqlalchemy.exc import DBAPIError, InvalidRequestError

from matura import (
    MaturaAPI,
    NoTenant,
    Principal,
    RoutingError,
    SyncMaturaAPI,
    TenantNotReady,
    TenantSuspended,
)
from matura.db import Credentials, SyncTenantRouter, TenantRouter

pytestmark = pytest.mark.skipif(not admin_url(), reason="MATURA_TEST_DATABASE_URL is not set")

MODES = ("shared", "schema", "database")
READ = text("SELECT body FROM note ORDER BY id")  # no tenant in it: the session alone decides what is seen
WHO = text("SELECT current_setting('matura.tenant_id', true), current_database(), current_user, current_schema(), "
           "current_setting('application_name'), pg_backend_pid()")


@pytest.fixture(scope="module")
def world():
    fake = FakeMatura()
    try:
        tenants = {m: [fake.tenant(m), fake.tenant(m)] for m in MODES}
        seed(fake)
        yield fake, tenants
    finally:
        fake.drop()


@pytest.fixture
def fake(world):
    f, _ = world
    for t in f.tenants.values():
        t.update(state="ready", suspended=False, manager="platform", limit=0)
    f.calls.clear()
    f.down, f.before_credentials, f.hang, f.arrived = False, None, None, 0
    return f


@pytest.fixture
def tenants(world):
    return world[1]


def everyone(tenants):
    return [t for m in MODES for t in tenants[m]]


class Clock:
    def __init__(self):
        self.now = 1000.0

    def __call__(self):
        return self.now


def principal(tid):
    return Principal.from_claims({"sub": str(uuid.uuid4()), "tid": tid, "wid": str(uuid.uuid4())})


class Harness:
    """One test body for both routers: the async one is awaited, the sync one runs in a thread."""

    def __init__(self, fake, kind, **options):
        self.fake, self.kind = fake, kind
        if kind == "async":
            api = MaturaAPI("http://matura", fake.app, fake.app, "s",
                            client=httpx.AsyncClient(transport=httpx.MockTransport(fake.answer_async)))
            self.router = TenantRouter(api, **options)
        else:
            api = SyncMaturaAPI("http://matura", fake.app, fake.app, "s",
                                client=httpx.Client(transport=httpx.MockTransport(fake.answer)))
            self.router = SyncTenantRouter(api, **options)

    async def run(self, who, fn):
        """``fn(db)`` in a tenant session; ``db(sql, **params)`` returns the rows."""
        if self.kind == "async":
            async with self.router.tenant_session(who) as session:
                async def db(sql, **params):
                    r = await session.execute(text(sql) if isinstance(sql, str) else sql, params)
                    return [tuple(x) for x in r] if r.returns_rows else []
                db.commit = session.commit
                return await fn(db)

        def blocking():
            with self.router.tenant_session(who) as session:
                async def db(sql, **params):
                    r = session.execute(text(sql) if isinstance(sql, str) else sql, params)
                    return [tuple(x) for x in r] if r.returns_rows else []

                async def commit():
                    session.commit()
                db.commit = commit
                coroutine = fn(db)
                try:
                    coroutine.send(None)
                except StopIteration as done:
                    return done.value
                raise AssertionError("a sync session's work must not suspend")
        return await asyncio.to_thread(blocking)

    async def rows(self, who):
        async def fn(db):
            return [r[0] for r in await db(READ)]
        return await self.run(who, fn)

    async def rows_inside(self, who):
        """``rows`` from within another session's work."""
        if self.kind == "async":
            return await self.rows(who)
        with self.router.tenant_session(who) as session:
            return list(session.execute(READ).scalars())

    async def whoami(self, who):
        async def fn(db):
            return (await db(WHO))[0]
        return await self.run(who, fn)

    async def close(self):
        if self.kind == "async":
            await self.router.aclose()
        else:
            self.router.close()


@pytest.fixture(params=["async", "sync"])
async def harness(request, fake):
    made = []

    def make(**options):
        made.append(Harness(fake, request.param, **options))
        return made[-1]

    yield make
    for h in made:
        await h.close()


async def test_each_tenant_sees_only_its_own_data(harness, fake, tenants):
    h = harness(shared_pool_size=1, shared_max_overflow=0, pool_size=1, max_overflow=0)
    for _ in range(3):
        for tid in everyone(tenants):
            assert await h.rows(principal(tid)) == ["of " + tid]
            setting, database, user, schema, application, _ = await h.whoami(tid)  # a job passes the id alone
            t = fake.tenants[tid]
            assert (setting, database, user) == (tid, t["database"], t["user"])
            assert schema == t.get("schema", "public")
            assert application == f"{fake.app}:{tid}"[:63]
    # the credentials were asked for once a tenant, and the shared tenants use one pool
    assert [fake.asked("credentials", t) for t in everyone(tenants)] == [1] * 6
    assert len(h.router.pools) == 5


async def test_another_tenants_data_cannot_be_reached(harness, fake, tenants):
    h = harness()
    for mode in MODES:
        a, b = tenants[mode]

        async def read_b(db, b=b):
            return await db("SELECT body FROM note WHERE tenant_id = :b", b=b)
        assert await h.run(a, read_b) == []

        async def write_b(db, a=a, b=b):
            await db("INSERT INTO note (tenant_id, body) VALUES (:b, :body)", b=b, body="from " + a)
        with pytest.raises(DBAPIError, match="row-level security"):
            await h.run(a, write_b)
        assert await h.rows(b) == ["of " + b]
    a, b = tenants["schema"]

    async def other_schema(db):
        await db(f"SELECT * FROM {fake.tenants[b]['schema']}.note")
    with pytest.raises(DBAPIError, match="permission denied"):
        await h.run(a, other_schema)


async def test_settings_survive_a_commit_inside_the_session(harness, tenants):
    h = harness(shared_pool_size=1, shared_max_overflow=0)
    for tid in (tenants["shared"][0], tenants["schema"][0]):
        async def fn(db, tid=tid):
            assert [r[0] for r in await db(READ)] == ["of " + tid]
            await db.commit()
            assert [r[0] for r in await db(READ)] == ["of " + tid]
        await h.run(tid, fn)


async def test_nothing_a_tenant_leaves_on_a_connection_reaches_the_next(harness, fake, tenants):
    h = harness(shared_pool_size=1, shared_max_overflow=0)
    a, b = tenants["shared"]
    # the provisioner gives the shared runtime role no temporary tables; an app that grants them must be safe too
    t = fake.tenants[a]
    fake._run(None, f"GRANT TEMPORARY ON DATABASE {t['database']} TO {t['user']}")

    async def leave(db):
        pid = (await db("SELECT pg_backend_pid()"))[0][0]
        await db("CREATE TEMPORARY TABLE scratch AS SELECT body FROM note")
        await db("CREATE TEMPORARY SEQUENCE scratch_seq")
        await db("DECLARE held CURSOR WITH HOLD FOR SELECT body FROM note")
        await db("SELECT set_config('matura.tenant_id', :a, false)", a=a)
        await db("SELECT set_config('app.cache', 'secret of a', false)")
        await db("SET statement_timeout = '1234ms'")
        await db("LISTEN tenant_a")
        await db("SELECT pg_advisory_lock(4711)")
        return pid

    async def look(db):
        return (await db("SELECT pg_backend_pid(), to_regclass('pg_temp.scratch')::text, "
                         "(SELECT count(*) FROM pg_cursors WHERE name = 'held'), "
                         "coalesce(current_setting('app.cache', true), ''), current_setting('statement_timeout'), "
                         "(SELECT count(*) FROM pg_listening_channels()), "
                         "(SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid())"))[0]

    pid = await h.run(a, leave)
    assert await h.run(b, look) == (pid, None, 0, "", "0", 0, 0)  # the same connection, clean
    assert await h.rows(b) == ["of " + b]

    async def outside(db):  # after the transaction that scoped it, no tenant is left set: no rows
        await db.commit()
        return await db("SELECT pg_backend_pid()")
    await h.run(a, outside)


async def test_errors_leave_nothing_behind(harness, tenants):
    h = harness(shared_pool_size=1, shared_max_overflow=0, pool_size=1, max_overflow=0)
    for mode in MODES:
        a, b = tenants[mode]

        async def fail_in_sql(db):
            await db("SELECT 1 / 0")

        async def fail_after_writing(db, a=a):
            await db("INSERT INTO note (tenant_id, body) VALUES (:a, 'never')", a=a)
            raise LookupError("handler failed")

        with pytest.raises(DBAPIError):
            await h.run(a, fail_in_sql)
        with pytest.raises(LookupError):
            await h.run(a, fail_after_writing)

        async def killed(db):  # the connection dies under the session
            await db("SELECT pg_terminate_backend(pg_backend_pid())")
        with pytest.raises(DBAPIError):
            await h.run(a, killed)
        assert await h.rows(b) == ["of " + b]
        assert await h.rows(a) == ["of " + a]


async def test_concurrent_use_never_crosses_tenants(harness, fake, tenants):
    # more tenants than pools allowed, one connection each: eviction and waiting happen all the time
    h = harness(max_engines=2, shared_pool_size=2, shared_max_overflow=0, pool_size=1, max_overflow=0, max_age=0.05)
    order = everyone(tenants) * 20
    random.Random(24).shuffle(order)
    limit = asyncio.Semaphore(12)

    async def one(i, tid):
        async def fn(db):
            first = (await db(WHO))[0]
            await db("SELECT pg_sleep(0.002)")
            rows = [r[0] for r in await db(READ)]
            assert first[:3] == (tid, fake.tenants[tid]["database"], fake.tenants[tid]["user"])
            assert rows == ["of " + tid]
            if i % 7 == 0:
                raise LookupError
        async with limit:
            with contextlib.suppress(LookupError):
                await h.run(tid, fn)

    await asyncio.gather(*(one(i, t) for i, t in enumerate(order)))
    assert len(h.router.pools) <= 2


async def test_an_evicted_pool_in_use_stays_open(harness, tenants):
    h = harness(max_engines=1)
    a, b = tenants["database"]

    async def outer(db):
        assert await h.rows_inside(b) == ["of " + b]
        await db.commit()
        return [r[0] for r in await db(READ)]  # a new connection from the pool that was over the limit

    assert await h.run(a, outer) == ["of " + a]
    assert len(h.router.pools) == 1


async def test_suspension_stops_the_tenant_and_no_other(harness, fake, tenants):
    h = harness()
    for mode in MODES:
        a, b = tenants[mode]
        assert await h.rows(a) == ["of " + a] and await h.rows(b) == ["of " + b]
        fake.tenants[a]["suspended"] = True
        h.router.handle_event({"type": "matura.tenant.suspended",
                               "data": {"object": "tenant", "tenant": {"id": a, "status": "suspended"}}})
        for _ in range(2):
            with pytest.raises(TenantSuspended):
                await h.rows(a)
        assert await h.rows(b) == ["of " + b]
        fake.tenants[a]["suspended"] = False
        h.router.handle_event({"type": "matura.tenant.reactivated",
                               "data": {"object": "tenant", "tenant": {"id": a, "status": "active"}}})
        assert await h.rows(a) == ["of " + a]


async def test_cached_credentials_are_asked_for_again(harness, fake, tenants):
    h = harness(max_age=30)
    h.router.cache.clock = clock = Clock()
    a = tenants["schema"][0]
    await h.rows(a)
    fake.tenants[a]["suspended"] = True  # no event arrives
    clock.now += 29
    assert await h.rows(a) == ["of " + a]
    clock.now += 2
    with pytest.raises(TenantSuspended):
        await h.rows(a)


async def test_not_ready_gets_no_session_and_no_credentials(harness, fake, tenants):
    h = harness()
    a = tenants["database"][0]
    for state in ("requested", "provisioned", "migrating", "failed", "retiring", "deleted"):
        fake.tenants[a]["state"] = state
        h.router.invalidate(a)  # as the event of the change does
        with pytest.raises(TenantNotReady) as e:
            await h.rows(a)
        assert (e.value.state, e.value.status, e.value.retry_after) == (state, 503, 5)
    assert fake.asked("credentials", a) == 0
    with pytest.raises(TenantNotReady):  # no placement at all
        await h.rows(str(uuid.uuid4()))
    fake.tenants[a]["state"] = "ready"
    h.router.invalidate(a)
    assert await h.rows(a) == ["of " + a]
    with pytest.raises(NoTenant):
        await h.rows(principal(None))
    with pytest.raises(NoTenant):
        await h.rows("not-a-uuid:ready")
    fake.tenants[a]["manager"] = "app"
    h.router.invalidate(a)
    with pytest.raises(RoutingError):
        await h.rows(a)


async def test_while_maturad_is_away_only_what_is_held_is_used(harness, fake, tenants):
    h = harness(max_age=10)
    h.router.cache.clock = clock = Clock()
    a, b = tenants["database"]
    await h.rows(a)
    fake.down = True
    clock.now += 11
    assert await h.rows(a) == ["of " + a]  # stale, still before expires_at
    with pytest.raises(httpx.ConnectError):  # nothing of a's is used for b
        await h.rows(b)
    clock.now += 3600
    with pytest.raises(httpx.ConnectError):
        await h.rows(a)


async def test_a_refusal_is_not_covered_by_held_credentials(harness, fake, tenants):
    h = harness(max_age=10)
    h.router.cache.clock = clock = Clock()
    a = tenants["schema"][0]
    await h.rows(a)
    fake.tenants[a]["state"] = "retiring"
    clock.now += 11
    with pytest.raises(TenantNotReady):
        await h.rows(a)
    fake.down = True
    clock.now += 6  # the refusal itself is remembered for 5 seconds
    with pytest.raises(httpx.ConnectError):  # and nothing is left to fall back on
        await h.rows(a)


async def test_an_answer_that_predates_an_invalidation_is_not_kept(harness, fake, tenants):
    h = harness()
    a = tenants["shared"][0]
    suspend = [True]

    def race(tid):  # the tenant is suspended while its credentials are on the way
        if suspend and suspend.pop():
            h.router.invalidate(tid)
            fake.before_credentials = lambda t: fake.tenants[t].update(suspended=True)

    fake.before_credentials = race
    with pytest.raises(TenantSuspended):
        await h.rows(a)


async def test_another_tenants_answer_is_refused(harness, fake, tenants):
    h = harness()
    a, b = tenants["database"]
    real = fake.placement
    fake.placement = lambda tid: real(b)
    try:
        with pytest.raises(RoutingError, match="another tenant"):
            await h.rows(a)
    finally:
        fake.placement = real
    h.router.invalidate(a)
    assert await h.rows(a) == ["of " + a]


async def test_a_new_password_gets_a_new_pool(harness, fake, tenants):
    h = harness()
    a = tenants["database"][1]
    await h.rows(a)
    fake.rotate(a)
    h.router.invalidate(a)
    assert await h.rows(a) == ["of " + a]
    assert len(h.router.pools) == 1


@pytest.mark.parametrize("mode", MODES)
async def test_a_replaced_password_is_fetched_again(harness, fake, tenants, mode):
    """Matura changes a password in place and says nothing (spec §7.4): the next connection is refused, the password
    asked for again and the connection retried, so that no request fails."""
    h = harness(max_age=3600)
    a, b = tenants[mode]
    await h.rows(a)
    asked = fake.asked("credentials", a)
    for _ in range(2):  # again: a pool made after the first change learns of the next one too
        fake.rotate(a)
        fake._run(None, "SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity "
                        f"WHERE usename = '{fake.tenants[a]['user']}'".replace("%", "%%"))
        assert await h.rows(a) == ["of " + a]
    assert fake.asked("credentials", a) > asked
    assert await h.rows(b) == ["of " + b]  # shared mode: the other tenant held the old password too


async def test_a_session_cannot_be_used_after_its_block(fake, tenants):
    h = Harness(fake, "async")
    async with h.router.tenant_session(tenants["shared"][0]) as session:
        pass
    with pytest.raises(InvalidRequestError):
        await session.execute(READ)
    await h.close()
    s = Harness(fake, "sync")
    with s.router.tenant_session(tenants["shared"][0]) as blocking:
        pass
    with pytest.raises(InvalidRequestError):
        blocking.execute(READ)
    await s.close()
    with pytest.raises(RuntimeError, match="closed"):
        await h.rows(tenants["shared"][0])


@pytest.mark.parametrize("mode", MODES)
async def test_cancellation(fake, tenants, mode):
    """Cancelled during a query, while waiting for credentials and again and again at random moments: the next
    session, of this tenant or another, is right, and nothing half done is committed."""
    h = Harness(fake, "async", shared_pool_size=1, shared_max_overflow=0, pool_size=1, max_overflow=0)
    a, b = tenants[mode]
    started = asyncio.Event()
    seen = {}

    async def slow(db):
        await db("INSERT INTO note (tenant_id, body) VALUES (:a, 'never')", a=a)
        seen["pid"] = (await db("SELECT pg_backend_pid()"))[0][0]
        started.set()
        await db("SELECT pg_sleep(30)")

    task = asyncio.create_task(h.run(a, slow))
    await asyncio.wait_for(started.wait(), 10)
    await asyncio.sleep(0.05)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await asyncio.wait_for(task, 10)
    assert await asyncio.wait_for(h.rows(b), 10) == ["of " + b]
    assert await h.rows(a) == ["of " + a]
    assert (await h.whoami(a))[5] != seen["pid"], "the cancelled connection was used again"

    rng = random.Random(7)
    for i in range(80):
        h.router.invalidate(a) if i % 5 == 0 else None
        tid = (a, b)[i % 2]
        task = asyncio.create_task(h.rows(tid))
        await asyncio.sleep(rng.random() * 0.02)
        task.cancel()
        try:
            assert await asyncio.wait_for(task, 10) == ["of " + tid]
        except asyncio.CancelledError:
            pass
        other = (b, a)[i % 2]
        assert await asyncio.wait_for(h.rows(other), 10) == ["of " + other]
    # every lease came back
    assert [p.leases for p in h.router.pools._pools.values()] == [0] * len(h.router.pools)
    await h.close()


async def test_a_cancelled_fetch_does_not_fail_the_others(fake, tenants):
    a = tenants["database"][0]
    gate = asyncio.Event()

    async def handle(request):
        if request.url.path.endswith("/credentials"):
            await gate.wait()
        return fake.handle(request)

    api = MaturaAPI("http://matura", fake.app, fake.app, "s",
                    client=httpx.AsyncClient(transport=httpx.MockTransport(handle)))
    router = TenantRouter(api)

    async def read():
        async with router.tenant_session(a) as db:
            return (await db.execute(READ)).scalar_one()

    first, second = asyncio.create_task(read()), asyncio.create_task(read())
    await asyncio.sleep(0.05)
    first.cancel()
    gate.set()
    assert await asyncio.wait_for(second, 10) == "of " + a
    assert first.cancelled()
    assert fake.asked("credentials", a) == 1
    await router.aclose()


def test_threads_never_cross_tenants(fake, tenants):
    h = Harness(fake, "sync", max_engines=2, shared_pool_size=2, shared_max_overflow=0, pool_size=1, max_overflow=0,
                max_age=0.05)
    order = everyone(tenants) * 20
    random.Random(5).shuffle(order)
    active, lock = [], threading.Lock()

    def one(tid):
        with h.router.tenant_session(tid) as db:
            with lock:
                active.append(tid)
            assert db.execute(WHO).one()[:3] == (tid, fake.tenants[tid]["database"], fake.tenants[tid]["user"])
            assert db.execute(READ).scalars().all() == ["of " + tid]

    with ThreadPoolExecutor(12) as pool:
        list(pool.map(one, order))
    assert len(active) == len(order)
    h.router.close()


async def test_one_fastapi_handler_serves_all_three_modes(fake, tenants):
    """DP-7: one handler, no tenant in its code, in every mode; refusals as problem+json."""
    from fastapi import Depends, FastAPI
    from sqlalchemy.ext.asyncio import AsyncSession

    from matura import Verifier
    from matura.fastapi import MaturaFastAPI
    from matura.testing import FakeIssuer

    issuer = FakeIssuer(audience=fake.app)
    for kind in ("async", "sync"):
        h = Harness(fake, kind, shared_pool_size=1, shared_max_overflow=0)
        matura = MaturaFastAPI(Verifier(issuer.issuer, fake.app, jwks=issuer.jwks), tenants=h.router)
        app = FastAPI()
        matura.install(app)

        if kind == "async":
            @app.post("/notes")
            async def add(body: str, p: Principal = Depends(matura.principal),
                          db: AsyncSession = Depends(matura.tenant_session)):
                await db.execute(text("INSERT INTO note (tenant_id, body) VALUES (:t, :b)"),
                                 {"t": p.tenant_id, "b": body})
                return (await db.execute(READ)).scalars().all()
        else:
            @app.post("/notes")
            def add_sync(body: str, p: Principal = Depends(matura.principal),
                         db=Depends(matura.tenant_session)):
                db.execute(text("INSERT INTO note (tenant_id, body) VALUES (:t, :b)"),
                           {"t": p.tenant_id, "b": body})
                return db.execute(READ).scalars().all()

        async with httpx.AsyncClient(transport=httpx.ASGITransport(app), base_url="http://app") as client:
            async def call(tid, body):
                return await client.post("/notes", params={"body": body},
                                         headers={"authorization": "Bearer " + issuer.token(tenant_id=tid)})

            for tid in everyone(tenants):
                r = await call(tid, f"{kind} {tid}")
                assert r.status_code == 200, r.text
                assert r.json()[0] == "of " + tid and r.json()[-1] == f"{kind} {tid}"
                assert all(tid in body for body in r.json()), r.json()
                assert (await h.rows(tid))[-1] == f"{kind} {tid}"  # committed

            a = tenants["schema"][0]
            h.router.invalidate(a)
            fake.tenants[a]["state"] = "provisioned"
            r = await call(a, "x")
            assert (r.status_code, r.headers["retry-after"]) == (503, "5")
            assert r.headers["content-type"] == "application/problem+json"
            assert r.json()["type"] == "urn:matura:problem:tenant-not-ready"
            fake.tenants[a].update(state="ready", suspended=True)
            h.router.invalidate(a)
            r = await call(a, "x")
            assert r.status_code == 403 and r.json()["type"] == "urn:matura:problem:tenant-suspended"
            r = await client.post("/notes", params={"body": "x"},
                                  headers={"authorization": "Bearer " + issuer.token()})
            assert r.status_code == 403
            fake.tenants[a]["suspended"] = False
        await h.close()
        _cleanup(fake, tenants, kind)


@pytest.mark.parametrize("kind", ["async", "sync"])
async def test_a_failed_commit_is_not_answered_with_success(fake, tenants, kind):
    from fastapi import Depends, FastAPI

    from matura import Verifier
    from matura.fastapi import MaturaFastAPI
    from matura.testing import FakeIssuer

    a = tenants["database"][0]
    h = Harness(fake, kind)
    issuer = FakeIssuer(audience=fake.app)
    matura = MaturaFastAPI(Verifier(issuer.issuer, fake.app, jwks=issuer.jwks), tenants=h.router)
    app = FastAPI()
    # a constraint checked only at commit
    statements = ["CREATE TEMPORARY TABLE one (id int UNIQUE DEFERRABLE INITIALLY DEFERRED) ON COMMIT DROP",
                  "INSERT INTO one VALUES (1), (1)"]
    if kind == "async":
        @app.post("/x")
        async def add(db=Depends(matura.tenant_session)):
            for s in statements:
                await db.execute(text(s))
    else:
        @app.post("/x")
        def add_sync(db=Depends(matura.tenant_session)):
            for s in statements:
                db.execute(text(s))
    transport = httpx.ASGITransport(app, raise_app_exceptions=False)
    async with httpx.AsyncClient(transport=transport, base_url="http://app") as client:
        r = await client.post("/x", headers={"authorization": "Bearer " + issuer.token(tenant_id=a)})
    assert r.status_code == 500, r.text
    assert await h.rows(a) == ["of " + a]
    await h.close()


def _cleanup(fake, tenants, kind):
    from sqlalchemy.pool import NullPool

    for tid in everyone(tenants):
        c = fake.credentials(tid)
        engine = create_engine(fake.admin.set(database=c["database"], username=c["user"], password=c["password"]),
                               poolclass=NullPool)
        with engine.begin() as conn:
            conn.execute(text("SELECT set_config('matura.tenant_id', :t, true)"), {"t": tid})
            conn.execute(text("DELETE FROM note WHERE body = :b"), {"b": f"{kind} {tid}"})
        engine.dispose()


@pytest.mark.parametrize("kind", ["async", "sync"])
async def test_extensions_resolve_in_every_mode(fake, tenants, kind):
    """The provisioner puts an app's extensions in ``public``; a schema tenant's search_path must reach it, and
    reaching it must give the tenant nothing else."""
    for tid in everyone(tenants):
        fake.extension(tid)
    h = Harness(fake, kind)

    async def use(db):
        score = (await db("SELECT similarity('abc', 'abc'), 'abc' % 'abc', current_schema()"))[0]
        may_create = (await db("SELECT has_schema_privilege('public', 'CREATE')"))[0][0]
        return score, may_create

    try:
        for mode in MODES:
            tid = tenants[mode][0]
            (score, matches, schema), may_create = await h.run(tid, use)
            assert score == 1.0 and matches, mode
            assert schema == (fake.tenants[tid]["schema"] if mode == "schema" else "public"), mode
            if mode == "schema":
                assert not may_create, "a schema tenant must not be able to put anything where others look"
                other = fake.tenants[tenants[mode][1]]["schema"]

                async def peek(db, other=other):
                    return await db(f"SELECT body FROM {other}.note")

                with pytest.raises(DBAPIError, match="permission denied"):
                    await h.run(tid, peek)
    finally:
        await h.close()


async def _many(h, tid, wanted, count=100):
    """``count`` sessions at once, each refused with ``wanted``."""
    async def one():
        with pytest.raises(wanted):
            await h.rows(tid)
    await asyncio.gather(*(one() for _ in range(count)))


async def test_a_refusal_is_remembered_for_a_moment(harness, fake, tenants):
    """A tenant that is refused costs one question to maturad, however many requests come."""
    h = harness()
    h.router.cache.clock = clock = Clock()
    suspended, unready = tenants["shared"][0], tenants["database"][0]
    fake.tenants[suspended]["suspended"] = True
    fake.tenants[unready]["state"] = "provisioned"
    await _many(h, suspended, TenantSuspended)
    await _many(h, unready, TenantNotReady)
    assert (fake.asked("credentials", suspended), fake.asked("placement", unready)) == (1, 1)
    clock.now += 6
    await _many(h, suspended, TenantSuspended)
    assert fake.asked("credentials", suspended) == 2
    fake.tenants[suspended]["suspended"] = False
    h.router.handle_event({"data": {"object": "tenant", "tenant": {"id": suspended}}})
    assert await h.rows(suspended) == ["of " + suspended]


async def test_credentials_are_renewed_beside_the_caller(harness, fake, tenants):
    """A session does not wait for a maturad that does not answer while the credentials held may be used."""
    h = harness()
    h.router.cache.clock = clock = Clock()
    a = tenants["shared"][0]
    await h.rows(a)
    fake.hang = threading.Event()

    async def within(seconds):
        started = time.monotonic()
        assert await asyncio.wait_for(h.rows(a), 10) == ["of " + a]
        took = time.monotonic() - started
        assert took < seconds, f"a session took {took:.2f}s"

    try:
        clock.now += 50  # younger than max_age, and due for a refresh
        for _ in range(20):
            await within(0.1)
        assert fake.arrived == 2, "the first and one refresh"
        clock.now += 20  # older than max_age: the first waits a moment, the others not at all
        await within(1.5)
        await within(0.1)
        fake.tenants[a]["suspended"] = True  # what the refresh brings then holds
    finally:
        fake.hang.set()
    deadline = time.monotonic() + 5
    while True:
        try:
            await h.rows(a)
        except TenantSuspended:
            break
        assert time.monotonic() < deadline, "still served after the refresh said it is suspended"
        await asyncio.sleep(0.01)


async def _refused(h, tid):
    with pytest.raises(TenantNotReady) as e:
        await h.rows(tid)
    assert (e.value.status, e.value.retry_after, e.value.tenant) == (503, 5, tid)
    return e.value.__cause__


async def test_a_pool_stays_within_the_roles_connection_limit(harness, fake, tenants):
    """A tenant's pool keeps to its role's connection limit, and a database that takes no more connections is "not
    ready", not a fault."""
    a = tenants["database"][0]
    user = fake.tenants[a]["user"]

    def limit(n):
        # a server ends the connections of closed pools in its own time
        fake._run(None, "SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity "
                        f"WHERE usename = '{user}'".replace("%", "%%"))
        fake._run(None, f"ALTER ROLE {user} CONNECTION LIMIT {n}")
        fake.tenants[a]["limit"] = max(n, 0)

    async def busy(h):
        async def fn(db):
            await db("SELECT pg_sleep(0.05)")
        await asyncio.gather(*(h.run(a, fn) for _ in range(6)))

    try:
        limit(2)
        h = harness()
        await busy(h)
        # another process that does not know of this one takes the third connection
        cause = await _refused(harness(), a)
        assert getattr(cause, "sqlstate", None) == "53300" or "too many connections" in str(cause)
        await h.close()
        limit(4)  # two processes share it: each has 2
        one, two = harness(replicas=2), harness(replicas=2)
        await asyncio.gather(busy(one), busy(two))
        await one.close()
        await two.close()
    finally:
        limit(-1)


async def test_no_connection_in_time_is_not_ready(harness, fake, tenants):
    for mode in ("shared", "database"):
        a = tenants[mode][0]
        h = harness(acquire_timeout=0.1, pool_size=1, max_overflow=0, shared_pool_size=1, shared_max_overflow=0)

        async def outer(db, h=h, a=a):
            await db("SELECT 1")
            started = time.monotonic()
            with pytest.raises(TenantNotReady) as e:
                await h.rows_inside(a)
            assert time.monotonic() - started < 2 and e.value.retry_after == 5 and e.value.tenant == a
            assert e.value.__cause__ is not None

        await h.run(a, outer)
        assert await h.rows(a) == ["of " + a]


async def test_a_server_that_does_not_answer_is_not_ready(harness, fake, tenants, monkeypatch):
    a = tenants["schema"][0]
    with socket.socket() as silent:  # accepts connections and never answers
        silent.bind(("127.0.0.1", 0))
        silent.listen(8)
        real = fake.credentials
        monkeypatch.setattr(fake, "credentials", lambda *args: {**real(*args), "host": "127.0.0.1",
                                                                "port": silent.getsockname()[1]})
        started = time.monotonic()
        h = harness(acquire_timeout=2)
        await _refused(h, a)
        assert time.monotonic() - started < 6


async def test_idle_pools_close_sooner_when_they_are_a_tenants_own(harness, tenants):
    h = harness()
    h.router.pools.clock = clock = Clock()
    for tid in everyone(tenants):
        await h.rows(tid)
    clock.now += 61
    await h.rows(tenants["schema"][0])
    assert len(h.router.pools) == 2, "the shared one and the one just used"
    clock.now += 660
    await h.rows(tenants["schema"][0])
    assert len(h.router.pools) == 1
    given = harness(idle_seconds=30)
    given.router.pools.clock = clock
    await given.rows(tenants["shared"][0])
    clock.now += 31
    await given.rows(tenants["schema"][0])
    assert len(given.router.pools) == 1, "a value of the app's own is for both"


async def test_the_role_of_the_shared_pool_is_checked_once(harness, fake, tenants, caplog):
    shared, own = tenants["shared"][0], tenants["schema"][0]
    user = fake.tenants[shared]["user"]

    async def errors(**options):
        caplog.clear()
        h = harness(shared_pool_size=1, shared_max_overflow=0, **options)
        for tid in (own, shared, shared):
            await h.whoami(tid)
        return len([r for r in caplog.records if r.levelname == "ERROR"])

    assert await errors() == 0
    fake._run(None, f"ALTER ROLE {user} BYPASSRLS")
    try:
        assert await errors() == 1
        assert await errors(allow_owner_role=True) == 0
    finally:
        fake._run(None, f"ALTER ROLE {user} NOBYPASSRLS")


def test_the_pools_defaults(fake):
    """The same in every SDK: 5 connections for a tenant's own pool, 10 for the shared one."""
    router = SyncTenantRouter(SyncMaturaAPI("http://matura", fake.app, fake.app, "s"))
    base = {"host": "h", "port": 1, "sslmode": "disable", "database": "d", "user": "u", "password": "p"}

    def most(mode, limit=0, **sizes):
        r = SyncTenantRouter(router.api, **sizes) if sizes else router
        engine = r._engine(create_engine, Credentials(**base, mode=mode, search_path="s", connection_limit=limit))
        return engine.pool.size() + engine.pool._max_overflow, engine.pool._timeout

    assert most("shared") == (10, 5.0) and most("shared", 3) == (10, 5.0)
    assert most("database") == (5, 5.0) and most("schema", 100) == (5, 5.0)
    assert most("schema", 4)[0] == 4 and most("schema", 1)[0] == 1
    assert most("schema", 7, replicas=3)[0] == 2 and most("schema", 2, replicas=3)[0] == 1
    assert most("schema", 7, pool_size=3, max_overflow=-1)[0] == 7 and most("schema", 7, pool_size=0)[0] == 7
