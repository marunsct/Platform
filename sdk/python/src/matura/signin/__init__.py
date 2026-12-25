# SPDX-License-Identifier: Apache-2.0
"""Signing people in, for FastAPI: the routes, the session and the protection of the app's own routes (contract §13).

::

    from fastapi import Depends, FastAPI
    from matura.signin import Session, SignIn

    app = FastAPI()
    signin = SignIn.from_env()
    signin.install(app)

    @app.get("/notes")
    async def notes(s: Session = Depends(signin.require())):
        return {"organisation": s.principal.tenant_slug}

The access and refresh tokens stay in this backend: the browser holds a sealed cookie it cannot read, or, with a
``store``, only a reference. Without a store run one process, or give each person the same one (sticky sessions).
"""

from __future__ import annotations

import os
from collections.abc import Awaitable, Callable
from dataclasses import dataclass, field
from datetime import datetime
from functools import cached_property
from typing import TYPE_CHECKING, Any, Literal

from ..apikeys import ApiKeys
from ..feed import MaturaAPI
from ..principal import Principal
from ..revocations import Revocations
from ..tokens import RolePermissionsSource
from . import rules, session
from .realm import Http, Realm, Sessions
from .session import MemoryStore, SessionStore

if TYPE_CHECKING:
    from fastapi import APIRouter, FastAPI, Response

__all__ = ["MemoryStore", "Refused", "Session", "SessionStore", "SignIn"]


class Refused(Exception):
    """Ends a request with the kit's own answer, ``response``. As text it is the error code, such as ``unavailable``. Catch
    it where the app has something of its own to show."""

    def __init__(self, response: Response):
        super().__init__(response.headers.get("matura-error", ""))
        self.response = response


@dataclass(frozen=True)
class Session:
    """Who sent the request. As text it names the person and the organisation, never a token."""

    principal: Principal
    #: For calls to other services that accept this app's tokens. Empty when the request came with an API key.
    access_token: str = field(repr=False)
    #: When the access token (or API key) expires. The session goes on: the kit refreshes it.
    expires_at: datetime
    _organisations: Callable[[], Awaitable[list[dict[str, Any]]]] = field(repr=False, compare=False)

    async def organisations(self) -> list[dict[str, Any]]:
        """The person's organisations, as ``/auth/organisations`` lists them (needs ``matura_url``). :class:`Refused`
        when Matura does not answer."""
        return await self._organisations()

    def __repr__(self) -> str:
        return f"Session(user_id={self.principal.user_id!r}, tenant_id={self.principal.tenant_id!r})"


class _CallIt:
    """The type of a parameter that no request can fill: see :meth:`SignIn.require`."""


