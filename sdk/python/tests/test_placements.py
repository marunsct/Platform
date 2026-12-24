# SPDX-License-Identifier: Apache-2.0
"""The credential caches the tenant routers and cache helpers use, without a server."""

import asyncio
import threading
import time
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta

import httpx
import pytest

from matura import RoutingError, TenantNotReady
from matura.placements import CredentialCache, SyncCredentialCache

AWAY = httpx.ConnectError("away")
REFUSED = RoutingError("refused")


@dataclass
class Answer:
    password: str
    expires_at: datetime


class Source:
    """A maturad that answers as told, when told, and the cache that asks it, on a clock of its own."""

    def __init__(self, kind):
        self.asked, self.error, self.refused = 0, None, []
        self.gate = threading.Event()
        self.gate.set()
        self.now = 1000.0
        self.kind = kind
        self.during = None  # called while an answer is on its way
        cls, fetch = (CredentialCache, self.fetch) if kind == "async" else (SyncCredentialCache, self.fetch_sync)
        self.cache = cls(fetch, 60.0, refused=self.refused.append, clock=lambda: self.now)
        self.cache.PATIENCE = 0.2

    def answer(self, n):
        if self.during is not None:
            self.during()
        if self.error is not None:
            raise self.error
        return Answer(str(n), datetime.now(UTC) + timedelta(hours=24))

    async def fetch(self, tenant):
        self.asked += 1
        n = self.asked
        while not self.gate.is_set():
            await asyncio.sleep(0.005)
        return self.answer(n)

    def fetch_sync(self, tenant):
        self.asked += 1
        n = self.asked
        self.gate.wait(10)
        return self.answer(n)

    async def get(self):
        return await self.cache.get("a") if self.kind == "async" else await asyncio.to_thread(self.cache.get, "a")

    async def want(self, value, *, waits=False):
        started = time.monotonic()
        if isinstance(value, Exception):
            with pytest.raises(type(value)) as e:
                await self.get()
            assert e.value is value
        else:
            assert (await self.get()).password == str(value)
        assert (time.monotonic() - started >= 0.2) == waits

    async def landed(self):
        while self.cache._flights:
            await asyncio.sleep(0.005)


@pytest.fixture(params=["async", "sync"])
def source(request):
    s = Source(request.param)
    yield s
    s.gate.set()


async def test_credentials_are_held_renewed_and_outlive_an_outage(source):
    s = source
    await s.want(1)
    s.now += 44
    await s.want(1)
    assert s.asked == 1, "asked before it was due"
    # from three quarters of max_age on, beside the callers
    s.gate.clear()
    s.now += 2
    await s.want(1)
    await s.want(1)
    s.gate.set()
    await s.landed()
    await s.want(2)
    # older than max_age: waited for, though not for long
    s.now += 120
    await s.want(3)
    s.gate.clear()
    s.now += 120
    await s.want(3, waits=True)
    await s.want(3)
    # maturad stays away: no caller waits again, until the value is an hour old
    s.error = AWAY
    s.gate.set()
    await s.landed()
    asked = s.asked
    for _ in range(170):
        await s.want(3)
        await s.landed()
        s.now += 20
    assert s.asked > asked, "never asked again"
    s.now += 600
    await s.want(AWAY)
    await s.want(AWAY)
    s.error = None
    await s.want(s.asked + 1)
    assert s.refused == []


async def test_a_refusal_is_remembered_for_five_seconds(source):
    s = source
    await s.want(1)
    s.error = REFUSED
    s.now += 120
    await s.want(REFUSED)
    s.error = None
    s.now += 4
    await s.want(REFUSED)
    assert s.asked == 2 and s.refused == ["a"]
    s.now += 1
    await s.want(3)


async def test_an_answer_that_predates_an_event_is_not_used(source):
    s = source
    await s.want(1)
    s.cache.invalidate("a")

    def once():
        s.during = None
        s.cache.invalidate("a")

    s.during = once
    await s.want(3)
    s.cache.expire("a", "another")
    await s.want(3)
    s.cache.expire("a", "3")
    await s.want(4)
    s.during = lambda: s.cache.invalidate("a")
    s.cache.invalidate("a")
    with pytest.raises(TenantNotReady, match="changing"):
        await s.get()
    assert s.asked == 7, "3 attempts"


async def test_what_was_forgotten_is_not_given_to_a_caller_who_waits(source):
    s = source
    await s.want(1)
    s.gate.clear()
    s.now += 120
    waiting = asyncio.create_task(s.get())
    await asyncio.sleep(0.05)
    s.cache.invalidate("a")
    await asyncio.sleep(0.3)
    assert not waiting.done()
    s.gate.set()
    assert (await waiting).password == "3"


async def test_a_fetch_that_takes_too_long_counts_as_an_outage():
    s = Source("async")
    s.cache.FETCH_TIME = 0.1
    await s.want(1)
    s.gate.clear()
    s.now += 120
    await s.want(1)
    s.cache.invalidate("a")
    with pytest.raises(TimeoutError):
        await s.get()


def test_a_forked_process_does_not_wait_for_its_parents_fetch(monkeypatch):
    s = Source("sync")
    s.gate.clear()
    parent = threading.Thread(target=s.cache.get, args=("a",), daemon=True)
    parent.start()
    while not s.asked:
        time.sleep(0.005)
    s.cache._lock.acquire()  # by a thread that the child does not have
    monkeypatch.setattr("os.getpid", lambda: 1)
    s.gate = threading.Event()
    s.gate.set()
    assert s.cache.get("a").password == "2"
