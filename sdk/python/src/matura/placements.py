# SPDX-License-Identifier: Apache-2.0
"""What routing needs to know about a tenant's data (technical specification §7.5): the errors a tenant can meet, the
credentials, the credential caches and the pool bookkeeping. No database driver here; :mod:`matura.db` uses it.

The one rule everything below serves: what was fetched for a tenant is only ever used for that tenant. Cache entries
are keyed by the tenant id, and only the pool of shared mode, whose role is the same for every shared tenant, is used
by more than one.
"""

from __future__ import annotations

import asyncio
import hashlib
import logging
import os
import threading
import time
import uuid
from collections import OrderedDict
from collections.abc import Awaitable, Callable
from dataclasses import dataclass, field
from datetime import UTC, datetime
from typing import Any

import httpx

from .errors import no_retry, problem_name

log = logging.getLogger("matura")

MODES = ("shared", "schema", "database")


class TenantError(Exception):
    """The tenant cannot be served now. ``status`` and ``problem`` say how to answer the request."""

    status = 503
    problem = "tenant-not-ready"
    retry_after: int | None = None

    def __init__(self, tenant: str | None, detail: str):
        super().__init__(detail)
        self.tenant = tenant
        self.detail = detail


class NoTenant(TenantError):
    """A tenant session was asked for without a tenant."""

    status = 403
    problem = "no-tenant"

    def __init__(self, detail: str = "no tenant: choose an organisation first"):
        super().__init__(None, detail)


class TenantNotReady(TenantError):
    """The tenant's placement is not ``ready`` for the app: answer 503 with ``Retry-After``."""

    retry_after = 5

    def __init__(self, tenant: str | None, detail: str, state: str | None = None):
        super().__init__(tenant, detail)
        self.state = state


class TenantSuspended(TenantError):
    """The tenant is suspended: Matura hands out no credentials for it."""

    status = 403
    problem = "tenant-suspended"


class RoutingError(Exception):
    """The tenant's data cannot be routed by the SDK (the app manages it itself, or maturad's answer makes no sense).
    This is a fault of the app or the installation, not something the caller can wait out."""


def tenant_id_of(principal: Any) -> str:
    """The canonical tenant id of a principal, or of a tenant id given as text or ``uuid.UUID``."""
    tid = principal if isinstance(principal, (str, uuid.UUID)) else getattr(principal, "tenant_id", None)
    if not tid:
        raise NoTenant
    try:
        return str(uuid.UUID(str(tid)))
    except ValueError:
        raise NoTenant(f"the tenant id {str(tid)[:64]!r} is not a UUID") from None


@dataclass(frozen=True)
class Credentials:
    """A connection to platform-managed storage (technical specification §7.4). Kept in memory only."""

    host: str
    port: int
    sslmode: str
    database: str
    user: str
    password: str = field(repr=False)
    mode: str
    search_path: str | None = None
    expires_at: datetime | None = None
    #: how many connections the tenant's own role may have open in all; 0: no limit, as in shared mode
    connection_limit: int = 0

    @classmethod
    def from_response(cls, tenant: str, c: dict[str, Any]) -> Credentials:
        # an empty field would make a driver fall back to the process's own PG* settings: refuse instead
        missing = [k for k in ("host", "port", "database", "user", "password", "mode") if not c.get(k)]
        if missing:
            raise RoutingError(f"credentials for tenant {tenant} are missing {', '.join(missing)}")
        if c["mode"] not in MODES:
            raise RoutingError(f"credentials for tenant {tenant} have the unknown mode {c['mode']!r}")
        if c["mode"] == "schema" and not c.get("search_path"):
            raise RoutingError(f"schema-mode credentials for tenant {tenant} name no schema")
        expires = c.get("expires_at")
        try:
            at = datetime.fromisoformat(str(expires)) if expires else None
        except ValueError:
            raise RoutingError(f"credentials for tenant {tenant} have an unreadable expires_at") from None
        return cls(host=str(c["host"]), port=int(c["port"]), sslmode=str(c.get("sslmode") or "require"),
                   database=str(c["database"]), user=str(c["user"]), password=str(c["password"]), mode=c["mode"],
                   search_path=c.get("search_path") or None, expires_at=at,
                   connection_limit=max(int(c.get("connection_limit") or 0), 0))

    @property
    def search_path_setting(self) -> str:
        """The ``search_path`` of a schema tenant: its schema, then ``public``, where the provisioner puts the app's
        extensions. The tenant's role cannot create anything there, and without extensions it may not use it at all."""
        return '"' + str(self.search_path).replace('"', '""') + '", public'

    def pool_key(self, tenant: str) -> tuple[Any, ...]:
        """Which pool serves these credentials. Only shared-mode tenants can have the same key. A changed password or
        connection limit, the last two, gets a new pool; the rest says which role on which server it is."""
        owner = None if self.mode == "shared" else tenant
        digest = hashlib.sha256(self.password.encode()).hexdigest()
        limit = 0 if owner is None else self.connection_limit
        return (owner, self.mode, self.host, self.port, self.sslmode, self.database, self.user, digest, limit)


