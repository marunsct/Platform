# SPDX-License-Identifier: Apache-2.0
import uuid
from datetime import UTC, datetime, timedelta

import httpx
import pytest
from sqlalchemy import text

from matura import MaturaAPI, RoutingError, Sync, SyncMaturaAPI

T = str(uuid.uuid4())
U = str(uuid.uuid4())


def fake_maturad(pages, expire_first=False):
    """A stand-in for maturad's app endpoints: an index snapshot, a tenant snapshot and paged changes."""
    calls = []

    def handler(req: httpx.Request) -> httpx.Response:
        calls.append(str(req.url))
        assert req.headers["authorization"].startswith("Basic ")
        if req.url.path.endswith("/snapshot"):
            if req.url.params.get("tenant"):
                return httpx.Response(200, json={
                    "cursor": "10", "tenant": {"id": T, "slug": "acme", "name": "Acme", "kind": "company",
                                               "status": "active", "data_mode_default": "shared", "version": 3},
                    "users": [{"id": U, "email": "ana@acme.test", "status": "active", "version": 2}],
                    "memberships": [{"tenant_id": T, "user_id": U, "tenant_role": "owner", "status": "active",
                                     "version": 4}],
                    "workspaces": [], "grants": [], "roles": []})
            return httpx.Response(200, json={"cursor": "10", "tenants": [T],
                                             "roles": [{"name": "admin", "permissions": ["*"], "version": 1}]})
        cursor = req.url.params.get("cursor", "0")
        if expire_first and cursor == "10" and len([c for c in calls if "changes" in c]) == 1:
            return httpx.Response(410, json={"detail": "too old"})
        return httpx.Response(200, json=pages.get(cursor, {"items": [], "next_cursor": cursor, "has_more": False}))

    return httpx.AsyncClient(transport=httpx.MockTransport(handler)), calls


def member_event(i, role, version):
    return {"id": f"evt_{i}", "type": "matura.membership.updated",
            "data": {"object": "membership", "version": version,
                     "membership": {"tenant_id": T, "user_id": U, "tenant_role": role, "status": "active"}}}


async def test_bootstrap_then_pages(db):
    engine, contract = db
    pages = {"10": {"items": [member_event(11, "admin", 11)], "next_cursor": "11", "has_more": True},
             "11": {"items": [member_event(12, "member", 12), member_event(11, "admin", 11)], "next_cursor": "13",
                    "has_more": False}}
    client, calls = fake_maturad(pages)
    sync = Sync(MaturaAPI("http://maturad", "agentcanvas", "agentcanvas", "s"), contract, engine.begin)
    sync.api._client = client
    assert await sync.catch_up() == 2
    async with engine.connect() as c:
        assert (await c.execute(text("SELECT tenant_role FROM matura_membership"))).scalar() == "member"
        assert (await c.execute(text("SELECT cursor FROM matura_sync_cursor"))).scalar() == "13"
        assert (await c.execute(text("SELECT name FROM matura_app_role"))).scalar() == "admin"
    # nothing new: one call from the stored cursor
    n = len(calls)
    assert await sync.catch_up() == 0
    assert len(calls) == n + 1 and calls[-1].endswith("cursor=13")


async def _inbox(contract, engine, event_id, age_days):
    t = datetime.now(UTC) - timedelta(days=age_days)
    async with engine.begin() as c:
        await c.execute(text("INSERT INTO matura_inbox (event_id, received_at) VALUES (:i, :t)"),
                        {"i": event_id, "t": t if contract.dialect == "postgresql" else t.isoformat()})


async def _inbox_ids(engine):
    async with engine.connect() as c:
        return {r[0] for r in await c.execute(text("SELECT event_id FROM matura_inbox"))}


async def test_catch_up_prunes_the_inbox_once_an_hour(db):
    engine, contract = db
    client, _ = fake_maturad({})
    sync = Sync(MaturaAPI("http://maturad", "agentcanvas", "agentcanvas", "s"), contract, engine.begin)
    sync.api._client = client
    await _inbox(contract, engine, "old", 8)
    await _inbox(contract, engine, "fresh", 6)
    await sync.catch_up()
    assert await _inbox_ids(engine) == {"fresh"}
    await _inbox(contract, engine, "old", 8)
    await sync.catch_up()
    assert await _inbox_ids(engine) == {"fresh", "old"}  # not again within the hour
    sync._pruned -= 3601
    await sync.catch_up()
    assert await _inbox_ids(engine) == {"fresh"}


