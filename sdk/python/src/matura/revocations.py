# SPDX-License-Identifier: Apache-2.0
"""Instant revocation (technical specification §21): refuse tokens Matura revoked before they expire."""

from __future__ import annotations

import asyncio
import threading
import time
from collections.abc import Callable
from datetime import datetime
from typing import Any

from .errors import no_retry

#: How long a revocation matters at least: the longest token lifetime plus skew, with margin (seconds). An installation
#: that accepts longer tokens says so when the set is loaded, and the set then keeps them longer.
REVOCATION_WINDOW = 15 * 60
#: How far the clock that sets a token's ``iat`` may be ahead of the one that sets ``not_before`` (seconds); maturad
#: allows the same.
REVOCATION_SKEW = 5


def _ts(v: Any) -> float:
    if isinstance(v, (int, float)):
        return float(v)
    s = str(v)
    if s.endswith("Z"):
        s = s[:-1] + "+00:00"
    return datetime.fromisoformat(s).timestamp()


def _dated(r: dict[str, Any]) -> float | None:
    """When a revocation takes effect, or None when it does not say so readably."""
    try:
        return _ts(r["not_before"])
    except (KeyError, ValueError):
        return None


def covers(r: dict[str, Any], claims: dict[str, Any]) -> bool:
    """Whether revocation ``r`` stops a token with ``claims``: sub (or act.sub) is its user (with ``actor_id``: sub is
    its user and act.sub that agent), tid its tenant when it names one, sid its session when it names one, and iat is
    at most 5 seconds after not_before. A token without iat counts as issued before it."""
    act = claims.get("act") or {}
    act_sub = act.get("sub") if isinstance(act, dict) else None
    if r.get("actor_id"):
        if r.get("user_id") != claims.get("sub") or act_sub != r["actor_id"]:
            return False
    elif r.get("user_id") not in (claims.get("sub"), act_sub):
        return False
    if r.get("tenant_id") and r["tenant_id"] != claims.get("tid"):
        return False
    if r.get("session_id") and r["session_id"] != claims.get("sid"):
        return False
    iat = claims.get("iat")
    return not isinstance(iat, (int, float)) or iat <= _ts(r["not_before"]) + REVOCATION_SKEW


class Revocations:
    """Recent revocations a :class:`matura.Verifier` consults (``Verifier(..., revocations=revs)``).

    Fill it at start with ``await revs.load(api)`` and keep it current with ``revs.apply(event)`` (the webhook router
    and :class:`matura.Sync` do this when given ``revocations=``) or, without webhooks, with ``revs.poll(api)``.
    Synchronous code calls ``revs.load_sync(api)`` and ``revs.poll_in_thread(api)`` with a :class:`matura.SyncMaturaAPI`.
    The set is per process and fail-open: a process that has not heard of a revocation accepts the token until it
    expires (contract §2.2). Thread-safe.
    """

    def __init__(self, now: Any = time.time):
        self._by_id: dict[str, dict[str, Any]] = {}
        self._lock = threading.Lock()
        self._now = now
        self._window = REVOCATION_WINDOW

    def add(self, *revocations: dict[str, Any]) -> None:
        with self._lock:
            cutoff = self._now() - self._window
            for k in [k for k, r in self._by_id.items() if _ts(r["not_before"]) < cutoff]:
                del self._by_id[k]
            for r in revocations:
                at = _dated(r)
                if r.get("id") and r.get("user_id") and at is not None and at >= cutoff:
                    self._by_id[r["id"]] = r

    def apply(self, event: dict[str, Any]) -> bool:
        """Add the revocation a ``matura.revocation.created`` event carries; other events are ignored."""
        if event.get("type") != "matura.revocation.created":
            return False
        data = event.get("data") or {}
        r = data.get("revocation")
        if not isinstance(r, dict):
            return False
        self.add(r)
        return True

    def revoked(self, claims: dict[str, Any]) -> bool:
        with self._lock:
            return any(covers(r, claims) for r in self._by_id.values())

    def __len__(self) -> int:
        with self._lock:
            return len(self._by_id)

    async def load(self, api: Any) -> None:
        """Fetch the app's recent revocations (``GET /v1/apps/{app}/revocations``) through a :class:`MaturaAPI`. The set
        keeps revocations as long as the answer's ``window_seconds`` says, never less than :data:`REVOCATION_WINDOW`."""
        self._loaded(await api.revocations())

    def load_sync(self, api: Any) -> None:
        """:meth:`load` through a :class:`SyncMaturaAPI`."""
        self._loaded(api.revocations())

    def _loaded(self, page: dict[str, Any]) -> None:
        with self._lock:
            self._window = max(REVOCATION_WINDOW, int(page.get("window_seconds") or 0))
        self.add(*page.get("items") or [])

    async def poll(self, api: Any, interval: float = 5.0,
                   on_error: Callable[[Exception], Any] | None = None) -> None:
        """Call :meth:`load` now and every ``interval`` seconds until the task is cancelled (for apps without
        webhooks). A failed load keeps what is held and goes to ``on_error`` when set; the next one tries again.

        ``task = asyncio.create_task(revs.poll(api))``, and ``task.cancel()`` at shutdown."""
        if interval <= 0:
            interval = 5.0
        while True:
            try:
                with no_retry():  # the next round is the retry
                    await self.load(api)
            except Exception as exc:  # noqa: BLE001 - polling must outlive any failed load
                if on_error is not None:
                    on_error(exc)
            await asyncio.sleep(interval)

    def poll_in_thread(self, api: Any, interval: float = 5.0,
                       on_error: Callable[[Exception], Any] | None = None) -> threading.Event:
        """:meth:`poll` for synchronous code: a daemon thread calls :meth:`load_sync` now and every ``interval`` seconds
        until the event returned is set. Threads do not survive a fork: call it in each worker process."""
        if interval <= 0:
            interval = 5.0
        stop = threading.Event()

        def run() -> None:
            while not stop.is_set():
                try:
                    with no_retry():  # the next round is the retry
                        self.load_sync(api)
                except Exception as exc:  # noqa: BLE001 - polling must outlive any failed load
                    if on_error is not None:
                        on_error(exc)
                stop.wait(interval)

        threading.Thread(target=run, name="matura-revocations", daemon=True).start()
        return stop
