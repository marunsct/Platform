# SPDX-License-Identifier: Apache-2.0
"""Reading the app's change feed and snapshots from maturad (contract §7, level 2)."""

from __future__ import annotations

import asyncio
import base64
import logging
import os
import time
from collections.abc import AsyncIterator, Iterable, Iterator, Mapping
from dataclasses import dataclass, field
from typing import Any
from urllib.parse import quote

import httpx

from .approvals import approval_body, wait_and_use, wait_and_use_sync
from .audit import AuditEvent, audit_request
from .contract import PRUNE_BATCH, Contract, InvalidEvent, _maybe, listed_in
from .entitlements import Quota, TenantEntitlements, Usage, usage_body, usage_results
from .errors import DEFAULT_RETRIES, MaturaAPIError, send, send_sync
from .placements import RoutingError

log = logging.getLogger("matura")

#: How often ``Sync`` and ``TenantSync`` prune ``matura_inbox`` at most, in seconds.
PRUNE_EVERY = 3600.0
#: The most batches one pruning deletes: the next one goes on.
PRUNE_BATCHES = 10


#: The page size :meth:`MaturaAPI.snapshot_pages` asks for.
SNAPSHOT_PAGE = 1000
#: The most users one call of the snapshot endpoint names.
SNAPSHOT_USERS_CAP = 100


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


def _checked(r: httpx.Response) -> dict[str, Any]:
    if not r.is_success:
        raise MaturaAPIError(r)
    return r.json()


def _data_key(r: Mapping[str, Any]) -> dict[str, Any]:
    return {"plaintext": base64.b64decode(r["plaintext"]), "wrapped": base64.b64decode(r["wrapped"]),
            "key_version": r.get("key_version")}


def _unwrap_body(wrapped: bytes) -> dict[str, str]:
    return {"wrapped": base64.b64encode(wrapped).decode("ascii")}


def _tenant(tenant: str) -> str:
    # an empty tenant must not turn into a request for the app binding, which no tenant narrows
    if not tenant:
        raise ValueError("a tenant id is required; app_binding_credentials asks for the app binding")
    return tenant


