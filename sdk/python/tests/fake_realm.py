# SPDX-License-Identifier: Apache-2.0
"""A realm and maturad for the sign-in kit's tests, over HTTP on this computer. ``Browser`` plays the person."""

from __future__ import annotations

import contextlib
import json
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlencode, urlsplit

import httpx

from matura.testing import FakeIssuer

ACME = {"tid": str(uuid.uuid4()), "tenant": "acme"}
BETA = {"tid": str(uuid.uuid4()), "tenant": "beta"}
ANA = {"sub": str(uuid.uuid4()), "email": "ana@example.test", "name": "Ana"}
SECRET = "rHcfLTUXMznoXI0Rh3z8mbHJA8pLLFsU59z5Cf0wCrA="
APP = "http://localhost:8000"
PAGE = {"Accept": "text/html", "Sec-Fetch-Mode": "navigate"}
OWN = {"Origin": APP}


class FakeRealm:
    """``token_answers`` are answers (status, body) given instead of tokens, first come first; ``claims`` go into every
    access token; ``life`` is that of the token of a sign-in, refreshed ones live 5 minutes."""

    def __init__(self, internal: str = ""):
        realm = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                realm._answer(self, {})

            def do_POST(self):
                body = self.rfile.read(int(self.headers.get("Content-Length", 0))).decode()
                realm._answer(self, {k: v[0] for k, v in parse_qs(body, keep_blank_values=True).items()})

            def log_message(self, *a):
                pass

        self._server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.base = f"http://127.0.0.1:{self._server.server_port}"
        self.reached = self.base + "/realms/matura"  # where a backend finds it
        self.issuer = internal or self.reached
        self.keys = FakeIssuer(self.issuer, "notes")
        self.life, self.claims, self.token_answers, self.delay = 300, {}, [], 0.0
        self.refresh_life: int | None = 1800
        self.logout_status, self.down = 204, set()
        self.discovery_changes: dict = {}
        self.calls: list[tuple[str, dict]] = []  # (last part of the path, form)
        self.authorizations: list[dict] = []
        self.sessions: dict[str, dict] = {}  # by refresh token
        threading.Thread(target=self._server.serve_forever, args=(0.02,), daemon=True).start()

    def close(self):
        self._server.shutdown()
        self._server.server_close()

    def named(self, name):
        return [form for called, form in self.calls if called == name]

    def refreshes(self):
        return [f for f in self.named("token") if f["grant_type"] == "refresh_token"]

    def tokens(self, org, **more):
        """A token answer, for the session of ``more``."""
        claims = {"sid": "kc-1", "acr": "1", "perms": ["note.read"], **ANA, **org, **self.claims, **more}
        ttl = claims.pop("ttl", 300)
        refresh = "refresh-" + uuid.uuid4().hex
        self.sessions[refresh] = {"org": org, "more": {k: v for k, v in more.items() if k != "ttl"}}
        sub, tenant_id = claims.pop("sub"), claims.pop("tid")
        out = {"access_token": self.keys.token(sub, ttl=ttl, tenant_id=tenant_id, **claims), "refresh_token": refresh, "id_token": "not.used.x"}
        return out | ({"refresh_expires_in": self.refresh_life} if self.refresh_life is not None else {})

    def _answer(self, request, form):
        name = urlsplit(request.path).path.rsplit("/", 1)[-1]
        self.calls.append((name, form | {"authorization": request.headers.get("Authorization", "")}))
        if name in self.down:
            status, body = 503, "<html>"
        elif name == "openid-configuration":
            oidc = self.issuer + "/protocol/openid-connect/"
            status, body = 200, {"issuer": self.issuer, "authorization_endpoint": oidc + "auth",
                                 "token_endpoint": oidc + "token", "jwks_uri": oidc + "certs",
                                 "end_session_endpoint": oidc + "logout", "revocation_endpoint": oidc + "revoke",
                                 "authorization_response_iss_parameter_supported": True, **self.discovery_changes}
        elif name == "certs":
            status, body = 200, self.keys.jwks
        elif name == "token":
            status, body = self._token(form)
        elif name == "logout":
            status, body = self.logout_status, ""
            self.sessions.clear()
        elif name == "tenants":
            status, body = 200, {"items": [
                {"id": o["tid"], "slug": o["tenant"], "name": o["tenant"].title(), "selectable": True, "reason": None,
                 "requires_mfa": False, "last_used": True, "tenant_role": "owner"} for o in (ACME, BETA)]}
        else:
            status, body = 200, ""
        raw = (body if isinstance(body, str) else json.dumps(body)).encode()
        with contextlib.suppress(ConnectionError):
            request.send_response(status)
            request.send_header("Content-Length", str(len(raw)))
            request.end_headers()
            request.wfile.write(raw)

    def _token(self, form):
        time.sleep(self.delay)
        if self.token_answers:
            return self.token_answers.pop(0)
        if form["grant_type"] == "authorization_code":
            asked = self.authorizations[-1]
            more = {"acr": "2"} if asked.get("acr_values") == "2" else {}
            named = asked.get("matura_tenant")
            return 200, self.tokens(BETA if named in BETA.values() else ACME, ttl=self.life, **more)
        held = self.sessions.pop(form["refresh_token"], None)
        if held is None:
            return 400, {"error": "invalid_grant", "error_description": "Token is not active"}
        named = form.get("matura_tenant") or held["org"]["tid"]
        for org in (ACME, BETA):
            if named in org.values():
                return 200, self.tokens(org, **held["more"])
        self.sessions[form["refresh_token"]] = held
        return refusal("not_a_member")


def refusal(code):
    return 403, {"error": "access_denied", "error_description": code}


class Browser:
    """A browser with cookies in front of an ASGI app. It follows nothing by itself."""

    def __init__(self, app, realm, base=APP):
        self.realm, self.base = realm, base
        self.http = httpx.AsyncClient(transport=httpx.ASGITransport(app=app, raise_app_exceptions=False), base_url=base)
        self.cookies: dict[str, str] = {}

    def clone(self):
        other = Browser(self.http._transport.app, self.realm, self.base)
        other.cookies = dict(self.cookies)
        return other

    async def send(self, method, path, headers=None, **kw):
        jar = "; ".join(f"{k}={v}" for k, v in self.cookies.items())
        self.http.cookies.clear()
        answer = await self.http.request(method, path, headers={**(headers or {}), **({"Cookie": jar} if jar else {})}, **kw)
        for line in answer.headers.get_list("set-cookie"):
            name, _, rest = line.partition("=")
            value, _, attributes = rest.partition(";")
            if "Max-Age=0;" in attributes + ";":
                self.cookies.pop(name, None)
            else:
                self.cookies[name] = value
        return answer

    async def page(self, path):
        return await self.send("GET", path, PAGE)

    async def data(self, path):
        return await self.send("GET", path, {"Accept": "application/json"})

    async def post(self, path, headers=None, **form):
        return await self.send("POST", path, {**OWN, **PAGE, **(headers or {})}, data=form)

    def at_realm(self, answer, **changes):
        """The realm's answer to an authorisation request: the callback's address. A value of None is left out."""
        assert answer.status_code == 303, answer.text
        asked = {k: v[0] for k, v in parse_qs(urlsplit(answer.headers["location"]).query).items()}
        self.realm.authorizations.append(asked)
        q = {"state": asked["state"], "iss": self.realm.issuer, "code": "c0de"} | changes
        return urlsplit(asked["redirect_uri"]).path + "?" + urlencode({k: v for k, v in q.items() if v is not None})

    async def sign_in(self, query=""):
        return await self.page(self.at_realm(await self.page("/auth/sign-in" + query)))
