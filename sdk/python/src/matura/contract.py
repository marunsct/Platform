# SPDX-License-Identifier: Apache-2.0
"""The ``matura_*`` contract tables and the version rule that keeps them current (contract §3, §5).

Every change, from a webhook, the change feed, a snapshot or a token, goes through :meth:`Contract.apply`, which keeps
a row only when its ``version`` is newer than the stored one. Order and duplicates therefore do not matter.

Works with SQLAlchemy connections, sync (:class:`sqlalchemy.engine.Connection`) or async
(:class:`sqlalchemy.ext.asyncio.AsyncConnection`), on PostgreSQL (``matura.contract.v1``) and SQLite (tests and
local editions, no row-level security).
"""

from __future__ import annotations

import inspect
import json
import uuid
from collections.abc import Awaitable, Callable
from datetime import UTC, datetime
from typing import Any

CONTRACT_VERSION = "matura.contract.v1"
#: The most rows one :meth:`Contract.prune_inbox` deletes.
PRUNE_BATCH = 10_000

_PG = """
CREATE TABLE IF NOT EXISTS matura_tenant (
    id uuid PRIMARY KEY, slug text NOT NULL UNIQUE, name text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('company','shared','personal')),
    status text NOT NULL CHECK (status IN ('provisioning','active','suspended','deleting','deleted')),
    plan text, data_mode text NOT NULL CHECK (data_mode IN ('shared','schema','database')),
    version bigint NOT NULL, updated_at timestamptz NOT NULL, placement_version bigint NOT NULL DEFAULT 0);
ALTER TABLE matura_tenant ADD COLUMN IF NOT EXISTS placement_version bigint NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS matura_workspace (
    id uuid PRIMARY KEY, tenant_id uuid NOT NULL REFERENCES matura_tenant(id), name text NOT NULL,
    status text NOT NULL CHECK (status IN ('active','archived','deleted')), is_default boolean NOT NULL DEFAULT false,
    version bigint NOT NULL, updated_at timestamptz NOT NULL, UNIQUE (tenant_id, id));
CREATE TABLE IF NOT EXISTS matura_user (
    id uuid PRIMARY KEY, email text, email_verified boolean NOT NULL DEFAULT false, display_name text,
    avatar_url text, locale text,
    kind text NOT NULL DEFAULT 'human' CHECK (kind IN ('human','service','agent')),
    status text NOT NULL CHECK (status IN ('active','deactivated','deleted')),
    version bigint NOT NULL, updated_at timestamptz NOT NULL);
CREATE TABLE IF NOT EXISTS matura_membership (
    tenant_id uuid NOT NULL REFERENCES matura_tenant(id), user_id uuid NOT NULL REFERENCES matura_user(id),
    tenant_role text NOT NULL CHECK (tenant_role IN ('owner','admin','billing','member')),
    status text NOT NULL CHECK (status IN ('active','deactivated','removed')), joined_at timestamptz NOT NULL,
    version bigint NOT NULL, updated_at timestamptz NOT NULL, PRIMARY KEY (tenant_id, user_id));
CREATE TABLE IF NOT EXISTS matura_role_grant (
    id uuid PRIMARY KEY, tenant_id uuid NOT NULL REFERENCES matura_tenant(id), workspace_id uuid,
    subject_type text NOT NULL CHECK (subject_type IN ('user','group','service_account')), subject_id uuid NOT NULL,
    role text NOT NULL, status text NOT NULL CHECK (status IN ('active','revoked')),
    version bigint NOT NULL, updated_at timestamptz NOT NULL,
    FOREIGN KEY (tenant_id, workspace_id) REFERENCES matura_workspace(tenant_id, id));
CREATE INDEX IF NOT EXISTS matura_role_grant_subject ON matura_role_grant (tenant_id, subject_id) WHERE status = 'active';
CREATE TABLE IF NOT EXISTS matura_app_role (
    name text PRIMARY KEY, description text, permissions text[] NOT NULL, is_default boolean NOT NULL DEFAULT false,
    status text NOT NULL CHECK (status IN ('active','deleted')), version bigint NOT NULL, updated_at timestamptz NOT NULL);
CREATE TABLE IF NOT EXISTS matura_sync_cursor (stream text PRIMARY KEY, cursor text NOT NULL, synced_at timestamptz NOT NULL);
CREATE TABLE IF NOT EXISTS matura_inbox (event_id text PRIMARY KEY, received_at timestamptz NOT NULL);
CREATE INDEX IF NOT EXISTS matura_inbox_received ON matura_inbox (received_at);
CREATE TABLE IF NOT EXISTS matura_contract (version text PRIMARY KEY, applied_at timestamptz NOT NULL);
"""