class MaturaAPI:
    """maturad's app endpoints, authenticated with the app's client id and secret (HTTP Basic).

    An error answer raises :class:`matura.MaturaAPIError`. Calls that are safe to repeat are made again up to
    ``retries`` times after 429, 502, 503, 504 and failed connections (see :mod:`matura.errors`); ``retries=0`` makes
    each request once."""

    def __init__(self, base_url: str, app: str, client_id: str, client_secret: str, *,
                 client: httpx.AsyncClient | None = None, timeout: float = 10.0, retries: int = DEFAULT_RETRIES):
        self.base = base_url.rstrip("/")
        self.app = app
        self._auth = (client_id, client_secret)
        self._client = client or httpx.AsyncClient(timeout=timeout)
        self.retries = retries

    async def _request(self, method: str, path: str, *, params: dict[str, Any] | None = None,
                       body: dict[str, Any] | None = None, auth: Any = None, headers: dict[str, str] | None = None,
                       safe: bool = False) -> httpx.Response:
        return await send(method, lambda extra: self._client.request(
            method, self.base + path, params=params, json=body, auth=auth or self._auth,
            headers={**extra, **(headers or {})}), safe=safe, retries=self.retries)

    async def _get(self, path: str, params: dict[str, Any] | None = None) -> dict[str, Any]:
        r = await self._request("GET", path, params=params)
        if r.status_code == 410:
            raise CursorExpired(MaturaAPIError(r).detail or "cursor expired")
        return _checked(r)

    async def my_tenants(self, user_token: str) -> list[dict[str, Any]]:
        """The organisations of the user whose access token this app received (contract §2.4): ``id``, ``slug``,
        ``name``, ``tenant_role``, ``last_used``, ``app_enabled``, ``selectable``, ``reason``, ``requires_mfa`` and
        the tenant's other fields; the one used last first when it can be chosen. Sends the user's token, not the
        app's secret, and answers for the token's app only; an agent's token lists its own organisation only."""
        r = await self._request("GET", "/v1/me/tenants", headers=_bearer(user_token), auth=_no_auth)
        return _checked(r)["items"]

    async def changes(self, cursor: str | None = None, limit: int = 500) -> dict[str, Any]:
        params: dict[str, Any] = {"limit": limit}
        if cursor:
            params["cursor"] = cursor
        return await self._get(f"/v1/apps/{_seg(self.app)}/changes", params)

    async def revocations(self) -> dict[str, Any]:
        """Recent token revocations for this app (technical specification §21)."""
        return await self._get(f"/v1/apps/{_seg(self.app)}/revocations")

    async def snapshot(self, tenant: str | None = None, *, limit: int | None = None,
                       page: str | None = None) -> dict[str, Any]:
        """One page of a snapshot (contract §7): the index without ``tenant``, else that tenant's state; at most
        ``limit`` rows after ``page`` (the ``next_page`` of the page before). Without ``limit`` the whole snapshot comes
        in one answer, which maturad refuses above 5,000 rows (``too-many-rows``): read it with
        :meth:`snapshot_pages`."""
        return await self._get(f"/v1/apps/{_seg(self.app)}/snapshot", _snapshot_params(tenant, limit, page))

    async def snapshot_pages(self, tenant: str | None = None, *,
                             limit: int = SNAPSHOT_PAGE) -> AsyncIterator[dict[str, Any]]:
        """Every page of a snapshot, in order: apply each as it comes, in a transaction of its own. Continue the change
        feed from the first page's ``cursor``."""
        page: str | None = None
        while True:
            snap = await self.snapshot(tenant, limit=limit, page=page)
            yield snap
            following = snap.get("next_page")
            if not following:
                return
            if following == page:
                raise RuntimeError(f"matura: the snapshot of {tenant or 'the index'} does not move on from {page}")
            page = following

    async def snapshot_users(self, tenant: str, users: Iterable[str]) -> list[dict[str, Any]]:
        """The user rows, as a snapshot carries them, of those of these users who are members of the tenant, in calls of
        at most 100 ids. Users who are not members are left out. A maturad that does not know the call yet answers with
        the whole snapshot, which is then read a page at a time when it is large."""
        wanted = _Wanted(tenant, users)
        try:
            for params in wanted.calls():
                wanted.take(await self._get(f"/v1/apps/{_seg(self.app)}/snapshot", params))
        except MaturaAPIError as exc:
            if exc.problem != "too-many-rows":
                raise
            async for page in self.snapshot_pages(tenant):
                if wanted.take(page):
                    break
        return wanted.found

    async def index(self, *, limit: int = SNAPSHOT_PAGE) -> dict[str, Any]:
        """The whole index, its pages put together: the first page's ``cursor``, ``as_of_version`` and ``roles``, and
        every ``tenants`` and ``tenants_left`` entry."""
        return _merge_index([p async for p in self.snapshot_pages(limit=limit)])

    async def _send(self, method: str, path: str, body: dict[str, Any] | None = None, *,
                    safe: bool = False) -> dict[str, Any]:
        """``safe``: a POST that may be repeated as it is, without an ``Idempotency-Key``."""
        return _checked(await self._request(method, path, body=body, safe=safe))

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
                                {"purpose": "migrate" if migrate else "runtime"}, safe=True)

    async def placement_ready(self, tenant: str) -> dict[str, Any]:
        """The app migrated the tenant's storage and serves it."""
        return await self._send("POST", f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}:ready")

    async def placement_deleted(self, tenant: str, report: dict[str, int] | None = None) -> dict[str, Any]:
        """The app deleted a retiring tenant's data; Matura then drops platform-managed storage. ``report`` is the
        app's own account of what it deleted, ``{name: how many}`` (at most 200 names of 1 to 64 characters of
        ``a-z0-9_.-``), shown as the app's words."""
        return await self._send("POST", f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}:deleted",
                                {"report": {"counts": report}} if report is not None else None)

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

    async def binding_deleted(self, tenant: str, service: str, report: dict[str, int] | None = None) -> dict[str, Any]:
        """The app deleted a retiring binding's data. Where an operator registered a check login for the service, the
        binding stays ``retiring`` until Matura's own count of the organisation's rows is zero. ``report`` is the app's
        own account of what it deleted, as in ``placement_deleted``."""
        body: dict[str, Any] = {"tenant": tenant}
        if report is not None:
            body["report"] = {"counts": report}
        return await self._send("POST", self._bindings(service) + ":deleted", body)

    async def binding_credentials(self, tenant: str, service: str, *, migrate: bool = False) -> dict[str, Any]:
        """Connection of a tenant's platform-managed binding under the Service Binding key names (``type``,
        ``username``, ``password``, ``uri``, ...; for Valkey also ``key_prefix``). ``migrate`` returns the role that
        owns the tables (Postgres only). Keep it in memory only and ask again after ``expires_at``."""
        return await self._send("POST", self._bindings(service) + "/credentials",
                                {"tenant": _tenant(tenant), "purpose": "migrate" if migrate else "runtime"},
                                safe=True)

    async def app_binding_credentials(self, service: str, *, migrate: bool = False) -> dict[str, Any]:
        """Connection of the app binding: what the app's shared tenants use, for work that belongs to no tenant. It is
        not narrowed to any tenant."""
        return await self._send("POST", self._bindings(service) + "/credentials",
                                {"purpose": "migrate" if migrate else "runtime"}, safe=True)

    # --- entitlements, usage and quotas (technical specification §22; see matura.entitlements) ---

    async def entitlements(self, tenant: str) -> TenantEntitlements:
        """The tenant's plan, features and this app's meters. :class:`matura.EntitlementCache` keeps them."""
        return TenantEntitlements.from_response(await self._get(self._tenant_path(tenant) + "/entitlements"))

    async def record_usage(self, tenant: str, events: list[Usage | Mapping[str, Any]]) -> dict[str, str]:
        """Report usage (at most 1000 events); returns ``"recorded"`` or ``"duplicate"`` for each event id."""
        body = {"events": [usage_body(e) for e in events]}
        return usage_results(await self._send("POST", self._tenant_path(tenant) + "/usage", body, safe=True))

    async def consume_quota(self, tenant: str, usage: Usage | Mapping[str, Any]) -> Quota:
        """Take ``usage.quantity`` of a meter if the tenant's plan allows it, atomically: call it before the work. A
        repeat with the same id consumes nothing more."""
        path = self._tenant_path(tenant) + "/quota:consume"
        return Quota.from_response(await self._send("POST", path, usage_body(usage), safe=True))

    # --- the app's own actions in the audit log (technical specification §13.5; see matura.audit) ---

    async def record_audit(self, tenant: str, events: Iterable[AuditEvent | Mapping[str, Any]]) -> int:
        """Write the app's own actions into the organisation's audit log: 1 to 50 events, all or none. Returns how many
        were recorded. The same events sent again within 24 hours are recorded once. :class:`matura.AuditQueue` sends
        them beside the request."""
        body, headers = audit_request(tenant, events)
        r = await self._request("POST", self._tenant_path(tenant) + "/audit", body=body, headers=headers)
        return int(_checked(r)["recorded"])

    # --- a person's approval of what an agent wants to do (technical specification §20.6; see matura.approvals) ---

    async def request_approval(self, tenant: str, *, id: Any, person: Any, agent: Any, permission: str, summary: str,
                               expires_in: int | None = None) -> dict[str, Any]:
        """Ask a person to approve what an agent wants to do. ``id`` is the app's own (letters, digits and ``._:-``),
        ``summary`` one line of at most 200 characters, shown as the app's words. The person and the agent both hold
        ``permission``. ``expires_in`` is 60 to 86,400 seconds (default 600) for the answer and its use together.
        Returns ``state``, ``expires_at`` and ``url``, where the person answers; the same request again returns it as
        it is now."""
        body = approval_body(id, person, agent, permission, summary, expires_in)
        return await self._send("POST", self._tenant_path(tenant) + "/approvals", body, safe=True)

    async def get_approval(self, tenant: str, id: Any) -> dict[str, Any]:
        """How a request stands: ``state`` is ``pending``, ``approved``, ``refused``, ``expired`` or ``used``."""
        return await self._get(f"{self._tenant_path(tenant)}/approvals/{_seg(id)}")

    async def use_approval(self, tenant: str, id: Any) -> dict[str, Any]:
        """Use an approval, which works once: act only when this returns. Raises :class:`matura.MaturaAPIError` with
        ``problem`` ``approval-not-usable`` when it is not approved, ran out or was used, or when the person or the
        agent no longer holds the permission."""
        return await self._send("POST", f"{self._tenant_path(tenant)}/approvals/{_seg(id)}:use")

    async def approved(self, tenant: str, id: Any, *, timeout: float | None = None,
                       decided: asyncio.Event | None = None) -> bool:
        """Wait for the person's answer, asking every 2 seconds, and use the approval. True only when that succeeded:
        go on then, once. False after a refusal, when the request ran out or was used, and after ``timeout`` seconds
        (the request waits on then, and this may be called again). ``decided`` is an event the app sets when it got
        ``matura.approval.decided`` for this request: the answer is then looked up at once."""
        return await wait_and_use(self, tenant, id, timeout, decided)

    # --- data keys for field encryption (technical specification §9.2; matura.fields uses these) ---

    async def new_data_key(self, tenant: str) -> dict[str, Any]:
        """A fresh data key of the tenant: ``plaintext`` and ``wrapped`` (sealed under the tenant key), as bytes, and
        ``key_version``. Keep the plaintext in memory only."""
        return _data_key(await self._send("POST", self._tenant_path(tenant) + "/data-keys", safe=True))

    async def unwrap_data_key(self, tenant: str, wrapped: bytes) -> bytes:
        """The data key sealed in ``wrapped``. maturad answers 410 once the tenant's keys are destroyed."""
        r = await self._send("POST", self._tenant_path(tenant) + "/data-keys:unwrap", _unwrap_body(wrapped), safe=True)
        return base64.b64decode(r["plaintext"])

    # --- fine-grained permissions (TS11, technical specification §18) ---
    # Objects are "type:id" of a type in the app's authorization model; users are "user:<id>", "type:id#relation"
    # (for example "role:editor#assignee") or "type:*". A tuple is (user, relation, object) or a dict with those keys.
    # maturad answers 501 when the installation runs without OpenFGA (matura.MaturaAPIError).

    def _tenant_path(self, tenant: str) -> str:
        return f"/v1/apps/{_seg(self.app)}/tenants/{_seg(tenant)}"

    async def write_relations(self, tenant: str, writes: list[TupleLike] = (), deletes: list[TupleLike] = ()) -> dict[str, Any]:
        """Add and remove tuples in the tenant, all or nothing (at most 100 together). Repeating either is harmless."""
        return await self._send("POST", self._tenant_path(tenant) + "/relations",
                                {"writes": [_tuple(t) for t in writes], "deletes": [_tuple(t) for t in deletes]},
                                safe=True)

    async def check(self, tenant: str, user: str, relation: str, object: str, *,
                    contextual: list[TupleLike] = (), fresh: bool = False) -> bool:
        """Whether ``user`` has ``relation`` on ``object`` in the tenant. ``fresh`` reads a tuple written just before."""
        body = _query({"user": user, "relation": relation, "object": object}, contextual, fresh)
        return bool((await self._send("POST", self._tenant_path(tenant) + ":check", body, safe=True))["allowed"])

    async def batch_check(self, tenant: str, checks: list[TupleLike], *, contextual: list[TupleLike] = (),
                          fresh: bool = False) -> list[dict[str, Any]]:
        """Up to 50 checks; one ``{"allowed": bool}`` per check in order, with ``error`` if it could not be evaluated."""
        body = _query({"checks": [_tuple(c) for c in checks]}, contextual, fresh)
        return (await self._send("POST", self._tenant_path(tenant) + ":batch-check", body, safe=True))["results"]

    async def list_objects(self, tenant: str, user: str, relation: str, type: str, *,
                           contextual: list[TupleLike] = (), fresh: bool = False) -> list[str]:
        """The objects ("type:id") of ``type`` on which ``user`` has ``relation`` in the tenant."""
        body = _query({"user": user, "relation": relation, "type": type}, contextual, fresh)
        return (await self._send("POST", self._tenant_path(tenant) + ":list-objects", body, safe=True))["objects"]

    async def list_users(self, tenant: str, object: str, relation: str, *, user_type: str = "user",
                         contextual: list[TupleLike] = (), fresh: bool = False) -> list[str]:
        """Who has ``relation`` on ``object`` in the tenant: ``user:<id>`` (or ``user_type``), ``type:*`` if public."""
        body = _query({"object": object, "relation": relation, "user_type": user_type}, contextual, fresh)
        return (await self._send("POST", self._tenant_path(tenant) + ":list-users", body, safe=True))["users"]

    async def aclose(self) -> None:
        await self._client.aclose()


