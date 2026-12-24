# SPDX-License-Identifier: Apache-2.0
"""The shared token and apply vectors (docs/contract/test-vectors.json) that every Matura SDK runs."""

import base64
import json
from datetime import UTC, datetime
from pathlib import Path

import httpx
import jwt.api_jwt
import pytest
from fastapi import FastAPI
from sqlalchemy import create_engine, text

from matura import (
    FieldCipher,
    FieldError,
    InvalidEvent,
    MaturaAPI,
    MaturaAPIError,
    Revocations,
    Sync,
    SyncFieldCipher,
    SyncMaturaAPI,
    Verifier,
)
from matura.contract import Contract, ddl
from matura.fastapi import MaturaFastAPI
from matura.tokens import InvalidToken

VECTORS = json.loads((Path(__file__).parents[3] / "docs/contract/test-vectors.json").read_text())


@pytest.fixture
def frozen(monkeypatch):
    now = VECTORS["tokens"]["now"]

    class Clock(datetime):
        @classmethod
        def now(cls, tz=None):
            return datetime.fromtimestamp(now, tz or UTC)

    monkeypatch.setattr(jwt.api_jwt, "datetime", Clock)


@pytest.mark.parametrize("case", VECTORS["tokens"]["cases"], ids=lambda c: c["name"])
def test_token_vectors(case, frozen):
    t = VECTORS["tokens"]
    v = Verifier(t["issuer"], t["audience"], jwks=t["jwks"])
    if not case["valid"]:
        with pytest.raises(InvalidToken):
            v.verify(case["token"])
        return
    p = v.verify(case["token"])
    want = case["principal"]
    assert p.user_id == want["user_id"]
    assert p.tenant_id == want["tenant_id"]
    assert p.tenant_slug == want["tenant_slug"]
    assert p.workspace_id == want["workspace_id"]
    assert list(p.tenant_roles) == want["tenant_roles"]
    assert list(p.roles) == want["roles"]
    assert list(p.permissions) == want["permissions"]
    assert p.email == want["email"]
    assert p.placement_mode == want["placement_mode"]
    assert p.kind == want["kind"]
    actor = want["actor"]
    assert (p.actor is None) if actor is None else (
        p.actor is not None and (p.actor.sub, p.actor.kind, p.actor.client_id) ==
        (actor["sub"], actor["kind"], actor["client_id"]))
    for perm, ok in want["has"].items():
        assert p.has(perm) is ok, perm


async def test_revocation_feed_vector(db, frozen):
    """A revocation the app only reads from the change feed (no webhook) must stop the token (contract §6, §7)."""
    t, r = VECTORS["tokens"], VECTORS["revocation"]
    token = next(c["token"] for c in t["cases"] if c["name"] == r["token"])
    revs = Revocations(now=lambda: t["now"])
    v = Verifier(t["issuer"], t["audience"], jwks=t["jwks"], revocations=revs)
    v.verify(token)

    def handler(req: httpx.Request) -> httpx.Response:
        assert req.url.path == "/v1/apps/notes/changes"
        return httpx.Response(200, json={"items": r["changes"], "next_cursor": "2", "has_more": False})

    engine, contract = db
    async with engine.begin() as conn:
        await contract.save_cursor(conn, "1")
    api = MaturaAPI("http://maturad", "notes", "notes", "s",
                    client=httpx.AsyncClient(transport=httpx.MockTransport(handler)))
    await Sync(api, contract, engine.begin, revocations=revs).catch_up()
    with pytest.raises(InvalidToken, match="revoked"):
        v.verify(token)


class _List:
    """An API whose list of revocations is ``answer``."""

    def __init__(self, answer):
        self.answer = answer

    async def revocations(self):
        return self.answer