def check_placement(tenant: str, placement: dict[str, Any], states: tuple[str, ...] = ("ready",)) -> None:
    """Refuse a placement that is not the tenant's, that the app manages itself, or that is not in one of ``states``."""
    if str(placement.get("tenant_id", "")).lower() != tenant:
        raise RoutingError(f"maturad answered with another tenant's placement when asked for {tenant}")
    state = str(placement.get("state") or "")
    if state not in states:
        raise TenantNotReady(tenant, f"the organisation's data is not ready yet (placement {state or 'unknown'})", state)
    if placement.get("manager") != "platform":
        raise RoutingError(f"the app manages tenant {tenant}'s storage itself: connect to it with your own code")


def classify(tenant: str, exc: Exception) -> tuple[TenantError | None, bool]:
    """What a failed call to maturad means: the tenant error to raise (or None), and whether it may pass, so that
    credentials already held may still be used."""
    if isinstance(exc, httpx.HTTPStatusError):
        status = exc.response.status_code
        try:
            body = exc.response.json()
            typ, detail = str(body.get("type") or ""), str(body.get("detail") or "")
        except (ValueError, AttributeError):
            typ, detail = "", ""
        name = problem_name(typ)
        if name.endswith("tenant-suspended"):
            return TenantSuspended(tenant, detail or "the organisation is suspended"), False
        if name.endswith("tenant-not-ready") or status in (404, 409):
            return TenantNotReady(tenant, detail or "the organisation's data is not ready yet"), False
        # a customer who takes their key away means it: nothing sealed under it is used from memory either
        return None, (status == 429 or status >= 500) and not name.startswith("tenant-key")
    return None, isinstance(exc, httpx.TransportError)


def passes(tenant: str, exc: BaseException) -> bool:
    """Whether what failed may pass by itself: maturad cannot be reached or gave no answer in time."""
    return isinstance(exc, TimeoutError) or (isinstance(exc, Exception) and classify(tenant, exc)[1])


@dataclass(eq=False)
class _Entry:
    credentials: Any
    refresh_at: float  # renew beside the callers after this (monotonic seconds)
    wait_at: float  # callers wait for the renewal after this
    valid_until: float


@dataclass(eq=False)
class _Flight:
    """One fetch, for everyone who waits for it."""

    owner: Any  # the event loop, or the process, it runs in
    done: Any  # an asyncio.Event or a threading.Event
    credentials: Any = None
    error: Exception | None = None
    runner: Any = None  # keeps an asyncio.Task alive

    def result(self) -> Any:
        if self.error is not None:
            raise self.error.with_traceback(None)  # others raise it too
        return self.credentials