class SyncMaturaAPI:
    """The data-placement, binding, entitlement, data-key and revocation calls of :class:`MaturaAPI` for synchronous code
    (:class:`matura.db.SyncTenantRouter`, :mod:`matura.migrate`), with the same errors and retries."""

    def __init__(self, base_url: str, app: str, client_id: str, client_secret: str, *,
                 client: httpx.Client | None = None, timeout: float = 10.0, retries: int = DEFAULT_RETRIES):
        self.base = base_url.rstrip("/")
        self.app = app
        self._auth = (client_id, client_secret)
        self._timeout = timeout
        self._pid = None if client else os.getpid()  # None: the caller's client, left alone
        self._http = client or httpx.Client(timeout=timeout)
        self._inherited: list[httpx.Client] = []
        self.retries = retries

    @property
    def _client(self) -> httpx.Client:
        # a forked worker (Celery, gunicorn) must not write to its parent's connections; the old client is kept, as
        # closing it would close them for the parent too
        if self._pid is not None and self._pid != os.getpid():
            self._inherited.append(self._http)
            self._http, self._pid = httpx.Client(timeout=self._timeout), os.getpid()
        return self._http

    def _request(self, method: str, path: str, *, params: dict[str, Any] | None = None,
                 body: dict[str, Any] | None = None, auth: Any = None, headers: dict[str, str] | None = None,
                 safe: bool = False) -> httpx.Response:
        return send_sync(method, lambda extra: self._client.request(
            method, self.base + path, params=params, json=body, auth=auth or self._auth,
            headers={**extra, **(headers or {})}), safe=safe, retries=self.retries)

    def _send(self, method: str, path: str, *, params: dict[str, Any] | None = None,
              body: dict[str, Any] | None = None, safe: bool = False) -> dict[str, Any]:
        return _checked(self._request(method, path, params=params, body=body, safe=safe))

    def my_tenants(self, user_token: str) -> list[dict[str, Any]]:
        """:meth:`MaturaAPI.my_tenants`."""
        r = self._request("GET", "/v1/me/tenants", headers=_bearer(user_token), auth=_no_auth)
        return _checked(r)["items"]

    def revocations(self) -> dict[str, Any]:
        """:meth:`MaturaAPI.revocations`."""
        return self._send("GET", f"/v1/apps/{_seg(self.app)}/revocations")

    def snapshot(self, tenant: str | None = None, *, limit: int | None = None, page: str | None = None) -> dict[str, Any]:
        """:meth:`MaturaAPI.snapshot`."""
        return self._send("GET", f"/v1/apps/{_seg(self.app)}/snapshot", params=_snapshot_params(tenant, limit, page))

    def snapshot_pages(self, tenant: str | None = None, *, limit: int = SNAPSHOT_PAGE) -> Iterator[dict[str, Any]]:
        """:meth:`MaturaAPI.snapshot_pages`."""
        page: str | None = None
        while True:
            snap = self.snapshot(tenant, limit=limit, page=page)
            yield snap
            following = snap.get("next_page")
            if not following:
                return
            if following == page:
                raise RuntimeError(f"matura: the snapshot of {tenant or 'the index'} does not move on from {page}")
            page = following

    def snapshot_users(self, tenant: str, users: Iterable[str]) -> list[dict[str, Any]]:
        """:meth:`MaturaAPI.snapshot_users`."""
        wanted = _Wanted(tenant, users)
        try:
            for params in wanted.calls():
                wanted.take(self._send("GET", f"/v1/apps/{_seg(self.app)}/snapshot", params=params))
        except MaturaAPIError as exc:
            if exc.problem != "too-many-rows":
                raise
            for page in self.snapshot_pages(tenant):
                if wanted.take(page):
                    break
        return wanted.found

    def index(self, *, limit: int = SNAPSHOT_PAGE) -> dict[str, Any]:
        """:meth:`MaturaAPI.index`."""
        return _merge_index(list(self.snapshot_pages(limit=limit)))

    def tenants(self) -> list[str]:
        """The ids of every tenant that has the app enabled, from every page of the index."""
        return [t for p in self.snapshot_pages() for t in p.get("tenants") or []]

    def placement(self, tenant: str) -> dict[str, Any]:
        return self._send("GET", f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}")

    def credentials(self, tenant: str, *, migrate: bool = False) -> dict[str, Any]:
        return self._send("POST", f"/v1/apps/{_seg(self.app)}/placements/{_seg(tenant)}/credentials",
                          body={"purpose": "migrate" if migrate else "runtime"}, safe=True)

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

    def binding_deleted(self, tenant: str, service: str, report: dict[str, int] | None = None) -> dict[str, Any]:
        body: dict[str, Any] = {"tenant": tenant}
        if report is not None:
            body["report"] = {"counts": report}
        return self._send("POST", self._bindings(service) + ":deleted", body=body)

    def binding_credentials(self, tenant: str, service: str, *, migrate: bool = False) -> dict[str, Any]:
        return self._send("POST", self._bindings(service) + "/credentials",
                          body={"tenant": _tenant(tenant), "purpose": "migrate" if migrate else "runtime"},
                          safe=True)

    def app_binding_credentials(self, service: str, *, migrate: bool = False) -> dict[str, Any]:
        return self._send("POST", self._bindings(service) + "/credentials",
                          body={"purpose": "migrate" if migrate else "runtime"}, safe=True)

    # entitlements, usage, quotas and data keys: see the calls of the same names in MaturaAPI
    def _tenant_path(self, tenant: str) -> str:
        return f"/v1/apps/{_seg(self.app)}/tenants/{_seg(tenant)}"

    def entitlements(self, tenant: str) -> TenantEntitlements:
        return TenantEntitlements.from_response(self._send("GET", self._tenant_path(tenant) + "/entitlements"))

    def record_audit(self, tenant: str, events: Iterable[AuditEvent | Mapping[str, Any]]) -> int:
        """:meth:`MaturaAPI.record_audit`."""
        body, headers = audit_request(tenant, events)
        r = self._request("POST", self._tenant_path(tenant) + "/audit", body=body, headers=headers)
        return int(_checked(r)["recorded"])

    def request_approval(self, tenant: str, *, id: Any, person: Any, agent: Any, permission: str, summary: str,
                         expires_in: int | None = None) -> dict[str, Any]:
        """:meth:`MaturaAPI.request_approval`."""
        body = approval_body(id, person, agent, permission, summary, expires_in)
        return self._send("POST", self._tenant_path(tenant) + "/approvals", body=body, safe=True)

    def get_approval(self, tenant: str, id: Any) -> dict[str, Any]:
        """:meth:`MaturaAPI.get_approval`."""
        return self._send("GET", f"{self._tenant_path(tenant)}/approvals/{_seg(id)}")

    def use_approval(self, tenant: str, id: Any) -> dict[str, Any]:
        """:meth:`MaturaAPI.use_approval`."""
        return self._send("POST", f"{self._tenant_path(tenant)}/approvals/{_seg(id)}:use")

    def approved(self, tenant: str, id: Any, *, timeout: float | None = None) -> bool:
        """:meth:`MaturaAPI.approved`; it blocks the thread."""
        return wait_and_use_sync(self, tenant, id, timeout)

    def record_usage(self, tenant: str, events: list[Usage | Mapping[str, Any]]) -> dict[str, str]:
        body = {"events": [usage_body(e) for e in events]}
        return usage_results(self._send("POST", self._tenant_path(tenant) + "/usage", body=body, safe=True))

    def consume_quota(self, tenant: str, usage: Usage | Mapping[str, Any]) -> Quota:
        path = self._tenant_path(tenant) + "/quota:consume"
        return Quota.from_response(self._send("POST", path, body=usage_body(usage), safe=True))

    def new_data_key(self, tenant: str) -> dict[str, Any]:
        return _data_key(self._send("POST", self._tenant_path(tenant) + "/data-keys", safe=True))

    def unwrap_data_key(self, tenant: str, wrapped: bytes) -> bytes:
        r = self._send("POST", self._tenant_path(tenant) + "/data-keys:unwrap", body=_unwrap_body(wrapped), safe=True)
        return base64.b64decode(r["plaintext"])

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


