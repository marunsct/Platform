# SPDX-License-Identifier: Apache-2.0
"""Notes: a small FastAPI app whose people sign in with Matura.

    /                     start page
    /notes                the organisation's notes, for whoever is signed in; writing one takes the permission note.write
    /api/notes            the same as JSON
    /auth/sign-in         starts a sign-in (?return_to=/notes, ?organisation=<address name>, or @choose)
    /auth/callback        ends it
    /auth/switch          POST organisation=<address name>: a token for another organisation, without a page
    /auth/sign-out        POST: ends the session, here and in Matura
    /healthz              200 while the app runs

The protocol is OpenID Connect's authorisation code with PKCE; the browser holds a random session id and never a token.
Sessions and notes live in this process's memory: a sample. Settings: README.md.
"""

import asyncio
import base64
import hashlib
import html
import os
import secrets
import time
from collections.abc import Awaitable, Callable
from contextlib import asynccontextmanager
from dataclasses import dataclass, field
from typing import Any
from urllib.parse import parse_qs, urlencode

import httpx
from fastapi import Depends, FastAPI, Request
from fastapi.responses import HTMLResponse, JSONResponse, RedirectResponse, Response
from matura import InvalidToken, KeysUnavailable, MaturaAPI, Principal, Verifier

APP_URL = os.environ.get("MATURA_APP_URL", "http://localhost:6010").rstrip("/")
ISSUER = os.environ.get("MATURA_ISSUER", "http://localhost:6002/realms/matura").rstrip("/")
CLIENT_ID = os.environ.get("MATURA_CLIENT_ID", "notes")
MATURA_URL = os.environ.get("MATURA_URL", "http://localhost:6001").rstrip("/")
PORTAL_URL = os.environ.get("MATURA_PORTAL_URL", "http://localhost:6001/portal/")

OIDC = f"{ISSUER}/protocol/openid-connect"
SESSION, PENDING = "notes_session", "notes_signin"  # cookies
SIGN_IN_SECONDS, SESSION_SECONDS = 600, 12 * 3600
REFUSALS = {
    "not_a_member": "You are not a member of this organisation.",
    "app_not_enabled": "This organisation does not use this app.",
    "tenant_suspended": "This organisation is suspended.",
    "tenant_pending_deletion": "This organisation is being deleted.",
}


@dataclass
class Session:
    who: Principal  # from the verified access token
    access_token: str = field(repr=False)
    refresh_token: str = field(repr=False)
    ends: float
    refreshing: asyncio.Lock = field(default_factory=asyncio.Lock, repr=False)


@dataclass
class Pending:
    """A sign-in on its way through Matura's pages."""

    verifier: str = field(repr=False)
    return_to: str
    started: float


class Refused(Exception):
    """Matura did not give a token; ``code`` says why (contract §2.4)."""

    def __init__(self, code: str):
        super().__init__(code)
        self.code = code


class Stop(Exception):
    """Answers the request with ``response`` instead of going on."""

    def __init__(self, response: Response):
        super().__init__("answered")
        self.response = response


sessions: dict[str, Session] = {}
pending: dict[str, Pending] = {}  # by state
notes: dict[str, list[str]] = {}  # by organisation id: one organisation never sees another's

realm = httpx.AsyncClient(timeout=10)
matura = MaturaAPI(MATURA_URL, CLIENT_ID, CLIENT_ID, "")  # my_tenants sends the person's token, not the app's secret
verifier = Verifier(ISSUER, CLIENT_ID)


@asynccontextmanager
async def lifespan(_: FastAPI):
    yield
    await realm.aclose()


app = FastAPI(title="Notes", lifespan=lifespan, docs_url=None, redoc_url=None)


@app.exception_handler(Stop)
async def stopped(_: Request, exc: Stop) -> Response:
    return exc.response


# --- signing in --------------------------------------------------------------------------------------------------------


