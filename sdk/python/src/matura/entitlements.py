# SPDX-License-Identifier: Apache-2.0
"""Plan entitlements, usage and quotas (technical specification §22).

The calls are :meth:`matura.MaturaAPI.entitlements`, :meth:`~matura.MaturaAPI.record_usage` and
:meth:`~matura.MaturaAPI.consume_quota` (and the same on :class:`matura.SyncMaturaAPI`). :class:`EntitlementCache` and
:class:`SyncEntitlementCache` make a feature check cost nothing on most requests::

    features = EntitlementCache(api)          # one per process
    if await features.has(principal.tenant_id, "export"):
        ...
    quota = await api.consume_quota(tenant, Usage(id=job.id, meter="runs", quantity=1))
    if not quota.allowed:
        ...
"""

from __future__ import annotations

import asyncio
import os
import threading
import time
from collections import OrderedDict
from collections.abc import Callable, Mapping
from dataclasses import dataclass
from datetime import datetime
from typing import Any

from .errors import no_retry

#: The longest pause after a failed fetch (``ttl`` when that is shorter).
BACKOFF = 5.0
#: Bounds one fetch of :class:`EntitlementCache`, in seconds.
FETCH_TIMEOUT = 10.0


def _time(value: str) -> datetime:
    return datetime.fromisoformat(value)


@dataclass(frozen=True)
class MeterUsage:
    """One meter's use in its current period."""

    meter: str  # <app>.<name>
    period: str  # month, day or total
    period_start: datetime
    used: int
    limit: int | None  # None: unlimited
    hard: bool


@dataclass(frozen=True)
class TenantEntitlements:
    """A tenant's plan, features and this app's meters. ``version`` changes when the plan or its overrides do."""

    tenant_id: str
    features: Mapping[str, bool]
    meters: tuple[MeterUsage, ...]
    version: int
    plan: Mapping[str, str] | None = None  # id, name

    def has(self, feature: str) -> bool:
        """Whether the tenant's plan turns a feature on."""
        return bool(self.features.get(feature))

    @classmethod
    def from_response(cls, r: Mapping[str, Any]) -> TenantEntitlements:
        meters = tuple(MeterUsage(m["meter"], m["period"], _time(m["period_start"]), int(m["used"]), m.get("limit"),
                                  bool(m.get("hard"))) for m in r.get("meters") or [])
        return cls(r["tenant_id"], dict(r.get("features") or {}), meters, int(r.get("version") or 0), r.get("plan"))


@dataclass(frozen=True)
class Usage:
    """Usage to report or to consume. ``meter`` is the app's own name (``runs``); ``id`` makes a retry count once.
    ``time`` is when it happened (default: now; with a time zone)."""

    id: str
    meter: str
    quantity: int
    time: datetime | str | None = None


@dataclass(frozen=True)
class Quota:
    """The answer to a quota consume."""

    allowed: bool
    meter: str
    used: int
    limit: int | None
    remaining: int | None
    period: str
    duplicate: bool = False  # this id was consumed before

    @classmethod
    def from_response(cls, r: Mapping[str, Any]) -> Quota:
        return cls(bool(r["allowed"]), r["meter"], int(r["used"]), r.get("limit"), r.get("remaining"), r["period"],
                   bool(r.get("duplicate")))


def usage_body(usage: Usage | Mapping[str, Any]) -> dict[str, Any]:
    u = usage if isinstance(usage, Usage) else Usage(**usage)
    body: dict[str, Any] = {"id": u.id, "meter": u.meter, "quantity": u.quantity}
    if isinstance(u.time, datetime):
        if u.time.utcoffset() is None:
            raise ValueError("the time of a usage event needs a time zone")
        body["time"] = u.time.isoformat()
    elif u.time:
        body["time"] = u.time
    return body


def usage_results(r: Mapping[str, Any]) -> dict[str, str]:
    return {x["id"]: x["status"] for x in r.get("results") or []}


@dataclass(eq=False)
class _Entry:
    value: TenantEntitlements | None = None  # None: never fetched
    at: float = 0.0  # when value was fetched
    error: Exception | None = None  # why the last fetch failed; None after a success
    failed_at: float = 0.0
    pending: Any = None  # the fetch in flight: an asyncio.Task or a threading.Event

    def succeeded(self, value: TenantEntitlements, now: float) -> None:
        self.value, self.at, self.error = value, now, None

    def failed(self, error: Exception, now: float) -> None:
        self.error, self.failed_at = error, now