def _snapshot_params(tenant: str | None, limit: int | None, page: str | None) -> dict[str, Any] | None:
    params: dict[str, Any] = {}
    if tenant:
        params["tenant"] = tenant
    if limit:
        params["limit"] = limit
    if page:
        params["page"] = page
    return params or None


class _Wanted:
    """The users :meth:`MaturaAPI.snapshot_users` asks for, and those found."""

    def __init__(self, tenant: str, users: Iterable[str]):
        self.tenant = _tenant(tenant)
        self.users = [str(u) for u in users]
        self.missing = {u.lower() for u in self.users}
        self.found: list[dict[str, Any]] = []

    def calls(self) -> Iterator[dict[str, Any]]:
        for at in range(0, len(self.users), SNAPSHOT_USERS_CAP):
            yield {"tenant": self.tenant, "users": ",".join(self.users[at:at + SNAPSHOT_USERS_CAP])}

    def take(self, snap: dict[str, Any]) -> bool:
        """Keep the rows asked for; whether none is missing any more."""
        if str((snap.get("tenant") or {}).get("id")).lower() != str(self.tenant).lower():
            raise RoutingError(f"maturad answered with another tenant's users when asked for {self.tenant}")
        for row in snap.get("users") or []:
            user = str(row.get("id")).lower()
            if user in self.missing:
                self.missing.discard(user)
                self.found.append(row)
        return not self.missing


