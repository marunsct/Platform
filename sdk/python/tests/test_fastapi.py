# SPDX-License-Identifier: Apache-2.0
import time
import uuid

import httpx
import pytest
from fastapi import Depends, FastAPI, HTTPException, Request
from sqlalchemy import text

from matura import Verifier
from matura.fastapi import MaturaFastAPI, _limited_body, tenant_webhook_router, webhook_router
from matura.testing import FakeIssuer, signed_event


async def test_permissions_and_webhooks(db):
    engine, contract = db
    iss = FakeIssuer(audience="agentcanvas")
    m = MaturaFastAPI(Verifier(iss.issuer, "agentcanvas", jwks=iss.jwks))
    app = FastAPI()

    @app.post("/workflows")
    async def create(p=m.require_permission("workflow.write")):
        return {"tenant": p.tenant_id}

    app.include_router(webhook_router("whsec_1", contract, engine.begin))
    t = str(uuid.uuid4())
    async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://app") as client:
        assert (await client.post("/workflows")).status_code == 401
        r = await client.post("/workflows", headers={"Authorization": "Bearer " + iss.token(tenant_id=t, perms=["workflow.read"])})
        assert r.status_code == 403 and "workflow.write" in r.json()["detail"]
        r = await client.post("/workflows", headers={"Authorization": "Bearer " + iss.token(tenant_id=t, perms=["workflow.write"])})
        assert r.status_code == 200 and r.json() == {"tenant": t}

        event = {"id": "evt_1", "type": "matura.tenant.created",
                 "data": {"object": "tenant", "version": 3, "tenant": {"id": t, "slug": "acme", "name": "Acme",
                                                                        "kind": "company", "status": "active"}}}
        body, headers = signed_event("whsec_1", event)
        forged = {**headers, "Matura-Signature": "t=1,v1=00"}
        assert (await client.post("/matura/events", content=body, headers=forged)).status_code == 401
        now = str(int(time.time())).encode()
        for hostile in (b"t=" + now + b",v1=\xe9", b"t=\xb2,v1=00", b"t=" + b"9" * 400 + b",v1=00"):
            r = await client.post("/matura/events", content=body, headers={"Matura-Signature": hostile})
            assert r.status_code == 401, hostile
        assert (await client.post("/matura/events", content=body, headers=headers)).status_code == 204
        assert (await client.post("/matura/events", content=body, headers=headers)).status_code == 204
    async with engine.connect() as c:
        assert (await c.execute(text("SELECT name FROM matura_tenant"))).scalars().all() == ["Acme"]


@pytest.mark.parametrize("router", [webhook_router, None], ids=["one database", "per tenant"])
async def test_a_webhook_body_over_the_limit_is_refused_before_its_signature(router, monkeypatch):
    def not_reached(*a, **kw):
        raise AssertionError("the signature of an oversized body was computed")

    monkeypatch.setattr("matura.fastapi.verify", not_reached)
    build = (lambda **kw: router("s", None, None, **kw)) if router else (
        lambda **kw: tenant_webhook_router("s", None, **kw))
    app = FastAPI()
    app.include_router(build())
    app.include_router(build(path="/small", max_bytes=10))
    sent = []

    async def chunks():  # no Content-Length: the body is counted as it arrives
        for i in range(64):
            sent.append(i)
            yield b"x" * (1 << 16)

    headers = {"Matura-Signature": "t=1,v1=00"}
    async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://app") as client:
        r = await client.post("/matura/events", content=b"x" * (2 << 20), headers=headers)
        assert r.status_code == 413
        assert (await client.post("/small", content=b"x" * 11, headers=headers)).status_code == 413
        assert (await client.post("/matura/events", content=chunks(), headers=headers)).status_code == 413


async def test_the_body_limit_stops_reading_and_accepts_the_limit():
    reads = []

    async def receive():
        reads.append(1)
        return {"type": "http.request", "body": b"x" * 4, "more_body": len(reads) < 100}

    def request(headers=()):
        return Request({"type": "http", "method": "POST", "headers": list(headers)}, receive)

    with pytest.raises(HTTPException) as refused:
        await _limited_body(request(), 10)
    assert refused.value.status_code == 413 and len(reads) == 3, "read no further than the limit"
    reads.clear()
    with pytest.raises(HTTPException):
        await _limited_body(request([(b"content-length", b"11")]), 10)
    assert not reads, "a declared length over the limit is refused unread"
    reads.extend([1] * 99)  # the next message is the last
    assert await _limited_body(request(), 4) == b"xxxx"


async def test_a_signed_event_of_ordinary_size_still_arrives(db):
    engine, contract = db
    app = FastAPI()
    app.include_router(webhook_router("whsec_1", contract, engine.begin))
    event = {"id": "evt_big", "type": "matura.tenant.created",
             "data": {"object": "tenant", "version": 1,
                      "tenant": {"id": str(uuid.uuid4()), "slug": "acme", "name": "A" * 200_000, "kind": "company",
                                 "status": "active"}}}
    body, headers = signed_event("whsec_1", event)
    async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://app") as client:
        assert (await client.post("/matura/events", content=body, headers=headers)).status_code == 204


async def test_keys_unavailable_answers_503():
    iss = FakeIssuer(audience="agentcanvas")
    v = Verifier(iss.issuer, "agentcanvas", jwks_url="http://127.0.0.1:1/certs", jwks_timeout=1)
    m = MaturaFastAPI(v)
    app = FastAPI()

    @app.get("/me")
    async def me(p=Depends(m.principal)):
        return {}

    async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://app") as client:
        r = await client.get("/me", headers={"Authorization": "Bearer " + iss.token()})
    assert r.status_code == 503 and r.headers["retry-after"] == "10"
    assert "www-authenticate" not in r.headers and "127.0.0.1" not in r.text
