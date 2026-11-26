# SPDX-License-Identifier: Apache-2.0
"""The sample app's pages: signing in, a "Switch organisation" button, links by address name and a switcher of its own
(app guide §5 and §9; browser test e2e/tests/notes-app.spec.ts). The protocol is Authlib's (authorisation code with
PKCE); the parameters Matura reads are the extra keyword arguments. /spa is the same in a browser, with oidc-client-ts
(notes_spa.js).

Settings: NOTES_URL (this app's address), MATURA_URL (maturad), MATURA_ISSUER and MATURA_AUDIENCE (the client id).
Sessions live in memory: a sample, not for real use.
"""

import html
import os
import re
import secrets
from pathlib import Path
from urllib.parse import parse_qs

import httpx
from authlib.integrations.httpx_client import AsyncOAuth2Client, OAuthError
from fastapi import APIRouter, HTTPException, Request
from fastapi.responses import FileResponse, HTMLResponse, JSONResponse, RedirectResponse, Response
from matura import MaturaAPI, Principal, Verifier

URL = os.environ["NOTES_URL"].rstrip("/")
ISSUER = os.environ["MATURA_ISSUER"].rstrip("/")
CLIENT_ID = os.environ["MATURA_AUDIENCE"]
OIDC = f"{ISSUER}/protocol/openid-connect"
SLUG = re.compile(r"^[a-z0-9][a-z0-9-]{0,62}$")

router = APIRouter()
verifier = Verifier(ISSUER, CLIENT_ID)
api = MaturaAPI(os.environ["MATURA_URL"], CLIENT_ID, CLIENT_ID, "")  # my_tenants sends the user's token only
flows: dict[str, str] = {}  # state -> PKCE verifier
sessions: dict[str, tuple[dict, Principal]] = {}  # session cookie -> (token response, who)


def oidc() -> AsyncOAuth2Client:
    """Authlib's client for this app: public, so no secret, with PKCE."""
    return AsyncOAuth2Client(client_id=CLIENT_ID, token_endpoint_auth_method="none", scope="openid",
                             redirect_uri=f"{URL}/callback", code_challenge_method="S256", timeout=10)


def sign_in(tenant: str | None = None, **extra: str) -> RedirectResponse:
    """The authorisation request. tenant is an address name, "@choose" (show Matura's chooser) or none."""
    code_verifier = secrets.token_urlsafe(48)
    if tenant:
        extra["matura_tenant"] = tenant
    url, state = oidc().create_authorization_url(f"{OIDC}/auth", code_verifier=code_verifier, **extra)
    flows[state] = code_verifier
    r = RedirectResponse(url, status_code=303)
    r.set_cookie("notes_state", state, httponly=True, samesite="lax")
    return r


async def signed_in(tokens: dict, session: str) -> RedirectResponse:
    who = await verifier.averify(tokens["access_token"])
    sessions[session] = (tokens, who)
    r = RedirectResponse(f"/t/{who.tenant_slug}" if who.tenant_slug else "/none", status_code=303)
    r.set_cookie("notes_session", session, httponly=True, samesite="lax")
    return r


def page(title: str, body: str) -> HTMLResponse:
    return HTMLResponse(f"""<!doctype html><html lang="en"><head><meta charset="utf-8"><title>{html.escape(title)}</title>
<link rel="icon" href="data:,"></head><body><main><h1>{html.escape(title)}</h1>{body}
<p><a href="/login?tenant=@choose">Switch organisation</a></p></main></body></html>""")


def refused(reason: str) -> HTMLResponse:
    return page("No access", f"<p role=alert>Matura refused: {html.escape(reason)}</p>")


@router.get("/")
async def home(request: Request) -> Response:
    held = sessions.get(request.cookies.get("notes_session", ""))
    if held and held[1].tenant_slug:
        return RedirectResponse(f"/t/{held[1].tenant_slug}", status_code=303)
    return sign_in()


@router.get("/login")
async def login(tenant: str | None = None) -> Response:
    if tenant and tenant != "@choose" and not SLUG.match(tenant):
        raise HTTPException(400, "not an address name")
    return sign_in(tenant)