async def test_pruning_is_bounded_and_its_failure_is_ignored(db, monkeypatch):
    engine, contract = db
    monkeypatch.setattr("matura.contract.PRUNE_BATCH", 2)
    for i in range(5):
        await _inbox(contract, engine, f"old{i}", 8)
    async with engine.begin() as conn:
        assert await contract.prune_inbox(conn) == 2
    assert len(await _inbox_ids(engine)) == 3

    async def broken(*_args, **_kw):
        raise RuntimeError("no")

    monkeypatch.setattr(contract, "prune_inbox", broken)
    client, _ = fake_maturad({})
    sync = Sync(MaturaAPI("http://maturad", "agentcanvas", "agentcanvas", "s"), contract, engine.begin)
    sync.api._client = client
    assert await sync.catch_up() == 0


async def test_expired_cursor_takes_a_snapshot(db):
    engine, contract = db
    client, calls = fake_maturad({}, expire_first=True)
    sync = Sync(MaturaAPI("http://maturad", "agentcanvas", "agentcanvas", "s"), contract, engine.begin)
    sync.api._client = client
    await sync.catch_up()
    assert sum("snapshot" in c and "tenant=" not in c for c in calls) == 2


async def test_placement_calls():
    seen: list[tuple[str, str, bytes]] = []

    def handler(request: httpx.Request) -> httpx.Response:
        seen.append((request.method, request.url.path, request.content))
        if request.url.path.endswith("/credentials"):
            return httpx.Response(200, json={"user": "app_t_1", "password": "pw", "database": "app_t_acme"})
        return httpx.Response(200, json={"state": "ready"})

    api = MaturaAPI("https://m.test", "notes", "notes", "mts_x", client=httpx.AsyncClient(transport=httpx.MockTransport(handler)))
    assert (await api.placement("t1"))["state"] == "ready"
    await api.register_placement("t1", "eu-1 / db", schema_name="t_acme")
    assert (await api.credentials("t1", migrate=True))["user"] == "app_t_1"
    await api.placement_ready("t1")
    await api.placement_deleted("t1")
    assert [(m, p) for m, p, _ in seen] == [
        ("GET", "/v1/apps/notes/placements/t1"), ("PUT", "/v1/apps/notes/placements/t1"),
        ("POST", "/v1/apps/notes/placements/t1/credentials"), ("POST", "/v1/apps/notes/placements/t1:ready"),
        ("POST", "/v1/apps/notes/placements/t1:deleted"),
    ]
    assert b'"schema_name": "t_acme"' in seen[1][2] or b'"schema_name":"t_acme"' in seen[1][2]
    assert b"migrate" in seen[2][2]
    await api.aclose()


HOSTILE = "../../admin/v1/users?x=#"
ESCAPED = "..%2F..%2Fadmin%2Fv1%2Fusers%3Fx%3D%23"


def recording():
    paths = []

    def handler(req: httpx.Request) -> httpx.Response:
        paths.append(req.url.raw_path.decode())
        return httpx.Response(200, json={"items": []})

    return httpx.MockTransport(handler), paths


async def test_path_segments_are_escaped():
    transport, paths = recording()
    api = MaturaAPI("http://maturad", "my app", "id", "s", client=httpx.AsyncClient(transport=transport))
    await api.placement(HOSTILE)
    await api.credentials(HOSTILE)
    await api.placement_ready("a:b")
    await api.placement_deleted("..")
    await api.binding_ready("t1", HOSTILE)
    await api.binding_credentials("t1", "a/b")
    await api.write_relations(HOSTILE, [("user:1", "viewer", "doc:1")])
    app = "/v1/apps/my%20app"
    assert paths == [
        f"{app}/placements/{ESCAPED}", f"{app}/placements/{ESCAPED}/credentials", f"{app}/placements/a%3Ab:ready",
        f"{app}/placements/%2E%2E:deleted", f"{app}/bindings/{ESCAPED}:ready", f"{app}/bindings/a%2Fb/credentials",
        f"{app}/tenants/{ESCAPED}/relations",
    ]
    paths.clear()
    await api.changes()
    await api.revocations()
    await api.snapshot()
    assert [p.split("?")[0] for p in paths] == [f"{app}/changes", f"{app}/revocations", f"{app}/snapshot"]


