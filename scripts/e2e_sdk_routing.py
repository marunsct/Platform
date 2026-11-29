# SPDX-License-Identifier: Apache-2.0
"""Tenant database routing of the three SDKs against the real control plane and provisioner (technical specification
§7). scripts/e2e-routing.sh builds what this needs and runs it:

    uv run --project sdk/python --extra postgres --extra migrate python scripts/e2e_sdk_routing.py \
        --postgres postgres://postgres:postgres@127.0.0.1:5432/postgres --maturad PATH [--go PATH] [--typescript]

It starts maturad (development authentication) on a control database of its own, registers the Postgres server as a
data server, and for each SDK registers an app with tenants in all three modes. The Python migration helper migrates
them; then the SDK's own checks run: routing, isolation, extensions, the contract tables, suspension and resumption.
Every app, role and database it made is removed again.
"""

from __future__ import annotations

import argparse
import asyncio
import base64
import contextlib
import json
import os
import secrets
import socket
import subprocess
import sys
import tempfile
import threading
import time
import uuid
from pathlib import Path

import httpx
from sqlalchemy import make_url, text
from sqlalchemy.ext.asyncio import create_async_engine

from matura import Contract, MaturaAPI, Principal, SyncMaturaAPI, TenantNotReady, TenantSuspended
from matura.db import SyncTenantRouter, TenantRouter, engine_arguments
from matura.migrate import Migrator, alembic_upgrade
from matura.placements import Credentials
from matura.tenantsync import TenantSync

ROOT = Path(__file__).resolve().parent.parent
MODES = ("shared", "schema", "database")
# what a plan allows a tenant's own role; the migration takes longer on purpose
STATEMENT_TIMEOUT_MS = 500

ENV_PY = """
from alembic import context

connection = context.config.attributes["connection"]
context.configure(connection=connection, target_metadata=None)
with context.begin_transaction():
    context.run_migrations()
"""

# pg_trgm lives in the schema public: its operator class and functions must resolve in every mode, schema mode included
REVISION = f'''
from alembic import op

revision = "0001"
down_revision = None


def upgrade():
    op.execute("SELECT pg_sleep({2 * STATEMENT_TIMEOUT_MS / 1000})")
    op.execute("CREATE TABLE note (id serial PRIMARY KEY, tenant_id uuid NOT NULL, body text NOT NULL)")
    op.execute("CREATE INDEX note_body ON note USING gin (body gin_trgm_ops)")
    op.execute("ALTER TABLE note ENABLE ROW LEVEL SECURITY")
    op.execute("ALTER TABLE note FORCE ROW LEVEL SECURITY")
    op.execute("CREATE POLICY tenant_isolation ON note "
               "USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid)")
'''


def check(ok: bool, what: str) -> None:
    if not ok:
        raise AssertionError(what)
    print("ok   " + what, flush=True)


def operator_headers(user: uuid.UUID) -> dict[str, str]:
    return {"X-Matura-Dev-User": str(user), "X-Matura-Dev-Email": f"{user.hex[-12:]}@example.test",
            "X-Matura-Dev-Operator": "true"}


