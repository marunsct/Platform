# SPDX-License-Identifier: Apache-2.0
"""The app's own actions in the organisation's audit log (technical specification §13.5).

:meth:`matura.MaturaAPI.record_audit` (and the same on :class:`matura.SyncMaturaAPI`) writes events at once.
:class:`AuditQueue` sends them beside the request, so that a request never waits for maturad::

    audit = AuditQueue(api)          # one per process, made when the app starts
    audit.add(p.tenant_id, AuditEvent("note.exported", summary="Exported 3 notes", person=p.user_id))
    await audit.close()              # when the app stops

Name people with ``person`` and never in ``id``, ``summary`` or ``data``: once a person is erased, the audit log hides
their name and address only where they are a whole value, not inside a sentence.
"""

from __future__ import annotations

import asyncio
import hashlib
import json
import logging
import uuid
from collections.abc import Iterable, Mapping
from dataclasses import dataclass, field
from datetime import UTC, datetime
from typing import Any

from .errors import MaturaAPIError, no_retry

log = logging.getLogger("matura")

#: The most events one call takes.
MAX_BATCH = 50
#: The most events an :class:`AuditQueue` holds; a further one is dropped.
MAX_WAITING = 1000
#: How long an event waits for others of its organisation, in seconds.
INTERVAL = 10.0
#: The waits before a batch that could not be sent is tried again, in seconds; the last one repeats.
RETRY_WAITS = (1.0, 5.0, 30.0, 60.0)
#: How long :meth:`AuditQueue.close` tries, in seconds.
CLOSE_TIMEOUT = 5.0
#: How often dropped events are logged at most, in seconds.
DROP_LOG_EVERY = 60.0


@dataclass(frozen=True)
class AuditEvent:
    """One action of the app. ``name`` is one to four words joined by dots (``note.exported``). ``person`` is the id of
    the member who did it, ``agent`` that of the agent or service account that did it (for ``person``, when both are
    given); without either the app did it. ``outcome`` is ``"refused"`` when the app refused what was asked. ``id`` is
    the app's own id for what happened (an :class:`AuditQueue` makes one), ``time`` when it happened, with a time zone,
    and ``data`` a small object with anything else (at most 4,096 bytes)."""

    name: str
    id: str | None = None
    summary: str | None = None
    person: Any = None
    agent: Any = None
    outcome: str | None = None
    time: datetime | str | None = None
    data: Mapping[str, Any] | None = None


def audit_body(event: AuditEvent | Mapping[str, Any]) -> dict[str, Any]:
    """The event as maturad takes it. A mapping has maturad's own names: ``for`` is the person."""
    if isinstance(event, AuditEvent):
        event = {"id": event.id, "name": event.name, "summary": event.summary, "for": event.person,
                 "agent": event.agent, "outcome": event.outcome, "time": event.time, "data": event.data}
    body = {k: v for k, v in event.items() if v is not None}
    for k in ("id", "for", "agent"):
        if k in body:
            body[k] = str(body[k])
    if isinstance(at := body.get("time"), datetime):
        if at.utcoffset() is None:
            raise ValueError("the time of an audit event needs a time zone")
        body["time"] = at.isoformat()
    return body


def audit_request(tenant: str, events: Iterable[AuditEvent | Mapping[str, Any]]) -> tuple[dict[str, Any], dict[str, str]]:
    """The body of a call and its headers. The ``Idempotency-Key`` is made from the tenant and the body, so the same
    events sent again are recorded once (for 24 hours), and a corrected event is not taken for the one refused."""
    body = {"events": [audit_body(e) for e in events]}
    said = f"{tenant}\n{json.dumps(body, separators=(',', ':'), ensure_ascii=False, allow_nan=False)}"
    return body, {"Idempotency-Key": hashlib.sha256(said.encode("utf-8", "surrogatepass")).hexdigest()}


