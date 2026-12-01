# SPDX-License-Identifier: Apache-2.0
"""The contract tables in every tenant's storage (plan 24-contract), on a real PostgreSQL: each change reaches the
storage of its tenant and no other, one storage that cannot be written neither blocks the rest nor loses its changes,
and storage that is new or has moved gets a full copy."""

import asyncio
import socket
import uuid

import httpx
import pytest
from fake_matura import FakeMatura, admin_url
from fastapi import FastAPI
from sqlalchemy import create_engine, text
from sqlalchemy.pool import NullPool

from matura import Contract, MaturaAPI, RoutingError, sign
from matura.fastapi import tenant_webhook_router
from matura.tenantsync import TenantSync

pytestmark = pytest.mark.skipif(not admin_url(), reason="MATURA_TEST_DATABASE_URL is not set")

MODES = ("shared", "schema", "database")
TABLES = ("matura_tenant", "matura_workspace", "matura_membership", "matura_role_grant", "matura_user")


class Directory(FakeMatura):
    """FakeMatura with a directory per tenant, the change feed and snapshots."""

    def __init__(self):
        super().__init__()
        self.feed: list[dict] = []
        self.directory: dict[str, dict] = {}
        self.users: dict[str, dict] = {}
        self.version = 0
        self.pruned = 0
        self.disabled: set[str] = set()
        self.snapshot_override: dict[str, dict] = {}
        self.credentials_override: dict[str, dict] = {}
        self.no_placement: set[str] = set()  # the placement call fails for these

    def next(self) -> int:
        self.version += 1
        return self.version

    def emit(self, typ: str, obj: str, payload: dict, tenant: str | None = None) -> dict:
        v = payload.get("version") or self.next()
        payload["version"] = v
        n = len(self.feed) + 1
        e = {"id": f"evt_{self.app}_{n}", "sequence": str(n), "type": "matura." + typ,
             "data": {"object": obj, "version": v, obj: dict(payload)}}
        if tenant:
            e["tenantid"] = tenant
        self.feed.append(e)
        return e

    def tenant(self, mode: str, **kw) -> str:
        tid = super().tenant(mode, **kw)
        if tid not in self.directory:
            d = self.directory[tid] = {"workspaces": [], "memberships": [], "grants": []}
            d["tenant"] = {"id": tid, "slug": "s" + tid, "name": "N " + tid, "kind": "company", "status": "active",
                           "data_mode_default": mode, "version": self.next()}
            self.emit("tenant.created", "tenant", d["tenant"], tid)
            self.member(tid)
        return tid

    def member(self, tid: str, user: str | None = None) -> str:
        if user is None:
            user = str(uuid.uuid4())
            self.users[user] = {"id": user, "email": f"{user}@x.test", "kind": "human", "status": "active",
                                "version": self.next()}
            self.emit("user.created", "user", self.users[user])
        m = {"tenant_id": tid, "user_id": user, "tenant_role": "member", "status": "active", "version": self.next()}
        self.directory[tid]["memberships"].append(m)
        self.emit("membership.added", "membership", m, tid)
        return user

    def workspace(self, tid: str, name: str) -> dict:
        w = {"id": str(uuid.uuid4()), "tenant_id": tid, "name": name, "status": "active", "version": self.next()}
        self.directory[tid]["workspaces"].append(w)
        return self.emit("workspace.created", "workspace", w, tid)

    def rename_user(self, user: str, name: str) -> dict:
        self.users[user] = {**self.users[user], "display_name": name, "version": self.next()}
        return self.emit("user.updated", "user", self.users[user])

    def role(self, name: str) -> dict:
        return self.emit("app.role.created", "app_role", {"name": name, "permissions": ["x.read"],
                                                         "version": self.next()})

    def snapshot(self, tid: str | None) -> dict | None:
        head = len(self.feed)
        if tid is None:
            return {"cursor": str(head), "tenants": sorted(set(self.tenants) - self.disabled), "roles": []}
        if tid in self.disabled or tid not in self.tenants:
            return None
        d = self.directory[tid]
        return {"cursor": str(head), "tenant": d["tenant"], "workspaces": d["workspaces"],
                "memberships": d["memberships"], "grants": d["grants"],
                "users": [self.users[m["user_id"]] for m in d["memberships"]], "placement": None, "roles": [],
                **self.snapshot_override.get(tid, {})}

    def credentials(self, tid: str, migrate: bool = False) -> dict:
        return {**super().credentials(tid, migrate), **self.credentials_override.get(tid, {})}

    def handle(self, request: httpx.Request) -> httpx.Response:
        parts = request.url.path.split("/")
        if parts[4] == "placements" and parts[5] in self.no_placement:
            return httpx.Response(503, json={})
        if self.down or parts[4] not in ("snapshot", "changes"):
            return super().handle(request)
        if parts[4] == "snapshot":
            out = self.snapshot(request.url.params.get("tenant"))
            return httpx.Response(404, json={}) if out is None else httpx.Response(200, json=out)
        after, limit = int(request.url.params.get("cursor", "0")), 3  # small pages: a run takes several
        if after < self.pruned:
            return httpx.Response(410, json={"detail": "cursor expired"})
        items = self.feed[after:after + limit]
        return httpx.Response(200, json={"items": items, "next_cursor": str(after + len(items)),
                                         "has_more": after + limit < len(self.feed)})

    # --- looking into storage ----------------------------------------------------------------------------------------

    def sql(self, tid: str, statement: str, **params):
        c = super().credentials(tid, migrate=True)
        engine = create_engine(self.admin.set(database=c["database"], username=c["user"], password=c["password"]),
                               poolclass=NullPool)
        try:
            with engine.begin() as conn:
                if c.get("search_path"):
                    conn.execute(text("SELECT set_config('search_path', :p, true)"), {"p": c["search_path"]})
                r = conn.execute(text(statement), params)
                return [tuple(str(v) if isinstance(v, uuid.UUID) else v for v in row) for row in r] \
                    if r.returns_rows else []
        finally:
            engine.dispose()

    def migrate(self, tid: str) -> None:
        c = super().credentials(tid, migrate=True)
        engine = create_engine(self.admin.set(database=c["database"], username=c["user"], password=c["password"]),
                               poolclass=NullPool)
        with engine.begin() as conn:
            if c.get("search_path"):
                conn.execute(text("SELECT set_config('search_path', :p, true)"), {"p": c["search_path"]})
            Contract("postgresql").create_sync(conn, rls=c["mode"] == "shared")
        engine.dispose()
        self.tenants[tid]["state"] = "ready"

    def column(self, tid: str, table: str, column: str) -> set:
        return {r[0] for r in self.sql(tid, f"SELECT {column} FROM {table}")}

    def members(self, tid: str) -> set[str]:
        return {m["user_id"] for m in self.directory[tid]["memberships"]}