def _merge_index(pages: list[dict[str, Any]]) -> dict[str, Any]:
    first = pages[0]
    return {"cursor": first.get("cursor"), "as_of_version": first.get("as_of_version"),
            "roles": first.get("roles") or [],
            "tenants": [t for p in pages for t in p.get("tenants") or []],
            "tenants_left": [e for p in pages for e in p.get("tenants_left") or []]}


def snapshot_events(snap: dict[str, Any]) -> list[dict[str, Any]]:
    """Turn a snapshot into events the contract applies with the same version rule (no event ids: not de-duplicated)."""
    def ev(obj: str, typ: str, payload: dict[str, Any]) -> dict[str, Any]:
        return {"type": f"matura.{typ}", "data": {"object": obj, "version": payload.get("version", 0), obj: payload}}

    out = [ev("app_role", "app.role.updated", r) for r in snap.get("roles") or []]
    if snap.get("tenant"):
        out.append(ev("tenant", "tenant.updated", snap["tenant"]))
    out += [ev("workspace", "workspace.updated", w) for w in snap.get("workspaces") or []]
    out += [ev("membership", "membership.updated", m) for m in snap.get("memberships") or []]
    out += [ev("user", "user.updated", u) for u in snap.get("users") or []]
    out += [ev("grant", "grant.added", g) for g in snap.get("grants") or []]
    if snap.get("placement"):
        out.append(ev("placement", "placement.updated", snap["placement"]))
    return out


