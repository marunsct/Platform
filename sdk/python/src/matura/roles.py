# SPDX-License-Identifier: Apache-2.0
"""The permissions of an app's roles, for tokens that carry ``perms_ref`` instead of ``perms`` (contract §2)."""

from __future__ import annotations

import json
import threading
import time
from collections.abc import Callable, Iterable
from typing import Any

#: How long the role table is kept in memory, in seconds.
ROLES_TTL = 60.0

_QUERY = "SELECT name, permissions FROM matura_app_role WHERE status = 'active'"


class _Table:
    def __init__(self, begin: Callable[[], Any], *, clock: Callable[[], float] = time.monotonic):
        self._begin = begin
        self._clock = clock
        self._held: dict[str, list[str]] | None = None
        self._read_at = 0.0

    def _fresh(self) -> bool:
        return self._held is not None and self._clock() - self._read_at < ROLES_TTL

    def _keep(self, rows: Iterable[Any]) -> None:
        # an array in PostgreSQL, JSON text in SQLite
        self._held = {name: list(json.loads(p) if isinstance(p, str) else p) for name, p in rows}
        self._read_at = self._clock()

    def _of(self, roles: Iterable[str]) -> list[str]:
        held = self._held or {}
        return [p for r in roles for p in held.get(r, ())]


class RolePermissions(_Table):
    """Reads the permissions of the app's roles from ``matura_app_role`` and keeps them for 60 seconds:
    ``Verifier(..., role_permissions=RolePermissions(engine.begin))``, with an async SQLAlchemy engine.

    Roles are the app's, not a tenant's: with contract tables in every tenant's storage, any one that is kept current
    will do. Synchronous code uses :class:`SyncRolePermissions`."""

    async def __call__(self, roles: Iterable[str]) -> list[str]:
        if not self._fresh():
            from sqlalchemy import text

            async with self._begin() as conn:
                self._keep((await conn.execute(text(_QUERY))).all())
        return self._of(roles)


class SyncRolePermissions(_Table):
    """:class:`RolePermissions` for a synchronous engine. Thread-safe."""

    def __init__(self, begin: Callable[[], Any], *, clock: Callable[[], float] = time.monotonic):
        super().__init__(begin, clock=clock)
        self._lock = threading.Lock()  # held while the table is read: the others wait for the answer

    def __call__(self, roles: Iterable[str]) -> list[str]:
        with self._lock:
            if not self._fresh():
                from sqlalchemy import text

                with self._begin() as conn:
                    self._keep(conn.execute(text(_QUERY)).all())
            return self._of(roles)
