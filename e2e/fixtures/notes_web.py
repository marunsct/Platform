# SPDX-License-Identifier: Apache-2.0
"""The sample app's pages: signing in, a "Switch organisation" button, links by address name and a switcher of its own
(app guide §5 and §9; browser test e2e/tests/notes-app.spec.ts). Plain authorisation code with PKCE over HTTP, so that
every parameter Matura reads is visible; use your framework's OpenID Connect library for the protocol itself.

Settings: NOTES_URL (this app's address), MATURA_URL (maturad), MATURA_ISSUER and MATURA_AUDIENCE (the client id).
Sessions live in memory: a sample, not for real use.
"""

import base64
import hashlib
import html
import os
import re
import secrets
from urllib.parse import parse_qs, urlencode

import httpx
from fastapi import APIRouter, HTTPException, Request
from fastapi.responses import HTMLResponse, RedirectResponse, Response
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


def sign_in(tenant: str | None = None, **extra: str) -> RedirectResponse:
    """The authorisation request. tenant is an address name, "@choose" (show Matura's chooser) or none."""
    state, code_verifier = secrets.token_urlsafe(24), secrets.token_urlsafe(48)
    flows[state] = code_verifier
    challenge = base64.urlsafe_b64encode(hashlib.sha256(code_verifier.encode()).digest()).rstrip(b"=").decode()
    query = {"client_id": CLIENT_ID, "response_type": "code", "redirect_uri": f"{URL}/callback", "scope": "openid",
             "state": state, "code_challenge": challenge, "code_challenge_method": "S256", **extra}
    if tenant:
        query["matura_tenant"] = tenant
    r = RedirectResponse(f"{OIDC}/auth?{urlencode(query)}", status_code=303)
    r.set_cookie("notes_state", state, httponly=True, samesite="lax")
    return r


async def token_request(form: dict[str, str]) -> dict:
    async with httpx.AsyncClient(timeout=10) as client:
        return (await client.post(f"{OIDC}/token", data={"client_id": CLIENT_ID, **form})).json()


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
    tokens = await token_request({"grant_type": "authorization_code", "code": code,
                                  "redirect_uri": f"{URL}/callback", "code_verifier": code_verifier})
    if "access_token" not in tokens:
        return refused(tokens.get("error_description") or tokens.get("error", "no token"))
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
    tokens = await token_request({"grant_type": "refresh_token", "refresh_token": held[0]["refresh_token"],
                                  "matura_tenant": slug})
    if "access_token" not in tokens:
        reason = tokens.get("error_description", "")
        if reason == "mfa_required":
            return sign_in(slug, acr_values="2")
        if reason == "session_expired" or tokens.get("error") != "access_denied":
            return sign_in(slug)
        return refused(reason)  # not_a_member, tenant_suspended, …: the old token stays as it was
    return await signed_in(tokens, session)  # signed_in shows the organisation the new token is for (tid)