def own_path(path: str) -> str:
    """path when it is one of this app's, else /notes: a sign-in never sends the browser to another site."""
    ok = path.startswith("/") and path[1:2] not in ("/", "\\") and path.isprintable() and len(path) <= 2000
    return path if ok else "/notes"


def cookie(response: Response, name: str, value: str, seconds: int) -> None:
    response.set_cookie(name, value, max_age=seconds, httponly=True, samesite="lax", secure=APP_URL.startswith("https:"))


@app.get("/auth/sign-in")
async def sign_in(request: Request, return_to: str = "/notes", organisation: str = "", step_up: bool = False) -> Response:
    now = time.time()
    for old in [s for s, p in pending.items() if p.started < now - SIGN_IN_SECONDS] + list(pending)[:-1000]:
        pending.pop(old, None)
    state, code_verifier = secrets.token_urlsafe(32), secrets.token_urlsafe(48)
    pending[state] = Pending(code_verifier, own_path(return_to), now)
    query = {"client_id": CLIENT_ID, "response_type": "code", "scope": "openid", "state": state,
             "redirect_uri": f"{APP_URL}/auth/callback", "code_challenge_method": "S256",
             "code_challenge": challenge(code_verifier)}
    if organisation:
        query["matura_tenant"] = organisation
    if step_up:
        query["acr_values"] = "2"
    response = RedirectResponse(f"{OIDC}/auth?{urlencode(query)}", status_code=303)
    # the browser that started a sign-in is the one that may end it; the newest three, for several tabs
    cookie(response, PENDING, ".".join([state, *request.cookies.get(PENDING, "").split(".")[:2]]), SIGN_IN_SECONDS)
    return response


def challenge(code_verifier: str) -> str:
    return base64.urlsafe_b64encode(hashlib.sha256(code_verifier.encode()).digest()).rstrip(b"=").decode()


@app.get("/auth/callback")
async def callback(request: Request, state: str = "", code: str = "", iss: str = "", error: str = "",
                   error_description: str = "") -> Response:
    started = pending.pop(state, None) if state in request.cookies.get(PENDING, "").split(".") else None
    if not state or started is None or started.started < time.time() - SIGN_IN_SECONDS or iss not in ("", ISSUER):
        return problem_page("This sign-in was started somewhere else or took too long. Start again.")
    if error:
        return refused_page(error_description or error)
    try:
        session = await tokens(grant_type="authorization_code", code=code, code_verifier=started.verifier,
                               redirect_uri=f"{APP_URL}/auth/callback")
    except Refused as e:
        return refused_page(e.code)
    sessions.pop(request.cookies.get(SESSION, ""), None)
    for sid in [s for s, held in sessions.items() if held.ends < time.time()]:
        del sessions[sid]
    sid = secrets.token_urlsafe(32)  # a new one at every sign-in
    sessions[sid] = session
    response = RedirectResponse(started.return_to, status_code=303)
    cookie(response, SESSION, sid, SESSION_SECONDS)
    return response


async def tokens(**form: str) -> Session:
    """A session from the token endpoint: the access token is verified before anything believes it."""
    try:
        answer = await realm.post(f"{OIDC}/token", data={"client_id": CLIENT_ID, **form})
        body = answer.json()
        if answer.status_code >= 500:
            raise ValueError(answer.status_code)
        if answer.status_code != 200:
            raise Refused(body.get("error_description") or body.get("error") or "access_denied")
        who = await verifier.averify(body["access_token"])
        return Session(who, body["access_token"], body["refresh_token"], time.time() + SESSION_SECONDS)
    except InvalidToken:
        raise Refused("access_denied") from None
    except (httpx.HTTPError, KeysUnavailable, ValueError, KeyError):
        raise Stop(problem_page("Matura does not answer. Try again in a moment.", 503)) from None


