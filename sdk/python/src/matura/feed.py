# SPDX-License-Identifier: Apache-2.0
"""Reading the app's change feed and snapshots from maturad (contract §7, level 2)."""

from __future__ import annotations

import os
from typing import Any
from urllib.parse import quote

import httpx

from .contract import Contract


class CursorExpired(Exception):
    """The stored cursor is older than the feed keeps (30 days): take a snapshot (``Sync.bootstrap``)."""


def _bearer(user_token: str) -> dict[str, str]:
    if not user_token:
        raise ValueError("my_tenants needs the user's access token")
    return {"Authorization": f"Bearer {user_token}"}


def _no_auth(request: httpx.Request) -> httpx.Request:
    """Keeps a client's own ``auth`` off a request that carries the user's token."""
    return request


def _storage(location_label: str, database_name: str | None, schema_name: str | None) -> dict[str, Any]:
    body: dict[str, Any] = {"location_label": location_label}
    if database_name:
        body["database_name"] = database_name
    if schema_name:
        body["schema_name"] = schema_name
    return body


def _seg(value: Any) -> str:
    """``value`` as one segment of a URL path: a slash, ``?`` or ``#`` in it must not change which call is made."""
    s = quote(str(value), safe="")
    return s.replace(".", "%2E") if s in (".", "..") else s  # which would otherwise be resolved away


def _tenant(tenant: str) -> str:
    # an empty tenant must not turn into a request for the app binding, which no tenant narrows
    if not tenant:
        raise ValueError("a tenant id is required; app_binding_credentials asks for the app binding")
    return tenant