@pytest.fixture
def world():
    fake = Directory()
    try:
        tenants = {m: [fake.tenant(m), fake.tenant(m)] for m in MODES}
        for tid in fake.tenants:
            fake.migrate(tid)
        yield fake, tenants
    finally:
        fake.drop()


def synced(fake, contract=None, **options) -> TenantSync:
    api = MaturaAPI("http://matura", fake.app, fake.app, "s",
                    client=httpx.AsyncClient(transport=httpx.MockTransport(fake.handle)))
    return TenantSync(api, contract or Contract("postgresql"), **options)


def isolated(fake, tenants) -> None:
    """Every storage holds its own tenants' rows, with their members' profiles, and nobody else's."""
    shared = tenants["shared"]
    for mine in [shared, *[[t] for m in ("schema", "database") for t in tenants[m]]]:
        t = mine[0]
        assert fake.column(t, "matura_tenant", "id") == set(mine)
        assert fake.column(t, "matura_membership", "tenant_id") == set(mine)
        assert fake.column(t, "matura_workspace", "tenant_id") <= set(mine)
        users = set().union(*(fake.members(x) for x in mine))
        assert fake.column(t, "matura_user", "id") == users
        assert {r[0] for r in fake.sql(t, "SELECT email FROM matura_user")} == {f"{u}@x.test" for u in users}


