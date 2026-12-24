# SPDX-License-Identifier: Apache-2.0
"""Logging in again when the database server refuses a password Matura has just replaced (technical specification
§7.4): the password is asked for again and the connection retried, before the caller sees anything."""

from __future__ import annotations

import asyncio
import inspect
import time
from collections.abc import Callable
from typing import Any

from sqlalchemy import event
from sqlalchemy.util import await_only

#: Waits before each further attempt; the first retry is at once.
DELAYS = (0.0, 0.2, 1.0)


def refused_login(exc: BaseException) -> str | None:
    """``"refused"`` when the server turned the login away, ``"maybe"`` when the driver does not say why the server
    refused the connection (libpq), else None."""
    seen: BaseException | None = exc
    while seen is not None:
        state = getattr(seen, "sqlstate", None)
        if state in ("28P01", "28000"):
            return "refused"
        if state:
            return None
        seen = getattr(seen, "orig", None) or seen.__cause__
    text = str(exc)
    if "password authentication failed" in text or "is not permitted to log in" in text:
        return "refused"
    return "maybe" if type(exc).__name__ == "OperationalError" and "FATAL" in text else None


def log_in_again(engine: Any, renew: Callable[[str], Any],
                 failed: Callable[[Exception], None] | None = None) -> None:
    """Have ``engine`` (sync or async) retry a refused login with the password ``renew(refused password)`` answers
    (awaitable on an async engine). What ``renew`` raises, such as :class:`matura.TenantSuspended`, reaches the caller.
    ``failed`` sees every failure first and may raise what the caller gets instead.
    """
    held: list[str] = []

    def connect(dialect: Any, _record: Any, cargs: Any, cparams: Any) -> Any:
        params = dict(cparams)
        if held:
            params["password"] = held[0]
        for delay in (*DELAYS, None):
            try:
                connection = dialect.connect(*cargs, **params)
            except Exception as exc:
                if failed is not None:
                    failed(exc)
                why = refused_login(exc)
                if why is None or delay is None:
                    raise
                if delay:
                    if getattr(dialect, "is_async", False):
                        await_only(asyncio.sleep(delay))
                    else:
                        time.sleep(delay)
                fresh = renew(params.get("password", ""))
                if inspect.isawaitable(fresh):
                    fresh = await_only(fresh)
                if why == "maybe" and fresh == params.get("password"):
                    raise
                params["password"] = fresh
            else:
                held[:] = [params.get("password", "")]
                return connection
        raise AssertionError("unreachable")

    event.listen(getattr(engine, "sync_engine", engine), "do_connect", connect)