class MaturaAPI:
    """maturad's app endpoints, authenticated with the app's client id and secret (HTTP Basic)."""

    def __init__(self, base_url: str, app: str, client_id: str, client_secret: str, *,
                 client: httpx.AsyncClient | None = None, timeout: float = 10.0):
        self.base = base_url.rstrip("/")
        self.app = app
        self._auth = (client_id, client_secret)
        self._client = client or httpx.AsyncClient(timeout=timeout)

    async def _get(self, path: str, params: dict[str, Any] | None = None) -> dict[str, Any]:
        r = await self._client.get(self.base + path, params=params, auth=self._auth)
        if r.status_code == 410:
            raise CursorExpired(r.json().get("detail", "cursor expired"))
        r.raise_for_status()
        return r.json()

    async def my_tenants(self, user_token: str) -> list[dict[str, Any]]:
        """The organisations of the user whose access token this app received (contract §2.4): ``id``, ``slug``,
        ``name``, ``tenant_role``, ``last_used``, ``app_enabled``, ``selectable``, ``reason``, ``requires_mfa`` and
        the tenant's other fields; the one used last first when it can be chosen. Sends the user's token, not the
        app's secret, and answers for the token's app only; an agent's token lists its own organisation only."""
        r = await self._client.get(self.base + "/v1/me/tenants", headers=_bearer(user_token), auth=_no_auth)
        r.raise_for_status()
        return r.json()["items"]

    async def changes(self, cursor: str | None = None, limit: int = 500) -> dict[str, Any]:
        params: dict[str, Any] = {"limit": limit}
        if cursor:
            params["cursor"] = cursor
        return await self._get(f"/v1/apps/{_seg(self.app)}/changes", params)

    async def revocations(self) -> dict[str, Any]:
        """Recent token revocations for this app (technical specification §21)."""
        return await self._get(f"/v1/apps/{_seg(self.app)}/revocations")

    async def snapshot(self, tenant: str | None = None) -> dict[str, Any]:
        return await self._get(f"/v1/apps/{_seg(self.app)}/snapshot", {"tenant": tenant} if tenant else None)

    async def _send(self, method: str, path: str, body: dict[str, Any] | None = None) -> dict[str, Any]:
        r = await self._client.request(method, self.base + path, json=body, auth=self._auth)
        r.raise_for_status()
        return r.json()

    # --- data placement (technical specification §7, level 3) ---

    async def placement(self, tenant: str) -> dict[str, Any]:
        """Where the tenant's data lives: mode, manager, state (requested, provisioned, ready, retiring, deleted)."""
        return await self._get(f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}")

    async def register_placement(self, tenant: str, location_label: str, *, database_name: str | None = None,
                                 schema_name: str | None = None) -> dict[str, Any]:
        """Record storage the app created itself (manager ``app``); the placement becomes ``provisioned``."""
        body = _storage(location_label, database_name, schema_name)
        return await self._send("PUT", f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}", body)

    async def credentials(self, tenant: str, *, migrate: bool = False) -> dict[str, Any]:
        """Connection for platform-managed storage: host, port, database, user, password, search_path, expires_at.
        ``migrate`` returns the role that owns the tables (different from the runtime role in shared mode).
        Keep it in memory only and ask again after ``expires_at``."""
        return await self._send("POST", f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}/credentials",
                                {"purpose": "migrate" if migrate else "runtime"})

    async def placement_ready(self, tenant: str) -> dict[str, Any]:
        """The app migrated the tenant's storage and serves it."""
        return await self._send("POST", f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}:ready")

    async def placement_deleted(self, tenant: str) -> dict[str, Any]:
        """The app deleted a retiring tenant's data; Matura then drops platform-managed storage."""
        return await self._send("POST", f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}:deleted")

    # --- bindings: each tenant's share of each service the app declares (technical specification §7.9) ---

    def _bindings(self, service: str | None = None) -> str:
        return f"/v1/apps/{_seg(self.app)}/bindings" + (f"/{_seg(service)}" if service else "")

    async def bindings(self, tenant: str) -> list[dict[str, Any]]:
        """The tenant's binding of each of the app's services, ``main`` (its placement) first."""
        return (await self._get(self._bindings(), {"tenant": tenant}))["items"]

    async def binding(self, tenant: str, service: str) -> dict[str, Any]:
        return await self._get(self._bindings(service), {"tenant": tenant})

    async def register_binding(self, tenant: str, service: str, location_label: str, *,
                               database_name: str | None = None, schema_name: str | None = None) -> dict[str, Any]:
        """Record storage the app created itself for a service; the binding becomes ``provisioned``."""
        body = _storage(location_label, database_name, schema_name)
        return await self._send("PUT", self._bindings(service), {"tenant": tenant, **body})

    async def binding_ready(self, tenant: str, service: str) -> dict[str, Any]:
        """The app migrated the binding's storage and serves it."""
        return await self._send("POST", self._bindings(service) + ":ready", {"tenant": tenant})

    async def binding_deleted(self, tenant: str, service: str) -> dict[str, Any]:
        """The app deleted a retiring binding's data."""
        return await self._send("POST", self._bindings(service) + ":deleted", {"tenant": tenant})

    async def binding_credentials(self, tenant: str, service: str, *, migrate: bool = False) -> dict[str, Any]:
        """Connection of a tenant's platform-managed binding under the Service Binding key names (``type``,
        ``username``, ``password``, ``uri``, ...; for Valkey also ``key_prefix``). ``migrate`` returns the role that
        owns the tables (Postgres only). Keep it in memory only and ask again after ``expires_at``."""
        return await self._send("POST", self._bindings(service) + "/credentials",
                                {"tenant": _tenant(tenant), "purpose": "migrate" if migrate else "runtime"})

    async def app_binding_credentials(self, service: str, *, migrate: bool = False) -> dict[str, Any]:
        """Connection of the app binding: what the app's shared tenants use, for work that belongs to no tenant. It is
        not narrowed to any tenant."""
        return await self._send("POST", self._bindings(service) + "/credentials",
                                {"purpose": "migrate" if migrate else "runtime"})

    # --- fine-grained permissions (TS11, technical specification §18) ---
    # Objects are "type:id" of a type in the app's authorization model; users are "user:<id>", "type:id#relation"
    # (for example "role:editor#assignee") or "type:*". A tuple is (user, relation, object) or a dict with those keys.
    # maturad answers 501 when the installation runs without OpenFGA (httpx.HTTPStatusError).

    def _perm_path(self, tenant: str) -> str:
        return f"/v1/apps/{_seg(self.app)}/tenants/{_seg(tenant)}"

    async def write_relations(self, tenant: str, writes: list[TupleLike] = (), deletes: list[TupleLike] = ()) -> dict[str, Any]:
        """Add and remove tuples in the tenant, all or nothing (at most 100 together). Repeating either is harmless."""
        return await self._send("POST", self._perm_path(tenant) + "/relations",
                                {"writes": [_tuple(t) for t in writes], "deletes": [_tuple(t) for t in deletes]})

    async def check(self, tenant: str, user: str, relation: str, object: str, *,
                    contextual: list[TupleLike] = (), fresh: bool = False) -> bool:
        """Whether ``user`` has ``relation`` on ``object`` in the tenant. ``fresh`` reads a tuple written just before."""
        body = _query({"user": user, "relation": relation, "object": object}, contextual, fresh)
        return bool((await self._send("POST", self._perm_path(tenant) + ":check", body))["allowed"])

    async def batch_check(self, tenant: str, checks: list[TupleLike], *, contextual: list[TupleLike] = (),
                          fresh: bool = False) -> list[dict[str, Any]]:
        """Up to 50 checks; one ``{"allowed": bool}`` per check in order, with ``error`` if it could not be evaluated."""
        body = _query({"checks": [_tuple(c) for c in checks]}, contextual, fresh)
        return (await self._send("POST", self._perm_path(tenant) + ":batch-check", body))["results"]

    async def list_objects(self, tenant: str, user: str, relation: str, type: str, *,
                           contextual: list[TupleLike] = (), fresh: bool = False) -> list[str]:
        """The objects ("type:id") of ``type`` on which ``user`` has ``relation`` in the tenant."""
        body = _query({"user": user, "relation": relation, "type": type}, contextual, fresh)
        return (await self._send("POST", self._perm_path(tenant) + ":list-objects", body))["objects"]

    async def list_users(self, tenant: str, object: str, relation: str, *, user_type: str = "user",
                         contextual: list[TupleLike] = (), fresh: bool = False) -> list[str]:
        """Who has ``relation`` on ``object`` in the tenant: ``user:<id>`` (or ``user_type``), ``type:*`` if public."""
        body = _query({"object": object, "relation": relation, "user_type": user_type}, contextual, fresh)
        return (await self._send("POST", self._perm_path(tenant) + ":list-users", body))["users"]

    async def aclose(self) -> None:
        await self._client.aclose()


