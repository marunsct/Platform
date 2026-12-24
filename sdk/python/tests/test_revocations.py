# SPDX-License-Identifier: Apache-2.0
import asyncio
import threading
import time
from datetime import UTC, datetime

import httpx
import pytest

from matura import InvalidToken, Revocations, SyncMaturaAPI, Verifier
from matura.testing import FakeIssuer


def iso(t: float) -> str:
    return datetime.fromtimestamp(t, UTC).isoformat()


def test_revocations_stop_tokens():
    iss = FakeIssuer(audience="notes")
    revs = Revocations()
    v = Verifier(iss.issuer, "notes", jwks=iss.jwks, revocations=revs)
    old = int(time.time()) - 60
    token = iss.token("u1", tenant_id="t1", iat=old, sid="s1")
    v.verify(token)

    # another session's revocation, as a webhook event
    assert revs.apply({"type": "matura.revocation.created", "data": {"object": "revocation", "version": 3,
                       "revocation": {"id": "r1", "user_id": "u1", "tenant_id": None, "session_id": "s2",
                                      "not_before": iso(time.time()), "reason": "session_ended"}}})
    v.verify(token)

    revs.add({"id": "r2", "user_id": "u1", "tenant_id": "t1", "session_id": None, "not_before": iso(time.time())})
    with pytest.raises(InvalidToken, match="revoked"):
        v.verify(token)
    v.verify(iss.token("u1", tenant_id="t2", iat=old))  # another tenant
    v.verify(iss.token("u1", tenant_id="t1", iat=int(time.time()) + 10))  # issued after

    revs.add({"id": "r3", "user_id": "agent", "not_before": iso(time.time())})
    with pytest.raises(InvalidToken):
        v.verify(iss.token("u9", tenant_id="t1", iat=old, act={"sub": "agent", "kind": "agent"}))

    revs.add({"id": "r4", "user_id": "u7", "actor_id": "a2", "not_before": iso(time.time())})
    with pytest.raises(InvalidToken):
        v.verify(iss.token("u7", tenant_id="t1", iat=old, act={"sub": "a2"}))
    v.verify(iss.token("u7", tenant_id="t1", iat=old))
    v.verify(iss.token("u7", tenant_id="t1", iat=old, act={"sub": "a3"}))

    revs.add({"id": "old", "user_id": "x", "not_before": iso(time.time() - 3600)})
    assert len(revs) == 4
    assert not revs.apply({"type": "matura.user.updated", "data": {"object": "user", "user": {}}})


async def test_load_from_api():
    class API:
        async def revocations(self):
            return {"items": [{"id": "r1", "user_id": "u1", "tenant_id": None, "session_id": None,
                               "not_before": iso(time.time()), "reason": "requested"}]}

    revs = Revocations()
    await revs.load(API())
    assert len(revs) == 1 and revs.revoked({"sub": "u1", "iat": int(time.time()) - 5})


async def test_poll_until_cancelled():
    calls, errors = [], []
    third = asyncio.Event()

    class API:
        async def revocations(self):
            calls.append(1)
            if len(calls) == 1:
                raise RuntimeError("down")
            if len(calls) == 3:
                third.set()
            return {"items": [{"id": f"r{len(calls)}", "user_id": "u1", "not_before": iso(time.time())}]}

    revs = Revocations()
    task = asyncio.create_task(revs.poll(API(), 0.005, errors.append))
    await asyncio.wait_for(third.wait(), 5)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    assert len(errors) == 1 and str(errors[0]) == "down" and len(revs) >= 2


def test_a_synchronous_app_loads_and_polls():
    """No event loop anywhere: the set is filled by load_sync, then kept current by a thread."""
    calls, errors = [], []
    third = threading.Event()

    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/v1/apps/notes/revocations"
        calls.append(1)
        if len(calls) == 2:
            return httpx.Response(503)
        if len(calls) == 4:
            third.set()
        return httpx.Response(200, json={"window_seconds": 900, "items": [
            {"id": f"r{len(calls)}", "user_id": "u1", "not_before": iso(time.time())}]})

    api = SyncMaturaAPI("http://maturad", "notes", "notes", "s",
                        client=httpx.Client(transport=httpx.MockTransport(handler)))
    iss = FakeIssuer(audience="notes")
    revs = Revocations()
    v = Verifier(iss.issuer, "notes", jwks=iss.jwks, revocations=revs)
    token = iss.token("u1", iat=int(time.time()) - 5)
    v.verify(token)
    revs.load_sync(api)
    with pytest.raises(InvalidToken, match="revoked"):
        v.verify(token)

    stop = revs.poll_in_thread(api, 0.005, errors.append)
    assert third.wait(5)
    stop.set()
    assert len(errors) == 1 and len(revs) >= 2  # the 503 was not repeated within its round
    time.sleep(0.05)
    made = len(calls)
    time.sleep(0.05)
    assert len(calls) == made


def test_a_revocation_that_cannot_be_read_is_ignored():
    revs = Revocations()
    revs.add({"id": "r1", "user_id": "u1"}, {"id": "r2", "user_id": "u1", "not_before": "soon"})
    assert revs.apply({"type": "matura.revocation.created", "data": {"revocation": {"id": "r3", "user_id": "u1"}}})
    assert len(revs) == 0