def everyone(tenants):
    return [t for m in MODES for t in tenants[m]]


async def test_every_tenant_gets_its_own_rows_and_no_others(world):
    fake, tenants = world
    seen = []
    contract = Contract("postgresql")
    contract.on("membership", lambda conn, e: seen.append(e.get("id")))
    sync = synced(fake, contract)
    first = await sync.catch_up()
    assert first.ok and not first.waiting and first.copied == sorted(everyone(tenants)), first
    isolated(fake, tenants)

    # changes after the copy come from the feed: an event of one tenant, one of a user in two, and one of the app
    added = {t: fake.member(t) for t in everyone(tenants)}
    both = fake.members(tenants["database"][0]).pop()
    fake.member(tenants["schema"][0], both)
    fake.rename_user(both, "In two")
    for t in everyone(tenants):
        fake.workspace(t, "w of " + t)
    fake.role("editor")
    seen.clear()
    report = await sync.catch_up()
    assert report.ok and not report.waiting and not report.copied, report
    isolated(fake, tenants)
    for t in everyone(tenants):
        assert added[t] in fake.column(t, "matura_user", "id")
        assert "w of " + t in fake.column(t, "matura_workspace", "name")
        assert fake.column(t, "matura_app_role", "name") == {"editor"}
    for t in (tenants["database"][0], tenants["schema"][0]):
        assert ("In two",) in fake.sql(t, "SELECT display_name FROM matura_user WHERE id = :u", u=both)
    assert fake.column(tenants["database"][1], "matura_user", "display_name") == {None}
    assert len([i for i in seen if i]) == 7, "each membership event runs the hook once, in its tenant's storage"
    again = await sync.catch_up()
    assert again.applied == 0 and again.ok


async def test_a_member_who_was_known_before_arrives_with_their_profile(world):
    fake, tenants = world
    sync = synced(fake)
    await sync.catch_up()
    old = fake.members(tenants["database"][0]).pop()
    fake.rename_user(old, "Known")
    await sync.catch_up()  # that change is now behind every storage
    fake.member(tenants["database"][1], old)
    assert (await sync.catch_up()).ok
    assert fake.sql(tenants["database"][1], "SELECT email, display_name FROM matura_user WHERE id = :u", u=old) == [
        (f"{old}@x.test", "Known")]


async def test_a_storage_that_cannot_be_written_neither_blocks_nor_loses(world):
    fake, tenants = world
    ran: list[str] = []
    contract = Contract("postgresql")
    contract.on("matura.workspace.created", lambda conn, e: ran.append(e["data"]["workspace"]["name"]))
    sync = synced(fake, contract, retry_after=0)
    await sync.catch_up()
    unreachable, suspended = tenants["database"][0], tenants["schema"][0]
    fake.credentials_override[unreachable] = {"port": 1}
    fake.tenants[suspended]["suspended"] = True
    unready = fake.tenant("database")  # provisioned, not migrated yet
    sync._credentials.clear()
    for round_ in ("one", "two"):
        for t in [*everyone(tenants), unready]:
            fake.workspace(t, f"{round_} {t}")
        report = await sync.catch_up()
        assert unreachable in report.failed, report
        assert "tenant-suspended" in report.waiting[suspended]
        assert "migrate" in report.waiting[unready]
        for t in everyone(tenants):
            there = fake.column(t, "matura_workspace", "name")
            assert (f"{round_} {t}" in there) == (t not in (unreachable, suspended)), (t, there)

    fake.credentials_override.clear()
    fake.tenants[suspended]["suspended"] = False
    fake.migrate(unready)
    ran.clear()
    report = await sync.catch_up()
    assert report.ok and not report.waiting and report.copied == [unready], report
    for t in (unreachable, suspended):
        assert {f"one {t}", f"two {t}"} <= fake.column(t, "matura_workspace", "name")
        # replayed from the feed, not just copied: the app's hooks saw every change it had not had
        assert {f"one {t}", f"two {t}"} <= set(ran)
    assert {f"one {unready}", f"two {unready}"} <= fake.column(unready, "matura_workspace", "name")
    assert not [n for n in ran if n.split()[1] not in (unreachable, suspended, unready)], "others saw them once"