class SyncMaturaAPI:
    """The data-placement and binding calls of :class:`MaturaAPI` for synchronous code (:class:`matura.db.SyncTenantRouter`,
    :mod:`matura.migrate`)."""

    def __init__(self, base_url: str, app: str, client_id: str, client_secret: str, *,
                 client: httpx.Client | None = None, timeout: float = 10.0):
        self.base = base_url.rstrip("/")
        self.app = app
        self._auth = (client_id, client_secret)
        self._timeout = timeout
        self._pid = None if client else os.getpid()  # None: the caller's client, left alone
        self._http = client or httpx.Client(timeout=timeout)
        self._inherited: list[httpx.Client] = []

    @property
    def _client(self) -> httpx.Client:
        # a forked worker (Celery, gunicorn) must not write to its parent's connections; the old client is kept, as
        # closing it would close them for the parent too
        if self._pid is not None and self._pid != os.getpid():
            self._inherited.append(self._http)
            self._http, self._pid = httpx.Client(timeout=self._timeout), os.getpid()
        return self._http

    def _send(self, method: str, path: str, *, params: dict[str, Any] | None = None,
              body: dict[str, Any] | None = None) -> dict[str, Any]:
        r = self._client.request(method, self.base + path, params=params, json=body, auth=self._auth)
        r.raise_for_status()
        return r.json()

    def my_tenants(self, user_token: str) -> list[dict[str, Any]]:
        """:meth:`MaturaAPI.my_tenants`."""
        r = self._client.get(self.base + "/v1/me/tenants", headers=_bearer(user_token), auth=_no_auth)
        r.raise_for_status()
        return r.json()["items"]

    def snapshot(self, tenant: str | None = None) -> dict[str, Any]:
        return self._send("GET", f"/v1/apps/{_seg(self.app)}/snapshot", params={"tenant": tenant} if tenant else None)

    def placement(self, tenant: str) -> dict[str, Any]:
        return self._send("GET", f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}")

    def credentials(self, tenant: str, *, migrate: bool = False) -> dict[str, Any]:
        return self._send("POST", f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}/credentials",
                          body={"purpose": "migrate" if migrate else "runtime"})

    def placement_ready(self, tenant: str) -> dict[str, Any]:
        return self._send("POST", f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}:ready")

    # bindings: see the calls of the same names in MaturaAPI
    def _bindings(self, service: str | None = None) -> str:
        return f"/v1/apps/{_seg(self.app)}/bindings" + (f"/{_seg(service)}" if service else "")

    def bindings(self, tenant: str) -> list[dict[str, Any]]:
        return self._send("GET", self._bindings(), params={"tenant": tenant})["items"]

    def binding(self, tenant: str, service: str) -> dict[str, Any]:
        return self._send("GET", self._bindings(service), params={"tenant": tenant})

    def register_binding(self, tenant: str, service: str, location_label: str, *,
                         database_name: str | None = None, schema_name: str | None = None) -> dict[str, Any]:
        body = _storage(location_label, database_name, schema_name)
        return self._send("PUT", self._bindings(service), body={"tenant": tenant, **body})

    def binding_ready(self, tenant: str, service: str) -> dict[str, Any]:
        return self._send("POST", self._bindings(service) + ":ready", body={"tenant": tenant})

    def binding_deleted(self, tenant: str, service: str) -> dict[str, Any]:
        return self._send("POST", self._bindings(service) + ":deleted", body={"tenant": tenant})

    def binding_credentials(self, tenant: str, service: str, *, migrate: bool = False) -> dict[str, Any]:
        return self._send("POST", self._bindings(service) + "/credentials",
                          body={"tenant": _tenant(tenant), "purpose": "migrate" if migrate else "runtime"})

    def app_binding_credentials(self, service: str, *, migrate: bool = False) -> dict[str, Any]:
        return self._send("POST", self._bindings(service) + "/credentials",
                          body={"purpose": "migrate" if migrate else "runtime"})

    def close(self) -> None:
        self._client.close()


