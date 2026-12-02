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
import threading
from collections.abc import AsyncIterator, Iterator
from contextlib import asynccontextmanager, contextmanager
from typing import Any

from sqlalchemy import URL, create_engine, event, text
from sqlalchemy.ext.asyncio import AsyncSession, create_async_engine
from sqlalchemy.orm import Session

from .errors import no_retry
from .logins import log_in_again
from .placements import (
    CredentialCache,
    Credentials,
    NoTenant,
    Pool,
    PoolRegistry,
    RoutingError,
    TenantError,
    TenantNotReady,
    TenantSuspended,
    check_placement,
    classify,
    event_tenant,
    tenant_id_of,
)

__all__ = ["Credentials", "NoTenant", "RoutingError", "SyncTenantRouter", "TenantError", "TenantNotReady",
           "TenantRouter", "TenantSuspended", "engine_arguments"]

log = logging.getLogger("matura.db")

# DISCARD ALL without DEALLOCATE ALL, which would pull the driver's prepared statements from under it. Run when a
# connection of the shared pool is returned: temporary tables, held cursors, session settings and the like of one
# tenant must not be there for the next.
RESET_STATEMENTS = ("RESET SESSION AUTHORIZATION", "RESET ALL", "CLOSE ALL", "UNLISTEN *",
                    "SELECT pg_advisory_unlock_all()", "DISCARD TEMP", "DISCARD SEQUENCES", "DISCARD PLANS")

_SCOPE = ("SELECT set_config('matura.tenant_id', :tenant, true), set_config('matura.workspace_id', :workspace, true), "
          "set_config('matura.user_id', :user, true), set_config('application_name', :application, true)")
_SCOPE_SCHEMA = _SCOPE + ", set_config('search_path', :search_path, true)"

_ATTEMPTS = 3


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


class _Router:
    def __init__(self, api: Any, *, app: str | None, driver: str, max_engines: int, idle_seconds: float,
                 pool_size: int, max_overflow: int, shared_pool_size: int, shared_max_overflow: int, max_age: float,
                 engine_options: dict[str, Any] | None, session_options: dict[str, Any] | None):
        self.api = api
        self.app = app or getattr(api, "app", None) or "app"
        self.driver = driver
        self._sizes = {False: (pool_size, max_overflow), True: (shared_pool_size, shared_max_overflow)}
        self._engine_options = dict(engine_options or {})
        self._session_options = dict(session_options or {})
        self.cache = CredentialCache(max_age)
        self.pools = PoolRegistry(max_engines, idle_seconds)
        # the tenants each pool served lately: whom to ask for its password again (several in shared mode)
        self._served: dict[tuple[Any, ...], dict[str, None]] = {}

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
        url, kwargs = engine_arguments(credentials, self.driver, self.app[:63], self._engine_options)
        kwargs.setdefault("pool_pre_ping", True)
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

    def _failed(self, tenant: str, exc: Exception) -> Credentials:
        """After a failed refresh: the credentials to carry on with, or the error to raise."""
        verdict, passing = classify(tenant, exc)
        if passing:
            held = self.cache.stale(tenant)
            if held is not None:
                log.warning("matura: cannot refresh the credentials of tenant %s, using those held: %s", tenant, exc)
                return held
        self.cache.drop(tenant)
        if verdict is not None or isinstance(exc, (TenantError, RoutingError)):
            self.pools.forget(tenant)
        if verdict is not None:
            raise verdict from exc
        raise exc


