# SPDX-License-Identifier: Apache-2.0
"""A cache routed and scoped to the tenant (technical specification §7.9.7), for the app's ``valkey`` services: Valkey,
or Redis 7 or newer, with redis-py (``pip install matura[cache]``).

.. code-block:: python

    caches = TenantCaches(api, service="cache")          # one per process; SyncTenantCaches for threads

    async with caches.for_tenant(principal) as cache:
        await cache.client.set(cache.key("greeting"), "hello", ex=60)
        await cache.client.publish(cache.channel("events"), "changed")

Start **every** key and channel with :meth:`TenantCache.key` and :meth:`TenantCache.channel`. In the ``shared`` mode
all shared tenants log in as the same user, and the prefix these add is the only thing that keeps them apart: a name
written by hand reaches another tenant's data. In the ``tenant`` mode the server refuses it.

What was fetched for a tenant is only ever used for that tenant. A suspended tenant is refused
(:class:`matura.TenantSuspended`) within ``max_age``, or at once when the app passes events to ``handle_event``. When
the server refuses a password that Matura has since replaced, it is asked for again and the connection retried. In the
``tenant`` mode the server also closes a suspended tenant's connections: a client still held then fails with
:class:`matura.TenantSuspended`, or on a cluster with redis-py's own connection error.
"""

from __future__ import annotations

import asyncio
import contextlib
import hashlib
import logging
import threading
import time
from collections.abc import AsyncIterator, Iterator
from contextlib import asynccontextmanager, contextmanager
from dataclasses import dataclass, field
from datetime import datetime
from typing import Any

import redis
import redis.asyncio
from redis.credentials import CredentialProvider
from redis.exceptions import AuthenticationError

from .errors import no_retry
from .placements import (
    CredentialCache,
    Pool,
    PoolRegistry,
    RoutingError,
    TenantError,
    TenantNotReady,
    classify,
    event_tenant,
    tenant_id_of,
)

log = logging.getLogger("matura")

MODES = ("shared", "tenant")
#: Waits before each further attempt to log in after a refused password; the first retry is at once.
DELAYS = (0.0, 0.2, 1.0)
_ATTEMPTS = 3
_SSLMODES = ("disable", "require", "verify-full")


@dataclass(frozen=True)
class CacheCredentials:
    """The login of a tenant's ``valkey`` binding (technical specification §7.9.5). Kept in memory only."""

    host: str
    port: int
    sslmode: str
    username: str
    password: str = field(repr=False)
    key_prefix: str
    mode: str
    expires_at: datetime | None = None

    @classmethod
    def from_response(cls, tenant: str, c: dict[str, Any]) -> CacheCredentials:
        missing = [k for k in ("host", "port", "username", "password", "key_prefix", "mode") if not c.get(k)]
        if missing:
            raise RoutingError(f"credentials for tenant {tenant} are missing {', '.join(missing)}")
        if c.get("type") != "redis" or c["mode"] not in MODES:
            raise RoutingError(f"credentials for tenant {tenant} are not a cache's (type {c.get('type')!r}, mode "
                               f"{c.get('mode')!r}): is the service of kind valkey?")
        prefix = str(c["key_prefix"])
        # a prefix that does not end with this tenant's id would put its keys among others'
        if not prefix.endswith((f":{tenant}:", f":{tenant}}}:")):
            raise RoutingError(f"credentials for tenant {tenant} carry another key prefix: {prefix!r}")
        sslmode = str(c.get("sslmode") or "verify-full")
        if sslmode not in _SSLMODES:
            raise RoutingError(f"credentials for tenant {tenant} have the unknown sslmode {sslmode!r}")
        expires = c.get("expires_at")
        try:
            at = datetime.fromisoformat(str(expires)) if expires else None
        except ValueError:
            raise RoutingError(f"credentials for tenant {tenant} have an unreadable expires_at") from None
        return cls(host=str(c["host"]), port=int(c["port"]), sslmode=sslmode, username=str(c["username"]),
                   password=str(c["password"]), key_prefix=prefix, mode=c["mode"], expires_at=at)

    @property
    def cluster(self) -> bool:
        """Whether the instance is a cluster: its prefixes are hash tags, so one tenant's keys share a slot."""
        return self.key_prefix.startswith("{")

    def login(self, tenant: str) -> tuple[Any, ...]:
        """Which user on which server this is. Only shared-mode tenants can have the same."""
        owner = None if self.mode == "shared" else tenant
        return (owner, self.mode, self.host, self.port, self.sslmode, self.username, self.cluster)

    def pool_key(self, tenant: str) -> tuple[Any, ...]:
        return (*self.login(tenant), hashlib.sha256(self.password.encode()).hexdigest())


