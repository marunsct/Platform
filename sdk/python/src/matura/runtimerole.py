# SPDX-License-Identifier: Apache-2.0
"""Shared mode needs a database role that row-level security binds: checks for the role an app connects as."""

from __future__ import annotations

import logging
import weakref
from typing import Any

log = logging.getLogger("matura")

_QUERY = """SELECT current_user::text, r.rolsuper, r.rolbypassrls,
    coalesce((SELECT pg_has_role(current_user, c.relowner, 'USAGE') FROM pg_class c
        WHERE c.oid = to_regclass('matura_tenant')), false)
    FROM pg_roles r WHERE r.rolname = current_user"""


class RuntimeRoleError(Exception):
    """Row-level security does not bind the database role, so in shared mode it reads and writes every tenant's rows."""


def _judge(row: Any) -> None:
    role, superuser, bypass, owner = row
    why = ("is a superuser" if superuser else "has BYPASSRLS" if bypass else "owns matura_tenant" if owner else "")
    if why:
        raise RuntimeRoleError(f'row-level security does not bind this database role: "{role}" {why}; connect the app '
                               "as a role that owns no tables")


async def check_runtime_role(conn: Any) -> None:
    """Raise :class:`RuntimeRoleError` when the role of an async SQLAlchemy connection (PostgreSQL) is a superuser, has
    ``BYPASSRLS``, or owns ``matura_tenant`` (itself or as a member of the owner). Shared mode needs two roles: the
    owner of the tables for migrations, the webhook receiver and :class:`matura.Sync`, and another, which this checks,
    for the app's requests."""
    from sqlalchemy import text

    _judge((await conn.execute(text(_QUERY))).one())


def check_runtime_role_sync(conn: Any) -> None:
    """:func:`check_runtime_role` for a synchronous connection."""
    from sqlalchemy import text

    _judge(conn.execute(text(_QUERY)).one())


# the engines whose role was checked: once each
_checked: weakref.WeakSet[Any] = weakref.WeakSet()


async def check_role_once(engine: Any) -> None:
    """Check the role of an async engine that serves shared tenants once, and log an error when row-level security does
    not bind it. It refuses nothing. For the tenant routers, after a session that succeeded."""
    key = engine.sync_engine
    if key in _checked:
        return
    _checked.add(key)
    try:
        async with engine.connect() as conn:
            await check_runtime_role(conn)
    except RuntimeRoleError as exc:
        log.error("matura: tenants are not kept apart: %s", exc)
    except Exception:  # noqa: BLE001 - not known: the next session asks again
        _checked.discard(key)


def check_role_once_sync(engine: Any) -> None:
    """:func:`check_role_once` for a synchronous engine."""
    if engine in _checked:
        return
    _checked.add(engine)
    try:
        with engine.connect() as conn:
            check_runtime_role_sync(conn)
    except RuntimeRoleError as exc:
        log.error("matura: tenants are not kept apart: %s", exc)
    except Exception:  # noqa: BLE001 - not known: the next session asks again
        _checked.discard(engine)