class _CredentialCache:
    """What maturad answered for each tenant: :class:`CredentialCache` and :class:`SyncCredentialCache`.

    Credentials are given at once until they are ``max_age`` seconds old, and from three quarters of that on they are
    renewed beside the callers, one fetch per tenant at a time. So a tenant in steady use never waits, and what maturad
    decided meanwhile (a suspension) holds within ``max_age``. Older ones wait for their renewal, and are given only
    while maturad cannot be reached, until they expire or are ``LIMIT`` old. A refusal takes them away and is
    remembered for a moment.

    ``fetch(tenant)`` asks maturad. ``refused`` is told of each tenant whose credentials were dropped because maturad
    refused it. ``changing`` is the refusal of a tenant that was forgotten each time it was fetched.
    """

    #: The pause after a refresh that failed because maturad could not be reached.
    RETRY = 5.0
    #: The longest a refusal answers without asking maturad again.
    REMEMBERED = 5.0
    #: How long credentials are used at most while maturad cannot be reached.
    LIMIT = 3600.0
    #: How long a caller waits for the renewal of credentials older than ``max_age`` but still valid: a maturad that has
    #: not answered by then counts as one that cannot be reached.
    PATIENCE = 1.0
    #: The longest one fetch takes (:class:`SyncCredentialCache`: the API client's timeout says).
    FETCH_TIME = 10.0
    #: How often an answer that an event made doubtful is asked for again.
    ATTEMPTS = 3
    #: How many remembered refusals there are before the expired ones are cleared out.
    SWEPT = 1000

    def __init__(self, fetch: Callable[[str], Any], max_age: float = 60.0, *,
                 refused: Callable[[str], Any] | None = None,
                 changing: str = "the organisation's data placement is changing; try again",
                 clock: Callable[[], float] = time.monotonic):
        self.max_age = max_age
        self.clock = clock
        self._fetch = fetch
        self._refused = refused
        self._changing = changing
        self._pid = os.getpid()
        self._lock = threading.Lock()
        self._entries: dict[str, _Entry] = {}
        self._refusals: dict[str, tuple[Exception, float]] = {}
        self._generation: dict[str, int] = {}
        self._flights: dict[str, _Flight] = {}

    def expire(self, tenant: str, password: str) -> None:
        """The server refused this password: ask maturad again before it is used for another connection."""
        with self._lock:
            e = self._entries.get(tenant)
            if e and e.credentials.password == password:
                e.refresh_at = e.wait_at = float("-inf")

    def invalidate(self, tenant: str) -> None:
        """Forget the tenant, a refusal included, and do not use an answer still on its way."""
        with self._lock:
            self._entries.pop(tenant, None)
            self._refusals.pop(tenant, None)
            self._generation[tenant] = self._generation.get(tenant, 0) + 1

    def _look(self, tenant: str, owner: Any, event: Callable[[], Any]) -> tuple[_Entry | None, _Flight | None, bool, bool]:
        """What is held of the tenant, the fetch under way, whether the caller must start it, and whether to wait for
        it. Raises a refusal that is remembered."""
        with self._lock:
            now = self.clock()
            refusal = self._refusals.get(tenant)
            if refusal is not None and now < refusal[1]:
                raise refusal[0].with_traceback(None)
            e = self._entries.get(tenant)
            if e is not None and now >= e.valid_until:
                e = None
            if e is not None and now < e.refresh_at:
                return e, None, False, False
            flight = self._flights.get(tenant)
            new = flight is None or flight.owner != owner  # one of a loop, or a parent process, that is gone never ends
            if new:
                flight = self._flights[tenant] = _Flight(owner, event())
            return e, flight, new, e is None or now >= e.wait_at

    def _enough(self, tenant: str, e: _Entry) -> bool:
        """A caller has waited long enough: whether it may have what is held (not when it was forgotten meanwhile)."""
        with self._lock:
            if self._entries.get(tenant) is not e:
                return False
            e.wait_at = self.clock() + self.RETRY
            return True

    def _asked(self, tenant: str) -> int:
        with self._lock:
            return self._generation.get(tenant, 0)

    def _settle(self, tenant: str, flight: _Flight, generation: int, answer: Any, failure: Exception | None) -> bool:
        """Keep what a fetch brought and say what its callers get; False when it may predate :meth:`invalidate`."""
        verdict: Exception | None = None
        passing = False
        if failure is not None:
            verdict, passing = classify(tenant, failure)
            passing = passing or isinstance(failure, TimeoutError)
            if verdict is not None:
                verdict.__cause__ = failure
            else:
                verdict = failure
        with self._lock:
            if self._generation.get(tenant, 0) != generation:
                return False
            now = self.clock()
            if verdict is None:
                left = (answer.expires_at - datetime.now(UTC)).total_seconds() if answer.expires_at else 0.0
                left = max(left, 0.0)
                age = min(self.max_age, left)
                self._entries[tenant] = _Entry(answer, now + age * 0.75, now + age, now + min(left, self.LIMIT))
                self._refusals.pop(tenant, None)
                flight.credentials = answer
            elif passing:
                e = self._entries.get(tenant)
                if e is not None and now < e.valid_until:
                    e.refresh_at, e.wait_at = now + self.RETRY, e.valid_until
                    flight.credentials = e.credentials
                    log.warning("matura: cannot refresh the credentials of tenant %s, using those held: %s", tenant,
                                failure)
                else:
                    self._entries.pop(tenant, None)
                    flight.error = verdict
            else:
                self._entries.pop(tenant, None)
                asked = getattr(verdict, "retry_after", None) if isinstance(verdict, TenantError) else None
                if len(self._refusals) >= self.SWEPT:
                    self._refusals = {t: r for t, r in self._refusals.items() if now < r[1]}
                self._refusals[tenant] = (verdict, now + min(asked or self.REMEMBERED, self.REMEMBERED))
                flight.error = verdict
        if verdict is not None and not passing and self._refused is not None:
            self._refused(tenant)
        return True

    def _land(self, tenant: str, flight: _Flight) -> None:
        """The flight is over, whatever came of it."""
        with self._lock:
            if self._flights.get(tenant) is flight:
                del self._flights[tenant]
        if flight.credentials is None and flight.error is None:
            flight.error = TenantNotReady(tenant, self._changing)
        flight.done.set()