class Control:
    """The operator's side of maturad."""

    def __init__(self, base: str):
        self.base = base
        self.headers = operator_headers(uuid.uuid4())
        self.http = httpx.Client(base_url=base, headers=self.headers, timeout=15)

    def call(self, method: str, path: str, body=None, want: int = 200):
        r = self.http.request(method, path, json=body)
        if r.status_code != want:
            raise AssertionError(f"{method} {path}: {r.status_code} {r.text}")
        return r.json() if r.content else None

    def app(self, language: str) -> dict:
        slug = f"rt{language}{secrets.token_hex(4)}"
        self.call("PUT", f"/admin/v1/apps/{slug}", {
            "slug": slug, "name": "Routing " + language,
            "auth": {"redirect_uris": ["http://localhost/cb"], "public_client": True},
            "roles": [{"name": "admin", "permissions": ["note.read"]}], "default_role": "admin", "owner_role": "admin",
            "tenancy": {"modes": list(MODES), "managers": ["platform"], "extensions": ["pg_trgm"]}})
        made = self.call("POST", f"/admin/v1/apps/{slug}/secrets", {"label": "routing"}, 201)
        tenants: dict[str, list[str]] = {}
        for mode in MODES:
            tenants[mode] = []
            for n in (1, 2):
                body = {"slug": f"{slug}-{mode}-{n}", "name": f"{mode} {n}"}
                if mode != "shared":
                    body["plan"] = "rt-" + mode
                tid = self.call("POST", "/v1/tenants", body, 201)["id"]
                self.call("PUT", f"/v1/tenants/{tid}/apps/{slug}")
                tenants[mode].append(tid)
        return {"url": self.base, "app": slug, "client_id": made["client_id"], "secret": made["secret"],
                "tenants": tenants, "operator": self.headers}

    def suspend(self, tid: str) -> None:
        self.call("POST", f"/admin/v1/tenants/{tid}:suspend", {"reason": "routing check"})

    def resume(self, tid: str) -> None:
        self.call("POST", f"/admin/v1/tenants/{tid}:resume")


def api_of(w: dict) -> SyncMaturaAPI:
    return SyncMaturaAPI(w["url"], w["app"], w["client_id"], w["secret"])


def everyone(w: dict) -> list[str]:
    return [t for m in MODES for t in w["tenants"][m]]


def wait_for(what: str, ready, seconds: float = 60.0):
    until = time.monotonic() + seconds
    while True:
        got = ready()
        if got:
            return got
        if time.monotonic() > until:
            raise AssertionError("timed out waiting for " + what)
        time.sleep(0.2)


def login_refused(api: SyncMaturaAPI, tid: str, held: dict) -> bool:
    """Whether the server turns away credentials handed out earlier (the tenant's role is disabled)."""
    import psycopg

    try:
        psycopg.connect(host=held["host"], port=held["port"], dbname=held["database"], user=held["user"],
                        password=held["password"], sslmode=held["sslmode"], connect_timeout=5).close()
    except psycopg.OperationalError as exc:
        return "not permitted to log in" in str(exc)
    return False


def migrate(control: Control, w: dict, project: str) -> None:
    api = api_of(w)
    for tid in everyone(w):
        wait_for(f"{tid} to be provisioned", lambda t=tid: api.placement(t)["state"] == "provisioned")
    migrator = Migrator(api, alembic_upgrade(project))

    asleep = [w["tenants"][m][1] for m in MODES]
    for tid in asleep:
        control.suspend(tid)
    report = migrator.migrate_all()
    by = {r.tenant: r for r in report.results}
    check(set(by) == set(everyone(w)), "the migration helper walks every tenant, suspended ones included")
    check(report.ok, f"no tenant fails to migrate: {report.with_status('failed')}")
    check(all(by[t].status == "skipped" and "suspended" in by[t].detail for t in asleep),
          f"suspended tenants are skipped in every mode: {[by[t] for t in asleep]}")
    check(all(by[t].reported_ready for t in everyone(w) if t not in asleep),
          f"the others migrate, past the plan's statement_timeout of {STATEMENT_TIMEOUT_MS} ms, and report ready")
    check(all(api.placement(t)["state"] == "provisioned" for t in asleep), "a skipped tenant stays provisioned")
    for tid in asleep:
        control.resume(tid)

    def all_ready():
        report = migrator.migrate_all()
        assert report.ok, report.with_status("failed")
        return not report.with_status("skipped")

    wait_for("the resumed tenants to migrate", all_ready)
    check(all(api.placement(t)["state"] == "ready" for t in everyone(w)), "resumed tenants migrate and are ready")


# --- the Python SDK ---------------------------------------------------------------------------------------------------

