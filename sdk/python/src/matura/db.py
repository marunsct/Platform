# SPDX-License-Identifier: Apache-2.0
"""Database sessions routed and scoped to a tenant (technical specification §7.5), for SQLAlchemy, async
(:class:`TenantRouter`) and sync (:class:`SyncTenantRouter`). Needs the ``sqlalchemy`` extra and a PostgreSQL driver:
``asyncpg`` for the async router, ``psycopg`` for the sync one.

=========  ===============================  ==================================================
mode       pool                             every transaction starts with
=========  ===============================  ==================================================
shared     one for all shared tenants       ``set_config`` of the tenant, workspace and user
schema     one per tenant (its own role)    the same; ``search_path``: its schema, ``public``
database   one per tenant database          the same
=========  ===============================  ==================================================
"""

from __future__ import annotations

import asyncio
import contextlib
import logging
import math
from collections.abc import AsyncIterator, Iterator
from contextlib import asynccontextmanager, contextmanager
from typing import Any

from sqlalchemy import URL, create_engine, event, exc, text
from sqlalchemy.ext.asyncio import AsyncSession, create_async_engine
from sqlalchemy.orm import Session
from sqlalchemy.pool import AsyncAdaptedQueuePool, QueuePool

from .logins import log_in_again
from .placements import (
    CredentialCache,
    Credentials,
    NoTenant,
    Pool,
    PoolRegistry,
    RoutingError,
    SyncCredentialCache,
    TenantError,
    TenantNotReady,
    TenantSuspended,
    check_placement,
    event_tenant,
    tenant_id_of,
)
from .runtimerole import check_role_once, check_role_once_sync

__all__ = ["Credentials", "NoTenant", "RoutingError", "SyncTenantRouter", "TenantError", "TenantNotReady",
           "TenantRouter", "TenantSuspended", "engine_arguments"]

log = logging.getLogger("matura.db")

#: When a pool is closed for want of use, in seconds: a schema or database tenant's, and the one shared tenants use.
IDLE_SECONDS = 60.0
SHARED_IDLE_SECONDS = 600.0

# DISCARD ALL without DEALLOCATE ALL, which would pull the driver's prepared statements from under it. Run when a
# connection of the shared pool is returned: temporary tables, held cursors, session settings and the like of one
# tenant must not be there for the next.
RESET_STATEMENTS = ("RESET SESSION AUTHORIZATION", "RESET ALL", "CLOSE ALL", "UNLISTEN *",
                    "SELECT pg_advisory_unlock_all()", "DISCARD TEMP", "DISCARD SEQUENCES", "DISCARD PLANS")

_SCOPE = ("SELECT set_config('matura.tenant_id', :tenant, true), set_config('matura.workspace_id', :workspace, true), "
          "set_config('matura.user_id', :user, true), set_config('application_name', :application, true)")
_SCOPE_SCHEMA = _SCOPE + ", set_config('search_path', :search_path, true)"


def engine_arguments(credentials: Credentials, driver: str, application_name: str,
                     options: dict[str, Any] | None = None) -> tuple[URL, dict[str, Any]]:
    """The URL and keyword arguments of an engine for these credentials."""
    url = URL.create(driver, username=credentials.user, password=credentials.password, host=credentials.host,
                     port=credentials.port, database=credentials.database)
    kwargs = dict(options or {})
    connect = dict(kwargs.pop("connect_args", {}))
    if driver.endswith("+asyncpg"):
        connect.setdefault("ssl", credentials.sslmode)
        connect["server_settings"] = {"application_name": application_name, **connect.get("server_settings", {})}
    else:  # libpq parameter names (psycopg)
        connect.setdefault("sslmode", credentials.sslmode)
        connect.setdefault("application_name", application_name)
    kwargs["connect_args"] = connect
    return url, kwargs


def _reset(dbapi_connection: Any, record: Any, state: Any) -> None:
    if state.terminate_only:
        return
    if not state.asyncio_safe:  # cannot run statements here: raising makes the pool discard the connection
        raise RuntimeError("the connection cannot be reset")
    dbapi_connection.rollback()
    cursor = dbapi_connection.cursor()
    try:
        for statement in RESET_STATEMENTS:
            cursor.execute(statement)
    finally:
        cursor.close()
    dbapi_connection.commit()