class CredentialCache(_CredentialCache):
    """Credentials by tenant, for code on one event loop; ``fetch`` is awaited."""

    _fetch: Callable[[str], Awaitable[Any]]

    async def get(self, tenant: str) -> Any:
        """The tenant's credentials, or raises why there are none."""
        loop = asyncio.get_running_loop()
        e, flight, new, wait = self._look(tenant, loop, asyncio.Event)
        if new:
            assert flight is not None
            flight.runner = loop.create_task(self._fly(tenant, flight))  # a caller that is cancelled does not end it
        if e is not None:
            if not wait:
                return e.credentials
            try:
                await asyncio.wait_for(flight.done.wait(), self.PATIENCE)
            except TimeoutError:
                if self._enough(tenant, e):
                    return e.credentials
        await flight.done.wait()
        return flight.result()

    async def _fly(self, tenant: str, flight: _Flight) -> None:
        try:
            for _ in range(self.ATTEMPTS):
                generation, answer, failure = self._asked(tenant), None, None
                try:
                    with no_retry():  # credentials already held serve instead, and a caller is waiting
                        answer = await asyncio.wait_for(self._fetch(tenant), self.FETCH_TIME)
                except Exception as exc:  # noqa: BLE001 - _settle says what it means
                    failure = exc
                if self._settle(tenant, flight, generation, answer, failure):
                    return
        finally:
            self._land(tenant, flight)


class SyncCredentialCache(_CredentialCache):
    """Credentials by tenant, for threads: each fetch runs on one of its own. Thread safe."""

    def get(self, tenant: str) -> Any:
        """The tenant's credentials, or raises why there are none."""
        if self._pid != os.getpid():  # a forked worker has none of its parent's threads, which may have held the lock
            self._lock, self._pid = threading.Lock(), os.getpid()
        e, flight, new, wait = self._look(tenant, self._pid, threading.Event)
        if new:
            assert flight is not None
            try:
                threading.Thread(target=self._fly, args=(tenant, flight), daemon=True, name="matura-credentials").start()
            except RuntimeError:  # no more threads, or the interpreter is shutting down
                self._fly(tenant, flight)
        if e is not None:
            if not wait or (not flight.done.wait(self.PATIENCE) and self._enough(tenant, e)):
                return e.credentials
        flight.done.wait()
        return flight.result()

    def _fly(self, tenant: str, flight: _Flight) -> None:
        try:
            for _ in range(self.ATTEMPTS):
                generation, answer, failure = self._asked(tenant), None, None
                try:
                    with no_retry():
                        answer = self._fetch(tenant)
                except Exception as exc:  # noqa: BLE001 - _settle says what it means
                    failure = exc
                if self._settle(tenant, flight, generation, answer, failure):
                    return
        finally:
            self._land(tenant, flight)