class _Cache:
    def __init__(self, api: Any, *, ttl: float = 30.0, max_tenants: int = 10_000,
                 clock: Callable[[], float] = time.monotonic):
        self.api = api
        self.ttl = ttl if ttl > 0 else 30.0
        self.max_tenants = max_tenants if max_tenants > 0 else 10_000
        self._clock = clock
        self._lock = threading.Lock()
        self._entries: OrderedDict[str, _Entry] = OrderedDict()  # the tenant asked for last is at the end

    def _entry(self, tenant: str) -> _Entry:
        """The tenant's entry, made (with room for it) when there is none. ``_lock`` is held."""
        entry = self._entries.get(tenant)
        if entry is not None:
            self._entries.move_to_end(tenant)
            return entry
        while len(self._entries) >= self.max_tenants:
            self._entries.popitem(last=False)
        entry = self._entries[tenant] = _Entry()
        return entry

    def _due(self, entry: _Entry) -> bool:
        if entry.error is not None:
            return self._clock() - entry.failed_at >= min(self.ttl, BACKOFF)
        return entry.value is None or self._clock() - entry.at >= self.ttl

    @staticmethod
    def _answer(entry: _Entry) -> TenantEntitlements:
        if entry.value is not None:
            return entry.value
        assert entry.error is not None
        raise entry.error.with_traceback(None)

    def last_error(self, tenant: str) -> Exception | None:
        """Why the tenant's entitlements could not be refreshed, while the cache answers with older ones."""
        with self._lock:
            entry = self._entries.get(str(tenant))
            return entry.error if entry else None

    def forget(self, tenant: str) -> None:
        """Drop a tenant's cached entitlements (on ``matura.tenant.updated``, a plan change): the next ``get`` fetches
        them again, and waits."""
        with self._lock:
            self._entries.pop(str(tenant), None)


class EntitlementCache(_Cache):
    """Keeps each tenant's entitlements for ``ttl`` seconds. Older ones are returned at once and refreshed beside the
    caller, one fetch per tenant at a time, so only a tenant the cache does not hold waits for maturad. While maturad
    cannot be reached the older entry is returned (see :meth:`last_error`) and the next fetch is not made for 5 seconds
    (``ttl`` when shorter). It holds at most ``max_tenants``; the one asked for longest ago makes room.

    ``api`` is a :class:`matura.MaturaAPI`. For synchronous code, :class:`SyncEntitlementCache`.
    """

    async def get(self, tenant: str) -> TenantEntitlements:
        """The tenant's entitlements; raises why they cannot be fetched only for a tenant never seen."""
        tenant = str(tenant)
        loop = asyncio.get_running_loop()
        with self._lock:
            entry = self._entry(tenant)
            task = entry.pending
            if task is not None and (task.done() or task.get_loop() is not loop):
                task = None
            if task is None and self._due(entry):
                task = entry.pending = loop.create_task(self._fetch(tenant, entry))
            if entry.value is not None or task is None:
                return self._answer(entry)
        await asyncio.shield(task)  # a caller that gives up does not fail the fetch for the others
        return self._answer(entry)

    async def _fetch(self, tenant: str, entry: _Entry) -> None:
        try:
            with no_retry():
                value = await asyncio.wait_for(self.api.entitlements(tenant), FETCH_TIMEOUT)
        except Exception as exc:  # noqa: BLE001 - kept, and given to whoever has nothing else
            entry.failed(exc, self._clock())
        else:
            entry.succeeded(value, self._clock())

    async def has(self, tenant: str, feature: str) -> bool:
        """Checks a feature through the cache (False when unknown)."""
        try:
            return (await self.get(tenant)).has(feature)
        except Exception:  # noqa: BLE001
            return False


class SyncEntitlementCache(_Cache):
    """:class:`EntitlementCache` for synchronous code, with a :class:`matura.SyncMaturaAPI`; refreshes run on a thread
    of their own, bounded by the API client's timeout. Thread safe."""

    _pid = 0

    def get(self, tenant: str) -> TenantEntitlements:
        """The tenant's entitlements; raises why they cannot be fetched only for a tenant never seen."""
        tenant = str(tenant)
        if self._pid != os.getpid():  # a forked worker has none of its parent's threads
            self._pid, self._lock, self._entries = os.getpid(), threading.Lock(), OrderedDict()
        with self._lock:
            entry = self._entry(tenant)
            done = entry.pending
            if (done is None or done.is_set()) and self._due(entry):
                done = entry.pending = threading.Event()
                threading.Thread(target=self._fetch, args=(tenant, entry, done), daemon=True,
                                 name="matura-entitlements").start()
            if entry.value is not None or done is None or done.is_set():
                return self._answer(entry)
        done.wait()
        return self._answer(entry)

    def _fetch(self, tenant: str, entry: _Entry, done: threading.Event) -> None:
        try:
            with no_retry():
                entry.succeeded(self.api.entitlements(tenant), self._clock())
        except Exception as exc:  # noqa: BLE001
            entry.failed(exc, self._clock())
        finally:
            done.set()

    def has(self, tenant: str, feature: str) -> bool:
        """Checks a feature through the cache (False when unknown)."""
        try:
            return self.get(tenant).has(feature)
        except Exception:  # noqa: BLE001
            return False
