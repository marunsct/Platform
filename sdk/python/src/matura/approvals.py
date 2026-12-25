# SPDX-License-Identifier: Apache-2.0
"""A person's approval of what an agent wants to do (technical specification §20.6).

The app asks, the person answers in Matura's portal, and the app acts once::

    await api.request_approval(p.tenant_id, id=run.id, person=p.user_id, agent=p.actor.sub,
                               permission="report.send", summary="Send the weekly report to the board")
    if await api.approved(p.tenant_id, run.id):      # waits for the answer, and uses it
        send(report)

Matura cannot stop an app that does not ask. The approval is on record only when the app asked for it.
"""

from __future__ import annotations

import asyncio
import time
from typing import Any

import httpx

from .errors import MaturaAPIError

#: How often ``approved`` asks for the answer, in seconds.
POLL = 2.0


def approval_body(id: Any, person: Any, agent: Any, permission: str, summary: str,
                  expires_in: int | None) -> dict[str, Any]:
    body = {"id": str(id), "person_id": str(person), "agent_id": str(agent), "permission": permission,
            "summary": summary}
    return body if expires_in is None else {**body, "expires_in": expires_in}


def _passing(exc: Exception) -> bool:
    """Whether asking again may help: maturad is away or busy."""
    if isinstance(exc, MaturaAPIError):
        return exc.status >= 500 or exc.status in (408, 425, 429)
    return isinstance(exc, httpx.TransportError)


def _deadline(timeout: float | None) -> float:
    return float("inf") if timeout is None else time.monotonic() + timeout


def _pause(deadline: float, exc: Exception | None) -> float:
    """How long to wait before asking again; 0 when the time is up."""
    asked = exc.retry_after or 0.0 if isinstance(exc, MaturaAPIError) else 0.0
    return min(max(POLL, asked), max(deadline - time.monotonic(), 0.0))


def _unusable(exc: MaturaAPIError) -> bool:
    return exc.status == 409 and exc.problem == "approval-not-usable"


async def wait_and_use(api: Any, tenant: str, id: Any, timeout: float | None, decided: asyncio.Event | None) -> bool:
    deadline = _deadline(timeout)
    while True:
        failure: Exception | None = None
        try:
            state = (await api.get_approval(tenant, id))["state"]
        except (MaturaAPIError, httpx.TransportError) as exc:
            if not _passing(exc):
                raise
            state, failure = "pending", exc
        if state == "approved":
            try:
                await api.use_approval(tenant, id)
            except MaturaAPIError as exc:
                if _unusable(exc):
                    return False
                raise
            return True
        if state != "pending" or not (pause := _pause(deadline, failure)):
            return False
        if decided is None or decided.is_set():  # set, and still pending: the event was for another request
            await asyncio.sleep(pause)
        else:
            try:
                await asyncio.wait_for(decided.wait(), pause)
            except TimeoutError:
                pass


def wait_and_use_sync(api: Any, tenant: str, id: Any, timeout: float | None) -> bool:
    deadline = _deadline(timeout)
    while True:
        failure: Exception | None = None
        try:
            state = api.get_approval(tenant, id)["state"]
        except (MaturaAPIError, httpx.TransportError) as exc:
            if not _passing(exc):
                raise
            state, failure = "pending", exc
        if state == "approved":
            try:
                api.use_approval(tenant, id)
            except MaturaAPIError as exc:
                if _unusable(exc):
                    return False
                raise
            return True
        if state != "pending" or not (pause := _pause(deadline, failure)):
            return False
        time.sleep(pause)
