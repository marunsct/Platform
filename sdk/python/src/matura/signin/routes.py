# SPDX-License-Identifier: Apache-2.0
"""The sign-in kit's routes and answers for FastAPI (contract §13.2, §13.4 to §13.6)."""

from __future__ import annotations

import asyncio
import inspect
import logging
from collections.abc import Awaitable, Callable
from datetime import UTC, datetime
from typing import TYPE_CHECKING, Any
from urllib.parse import parse_qs, quote, urlencode

from fastapi import APIRouter, Request, Response
from fastapi.responses import HTMLResponse, JSONResponse, PlainTextResponse, RedirectResponse

from ..apikeys import APIKeysUnavailable, is_api_key
from ..fastapi import _limited_body
from ..principal import Principal
from ..tokens import InvalidToken, KeysUnavailable
from ..tokens import bearer as bearer_token
from . import Refused, Session, rules
from .page import HEADERS, error_page
from .realm import Unavailable, claims_of, read_json
from .session import (
    SESSION_SECONDS,
    Contents,
    cookie_names,
    hashed,
    random_text,
    split,
    store_cookie,
    unseal,
)

if TYPE_CHECKING:
    from . import SignIn

log = logging.getLogger("matura.signin")

_STATE = "matura.signin"
_MAX_FORM = 64 << 10
_RETRY_SECONDS = 5
_MAX_ASKED = 20


class _Pending:
    """What this request has settled so far: the cookies its answer will carry, and who sent it."""

    def __init__(self) -> None:
        self.cookies: dict[str, tuple[str, int]] = {}  # name: (value, max-age)
        self.signed_in: tuple[Contents, Principal] | None = None


class CookieMiddleware:
    """Puts the kit's cookies on the answer, whoever makes it."""

    def __init__(self, app: Any, secure: bool):
        self.app = app
        self.attributes = "; Path=/; HttpOnly; SameSite=Lax" + ("; Secure" if secure else "")

    async def __call__(self, scope: Any, receive: Any, send: Any) -> None:
        if scope["type"] != "http" or _STATE in scope:
            return await self.app(scope, receive, send)
        pending = scope[_STATE] = _Pending()
        started = False

        async def answer(message: Any) -> None:
            nonlocal started
            if message["type"] == "http.response.start":
                started = True
                if pending.cookies:
                    headers = [h for h in message.get("headers", ()) if h[0].lower() != b"cache-control"]
                    headers.append((b"cache-control", b"no-store"))
                    headers += [(b"set-cookie", f"{name}={value}; Max-Age={age}{self.attributes}".encode("latin-1"))
                                for name, (value, age) in pending.cookies.items()]
                    message = {**message, "headers": headers}
            await send(message)

        try:
            await self.app(scope, receive, answer)
        except Exception:
            if pending.cookies and not started:
                # the server's own answer to a crash comes from outside and would lose a session refreshed just now
                await PlainTextResponse("Internal Server Error", 500)(scope, receive, answer)
            raise


async def refused(_request: Request, exc: Exception) -> Response:
    assert isinstance(exc, Refused)
    return exc.response


def _pending(request: Request) -> _Pending:
    found = request.scope.get(_STATE)
    if found is None:
        raise RuntimeError("the sign-in kit is not part of this app: call signin.install(app)")
    return found


def _first(request: Request, name: str) -> str:
    return next(iter(request.query_params.getlist(name)), "")


async def _form(request: Request) -> dict[str, str]:
    """The first value of each field of a form sent as application/x-www-form-urlencoded."""
    if request.headers.get("content-type", "").partition(";")[0].strip().lower() != "application/x-www-form-urlencoded":
        return {}
    body = await _limited_body(request, _MAX_FORM)
    try:
        fields = parse_qs(body.decode("utf-8", "replace"), keep_blank_values=True, max_num_fields=50)
    except ValueError:
        return {}
    return {name: values[0] for name, values in fields.items()}


