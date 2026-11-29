# SPDX-License-Identifier: Apache-2.0
import uuid

import httpx
from sqlalchemy import text

from matura import MaturaAPI, Sync, SyncMaturaAPI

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