@router.get("/callback")
async def callback(request: Request, state: str = "", code: str = "", error: str = "",
                   error_description: str = "") -> Response:
    code_verifier = flows.pop(state, None)
    if code_verifier is None or state != request.cookies.get("notes_state"):
        raise HTTPException(400, "start signing in again")
    if error:
        return refused(error_description or error)
    try:
        async with oidc() as client:
            tokens = await client.fetch_token(f"{OIDC}/token", code=code, code_verifier=code_verifier)
    except OAuthError as e:
        return refused(e.description or e.error)
    return await signed_in(tokens, secrets.token_urlsafe(24))


@router.get("/t/{slug}")
async def organisation(slug: str, request: Request) -> Response:
    if not SLUG.match(slug):
        raise HTTPException(404, "no such organisation")
    held = sessions.get(request.cookies.get("notes_session", ""))
    # an address naming another organisation than the token means "switch", never "trust the address"
    if not held or held[1].tenant_slug != slug:
        return sign_in(slug)
    tokens, who = held
    try:
        orgs = await api.my_tenants(tokens["access_token"])
    except httpx.HTTPStatusError:  # the access token expired: sign in again, silently while the session lasts
        return sign_in(slug)
    items = "".join(
        f"<li>{html.escape(o['name'])} "
        + (f'<form method="post" action="/switch" style="display:inline"><button name="tenant" value="{o["slug"]}">'
           f"Switch to {html.escape(o['name'])}</button></form> <a href=\"/t/{o['slug']}\">"
           f"Link to {html.escape(o['name'])}</a>" if o["selectable"] else f"({html.escape(o['reason'])})")
        + "</li>" for o in orgs)
    name = next((o["name"] for o in orgs if o["slug"] == slug), slug)
    return page(f"Notes of {name}", f"<p>Signed in as {html.escape(who.email or who.user_id)}</p>"
                                    f'<ul aria-label="Organisations">{items}</ul>')


@router.post("/switch")
async def switch(request: Request) -> Response:
    """The app's own switcher: a token for another organisation by refreshing, without a redirect."""
    session = request.cookies.get("notes_session", "")
    held = sessions.get(session)
    slug = parse_qs((await request.body()).decode()).get("tenant", [""])[0]
    # a form another site posts carries no Origin of ours
    if request.headers.get("origin") != URL or not SLUG.match(slug):
        raise HTTPException(400, "bad request")
    if not held:
        return sign_in(slug)
    try:
        async with oidc() as client:
            tokens = await client.refresh_token(f"{OIDC}/token", refresh_token=held[0]["refresh_token"],
                                                matura_tenant=slug)
    except OAuthError as e:
        if e.description == "mfa_required":
            return sign_in(slug, acr_values="2")
        if e.description == "session_expired" or e.error != "access_denied":
            return sign_in(slug)
        return refused(e.description)  # not_a_member, tenant_suspended, …: the old token stays as it was
    return await signed_in(tokens, session)  # signed_in shows the organisation the new token is for (tid)


# The browser variant: the page, its script and the library, served from the test project's node_modules.
LIBRARY = Path(__file__).resolve().parents[1] / "node_modules/oidc-client-ts/dist/browser/oidc-client-ts.min.js"
SCRIPT = Path(__file__).with_name("notes_spa.js")


@router.get("/spa")
@router.get("/spa/callback")
async def spa() -> Response:
    settings = html.escape(f"{ISSUER}|{CLIENT_ID}")
    return HTMLResponse(f"""<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Notes in the browser</title>
<link rel="icon" href="data:,"></head><body data-oidc="{settings}"><main><h1 id="title">Signing in…</h1>
<p id="problem" role="alert"></p><ul aria-label="Organisations" id="organisations"></ul>
<p><button type="button" id="switch">Switch organisation</button></p></main>
<script src="/spa/oidc-client-ts.js"></script><script src="/spa/app.js"></script></body></html>""")


@router.get("/spa/oidc-client-ts.js")
async def library() -> Response:
    return FileResponse(LIBRARY, media_type="text/javascript")


@router.get("/spa/app.js")
async def script() -> Response:
    return FileResponse(SCRIPT, media_type="text/javascript")


@router.get("/spa/organisations")
async def organisations(request: Request) -> Response:
    """The browser asks its own backend: Matura's list is not readable from a page (no CORS)."""
    token = request.headers.get("authorization", "").removeprefix("Bearer ")
    try:
        await verifier.averify(token)
        return JSONResponse(await api.my_tenants(token))
    except Exception as e:  # a sample: any refusal is "sign in again"
        raise HTTPException(401, "sign in again") from e