#: What a server says that takes no more connections, where the driver (libpq) keeps the SQLSTATE of a refused
#: connection to itself.
_FULL = ("too many connections for", "too many clients already", "remaining connection slots are reserved")


def _full(failure: BaseException) -> bool:
    """The server takes no more connections, of this role or at all (``too_many_connections``,
    ``configuration_limit_exceeded``)."""
    seen: BaseException | None = failure
    while seen is not None:
        state = getattr(seen, "sqlstate", None)
        if state:
            return state in ("53300", "53400")
        seen = getattr(seen, "orig", None) or seen.__cause__
    return any(words in str(failure) for words in _FULL)


def _late(failure: BaseException) -> bool:
    """The connection was not made in time."""
    return isinstance(failure, TimeoutError) or type(failure).__name__ == "ConnectionTimeout"


def _not_ready(failure: Exception) -> None:
    """Raise "not ready", instead of what went wrong, when a connection could not be had now."""
    if _full(failure):
        raise TenantNotReady(None, "the organisation's database takes no more connections now; try again") from failure
    if _late(failure):
        raise TenantNotReady(None, "no connection to the organisation's database in time; try again") from failure


class _Waits:
    """A pool that says "not ready" when no connection came free in time."""

    def connect(self) -> Any:
        try:
            return super().connect()  # type: ignore[misc]
        except exc.TimeoutError as failure:
            raise TenantNotReady(None, "no connection to the organisation's database came free in time; try again"
                                 ) from failure


class _Pool(_Waits, QueuePool):
    pass


class _AsyncPool(_Waits, AsyncAdaptedQueuePool):
    pass