def _refused_event(exc: MaturaAPIError, size: int) -> int | None:
    """The place in the batch of the one event maturad refused it for."""
    if exc.status != 422:
        return None
    try:
        at = exc.response.json().get("event")
    except (ValueError, AttributeError):
        return None
    return at if type(at) is int and 0 <= at < size else None


def _temporary(exc: MaturaAPIError) -> bool:
    return exc.status >= 500 or exc.status in (408, 425, 429) or exc.problem == "idempotency-in-flight"


@dataclass(eq=False)
class _Lane:
    """The events of one organisation. ``batch`` was sent and is sent again as it is until maturad answers."""

    tenant: str
    waiting: list[dict[str, Any]] = field(default_factory=list)
    batch: list[dict[str, Any]] = field(default_factory=list)
    failures: int = 0
    timer: asyncio.TimerHandle | None = None
    task: asyncio.Task[None] | None = None


class AuditQueue:
    """Sends audit events beside the caller, in batches of up to 50 for each organisation: after 10 seconds, or at once
    when 50 wait. A batch that cannot be sent is tried again after 1, 5 and 30 seconds and then every minute. An event
    maturad refuses is dropped, and its id and the reason are logged; the others of its batch are sent. At most 1,000
    events wait, in memory: a further one is dropped. ``dropped`` counts what was not recorded.

    Make one per process, inside the event loop, and ``await close()`` when the app stops. ``client`` is a
    :class:`matura.MaturaAPI`. ``add`` may also be called from the threads the loop's app runs synchronous routes in;
    code without an event loop calls ``SyncMaturaAPI.record_audit``."""

    def __init__(self, client: Any):
        self.client = client
        self.dropped = 0
        self._lanes: dict[str, _Lane] = {}
        self._size = 0
        self._closed = False
        self._stopped = False
        self._logged: float | None = None
        self._loop = _running()

    def add(self, tenant: str, event: AuditEvent | Mapping[str, Any]) -> None:
        """Put an event in the queue and return at once. It gets an id and the time when it has none. It is copied:
        changing its ``data`` later changes nothing. An event that cannot be written as JSON is dropped and logged."""
        running = _running()
        loop = self._loop = self._loop or running
        if loop is None:
            raise RuntimeError("AuditQueue needs a running event loop; synchronous code calls SyncMaturaAPI.record_audit")
        body: dict[str, Any] | None = None
        try:
            if not tenant:
                raise ValueError("a tenant id is required")
            body = audit_body(event)
            body.setdefault("id", str(uuid.uuid4()))
            body.setdefault("time", datetime.now(UTC).isoformat())
            body = json.loads(json.dumps(body, allow_nan=False))
        except (TypeError, ValueError, AttributeError, RecursionError) as exc:
            log.error("matura: an audit event was dropped: %s", exc)
            body = None
        if loop is running:
            self._put(tenant, body)
        else:
            loop.call_soon_threadsafe(self._put, tenant, body)

    async def flush(self) -> bool:
        """Send what waits now. Returns when each batch was sent, refused or could not be sent, and whether nothing is
        left waiting."""
        await asyncio.gather(*(self._flush_lane(lane) for lane in list(self._lanes.values())))
        return self._size == 0

    async def close(self) -> None:
        """Send what waits, for at most 5 seconds. What could not be sent by then is lost, and logged. Events added
        from now on are dropped."""
        self._closed = True
        try:
            async with asyncio.timeout(CLOSE_TIMEOUT):
                while not await self.flush():
                    await asyncio.sleep(RETRY_WAITS[0])
        except TimeoutError:
            pass
        self._stopped = True
        tasks = [lane.task for lane in self._lanes.values() if lane.task]
        for lane in self._lanes.values():
            if lane.timer:
                lane.timer.cancel()
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        if self._size:
            log.error("matura: %d audit events could not be sent before the queue closed", self._size)
            self.dropped += self._size
        self._lanes.clear()
        self._size = 0

    def _put(self, tenant: str, body: dict[str, Any] | None) -> None:
        if body is None:
            self.dropped += 1
            return
        if self._closed or self._size >= MAX_WAITING:
            self.dropped += 1
            now = asyncio.get_running_loop().time()
            if self._logged is None or now - self._logged >= DROP_LOG_EVERY:
                self._logged = now
                log.error("matura: an audit event was dropped, as the queue is %s (%d dropped so far)",
                          "closed" if self._closed else "full", self.dropped)
            return
        lane = self._lanes.get(tenant)
        if lane is None:
            lane = self._lanes[tenant] = _Lane(tenant)
        lane.waiting.append(body)
        self._size += 1
        if len(lane.waiting) >= MAX_BATCH and not lane.failures:
            self._start(lane)
        elif lane.timer is None and lane.task is None:
            self._later(lane, INTERVAL)

    def _later(self, lane: _Lane, seconds: float) -> None:
        lane.timer = asyncio.get_running_loop().call_later(seconds, self._start, lane)

    def _start(self, lane: _Lane) -> asyncio.Task[None]:
        if lane.timer:
            lane.timer.cancel()
            lane.timer = None
        if lane.task is None:
            lane.task = asyncio.get_running_loop().create_task(self._drain(lane))
        return lane.task

    async def _flush_lane(self, lane: _Lane) -> None:
        # asyncio.wait leaves the task running when the caller of flush is cancelled
        if lane.task:
            await asyncio.wait({lane.task})
        if lane.batch or lane.waiting:
            await asyncio.wait({self._start(lane)})

    async def _drain(self, lane: _Lane) -> None:
        """Sends what waited when it began, and what comes meanwhile only by whole batches."""
        left, pause = len(lane.batch) + len(lane.waiting), None
        try:
            while pause is None and (lane.batch or (lane.waiting and (left > 0 or len(lane.waiting) >= MAX_BATCH))):
                if not lane.batch:
                    lane.batch, lane.waiting = lane.waiting[:MAX_BATCH], lane.waiting[MAX_BATCH:]
                before = len(lane.batch)
                pause = await self._send(lane)
                left -= before - len(lane.batch)
                self._size -= before - len(lane.batch)
        finally:
            lane.task = None
            if not self._stopped:
                if lane.batch or lane.waiting:
                    self._later(lane, INTERVAL if pause is None else pause)
                else:
                    self._lanes.pop(lane.tenant, None)

    async def _send(self, lane: _Lane) -> float | None:
        """Sends the batch once, and takes from it what is settled. Returns how long to wait when it has to be sent
        again."""
        try:
            with no_retry():
                await self.client.record_audit(lane.tenant, lane.batch)
        except MaturaAPIError as exc:
            if _temporary(exc):
                return self._again(lane, exc, exc.retry_after or 0.0)
            at = _refused_event(exc, len(lane.batch))
            refused = lane.batch if at is None else [lane.batch.pop(at)]
            if at is None:
                lane.batch = []
            self.dropped += len(refused)
            log.error("matura: maturad refused audit events of the organisation %s, which are dropped: %s (ids %s)",
                      lane.tenant, exc.detail or exc, json.dumps([e["id"] for e in refused]))
        except Exception as exc:  # noqa: BLE001 - maturad could not be reached; whatever it is, the events are kept
            return self._again(lane, exc, 0.0)
        else:
            lane.batch = []
        lane.failures = 0
        return None

    def _again(self, lane: _Lane, exc: Exception, asked: float) -> float:
        pause = max(RETRY_WAITS[min(lane.failures, len(RETRY_WAITS) - 1)], asked)
        lane.failures += 1
        if lane.failures == 1:
            log.warning("matura: %d audit events could not be sent and are tried again: %r", len(lane.batch), exc)
        return pause


def _running() -> asyncio.AbstractEventLoop | None:
    try:
        return asyncio.get_running_loop()
    except RuntimeError:
        return None