@pytest.mark.parametrize("case", VECTORS["revocation"]["cases"], ids=lambda c: c["name"])
async def test_revocation_vectors(case, frozen):
    """What a set loaded from the list refuses: the skew, the window and tokens without iat (contract §2.2)."""
    t = VECTORS["tokens"]
    revs = Revocations(now=lambda: t["now"])
    await revs.load(_List(case["list"]))
    v = Verifier(t["issuer"], t["audience"], jwks=t["jwks"], revocations=revs)
    if case["valid"]:
        v.verify(case["token"])
        return
    with pytest.raises(InvalidToken):
        v.verify(case["token"])


async def test_perms_ref_vectors(frozen):
    """Tokens with perms_ref: what the principal and the permission check make of them."""
    t, r = VECTORS["tokens"], VECTORS["perms_ref"]

    def table(roles):
        return [p for role in roles for p in r["role_permissions"].get(role, [])]

    async def atable(roles):
        return table(roles)

    async def get(token, source):
        m = MaturaFastAPI(Verifier(t["issuer"], t["audience"], jwks=t["jwks"], role_permissions=source))
        app = FastAPI()

        @app.get("/notes")
        async def notes(p=m.require_permission("note.read")):
            return {"permissions": p.permissions, "ref": p.perms_ref}

        async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://app") as client:
            return await client.get("/notes", headers={"Authorization": "Bearer " + token})

    for case in r["cases"]:
        p = Verifier(t["issuer"], t["audience"], jwks=t["jwks"], role_permissions=table).verify(case["token"])
        assert (list(p.permissions), p.perms_ref) == (case["permissions"], None), case["name"]
        for source in (table, atable):
            answer = await get(case["token"], source)
            if case["permissions"]:
                assert answer.json() == {"permissions": case["permissions"], "ref": None}, case["name"]
            else:
                assert answer.status_code == 403, case["name"]

    token = r["cases"][0]["token"]
    answer = await get(token, None)
    assert (answer.status_code, answer.json()["detail"]) == (r["unconfigured"]["status"], r["unconfigured"]["detail"])

    def down(_roles):
        raise OSError("db.internal: connection refused")

    answer = await get(token, down)
    assert answer.status_code == 503 and answer.headers["retry-after"] and "db.internal" not in answer.text
    with pytest.raises(TypeError, match="averify"):
        Verifier(t["issuer"], t["audience"], jwks=t["jwks"], role_permissions=atable).verify(token)


@pytest.mark.parametrize("case", VECTORS["invalid_events"]["cases"], ids=lambda c: c["name"])
def test_invalid_event_vectors(case):
    with pytest.raises(InvalidEvent):
        Contract("postgresql").statements(case["event"])


async def test_apply_vectors():
    a = VECTORS["apply"]
    c = Contract("sqlite")
    with create_engine("sqlite://").begin() as conn:
        for stmt in ddl("sqlite"):
            conn.execute(text(stmt))
        applied = [await c.apply(conn, e) for e in a["events"]]
        assert applied == a["applied"]
        for table, want in a["rows"].items():
            cols = list(want[0])
            got = [dict(zip(cols, r, strict=True)) for r in conn.execute(text(
                f"SELECT {', '.join(cols)} FROM {table} ORDER BY {cols[0]}"))]
            for row in got:
                if "permissions" in row:
                    row["permissions"] = json.loads(row["permissions"])
                if "is_default" in row:
                    row["is_default"] = bool(row["is_default"])
            assert got == want, table


def _key_server(request: httpx.Request) -> httpx.Response:
    """maturad's data-key endpoints with the vectors' keys: it issues the first and unwraps any of them."""
    f = VECTORS["fields"]
    if request.url.path.endswith("/data-keys"):
        return httpx.Response(201, json={**f["keys"][0], "key_version": 1})
    assert request.url.path.endswith("/data-keys:unwrap")
    wrapped = json.loads(request.content)["wrapped"]
    plain = next((k["plaintext"] for k in f["keys"] if k["wrapped"] == wrapped), None)
    return httpx.Response(200, json={"plaintext": plain}) if plain else httpx.Response(422, json={})