INSERT = text("INSERT INTO note (tenant_id, body) VALUES (:t, :b)")
READ = text("SELECT body FROM note ORDER BY id")  # no tenant in it: the session alone decides what is seen
# unqualified: an extension's function and operator resolve through the search_path
TRGM = text("SELECT similarity(body, body), body % body, current_schema(), current_database(), current_user FROM note")


def owner_engine(api: SyncMaturaAPI, tid: str):
    c = Credentials.from_response(tid, api.credentials(tid, migrate=True))
    url, kwargs = engine_arguments(c, "postgresql+asyncpg", "routing-owner")
    engine = create_async_engine(url, **kwargs)
    return engine, c


async def contract_checks(w: dict, router: TenantRouter) -> None:
    """Shared mode: a token's rows are written by the runtime role in a tenant session (the owner's rows are there from
    :func:`directory_checks`)."""
    one, two = w["tenants"]["shared"]
    contract = Contract("postgresql")
    newcomer = Principal.from_claims({"sub": str(uuid.uuid4()), "tid": one, "email": "new@example.test"})
    async with router.tenant_session(newcomer) as db:
        await contract.apply_principal(db, newcomer)
        await contract.apply_principal(db, newcomer)
    async with router.tenant_session(newcomer) as db:
        seen = {str(r[0]) for r in await db.execute(text("SELECT id FROM matura_user"))}
        tenants = [str(r[0]) for r in await db.execute(text("SELECT id FROM matura_tenant"))]
    check(newcomer.user_id in seen and tenants == [one],
          "shared mode: a new user's rows are written from the token by the runtime role")
    async with router.tenant_session(two) as db:
        others = {str(r[0]) for r in await db.execute(text("SELECT id FROM matura_user"))}
        rows = {str(r[0]) for r in await db.execute(text("SELECT tenant_id FROM matura_membership"))}
    check(newcomer.user_id not in others and rows == {two},
          "shared mode: another tenant sees neither that user nor other tenants' memberships")


async def directory(w: dict, tid: str, sql: str) -> set[str]:
    """The first column of ``sql`` in the tenant's storage, as the owner."""
    engine, c = owner_engine(api_of(w), tid)
    try:
        async with engine.connect() as connection:
            if c.mode == "schema":
                await connection.execute(text("SELECT set_config('search_path', :p, true)"),
                                         {"p": c.search_path_setting})
            return {str(r[0]) for r in await connection.execute(text(sql))}
    finally:
        await engine.dispose()


def allow_connections(w: dict, database: str, allowed: bool) -> None:
    """Make a tenant's database unreachable, or reachable again, as the server's administrator."""
    import psycopg

    with psycopg.connect(w["postgres"], autocommit=True) as c:
        c.execute(f'ALTER DATABASE "{database}" ALLOW_CONNECTIONS {"true" if allowed else "false"}')
        if not allowed:
            c.execute("SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE datname = %s", (database,))


