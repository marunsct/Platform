# SPDX-License-Identifier: Apache-2.0
"""What routing needs to know about a tenant's data (technical specification §7.5): the errors a tenant can meet, the
credentials, the credential cache and the pool bookkeeping. No database driver here; :mod:`matura.db` uses it.

The one rule everything below serves: what was fetched for a tenant is only ever used for that tenant. Cache entries
are keyed by the tenant id, and only the pool of shared mode, whose role is the same for every shared tenant, is used
by more than one.
"""

from __future__ import annotations

import hashlib
import threading
import time
import uuid
from collections import OrderedDict
from collections.abc import Callable
from dataclasses import dataclass, field
from datetime import UTC, datetime
from typing import Any

import httpx

from .errors import problem_name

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

    def __init__(self, tenant: str, detail: str, state: str | None = None):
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
                   search_path=c.get("search_path") or None, expires_at=at)

    @property
    def search_path_setting(self) -> str:
        """The ``search_path`` of a schema tenant: its schema, then ``public``, where the provisioner puts the app's
        extensions. The tenant's role cannot create anything there, and without extensions it may not use it at all."""
        return '"' + str(self.search_path).replace('"', '""') + '", public'

    def pool_key(self, tenant: str) -> tuple[Any, ...]:
        """Which pool serves these credentials. Only shared-mode tenants can have the same key."""
        owner = None if self.mode == "shared" else tenant
        digest = hashlib.sha256(self.password.encode()).hexdigest()
        return (owner, self.mode, self.host, self.port, self.sslmode, self.database, self.user, digest)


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


@dataclass
class _Entry:
    credentials: Credentials
    refresh_at: float  # ask maturad again after this (monotonic seconds)
    stale_until: float  # while maturad cannot be reached, usable until this


class CredentialCache:
    """Credentials by tenant. Asked for again after ``max_age`` seconds or their ``expires_at``, whichever is first, so
    a suspension is noticed within ``max_age`` even if no event arrives. While maturad cannot be reached, credentials
    already held are used until ``expires_at``, at most ``STALE`` seconds after they were fetched. Thread safe."""

    RETRY = 5.0
    STALE = 3600.0

    def __init__(self, max_age: float = 60.0, clock: Callable[[], float] = time.monotonic):
        self.max_age = max_age
        self.clock = clock
        self._lock = threading.Lock()
        self._entries: dict[str, _Entry] = {}
        self._generation: dict[str, int] = {}

    def fresh(self, tenant: str) -> Credentials | None:
        with self._lock:
            e = self._entries.get(tenant)
            return e.credentials if e and self.clock() < e.refresh_at else None

    def stale(self, tenant: str) -> Credentials | None:
        """The credentials to go on with after a failure that may pass, and not to try again for a few seconds."""
        with self._lock:
            e = self._entries.get(tenant)
            now = self.clock()
            if not e or now >= e.stale_until:
                return None
            e.refresh_at = min(now + self.RETRY, e.stale_until)
            return e.credentials

    def generation(self, tenant: str) -> int:
        with self._lock:
            return self._generation.get(tenant, 0)

    def put(self, tenant: str, credentials: Credentials, generation: int) -> bool:
        """Keep an answer, unless the tenant was invalidated since ``generation`` was read: the answer may predate it."""
        with self._lock:
            if self._generation.get(tenant, 0) != generation:
                return False
            now = self.clock()
            left = (credentials.expires_at - datetime.now(UTC)).total_seconds() if credentials.expires_at else 0.0
            left = min(max(left, 0.0), self.STALE)
            self._entries[tenant] = _Entry(credentials, now + min(self.max_age, left), now + left)
            return True

    def drop(self, tenant: str) -> None:
        with self._lock:
            self._entries.pop(tenant, None)

    def expire(self, tenant: str, password: str) -> None:
        """The server refused this password: ask maturad again before it is used for another connection."""
        with self._lock:
            e = self._entries.get(tenant)
            if e and e.credentials.password == password:
                e.refresh_at = 0.0

    def invalidate(self, tenant: str) -> None:
        """Forget the tenant, including any answer still on its way."""
        with self._lock:
            self._entries.pop(tenant, None)
            self._generation[tenant] = self._generation.get(tenant, 0) + 1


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
    resources the caller must now close. Thread safe; it never closes or awaits anything itself."""

    def __init__(self, max_pools: int = 200, idle_seconds: float = 600.0,
                 clock: Callable[[], float] = time.monotonic):
        self.max_pools = max_pools
        self.idle_seconds = idle_seconds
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
            if previous is not None and previous != key:  # new password, server or mode: the old pool goes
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
            if pool.leases == 0 and (excess > 0 or now - pool.used_at >= self.idle_seconds):
                self._retire(key)
                if key[0] is not None and self._owned.get(key[0]) == key:
                    del self._owned[key[0]]
                excess -= 1

    def _take(self) -> list[Any]:
        done, self._done = self._done, []
        return done