class SignIn:
    """The sign-in kit. The options are those of contract §13.1; :meth:`from_env` reads them from the environment.
    :class:`ValueError` when one is missing or unsafe, such as plain http outside localhost or a short secret.

    ``error_page`` is a function from an error code (``not_a_member``, ``state``, …) to a FastAPI response or HTML text,
    which may be asynchronous. ``revocations`` and ``role_permissions`` are handed to the :class:`matura.Verifier`.
    ``api_keys`` (a :class:`matura.ApiKeys`) makes routes with ``bearer`` take API keys too.
    """

    def __init__(
        self,
        *,
        issuer: str,
        client_id: str,
        app_url: str,
        session_secret: str,
        client_secret: str = "",
        internal_issuer: str = "",
        matura_url: str = "",
        portal_url: str = "",
        prefix: str = "/auth",
        after_sign_in: str = "/",
        after_sign_out: str = "/",
        sign_out: Literal["everywhere", "app"] = "everywhere",
        store: SessionStore | None = None,
        error_page: Callable[[str], Any] | None = None,
        revocations: Revocations | None = None,
        role_permissions: RolePermissionsSource | None = None,
        api_keys: ApiKeys | None = None,
    ):
        for name, value in (("issuer", issuer), ("client_id", client_id), ("app_url", app_url),
                            ("session_secret", session_secret)):
            if not value:
                raise ValueError(f"the sign-in kit needs {name}")
        self.app_url = rules.app_origin(app_url)
        self.prefix = prefix.rstrip("/")
        for name, path in (("prefix", self.prefix), ("after_sign_in", after_sign_in), ("after_sign_out", after_sign_out)):
            if not rules.is_local_path(path):
                raise ValueError(f"{name} must be a path of the app, such as /auth")
        if sign_out not in ("everywhere", "app"):
            raise ValueError('sign_out must be "everywhere" or "app"')
        self.after_sign_in = after_sign_in
        self.after_sign_out = after_sign_out
        self.sign_out = sign_out
        self.matura_url = matura_url.rstrip("/")
        self.portal_url = portal_url or (f"{self.matura_url}/portal/" if self.matura_url else None)
        self.error_page = error_page
        self.api_keys = api_keys
        self.names = rules.CookieNames.of(self.app_url)
        sessions, self.signin_keys = session.read_secrets(session_secret)
        self.http = Http()
        address = rules.RealmAddress(rules.check_issuer(issuer), internal_issuer.rstrip("/"))
        self.realm = Realm(address, client_id, client_secret, self.http, revocations=revocations,
                           role_permissions=role_permissions)
        self.sessions = Sessions(self.realm, sessions, self.names.session, store)

    @classmethod
    def from_env(cls, **options: Any) -> SignIn:
        """The kit with the settings of the environment: ``MATURA_ISSUER``, ``MATURA_ISSUER_INTERNAL``,
        ``MATURA_CLIENT_ID`` (else ``MATURA_AUDIENCE``), ``MATURA_CLIENT_SECRET``, ``MATURA_APP_URL``,
        ``MATURA_SESSION_SECRET``, ``MATURA_URL`` and ``MATURA_PORTAL_URL``. ``options`` win over them.

        With ``MATURA_URL`` and ``MATURA_APP_SECRET``, the app's own secret, API keys are verified too; ``MATURA_APP`` is
        the app's slug when that is not its client id."""
        env = os.environ.get
        found = {
            "issuer": env("MATURA_ISSUER", ""), "internal_issuer": env("MATURA_ISSUER_INTERNAL", ""),
            "client_id": env("MATURA_CLIENT_ID") or env("MATURA_AUDIENCE", ""),
            "client_secret": env("MATURA_CLIENT_SECRET", ""), "app_url": env("MATURA_APP_URL", ""),
            "session_secret": env("MATURA_SESSION_SECRET", ""), "matura_url": env("MATURA_URL", ""),
            "portal_url": env("MATURA_PORTAL_URL", ""),
        }
        given = {**found, **options}
        if "api_keys" not in given and given["matura_url"] and given["client_id"] and env("MATURA_APP_SECRET"):
            given["api_keys"] = ApiKeys(MaturaAPI(given["matura_url"], env("MATURA_APP") or given["client_id"],
                                                  given["client_id"], env("MATURA_APP_SECRET", "")))
        return cls(**given)

    # FastAPI is imported below only, so that the SDK works without it

    @cached_property
    def _web(self) -> Any:
        from .routes import Web

        return Web(self)

    @cached_property
    def router(self) -> APIRouter:
        """The kit's own routes, under ``prefix``."""
        return self._web.router()

    def install(self, app: FastAPI) -> None:
        """Add the kit to an app: its routes, the middleware that puts its cookies on every answer, and the answers for
        people who are not signed in. Call it once, before the app starts. An app mounted into this one needs its own
        call when its routes use :meth:`require`."""
        from .routes import CookieMiddleware, refused

        app.include_router(self.router)
        app.add_exception_handler(Refused, refused)
        app.add_middleware(CookieMiddleware, secure=self.names.secure)

    def require(self, permission: str | None = None, *, step_up: bool = False, bearer: bool = False,
                _call: _CallIt | None = None) -> Callable[..., Awaitable[Session]]:
        """A dependency that gives the route its :class:`Session`: ``s: Session = Depends(signin.require())``.

        Without a session a page goes to sign-in and comes back; any other request is answered 401. ``permission`` is
        needed on top (403), and with ``step_up`` a second factor, which the person is asked for. A request that changes
        something must come from the app's own pages (403). With ``bearer`` the route also takes an access token in
        ``Authorization: Bearer``, from an agent or a script, or an API key where the kit has ``api_keys``; the cookie is then not looked at. An API
        key has no second factor, so ``step_up`` refuses it (403).

        ``Depends(signin.require)``, without the call, would protect nothing: FastAPI refuses it at start."""
        return self._web.require(permission, step_up, bearer)