async def directory_checks(control: Control, w: dict) -> None:
    """The contract tables of every tenant's storage are kept by TenantSync from the real snapshot and change feed."""
    api = MaturaAPI(w["url"], w["app"], w["client_id"], w["secret"])
    seen: list[tuple[str, str]] = []
    contract = Contract("postgresql")
    contract.on("workspace", lambda _c, e: seen.append((e["type"], e["data"]["workspace"]["name"])))
    contract.on("matura.tenant.suspended", lambda _c, e: seen.append((e["type"], e["data"]["tenant"]["id"])))
    sync = TenantSync(api, contract, retry_after=0)
    shared = w["tenants"]["shared"]
    tenants = everyone(w)

    def add(tid: str, name: str) -> None:
        control.call("POST", f"/v1/tenants/{tid}/workspaces", {"name": name}, 201)

    async def names(tid: str) -> set[str]:
        return await directory(w, tid, "SELECT name FROM matura_workspace")

    async def isolated(all_: list[str], what: str) -> None:
        for tid in all_:
            mine = set(shared) if tid in shared else {tid}
            for table, column in (("matura_tenant", "id"), ("matura_membership", "tenant_id"),
                                  ("matura_workspace", "tenant_id")):
                got = await directory(w, tid, f"SELECT {column} FROM {table}")
                assert got == mine, f"CROSSED: {table} in the storage of {tid} holds {got}"
        check(True, what)

    try:
        report = await sync.catch_up()
        check(report.ok and not report.waiting and report.copied == sorted(tenants),
              f"every tenant's storage gets a full copy: {report}")
        await isolated(tenants, "every storage holds its own tenants' directory and nobody else's")

        unreachable, asleep = w["tenants"]["database"][1], w["tenants"]["schema"][1]
        database = api_of(w).placement(unreachable)["database_name"]
        for tid in tenants:
            add(tid, "before " + tid)
        allow_connections(w, database, False)
        try:
            control.suspend(asleep)
            for tid in tenants:
                if tid != asleep:
                    add(tid, "during " + tid)
            report = await sync.catch_up()
            check(unreachable in report.failed and "tenant-suspended" in report.waiting.get(asleep, ""),
                  f"an unreachable and a suspended storage are reported: {report}")
            for tid in tenants:
                if tid not in (unreachable, asleep):
                    got = await names(tid)
                    assert {"before " + tid, "during " + tid} <= got, f"{tid} was held back: {got}"
            check(True, "the other tenants' changes arrive meanwhile")
        finally:
            allow_connections(w, database, True)
        control.resume(asleep)
        seen.clear()

        def back():
            return not login_refused(api_of(w), asleep, api_of(w).credentials(asleep))

        wait_for("the resumed tenant's credentials", lambda: _quietly(back))
        report = await sync.catch_up()
        check(report.ok and not report.waiting and not report.copied,
              f"back again, they are brought up to date from the feed, without a copy: {report}")
        lost = [("matura.workspace.created", n) for n in ("before " + unreachable, "during " + unreachable,
                                                          "before " + asleep)]
        lost.append(("matura.tenant.suspended", asleep))
        check(set(lost) <= set(seen) and "during " + unreachable in await names(unreachable)
              and await directory(w, asleep, "SELECT status FROM matura_tenant") == {"active"},
              "nothing was lost: the app's hooks get the missed changes and the rows are current")

        # webhooks: the real events, given to the webhook's side of the sync
        cursor = str((await api.snapshot())["cursor"])
        for tid in tenants:
            add(tid, "pushed " + tid)
        pushed: list = []

        async def fed():
            # a change just committed may not be in the feed yet, while maturad's relay is giving it its position
            pushed[:] = (await api.changes(cursor))["items"]
            return sum(e["type"] == "matura.workspace.created" for e in pushed) >= len(tenants)

        until = time.monotonic() + 60
        while not await fed():
            assert time.monotonic() < until, f"the new workspaces are not in the feed: {pushed}"
            await asyncio.sleep(0.2)
        for e in pushed:
            report = await sync.apply(e)
            assert report.ok and not report.waiting, report
        for tid in tenants:
            assert "pushed " + tid in await names(tid)
        report = await sync.catch_up()
        check(len(pushed) >= len(tenants) and report.ok and report.applied == 0,
              "each webhook event lands in its tenant's storage, and the feed does not apply it again")

        # storage provisioned after the sync began
        newcomer = control.call("POST", "/v1/tenants", {"slug": f"{w['app']}-new", "name": "new",
                                                        "plan": "rt-database"}, 201)["id"]
        control.call("PUT", f"/v1/tenants/{newcomer}/apps/{w['app']}")
        own = api_of(w)
        wait_for("the new tenant to be provisioned", lambda: own.placement(newcomer)["state"] == "provisioned")
        report = await sync.catch_up()
        check(newcomer in report.waiting and report.ok, f"a storage not migrated yet waits: {report.waiting}")
        Migrator(own, lambda *_: None).migrate_tenant(newcomer)
        report = await sync.catch_up()
        check(report.copied == [newcomer], f"a newly provisioned storage gets a full copy: {report}")
        await isolated([*tenants, newcomer], "and the storages are still apart")
        control.call("DELETE", f"/v1/tenants/{newcomer}/apps/{w['app']}", want=204)
    finally:
        await api.aclose()