_PG_RLS = """
ALTER TABLE matura_tenant ENABLE ROW LEVEL SECURITY; ALTER TABLE matura_tenant NO FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON matura_tenant;
CREATE POLICY tenant_isolation ON matura_tenant USING (id = nullif(current_setting('matura.tenant_id', true), '')::uuid);
ALTER TABLE matura_workspace ENABLE ROW LEVEL SECURITY; ALTER TABLE matura_workspace NO FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON matura_workspace;
CREATE POLICY tenant_isolation ON matura_workspace USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid);
ALTER TABLE matura_membership ENABLE ROW LEVEL SECURITY; ALTER TABLE matura_membership NO FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON matura_membership;
CREATE POLICY tenant_isolation ON matura_membership USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid);
ALTER TABLE matura_role_grant ENABLE ROW LEVEL SECURITY; ALTER TABLE matura_role_grant NO FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON matura_role_grant;
CREATE POLICY tenant_isolation ON matura_role_grant USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid);
ALTER TABLE matura_user ENABLE ROW LEVEL SECURITY; ALTER TABLE matura_user NO FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS token_user ON matura_user;
CREATE POLICY token_user ON matura_user FOR INSERT
    WITH CHECK (version = 0 AND nullif(current_setting('matura.tenant_id', true), '') IS NOT NULL);
DROP POLICY IF EXISTS tenant_isolation ON matura_user;
CREATE POLICY tenant_isolation ON matura_user USING (EXISTS (SELECT 1 FROM matura_membership m
    WHERE m.user_id = matura_user.id AND m.tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid));
"""

_SQLITE = """
CREATE TABLE IF NOT EXISTS matura_tenant (
    id text PRIMARY KEY, slug text NOT NULL UNIQUE, name text NOT NULL, kind text NOT NULL, status text NOT NULL,
    plan text, data_mode text NOT NULL, version integer NOT NULL, updated_at text NOT NULL,
    placement_version integer NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS matura_workspace (
    id text PRIMARY KEY, tenant_id text NOT NULL REFERENCES matura_tenant(id), name text NOT NULL,
    status text NOT NULL, is_default boolean NOT NULL DEFAULT 0, version integer NOT NULL, updated_at text NOT NULL,
    UNIQUE (tenant_id, id));
CREATE TABLE IF NOT EXISTS matura_user (
    id text PRIMARY KEY, email text, email_verified boolean NOT NULL DEFAULT 0, display_name text, avatar_url text,
    locale text, kind text NOT NULL DEFAULT 'human', status text NOT NULL, version integer NOT NULL,
    updated_at text NOT NULL);
CREATE TABLE IF NOT EXISTS matura_membership (
    tenant_id text NOT NULL REFERENCES matura_tenant(id), user_id text NOT NULL REFERENCES matura_user(id),
    tenant_role text NOT NULL, status text NOT NULL, joined_at text NOT NULL, version integer NOT NULL,
    updated_at text NOT NULL, PRIMARY KEY (tenant_id, user_id));
CREATE TABLE IF NOT EXISTS matura_role_grant (
    id text PRIMARY KEY, tenant_id text NOT NULL REFERENCES matura_tenant(id), workspace_id text,
    subject_type text NOT NULL, subject_id text NOT NULL, role text NOT NULL, status text NOT NULL,
    version integer NOT NULL, updated_at text NOT NULL);
CREATE INDEX IF NOT EXISTS matura_role_grant_subject ON matura_role_grant (tenant_id, subject_id);
CREATE TABLE IF NOT EXISTS matura_app_role (
    name text PRIMARY KEY, description text, permissions text NOT NULL, is_default boolean NOT NULL DEFAULT 0,
    status text NOT NULL, version integer NOT NULL, updated_at text NOT NULL);
CREATE TABLE IF NOT EXISTS matura_sync_cursor (stream text PRIMARY KEY, cursor text NOT NULL, synced_at text NOT NULL);
CREATE TABLE IF NOT EXISTS matura_inbox (event_id text PRIMARY KEY, received_at text NOT NULL);
CREATE INDEX IF NOT EXISTS matura_inbox_received ON matura_inbox (received_at);
CREATE TABLE IF NOT EXISTS matura_contract (version text PRIMARY KEY, applied_at text NOT NULL);
"""


