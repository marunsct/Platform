# SPDX-License-Identifier: Apache-2.0
"""The entitlement caches (:mod:`matura.entitlements`; the calls are in test_vectors.py)."""

import asyncio
import threading
import time

import httpx
import pytest

from matura import EntitlementCache, MaturaAPI, MaturaAPIError, SyncEntitlementCache, SyncMaturaAPI, Usage


class Plans:
    def __init__(self):
        self.calls: list[str] = []
        self.status = 200
        self.release: asyncio.Event | threading.Event | None = None
        self.version = 1

    def answer(self, request: httpx.Request) -> httpx.Response:
        tenant = request.url.path.split("/")[5]
        if self.status != 200:
            return httpx.Response(self.status, json={})
        return httpx.Response(200, json={"tenant_id": tenant, "plan": None, "features": {"export": True},
                                         "meters": [], "version": self.version})

    def cache(self, **kw) -> EntitlementCache:
        async def handler(request):
            self.calls.append(request.url.path.split("/")[5])
            if self.release is not None:
                await self.release.wait()
            return self.answer(request)

        client = httpx.AsyncClient(transport=httpx.MockTransport(handler))
        return EntitlementCache(MaturaAPI("http://maturad", "notes", "notes", "s", client=client), **kw)

    def sync_cache(self, **kw) -> SyncEntitlementCache:
        def handler(request):
            self.calls.append(request.url.path.split("/")[5])
            if self.release is not None:
                self.release.wait(5)
            return self.answer(request)

        client = httpx.Client(transport=httpx.MockTransport(handler))
        return SyncEntitlementCache(SyncMaturaAPI("http://maturad", "notes", "notes", "s", client=client), **kw)


class Clock:
    now = 1000.0

    def __call__(self):
        return self.now


async def test_stale_entitlements_are_served_at_once_with_one_refresh_and_a_back_off():
    plans, clock = Plans(), Clock()
    cache = plans.cache(clock=clock)
    assert await cache.has("t1", "export") and (await cache.get("t1")).version == 1
    assert plans.calls == ["t1"]
    clock.now += 31
    plans.release = asyncio.Event()  # maturad hangs
    started = time.monotonic()
    for _ in range(50):
        assert (await cache.get("t1")).version == 1
    assert time.monotonic() - started < 0.5
    await asyncio.sleep(0.01)
    assert len(plans.calls) == 2
    plans.status = 503
    plans.release.set()
    await asyncio.sleep(0.01)
    assert (await cache.get("t1")).version == 1 and cache.last_error("t1").status == 503
    await asyncio.sleep(0.01)
    assert len(plans.calls) == 2  # backing off, and the fetch made one request
    clock.now += 5
    plans.status, plans.version = 200, 2
    assert (await cache.get("t1")).version == 1
    await asyncio.sleep(0.01)
    assert (await cache.get("t1")).version == 2 and cache.last_error("t1") is None
    cache.forget("t1")
    plans.version = 3
    assert (await cache.get("t1")).version == 3


async def test_a_tenant_never_seen_waits_once_for_everyone():
    plans, clock = Plans(), Clock()
    plans.release = asyncio.Event()
    cache = plans.cache(clock=clock)
    first = asyncio.create_task(cache.get("t1"))
    others = [asyncio.create_task(cache.get("t1")) for _ in range(10)]
    await asyncio.sleep(0.01)
    first.cancel()  # does not fail the others
    plans.release.set()
    assert {e.version for e in await asyncio.gather(*others)} == {1} and plans.calls == ["t1"]
    plans.status = 503
    with pytest.raises(MaturaAPIError):
        await cache.get("t2")
    with pytest.raises(MaturaAPIError):  # at once, within the back-off
        await cache.get("t2")
    assert plans.calls == ["t1", "t2"] and not await cache.has("t2", "export")


async def test_the_cache_is_bounded():
    plans = Plans()
    cache = plans.cache(max_tenants=3)
    for t in ("a", "b", "c", "a", "d"):
        await cache.get(t)
    assert list(cache._entries) == ["c", "a", "d"]


def test_the_synchronous_cache():
    plans, clock = Plans(), Clock()
    cache = plans.sync_cache(clock=clock)
    assert cache.has("t1", "export") and plans.calls == ["t1"]
    clock.now += 31
    plans.release = threading.Event()
    started = time.monotonic()
    for _ in range(50):
        assert cache.get("t1").version == 1
    assert time.monotonic() - started < 0.5
    plans.version = 2
    plans.release.set()
    for _ in range(200):
        if cache.get("t1").version == 2:
            break
        time.sleep(0.01)
    assert cache.get("t1").version == 2 and plans.calls == ["t1", "t1"]
    plans.status = 503
    with pytest.raises(MaturaAPIError):
        cache.get("t2")
    assert not cache.has("t2", "export")


def test_a_naive_time_is_refused():
    from datetime import datetime

    from matura.entitlements import usage_body

    with pytest.raises(ValueError):
        usage_body(Usage("1", "runs", 1, datetime(2026, 11, 1)))