def rotate(w: dict) -> None:
    """Have maturad replace every password of the app now, and wait until it has."""
    import psycopg

    mine = "app_id = (SELECT id FROM app WHERE slug = %s) AND state <> 'deleted'"
    with psycopg.connect(w["control"], autocommit=True) as c:
        c.execute(f"UPDATE placement SET password_changed_at = now() - interval '1000 days' WHERE {mine}", (w["app"],))
        wait_for("the passwords to be replaced", lambda: c.execute(
            f"SELECT count(*) FROM placement WHERE {mine} AND (pending_role_secret IS NOT NULL "
            "OR password_changed_at < now() - interval '1 day')", (w["app"],)).fetchone()[0] == 0)


def password_refused(held: dict) -> bool:
    """Whether the server refuses a password handed out before a change."""
    import psycopg

    try:
        psycopg.connect(host=held["host"], port=held["port"], dbname=held["database"], user=held["user"],
                        password=held["password"], sslmode=held["sslmode"], connect_timeout=5).close()
    except psycopg.OperationalError as exc:
        return "password authentication failed" in str(exc)
    return False


async def rotation_load(w: dict) -> None:
    """A load through three password changes with no failed request (plan 24 A9). Credentials are trusted for an hour
    and connections replaced every half second, so each change is met by a refused login that the SDK must absorb."""
    api = MaturaAPI(w["url"], w["app"], w["client_id"], w["secret"])
    sync_api = api_of(w)
    options = {"max_age": 3600.0, "pool_size": 2, "max_overflow": 0, "shared_pool_size": 3, "shared_max_overflow": 0,
               "engine_options": {"pool_recycle": 0.5}}
    router, blocking = TenantRouter(api, **options), SyncTenantRouter(sync_api, **options)
    tenants = everyone(w)
    done, stop, stopping, failures = [0, 0], asyncio.Event(), threading.Event(), []

    async def worker(tid: str) -> None:
        while not stop.is_set():
            try:
                async with router.tenant_session(tid) as db:
                    assert "of " + tid in [r[0] for r in await db.execute(READ)]
                done[0] += 1
            except Exception as exc:  # noqa: BLE001
                failures.append(f"async {tid}: {type(exc).__name__}: {exc}")
            await asyncio.sleep(0.01)

    def sync_worker() -> None:
        while not stopping.is_set():
            for tid in tenants:
                try:
                    with blocking.tenant_session(tid) as db:
                        assert "of " + tid in [r[0] for r in db.execute(READ)]
                    done[1] += 1
                except Exception as exc:  # noqa: BLE001
                    failures.append(f"sync {tid}: {type(exc).__name__}: {exc}")
            stopping.wait(0.01)

    try:
        tasks = [asyncio.create_task(worker(t)) for t in tenants for _ in range(2)]
        thread = threading.Thread(target=sync_worker)
        thread.start()
        try:
            for _ in range(3):
                held = {t: sync_api.credentials(t) for t in tenants}
                await asyncio.sleep(1.0)
                await asyncio.to_thread(rotate, w)
                await asyncio.sleep(2.0)
                check(all(password_refused(held[t]) for t in tenants), "every password was replaced in place")
        finally:
            stop.set()
            stopping.set()
            await asyncio.gather(*tasks)
            await asyncio.to_thread(thread.join)
        check(not failures and min(done) > 100,
              f"three password changes under load in every mode: {done[0]} async and {done[1]} sync requests, "
              f"{len(failures)} failed {failures[:3]}")
    finally:
        await router.aclose()
        blocking.close()
        await api.aclose()