async def test_a_failing_hook_holds_back_only_its_tenant(world):
    fake, tenants = world
    bad, good = tenants["shared"]
    broken = {bad}

    def hook(conn, e):
        if e["data"]["workspace"]["tenant_id"] in broken:
            raise ValueError("the app's hook fails")

    contract = Contract("postgresql")
    contract.on("matura.workspace.created", hook)
    sync = synced(fake, contract)
    await sync.catch_up()
    for n in range(4):
        fake.workspace(bad, f"bad {n}")
        fake.workspace(good, f"good {n}")
        fake.workspace(tenants["database"][0], f"other {n}")
    report = await sync.catch_up()
    assert bad in report.failed and good not in report.failed, report
    names = fake.column(good, "matura_workspace", "name")
    assert {f"good {n}" for n in range(4)} <= names and not {f"bad {n}" for n in range(4)} & names
    assert {f"other {n}" for n in range(4)} <= fake.column(tenants["database"][0], "matura_workspace", "name")
    broken.clear()
    report = await sync.catch_up()
    assert report.ok and report.applied == 4, report
    assert {f"bad {n}" for n in range(4)} <= fake.column(bad, "matura_workspace", "name")


async def test_a_shared_tenant_that_cannot_be_located_misses_nothing(world):
    fake, tenants = world
    sync = synced(fake)
    await sync.catch_up()
    lost, found = tenants["shared"]
    fake.no_placement.add(lost)
    fake.workspace(lost, "meanwhile")
    fake.workspace(found, "other")
    report = await sync.catch_up()
    assert lost in report.failed, report
    assert "other" in fake.column(found, "matura_workspace", "name")
    fake.no_placement.clear()
    report = await sync.catch_up()
    assert report.ok, report
    assert "meanwhile" in fake.column(lost, "matura_workspace", "name")


async def test_a_tenant_deleted_before_it_had_storage_holds_nothing_back(world):
    fake, tenants = world
    sync = synced(fake)
    await sync.catch_up()
    gone = fake.tenant("shared", state="retiring")
    fake.tenants[gone]["database"] = None
    fake.workspace(tenants["shared"][0], "after")
    report = await sync.catch_up()
    assert report.ok and report.retiring == [gone], report
    cursor = fake.column(tenants["shared"][0], "matura_sync_cursor", "cursor")
    assert str(len(fake.feed)) in cursor


async def test_new_moved_and_expired_storage_get_a_full_copy(world):
    fake, tenants = world
    sync = synced(fake)
    await sync.catch_up()
    new = fake.tenant("database", state="requested")
    shared_new = fake.tenant("shared", state="requested")
    report = await sync.catch_up()
    assert report.waiting[new] == "placement requested" and not report.copied, report
    assert shared_new not in fake.column(tenants["shared"][0], "matura_tenant", "id")
    fake.tenants[new]["state"] = fake.tenants[shared_new]["state"] = "provisioned"
    fake.migrate(new)
    fake.migrate(shared_new)
    report = await sync.catch_up()
    assert report.copied == sorted([new, shared_new]), report
    assert fake.column(new, "matura_membership", "user_id") == fake.members(new)
    assert shared_new in fake.column(tenants["shared"][0], "matura_tenant", "id")

    # moved to an empty database: copied again, although no event says so
    moved = tenants["database"][0]
    fake.tenants[moved]["database"] = fake.app + "_moved"
    fake._database(fake.app + "_moved", fake.tenants[moved]["user"])
    fake.migrate(moved)
    report = await sync.catch_up()
    assert report.copied == [moved], report
    assert fake.column(moved, "matura_membership", "user_id") == fake.members(moved)
    # moved with its data: the copy note names the old place
    fake.sql(moved, "UPDATE matura_sync_cursor SET cursor = 'elsewhere' WHERE stream = :s", s="copy:" + moved)
    assert (await sync.catch_up()).copied == [moved]

    # a place in the feed older than what the feed keeps
    behind = tenants["schema"][1]
    fake.workspace(behind, "missed")
    fake.feed[-1]["data"]["workspace"]["name"] = "gone from the feed"
    fake.pruned = len(fake.feed)
    report = await sync.catch_up()
    assert report.ok and behind in report.copied, report
    assert "missed" in fake.column(behind, "matura_workspace", "name")