def test_path_segments_are_escaped_in_the_synchronous_client():
    transport, paths = recording()
    api = SyncMaturaAPI("http://maturad", "notes", "id", "s", client=httpx.Client(transport=transport))
    api.placement(HOSTILE)
    api.credentials(HOSTILE)
    api.placement_ready(HOSTILE)
    api.binding(uuid.UUID(T), ".")
    api.register_binding("t1", HOSTILE, "here")
    api.binding_deleted("t1", "queue")
    app = "/v1/apps/notes"
    assert [p.split("?")[0] for p in paths] == [
        f"{app}/placements/{ESCAPED}", f"{app}/placements/{ESCAPED}/credentials", f"{app}/placements/{ESCAPED}:ready",
        f"{app}/bindings/%2E", f"{app}/bindings/{ESCAPED}", f"{app}/bindings/queue:deleted",
    ]


async def test_deleted_carries_the_apps_own_report():
    seen: list[tuple[str, str, bytes]] = []

    def handler(request: httpx.Request) -> httpx.Response:
        seen.append((request.method, request.url.path, request.content))
        return httpx.Response(200, json={"state": "retiring"})

    api = MaturaAPI("https://m.test", "notes", "notes", "mts_x",
                    client=httpx.AsyncClient(transport=httpx.MockTransport(handler)))
    await api.placement_deleted("t1", {"conversations": 12})
    await api.binding_deleted("t1", "queue", {"jobs": 3})
    await api.binding_deleted("t1", "queue")  # no report: the body is what it was
    await api.placement_deleted("t1")
    import json as _json
    assert _json.loads(seen[0][2]) == {"report": {"counts": {"conversations": 12}}}
    assert _json.loads(seen[1][2]) == {"tenant": "t1", "report": {"counts": {"jobs": 3}}}
    assert _json.loads(seen[2][2]) == {"tenant": "t1"}
    assert seen[3][2] == b""
    await api.aclose()


def test_the_synchronous_client_sends_the_report_too():
    seen: list[bytes] = []

    def handler(request: httpx.Request) -> httpx.Response:
        seen.append(request.content)
        return httpx.Response(200, json={"state": "retiring"})

    api = SyncMaturaAPI("http://maturad", "notes", "id", "s", client=httpx.Client(transport=httpx.MockTransport(handler)))
    api.binding_deleted("t1", "queue", {"jobs": 3})
    import json as _json
    assert _json.loads(seen[0]) == {"tenant": "t1", "report": {"counts": {"jobs": 3}}}


T1, T2, T3, T4 = (f"0192b7a4-6000-7000-8000-00000000000{i}" for i in range(1, 5))
U1, U2, U3 = (f"0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d1{i}" for i in range(1, 4))


def _tenant(tid, status, version):
    return {"id": tid, "slug": "t-" + tid[-1], "name": "T", "kind": "company", "status": status,
            "data_mode_default": "shared", "version": version}