class _Router:
    _cache: type[CredentialCache] | type[SyncCredentialCache]
    _pool: type[QueuePool]

    def __init__(self, api: Any, *, app: str | None, driver: str, max_engines: int, idle_seconds: float | None,
                 pool_size: int, max_overflow: int, shared_pool_size: int, shared_max_overflow: int, max_age: float,
                 acquire_timeout: float, replicas: int, allow_owner_role: bool,
                 engine_options: dict[str, Any] | None, session_options: dict[str, Any] | None):
        self.api = api
        self.app = app or getattr(api, "app", None) or "app"
        self.driver = driver
        self._sizes = {False: (pool_size, max_overflow), True: (shared_pool_size, shared_max_overflow)}
        self._engine_options = dict(engine_options or {})
        self._session_options = dict(session_options or {})
        self._acquire_timeout = acquire_timeout
        self._replicas = max(1, replicas)
        self._allow_owner_role = allow_owner_role
        self.pools = PoolRegistry(max_engines, IDLE_SECONDS if idle_seconds is None else idle_seconds,
                                  shared_idle_seconds=SHARED_IDLE_SECONDS if idle_seconds is None else idle_seconds)
        self.cache: Any = self._cache(self._fetch, max_age, refused=self.pools.forget)
        # the tenants each pool served lately: whom to ask for its password again (several in shared mode)
        self._served: dict[tuple[Any, ...], dict[str, None]] = {}

    def _fetch(self, tenant: str) -> Any:
        """Ask maturad for the runtime credentials of a ready tenant."""
        raise NotImplementedError

    def invalidate(self, tenant: Any) -> None:
        """Forget what is cached for a tenant, so the next session asks maturad again. Sessions already open finish."""
        tid = tenant_id_of(tenant)
        self.cache.invalidate(tid)
        self.pools.forget(tid)

    def handle_event(self, event: dict[str, Any]) -> None:
        """Give every Matura event received (webhook or change feed) to this: a tenant's suspension, a placement change
        or the app being disabled then takes effect at once in this process."""
        tid = event_tenant(event)
        if tid:
            self.invalidate(tid)

    def _engine(self, factory: Any, credentials: Credentials) -> Any:
        shared = credentials.mode == "shared"
        size, overflow = self._sizes[shared]
        if credentials.connection_limit > 0 and not shared:  # this process's part of what the role may have open
            most = max(1, credentials.connection_limit // self._replicas)
            free = overflow if overflow >= 0 else most  # SQLAlchemy: a negative overflow, and a size of 0, are unlimited
            size = min(size, most) if size > 0 else most
            overflow = min(free, most - size)
        url, kwargs = engine_arguments(credentials, self.driver, self.app[:63], self._engine_options)
        kwargs.setdefault("pool_pre_ping", True)
        kwargs.setdefault("pool_timeout", self._acquire_timeout)
        kwargs.setdefault("poolclass", self._pool)
        if self.driver.endswith("+asyncpg"):
            kwargs["connect_args"].setdefault("timeout", self._acquire_timeout)
        elif self.driver.endswith("+psycopg"):  # whole seconds, and never under 2
            kwargs["connect_args"].setdefault("connect_timeout", max(2, math.ceil(self._acquire_timeout)))
        engine = factory(url, pool_size=size, max_overflow=overflow, **kwargs)
        if shared:
            event.listen(getattr(engine, "sync_engine", engine), "reset", _reset)
        return engine

    def _serving(self, key: tuple[Any, ...], tenant: str) -> None:
        served = self._served.setdefault(key, {})
        served.pop(tenant, None)
        served[tenant] = None
        for old in list(served)[:-8]:
            served.pop(old, None)

    def _whom(self, key: tuple[Any, ...], password: str) -> list[str]:
        """Whom to ask for the password of the pool ``key`` again, after the server refused ``password``."""
        tenants = list(reversed(list(self._served.get(key, {}))))
        for tenant in tenants:
            self.cache.expire(tenant, password)
        return tenants

    def _scope(self, session: Session, principal: Any, tenant: str, credentials: Credentials) -> None:
        """Start every transaction of the session, also those after a commit, with the tenant's settings."""
        params = {"tenant": tenant, "workspace": str(getattr(principal, "workspace_id", None) or ""),
                  "user": str(getattr(principal, "user_id", None) or ""),
                  "application": f"{self.app}:{tenant}"[:63]}
        statement = _SCOPE
        if credentials.mode == "schema":
            statement = _SCOPE_SCHEMA
            params["search_path"] = credentials.search_path_setting

        def begin(_session: Any, _transaction: Any, connection: Any) -> None:
            connection.execute(text(statement), params)

        event.listen(session, "after_begin", begin)


class TenantRouter(_Router):
    """``async with router.tenant_session(principal) as db:`` gives an :class:`~sqlalchemy.ext.asyncio.AsyncSession`
    routed and scoped to the principal's tenant. Make one per process, on the event loop that serves requests.

    ``api`` is a :class:`matura.MaturaAPI` (anything with ``placement(tenant)`` and ``credentials(tenant)``).
    ``max_engines`` bounds the pools kept (least recently used go first; one in use is never closed). ``idle_seconds``
    closes unused ones: when left out, a schema or database tenant's after 60 seconds and the one all shared tenants use
    after 10 minutes. ``max_age`` is how long credentials are used without maturad confirming them; they are asked for
    again beside the sessions from three quarters of it on.

    A schema or database tenant's pool has at most ``pool_size`` + ``max_overflow`` connections. When the tenant's plan
    limits its role's connections, it has at most that limit divided by ``replicas``, how many processes of the app serve
    the same tenants, and at least 1. A session that gets no connection within ``acquire_timeout`` seconds, or whose
    database takes no more of them, raises :class:`TenantNotReady`.

    ``allow_owner_role`` leaves out the check that row-level security binds the role shared tenants use
    (:func:`matura.check_runtime_role`), which logs an error.
    """

    _cache = CredentialCache
    _pool = _AsyncPool

    def __init__(self, api: Any, *, app: str | None = None, driver: str = "postgresql+asyncpg",
                 max_engines: int = 200, idle_seconds: float | None = None, pool_size: int = 2, max_overflow: int = 3,
                 shared_pool_size: int = 10, shared_max_overflow: int = 0, max_age: float = 60.0,
                 acquire_timeout: float = 5.0, replicas: int = 1, allow_owner_role: bool = False,
                 engine_options: dict[str, Any] | None = None, session_options: dict[str, Any] | None = None):
        super().__init__(api, app=app, driver=driver, max_engines=max_engines, idle_seconds=idle_seconds,
                         pool_size=pool_size, max_overflow=max_overflow, shared_pool_size=shared_pool_size,
                         shared_max_overflow=shared_max_overflow, max_age=max_age, acquire_timeout=acquire_timeout,
                         replicas=replicas, allow_owner_role=allow_owner_role, engine_options=engine_options,
                         session_options=session_options)
        self._closing: set[asyncio.Task[Any]] = set()

    async def credentials(self, tenant: Any) -> Credentials:
        """The runtime credentials of a ready tenant, from the cache or maturad."""
        return await self.cache.get(tenant_id_of(tenant))

    async def _fetch(self, tenant: str) -> Credentials:
        check_placement(tenant, await self.api.placement(tenant))
        return Credentials.from_response(tenant, await self.api.credentials(tenant))

    async def _password(self, key: tuple[Any, ...], refused: str) -> str:
        """The password a pool's connections need now (see :mod:`matura.logins`)."""
        failure: Exception = TenantNotReady(str(key[0]), "the database refused the organisation's password")
        for tenant in self._whom(key, refused):
            try:
                answer = await self.credentials(tenant)
            except Exception as exc:  # noqa: BLE001 - another tenant of shared mode may still be asked
                failure = exc
                continue
            if answer.pool_key(tenant)[:-2] == key[:-2]:
                return answer.password
        raise failure

    @asynccontextmanager
    async def tenant_session(self, principal: Any) -> AsyncIterator[AsyncSession]:
        """A session for the principal's tenant (or a tenant id, for background jobs). It commits when the block ends
        and rolls back when it raises; the session cannot be used afterwards.

        Raises :class:`TenantNotReady`, :class:`TenantSuspended` or :class:`NoTenant`.
        """
        tid = tenant_id_of(principal)
        credentials = await self.credentials(tid)
        key = credentials.pool_key(tid)
        self._serving(key, tid)

        def create() -> Any:
            engine = self._engine(create_async_engine, credentials)
            log_in_again(engine, lambda password: self._password(key, password), _not_ready)
            return engine

        pool, done = self.pools.lease(tid, key, create)
        try:
            await self._dispose(done)
            session = AsyncSession(pool.resource, expire_on_commit=False, close_resets_only=False,
                                   **self._session_options)
            self._scope(session.sync_session, principal, tid, credentials)
            try:
                yield session
                await session.commit()
            except Exception as failure:
                if isinstance(failure, TenantNotReady) and failure.tenant is None:  # from the pool, which does not know
                    failure.tenant = tid
                try:
                    await session.rollback()
                except Exception:  # noqa: BLE001 - the connection is broken: the first error is the one to raise
                    await session.invalidate()
                raise
            except BaseException:  # cancelled: the connection may be in the middle of anything, so it is discarded
                await self._shielded(session.invalidate())
                raise
            finally:
                await self._shielded(session.close())
            if credentials.mode == "shared" and not self._allow_owner_role:
                await check_role_once(pool.resource)
        finally:
            await self._release(pool)

    async def aclose(self) -> None:
        """Close every pool (those in use when their session ends)."""
        await self._dispose(self.pools.close())
        if self._closing:
            await asyncio.gather(*self._closing, return_exceptions=True)

    async def _release(self, pool: Pool) -> None:
        await self._dispose(self.pools.release(pool))

    async def _dispose(self, engines: list[Any]) -> None:
        for engine in engines:
            with contextlib.suppress(Exception):  # an old pool that will not close is no reason to refuse a tenant
                await self._shielded(engine.dispose())

    async def _shielded(self, coroutine: Any) -> None:
        """Run clean-up to the end even if the caller is cancelled (again) while it runs."""
        task = asyncio.ensure_future(coroutine)
        self._closing.add(task)
        task.add_done_callback(self._closing.discard)
        await asyncio.shield(task)


class SyncTenantRouter(_Router):
    """:class:`TenantRouter` for synchronous code (threads): ``with router.tenant_session(principal) as db:`` gives a
    :class:`~sqlalchemy.orm.Session`. ``api`` is a :class:`matura.SyncMaturaAPI`. Thread safe."""

    _cache = SyncCredentialCache
    _pool = _Pool

    def __init__(self, api: Any, *, app: str | None = None, driver: str = "postgresql+psycopg",
                 max_engines: int = 200, idle_seconds: float | None = None, pool_size: int = 2, max_overflow: int = 3,
                 shared_pool_size: int = 10, shared_max_overflow: int = 0, max_age: float = 60.0,
                 acquire_timeout: float = 5.0, replicas: int = 1, allow_owner_role: bool = False,
                 engine_options: dict[str, Any] | None = None, session_options: dict[str, Any] | None = None):
        super().__init__(api, app=app, driver=driver, max_engines=max_engines, idle_seconds=idle_seconds,
                         pool_size=pool_size, max_overflow=max_overflow, shared_pool_size=shared_pool_size,
                         shared_max_overflow=shared_max_overflow, max_age=max_age, acquire_timeout=acquire_timeout,
                         replicas=replicas, allow_owner_role=allow_owner_role, engine_options=engine_options,
                         session_options=session_options)

    def credentials(self, tenant: Any) -> Credentials:
        """The runtime credentials of a ready tenant, from the cache or maturad."""
        return self.cache.get(tenant_id_of(tenant))

    def _fetch(self, tenant: str) -> Credentials:
        check_placement(tenant, self.api.placement(tenant))
        return Credentials.from_response(tenant, self.api.credentials(tenant))

    def _password(self, key: tuple[Any, ...], refused: str) -> str:
        """The password a pool's connections need now (see :mod:`matura.logins`)."""
        failure: Exception = TenantNotReady(str(key[0]), "the database refused the organisation's password")
        for tenant in self._whom(key, refused):
            try:
                answer = self.credentials(tenant)
            except Exception as exc:  # noqa: BLE001 - another tenant of shared mode may still be asked
                failure = exc
                continue
            if answer.pool_key(tenant)[:-2] == key[:-2]:
                return answer.password
        raise failure

    @contextmanager
    def tenant_session(self, principal: Any) -> Iterator[Session]:
        """A session for the principal's tenant (or a tenant id, for background jobs). It commits when the block ends
        and rolls back when it raises; the session cannot be used afterwards.

        Raises :class:`TenantNotReady`, :class:`TenantSuspended` or :class:`NoTenant`.
        """
        tid = tenant_id_of(principal)
        credentials = self.credentials(tid)
        key = credentials.pool_key(tid)
        self._serving(key, tid)

        def create() -> Any:
            engine = self._engine(create_engine, credentials)
            log_in_again(engine, lambda password: self._password(key, password), _not_ready)
            return engine

        pool, done = self.pools.lease(tid, key, create)
        try:
            self._dispose(done)
            session = Session(pool.resource, expire_on_commit=False, close_resets_only=False,
                              **self._session_options)
            self._scope(session, principal, tid, credentials)
            try:
                yield session
                session.commit()
            except Exception as failure:
                if isinstance(failure, TenantNotReady) and failure.tenant is None:
                    failure.tenant = tid
                try:
                    session.rollback()
                except Exception:  # noqa: BLE001 - the connection is broken: the first error is the one to raise
                    session.invalidate()
                raise
            except BaseException:  # interrupted: the connection may be in the middle of anything
                session.invalidate()
                raise
            finally:
                session.close()
            if credentials.mode == "shared" and not self._allow_owner_role:
                check_role_once_sync(pool.resource)
        finally:
            self._dispose(self.pools.release(pool))

    def close(self) -> None:
        """Close every pool (those in use when their session ends)."""
        self._dispose(self.pools.close())

    def _dispose(self, engines: list[Any]) -> None:
        for engine in engines:
            with contextlib.suppress(Exception):
                engine.dispose()