def ddl(dialect: str, *, rls: bool = False) -> list[str]:
    """The contract DDL as separate statements. ``rls`` adds the shared-mode policies (PostgreSQL only)."""
    if dialect == "postgresql":
        sql = _PG + (_PG_RLS if rls else "")
    elif dialect == "sqlite":
        sql = _SQLITE
    else:
        raise ValueError(f"contract tables for {dialect} ship in docs/contract (TS7e); use postgresql or sqlite here")
    return [s.strip() for s in sql.split(";") if s.strip()]


class InvalidEvent(ValueError):
    """The event lacks a field the contract needs, or has one that cannot be read (answer 400; nothing was written)."""


class _Fields(dict[str, Any]):
    """An event's object: ``p["name"]`` is a field it must have."""

    def __init__(self, obj: str, values: dict[str, Any]):
        super().__init__(values)
        self._obj = obj

    def __getitem__(self, key: str) -> Any:
        value = self.get(key)
        if value is None:
            raise InvalidEvent(f"the {self._obj} in this event has no {key}")
        return value


Hook = Callable[[Any, dict[str, Any]], Awaitable[None] | None]


class _Dialect:
    def __init__(self, name: str):
        self.pg = name == "postgresql"

    def id(self, v: Any) -> Any:
        if v is None or v == "":
            return None
        return uuid.UUID(str(v)) if self.pg else str(v)

    def ts(self, v: Any) -> Any:
        if v is None:
            dt = datetime.now(UTC)
        elif isinstance(v, datetime):
            dt = v
        else:
            dt = datetime.fromisoformat(str(v))
        return dt if self.pg else dt.isoformat()

    def arr(self, v: list[str] | None) -> Any:
        return list(v or []) if self.pg else json.dumps(list(v or []))


# Once a placement is applied, data_mode is the placement's (it has its own version), not the tenant's default.
_KEEP_PLACED_MODE = {"data_mode": "CASE WHEN t.placement_version > 0 THEN t.data_mode ELSE excluded.data_mode END"}


def _upsert(table: str, key: list[str], cols: dict[str, Any],
            sets_override: dict[str, str] | None = None) -> tuple[str, dict[str, Any]]:
    names = list(cols)
    over = sets_override or {}
    sets = ", ".join(f"{c} = {over.get(c, 'excluded.' + c)}" for c in names if c not in key)
    sql = (f"INSERT INTO {table} AS t ({', '.join(names)}) VALUES ({', '.join(':' + c for c in names)}) "
           f"ON CONFLICT ({', '.join(key)}) DO UPDATE SET {sets} WHERE t.version < excluded.version")
    return sql, cols


# matura_user's primary key is its only unique one. Naming it as the conflict target would make PostgreSQL ask that the
# new row be visible, which in shared mode a user is not before the membership that follows (see the RLS policies).
_NO_TARGET = ""


def _placeholder(table: str, cols: dict[str, Any], key: str) -> tuple[str, dict[str, Any]]:
    names = list(cols)
    target = f"({key}) " if key else ""
    sql = (f"INSERT INTO {table} ({', '.join(names)}) VALUES ({', '.join(':' + c for c in names)}) "
           f"ON CONFLICT {target}DO NOTHING")
    return sql, cols