TupleLike = "tuple[str, str, str] | dict[str, str]"


def _tuple(t: Any) -> dict[str, str]:
    if isinstance(t, dict):
        return {"user": t["user"], "relation": t["relation"], "object": t["object"]}
    user, relation, obj = t
    return {"user": user, "relation": relation, "object": obj}


def _query(body: dict[str, Any], contextual: Any, fresh: bool) -> dict[str, Any]:
    if contextual:
        body["contextual_tuples"] = [_tuple(t) for t in contextual]
    if fresh:
        body["consistency"] = "higher"
    return body


def snapshot_events(snap: dict[str, Any]) -> list[dict[str, Any]]:
    """Turn a snapshot into events the contract applies with the same version rule (no event ids: not de-duplicated)."""
    def ev(obj: str, typ: str, payload: dict[str, Any]) -> dict[str, Any]:
        return {"type": f"matura.{typ}", "data": {"object": obj, "version": payload.get("version", 0), obj: payload}}

    out = [ev("app_role", "app.role.updated", r) for r in snap.get("roles") or []]
    if snap.get("tenant"):
        out.append(ev("tenant", "tenant.updated", snap["tenant"]))
    out += [ev("workspace", "workspace.updated", w) for w in snap.get("workspaces") or []]
    out += [ev("user", "user.updated", u) for u in snap.get("users") or []]
    out += [ev("membership", "membership.updated", m) for m in snap.get("memberships") or []]
    out += [ev("grant", "grant.added", g) for g in snap.get("grants") or []]
    if snap.get("placement"):
        out.append(ev("placement", "placement.updated", snap["placement"]))
    return out


class Sync:
    """Keeps the contract tables current from the feed: ``bootstrap`` once, then ``catch_up`` at start-up and hourly.

    ``begin`` returns a context manager yielding a connection in a transaction (for example ``engine.begin``).
    Each page is applied and its cursor stored in one transaction, so a crash repeats at most one page.
    """

    def __init__(self, api: MaturaAPI, contract: Contract, begin: Any, *, revocations: Any = None):
        self.api = api
        self.contract = contract
        self.begin = begin
        self.revocations = revocations

    async def bootstrap(self) -> str:
        """Snapshot every tenant that enabled the app, then store the cursor the first snapshot gave."""
        index = await self.api.snapshot()
        cursor = index["cursor"]
        async with self.begin() as conn:
            for e in snapshot_events(index):
                await self.contract.apply(conn, e, dedupe=False)
        for tid in index.get("tenants") or []:
            snap = await self.api.snapshot(tid)
            async with self.begin() as conn:
                for e in snapshot_events(snap):
                    await self.contract.apply(conn, e, dedupe=False)
        async with self.begin() as conn:
            await self.contract.save_cursor(conn, cursor)
        return cursor

    async def catch_up(self, max_pages: int = 1000) -> int:
        """Apply every change after the stored cursor. Returns how many events were new."""
        async with self.begin() as conn:
            cursor = await self.contract.cursor(conn)
        if cursor is None:
            cursor = await self.bootstrap()
        applied = 0
        for _ in range(max_pages):
            try:
                page = await self.api.changes(cursor)
            except CursorExpired:
                cursor = await self.bootstrap()
                continue
            async with self.begin() as conn:
                for e in page["items"]:
                    if self.revocations is not None:
                        self.revocations.apply(e)
                    applied += await self.contract.apply(conn, e)
                await self.contract.save_cursor(conn, page["next_cursor"])
            cursor = page["next_cursor"]
            if not page.get("has_more"):
                break
        return applied
