# SPDX-License-Identifier: Apache-2.0
"""The role table as a source of permissions, and the check of the database role in shared mode."""

import logging
import uuid

import pytest
from sqlalchemy import create_engine, text
from sqlalchemy.ext.asyncio import create_async_engine
from sqlalchemy.pool import StaticPool

from matura import (
    Contract,
    RolePermissions,
    RuntimeRoleError,
    SyncRolePermissions,
    check_runtime_role,
    check_runtime_role_sync,
)
from matura.runtimerole import check_role_once, check_role_once_sync


def _role(i, name, perms, typ="updated"):
    return {"id": f"evt_{i}", "type": f"matura.app.role.{typ}", "data": {"object": "app_role", "version": i, "app_role": {
        "name": name, "permissions": perms}}}


async def test_role_permissions_read_the_role_table(db):
    engine, contract = db
    now = [100.0]
    source = RolePermissions(engine.begin, clock=lambda: now[0])

    async def apply(*events):
        async with engine.begin() as conn:
            for e in events:
                await contract.apply(conn, e)

    async def read():
        return await source(("reader", "gone", "unknown"))

    await apply(_role(1, "reader", ["note.read"]), _role(2, "gone", ["note.delete"], "deleted"))
    assert await read() == ["note.read"]
    await apply(_role(3, "reader", ["note.read", "note.list"]))
    now[0] += 59
    assert await read() == ["note.read"]  # from memory
    now[0] += 1
    assert await read() == ["note.read", "note.list"]


async def test_role_permissions_for_a_synchronous_engine():
    engine = create_engine("sqlite://", poolclass=StaticPool)
    contract = Contract("sqlite")
    with engine.begin() as conn:
        contract.create_sync(conn)
        await contract.apply(conn, _role(1, "reader", ["note.read"]))
    assert SyncRolePermissions(engine.begin)(("reader",)) == ["note.read"]


async def test_the_runtime_role_is_checked(db, caplog):
    engine, contract = db
    if contract.dialect != "postgresql":
        pytest.skip("SQLite has no roles")
    names = {kind: f"matura_{kind}_{uuid.uuid4().hex[:10]}" for kind in ("runtime", "bypass", "owner", "member")}
    async with engine.begin() as conn:
        for kind, name in names.items():
            await conn.execute(text(f"CREATE ROLE {name} LOGIN PASSWORD 'x' {'BYPASSRLS' if kind == 'bypass' else ''}"))
        await conn.execute(text(f"ALTER TABLE matura_tenant OWNER TO {names['owner']}"))
        await conn.execute(text(f"GRANT {names['owner']} TO {names['member']}"))
    engines = {"superuser": engine}
    engines |= {k: create_async_engine(engine.url.set(username=n, password="x")) for k, n in names.items()}
    sync_owner = create_engine(engine.url.set(drivername="postgresql+psycopg", username=names["owner"], password="x"))
    try:
        for kind, why in {"runtime": None, "superuser": "superuser", "bypass": "BYPASSRLS",
                          "owner": "owns matura_tenant", "member": "owns matura_tenant"}.items():
            async with engines[kind].connect() as conn:
                if why is None:
                    await check_runtime_role(conn)
                    continue
                with pytest.raises(RuntimeRoleError, match=why):
                    await check_runtime_role(conn)
        with sync_owner.connect() as conn, pytest.raises(RuntimeRoleError):
            check_runtime_role_sync(conn)

        # what the tenant routers call: one error for each engine, and nothing is refused
        with caplog.at_level(logging.ERROR, logger="matura"):
            for _ in range(2):
                await check_role_once(engines["runtime"])
                assert not caplog.records
            for _ in range(2):
                await check_role_once(engines["owner"])
                check_role_once_sync(sync_owner)
        assert len(caplog.records) == 2
    finally:
        sync_owner.dispose()
        for kind in names:
            await engines[kind].dispose()
        async with engine.begin() as conn:
            for name in reversed(names.values()):
                await conn.execute(text(f"DROP OWNED BY {name} CASCADE"))
                await conn.execute(text(f"DROP ROLE {name}"))