class Contract:
    """Applies Matura changes to the contract tables, and runs the app's hooks in the same transaction.

    ``on(object_or_type, hook)`` registers a hook for an object (``"membership"``) or an exact event type
    (``"matura.tenant.deleting"``); hooks receive ``(connection, event)`` and may be async on async connections.
    """

    def __init__(self, dialect: str = "postgresql"):
        self.dialect = dialect
        self._d = _Dialect(dialect)
        self._hooks: dict[str, list[Hook]] = {}

    def on(self, key: str, hook: Hook) -> Hook:
        self._hooks.setdefault(key, []).append(hook)
        return hook

    # --- statements -------------------------------------------------------------------------------------------------

    def _tenant_stub(self, tid: Any) -> tuple[str, dict[str, Any]]:
        d = self._d
        return _placeholder("matura_tenant", {"id": d.id(tid), "slug": str(tid), "name": str(tid), "kind": "company",
                                              "status": "active", "plan": None, "data_mode": "shared", "version": 0,
                                              "updated_at": d.ts(None)}, "id")

    def _user_stub(self, uid: Any) -> tuple[str, dict[str, Any]]:
        d = self._d
        return _placeholder("matura_user", {"id": d.id(uid), "email": None, "email_verified": False,
                                            "display_name": None, "locale": None, "kind": "human",
                                            "status": "active", "version": 0, "updated_at": d.ts(None)}, _NO_TARGET)

    def statements(self, event: dict[str, Any]) -> list[tuple[str, dict[str, Any]]]:
        """The SQL that applies one event (CloudEvents envelope as Matura sends it). Raises :class:`InvalidEvent`."""
        try:
            return self._statements(event)
        except InvalidEvent:
            raise
        except (KeyError, TypeError, ValueError, AttributeError) as exc:
            raise InvalidEvent(f"this event cannot be read: {exc}") from exc

    def _statements(self, event: dict[str, Any]) -> list[tuple[str, dict[str, Any]]]:
        d = self._d
        data = event.get("data") or {}
        obj = data.get("object")
        version = int(data.get("version") or 0)
        p = data.get(obj) if obj else None
        if not isinstance(p, dict):
            return []
        p = _Fields(str(obj), p)
        typ = event.get("type", "")
        if obj == "tenant":
            return [_upsert("matura_tenant", ["id"], {
                "id": d.id(p["id"]), "slug": p["slug"], "name": p["name"], "kind": p.get("kind") or "company",
                "status": p["status"], "plan": p.get("plan"),
                "data_mode": p.get("data_mode") or p.get("data_mode_default") or "shared",
                "version": version, "updated_at": d.ts(p.get("updated_at"))}, _KEEP_PLACED_MODE)]
        if obj == "workspace":
            return [self._tenant_stub(p["tenant_id"]), _upsert("matura_workspace", ["id"], {
                "id": d.id(p["id"]), "tenant_id": d.id(p["tenant_id"]), "name": p["name"], "status": p["status"],
                "is_default": bool(p.get("is_default")), "version": version, "updated_at": d.ts(p.get("updated_at"))})]
        if obj == "user":
            return [_upsert("matura_user", ["id"], {
                "id": d.id(p["id"]), "email": p.get("email"), "email_verified": bool(p.get("email_verified")),
                "display_name": p.get("display_name"), "locale": p.get("locale"), "kind": p.get("kind") or "human",
                "status": p["status"], "version": version, "updated_at": d.ts(p.get("updated_at"))})]
        if obj == "membership":
            return [self._tenant_stub(p["tenant_id"]), self._user_stub(p["user_id"]),
                    _upsert("matura_membership", ["tenant_id", "user_id"], {
                        "tenant_id": d.id(p["tenant_id"]), "user_id": d.id(p["user_id"]),
                        "tenant_role": p["tenant_role"], "status": p["status"], "joined_at": d.ts(p.get("joined_at")),
                        "version": version, "updated_at": d.ts(p.get("updated_at"))})]
        if obj == "grant":
            stubs = [self._tenant_stub(p["tenant_id"])]
            if p.get("workspace_id"):
                stubs.append(_placeholder("matura_workspace", {
                    "id": d.id(p["workspace_id"]), "tenant_id": d.id(p["tenant_id"]), "name": str(p["workspace_id"]),
                    "status": "active", "is_default": False, "version": 0, "updated_at": d.ts(None)}, "id"))
            return [*stubs, _upsert("matura_role_grant", ["id"], {
                "id": d.id(p["id"]), "tenant_id": d.id(p["tenant_id"]), "workspace_id": d.id(p.get("workspace_id")),
                "subject_type": p["subject_type"], "subject_id": d.id(p["subject_id"]), "role": p["role"],
                "status": p["status"], "version": version, "updated_at": d.ts(p.get("updated_at"))})]
        if obj == "app_role":
            nested = p.get("role")
            role: dict[str, Any] = _Fields(str(obj), nested) if isinstance(nested, dict) else p
            out: list[tuple[str, dict[str, Any]]] = []
            prev = p.get("previous_name")
            if prev:  # renamed in Matura: grants follow, as they do there
                # only grants older than the rename: a late rename leaves a new role that reuses the name alone
                out.append(("UPDATE matura_role_grant SET role = :new WHERE role = :old AND version < :version",
                            {"new": role["name"], "old": prev, "version": version}))
                # the old name is gone as of this version, even if its creation arrives later
                out.append(_upsert("matura_app_role", ["name"], {
                    "name": prev, "description": None, "permissions": d.arr([]), "is_default": False,
                    "status": "deleted", "version": version, "updated_at": d.ts(None)}))
            out.append(_upsert("matura_app_role", ["name"], {
                "name": role["name"], "description": role.get("description"),
                "permissions": d.arr(role.get("permissions")), "is_default": bool(role.get("is_default")),
                "status": "deleted" if typ.endswith(".deleted") else "active", "version": version,
                "updated_at": d.ts(None)}))
            return out
        if obj == "placement":  # versioned on its own: matura_tenant.placement_version
            return [self._tenant_stub(p["tenant_id"]),
                    ("UPDATE matura_tenant SET data_mode = :mode, placement_version = :version "
                     "WHERE id = :id AND placement_version < :version",
                     {"mode": p["mode"], "version": version, "id": d.id(p["tenant_id"])})]
        return []  # tenant_app, app_manifest, ping: hooks only

    def from_principal(self, principal: Any) -> list[tuple[str, dict[str, Any]]]:
        """Rows a verified token can create (just-in-time, contract §5). They are written only when missing, with
        version 0, so the next event or feed read (always a higher version) fills in what a token lacks."""
        d = self._d
        if not principal.tenant_id:
            return []
        now = d.ts(None)
        return [
            _placeholder("matura_tenant", {
                "id": d.id(principal.tenant_id), "slug": principal.tenant_slug or str(principal.tenant_id),
                "name": principal.tenant_slug or str(principal.tenant_id), "kind": "company", "status": "active",
                "plan": None, "data_mode": principal.placement_mode or "shared", "version": 0, "updated_at": now},
                "id"),
            _placeholder("matura_user", {
                "id": d.id(principal.user_id), "email": principal.email or None,
                "email_verified": principal.email_verified, "display_name": principal.name, "locale": None,
                "kind": getattr(principal, "kind", "human"), "status": "active", "version": 0,
                "updated_at": now}, _NO_TARGET),
            _placeholder("matura_membership", {
                "tenant_id": d.id(principal.tenant_id), "user_id": d.id(principal.user_id),
                "tenant_role": (principal.tenant_roles or ("member",))[0], "status": "active", "joined_at": now,
                "version": 0, "updated_at": now}, "tenant_id, user_id"),
        ]

    # --- running ----------------------------------------------------------------------------------------------------

    async def create(self, conn: Any, *, rls: bool = False) -> None:
        """Create the contract tables (idempotent) on a sync or async SQLAlchemy connection."""
        for stmt, params in self._create_statements(rls):
            await _maybe(conn.execute(stmt, params))

    def create_sync(self, conn: Any, *, rls: bool = False) -> None:
        """:meth:`create` for synchronous code and a sync connection (migration scripts)."""
        for stmt, params in self._create_statements(rls):
            conn.execute(stmt, params)

    def _create_statements(self, rls: bool) -> list[tuple[Any, dict[str, Any]]]:
        from sqlalchemy import text

        out: list[tuple[Any, dict[str, Any]]] = [(text(s), {}) for s in ddl(self.dialect, rls=rls)]
        out.append((text("INSERT INTO matura_contract (version, applied_at) VALUES (:v, :t) "
                         "ON CONFLICT (version) DO NOTHING"), {"v": CONTRACT_VERSION, "t": self._d.ts(None)}))
        return out

    async def apply(self, conn: Any, event: dict[str, Any], *, dedupe: bool = True) -> bool:
        """Apply one event and run its hooks. Returns False for an event id already applied (``matura_inbox``). Raises
        :class:`InvalidEvent` before writing anything when the event lacks a needed field."""
        from sqlalchemy import text

        statements = self.statements(event)
        if dedupe and event.get("id"):
            r = await _maybe(conn.execute(
                text("INSERT INTO matura_inbox (event_id, received_at) VALUES (:id, :t) ON CONFLICT (event_id) DO NOTHING"),
                {"id": event["id"], "t": self._d.ts(None)}))
            if r.rowcount == 0:
                return False
        for sql, params in statements:
            await _maybe(conn.execute(text(sql), params))
        obj = (event.get("data") or {}).get("object", "")
        for hook in [*self._hooks.get(obj, []), *self._hooks.get(event.get("type", ""), []), *self._hooks.get("*", [])]:
            await _maybe(hook(conn, event))
        return True

    async def apply_principal(self, conn: Any, principal: Any) -> None:
        from sqlalchemy import text

        for sql, params in self.from_principal(principal):
            await _maybe(conn.execute(text(sql), params))

    async def cursor(self, conn: Any, stream: str = "changes") -> str | None:
        from sqlalchemy import text

        r = await _maybe(conn.execute(text("SELECT cursor FROM matura_sync_cursor WHERE stream = :s"), {"s": stream}))
        row = r.first()
        return row[0] if row else None

    async def save_cursor(self, conn: Any, cursor: str, stream: str = "changes") -> None:
        from sqlalchemy import text

        await _maybe(conn.execute(text(
            "INSERT INTO matura_sync_cursor (stream, cursor, synced_at) VALUES (:s, :c, :t) "
            "ON CONFLICT (stream) DO UPDATE SET cursor = excluded.cursor, synced_at = excluded.synced_at"),
            {"s": stream, "c": cursor, "t": self._d.ts(None)}))

    async def prune_inbox(self, conn: Any, days: int = 7) -> int:
        """Forget event ids processed more than ``days`` ago (the feed and the version rule cover anything older), at
        most :data:`PRUNE_BATCH` of them; returns how many. :meth:`matura.Sync.catch_up` and
        :meth:`matura.tenantsync.TenantSync.catch_up` call it, at most once an hour."""
        from datetime import timedelta

        from sqlalchemy import text

        cutoff = datetime.now(UTC) - timedelta(days=days)
        old = "SELECT event_id FROM matura_inbox WHERE received_at < :c LIMIT :n"
        r = await _maybe(conn.execute(text(f"DELETE FROM matura_inbox WHERE event_id IN ({old})"),
                                      {"c": cutoff if self._d.pg else cutoff.isoformat(), "n": PRUNE_BATCH}))
        return max(r.rowcount, 0)


    # --- repairing after a snapshot (contract §7) -----------------------------------------------------------------
    #
    # What a snapshot cannot carry as rows: a role deleted, and a tenant that turned the app off or was deleted, while
    # the app was not reading the feed (its cursor expired). After the whole snapshot is applied the app gives the
    # tenants that left the events they missed (apply_left) and marks deleted every role, and every tenant, the index
    # does not name (reconcile).

    def _in(self, column: str, param: str) -> str:
        """``column`` is one of a list of text values bound as ``param`` (:meth:`_list`): one parameter however long
        the list, as an index can name more tenants than a statement takes parameters."""
        if self._d.pg:
            return f"({column}::text = ANY(CAST(:{param} AS text[])))"
        return f"({column} IN (SELECT value FROM json_each(:{param})))"

    def _list(self, values: list[str]) -> Any:
        return list(values) if self._d.pg else json.dumps(list(values))

    async def apply_left(self, conn: Any, app: str, left: list[dict[str, Any]]) -> None:
        """Give the tenants that left (entries of the index's ``tenants_left``) the events they missed, with their
        hooks (:func:`left_events`). A tenant the app does not hold needs nothing."""
        from sqlalchemy import text

        ids = [str((entry.get("tenant") or {}).get("id") or "").lower() for entry in left]
        ids = [i for i in ids if i]
        if not ids:
            return
        r = await _maybe(conn.execute(text(f"SELECT id, version FROM matura_tenant WHERE {self._in('id', 'ids')}"),
                                      {"ids": self._list(ids)}))
        held = {str(row[0]).lower(): int(row[1]) for row in r}
        for entry in left:
            tid = str((entry.get("tenant") or {}).get("id") or "").lower()
            if tid in held:
                for e in left_events(app, entry, held[tid]):
                    await self.apply(conn, e)

    async def reconcile(self, conn: Any, index: dict[str, Any], listed: list[str]) -> None:
        """After a whole snapshot was applied: every role the index does not name is deleted and the active grants of a
        deleted role revoked; every tenant the app holds that the index names neither as having the app nor as having
        left (``listed`` holds both) is marked deleted and its ``matura.tenant.deleted`` hooks run. Only rows not newer
        than the index's ``as_of_version`` are touched; an index without one changes nothing. Run it in one
        transaction."""
        from sqlalchemy import text

        as_of = int(index.get("as_of_version") or 0)
        if as_of <= 0:
            return
        names = [r["name"] for r in index.get("roles") or [] if r.get("name")]
        now = self._d.ts(None)
        await _maybe(conn.execute(text(
            "UPDATE matura_app_role SET status = 'deleted', updated_at = :t WHERE status <> 'deleted' "
            f"AND version <= :v AND NOT {self._in('name', 'names')}"), {"t": now, "v": as_of, "names": self._list(names)}))
        await _maybe(conn.execute(text(
            "UPDATE matura_role_grant SET status = 'revoked', updated_at = :t WHERE status = 'active' AND version <= :v "
            "AND role IN (SELECT name FROM matura_app_role WHERE status = 'deleted')"), {"t": now, "v": as_of}))
        r = await _maybe(conn.execute(text(
            "SELECT id, slug, name, kind, status, plan, data_mode, version FROM matura_tenant "
            f"WHERE status <> 'deleted' AND version <= :v AND NOT {self._in('id', 'ids')}"),
            {"v": as_of, "ids": self._list([str(i).lower() for i in listed])}))
        gone = [dict(row._mapping) for row in r]
        for row in gone:
            tid = str(row["id"]).lower()
            await _maybe(conn.execute(text("UPDATE matura_tenant SET status = 'deleted' WHERE id = :id"),
                                      {"id": row["id"]}))
            payload = {**row, "id": tid, "status": "deleted"}
            await self.apply(conn, {"id": _snapshot_event_id("tenant.deleted", tid, row["version"]),
                                    "type": "matura.tenant.deleted", "subject": f"tenants/{tid}", "tenantid": tid,
                                    "data": {"object": "tenant", "version": row["version"], "tenant": payload}})