async def test_bootstrap_reads_pages_and_repairs(db):
    """After an expired cursor the index and a tenant's snapshot come in pages (three for the tenant), each applied, and
    what a snapshot cannot carry is repaired: a role deleted meanwhile (and its grant), a tenant that turned the app
    off, one being deleted and one purged, each hook run once even when the bootstrap is repeated."""
    engine, contract = db
    hooks = []
    for typ in ("matura.tenant_app.disabled", "matura.tenant.deleting", "matura.tenant.deleted"):
        contract.on(typ, lambda conn, e: hooks.append((e["type"], e["tenantid"])))
    seed = [{"id": "s1", "type": "matura.app.role.created", "data": {"object": "app_role", "version": 2,
                                                                    "app_role": {"name": "old", "permissions": []}}},
            {"id": "s2", "type": "matura.app.role.created", "data": {"object": "app_role", "version": 3,
                                                                    "app_role": {"name": "editor", "permissions": []}}},
            {"id": "g1", "type": "matura.grant.added", "data": {"object": "grant", "version": 11, "grant": {
                "id": "0192b7a4-7000-7000-8000-0000000000a1", "tenant_id": T1, "subject_type": "user",
                "subject_id": U1, "role": "old", "status": "active"}}}]
    seed += [{"id": f"t{i}", "type": "matura.tenant.created",
              "data": {"object": "tenant", "version": 10, "tenant": _tenant(tid, "active", 10)}}
             for i, tid in enumerate((T1, T2, T3, T4))]
    async with engine.begin() as c:
        for e in seed:
            await contract.apply(c, e)

    editor = {"name": "editor", "permissions": ["note.read"], "version": 3}

    def member(u, v):
        return {"tenant_id": T1, "user_id": u, "tenant_role": "member", "status": "active", "version": v}

    def user(u, v):
        return {"id": u, "status": "active", "version": v}

    pages = {
        ("", ""): {"cursor": "7", "as_of_version": 50, "roles": [editor], "tenants": [T1], "next_page": "i2"},
        ("", "i2"): {"cursor": "8", "as_of_version": 51, "roles": [editor], "tenants_left": [
            {"tenant": _tenant(T2, "active", 10), "app_status": "disabled", "app_version": 40},
            {"tenant": _tenant(T4, "deleting", 45), "app_status": "enabled", "app_version": 9}]},
        (T1, ""): {"cursor": "7", "tenant": _tenant(T1, "active", 10), "roles": [editor],
                   "memberships": [member(U1, 20), member(U2, 21)], "next_page": "p2"},
        (T1, "p2"): {"cursor": "7", "tenant": _tenant(T1, "active", 10), "roles": [editor],
                     "memberships": [member(U3, 22)], "users": [user(U1, 23)], "next_page": "p3"},
        (T1, "p3"): {"cursor": "7", "tenant": _tenant(T1, "active", 10), "roles": [editor],
                     "users": [user(U2, 24), user(U3, 25)]},
    }
    calls = []

    def handler(req: httpx.Request) -> httpx.Response:
        calls.append(str(req.url))
        page = pages.get((req.url.params.get("tenant", ""), req.url.params.get("page", "")))
        if page is None or req.url.params.get("limit") != "2":
            return httpx.Response(404, json={"detail": "not found"})
        return httpx.Response(200, json=page)

    sync = Sync(MaturaAPI("http://maturad", "notes", "notes", "s"), contract, engine.begin, snapshot_limit=2)
    sync.api._client = httpx.AsyncClient(transport=httpx.MockTransport(handler))
    for _ in range(2):
        assert await sync.bootstrap() == "7"
    assert any("page=p3" in c for c in calls)
    async with engine.connect() as c:
        roles = dict((await c.execute(text("SELECT name, status FROM matura_app_role"))).all())
        grants = dict((await c.execute(text("SELECT role, status FROM matura_role_grant"))).all())
        tenants = {str(r[0]).lower(): r[1] for r in await c.execute(text("SELECT id, status FROM matura_tenant"))}
        members = (await c.execute(text("SELECT count(*) FROM matura_membership"))).scalar()
        users = (await c.execute(text("SELECT count(*) FROM matura_user WHERE version > 0"))).scalar()
    assert roles == {"editor": "active", "old": "deleted"}
    assert grants == {"old": "revoked"}
    assert tenants == {T1: "active", T2: "active", T3: "deleted", T4: "deleting"}
    assert (members, users) == (3, 3)
    assert sorted(hooks) == sorted([("matura.tenant_app.disabled", T2), ("matura.tenant.deleting", T4),
                                    ("matura.tenant.deleted", T3)])


class Feed:
    """A change feed: a cursor is the number of events before it, and two events make a page."""

    def __init__(self, *events):
        self.events = list(events)
        self.floor = 0  # cursors below it have expired

    def sync(self, engine, contract):
        api = MaturaAPI("http://maturad", "notes", "notes", "s",
                        client=httpx.AsyncClient(transport=httpx.MockTransport(self.handle)))
        return Sync(api, contract, engine.begin)

    def handle(self, req: httpx.Request) -> httpx.Response:
        if req.url.path.endswith("/snapshot"):
            return httpx.Response(200, json={"cursor": str(len(self.events)), "tenants": [], "roles": []})
        start = int(req.url.params["cursor"])
        if start < self.floor:
            return httpx.Response(410, json={"detail": "cursor expired"})
        end = min(start + 2, len(self.events))
        return httpx.Response(200, json={"items": self.events[start:end], "next_cursor": str(end),
                                         "has_more": end < len(self.events)})


def tenant_event(n, tid, name, **changes):
    return {"id": f"evt_{n}", "type": "matura.tenant.updated", "tenantid": tid,
            "data": {"object": "tenant", "version": 100 + n,
                     "tenant": {**_tenant(tid, "active", 100 + n), "name": name, **changes}}}