class TenantRouter(_Router):
    """``async with router.tenant_session(principal) as db:`` gives an :class:`~sqlalchemy.ext.asyncio.AsyncSession`
    routed and scoped to the principal's tenant. Make one per process, on the event loop that serves requests.

    ``api`` is a :class:`matura.MaturaAPI` (anything with ``placement(tenant)`` and ``credentials(tenant)``).
    ``max_engines`` bounds the pools kept (least recently used go first; one in use is never closed), ``idle_seconds``
    closes unused ones, ``max_age`` is how long credentials are trusted before asking maturad again.
    """

    def __init__(self, api: Any, *, app: str | None = None, driver: str = "postgresql+asyncpg",
                 max_engines: int = 200, idle_seconds: float = 600.0, pool_size: int = 2, max_overflow: int = 3,
                 shared_pool_size: int = 10, shared_max_overflow: int = 10, max_age: float = 60.0,
                 engine_options: dict[str, Any] | None = None, session_options: dict[str, Any] | None = None):
        super().__init__(api, app=app, driver=driver, max_engines=max_engines, idle_seconds=idle_seconds,
                         pool_size=pool_size, max_overflow=max_overflow, shared_pool_size=shared_pool_size,
                         shared_max_overflow=shared_max_overflow, max_age=max_age, engine_options=engine_options,
                         session_options=session_options)
        self._locks: dict[str, asyncio.Lock] = {}
        self._closing: set[asyncio.Task[Any]] = set()

    async def credentials(self, tenant: Any) -> Credentials:
        """The runtime credentials of a ready tenant, from the cache or maturad."""
        tid = tenant_id_of(tenant)
        held = self.cache.fresh(tid)
        if held is not None:
            return held
        # one request per tenant at a time; a waiter that is cancelled or fails leaves the others to ask again
        async with self._locks.setdefault(tid, asyncio.Lock()):
            for _ in range(_ATTEMPTS):
                held = self.cache.fresh(tid)
                if held is not None:
                    return held
                generation = self.cache.generation(tid)
                try:
                    with no_retry():  # credentials already held serve instead, and a request is waiting
                        check_placement(tid, await self.api.placement(tid))
                        answer = Credentials.from_response(tid, await self.api.credentials(tid))
                except Exception as exc:  # noqa: BLE001 - _failed raises what it does not cover
                    return self._failed(tid, exc)
                if self.cache.put(tid, answer, generation):
                    return answer
            raise TenantNotReady(tid, "the organisation's data placement is changing; try again")

    async def _password(self, key: tuple[Any, ...], refused: str) -> str:
        """The password a pool's connections need now (see :mod:`matura.logins`)."""
        failure: Exception = TenantNotReady(str(key[0]), "the database refused the organisation's password")
        for tenant in self._whom(key, refused):
            try:
                answer = await self.credentials(tenant)
            except Exception as exc:  # noqa: BLE001 - another tenant of shared mode may still be asked
                failure = exc
                continue
            if answer.pool_key(tenant)[:-1] == key[:-1]:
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
            log_in_again(engine, lambda password: self._password(key, password))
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
            except Exception:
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

    def __init__(self, api: Any, *, app: str | None = None, driver: str = "postgresql+psycopg",
                 max_engines: int = 200, idle_seconds: float = 600.0, pool_size: int = 2, max_overflow: int = 3,
                 shared_pool_size: int = 10, shared_max_overflow: int = 10, max_age: float = 60.0,
                 engine_options: dict[str, Any] | None = None, session_options: dict[str, Any] | None = None):
        super().__init__(api, app=app, driver=driver, max_engines=max_engines, idle_seconds=idle_seconds,
                         pool_size=pool_size, max_overflow=max_overflow, shared_pool_size=shared_pool_size,
                         shared_max_overflow=shared_max_overflow, max_age=max_age, engine_options=engine_options,
                         session_options=session_options)
        self._locks: dict[str, threading.Lock] = {}

    def credentials(self, tenant: Any) -> Credentials:
        """The runtime credentials of a ready tenant, from the cache or maturad."""
        tid = tenant_id_of(tenant)
        held = self.cache.fresh(tid)
        if held is not None:
            return held
        with self._locks.setdefault(tid, threading.Lock()):
            for _ in range(_ATTEMPTS):
                held = self.cache.fresh(tid)
                if held is not None:
                    return held
                generation = self.cache.generation(tid)
                try:
                    with no_retry():  # credentials already held serve instead, and a request is waiting
                        check_placement(tid, self.api.placement(tid))
                        answer = Credentials.from_response(tid, self.api.credentials(tid))
                except Exception as exc:  # noqa: BLE001 - _failed raises what it does not cover
                    return self._failed(tid, exc)
                if self.cache.put(tid, answer, generation):
                    return answer
            raise TenantNotReady(tid, "the organisation's data placement is changing; try again")

    def _password(self, key: tuple[Any, ...], refused: str) -> str:
        """The password a pool's connections need now (see :mod:`matura.logins`)."""
        failure: Exception = TenantNotReady(str(key[0]), "the database refused the organisation's password")
        for tenant in self._whom(key, refused):
            try:
                answer = self.credentials(tenant)
            except Exception as exc:  # noqa: BLE001 - another tenant of shared mode may still be asked
                failure = exc
                continue
            if answer.pool_key(tenant)[:-1] == key[:-1]:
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
            log_in_again(engine, lambda password: self._password(key, password))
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
            except Exception:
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
        finally:
            self._dispose(self.pools.release(pool))

    def close(self) -> None:
        """Close every pool (those in use when their session ends)."""
        self._dispose(self.pools.close())

    def _dispose(self, engines: list[Any]) -> None:
        for engine in engines:
            with contextlib.suppress(Exception):
                engine.dispose()