def _snapshot_event_id(what: str, tid: str, version: int) -> str:
    return f"matura-snapshot:{what}:{tid}:{version}"


def left_events(app: str, entry: dict[str, Any], local: int | None) -> list[dict[str, Any]]:
    """The events a tenant that left implies, built from its row and switch as they are now, with their versions, so
    the version rule keeps them from undoing anything newer. Their ids are made from those versions: the inbox runs
    their hooks once even when a bootstrap is repeated. ``local`` is the version of the tenant's row the app holds
    (``None``: it holds none, and needs nothing)."""
    t = entry.get("tenant") or {}
    tid = str(t.get("id") or "").lower()
    if local is None or not tid:
        return []
    out = []
    status, version = t.get("status"), int(t.get("version") or 0)
    if status in ("deleting", "deleted") and version > local:
        out.append({"id": _snapshot_event_id(f"tenant.{status}", tid, version), "type": f"matura.tenant.{status}",
                    "subject": f"tenants/{tid}", "tenantid": tid,
                    "data": {"object": "tenant", "version": version, "tenant": t}})
    if entry.get("app_status") == "disabled":
        v = int(entry.get("app_version") or 0)
        out.append({"id": _snapshot_event_id("tenant_app.disabled", tid, v), "type": "matura.tenant_app.disabled",
                    "subject": f"tenants/{tid}/apps/{app}", "tenantid": tid,
                    "data": {"object": "tenant_app", "version": v,
                             "tenant_app": {"tenant_id": tid, "app": app, "version": v}}})
    return out


def listed_in(index: dict[str, Any]) -> list[str]:
    """Every tenant id an index names: those that have the app and those that left."""
    out = [str(t).lower() for t in index.get("tenants") or []]
    out += [str((e.get("tenant") or {}).get("id")).lower() for e in index.get("tenants_left") or []
            if (e.get("tenant") or {}).get("id")]
    return out


async def _maybe(v: Any) -> Any:
    return await v if inspect.isawaitable(v) else v