class TenantCache:
    """A client and the names one tenant may use with it. Use it inside its ``for_tenant`` block only: ``client`` is
    shared with other tenants in the ``shared`` mode."""

    def __init__(self, client: Any, tenant_id: str, credentials: CacheCredentials):
        #: a redis-py client: ``Redis`` or ``RedisCluster``, of ``redis`` or ``redis.asyncio``
        self.client = client
        self.tenant_id = tenant_id
        self.mode = credentials.mode
        #: what every key and channel of the tenant starts with
        self.prefix = credentials.key_prefix

    def key(self, name: str) -> str:
        """The key of this tenant's called ``name``."""
        return self.prefix + name

    def channel(self, name: str) -> str:
        """The channel of this tenant's called ``name``."""
        return self.prefix + name

    def name(self, full: str | bytes) -> str:
        """The name of a key or channel without the prefix, for example of a received message's channel. Raises
        :class:`ValueError` for one that is not this tenant's."""
        text = full.decode() if isinstance(full, bytes) else full
        if not text.startswith(self.prefix):
            raise ValueError(f"{text[:128]!r} is not a key or channel of this tenant")
        return text[len(self.prefix):]

    def pattern(self) -> str:
        """The pattern that matches all of this tenant's channels, for ``psubscribe``: ``tenant`` mode only, and the
        only pattern the server lets its user subscribe to. The shared user may not narrow a pattern to one tenant:
        subscribe to channels by name there."""
        if self.mode != "tenant":
            raise ValueError("a shared-mode tenant cannot subscribe by pattern: name its channels with channel()")
        return self.prefix + "*"


def _tls(sslmode: str) -> dict[str, Any]:
    if sslmode == "disable":
        return {}
    verify = sslmode == "verify-full"
    return {"ssl_cert_reqs": "required" if verify else "none", "ssl_check_hostname": verify}


class _Login(CredentialProvider):
    """What a client's connections log in with: asked of the router each time one is made."""

    def __init__(self, router: Any, login: tuple[Any, ...]):
        self.router = router
        self.login = login
        self.given = ""

    def get_credentials(self) -> tuple[str, str]:
        c = self.router._current(self.login)
        self.given = c.password
        return (c.username, c.password)

    async def get_credentials_async(self) -> tuple[str, str]:
        c = await self.router._current(self.login)
        self.given = c.password
        return (c.username, c.password)

    def refused(self) -> None:
        for tenant in self.router._served_by(self.login):
            self.router.cache.expire(tenant, self.given)


def _renewing(base: type, provider: _Login) -> type:
    """``base`` that, when the server refuses the password, asks for it again and tries again."""

    class Renewing(base):  # type: ignore[misc, valid-type]
        def connect_check_health(self, *args: Any, **kwargs: Any) -> Any:
            for delay in (*DELAYS, None):
                try:
                    return super().connect_check_health(*args, **kwargs)
                except AuthenticationError:
                    if delay is None:
                        raise
                    time.sleep(delay)
                    provider.refused()
            raise AssertionError("unreachable")

    return Renewing


def _renewing_async(base: type, provider: _Login) -> type:
    class Renewing(base):  # type: ignore[misc, valid-type]
        async def connect_check_health(self, *args: Any, **kwargs: Any) -> Any:
            for delay in (*DELAYS, None):
                try:
                    return await super().connect_check_health(*args, **kwargs)
                except AuthenticationError:
                    if delay is None:
                        raise
                    await asyncio.sleep(delay)
                    provider.refused()
            raise AssertionError("unreachable")

    return Renewing