def _quietly(fn):
    try:
        return fn()
    except httpx.HTTPStatusError:
        return False


async def python_checks(control: Control, w: dict) -> None:
    api = MaturaAPI(w["url"], w["app"], w["client_id"], w["secret"])
    sync_api = api_of(w)
    router = TenantRouter(api, shared_pool_size=1, shared_max_overflow=0, pool_size=1, max_overflow=0)
    blocking = SyncTenantRouter(sync_api, shared_pool_size=1, shared_max_overflow=0, pool_size=1, max_overflow=0)

    async def read(tid):
        async with router.tenant_session(tid) as db:
            return [r[0] for r in await db.execute(READ)]

    def read_blocking(tid):
        with blocking.tenant_session(tid) as db:
            return [r[0] for r in db.execute(READ)]

    try:
        for tid in everyone(w):
            async with router.tenant_session(tid) as db:
                await db.execute(INSERT, {"t": tid, "b": "of " + tid})
        for mode in MODES:
            for tid in w["tenants"][mode]:
                check(await read(tid) == ["of " + tid], f"{mode}: an async session sees its own rows only")
                check(await asyncio.to_thread(read_blocking, tid) == ["of " + tid],
                      f"{mode}: a sync session sees its own rows only")
                async with router.tenant_session(tid) as db:
                    score, matches, schema, database, user = (await db.execute(TRGM)).one()
                with blocking.tenant_session(tid) as db:
                    assert db.execute(TRGM).one()[0] == 1.0
                where = {"shared": schema == "public" and database == w["app"] + "_shared",
                         "schema": schema.startswith("t_") and database == w["app"] + "_bridge",
                         "database": schema == "public" and database.startswith(w["app"] + "_t_")}[mode]
                check(score == 1.0 and matches and where, f"{mode}: routed to {database}/{schema} as {user}, "
                                                          "extension functions and operators resolve")
        mixed = everyone(w) * 5
        got = await asyncio.gather(*(read(t) for t in mixed))
        check(got == [["of " + t] for t in mixed], "interleaved sessions of all tenants never cross")
        await directory_checks(control, w)
        await contract_checks(w, router)

        cursor = str((await api.snapshot())["cursor"])

        async def events():
            nonlocal cursor
            page = await api.changes(cursor)
            cursor = str(page["next_cursor"])
            for e in page["items"]:
                router.handle_event(e)
                blocking.handle_event(e)

        for mode in MODES:
            tid, neighbour = w["tenants"][mode]
            held = sync_api.credentials(tid)
            control.suspend(tid)
            await events()
            for what, call in (("async", read(tid)), ("sync", asyncio.to_thread(read_blocking, tid))):
                try:
                    await call
                except TenantSuspended:
                    check(True, f"{mode}: a suspended tenant is refused ({what})")
                else:
                    raise AssertionError(f"{mode}: a suspended tenant was served ({what})")
            if mode != "shared":
                wait_for("the role to be disabled", lambda t=tid, h=held: login_refused(sync_api, t, h))
                check(True, f"{mode}: the server refuses the suspended tenant's role")
            check(await read(neighbour) == ["of " + neighbour], f"{mode}: its neighbour is served")
            control.resume(tid)
            await events()
            # from the moment of resuming, a caller sees "not yet" or its data, never a failed login
            until = time.monotonic() + 60
            while True:
                try:
                    back = await read(tid)
                    break
                except (TenantNotReady, TenantSuspended):
                    assert time.monotonic() < until, "the tenant did not come back"
                    await asyncio.sleep(0.05)
            check(back == ["of " + tid], f"{mode}: the resumed tenant is served again, with no failed login in between")
            check(await asyncio.to_thread(read_blocking, tid) == ["of " + tid], f"{mode}: and by the sync router")
    finally:
        await router.aclose()
        blocking.close()
        await api.aclose()
    await rotation_load(w)


