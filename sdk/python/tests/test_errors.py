# SPDX-License-Identifier: Apache-2.0
"""Typed errors, retries, Idempotency-Key and User-Agent of the API clients (:mod:`matura.errors`)."""

import asyncio
import tomllib
from datetime import UTC, datetime, timedelta
from email.utils import format_datetime
from pathlib import Path

import httpx
import pytest

import matura
from matura import MaturaAPI, MaturaAPIError, SyncMaturaAPI, TenantSuspended, errors, no_retry
from matura.placements import classify


@pytest.fixture
def waits(monkeypatch):
    """The waits asked for, without waiting."""
    seen: list[float] = []
    real = asyncio.sleep

    async def asleep(seconds):
        seen.append(seconds)
        await real(0)

    monkeypatch.setattr(errors.asyncio, "sleep", asleep)
    monkeypatch.setattr(errors.time, "sleep", seen.append)
    return seen


def answering(*answers):
    """Clients whose calls get the answers in turn (an exception is raised); the last one repeats."""
    seen: list[httpx.Request] = []

    def handler(request: httpx.Request) -> httpx.Response:
        seen.append(request)
        a = answers[min(len(seen), len(answers)) - 1]
        if isinstance(a, type) and issubclass(a, Exception):
            raise a("boom", request=request)
        status, headers, body = a
        return httpx.Response(status, headers=headers, json=body)

    return handler, seen


def clients(handler, **kw):
    transport = httpx.MockTransport(handler)
    return (MaturaAPI("http://maturad", "notes", "notes", "s", client=httpx.AsyncClient(transport=transport), **kw),
            SyncMaturaAPI("http://maturad", "notes", "notes", "s", client=httpx.Client(transport=transport), **kw))


async def call(sync, handler, name, *args, **kw):
    api = clients(handler, **kw)[1 if sync else 0]
    out = getattr(api, name)(*args)
    return out if sync else await out


OK = (200, {}, {"state": "ready", "allowed": True})
BUSY = (429, {"Retry-After": "1"}, {"type": "urn:matura:problem:rate-limited"})
BOTH = pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])


@BOTH
async def test_a_rate_limited_call_succeeds_on_the_second_try(sync, waits):
    handler, seen = answering(BUSY, OK)
    assert (await call(sync, handler, "placement", "t1"))["state"] == "ready"
    assert len(seen) == 2 and waits == [1.0]
    assert seen[0].headers["user-agent"] == f"matura-sdk-python/{matura.__version__}"
    assert "idempotency-key" not in seen[0].headers


@BOTH
async def test_a_suspended_tenant_is_not_asked_again(sync, waits):
    handler, seen = answering((409, {}, {"type": "urn:matura:problem:tenant-suspended", "detail": "no"}))
    with pytest.raises(MaturaAPIError) as e:
        await call(sync, handler, "credentials", "t1")
    assert (e.value.status, e.value.problem, e.value.detail) == (409, "tenant-suspended", "no")
    assert len(seen) == 1 and not waits
    assert isinstance(classify("t1", e.value)[0], TenantSuspended)


@BOTH
async def test_three_retries_with_growing_waits(sync, waits):
    handler, seen = answering((503, {}, {}))
    with pytest.raises(MaturaAPIError):
        await call(sync, handler, "placement", "t1")
    assert len(seen) == 4
    assert [0.1 * 2**i <= w <= 0.2 * 2**i for i, w in enumerate(waits)] == [True] * 3


@BOTH
async def test_one_idempotency_key_for_each_call(sync, waits):
    handler, seen = answering((502, {}, {}), (504, {}, {}), OK, OK)
    api = clients(handler)[1 if sync else 0]
    for _ in range(2):
        out = api.placement_ready("t1")
        if not sync:
            await out
    keys = [r.headers["idempotency-key"] for r in seen]
    assert keys[0] == keys[1] == keys[2] != keys[3] and len(keys[0]) <= 255


@BOTH
async def test_an_attempt_still_running_is_waited_for(sync, waits):
    running = (409, {"Retry-After": "5"}, {"type": "urn:matura:problem:idempotency-in-flight"})
    handler, seen = answering(running, OK)
    await call(sync, handler, "placement_ready", "t1")
    assert len(seen) == 2 and waits == [5.0]


@BOTH
@pytest.mark.parametrize("name,args", [
    ("credentials", ("t1",)), ("record_usage", ("t1", [{"id": "1", "meter": "runs", "quantity": 1}])),
    ("new_data_key", ("t1",)),
])
async def test_posts_that_repeat_harmlessly_carry_no_key(sync, waits, name, args):
    handler, seen = answering((503, {}, {}), (200, {}, {"results": [], "plaintext": "", "wrapped": ""}))
    await call(sync, handler, name, *args)
    assert len(seen) == 2 and not any("idempotency-key" in r.headers for r in seen)


@BOTH
async def test_failed_connections_are_retried_and_timeouts_are_not(sync, waits):
    handler, seen = answering(httpx.ConnectError, httpx.RemoteProtocolError, OK)
    await call(sync, handler, "placement", "t1")
    assert len(seen) == 3
    for failure in (httpx.ReadTimeout, httpx.ConnectTimeout):
        handler, seen = answering(failure)
        with pytest.raises(failure):
            await call(sync, handler, "placement", "t1")
        assert len(seen) == 1


@BOTH
async def test_retries_can_be_turned_off(sync, waits):
    handler, seen = answering(BUSY)
    with pytest.raises(MaturaAPIError):
        await call(sync, handler, "placement", "t1", retries=0)
    with no_retry(), pytest.raises(MaturaAPIError):
        await call(sync, handler, "placement", "t1")
    assert len(seen) == 2 and not waits


@BOTH
async def test_a_long_retry_after_is_given_to_the_caller(sync, waits):
    handler, seen = answering((429, {"Retry-After": "31"}, {}))
    with pytest.raises(MaturaAPIError) as e:
        await call(sync, handler, "placement", "t1")
    assert e.value.retry_after == 31 and len(seen) == 1 and not waits
    # all waits together are bounded too
    handler, seen = answering((429, {"Retry-After": "20"}, {}))
    with pytest.raises(MaturaAPIError):
        await call(sync, handler, "placement", "t1")
    assert len(seen) == 2


def test_retry_after_as_a_date():
    at = format_datetime(datetime.now(UTC) + timedelta(seconds=20), usegmt=True)
    assert 15 < errors._retry_after(at) <= 20
    assert errors._retry_after("Mon, 01 Jan 2001 00:00:00 GMT") == 0


def test_the_version_is_the_package_s():
    project = tomllib.loads((Path(__file__).parents[1] / "pyproject.toml").read_text())["project"]
    assert project["version"] == matura.__version__