async def renew(session: Session, organisation: str) -> None:
    """New tokens for the session, for organisation. A refresh token works once, so one request at a time renews."""
    new = await tokens(grant_type="refresh_token", refresh_token=session.refresh_token,
                       **({"matura_tenant": organisation} if organisation else {}))
    if organisation and organisation not in (new.who.tenant_id, new.who.tenant_slug):
        raise Refused("access_denied")
    session.who, session.access_token, session.refresh_token = new.who, new.access_token, new.refresh_token


async def current(request: Request) -> Session | None:
    """The request's session, with an access token that is still good; None: signed out."""
    sid = request.cookies.get(SESSION, "")
    session = sessions.get(sid)
    if session is None or session.ends < time.time():
        return None
    async with session.refreshing:
        if session.who.claims["exp"] < time.time() + 30:
            try:
                await renew(session, session.who.tenant_id or "")
            except Refused:  # the session ended, or the person may not act for the organisation any more
                sessions.pop(sid, None)
                return None
    return session


def require(permission: str) -> Callable[..., Awaitable[Session]]:
    """Dependency: a signed-in person in an organisation who holds permission. Check permissions, not role names."""

    async def check(request: Request) -> Session:
        session = await current(request)
        page_wanted = request.method == "GET" and "text/html" in request.headers.get("accept", "")
        if session is None:
            target = request.url.path + (f"?{request.url.query}" if request.url.query else "")
            to = "/auth/sign-in?" + urlencode({"return_to": target if request.method == "GET" else "/notes"})
            raise Stop(RedirectResponse(to, status_code=303) if page_wanted else
                       JSONResponse({"error": "signed_out", "sign_in_url": "/auth/sign-in"}, 401))
        if session.who.tenant_id is None:
            raise Stop(page("No organisation yet", "<p>You are not in any organisation. Create one in Matura, or wait "
                            f'for an invitation.</p><p><a href="{html.escape(PORTAL_URL)}">Open Matura</a></p>', 403)
                       if page_wanted else JSONResponse({"error": "no_organisation"}, 403))
        if not session.who.has(permission):
            raise Stop(problem_page(f"Your role in this organisation does not include {permission}.", 403)
                       if page_wanted else JSONResponse({"error": "forbidden", "permission": permission}, 403))
        return session

    return check


async def own_form(request: Request) -> dict[str, str]:
    """Dependency: the fields of a form this app's own pages posted; a form another site posts is refused."""
    if request.headers.get("origin") != APP_URL:
        raise Stop(JSONResponse({"error": "cross_site"}, 403))
    body = b""
    async for part in request.stream():
        body += part
        if len(body) > 10_000:
            raise Stop(JSONResponse({"error": "too_large"}, 413))
    return {k: v[0] for k, v in parse_qs(body.decode(errors="replace")).items()}


@app.post("/auth/switch")
async def switch(request: Request, form: dict[str, str] = Depends(own_form)) -> Response:
    organisation = form.get("organisation", "")
    again = "/auth/sign-in?" + urlencode({"organisation": organisation or "@choose"})
    session = await current(request)
    if session is None or not organisation or organisation.startswith("@"):
        return RedirectResponse(again, status_code=303)
    try:
        async with session.refreshing:
            await renew(session, organisation)
    except Refused as e:  # the session keeps the organisation it had
        if e.code == "mfa_required":
            return RedirectResponse(again + "&step_up=1", status_code=303)
        return refused_page(e.code) if e.code in REFUSALS else RedirectResponse(again, status_code=303)
    return RedirectResponse("/notes", status_code=303)


@app.post("/auth/sign-out")
async def sign_out(request: Request, _: dict[str, str] = Depends(own_form)) -> Response:
    session = sessions.pop(request.cookies.get(SESSION, ""), None)
    to = "/"
    if session is not None:
        try:
            answer = await realm.post(f"{OIDC}/logout", data={"client_id": CLIENT_ID, "refresh_token": session.refresh_token})
            ended = answer.is_success
        except httpx.HTTPError:
            ended = False
        if not ended:  # then the browser asks Keycloak itself
            to = f"{OIDC}/logout?" + urlencode({"client_id": CLIENT_ID, "post_logout_redirect_uri": f"{APP_URL}/"})
    response = RedirectResponse(to, status_code=303)
    response.delete_cookie(SESSION)
    return response