# --- running ----------------------------------------------------------------------------------------------------------

def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class Databases:
    """The control database, and the removal of everything made on the server."""

    def __init__(self, url: str):
        import psycopg

        self.url = make_url(url.replace("postgres://", "postgresql://", 1))
        self.sfx = secrets.token_hex(4)
        self.owner, self.runtime = f"mrt_owner_{self.sfx}", f"mrt_app_{self.sfx}"
        self.database = f"mrt_control_{self.sfx}"
        self.connect = lambda: psycopg.connect(host=self.url.host, port=self.url.port or 5432, user=self.url.username,
                                               password=self.url.password, dbname="postgres", autocommit=True)

    def create(self) -> None:
        with self.connect() as c:
            for role in (self.owner, self.runtime):
                c.execute(f"CREATE ROLE {role} LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD 'routing'")
            c.execute(f"CREATE DATABASE {self.database} OWNER {self.owner}")

    def control_url(self, role: str) -> str:
        return (f"postgres://{role}:routing@{self.url.host}:{self.url.port or 5432}/{self.database}"
                "?sslmode=disable")

    def drop(self, apps: list[str]) -> None:
        with self.connect() as c:
            names = [r[0] for r in c.execute("SELECT datname FROM pg_database")]
            for db in names:
                if db == self.database or any(db.startswith(a + "_") for a in apps):
                    c.execute(f'DROP DATABASE IF EXISTS "{db}" WITH (FORCE)')
            roles = [r[0] for r in c.execute("SELECT rolname FROM pg_roles")]
            for role in roles:
                if role in (self.owner, self.runtime) or any(role.startswith(a + "_") for a in apps):
                    c.execute(f'DROP ROLE IF EXISTS "{role}"')


