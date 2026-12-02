# SPDX-License-Identifier: Apache-2.0
"""The data-key cache of :mod:`matura.fields` (the wire format is in test_vectors.py)."""

import asyncio
import base64
import json
import os
import threading
import time

import httpx
import pytest

from matura import (
    FieldCipher,
    FieldError,
    MaturaAPI,
    MaturaAPIError,
    SyncFieldCipher,
    SyncMaturaAPI,
    TenantKeyDestroyed,
    TenantKeyUnavailable,
)

B64 = lambda b: base64.b64encode(b).decode()  # noqa: E731


class Keys:
    """maturad's data-key endpoints: it remembers what it sealed, per tenant."""

    def __init__(self):
        self.sealed: dict[tuple[str, str], bytes] = {}
        self.issued = self.opened = 0
        self.status = 200
        self.delay = 0.0

    def answer(self, request: httpx.Request) -> httpx.Response:
        tenant = request.url.path.split("/")[5]
        if self.status != 200:
            return httpx.Response(self.status, json={"detail": "no"})
        if request.url.path.endswith("/data-keys"):
            self.issued += 1
            plain, wrapped = os.urandom(32), os.urandom(48)
            self.sealed[tenant, B64(wrapped)] = plain
            return httpx.Response(201, json={"plaintext": B64(plain), "wrapped": B64(wrapped), "key_version": 1})
        self.opened += 1
        plain = self.sealed.get((tenant, json.loads(request.content)["wrapped"]))
        return httpx.Response(200, json={"plaintext": B64(plain)}) if plain else httpx.Response(422, json={})

    def cipher(self, **kw) -> FieldCipher:
        async def handler(request):
            await asyncio.sleep(self.delay)
            return self.answer(request)

        client = httpx.AsyncClient(transport=httpx.MockTransport(handler))
        return FieldCipher(MaturaAPI("http://maturad", "notes", "notes", "s", client=client, retries=0), **kw)

    def sync_cipher(self, **kw) -> SyncFieldCipher:
        def handler(request):
            time.sleep(self.delay)
            return self.answer(request)

        client = httpx.Client(transport=httpx.MockTransport(handler))
        return SyncFieldCipher(SyncMaturaAPI("http://maturad", "notes", "notes", "s", client=client, retries=0), **kw)


class Clock:
    now = 1000.0

    def __call__(self):
        return self.now


async def test_one_data_key_per_tenant_and_hour():
    keys, clock = Keys(), Clock()
    cipher = keys.cipher(clock=clock)
    a = await cipher.encrypt("t1", "ana", "p:1")
    await cipher.encrypt("t1", b"bo", b"p:2")
    await cipher.encrypt("t2", "cy")
    assert keys.issued == 2 and await cipher.decrypt("t1", a, "p:1") == b"ana" and keys.opened == 0
    clock.now += 3599
    await cipher.encrypt("t1", "d")
    assert keys.issued == 2
    clock.now += 1
    await cipher.encrypt("t1", "d")
    assert keys.issued == 3
    # a key that opened values is asked for again after 5 minutes
    assert await cipher.decrypt("t1", a, "p:1") == b"ana" and keys.opened == 1
    clock.now += 299
    await cipher.decrypt("t1", a, "p:1")
    assert keys.opened == 1
    clock.now += 1
    await cipher.decrypt("t1", a, "p:1")
    assert keys.opened == 2


async def test_the_cache_is_bounded_and_forget_takes_one_tenant():
    keys = Keys()
    writer = keys.cipher()
    values = []
    for i in range(30):
        values.append(await writer.encrypt(f"t{i}", "x"))
    reader = keys.cipher(max_keys=10)
    for i, v in enumerate(values):
        await reader.decrypt(f"t{i}", v)
    assert len(reader._recent) == len(reader._by_age) == 10
    for i in range(30):
        await reader.encrypt(f"t{i}", "y")
    assert len(reader._current) == 10 and len(reader._recent) <= 10
    key = reader._current["t29"].key
    reader.forget("t29")
    assert key == bytearray(32) and "t29" not in reader._current and "t28" in reader._current
    assert {t for t, _ in reader._recent} == {f"t{i}" for i in range(20, 29)}


async def test_a_key_is_used_only_for_the_tenant_it_was_given_for():
    keys = Keys()
    cipher = keys.cipher()
    v = await cipher.encrypt("t1", "x")
    with pytest.raises(MaturaAPIError):  # asked again for t2, and refused
        await cipher.decrypt("t2", v)
    assert keys.opened == 1


@pytest.mark.parametrize("status,error", [(410, TenantKeyDestroyed), (503, TenantKeyUnavailable), (500, MaturaAPIError)])
async def test_refusals(status, error):
    keys = Keys()
    v = await keys.cipher().encrypt("t1", "x")
    keys.status = status
    for cipher, run in ((keys.cipher(), lambda c: c), (keys.sync_cipher(), None)):
        with pytest.raises(error):
            await cipher.decrypt("t1", v) if run else cipher.decrypt("t1", v)
        with pytest.raises(error):
            await cipher.encrypt("t1", "x") if run else cipher.encrypt("t1", "x")


async def test_one_request_for_a_data_key_at_a_time():
    keys = Keys()
    keys.delay = 0.05
    cipher = keys.cipher()
    impatient = asyncio.create_task(cipher.encrypt("t1", "x"))
    await asyncio.sleep(0.01)
    others = [asyncio.create_task(cipher.encrypt("t1", "x")) for _ in range(20)]
    await asyncio.sleep(0)
    impatient.cancel()  # does not fail the others
    values = await asyncio.gather(*others)
    assert keys.issued == 1 and len({v.split(":")[1] for v in values}) == 1


async def test_forget_while_a_key_is_on_its_way():
    keys = Keys()
    keys.delay = 0.05
    cipher = keys.cipher()
    pending = asyncio.create_task(cipher.encrypt("t1", "x"))
    await asyncio.sleep(0.01)
    cipher.forget("t1")
    await pending
    assert not cipher._current and not cipher._recent


def test_one_request_for_a_data_key_across_threads():
    keys = Keys()
    keys.delay = 0.05
    cipher = keys.sync_cipher()
    values: list[str] = []
    threads = [threading.Thread(target=lambda: values.append(cipher.encrypt("t1", "x"))) for _ in range(20)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    assert keys.issued == 1 and len(values) == 20 and cipher.decrypt("t1", values[0]) == b"x"
    with pytest.raises(FieldError):
        cipher.decrypt("t1", "plain")