class Web:
    """The kit as FastAPI sees it."""

    def __init__(self, kit: SignIn):
        self.kit = kit
        self.sessions = kit.sessions
        self.realm = kit.realm

    def router(self) -> APIRouter:
        router = APIRouter(prefix=self.kit.prefix, include_in_schema=False)
        router.add_api_route("/sign-in", self.sign_in, methods=["GET"], response_model=None)
        router.add_api_route("/callback", self.callback, methods=["GET"], response_model=None)
        router.add_api_route("/sign-out", self.sign_out, methods=["POST"], response_model=None)
        router.add_api_route("/switch", self.switch, methods=["POST"], response_model=None)
        router.add_api_route("/me", self.me, methods=["GET"], response_model=None)
        if self.kit.matura_url:
            router.add_api_route("/organisations", self.organisations, methods=["GET"], response_model=None)
        if self.sessions.store is not None:
            router.add_api_route("/backchannel-logout", self.backchannel_logout, methods=["POST"], response_model=None)
        return router

    # --- answers ---

    async def refuse(self, code: str, page: bool, **more: Any) -> Response:
        status, text = rules.ERRORS.get(code) or (rules.STATUS[code], "")
        if page and text:
            response = await self._page(code, status)
        else:
            response = JSONResponse({"error": code, **more}, status)
        response.headers["Matura-Error"] = code
        response.headers["Cache-Control"] = "no-store"
        if code == "unavailable":
            response.headers["Retry-After"] = "5"
        if code == "invalid_token":
            response.headers["WWW-Authenticate"] = 'Bearer realm="matura"'
        return response

    async def _page(self, code: str, status: int) -> Response:
        if self.kit.error_page is not None:
            made = self.kit.error_page(code)
            if inspect.isawaitable(made):
                made = await made
            response = made if isinstance(made, Response) else HTMLResponse(str(made))
            if response.status_code == 200:
                response.status_code = status
            response.headers.setdefault("Content-Security-Policy", "frame-ancestors 'none'")
            return response
        return HTMLResponse(error_page(code, self.kit.prefix, self.kit.portal_url), status, HEADERS)

    def redirect(self, to: str) -> Response:
        return RedirectResponse(to, 303, {"Cache-Control": "no-store"})

    def sign_in_url(self, **query: str) -> str:
        return f"{self.kit.prefix}/sign-in" + (f"?{urlencode(query)}" if query else "")

    async def to_sign_in(self, code: str, page: bool, return_to: str, **query: str) -> Response:
        """A page goes to sign-in; anything else is told to."""
        if page:
            return self.redirect(self.sign_in_url(**query, return_to=return_to))
        return await self.refuse(code, False, sign_in_url=self.sign_in_url(**query))

    def finished(self, request: Request, to: str, body: dict[str, Any]) -> Response:
        if rules.wants_page(request.method, request.headers):
            return self.redirect(to)
        return JSONResponse(body, headers={"Cache-Control": "no-store"})

    def local(self, path: str) -> str:
        return path if rules.is_local_path(path) else self.kit.after_sign_in

    def address(self, request: Request) -> str:
        """The path and query of the request, as they were sent, when a browser may be sent back to them."""
        raw = (request.scope.get("raw_path") or quote(request.scope["path"]).encode()).split(b"?")[0]
        query = request.scope.get("query_string") or b""
        return self.local((raw + (b"?" + query if query else b"")).decode("latin-1"))

    # --- cookies ---

    def set_cookie(self, request: Request, name: str, value: str, age: int) -> None:
        _pending(request).cookies[name] = (value, age)

    def clear_session(self, request: Request, keep: Any = ()) -> None:
        for name in cookie_names(self.kit.names.session):
            if name in request.cookies and name not in keep:
                self.set_cookie(request, name, "", 0)

    def set_session(self, request: Request, held: Contents) -> bool:
        """Give the browser this session; False, and none, when it is too large for cookies."""
        parts = split(self.kit.names.session, self.sessions.sealed(held))
        if parts is None:
            return False
        self.put_session(request, held, parts)
        return True

    def put_session(self, request: Request, held: Contents, parts: dict[str, str]) -> None:
        self.clear_session(request, keep=parts)
        for name, value in parts.items():
            self.set_cookie(request, name, value, max(1, int(held.end - self.sessions.now())))

    # --- the session of a request ---

    async def authenticate(self, request: Request) -> tuple[Contents, Principal]:
        """The request's session, refreshed when it is due, and who it is for; :class:`Refused` without one."""
        pending = _pending(request)
        if pending.signed_in is None:
            pending.signed_in = await self._authenticate(request)
        return pending.signed_in

    async def _authenticate(self, request: Request) -> tuple[Contents, Principal]:
        held = await self.sessions.load(request.cookies)
        if held is None:
            raise Refused(await self._signed_out(request))
        page = rules.is_navigation(request.method, request.headers)
        principal: Principal | None = None
        try:
            principal = await self.realm.principal(held.at)
            if not self.sessions.due(held):
                return held, principal
        except InvalidToken:
            pass
        except Unavailable:
            if not self.sessions.due(held):
                raise Refused(await self.refuse("unavailable", page)) from None
        new, outcome = await self.sessions.renew(held)
        if new is None:
            if outcome == "unavailable" and principal is not None and self.sessions.now() < held.exp:
                return held, principal
            raise Refused(await self._not_renewed(request, held, outcome))
        if self.sessions.store is None and not self.set_session(request, new):
            self.clear_session(request)
            raise Refused(await self.refuse("session_too_large", page))
        try:
            return new, await self.realm.principal(new.at)
        except InvalidToken:
            raise Refused(await self._signed_out(request)) from None
        except Unavailable:
            raise Refused(await self.refuse("unavailable", page)) from None

    async def _signed_out(self, request: Request, **query: str) -> Response:
        self.clear_session(request)
        return await self.to_sign_in("signed_out", rules.is_navigation(request.method, request.headers),
                                     self.address(request), **query)

    async def _not_renewed(self, request: Request, held: Contents, outcome: str) -> Response:
        page, here = rules.is_navigation(request.method, request.headers), self.address(request)
        if outcome == "signed_out":
            return await self._signed_out(request)
        if outcome == "session_expired":
            return await self._signed_out(request, organisation=_tenant(held))
        if outcome == "step_up_required":
            return await self.to_sign_in(outcome, page, here, step_up="1", organisation=_tenant(held))
        if outcome != "spent":
            return await self.refuse(outcome, page)
        # another request may have been first, and its answer has the new cookie: look once more
        if not page:
            return await self.to_sign_in("signed_out", False, here)
        retry = self.kit.names.retry
        if retry in request.cookies:
            self.set_cookie(request, retry, "", 0)
            return await self._signed_out(request)
        self.set_cookie(request, retry, "1", _RETRY_SECONDS)
        return self.redirect(here)

    def require(self, permission: str | None, step_up: bool, bearer: bool) -> Callable[..., Awaitable[Session]]:
        async def signed_in(request: Request) -> Session:
            scheme = request.headers.get("authorization", "").strip().partition(" ")[0]
            by_token = bearer and scheme.lower() == "bearer"
            if by_token:
                token, principal = await self._bearer(request)
            else:
                if request.method not in ("GET", "HEAD", "OPTIONS"):
                    await self.check_site(request)
                held, principal = await self.authenticate(request)
                token = held.at
            page = not by_token and rules.is_navigation(request.method, request.headers)
            if permission is not None:
                if principal.perms_ref:
                    raise Refused(await self._not_expanded())
                if not principal.has(permission):
                    raise Refused(await self.refuse("forbidden", page, permission=permission))
            if step_up and principal.api_key is not None:
                raise Refused(await self.refuse("key_not_allowed", False))
            if step_up and not principal.mfa:
                if by_token:
                    response = await self.refuse("step_up_required", False)
                    response.headers["WWW-Authenticate"] = rules.STEP_UP_CHALLENGE
                    raise Refused(response)
                raise Refused(await self.to_sign_in("step_up_required", page, self.address(request), step_up="1",
                                                    organisation=principal.tenant_id or ""))

            if principal.api_key is not None:
                async def not_a_person() -> list[dict[str, Any]]:
                    raise Refused(await self.refuse("key_not_allowed", False))

                # the key itself is not handed on: another service must not get it as if it were a token
                return Session(principal, "", principal.api_key.expires_at, not_a_person)

            async def organisations() -> list[dict[str, Any]]:
                return await self.list_organisations(request, token, principal)

            return Session(principal, token, datetime.fromtimestamp(principal.claims["exp"], UTC), organisations)

        return signed_in

    async def _bearer(self, request: Request) -> tuple[str, Principal]:
        try:
            token = bearer_token(request.headers.get("authorization"))
            if self.kit.api_keys is not None and is_api_key(token):
                by_key = await self.kit.api_keys.verify(token)
                if by_key is None:
                    raise InvalidToken("not an API key that works here")
                return "", by_key
            principal = await self.realm.principal(token)
        except APIKeysUnavailable as exc:
            log.warning("matura: %s", exc)
            raise Refused(await self.refuse("unavailable", False)) from None
        except InvalidToken:
            raise Refused(await self.refuse("invalid_token", False)) from None
        except Unavailable:
            raise Refused(await self.refuse("unavailable", False)) from None
        if not principal.tenant_id:
            raise Refused(await self.refuse("no_organisation", False))
        return token, principal

    async def _not_expanded(self) -> Response:
        log.error("matura: a token carries perms_ref: give SignIn role_permissions, such as matura.RolePermissions")
        return await self.refuse("permissions_not_expanded", False)

    async def check_site(self, request: Request) -> None:
        if not rules.same_site(self.kit.app_url, request.headers):
            raise Refused(await self.refuse("cross_site", False))

    # --- signing in ---

    def pending_signins(self, request: Request) -> dict[str, Any]:
        name = self.kit.names.signin
        found = unseal(self.kit.signin_keys, name, request.cookies.get(name, ""))
        return rules.read_pending(found[0] if found else None)

    def set_pending_signins(self, request: Request, held: dict[str, Any]) -> None:
        name = self.kit.names.signin
        if held["p"]:
            self.set_cookie(request, name, self.kit.signin_keys[0].seal(name, rules.compact(held)),
                            rules.PENDING_SECONDS)
        elif name in request.cookies:
            self.set_cookie(request, name, "", 0)

    @property
    def redirect_uri(self) -> str:
        return f"{self.kit.app_url}{self.kit.prefix}/callback"

    async def authorize(self, request: Request, held: dict[str, Any], return_to: str, organisation: str, step_up: bool,
                        attempt: int) -> Response:
        try:
            to = await self.realm.browser_endpoint("authorization_endpoint")
        except Unavailable:
            self.set_pending_signins(request, held)
            return await self.refuse("unavailable", True)
        now = int(self.sessions.now())
        new = rules.pending(random_text(32), random_text(48), return_to, organisation, step_up, attempt, now)
        self.set_pending_signins(request, rules.add_pending(held, new, now))
        query = urlencode(rules.authorization_parameters(self.realm.client_id, self.redirect_uri, new))
        return self.redirect(f"{to}{'&' if '?' in to else '?'}{query}")

    async def sign_in(self, request: Request) -> Response:
        organisation = _first(request, "organisation")
        if organisation and not rules.names_organisation(organisation):
            return await self.refuse("not_a_member", True)
        return await self.authorize(request, self.pending_signins(request), self.local(_first(request, "return_to")),
                                    organisation, _first(request, "step_up") == "1", 0)

    async def callback(self, request: Request) -> Response:
        asked, others = rules.take_pending(self.pending_signins(request), _first(request, "state"),
                                           int(self.sessions.now()))
        if asked is None:
            return await self.refuse("state", True)
        self.set_pending_signins(request, others)
        outcome, held = await self._exchange(request, asked)
        if outcome in ("again", "again_with_step_up"):
            organisation = "" if asked["o"] == "@choose" else asked["o"]
            return await self.authorize(request, others, asked["r"], organisation,
                                        asked["u"] or outcome == "again_with_step_up", 1)
        if held is not None and not await self._start(request, held):
            outcome = "session_too_large"
        return await self.refuse(outcome, True) if outcome else self.redirect(asked["r"])

    async def _exchange(self, request: Request, asked: dict[str, Any]) -> tuple[str, Contents | None]:
        """What the realm's answer at the callback leads to: a session, or the outcome."""
        try:
            announced = (await self.realm.discovery()).get("authorization_response_iss_parameter_supported") is True
        except Unavailable:
            return "unavailable", None
        issuers = request.query_params.getlist("iss")
        if issuers != [self.realm.address.issuer] and (issuers or announced):
            return "state", None
        second = asked["n"] > 0
        if error := _first(request, "error"):
            return rules.callback_outcome(error, _first(request, "error_description"), second), None
        status, body = await self.realm.post("token_endpoint", {
            "grant_type": "authorization_code", "code": _first(request, "code"), "redirect_uri": self.redirect_uri,
            "code_verifier": asked["c"]})
        if status != 200:
            return rules.exchange_outcome(status, body, second), None
        now = int(self.sessions.now())
        held = self.sessions.with_answer(Contents(random_text(16), now, now + SESSION_SECONDS, 0, "", "", 0, ""), body)
        if held is None:
            return "sign_in_failed", None
        try:
            principal = await self.realm.check(held.at)
        except InvalidToken as exc:
            log.warning("matura: the code exchange gave a token this app does not accept: %s", exc)
            return "sign_in_failed", None
        except Unavailable:
            return "unavailable", None
        if not principal.tenant_id:
            return "no_organisation", None
        if asked["u"] and not principal.mfa:
            return "step_up_failed", None
        return "", held

    async def _start(self, request: Request, held: Contents) -> bool:
        store = self.sessions.store
        if store is None:
            return self.set_session(request, held)
        before = await self.sessions.load(request.cookies)
        half = random_text(32)
        await self.sessions.put(held.with_tokens(h=hashed(half)))
        if before is not None:
            await store.delete(before.id)
        self.put_session(request, held, {self.kit.names.session: store_cookie(held.id, half)})
        return True

    # --- the other routes ---

    async def switch(self, request: Request) -> Response:
        await self.check_site(request)
        form = await _form(request)
        organisation, return_to = form.get("organisation", ""), self.local(form.get("return_to", ""))
        page = rules.wants_page(request.method, request.headers)
        if not rules.names_organisation(organisation):
            return await self.refuse("not_a_member", page)
        if organisation.startswith("@"):
            to = self.sign_in_url(organisation=organisation, return_to=return_to)
            return self.finished(request, to, {"redirect": to})
        held = await self.sessions.load(request.cookies)
        new, outcome = (None, "signed_out") if held is None else await self.sessions.renew(held, organisation)
        if new is not None:
            if self.sessions.store is None and not self.set_session(request, new):
                self.clear_session(request)
                return await self.refuse("session_too_large", page)
            claims = Principal.from_claims(claims_of(new.at))
            return self.finished(request, return_to,
                                 {"organisation": {"id": claims.tenant_id, "slug": claims.tenant_slug}})
        if outcome in ("signed_out", "session_expired"):
            self.clear_session(request)
        if outcome in ("signed_out", "session_expired", "spent"):
            return await self.to_sign_in("signed_out", page, return_to, organisation=organisation)
        if outcome == "step_up_required":
            return await self.to_sign_in(outcome, page, return_to, step_up="1", organisation=organisation)
        return await self.refuse(outcome, page)

    async def sign_out(self, request: Request) -> Response:
        await self.check_site(request)
        everywhere, to = self.kit.sign_out == "everywhere", self.kit.after_sign_out
        held = await self.sessions.load(request.cookies)
        if held is not None and not await self.sessions.sign_out(held, everywhere):
            try:
                end = await self.realm.browser_endpoint("end_session_endpoint")
                to = end + "?" + urlencode({"client_id": self.realm.client_id, "post_logout_redirect_uri":
                                            self.kit.app_url + self.kit.after_sign_out})
            except Unavailable:
                log.warning("matura: signed out of the app, but the realm could not be told")
        self.clear_session(request)
        return self.finished(request, to, {"redirect": to})

    async def me(self, request: Request) -> Response:
        _, p = await self.authenticate(request)
        names = request.query_params.getlist("permission")
        if len(names) > _MAX_ASKED:
            return await self.refuse("too_many_permissions", False)
        if names and p.perms_ref:
            return await self._not_expanded()
        body: dict[str, Any] = {
            "user": {"id": p.user_id, "email": p.email, "name": p.name or ""},
            "organisation": {"id": p.tenant_id, "slug": p.tenant_slug},
            "organisation_roles": p.tenant_roles, "roles": p.roles,
            **({"permissions_ref": True} if p.perms_ref else {"permissions": p.permissions}),
            "step_up": p.mfa, "portal_url": self.kit.portal_url,
        }
        if names:
            body["allowed"] = {name: p.has(name) for name in names}
        return JSONResponse(body, headers={"Cache-Control": "no-store"})

    async def organisations(self, request: Request) -> Response:
        held, principal = await self.authenticate(request)
        return JSONResponse({"organisations": await self.list_organisations(request, held.at, principal)},
                            headers={"Cache-Control": "no-store"})

    async def list_organisations(self, request: Request, token: str, principal: Principal) -> list[dict[str, Any]]:
        if not self.kit.matura_url:
            raise RuntimeError("the list of organisations needs matura_url (MATURA_URL)")
        status, body = await self.kit.http.request("GET", f"{self.kit.matura_url}/v1/me/tenants",
                                                   headers={"Authorization": f"Bearer {token}"})
        items = (read_json(body) or {}).get("items") if status == 200 else None
        if not isinstance(items, list):
            log.warning("matura: the list of organisations was answered %s", status)
            raise Refused(await self.refuse("unavailable", rules.is_navigation(request.method, request.headers)))
        fields = ("id", "slug", "name", "selectable", "reason", "requires_mfa")
        return [{**{name: o.get(name) for name in fields}, "current": o.get("id") == principal.tenant_id} for o in items]

    async def backchannel_logout(self, request: Request) -> Response:
        token = (await _form(request)).get("logout_token", "")
        try:
            verifier = await self.realm.verifier()
            sid = await asyncio.to_thread(rules.logout_sid, verifier, token, self.sessions.now())
        except (KeysUnavailable, Unavailable) as exc:
            log.warning("matura: a back-channel logout could not be checked: %s", exc)
            return await self.refuse("unavailable", False)
        except InvalidToken as exc:
            log.warning("matura: a back-channel logout was refused: %s", exc)
            response = await self.refuse("invalid_token", False)
            response.status_code = 400
            return response
        assert self.sessions.store is not None
        await self.sessions.store.delete_by_sid(sid)
        return Response(status_code=200, headers={"Cache-Control": "no-store"})


def _tenant(held: Contents) -> str:
    return str(claims_of(held.at).get("tid") or "")