async def test_enabled_again_is_copied(world):
    fake, tenants = world
    sync = synced(fake)
    await sync.catch_up()
    t = tenants["database"][0]
    fake.workspace(t, "while disabled")
    fake.feed.pop()  # the feed does not carry a disabled tenant's changes
    fake.emit("tenant_app.enabled", "tenant_app", {"tenant_id": t, "status": "enabled"}, t)
    report = await sync.catch_up()
    assert report.copied == [t], report
    assert "while disabled" in fake.column(t, "matura_workspace", "name")


async def test_rows_never_cross_tenants(world):
    fake, tenants = world
    sync = synced(fake)
    await sync.catch_up()
    one, two = tenants["database"]
    forged = fake.workspace(one, "forged")
    fake.feed.pop()
    with pytest.raises(RoutingError):
        await sync.apply({**forged, "tenantid": two})
    nameless = {"id": "evt_x", "type": "matura.workspace.created",
                "data": {"object": "workspace", "version": 1, "workspace": {"id": str(uuid.uuid4()), "name": "n"}}}
    with pytest.raises(RoutingError):
        await sync.apply(nameless)

    # maturad answers one tenant's credentials call with another's storage
    fake.credentials_override[one] = {k: v for k, v in FakeMatura.credentials(fake, two, True).items()}
    fake.workspace(one, "crossed")
    sync._credentials.clear()
    report = await sync.catch_up()
    assert one in report.failed, report
    assert "crossed" not in fake.column(two, "matura_workspace", "name")
    fake.credentials_override.clear()

    # a snapshot that holds another tenant's rows is not written
    fake.snapshot_override[one] = {"memberships": fake.directory[two]["memberships"]}
    report = await sync.refresh(one)
    assert one in report.failed and not report.copied, report
    fake.snapshot_override.clear()
    isolated(fake, tenants)


async def test_app_managed_storage_given_to_two_tenants_is_refused(world):
    fake, tenants = world
    one, two = tenants["database"]
    for t in (one, two):
        fake.tenants[t]["manager"] = "app"

    def url_of(tid):
        c = FakeMatura.credentials(fake, tid, True)
        url = fake.admin.set(drivername="postgresql+asyncpg", database=c["database"], username=c["user"],
                             password=c["password"])
        return url.difference_update_query(["sslmode"])  # the admin URL's libpq setting, which asyncpg refuses

    sync = synced(fake, app_managed=lambda p: url_of(one))
    report = await sync.catch_up()
    assert {one, two} <= set(report.failed), report
    assert fake.column(one, "matura_tenant", "id") == set()
    # one at a time (webhooks resolve one tenant): the storage's own rows give it away
    ok = synced(fake, app_managed=lambda p: url_of(p["tenant_id"]))
    assert (await ok.catch_up()).ok
    event = fake.workspace(two, "wrong place")
    report = await sync.apply(event)
    assert two in report.failed, report
    assert "wrong place" not in fake.column(one, "matura_workspace", "name")
    assert (await ok.apply(event)).applied == 1


