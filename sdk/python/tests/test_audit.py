# SPDX-License-Identifier: Apache-2.0
"""The app's own actions in the audit log (:mod:`matura.audit`)."""

import asyncio
import json
import logging
import uuid
from datetime import UTC, datetime

import httpx
import pytest

import matura.audit
from matura import AuditEvent, AuditQueue, MaturaAPI, MaturaAPIError, SyncMaturaAPI

ANA = uuid.UUID("0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d01")


class Maturad:
    """Records what it is sent; answers from ``answers`` first, then 200."""

    def __init__(self, *answers):
        self.answers = list(answers)
        self.requests: list[httpx.Request] = []
        self.hold: asyncio.Event | None = None

    def answer(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        answer = self.answers.pop(0) if self.answers else None
        if isinstance(answer, type):
            raise answer("no")
        if answer:
            status, headers, body = answer
            return httpx.Response(status, headers=headers, json=body)
        return httpx.Response(200, json={"recorded": len(json.loads(request.content)["events"])})

    async def _async(self, request: httpx.Request) -> httpx.Response:
        if self.hold:
            await self.hold.wait()
        return self.answer(request)

    def api(self) -> MaturaAPI:
        client = httpx.AsyncClient(transport=httpx.MockTransport(self._async))
        return MaturaAPI("http://maturad", "notes", "notes", "s", client=client)

    def sync_api(self) -> SyncMaturaAPI:
        client = httpx.Client(transport=httpx.MockTransport(self.answer))
        return SyncMaturaAPI("http://maturad", "notes", "notes", "s", client=client)

    def ids(self) -> list[list[str]]:
        return [[e["id"] for e in json.loads(r.content)["events"]] for r in self.requests]

    def keys(self) -> list[str]:
        return [r.headers["idempotency-key"] for r in self.requests]


@pytest.fixture
def quick(monkeypatch):
    monkeypatch.setattr(matura.audit, "INTERVAL", 0.05)
    monkeypatch.setattr(matura.audit, "RETRY_WAITS", (0.02, 0.05))
    monkeypatch.setattr(matura.audit, "CLOSE_TIMEOUT", 0.3)


async def until(check):
    async with asyncio.timeout(5):
        while not check():
            await asyncio.sleep(0.005)


@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
async def test_the_call_sends_the_events_and_a_key_of_their_own(sync):
    maturad = Maturad()
    events = [AuditEvent("note.exported", id="run-1", summary="Exported é", person=ANA, agent="a1", outcome="refused",
                         time=datetime(2026, 12, 25, 10, tzinfo=UTC), data={"n": 12}),
              {"id": "run-2", "name": "note.read", "for": ANA}]

    async def call(tenant, events):
        if sync:
            return maturad.sync_api().record_audit(tenant, events)
        return await maturad.api().record_audit(tenant, events)

    assert await call("t1", events) == 2
    request = maturad.requests[0]
    assert (request.method, request.url.path) == ("POST", "/v1/apps/notes/tenants/t1/audit")
    assert json.loads(request.content) == {"events": [
        {"id": "run-1", "name": "note.exported", "summary": "Exported é", "for": str(ANA), "agent": "a1",
         "outcome": "refused", "time": "2026-12-25T10:00:00+00:00", "data": {"n": 12}},
        {"id": "run-2", "name": "note.read", "for": str(ANA)}]}
    await call("t1", events)
    await call("t2", events)  # the keys are the app's, for all its organisations
    await call("t1", events[:1])
    first, again, elsewhere, fewer = maturad.keys()
    assert first == again and len({first, elsewhere, fewer}) == 3 and len(first) == 64
    with pytest.raises(ValueError):
        await call("t1", [AuditEvent("a", id="1", time=datetime(2026, 12, 25))])
    with pytest.raises(ValueError):
        await call("t1", [AuditEvent("a", id="1", data={"n": float("nan")})])


async def test_the_queue_returns_at_once_and_sends_batches(quick):
    maturad = Maturad()
    maturad.hold = asyncio.Event()
    queue = AuditQueue(maturad.api())
    data = {"n": 1}
    for i in range(60):
        queue.add("t1", AuditEvent("note.read", id=str(i), data=data))
    data["n"] = 2
    queue.add("t2", {"name": "note.read"})
    assert maturad.requests == []
    maturad.hold.set()
    await until(lambda: len(maturad.requests) == 3)
    assert sorted(len(ids) for ids in maturad.ids()) == [1, 10, 50]
    assert [i for r, ids in zip(maturad.requests, maturad.ids(), strict=True) if "/t1/" in r.url.path for i in ids] == [
        str(i) for i in range(60)]
    events = [e for r in maturad.requests for e in json.loads(r.content)["events"]]
    assert {e["data"]["n"] for e in events if "data" in e} == {1}  # as it was when it was added
    assert all(datetime.fromisoformat(e["time"]).utcoffset() is not None for e in events)
    alone = next(e for r in maturad.requests if "/t2/" in r.url.path for e in json.loads(r.content)["events"])
    assert uuid.UUID(alone["id"])
    await queue.close()
    assert queue.dropped == 0


async def test_a_batch_is_sent_again_unchanged(quick):
    maturad = Maturad((503, {}, {}), httpx.ConnectError, httpx.ReadTimeout, (429, {"retry-after": "0"}, {}),
                      (409, {}, {"type": "urn:matura:problem:idempotency-in-flight"}), (500, {}, {}))
    queue = AuditQueue(maturad.api())
    queue.add("t1", AuditEvent("a", id="1"))
    await until(lambda: len(maturad.requests) == 1)
    queue.add("t1", AuditEvent("a", id="2"))  # goes with the next batch
    await until(lambda: len(maturad.requests) == 8)
    assert maturad.ids() == [["1"]] * 7 + [["2"]]
    assert len(set(maturad.keys()[:7])) == 1 and maturad.keys()[7] != maturad.keys()[0]
    assert len({r.content for r in maturad.requests[:7]}) == 1
    assert await queue.flush() and queue.dropped == 0


async def test_a_refused_event_goes_alone(quick, caplog):
    maturad = Maturad((422, {}, {"detail": "events[1].summary must be on one line", "event": 1}))
    queue = AuditQueue(maturad.api())
    for i in range(3):
        queue.add("t1", AuditEvent("a", id=f"id-{i}"))
    assert await queue.flush()
    assert maturad.ids() == [["id-0", "id-1", "id-2"], ["id-0", "id-2"]]
    assert queue.dropped == 1 and "id-1" in caplog.text and "one line" in caplog.text and "id-0" not in caplog.text
    # an answer that names no event is about the whole batch
    maturad.answers = [(409, {}, {"type": "urn:matura:problem:tenant-suspended", "detail": "the tenant is suspended"})]
    queue.add("t1", AuditEvent("a", id="4"))
    queue.add("t1", AuditEvent("a", id="5"))
    assert await queue.flush() and queue.dropped == 3 and len(maturad.requests) == 3
    # what cannot be written as JSON never throws at the caller
    queue.add("t1", AuditEvent("a", data={"n": object()}))
    queue.add("t1", {"id": "x", "nome": 1, "time": datetime(2026, 1, 1)})
    queue.add("", AuditEvent("a"))
    assert queue.dropped == 6 and len(maturad.requests) == 3


async def test_the_queue_does_not_grow_without_end(quick, caplog):
    maturad = Maturad(*[(503, {}, {})] * 1000)
    queue = AuditQueue(maturad.api())
    with caplog.at_level(logging.ERROR):
        for i in range(1005):
            queue.add("t1", AuditEvent("a", id=str(i)))
    assert queue.dropped == 5 and caplog.text.count("the queue is full") == 1
    assert await queue.flush() is False
    maturad.answers = []
    assert await queue.flush()
    assert [i for ids in maturad.ids()[-20:] for i in ids] == [str(i) for i in range(1000)]


async def test_close_sends_what_waits_and_gives_up_in_time(quick, caplog):
    maturad = Maturad((503, {}, {}))
    queue = AuditQueue(maturad.api())
    queue.add("t1", AuditEvent("a", id="1"))
    await queue.close()
    assert maturad.ids() == [["1"], ["1"]] and queue.dropped == 0
    queue.add("t1", AuditEvent("a", id="2"))
    assert queue.dropped == 1 and len(maturad.requests) == 2

    stuck = Maturad()
    stuck.hold = asyncio.Event()  # maturad does not answer
    queue = AuditQueue(stuck.api())
    queue.add("t1", AuditEvent("a", id="1"))
    async with asyncio.timeout(3):
        await queue.close()
    assert queue.dropped == 1 and "1 audit events could not be sent" in caplog.text


async def test_the_queue_takes_events_from_other_threads(quick):
    maturad = Maturad()
    queue = AuditQueue(maturad.api())
    await asyncio.to_thread(queue.add, "t1", AuditEvent("a", id="1"))
    await until(lambda: maturad.ids() == [["1"]])
    await queue.close()


def test_the_queue_needs_an_event_loop():
    with pytest.raises(RuntimeError, match=r"SyncMaturaAPI\.record_audit"):
        AuditQueue(Maturad().api()).add("t1", AuditEvent("a"))


async def test_the_call_raises_what_maturad_refuses():
    with pytest.raises(MaturaAPIError) as refused:
        await Maturad((422, {}, {"type": "urn:matura:problem:invalid", "detail": "events[0].name"})).api().record_audit(
            "t1", [{"id": "1", "name": "A"}])
    assert refused.value.problem == "invalid"