class _Caches:
    def __init__(self, api: Any, *, service: str = "cache", app: str | None = None, max_clients: int = 200,
                 idle_seconds: float = 600.0, max_age: float = 60.0, client_options: dict[str, Any] | None = None):
        self.api = api
        self.service = service
        self.app = app or getattr(api, "app", None) or "app"
        self._options = dict(client_options or {})
        self.cache = CredentialCache(max_age)
        self.pools = PoolRegistry(max_clients, idle_seconds)
        # the tenants each login served lately: whom to ask for its password (several in shared mode)
        self._served: dict[tuple[Any, ...], dict[str, None]] = {}
        self._served_lock = threading.Lock()

    def invalidate(self, tenant: Any) -> None:
        """Forget what is cached for a tenant, so the next block asks maturad again."""
        tid = tenant_id_of(tenant)
        self.cache.invalidate(tid)
        self.pools.forget(tid)

    def handle_event(self, event: dict[str, Any]) -> None:
        """Give every Matura event received (webhook or change feed) to this: a tenant's suspension, a binding change
        or the app being disabled then takes effect at once in this process."""
        tid = event_tenant(event)
        data = event.get("data") or {}
        if tid is None and data.get("object") == "binding":
            payload = data.get("binding")
            if isinstance(payload, dict):
                with contextlib.suppress(TenantError):
                    tid = tenant_id_of(payload.get("tenant_id"))
        if tid:
            self.invalidate(tid)

    def _serving(self, login: tuple[Any, ...], tenant: str) -> None:
        with self._served_lock:
            served = self._served.setdefault(login, {})
            served.pop(tenant, None)
            served[tenant] = None
            for old in list(served)[:-8]:
                served.pop(old, None)

    def _served_by(self, login: tuple[Any, ...]) -> list[str]:
        with self._served_lock:
            return list(reversed(list(self._served.get(login, {}))))

    def _failed(self, tenant: str, exc: Exception) -> CacheCredentials:
        verdict, passing = classify(tenant, exc)
        if passing:
            held = self.cache.stale(tenant)
            if held is not None:
                log.warning("matura: cannot refresh the credentials of tenant %s, using those held: %s", tenant, exc)
                return held  # type: ignore[return-value]
        self.cache.drop(tenant)
        if verdict is not None or isinstance(exc, (TenantError, RoutingError)):
            self.pools.forget(tenant)
        if verdict is not None:
            raise verdict from exc
        raise exc

    def _arguments(self, c: CacheCredentials, tenant: str, provider: _Login) -> dict[str, Any]:
        name = self.app if c.mode == "shared" else f"{self.app}:{tenant}"
        return {"client_name": name, **self._options, **_tls(c.sslmode), "credential_provider": provider}


class TenantCaches(_Caches):
    """``async with caches.for_tenant(principal) as cache:``. Make one per process, on the event loop that serves
    requests.

    ``api`` is a :class:`matura.MaturaAPI` (anything with ``binding_credentials(tenant, service)``). ``max_clients``
    bounds the clients kept (one for all shared tenants, one for each tenant with a user of its own; least recently
    used closed first and never one in use), ``max_age`` is how long credentials are trusted before asking maturad
    again, and ``client_options`` go to the redis-py client (timeouts, ``decode_responses``, ``ssl_ca_certs``).
    """

    def __init__(self, api: Any, **options: Any):
        super().__init__(api, **options)
        self._locks: dict[str, asyncio.Lock] = {}

    async def credentials(self, tenant: Any) -> CacheCredentials:
        """The tenant's credentials, from the cache or maturad."""
        tid = tenant_id_of(tenant)
        held = self.cache.fresh(tid)
        if held is not None:
            return held  # type: ignore[return-value]
        async with self._locks.setdefault(tid, asyncio.Lock()):
            for _ in range(_ATTEMPTS):
                held = self.cache.fresh(tid)
                if held is not None:
                    return held  # type: ignore[return-value]
                generation = self.cache.generation(tid)
                try:
                    with no_retry():  # credentials already held serve instead, and a request is waiting
                        answer = CacheCredentials.from_response(
                            tid, await self.api.binding_credentials(tid, self.service))
                except Exception as exc:  # noqa: BLE001 - _failed raises what it does not cover
                    return self._failed(tid, exc)
                if self.cache.put(tid, answer, generation):  # type: ignore[arg-type]
                    return answer
            raise TenantNotReady(tid, "the organisation's binding is changing; try again")

    async def _current(self, login: tuple[Any, ...]) -> CacheCredentials:
        failure: Exception = TenantNotReady(str(login[0]), "the server refused the organisation's password")
        for tenant in self._served_by(login):
            try:
                c = await self.credentials(tenant)
            except Exception as exc:  # noqa: BLE001 - another tenant of shared mode may still be asked
                failure = exc
                continue
            if c.login(tenant) == login:
                return c
        raise failure

    def _client(self, c: CacheCredentials, tenant: str) -> Any:
        provider = _Login(self, c.login(tenant))
        arguments = self._arguments(c, tenant, provider)
        connection = redis.asyncio.Connection if c.sslmode == "disable" else redis.asyncio.SSLConnection
        if not c.cluster:
            pool = redis.asyncio.ConnectionPool(connection_class=_renewing_async(connection, provider), host=c.host,
                                                port=c.port, **arguments)
            return redis.asyncio.Redis.from_pool(pool)
        client = redis.asyncio.RedisCluster(host=c.host, port=c.port, ssl=c.sslmode != "disable", **arguments)
        # the asynchronous cluster client takes no connection class: it is given to the nodes it makes
        renewing = _renewing_async(connection, provider)
        client.connection_kwargs["connection_class"] = renewing
        for node in client.nodes_manager.startup_nodes.values():
            node.connection_class = renewing
        return client

    @asynccontextmanager
    async def for_tenant(self, principal: Any) -> AsyncIterator[TenantCache]:
        """The cache of the principal's tenant (or of a tenant id, for background jobs).

        Raises :class:`matura.TenantNotReady`, :class:`matura.TenantSuspended` or :class:`matura.NoTenant`.
        """
        tid = tenant_id_of(principal)
        c = await self.credentials(tid)
        self._serving(c.login(tid), tid)
        pool, done = self.pools.lease(tid, c.pool_key(tid), lambda: self._client(c, tid))
        try:
            await self._close(done)
            yield TenantCache(pool.resource, tid, c)
        finally:
            await self._release(pool)

    async def aclose(self) -> None:
        """Close every client (those in use when their block ends)."""
        await self._close(self.pools.close())

    async def _release(self, pool: Pool) -> None:
        await self._close(self.pools.release(pool))

    async def _close(self, clients: list[Any]) -> None:
        for client in clients:
            with contextlib.suppress(Exception):  # an old client that will not close is no reason to refuse a tenant
                await client.aclose()


