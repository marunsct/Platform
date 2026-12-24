# SPDX-License-Identifier: Apache-2.0
"""The cache helper without a server (technical specification §7.9.7). Against real servers and a real maturad:
scripts/e2e-routing.sh."""

import asyncio
import uuid
from concurrent.futures import ThreadPoolExecutor
from datetime import UTC, datetime, timedelta

import httpx
import pytest
import redis
import redis.asyncio

from matura import NoTenant, RoutingError, TenantSuspended
from matura.cache import SyncTenantCaches, TenantCaches

A, B = str(uuid.uuid4()), str(uuid.uuid4())


class Fake:
    app = "notes"

    def __init__(self, mode="shared", prefix="notes:cache:{tenant}:", **extra):
        self.mode, self.prefix, self.extra = mode, prefix, extra
        self.password, self.asked, self.suspended = "one", [], set()

    def answer(self, tenant, service):
        self.asked.append(tenant)
        if tenant in self.suspended:
            response = httpx.Response(409, json={"type": "urn:matura:problem:tenant-suspended"},
                                      request=httpx.Request("POST", "http://matura"))
            raise httpx.HTTPStatusError("suspended", request=response.request, response=response)
        user = "app" if self.mode == "shared" else tenant
        return {"type": "redis", "provider": "valkey", "host": "valkey.invalid", "port": 6379, "username": user,
                "password": self.password, "uri": "redis://", "sslmode": "disable", "service": service,
                "key_prefix": self.prefix.format(tenant=tenant), "mode": self.mode,
                "expires_at": (datetime.now(UTC) + timedelta(hours=1)).isoformat(), **self.extra}

    def binding_credentials(self, tenant, service):
        return self.answer(tenant, service)


class AsyncFake(Fake):
    async def binding_credentials(self, tenant, service):
        return self.answer(tenant, service)


async def test_names_and_clients_per_tenant():
    for mode in ("shared", "tenant"):
        caches = TenantCaches(AsyncFake(mode))
        async with caches.for_tenant(A) as a, caches.for_tenant(B.upper()) as b:
            assert a.key("x") == f"notes:cache:{A}:x" == a.channel("x")
            assert b.key("x") == f"notes:cache:{B}:x"
            assert a.name(a.key("x").encode()) == "x"
            with pytest.raises(ValueError):
                a.name(b.key("x"))
            # one client for the shared tenants, one each for those with a user of their own
            assert (a.client is b.client) == (mode == "shared")
            assert isinstance(a.client, redis.asyncio.Redis)
            if mode == "tenant":
                assert a.pattern() == a.prefix + "*"
            else:
                with pytest.raises(ValueError):
                    a.pattern()
        await caches.aclose()


def test_cluster_and_tls_clients():
    fake = Fake("tenant", "{{notes$cache:{tenant}}}:", sslmode="verify-full")
    caches = SyncTenantCaches(fake)
    c = caches.credentials(A)
    assert c.cluster and c.key_prefix == f"{{notes$cache:{A}}}:"
    with SyncTenantCaches(Fake()).for_tenant(A) as cache:
        assert isinstance(cache.client, redis.Redis)
    tls = SyncTenantCaches(Fake(sslmode="require"))
    with tls.for_tenant(A) as cache:
        pool = cache.client.connection_pool
        assert issubclass(pool.connection_class, redis.SSLConnection)
        assert pool.connection_kwargs["ssl_cert_reqs"] == "none"
    verified = SyncTenantCaches(Fake(sslmode="verify-full"))
    with verified.for_tenant(A) as cache:
        assert cache.client.connection_pool.connection_kwargs["ssl_cert_reqs"] == "required"
        assert cache.client.connection_pool.connection_kwargs["ssl_check_hostname"] is True


@pytest.mark.parametrize("wrong", [
    {"key_prefix": "notes:cache:"}, {"key_prefix": f"notes:cache:{B}:"}, {"key_prefix": ""}, {"type": "postgresql"},
    {"mode": "schema"}, {"password": ""}, {"sslmode": "prefer"},
])
def test_wrong_answers_are_not_used(wrong):
    caches = SyncTenantCaches(Fake(**wrong))
    with pytest.raises(RoutingError):
        caches.credentials(A)


def test_credentials_are_held_and_a_suspension_is_not_hidden():
    fake = Fake()
    caches = SyncTenantCaches(fake)
    caches.credentials(A)
    caches.credentials(A)
    assert fake.asked == [A]
    fake.suspended.add(A)
    caches.handle_event({"type": "matura.binding.ready",
                         "data": {"object": "binding", "binding": {"tenant_id": A}}})
    with pytest.raises(TenantSuspended):
        caches.credentials(A)
    with pytest.raises(TenantSuspended), caches.for_tenant(A):
        pass
    with pytest.raises(NoTenant):
        caches.credentials(None)


def test_a_pool_logs_in_with_any_tenant_it_serves():
    """Shared mode: when one tenant is suspended, the client's new connections ask for the login with another."""
    fake = Fake()
    caches = SyncTenantCaches(fake)
    with caches.for_tenant(A), caches.for_tenant(B) as cache:
        provider = cache.client.connection_pool.connection_kwargs["credential_provider"]
        assert provider.get_credentials() == ("app", "one")
        fake.password = "two"
        provider.refused()
        fake.suspended.add(B)
        assert provider.get_credentials() == ("app", "two")
        fake.suspended.add(A)
        provider.refused()
        with pytest.raises(TenantSuspended):
            provider.get_credentials()


def test_a_refused_tenant_costs_one_question():
    fake = Fake()
    fake.suspended.add(A)
    caches = SyncTenantCaches(fake)

    def ask(_):
        with pytest.raises(TenantSuspended):
            caches.credentials(A)

    with ThreadPoolExecutor(20) as threads:
        list(threads.map(ask, range(100)))
    assert fake.asked == [A]
    fake.suspended.clear()
    caches.handle_event({"data": {"object": "tenant", "tenant": {"id": A}}})
    assert caches.credentials(A).password == "one" and fake.asked == [A, A]


async def test_a_refused_tenant_costs_one_question_async():
    fake = AsyncFake()
    fake.suspended.add(A)
    caches = TenantCaches(fake)
    answers = await asyncio.gather(*(caches.credentials(A) for _ in range(100)), return_exceptions=True)
    assert all(isinstance(a, TenantSuspended) for a in answers) and fake.asked == [A]
    fake.suspended.clear()
    caches.invalidate(A)
    assert (await caches.credentials(A)).password == "one" and fake.asked == [A, A]
