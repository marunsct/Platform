# SPDX-License-Identifier: Apache-2.0
"""The migration helper (plan 24 A7): one command migrates tenants of all three modes with Alembic on a real
PostgreSQL and reports them ready; a failing tenant does not stop the others."""

import json
import threading
import time
import uuid

import httpx
import pytest
from fake_matura import FakeMatura, admin_url
from sqlalchemy import create_engine, text
from sqlalchemy.pool import NullPool

from matura import Contract, SyncMaturaAPI, sign
from matura.migrate import Migrator, alembic_upgrade, main

pytestmark = pytest.mark.skipif(not admin_url(), reason="MATURA_TEST_DATABASE_URL is not set")

ENV = """
from alembic import context

connection = context.config.attributes["connection"]
context.configure(connection=connection, target_metadata=None)
with context.begin_transaction():
    context.run_migrations()
"""

# an env.py that connects to its own database and never looks at the connection it is given
ENV_OWN = """
from alembic import context
from sqlalchemy import create_engine

with create_engine("sqlite:///" + context.config.get_main_option("own")).connect() as connection:
    context.configure(connection=connection, target_metadata=None)
    with context.begin_transaction():
        context.run_migrations()
"""

REVISION = '''
from alembic import op

revision = "0001"
down_revision = None


def upgrade():
    op.execute("CREATE TABLE item (tenant_id uuid NOT NULL REFERENCES matura_tenant(id), name text)")
'''


def project(tmp_path, env=ENV):
    scripts = tmp_path / "migrations"
    (scripts / "versions").mkdir(parents=True)
    (scripts / "env.py").write_text(env)
    (scripts / "versions" / "0001_item.py").write_text(REVISION)
    ini = tmp_path / "alembic.ini"
    ini.write_text(f"[alembic]\nscript_location = {scripts}\nown = {tmp_path}/own.db\n")
    return str(ini)


@pytest.fixture
def fake():
    f = FakeMatura()
    try:
        yield f
    finally:
        f.drop()


def api(fake):
    return SyncMaturaAPI("http://matura", fake.app, fake.app, "s",
                         client=httpx.Client(transport=httpx.MockTransport(fake.handle)))


def query(fake, tid, sql):
    c = fake.credentials(tid, migrate=True)
    engine = create_engine(fake.admin.set(database=c["database"], username=c["user"], password=c["password"]),
                           poolclass=NullPool)
    try:
        with engine.connect() as conn:
            return [tuple(r) for r in conn.execute(text(sql))]
    finally:
        engine.dispose()


def migrated(fake, tid):
    """Whether the tenant's own storage has the app's table and the version it is at."""
    schema = fake.tenants[tid].get("schema", "public")
    tables = {r[0] for r in query(fake, tid, f"SELECT tablename FROM pg_tables WHERE schemaname = '{schema}'")}
    if "item" not in tables:
        return False
    assert {"alembic_version", "matura_tenant", "matura_sync_cursor"} <= tables
    assert query(fake, tid, f"SELECT version_num FROM {schema}.alembic_version") == [("0001",)]
    return True


