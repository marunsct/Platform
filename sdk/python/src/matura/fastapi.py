# SPDX-License-Identifier: Apache-2.0
"""FastAPI integration: the verified principal as a dependency, permission checks and the webhook receiver."""

from __future__ import annotations

import inspect
import json
from collections.abc import Callable
from typing import Any

from fastapi import APIRouter, BackgroundTasks, Depends, FastAPI, HTTPException, Request, Response
from fastapi.responses import JSONResponse

from .contract import Contract
from .placements import TenantError
from .principal import Principal
from .signatures import BadSignature, verify
from .tokens import InvalidToken, Verifier, bearer


class TenantHTTPError(HTTPException):
    """A :class:`matura.TenantError` as an HTTP answer: 503 with ``Retry-After`` while the tenant's data is not ready,
    403 when it is suspended or the token names no tenant."""

    def __init__(self, error: TenantError):
        headers = {"Retry-After": str(error.retry_after)} if error.retry_after else None
        super().__init__(error.status, error.detail, headers=headers)
        self.problem = error.problem


async def tenant_problem(_request: Request, exc: Exception) -> JSONResponse:
    """Exception handler: problem+json with the problem type, for example ``…/problems/tenant-not-ready``."""
    e = exc if isinstance(exc, TenantHTTPError) else TenantHTTPError(exc)  # type: ignore[arg-type]
    return JSONResponse({"type": "https://matura.dev/problems/" + e.problem, "status": e.status_code,
                         "detail": e.detail}, status_code=e.status_code, headers=e.headers,
                        media_type="application/problem+json")


def _tenant_session(matura: MaturaFastAPI, router: Any) -> Callable[..., Any]:
    if router is None:
        def unconfigured() -> None:
            raise RuntimeError("tenant_session needs MaturaFastAPI(verifier, tenants=TenantRouter(...))")
        return unconfigured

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

    # scope="function" (FastAPI 0.121+) commits before the response is sent, so a failed commit is not answered 2xx
    scope = {"scope": "function"} if "scope" in inspect.signature(Depends).parameters else {}

    async def tenant_session(session: Any = Depends(opened, **scope)) -> Any:
        return session

    return tenant_session


class MaturaFastAPI:
    """``principal`` is a FastAPI dependency; ``require_permission("workflow.write")`` another.

    ``on_principal`` (optional) runs after verification, for example to write the just-in-time contract rows.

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
        if self.on_principal is not None:
            r = self.on_principal(request, p)
            if hasattr(r, "__await__"):
                await r
        request.state.matura_principal = p
        return p

    def require_permission(self, *perms: str) -> Callable[..., Any]:
        async def dep(request: Request) -> Principal:
            p = await self.principal(request)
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
                   revocations: Any = None, after_commit: Callable[[dict[str, Any]], Any] | None = None) -> APIRouter:
    """``POST /matura/events``: verify the signature, then apply the event in one transaction (contract §10.2).

    ``revocations`` (a :class:`matura.Revocations`) gets each revocation event, so revoked tokens stop at once.

    ``after_commit`` gets each event that was new, in a background task once it is committed and answered: for slow
    work such as :meth:`matura.migrate.Migrator.handle_event`, or ``router.handle_event`` of a tenant router."""
    router = APIRouter()

    @router.post(path, include_in_schema=False)
    async def receive(request: Request, background: BackgroundTasks) -> Response:
        body = await request.body()
        try:
            verify(secret, request.headers.get("matura-signature"), body)
        except BadSignature as exc:
            raise HTTPException(401, str(exc)) from None
        try:
            event = json.loads(body)
        except ValueError:
            raise HTTPException(400, "body is not JSON") from None
        if revocations is not None:
            revocations.apply(event)
        async with begin() as conn:
            new = await contract.apply(conn, event)
        if new and after_commit is not None:
            background.add_task(after_commit, event)
        return Response(status_code=204)

    return router
