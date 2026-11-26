# SPDX-License-Identifier: Apache-2.0
"""The contract tables of platform-managed shared mode, with the two roles the provisioner creates: the owner applies
changes for every tenant, the runtime role sees one tenant per transaction and can write a new user from their token."""

import uuid

import pytest
from fake_matura import FakeMatura, admin_url
from sqlalchemy import create_engine, text
from sqlalchemy.exc import ProgrammingError
from sqlalchemy.pool import NullPool

from matura import Contract, Principal

pytestmark = pytest.mark.skipif(not admin_url(), reason="MATURA_TEST_DATABASE_URL is not set")

TABLES = ("matura_tenant", "matura_workspace", "matura_user", "matura_membership", "matura_role_grant")
AT = "2026-10-16T09:00:00Z"


def event(obj, version, typ=None, **payload):
    return {"id": f"evt_{uuid.uuid4().hex}", "type": typ or f"matura.{obj}.updated",
            "data": {"object": obj, "version": version, obj: payload}}


def history(tid):
    """What the feed brings for one tenant, a user before any membership of theirs among it."""
    uid, wid = str(uuid.uuid4()), str(uuid.uuid4())
    return uid, [
        event("tenant", 1, id=tid, slug="s" + tid[:8], name="T", status="active", updated_at=AT),
        event("user", 1, id=uid, email="a@example.test", status="active", updated_at=AT),
        event("workspace", 1, id=wid, tenant_id=tid, name="W", status="active", updated_at=AT),
        event("membership", 1, tenant_id=tid, user_id=uid, tenant_role="owner", status="active", joined_at=AT,
              updated_at=AT),
        event("grant", 1, id=str(uuid.uuid4()), tenant_id=tid, workspace_id=wid, subject_type="user", subject_id=uid,
              role="editor", status="active", updated_at=AT),
        event("placement", 1, tenant_id=tid, mode="shared"),
        event("user", 2, id=uid, email="b@example.test", status="active", updated_at=AT),
    ]


@pytest.fixture
def shared():
    fake = FakeMatura()
    try:
        tenants = [fake.tenant("shared"), fake.tenant("shared")]
        engines = []
        for migrate in (True, False):
            c = fake.credentials(tenants[0], migrate=migrate)
            engines.append(create_engine(
                fake.admin.set(database=c["database"], username=c["user"], password=c["password"]),
                poolclass=NullPool))
        yield tenants, *engines
    finally:
        fake.drop()


def rows(connection, sql, **params):
    return [tuple(r) for r in connection.execute(text(sql), params)]


async def test_owner_applies_and_runtime_stays_in_its_tenant(shared):
    (one, two), owner, runtime = shared
    contract = Contract("postgresql")
    with owner.begin() as c:
        # tables made by an earlier SDK, which forced the policies on the owner: creating again repairs them
        contract.create_sync(c, rls=True)
        for table in TABLES:
            c.execute(text(f"ALTER TABLE {table} FORCE ROW LEVEL SECURITY"))
        contract.create_sync(c, rls=True)

    people = {}
    with owner.begin() as c:
        for tid in (one, two):
            people[tid], events = history(tid)
            for e in events:
                assert await contract.apply(c, e)
        await contract.apply(c, event("app_role", 2, "matura.app.role.updated", name="writer", previous_name="editor",
                                      permissions=[]))
    with owner.connect() as c:
        assert rows(c, "SELECT DISTINCT role FROM matura_role_grant") == [("writer",)], "a rename reaches every tenant"
        assert rows(c, "SELECT count(*), count(DISTINCT email) FROM matura_user") == [(2, 1)]

    def scoped(c, tid):
        c.execute(text("SELECT set_config('matura.tenant_id', :t, true)"), {"t": tid})

    # no tenant set: nothing to see, nothing to write
    with runtime.begin() as c:
        for table in TABLES:
            assert rows(c, f"SELECT count(*) FROM {table}") == [(0,)], table
    with pytest.raises(ProgrammingError, match="row-level security"), runtime.begin() as c:
        c.execute(text("INSERT INTO matura_user (id, status, version, updated_at) "
                       "VALUES (gen_random_uuid(), 'active', 0, now())"))

    # a new user, and one who so far belongs to the other tenant only, arrive with a token
    new, visitor = str(uuid.uuid4()), people[two]
    for uid in (new, visitor, new):
        with runtime.begin() as c:
            scoped(c, one)
            await contract.apply_principal(c, Principal.from_claims({"sub": uid, "tid": one}))
    with runtime.begin() as c:
        scoped(c, one)
        assert {str(r[0]) for r in rows(c, "SELECT id FROM matura_user")} == {people[one], new, visitor}
        assert {str(r[0]) for r in rows(c, "SELECT id FROM matura_tenant")} == {one}
        for table in ("matura_membership", "matura_workspace", "matura_role_grant"):
            assert {str(r[0]) for r in rows(c, f"SELECT tenant_id FROM {table}")} == {one}, table
        # the other tenant's rows cannot be changed, and what the owner applied is untouched
        for table in ("matura_membership", "matura_role_grant"):
            assert c.execute(text(f"UPDATE {table} SET version = 99 WHERE tenant_id = :t"), {"t": two}).rowcount == 0
        assert rows(c, "SELECT email, version FROM matura_user WHERE id = :u", u=visitor) == [("b@example.test", 2)]
    with runtime.begin() as c:
        scoped(c, two)
        assert {str(r[0]) for r in rows(c, "SELECT id FROM matura_user")} == {people[two]}

    refused = [
        "INSERT INTO matura_membership (tenant_id, user_id, tenant_role, status, joined_at, version, updated_at) "
        f"VALUES ('{two}', '{new}', 'owner', 'active', now(), 0, now())",
        # only the placeholder a token gives: anything with a version is the owner's to write
        "INSERT INTO matura_user (id, status, version, updated_at) VALUES (gen_random_uuid(), 'active', 5, now())",
    ]
    for statement in refused:
        with pytest.raises(ProgrammingError, match="row-level security"), runtime.begin() as c:
            scoped(c, one)
            c.execute(text(statement))