def _apis(handler):
    app = VECTORS["fields"]["app"]
    return (MaturaAPI("http://maturad", app, app, "s", client=httpx.AsyncClient(transport=httpx.MockTransport(handler))),
            SyncMaturaAPI("http://maturad", app, app, "s",
                          client=httpx.Client(transport=httpx.MockTransport(handler))))


@pytest.mark.parametrize("case", VECTORS["fields"]["cases"], ids=lambda c: c["name"])
async def test_field_vectors(case):
    api, sync_api = _apis(_key_server)
    cipher, sync_cipher = FieldCipher(api), SyncFieldCipher(sync_api)
    args = (case["tenant"], case["value"], case["aad"])
    if not case["valid"]:
        with pytest.raises(FieldError):
            await cipher.decrypt(*args)
        with pytest.raises(FieldError):
            sync_cipher.decrypt(*args)
        return
    plain = base64.b64decode(case["plaintext"])
    assert await cipher.decrypt(*args) == plain
    assert sync_cipher.decrypt(*args) == plain
    # and what this SDK writes for the same place has the same form and opens again
    for sealed in (await cipher.encrypt(case["tenant"], plain, case["aad"]),
                   sync_cipher.encrypt(case["tenant"], plain, case["aad"])):
        prefix, wrapped, body = sealed.split(":")
        assert prefix == "mfe1" and "=" not in sealed
        assert wrapped == base64.urlsafe_b64encode(
            base64.b64decode(VECTORS["fields"]["keys"][0]["wrapped"])).decode().rstrip("=")
        assert len(body) == len(base64.urlsafe_b64encode(bytes(12 + len(plain) + 16)).decode().rstrip("="))
        assert await FieldCipher(api).decrypt(case["tenant"], sealed, case["aad"]) == plain


@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
@pytest.mark.parametrize("call", VECTORS["quota"]["calls"], ids=lambda c: c["name"])
async def test_quota_vectors(call, sync):
    def handler(request: httpx.Request) -> httpx.Response:
        want = call["request"]
        assert (request.method, request.url.path) == (want["method"], want["path"])
        assert (json.loads(request.content) if request.content else None) == want["body"]
        return httpx.Response(call["status"], json=call["response"])

    api = _apis(handler)[1 if sync else 0]
    tenant, op, args = VECTORS["quota"]["tenant"], call["call"], call["args"]
    if op == "entitlements":
        out = api.entitlements(tenant)
    elif op == "record_usage":
        out = api.record_usage(tenant, args["events"])
    else:
        out = api.consume_quota(tenant, args)
    if not sync:
        out = await out
    if op == "entitlements":
        want = call["response"]
        assert (out.tenant_id, out.version, dict(out.features), out.plan) == (
            want["tenant_id"], want["version"], want["features"], want["plan"])
        assert out.has("export") and not out.has("sso") and not out.has("unknown")
        assert [(m.meter, m.period, m.period_start, m.used, m.limit, m.hard) for m in out.meters] == [
            (m["meter"], m["period"], datetime.fromisoformat(m["period_start"]), m["used"], m["limit"], m["hard"])
            for m in want["meters"]]
    elif op == "record_usage":
        assert out == call["result"]
    else:
        assert {k: getattr(out, k) for k in call["result"]} == call["result"]


@pytest.mark.parametrize("case", VECTORS["problems"]["cases"], ids=lambda c: c["name"])
def test_problem_vectors(case):
    request = httpx.Request("GET", "http://maturad/v1/apps/notes/snapshot")
    e = MaturaAPIError(httpx.Response(case["status"], headers=case["headers"], content=case["body"].encode(),
                                      request=request))
    assert (e.status, e.problem, e.detail, e.retry_after) == (
        case["status"], case["problem"], case["detail"], case["retry_after"])
    assert isinstance(e, httpx.HTTPStatusError) and e.response.status_code == case["status"]