async def test_webhooks_are_answered_and_the_feed_makes_up(world):
    fake, tenants = world
    sync = synced(fake, webhook_timeout=2.0, retry_after=60)
    await sync.catch_up()
    down, up = tenants["database"]
    silent = socket.socket()  # accepts connections and never answers
    silent.bind(("127.0.0.1", 0))
    silent.listen(8)
    fake.credentials_override[down] = {"port": silent.getsockname()[1]}
    sync._credentials.clear()
    events = []
    app = FastAPI()
    app.include_router(tenant_webhook_router("whsec_t", sync, after_response=events.append))
    client = httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://app")

    async def send(e):
        import json

        body = json.dumps(e).encode()
        return await client.post("/matura/events", content=body, headers={"matura-signature": sign("whsec_t", body)})

    try:
        loop = asyncio.get_running_loop()
        first, second = fake.workspace(down, "late one"), fake.workspace(down, "late two")
        started = loop.time()
        assert (await send(first)).status_code == 204
        assert loop.time() - started < 4, "answered within Matura's patience"
        started = loop.time()
        assert (await send(second)).status_code == 204
        assert loop.time() - started < 1, "a storage that just failed is not waited for again"
        other = fake.workspace(up, "now")
        assert (await send(other)).status_code == 204
        assert "now" in fake.column(up, "matura_workspace", "name")
        role = fake.role("viewer")
        assert (await send(role)).status_code == 204
        for t in everyone(tenants):
            if t != down:
                assert fake.column(t, "matura_app_role", "name") == {"viewer"}
        assert (await send({**other, "tenantid": down})).status_code == 400
        assert (await client.post("/matura/events", content=b"{}", headers={"matura-signature": "t=1,v1=00"})
                ).status_code == 401
        assert [e["id"] for e in events] == [first["id"], second["id"], other["id"], role["id"]]
        assert "late one" not in fake.column(down, "matura_workspace", "name")
    finally:
        silent.close()
        await client.aclose()
    fake.credentials_override.clear()
    sync._credentials.clear()
    report = await sync.catch_up()
    assert report.ok and not report.waiting, report
    assert {"late one", "late two"} <= fake.column(down, "matura_workspace", "name")
    assert fake.column(down, "matura_app_role", "name") == {"viewer"}
    isolated(fake, tenants)


async def test_a_suspended_shared_tenant_is_still_told(world):
    fake, tenants = world
    sync = synced(fake)
    await sync.catch_up()
    t = tenants["shared"][0]
    fake.tenants[t]["suspended"] = True
    fake.directory[t]["tenant"] = {**fake.directory[t]["tenant"], "status": "suspended", "version": fake.next()}
    fake.emit("tenant.suspended", "tenant", fake.directory[t]["tenant"], t)
    report = await sync.catch_up()
    assert report.ok, report
    assert fake.sql(t, "SELECT status FROM matura_tenant WHERE id = :t", t=t) == [("suspended",)]


async def test_a_retiring_tenant_is_reported_until_confirmed(world):
    fake, tenants = world
    sync = synced(fake)
    await sync.catch_up()
    t = tenants["database"][0]
    fake.tenants[t]["state"] = "retiring"
    for _ in range(2):
        assert (await sync.catch_up()).retiring == [t]
    fake.tenants[t]["state"] = "deleted"
    assert (await sync.catch_up()).retiring == []


async def test_catch_up_prunes_every_storage_s_inbox(world):
    fake, tenants = world
    sync = synced(fake)
    await sync.catch_up()
    homes = [tenants["shared"][0], *tenants["schema"], *tenants["database"]]

    def age(event_id: str, days: int) -> None:
        for t in homes:
            fake.sql(t, "INSERT INTO matura_inbox (event_id, received_at) VALUES (:i, now() - make_interval(days => :d))",
                     i=event_id, d=days)

    age("old", 8)
    age("fresh", 6)
    sync._pruned = None  # an hour has passed
    assert (await sync.catch_up()).ok
    for t in homes:
        ids = fake.column(t, "matura_inbox", "event_id")
        assert "fresh" in ids and "old" not in ids
    age("older", 8)
    await sync.catch_up()
    assert "older" in fake.column(homes[0], "matura_inbox", "event_id")  # not again within the hour
