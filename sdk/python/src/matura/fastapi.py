# SPDX-License-Identifier: Apache-2.0
"""FastAPI integration: the verified principal as a dependency, permission checks and the webhook receiver."""

from __future__ import annotations

import inspect
import json
import logging
from collections.abc import Callable
from typing import Any

from fastapi import APIRouter, BackgroundTasks, Depends, FastAPI, HTTPException, Request, Response
from fastapi.responses import JSONResponse

from .contract import Contract, InvalidEvent
from .errors import PROBLEM_TYPE_PREFIX
from .placements import RoutingError, TenantError
from .principal import Principal
from .signatures import BadSignature, require_secret, verify
from .tokens import InvalidToken, KeysUnavailable, PermissionsUnavailable, Verifier, bearer

log = logging.getLogger("matura.fastapi")

#: Largest webhook body accepted unless ``max_bytes`` says otherwise.
MAX_WEBHOOK_BYTES = 1 << 20


class TenantHTTPError(HTTPException):
    """A :class:`matura.TenantError` as an HTTP answer: 503 with ``Retry-After`` while the tenant's data is not ready,
    403 when it is suspended or the token names no tenant."""

    def __init__(self, error: TenantError):
        headers = {"Retry-After": str(error.retry_after)} if error.retry_after else None
        super().__init__(error.status, error.detail, headers=headers)
        self.problem = error.problem


async def tenant_problem(_request: Request, exc: Exception) -> JSONResponse:
    """Exception handler: problem+json with the problem type, for example ``urn:matura:problem:tenant-not-ready``."""
    e = exc if isinstance(exc, TenantHTTPError) else TenantHTTPError(exc)  # type: ignore[arg-type]
    return JSONResponse({"type": PROBLEM_TYPE_PREFIX + e.problem, "status": e.status_code,
                         "detail": e.detail}, status_code=e.status_code, headers=e.headers,
                        media_type="application/problem+json")


def _tenant_session(matura: MaturaFastAPI, router: Any) -> Callable[..., Any]:
    if router is None:
        def unconfigured() -> None:
            raise RuntimeError("tenant_session needs MaturaFastAPI(verifier, tenants=TenantRouter(...))")
        return unconfigured
    if "scope" not in inspect.signature(Depends).parameters:
        raise RuntimeError("tenant_session needs FastAPI 0.121 or later")

    if inspect.iscoroutinefunction(router.credentials):
        async def opened(p: Principal = Depends(matura.principal)):
            try:
                async with router.tenant_session(p) as session:
                    yield session
            except TenantError as exc:
                raise TenantHTTPError(exc) from exc
    else:
        def opened(p: Principal = Depends(matura.principal)):
            try:
                with router.tenant_session(p) as session:
                    yield session
            except TenantError as exc:
                raise TenantHTTPError(exc) from exc

    # scope="function" commits before the response is sent, so a failed commit is not answered 2xx
    async def tenant_session(session: Any = Depends(opened, scope="function")) -> Any:
        return session

    return tenant_session


class MaturaFastAPI:
    """``principal`` is a FastAPI dependency; ``require_permission("workflow.write")`` another. A missing or bad token
    is answered 401; while no signing key can be loaded (:class:`matura.tokens.KeysUnavailable`) the answer is 503 with
    ``Retry-After``, as it is while the permissions of a token with ``perms_ref`` cannot be read
    (:class:`matura.tokens.PermissionsUnavailable`).

    ``on_principal`` (optional) runs after verification, for example to write the just-in-time contract rows. When it
    returns a :class:`matura.Principal`, that one is the request's from then on.

    With ``tenants`` (a :class:`matura.db.TenantRouter` or ``SyncTenantRouter``), ``Depends(matura.tenant_session)`` is
    a database session routed and scoped to the caller's tenant; call :meth:`install` to answer its refusals as
    problem+json.
    """

    def __init__(self, verifier: Verifier, *, on_principal: Callable[[Request, Principal], Any] | None = None,
                 tenants: Any = None):
        self.verifier = verifier
        self.on_principal = on_principal
        self.tenant_session = _tenant_session(self, tenants)

    def install(self, app: FastAPI) -> None:
        app.add_exception_handler(TenantHTTPError, tenant_problem)
        app.add_exception_handler(TenantError, tenant_problem)

    async def principal(self, request: Request) -> Principal:
        cached = getattr(request.state, "matura_principal", None)
        if cached is not None:
            return cached
        try:
            p = await self.verifier.averify(bearer(request.headers.get("authorization")))
        except InvalidToken as exc:
            raise HTTPException(401, str(exc), headers={"WWW-Authenticate": 'Bearer realm="matura"'}) from None
        except KeysUnavailable as exc:
            log.warning("matura: %s", exc)  # the reason names the endpoint, so the caller is not told it
            raise HTTPException(503, "sign-in cannot be checked at the moment; try again",
                                headers={"Retry-After": str(exc.retry_after)}) from None
        except PermissionsUnavailable as exc:
            log.warning("matura: %s", exc)
            raise HTTPException(503, "your permissions cannot be read at the moment; try again",
                                headers={"Retry-After": str(exc.retry_after)}) from None
        if self.on_principal is not None:
            r = self.on_principal(request, p)
            if hasattr(r, "__await__"):
                r = await r
            if isinstance(r, Principal):
                p = r
        request.state.matura_principal = p
        return p

    def require_permission(self, *perms: str) -> Callable[..., Any]:
        async def dep(request: Request) -> Principal:
            p = await self.principal(request)
            if p.perms_ref and perms:  # the app's configuration lacks something, not the caller
                raise HTTPException(500, "this token carries perms_ref: configure RolePermissions")
            missing = [x for x in perms if not p.has(x)]
            if missing:
                raise HTTPException(403, f"you need the permission {', '.join(missing)}; ask a tenant admin for a "
                                         "role that includes it")
            return p
        return Depends(dep)

    def require_tenant(self) -> Callable[..., Any]:
        async def dep(request: Request) -> Principal:
            p = await self.principal(request)
            if not p.tenant_id:
                raise HTTPException(403, "choose an organisation first")
            return p
        return Depends(dep)