def test_one_command_migrates_all_three_modes_and_a_failure_stops_nobody(fake, tmp_path, capsys):
    shared = [fake.tenant("shared"), fake.tenant("shared")]
    schema, database, broken = fake.tenant("schema"), fake.tenant("database"), fake.tenant("database")
    waiting = fake.tenant("schema", state="requested")
    suspended = fake.tenant("database")
    fake.tenants[suspended]["suspended"] = True
    # this tenant's migration cannot succeed: the table is there already
    c = fake.credentials(broken, migrate=True)
    engine = create_engine(fake.admin.set(database=c["database"], username=c["user"], password=c["password"]),
                           poolclass=NullPool)
    with engine.begin() as conn:
        conn.exec_driver_sql("CREATE TABLE item (other int)")
    engine.dispose()

    ini = project(tmp_path)
    assert main(["--all-tenants", "--alembic", ini], api=api(fake)) == 1
    out = capsys.readouterr().out
    assert "4 migrated, 2 skipped, 1 failed" in out, out
    assert f"{broken}  database  failed" in out and "already exists" in out

    ready = [*shared, schema, database]
    for tid in ready:
        assert migrated(fake, tid), tid
        assert fake.tenants[tid]["state"] == "ready" and fake.asked("ready", tid) == 1
    for tid in (broken, waiting, suspended):
        assert fake.asked("ready", tid) == 0, tid
    assert fake.tenants[broken]["state"] == "provisioned"
    # the failed migration left nothing: it ran in one transaction
    assert query(fake, broken, "SELECT to_regclass('alembic_version')::text") == [(None,)]
    # row-level security on the contract tables in shared mode only, and not forced on the owner that applies events
    rls = "SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE oid = 'matura_tenant'::regclass"
    assert query(fake, shared[0], rls) == [(True, False)]
    assert query(fake, database, rls) == [(False, False)]
    # the runtime role of shared mode can use what was created
    assert fake.tenants[shared[0]]["user"] != fake.tenants[shared[0]]["owner"]

    # again, with the cause gone: only the broken tenant is left to report
    with create_engine(fake.admin.set(database=c["database"], username=c["user"], password=c["password"]),
                       poolclass=NullPool).begin() as conn:
        conn.exec_driver_sql("DROP TABLE item")
    fake.calls.clear()
    assert main(["--all-tenants", "--alembic", ini], api=api(fake)) == 0
    assert migrated(fake, broken)
    assert [t for what, t in fake.calls if what == "ready"] == [broken]


@pytest.mark.parametrize(("given", "used"), [
    ({"MATURA_APP_SECRET": "own"}, "own"),
    ({"MATURA_CLIENT_SECRET": "older name"}, "older name"),
    ({"MATURA_APP_SECRET": "own", "MATURA_CLIENT_SECRET": "the sign-in client's"}, "own"),
    ({}, None),
])
def test_the_command_reads_the_apps_own_secret(monkeypatch, capsys, given, used):
    for name in ("MATURA_APP_SECRET", "MATURA_CLIENT_SECRET", "MATURA_CLIENT_ID"):
        monkeypatch.delenv(name, raising=False)
    for name, value in {"MATURA_API": "http://localhost:1", "MATURA_APP": "notes", **given}.items():
        monkeypatch.setenv(name, value)
    secrets = []
    monkeypatch.setattr("matura.migrate.SyncMaturaAPI", lambda _url, _app, _id, secret, **_: secrets.append(secret))
    with pytest.raises(SystemExit):
        main(["--all-tenants", "--alembic", "no-such-file.ini"])
    assert secrets == ([used] if used else [])
    assert used or "MATURA_APP_SECRET" in capsys.readouterr().err


def test_shared_tenants_are_one_run_and_share_its_failure(fake):
    shared = [fake.tenant("shared"), fake.tenant("shared")]
    other = fake.tenant("schema")
    runs = []

    def upgrade(connection, target):
        runs.append(target.mode)
        if target.mode == "shared":
            raise LookupError("no")

    report = Migrator(api(fake), upgrade).migrate_all()
    assert sorted(runs) == ["schema", "shared"]
    assert {r.tenant: r.status for r in report.results} == {shared[0]: "failed", shared[1]: "failed",
                                                            other: "migrated"}
    assert not report.ok


def test_the_migrating_session_is_not_under_the_plans_timeouts(fake):
    """A plan's limits are defaults of the tenant's role, which also migrates (technical specification §7.7)."""
    tid = fake.tenant("database")
    role = fake.tenants[tid]["owner"]
    fake._run(None, f"ALTER ROLE {role} SET statement_timeout = 200",
              f"ALTER ROLE {role} SET idle_in_transaction_session_timeout = 200")
    seen = []

    def slow(connection, target):
        connection.execute(text("SELECT pg_sleep(0.5)"))
        time.sleep(0.5)  # idle in the transaction, as a data migration working in Python is
        seen.append(connection.execute(text("SHOW statement_timeout")).scalar_one())

    result = Migrator(api(fake), slow).migrate_tenant(tid)
    assert result.status == "migrated" and seen == ["0"], result

    # and an app that wants a limit of its own gets it
    result = Migrator(api(fake), slow, statement_timeout_ms=100).migrate_tenant(tid)
    assert result.status == "failed" and "statement timeout" in result.detail, result


