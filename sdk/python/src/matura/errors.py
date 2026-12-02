# SPDX-License-Identifier: Apache-2.0
"""Errors of calls to maturad, and when such a call is made again.

Every API call that maturad answers with an error status raises :class:`MaturaAPIError`, which is also an
:class:`httpx.HTTPStatusError`. Test its ``problem`` (``"tenant-suspended"``, ``"rate-limited"``, …) rather than the
text of ``detail``.

Calls that are safe to repeat are made again, 3 times by default, after 429, 502, 503 and 504 and after a connection
that failed: every GET and PUT, the POSTs that only read or that repeat harmlessly (credentials, data keys, permission
checks and relation writes, usage and quotas, which count each event id once), and the remaining POSTs because they
carry an ``Idempotency-Key``, made anew for each call. The wait is the answer's ``Retry-After``, or else a short random
and growing one; a call gives up rather than wait more than 30 seconds in all. A request that timed out is not made
again. Give the client ``retries=0``, or use :func:`no_retry`, to make each request once.
"""

from __future__ import annotations

import asyncio
import contextlib
import random
import time
import uuid
from collections.abc import Awaitable, Callable, Iterator
from contextvars import ContextVar
from datetime import UTC, datetime
from email.utils import parsedate_to_datetime

import httpx

from ._version import __version__

USER_AGENT = f"matura-sdk-python/{__version__}"

DEFAULT_RETRIES = 3
#: The most one call waits between its attempts, in seconds, all waits together.
MAX_RETRY_WAIT = 30.0
_BACKOFF = 0.2
_RETRY_STATUSES = frozenset({429, 502, 503, 504})
# a connection that failed or broke; a timeout is not among them: repeating one multiplies the wait
_BROKEN = (httpx.NetworkError, httpx.RemoteProtocolError)

_OFF: ContextVar[bool] = ContextVar("matura_no_retry", default=False)


class MaturaAPIError(httpx.HTTPStatusError):
    """maturad answered with an error status.

    ``problem`` is the problem document's ``type`` without its ``urn:matura:problem:`` prefix (``""`` when there is
    none; see :func:`problem_name`), ``detail`` its detail, and ``retry_after`` the seconds of the answer's
    ``Retry-After`` (``None`` without one).
    """

    def __init__(self, response: httpx.Response, request: httpx.Request | None = None):
        self.status = response.status_code
        self.problem, self.detail = _problem_of(response)
        self.retry_after = _retry_after(response.headers.get("retry-after"))
        request = request or response.request
        said = ": ".join(s for s in (self.problem, self.detail) if s)
        super().__init__(f"{request.method} {request.url.path}: HTTP {self.status}" + (f": {said}" if said else ""),
                         request=request, response=response)


#: Starts the type of every problem document maturad answers: ``urn:matura:problem:<name>``.
PROBLEM_TYPE_PREFIX = "urn:matura:problem:"


def problem_name(kind: object) -> str:
    """The name in a problem document's ``type``: what follows :data:`PROBLEM_TYPE_PREFIX`. Of a type in the earlier
    form, an https URI (``https://matura.dev/problems/<name>``, as earlier maturad releases answer), it is the last
    path segment, so that this SDK reads the answers of both. ``""`` for ``about:blank`` and for no type."""
    if not isinstance(kind, str):
        return ""
    if kind.startswith(PROBLEM_TYPE_PREFIX):
        return kind[len(PROBLEM_TYPE_PREFIX):]
    if kind == "about:blank":
        return ""
    return kind.rstrip("/").rsplit("/", 1)[-1]


def _problem_of(response: httpx.Response) -> tuple[str, str]:
    try:
        body = response.json()
        kind, detail = body.get("type"), body.get("detail")
    except (ValueError, AttributeError):
        return "", ""
    return problem_name(kind), detail if isinstance(detail, str) else ""


def _retry_after(value: str | None) -> float | None:
    """The seconds a ``Retry-After`` header asks for (it holds a number of seconds or a date)."""
    if not value:
        return None
    value = value.strip()
    if value.isascii() and value.isdigit():
        return float(value)
    try:
        at = parsedate_to_datetime(value)
    except (TypeError, ValueError):
        return None
    if at.tzinfo is None:
        at = at.replace(tzinfo=UTC)
    return max((at - datetime.now(UTC)).total_seconds(), 0.0)


@contextlib.contextmanager
def no_retry() -> Iterator[None]:
    """Calls made in this block (in this task or thread) are made once: for a caller that has an answer of its own for
    a maturad it cannot reach, and no time to wait."""
    token = _OFF.set(True)
    try:
        yield
    finally:
        _OFF.reset(token)


class _Attempts:
    """The attempts of one call: its headers, and how long to wait before the next one."""

    def __init__(self, method: str, safe: bool, retries: int):
        self.headers = {"User-Agent": USER_AGENT}
        self.keyed = method == "POST" and not safe
        if self.keyed:
            self.headers["Idempotency-Key"] = str(uuid.uuid4())
        self.left = 0 if _OFF.get() else max(retries, 0)
        self.made = 0
        self.waited = 0.0

    def wait(self, response: httpx.Response | None) -> float | None:
        """Seconds to wait before making the call again after this answer (``None``: after a failed connection), or
        None when it is not made again."""
        asked = None
        if response is not None:
            # 409 idempotency-in-flight: an earlier attempt of this very call is still running
            running = (self.keyed and response.status_code == 409
                       and _problem_of(response)[0] == "idempotency-in-flight")
            if response.status_code not in _RETRY_STATUSES and not running:
                return None
            asked = _retry_after(response.headers.get("retry-after"))
        if self.made >= self.left:
            return None
        pause = asked if asked is not None else _BACKOFF * 2 ** self.made * random.uniform(0.5, 1.0)
        if self.waited + pause > MAX_RETRY_WAIT:
            return None
        self.made += 1
        self.waited += pause
        return pause


async def send(method: str, request: Callable[[dict[str, str]], Awaitable[httpx.Response]], *, safe: bool,
               retries: int) -> httpx.Response:
    """Make a call through ``request`` (given the headers to add), again as described above; returns the last answer."""
    attempts = _Attempts(method, safe, retries)
    while True:
        try:
            response = await request(dict(attempts.headers))
        except _BROKEN:
            pause = attempts.wait(None)
            if pause is None:
                raise
        else:
            pause = attempts.wait(response)
            if pause is None:
                return response
        await asyncio.sleep(pause)


def send_sync(method: str, request: Callable[[dict[str, str]], httpx.Response], *, safe: bool,
              retries: int) -> httpx.Response:
    """:func:`send` for synchronous code."""
    attempts = _Attempts(method, safe, retries)
    while True:
        try:
            response = request(dict(attempts.headers))
        except _BROKEN:
            pause = attempts.wait(None)
            if pause is None:
                raise
        else:
            pause = attempts.wait(response)
            if pause is None:
                return response
        time.sleep(pause)