def webhook_router(secret: str | bytes, contract: Contract, begin: Any, path: str = "/matura/events", *,
                   revocations: Any = None, after_commit: Callable[[dict[str, Any]], Any] | None = None,
                   max_bytes: int = MAX_WEBHOOK_BYTES) -> APIRouter:
    """``POST /matura/events``: verify the signature, then apply the event in one transaction (contract §10.2).

    ``revocations`` (a :class:`matura.Revocations`) gets each revocation event, so revoked tokens stop at once.

    ``after_commit`` gets each event that was new, in a background task once it is committed and answered: for slow
    work such as :meth:`matura.migrate.Migrator.handle_event`, or ``router.handle_event`` of a tenant router.

    An event that lacks what the contract needs is answered 400, a body over ``max_bytes`` (1 MiB) 413, without being
    read to its end. An empty ``secret`` raises :class:`ValueError`."""
    require_secret(secret)
    router = APIRouter()

    @router.post(path, include_in_schema=False)
    async def receive(request: Request, background: BackgroundTasks) -> Response:
        event = await _signed_event(secret, request, max_bytes)
        if revocations is not None:
            revocations.apply(event)
        try:
            async with begin() as conn:
                new = await contract.apply(conn, event)
        except InvalidEvent as exc:
            raise HTTPException(400, str(exc)) from None
        if new and after_commit is not None:
            background.add_task(after_commit, event)
        return Response(status_code=204)

    return router


def tenant_webhook_router(secret: str | bytes, sync: Any, path: str = "/matura/events", *,
                          after_response: Callable[[dict[str, Any]], Any] | None = None,
                          max_bytes: int = MAX_WEBHOOK_BYTES) -> APIRouter:
    """``POST /matura/events`` for contract tables in every tenant's storage: verify the signature, then give the event
    to ``sync`` (a :class:`matura.tenantsync.TenantSync`), which writes it where it belongs.

    The answer is 204 also when a tenant's storage cannot be written now: refusing the event would hold up every other
    tenant's events behind it. The storage gets it from the change feed, so ``sync.catch_up()`` must run at start-up
    and at least hourly. 401 for a bad signature, 400 for a body that is no event or names no tenant it should.

    ``after_response`` gets every accepted event in a background task (it may see one again): for
    ``router.handle_event`` of a tenant router or :meth:`matura.migrate.Migrator.handle_event`.

    A body over ``max_bytes`` (1 MiB) is answered 413, without being read to its end. An empty ``secret`` raises
    :class:`ValueError`."""
    require_secret(secret)
    router = APIRouter()

    @router.post(path, include_in_schema=False)
    async def receive(request: Request, background: BackgroundTasks) -> Response:
        event = await _signed_event(secret, request, max_bytes)
        try:
            report = await sync.apply(event)
        except (RoutingError, InvalidEvent) as exc:
            raise HTTPException(400, str(exc)) from None
        for tenant, why in {**report.waiting, **report.failed}.items():
            log.warning("matura: event %s left to the next catch-up for %s: %s", event.get("id"), tenant, why)
        if after_response is not None:
            background.add_task(after_response, event)
        return Response(status_code=204)

    return router


async def _limited_body(request: Request, max_bytes: int) -> bytes:
    """The request's body, refused (413) as soon as it is known to be larger than ``max_bytes``: anyone can send one,
    and its signature can only be checked once it has been read."""
    too_large = HTTPException(413, "the event is too large")
    declared = request.headers.get("content-length", "")
    if declared.isdecimal() and (len(declared) > 18 or int(declared) > max_bytes):
        raise too_large
    body = bytearray()
    async for chunk in request.stream():  # a chunked body declares no length
        body += chunk
        if len(body) > max_bytes:
            raise too_large
    return bytes(body)


async def _signed_event(secret: str | bytes, request: Request, max_bytes: int) -> dict[str, Any]:
    body = await _limited_body(request, max_bytes)
    try:
        verify(secret, request.headers.get("matura-signature"), body)
    except BadSignature as exc:
        raise HTTPException(401, str(exc)) from None
    try:
        event = json.loads(body)
    except ValueError:
        raise HTTPException(400, "body is not JSON") from None
    if not isinstance(event, dict):
        raise HTTPException(400, "body is not a CloudEvent")
    return event