#: What the streams of blocked tenants in ``matura_sync_cursor`` start with; the tenant's id follows.
_BLOCKED = "blocked:"


@dataclass
class FeedReport:
    """What one catch-up of :class:`Sync` did."""

    applied: int = 0
    """Events that were new."""
    skipped: dict[str, str] = field(default_factory=dict)
    """Event id: why it is invalid. It is not tried again."""
    blocked: dict[str, str] = field(default_factory=dict)
    """Tenant: why its events wait. The next catch-up tries again."""

    @property
    def ok(self) -> bool:
        """Every event read was applied."""
        return not self.skipped and not self.blocked

    def _add(self, other: FeedReport) -> None:
        self.applied += other.applied
        self.skipped.update(other.skipped)
        self.blocked.update(other.blocked)


def _tenant_of(event: dict[str, Any]) -> str:
    return str(event.get("tenantid") or "").lower()


class Sync:
    """Keeps the contract tables current from the feed: ``bootstrap`` once, then ``catch_up`` at start-up and hourly.

    ``begin`` returns a context manager yielding a connection in a transaction (for example ``engine.begin``).
    Each page is applied and its cursor stored in one transaction, so a crash repeats at most one page.

    One tenant holds nobody back: when an event of a tenant cannot be applied (its hook fails, say), that tenant's
    events wait, in order, and the others go on. Its place in the feed is kept in ``matura_sync_cursor``, under
    ``blocked:<tenant>``, and the next catch-up starts with it. An event that lacks what the contract needs is skipped.
    """

    def __init__(self, api: MaturaAPI, contract: Contract, begin: Any, *, revocations: Any = None,
                 snapshot_limit: int = SNAPSHOT_PAGE):
        self.api = api
        self.contract = contract
        self.begin = begin
        self.revocations = revocations
        self.snapshot_limit = snapshot_limit
        self._pruned: float | None = None  # when matura_inbox was last pruned (monotonic)

    async def _prune(self) -> None:
        """Forget old event ids, at most once an hour, in transactions of their own; a failure waits for the next."""
        now = time.monotonic()
        if self._pruned is not None and now - self._pruned < PRUNE_EVERY:
            return
        self._pruned = now
        try:
            for _ in range(PRUNE_BATCHES):
                async with self.begin() as conn:
                    if await self.contract.prune_inbox(conn) < PRUNE_BATCH:
                        break
        except Exception:  # housekeeping must not fail a catch-up
            log.warning("matura: pruning matura_inbox failed", exc_info=True)

    async def bootstrap(self) -> str:
        """Snapshot every tenant that has the app, a page at a time, each page applied in a transaction of its own;
        give the tenants that left the events they missed (:meth:`Contract.apply_left`); repair what a snapshot cannot
        carry as rows, deleted roles and purged tenants (:meth:`Contract.reconcile`); then store the cursor of the
        index's first page."""
        from sqlalchemy import text

        index: dict[str, Any] | None = None
        async for page in self.api.snapshot_pages(limit=self.snapshot_limit):
            if index is None:
                index = {**_merge_index([page]), "tenants": [], "tenants_left": []}
                events = snapshot_events(page)
            else:  # every page carries the roles: the first page's are applied
                events = snapshot_events({**page, "roles": []})
            left = page.get("tenants_left") or []
            index["tenants"] += page.get("tenants") or []
            index["tenants_left"] += [{"tenant": {"id": (e.get("tenant") or {}).get("id")}} for e in left]  # ids suffice
            async with self.begin() as conn:
                for e in events:
                    await self.contract.apply(conn, e, dedupe=False)
                await self.contract.apply_left(conn, self.api.app, left)
        assert index is not None
        for tid in index["tenants"]:
            try:
                async for page in self.api.snapshot_pages(tid, limit=self.snapshot_limit):
                    async with self.begin() as conn:
                        for e in snapshot_events({**page, "roles": []}):  # the index's are applied
                            await self.contract.apply(conn, e, dedupe=False)
            except MaturaAPIError as exc:
                if exc.status != 404:  # gone since the index was read: the feed says so
                    raise
        async with self.begin() as conn:
            await self.contract.reconcile(conn, index, listed_in(index))
            # every tenant is as the snapshot has it: none waits for an event any more
            await _maybe(conn.execute(text("DELETE FROM matura_sync_cursor WHERE substr(stream, 1, :n) = :p"),
                                      {"n": len(_BLOCKED), "p": _BLOCKED}))
            await self.contract.save_cursor(conn, index["cursor"])
        return index["cursor"]

    async def catch_up(self, max_pages: int = 1000) -> int:
        """:meth:`catch_up_report` for callers that only count the new events: it logs the events skipped and the
        tenants blocked."""
        report = await self.catch_up_report(max_pages)
        for event, why in report.skipped.items():
            log.warning("matura: skipped the invalid event %s: %s", event, why)
        for tenant, why in report.blocked.items():
            log.error("matura: the events of tenant %s wait for the next catch-up: %s", tenant, why)
        return report.applied

    async def catch_up_report(self, max_pages: int = 1000) -> FeedReport:
        """Apply every change after the stored cursor, after those that blocked tenants wait for, prune
        ``matura_inbox`` now and then, and say what was done. It raises what concerns every tenant: maturad or the
        database cannot be reached, or an event of no tenant cannot be applied."""
        from sqlalchemy import text

        report = FeedReport()
        async with self.begin() as conn:
            cursor = await self.contract.cursor(conn)
            rows = await _maybe(conn.execute(
                text("SELECT stream, cursor FROM matura_sync_cursor WHERE substr(stream, 1, :n) = :p ORDER BY stream"),
                {"n": len(_BLOCKED), "p": _BLOCKED}))
            blocked = {row[0][len(_BLOCKED):]: row[1] for row in rows}
        if cursor is None:
            cursor = await self.bootstrap()
            blocked = {}
        for tenant, place in blocked.items():
            try:
                await self._resume(tenant, place, cursor, max_pages, report)
            except CursorExpired:  # the feed no longer has what it waits for
                try:
                    cursor = await self.bootstrap()
                except Exception as exc:  # noqa: BLE001 - the others go on
                    report.blocked[tenant] = _why(exc)
                else:
                    report.blocked.clear()
                    break
        for _ in range(max_pages):
            try:
                page = await self.api.changes(cursor)
            except CursorExpired:
                cursor = await self.bootstrap()
                report.blocked.clear()
                continue
            part = FeedReport()
            async with self.begin() as conn:
                for e in page["items"]:
                    if not isinstance(e, dict):
                        continue
                    if self.revocations is not None:
                        self.revocations.apply(e)
                    tenant = _tenant_of(e)
                    if tenant in report.blocked or tenant in part.blocked:
                        continue
                    await self._apply_one(conn, e, part)
                    if tenant in part.blocked:
                        # from this page on; where another process already has it waiting since earlier, from there
                        await _maybe(conn.execute(text(
                            "INSERT INTO matura_sync_cursor (stream, cursor, synced_at) VALUES (:s, :c, :t) "
                            "ON CONFLICT (stream) DO NOTHING"),
                            {"s": _BLOCKED + tenant, "c": cursor, "t": self.contract._d.ts(None)}))
                await self.contract.save_cursor(conn, page["next_cursor"])
            report._add(part)
            cursor = page["next_cursor"]
            if not page.get("has_more"):
                break
        await self._prune()
        return report

    async def _apply_one(self, conn: Any, event: dict[str, Any], report: FeedReport) -> None:
        """Apply one event in a savepoint. An invalid event is noted as skipped, the failure of a tenant's event as
        blocking that tenant; what is raised stops the feed."""
        from sqlalchemy import text

        await _maybe(conn.execute(text("SAVEPOINT matura_event")))
        try:
            new = await self.contract.apply(conn, event)
            await _maybe(conn.execute(text("RELEASE SAVEPOINT matura_event")))
        except Exception as exc:
            try:
                await _maybe(conn.execute(text("ROLLBACK TO SAVEPOINT matura_event")))
            except Exception:  # noqa: BLE001 - the connection is gone: nobody's event is at fault
                raise exc from None
            tenant = _tenant_of(event)
            if isinstance(exc, InvalidEvent):
                report.skipped[str(event.get("id") or "")] = _why(exc)
            elif tenant:
                report.blocked[tenant] = _why(exc)
            else:
                raise
        else:
            report.applied += new

    async def _resume(self, tenant: str, cursor: str, others: str, max_pages: int, report: FeedReport) -> None:
        """Give a blocked tenant the events it waits for, up to the cursor the others are at or the end of the feed."""
        from sqlalchemy import text

        stream = _BLOCKED + tenant
        for _ in range(max_pages):
            page = await self.api.changes(cursor)
            following = page["next_cursor"]
            done = not page.get("has_more") or following == others
            part = FeedReport()
            async with self.begin() as conn:
                for e in page["items"]:
                    if isinstance(e, dict) and _tenant_of(e) == tenant:
                        await self._apply_one(conn, e, part)
                        if part.blocked:
                            break  # it stays at the start of this page
                else:
                    if done:  # unless another process moved it meanwhile
                        await _maybe(conn.execute(text(
                            "DELETE FROM matura_sync_cursor WHERE stream = :s AND cursor = :c"),
                            {"s": stream, "c": cursor}))
                    else:
                        await self.contract.save_cursor(conn, following, stream)
            report._add(part)
            if done or part.blocked:
                return
            cursor = following
        report.blocked[tenant] = "it has not caught up yet"


def _why(exc: Exception) -> str:
    return str(exc) or type(exc).__name__
