# SPDX-License-Identifier: Apache-2.0
"""A person's approval of what an agent wants to do (:mod:`matura.approvals`)."""

import asyncio
import json
import time

import httpx
import pytest

import matura.approvals
from matura import MaturaAPI, MaturaAPIError, SyncMaturaAPI, no_retry

ASK = {"id": "run-42", "person": "ana", "agent": "bot", "permission": "note.send", "summary": "Send the report"}


class Maturad:
    """Answers a read with the next of ``states`` (the last one repeats; a class is raised, a number is a status), and
    ``:use`` with ``use``."""

    def __init__(self, *states, use=(200, {"state": "used"})):
        self.states, self.used = list(states), use
        self.requests: list[httpx.Request] = []

    def answer(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        if request.url.path.endswith(":use"):
            return httpx.Response(self.used[0], json=self.used[1])
        if request.method == "POST":
            return httpx.Response(201, json={"id": "run-42", "state": "pending", "url": "https://m/portal/account?approval=1"})
        state = self.states.pop(0) if len(self.states) > 1 else self.states[0]
        if isinstance(state, type):
            raise state("no")
        if isinstance(state, int):
            return httpx.Response(state, json={"type": "urn:matura:problem:x"})
        return httpx.Response(200, json={"id": "run-42", "state": state})

    async def _async(self, request: httpx.Request) -> httpx.Response:
        return self.answer(request)

    def api(self) -> MaturaAPI:
        return MaturaAPI("http://maturad", "notes", "notes", "s", retries=0,
                         client=httpx.AsyncClient(transport=httpx.MockTransport(self._async)))

    def sync_api(self) -> SyncMaturaAPI:
        return SyncMaturaAPI("http://maturad", "notes", "notes", "s", retries=0,
                             client=httpx.Client(transport=httpx.MockTransport(self.answer)))

    def uses(self) -> int:
        return sum(r.url.path.endswith(":use") for r in self.requests)


@pytest.fixture(params=["async", "sync"])
def ask(request, monkeypatch):
    """Calls a method of either client."""
    monkeypatch.setattr(matura.approvals, "POLL", 0.01)

    async def call(maturad: Maturad, method: str, *args, **kw):
        if request.param == "async":
            return await getattr(maturad.api(), method)(*args, **kw)
        return getattr(maturad.sync_api(), method)(*args, **kw)

    return call


def unusable(state: str) -> tuple[int, dict]:
    return 409, {"type": "urn:matura:problem:approval-not-usable", "state": state}


async def test_the_calls(ask):
    m = Maturad("pending")
    assert (await ask(m, "request_approval", "t1", **ASK))["url"].endswith("approval=1")
    await ask(m, "request_approval", "t1", **ASK, expires_in=3600)
    assert (await ask(m, "get_approval", "t1", "run-42"))["state"] == "pending"
    await ask(m, "use_approval", "t1", "a/b")
    assert [(r.method, r.url.raw_path.decode()) for r in m.requests] == [
        ("POST", "/v1/apps/notes/tenants/t1/approvals"), ("POST", "/v1/apps/notes/tenants/t1/approvals"),
        ("GET", "/v1/apps/notes/tenants/t1/approvals/run-42"),
        ("POST", "/v1/apps/notes/tenants/t1/approvals/a%2Fb:use")]
    body = {"id": "run-42", "person_id": "ana", "agent_id": "bot", "permission": "note.send",
            "summary": "Send the report"}
    assert [json.loads(r.content) for r in m.requests[:2]] == [body, {**body, "expires_in": 3600}]
    assert m.requests[3].headers["idempotency-key"]  # a repeat after a broken connection is still the first use


async def test_approved_is_true_only_after_the_use(ask):
    m = Maturad("pending", "pending", "approved")
    assert await ask(m, "approved", "t1", "run-42") is True
    assert (len(m.requests), m.uses()) == (4, 1)


@pytest.mark.parametrize("state", ["refused", "expired", "used"])
async def test_no_other_answer_is_true(ask, state):
    m = Maturad("pending", state)
    assert await ask(m, "approved", "t1", "run-42") is False
    assert m.uses() == 0


async def test_an_approval_somebody_else_used(ask):
    assert await ask(Maturad("approved", use=unusable("used")), "approved", "t1", "run-42") is False
    with pytest.raises(MaturaAPIError):  # not known whether it was used: not true, and not false
        await ask(Maturad("approved", use=(500, {})), "approved", "t1", "run-42")


async def test_it_waits_while_maturad_is_away(ask):
    assert await ask(Maturad(503, httpx.ConnectError, 429, "approved"), "approved", "t1", "run-42") is True
    with pytest.raises(MaturaAPIError):
        await ask(Maturad(404), "approved", "t1", "run-42")


async def test_the_timeout(ask):
    m = Maturad("pending")
    assert await ask(m, "approved", "t1", "run-42", timeout=0.05) is False
    assert m.uses() == 0


async def test_the_event_wakes_it():
    m, decided = Maturad("pending", "pending", "approved"), asyncio.Event()  # the default wait of 2 seconds
    asyncio.get_running_loop().call_later(0.05, decided.set)
    began = time.monotonic()
    with no_retry():
        assert await m.api().approved("t1", "run-42", decided=decided) is True
    # looked up at once, and once: an event that stays set does not make it ask without a pause
    assert 1.9 < time.monotonic() - began < 4 and len(m.requests) == 4