async def test_a_failing_tenant_waits_alone(db):
    """A tenant whose hook fails waits, in order, and gets its events at the next run; an invalid event is skipped."""
    engine, contract = db
    feed = Feed(tenant_event(1, T1, "one"), tenant_event(2, T1, "bad"), tenant_event(3, T2, "x", slug=None),
                tenant_event(4, T2, "two"), tenant_event(5, T1, "three"))
    sync = feed.sync(engine, contract)
    broken, seen = [True], []

    async def hook(conn, event):
        name = event["data"]["tenant"]["name"]
        if broken[0] and name == "bad":
            await conn.execute(text("SELECT * FROM no_such_table"))  # aborts the transaction, but for the savepoint
        seen.append(name)

    contract.on("tenant", hook)
    async with engine.begin() as conn:
        await contract.save_cursor(conn, "0")

    async def state():
        async with engine.connect() as conn:
            streams = (await conn.execute(text("SELECT stream, cursor FROM matura_sync_cursor ORDER BY 1"))).all()
            names = (await conn.execute(text("SELECT name FROM matura_tenant ORDER BY id"))).scalars().all()
        return dict(tuple(r) for r in streams), names

    first = await sync.catch_up_report()
    assert (first.applied, list(first.skipped), list(first.blocked), first.ok) == (2, ["evt_3"], [T1], False)
    assert await state() == ({f"blocked:{T1}": "0", "changes": "5"}, ["one", "two"])
    assert await sync.catch_up() == 0  # it still fails, and nobody else waits
    assert await state() == ({f"blocked:{T1}": "0", "changes": "5"}, ["one", "two"])

    broken[0] = False
    feed.events.append(tenant_event(6, T1, "four"))
    report = await sync.catch_up_report()
    assert report.ok and report.applied == 3
    assert await state() == ({"changes": "6"}, ["four", "two"])
    assert seen == ["one", "two", "bad", "three", "four"]

    # what a tenant waits for has left the feed: a snapshot takes its place
    async with engine.begin() as conn:
        await contract.save_cursor(conn, "0", f"blocked:{T1}")
    feed.floor = 5
    assert (await sync.catch_up_report()).ok
    assert (await state())[0] == {"changes": "6"}


async def test_a_failure_that_concerns_everyone_stops_the_feed(db):
    engine, contract = db
    feed = Feed({"id": "evt_1", "type": "matura.app.role.updated", "data": {
        "object": "app_role", "version": 1, "app_role": {"name": "editor"}}})

    def hook(_conn, _event):
        raise LookupError("no")

    contract.on("app_role", hook)
    async with engine.begin() as conn:
        await contract.save_cursor(conn, "0")
    with pytest.raises(LookupError):
        await feed.sync(engine, contract).catch_up()
    async with engine.connect() as conn:
        assert await contract.cursor(conn) == "0"


def users_maturad(asks, members, *, other=False, old=False):
    """A maturad that answers ``users=``; ``old``: one that does not know it and refuses the whole snapshot."""
    def handler(req: httpx.Request) -> httpx.Response:
        q = dict(req.url.params)
        asks.append(q)
        tenant = {"id": str(uuid.uuid4()) if other else T.upper()}
        if "limit" not in q and old:
            return httpx.Response(422, json={"type": "urn:matura:problem:too-many-rows"})
        if "users" in q:
            asked = q["users"].split(",")
            assert len(asked) <= 100
            return httpx.Response(200, json={"tenant": tenant, "users": [{"id": u} for u in members if u in asked]})
        at = int(q.get("page", "0"))
        return httpx.Response(200, json={"tenant": tenant, "users": [{"id": u} for u in members[at:at + 50]],
                                         "next_page": str(at + 50) if at + 50 < len(members) else None})
    return httpx.MockTransport(handler)


@pytest.mark.parametrize("kind", ["async", "sync"])
async def test_snapshot_users(kind):
    async def ask(transport, users):
        if kind == "sync":
            return SyncMaturaAPI("http://m", "a", "a", "s", client=httpx.Client(transport=transport)).snapshot_users(
                T, users)
        return await MaturaAPI("http://m", "a", "a", "s",
                               client=httpx.AsyncClient(transport=transport)).snapshot_users(T, users)

    members = [str(uuid.uuid4()) for _ in range(250)]
    stranger = str(uuid.uuid4())
    asks = []
    rows = await ask(users_maturad(asks, members), [*members[:210], stranger])
    assert [r["id"] for r in rows] == members[:210]
    assert len(asks) == 3 and all(set(q) == {"tenant", "users"} for q in asks)
    assert await ask(users_maturad(asks, members), []) == [] and len(asks) == 3
    with pytest.raises(RoutingError):
        await ask(users_maturad([], members, other=True), members[:1])
    asks.clear()
    rows = await ask(users_maturad(asks, members, old=True), [members[60].upper(), members[3]])
    assert [r["id"] for r in rows] == [members[3], members[60]]
    assert len(asks) == 3, "the call that is not known, and pages until all are found"