def test_a_schema_migration_finds_the_extensions(fake):
    tid = fake.tenant("schema")
    fake.extension(tid)
    schema = fake.tenants[tid]["schema"]

    def upgrade(connection, target):
        connection.execute(text("CREATE TABLE item (name text)"))
        connection.execute(text("CREATE INDEX item_name ON item USING gin (name gin_trgm_ops)"))

    result = Migrator(api(fake), upgrade).migrate_tenant(tid)
    assert result.status == "migrated", result
    assert query(fake, tid, "SELECT schemaname FROM pg_tables WHERE tablename = 'item'") == [(schema,)]


def test_env_py_that_ignores_the_connection_reports_nothing_ready(fake, tmp_path):
    tid = fake.tenant("database")
    result = Migrator(api(fake), alembic_upgrade(project(tmp_path, ENV_OWN))).migrate_tenant(tid)
    assert result.status == "failed" and "config.attributes['connection']" in result.detail
    assert fake.asked("ready", tid) == 0 and not migrated(fake, tid)


def test_a_ready_call_that_fails_is_a_failure(fake):
    tid = fake.tenant("database")

    def upgrade(connection, target):
        fake.tenants[tid]["state"] = "retiring"  # the tenant starts being deleted meanwhile

    result = Migrator(api(fake), upgrade).migrate_tenant(tid)
    assert result.status == "failed" and "reporting it ready" in result.detail


def test_app_managed_storage(fake, tmp_path):
    tid = fake.tenant("database")
    c = fake.credentials(tid, migrate=True)
    fake.tenants[tid]["manager"] = "app"
    upgrade = alembic_upgrade(project(tmp_path))
    assert Migrator(api(fake), upgrade).migrate_tenant(tid).status == "skipped"
    url = fake.admin.set(database=c["database"], username=c["user"], password=c["password"])
    result = Migrator(api(fake), upgrade, app_managed=lambda placement: url).migrate_tenant(tid)
    assert result.status == "migrated" and result.reported_ready, result
    assert migrated(fake, tid)


def test_the_hook_migrates_a_new_tenant(fake, tmp_path):
    migrator = Migrator(api(fake), alembic_upgrade(project(tmp_path)))
    tenants = [fake.tenant(m) for m in ("shared", "shared", "schema", "schema", "database")]
    assert migrator.handle_event({"type": "matura.placement.ready", "data": {}}) is None
    results = []

    def event(tid):
        return {"type": "matura.placement.provisioned",
                "data": {"object": "placement", "version": 3, "placement": {"tenant_id": tid, "mode": "x"}}}

    # events arrive at once, shared tenants for the same database among them
    threads = [threading.Thread(target=lambda t=t: results.append(migrator.handle_event(event(t)))) for t in tenants]
    for t in threads:
        t.start()
    for t in threads:
        t.join(60)
    assert [r.status for r in results] == ["migrated"] * len(tenants), results
    assert all(migrated(fake, t) and fake.tenants[t]["state"] == "ready" for t in tenants)
    assert migrator.handle_event(event(str(uuid.uuid4()))).status == "skipped"


async def test_the_webhook_calls_the_hook_after_commit_and_once(tmp_path):
    from fastapi import FastAPI
    from sqlalchemy.ext.asyncio import create_async_engine

    from matura.fastapi import webhook_router

    engine = create_async_engine(f"sqlite+aiosqlite:///{tmp_path}/w.db")
    contract = Contract("sqlite")
    async with engine.begin() as conn:
        await contract.create(conn)
    seen = []

    def after(event):  # runs once the event is committed
        check = create_engine(f"sqlite:///{tmp_path}/w.db")
        with check.connect() as c:
            seen.append((event["id"], c.execute(text("SELECT count(*) FROM matura_inbox")).scalar_one()))
        check.dispose()

    app = FastAPI()
    app.include_router(webhook_router("whsec_x", contract, engine.begin, after_commit=after))
    tid = str(uuid.uuid4())
    body = json.dumps({"id": "evt_1", "type": "matura.placement.provisioned", "data": {
        "object": "placement", "version": 2, "placement": {"tenant_id": tid, "mode": "schema"}}}).encode()
    async with httpx.AsyncClient(transport=httpx.ASGITransport(app), base_url="http://app") as client:
        for _ in range(2):
            r = await client.post("/matura/events", content=body,
                                  headers={"matura-signature": sign("whsec_x", body)})
            assert r.status_code == 204
    assert seen == [("evt_1", 1)]
    await engine.dispose()