def event_tenant(event: dict[str, Any]) -> str | None:
    """The tenant whose cached routing an event makes doubtful: tenant, placement and app enablement changes."""
    data = event.get("data") or {}
    obj = data.get("object")
    if obj not in ("tenant", "placement", "tenant_app"):
        return None
    payload = data.get(obj)
    if not isinstance(payload, dict):
        return None
    try:
        return str(uuid.UUID(str(payload.get("id" if obj == "tenant" else "tenant_id"))))
    except ValueError:
        return None


@dataclass(eq=False)
class Pool:
    key: tuple[Any, ...]
    resource: Any
    leases: int = 0
    used_at: float = 0.0
    retired: bool = False


class PoolRegistry:
    """The pools in use, least recently used first. A pool is only closed when nobody holds it: every method returns the
    resources the caller must now close. Thread safe; it never closes or awaits anything itself.

    A pool unused for ``idle_seconds`` is closed; ``shared_idle_seconds`` is for one that several tenants use (its key
    names no owner), and the same when left out."""

    def __init__(self, max_pools: int = 200, idle_seconds: float = 600.0,
                 clock: Callable[[], float] = time.monotonic, *, shared_idle_seconds: float | None = None):
        self.max_pools = max_pools
        self.idle_seconds = idle_seconds
        self.shared_idle_seconds = idle_seconds if shared_idle_seconds is None else shared_idle_seconds
        self.clock = clock
        self._lock = threading.Lock()
        self._pools: OrderedDict[tuple[Any, ...], Pool] = OrderedDict()
        self._owned: dict[str, tuple[Any, ...]] = {}  # tenant -> the pool that is its alone
        self._done: list[Any] = []
        self.closed = False

    def __len__(self) -> int:
        with self._lock:
            return len(self._pools)

    def lease(self, tenant: str, key: tuple[Any, ...], create: Callable[[], Any]) -> tuple[Pool, list[Any]]:
        with self._lock:
            if self.closed:
                raise RuntimeError("the tenant router is closed")
            previous = self._owned.get(tenant)
            if previous is not None and previous != key:  # new password, limit, server or mode: the old pool goes
                self._retire(previous)
                del self._owned[tenant]
            pool = self._pools.get(key)
            if pool is None:
                pool = self._pools[key] = Pool(key, create())
            if key[0] == tenant:
                self._owned[tenant] = key
            pool.leases += 1
            pool.used_at = self.clock()
            self._pools.move_to_end(key)
            self._sweep()
            return pool, self._take()

    def release(self, pool: Pool) -> list[Any]:
        with self._lock:
            pool.leases -= 1
            pool.used_at = self.clock()
            if pool.retired and pool.leases == 0:
                self._done.append(pool.resource)
            self._sweep()
            return self._take()

    def forget(self, tenant: str) -> None:
        """Retire the pool that is the tenant's alone (never the shared one). Closed by a later call."""
        with self._lock:
            key = self._owned.pop(tenant, None)
            if key is not None:
                self._retire(key)

    def drain(self) -> list[Any]:
        with self._lock:
            return self._take()

    def close(self) -> list[Any]:
        """Retire every pool; those still held are returned by the release that frees them."""
        with self._lock:
            self.closed = True
            for key in list(self._pools):
                self._retire(key)
            self._owned.clear()
            return self._take()

    def _retire(self, key: tuple[Any, ...]) -> None:
        pool = self._pools.pop(key, None)
        if pool is None:
            return
        pool.retired = True
        if pool.leases == 0:
            self._done.append(pool.resource)

    def _sweep(self) -> None:
        now = self.clock()
        excess = len(self._pools) - self.max_pools
        for key, pool in list(self._pools.items()):
            idle = self.shared_idle_seconds if key[0] is None else self.idle_seconds
            if pool.leases == 0 and (excess > 0 or now - pool.used_at >= idle):
                self._retire(key)
                if key[0] is not None and self._owned.get(key[0]) == key:
                    del self._owned[key[0]]
                excess -= 1

    def _take(self) -> list[Any]:
        done, self._done = self._done, []
        return done