@contextlib.contextmanager
def maturad(binary: str, databases: Databases, log: Path):
    port = free_port()
    base = f"http://127.0.0.1:{port}"
    env = {k: v for k, v in os.environ.items() if not k.startswith("MATURA_")}
    env.update({
        "MATURA_ENV": "development", "MATURA_AUTH": "dev", "MATURA_HTTP_ADDR": f"127.0.0.1:{port}",
        "MATURA_METRICS_ADDR": "", "MATURA_PUBLIC_URL": base,
        "MATURA_DATABASE_URL": databases.control_url(databases.runtime),
        "MATURA_MIGRATE_DATABASE_URL": databases.control_url(databases.owner),
        "MATURA_RUNTIME_ROLE": databases.runtime, "MATURA_KEK": base64.b64encode(secrets.token_bytes(32)).decode(),
        "MATURA_POSTGRES_EXTENSIONS": "pg_trgm", "MATURA_RATE_LIMIT_APP": "off", "MATURA_RATE_LIMIT_USER": "off",
    })
    with log.open("w") as out:
        process = subprocess.Popen([binary], env=env, stdout=out, stderr=subprocess.STDOUT)
        try:
            def up():
                if process.poll() is not None:
                    raise AssertionError("maturad stopped:\n" + log.read_text()[-4000:])
                with contextlib.suppress(httpx.HTTPError):
                    return httpx.get(base + "/healthz/ready", timeout=2).is_success
                return False

            wait_for("maturad", up)
            yield base
        finally:
            process.terminate()
            try:
                process.wait(timeout=20)
            except subprocess.TimeoutExpired:
                process.kill()


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--postgres", required=True, help="a superuser's URL of a Postgres on this machine")
    parser.add_argument("--maturad", required=True, help="the maturad binary")
    parser.add_argument("--go", help="the Go SDK's compiled test binary (go test -c in sdk/go); without it, skipped")
    parser.add_argument("--typescript", action="store_true", help="also check the TypeScript SDK (npm ci done)")
    parser.add_argument("--log", default=None, help="where maturad's log goes")
    parser.add_argument("--valkey", help="an administrator's redis:// URL of a Valkey with an ACL file: also check the "
                                         "SDKs' cache helpers against it")
    parser.add_argument("--valkey-cluster", help="the same of a cluster")
    args = parser.parse_args()

    databases = Databases(args.postgres)
    apps: list[str] = []
    with tempfile.TemporaryDirectory(prefix="matura-routing-") as tmp:
        project = Path(tmp)
        (project / "migrations" / "versions").mkdir(parents=True)
        (project / "migrations" / "env.py").write_text(ENV_PY)
        (project / "migrations" / "versions" / "0001_note.py").write_text(REVISION)
        ini = project / "alembic.ini"
        ini.write_text(f"[alembic]\nscript_location = {project / 'migrations'}\n")
        log = Path(args.log) if args.log else project / "maturad.log"
        databases.create()
        try:
            with maturad(args.maturad, databases, log) as base:
                try:
                    control = Control(base)
                    control.call("POST", "/admin/v1/db-servers", {
                        "name": "routing-" + databases.sfx, "host": databases.url.host,
                        "port": databases.url.port or 5432, "admin_user": databases.url.username,
                        "admin_password": databases.url.password, "sslmode": "disable"}, 201)
                    for mode in ("schema", "database"):
                        control.call("PUT", f"/admin/v1/plans/rt-{mode}", {
                            "name": "Routing " + mode, "data_mode_required": mode, "data_mode_default": mode,
                            "limits": {"postgres": {"statement_timeout_ms": STATEMENT_TIMEOUT_MS,
                                                    "connection_limit": 10}}})

                    def world(language: str) -> dict:
                        w = control.app(language)
                        apps.append(w["app"])
                        print(f"\n== {language}: app {w['app']}, two tenants in each mode", flush=True)
                        migrate(control, w, str(ini))
                        w["postgres"] = databases.url.set(database="postgres").render_as_string(hide_password=False)
                        # the control plane's database, to make a password change due
                        w["control"] = databases.url.set(database=databases.database).render_as_string(
                            hide_password=False)
                        return w

                    w = world("py")
                    asyncio.run(python_checks(control, w))
                    if args.go:
                        w = world("go")
                        subprocess.run([str(Path(args.go).resolve()), "-test.run", "^TestRealControlPlane$", "-test.v",
                                        "-test.timeout", "5m"], check=True, cwd=ROOT / "sdk" / "go",
                                       env={**os.environ, "MATURA_ROUTING_E2E": json.dumps(w)})
                    if args.typescript:
                        w = world("ts")
                        ts = ROOT / "sdk" / "typescript"
                        subprocess.run(["npx", "--no-install", "tsc", "-p", "tsconfig.test.json"], check=True, cwd=ts)
                        subprocess.run(["node", "--test", "--test-reporter=spec",
                                        "build-test/test/routing-e2e.test.js"], check=True, cwd=ts,
                                       env={**os.environ, "MATURA_ROUTING_E2E": json.dumps(w)})
                    if args.valkey:
                        import e2e_sdk_cache
                        import e2e_sdk_jobs

                        # first: the cache checks leave new bindings to the cluster
                        e2e_sdk_jobs.checks(control, databases.url.set(database=databases.database).render_as_string(
                            hide_password=False), args.valkey, str(ini), apps)

                        control_url = databases.url.set(database=databases.database).render_as_string(
                            hide_password=False)
                        e2e_sdk_cache.checks(control, control_url, args.valkey, args.valkey_cluster, args.go,
                                             args.typescript)
                except BaseException:
                    if log.exists():
                        print("--- the end of maturad's log ---\n" + log.read_text()[-4000:], file=sys.stderr)
                    raise
        finally:
            databases.drop(apps)
    print("\nSDK routing against the real control plane: passed")
    return 0


if __name__ == "__main__":
    sys.exit(main())