class SyncTenantCaches(_Caches):
    """:class:`TenantCaches` for synchronous code (threads). ``api`` is a :class:`matura.SyncMaturaAPI`. Thread safe."""

    def __init__(self, api: Any, **options: Any):
        super().__init__(api, **options)
        self._locks: dict[str, threading.Lock] = {}

    def credentials(self, tenant: Any) -> CacheCredentials:
        """The tenant's credentials, from the cache or maturad."""
        tid = tenant_id_of(tenant)
        held = self.cache.fresh(tid)
        if held is not None:
            return held  # type: ignore[return-value]
        with self._locks.setdefault(tid, threading.Lock()):
            for _ in range(_ATTEMPTS):
                held = self.cache.fresh(tid)
                if held is not None:
                    return held  # type: ignore[return-value]
                generation = self.cache.generation(tid)
                try:
                    with no_retry():  # credentials already held serve instead, and a request is waiting
                        answer = CacheCredentials.from_response(tid, self.api.binding_credentials(tid, self.service))
                except Exception as exc:  # noqa: BLE001 - _failed raises what it does not cover
                    return self._failed(tid, exc)
                if self.cache.put(tid, answer, generation):  # type: ignore[arg-type]
                    return answer
            raise TenantNotReady(tid, "the organisation's binding is changing; try again")

    def _current(self, login: tuple[Any, ...]) -> CacheCredentials:
        failure: Exception = TenantNotReady(str(login[0]), "the server refused the organisation's password")
        for tenant in self._served_by(login):
            try:
                c = self.credentials(tenant)
            except Exception as exc:  # noqa: BLE001 - another tenant of shared mode may still be asked
                failure = exc
                continue
            if c.login(tenant) == login:
                return c
        raise failure

    def _client(self, c: CacheCredentials, tenant: str) -> Any:
        provider = _Login(self, c.login(tenant))
        arguments = self._arguments(c, tenant, provider)
        connection = redis.Connection if c.sslmode == "disable" else redis.SSLConnection
        renewing = _renewing(connection, provider)
        if not c.cluster:
            pool = redis.ConnectionPool(connection_class=renewing, host=c.host, port=c.port, **arguments)
            return redis.Redis.from_pool(pool)

        class Pool(redis.ConnectionPool):  # each node's pool: the one hook every version of the cluster client has
            def __init__(self, *args: Any, **kwargs: Any):
                kwargs["connection_class"] = renewing
                super().__init__(*args, **kwargs)

        host = f"[{c.host}]" if ":" in c.host and not c.host.startswith("[") else c.host
        scheme = "redis" if c.sslmode == "disable" else "rediss"
        return redis.RedisCluster(url=f"{scheme}://{host}:{c.port}", connection_pool_class=Pool, **arguments)

    @contextmanager
    def for_tenant(self, principal: Any) -> Iterator[TenantCache]:
        """The cache of the principal's tenant (or of a tenant id, for background jobs).

        Raises :class:`matura.TenantNotReady`, :class:`matura.TenantSuspended` or :class:`matura.NoTenant`.
        """
        tid = tenant_id_of(principal)
        c = self.credentials(tid)
        self._serving(c.login(tid), tid)
        pool, done = self.pools.lease(tid, c.pool_key(tid), lambda: self._client(c, tid))
        try:
            self._close(done)
            yield TenantCache(pool.resource, tid, c)
        finally:
            self._close(self.pools.release(pool))

    def close(self) -> None:
        """Close every client (those in use when their block ends)."""
        self._close(self.pools.close())

    def _close(self, clients: list[Any]) -> None:
        for client in clients:
            with contextlib.suppress(Exception):
                client.close()