# --- the app itself ----------------------------------------------------------------------------------------------------


@app.get("/")
async def home(request: Request) -> Response:
    if await current(request):
        return page("Notes", '<p><a href="/notes">Open your notes</a></p>')
    return page("Notes", '<p>A sample app that signs people in with Matura.</p><p><a href="/auth/sign-in">Sign in</a></p>')


@app.get("/notes")
async def read_notes(s: Session = Depends(require("note.read"))) -> Response:
    try:
        organisations: list[dict[str, Any]] = await matura.my_tenants(s.access_token)
    except httpx.HTTPError:  # the page works without the list
        organisations = []
    name = next((o["name"] for o in organisations if o["id"] == s.who.tenant_id), s.who.tenant_slug)
    others = "".join(f'<button name="organisation" value="{html.escape(o["slug"])}">Switch to {html.escape(o["name"])}'
                     "</button> " for o in organisations if o["selectable"] and o["id"] != s.who.tenant_id)
    written = "".join(f"<li>{html.escape(n)}</li>" for n in notes.get(s.who.tenant_id, [])) or "<li>No notes yet.</li>"
    form = ('<form method="post" action="/notes"><label>New note <input name="text" required maxlength="500"></label> '
            "<button>Add</button></form>" if s.who.has("note.write") else
            "<p>Your role lets you read notes. Writing them takes the permission <code>note.write</code>.</p>")
    return page(f"Notes of {name}", f"<p>Signed in as {html.escape(s.who.email or s.who.user_id)}</p>"
                f'<ul aria-label="Notes">{written}</ul>{form}'
                + (f'<form method="post" action="/auth/switch">{others}</form>' if others else "")
                + '<form method="post" action="/auth/sign-out"><button>Sign out</button></form>')


@app.post("/notes")
async def add_note(s: Session = Depends(require("note.write")), form: dict[str, str] = Depends(own_form)) -> Response:
    if text := form.get("text", "").strip()[:500]:
        notes[s.who.tenant_id] = [*notes.get(s.who.tenant_id, []), text][-100:]
    return RedirectResponse("/notes", status_code=303)


@app.get("/api/notes")
async def api_notes(s: Session = Depends(require("note.read"))) -> dict[str, Any]:
    return {"organisation": s.who.tenant_id, "items": notes.get(s.who.tenant_id, [])}


@app.get("/healthz")
async def healthz() -> dict[str, str]:
    return {"status": "ok"}


# --- pages -------------------------------------------------------------------------------------------------------------


def page(title: str, body: str, status: int = 200) -> HTMLResponse:
    """title is text, body is HTML."""
    title = html.escape(title)
    return HTMLResponse(f"""<!doctype html><html lang="en"><head><meta charset="utf-8"><title>{title}</title>
<meta name="viewport" content="width=device-width"><link rel="icon" href="data:,">
<style>body {{ font: 16px/1.5 system-ui; max-width: 40rem; margin: 3rem auto; padding: 0 1rem }}</style></head>
<body><main><h1>{title}</h1>{body}</main></body></html>""", status, headers={"Cache-Control": "no-store"})


def problem_page(text: str, status: int = 400) -> HTMLResponse:
    return page("No access", f'<p role="alert">{html.escape(text)}</p><p><a href="/auth/sign-in?organisation=@choose">'
                'Choose another organisation</a> · <a href="/auth/sign-in">Sign in again</a></p>', status)


def refused_page(code: str) -> HTMLResponse:
    return problem_page(REFUSALS.get(code, "Sign-in was refused."), 403)
