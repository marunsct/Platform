# SPDX-License-Identifier: Apache-2.0
"""Signs in to the sample app against a fake realm, without Keycloak or maturad. From the repository's root:

    uv run --project sdk/python --locked pytest examples/fastapi
"""

import asyncio
import base64
import hashlib
import sys
import time
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

import httpx
import pytest
from matura import Verifier
from matura.testing import FakeIssuer

sys.path.insert(0, str(Path(__file__).parent))
import app as notes

ACME, GLOBEX = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d04", "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d05"
ORGANISATIONS = {ACME: ("acme", "Acme"), GLOBEX: ("globex", "Globex <Ltd>")}
HTML = {"accept": "text/html"}
OURS = {"origin": notes.APP_URL}


class Realm:
    """Keycloak's token and logout endpoints, and maturad's list of organisations."""

    def __init__(self):
        self.issuer = FakeIssuer(notes.ISSUER, notes.CLIENT_ID)
        self.signer = self.issuer
        self.audience = notes.CLIENT_ID
        self.permissions = ["note.read"]
        self.organisation: str | None = ACME
        self.ttl = 300
        self.codes: dict[str, str] = {}  # code -> code challenge
        self.refresh_tokens: list[str] = []  # good for one use
        self.refreshes: list[dict[str, str]] = []
        self.refusal = ""
        self.logouts: list[dict[str, str]] = []
        self.logout_status = 204
        self.down = False

    def authorise(self, location: str) -> tuple[dict[str, str], str]:
        """The person signs in on Keycloak's page: what the app asked for, and the address the browser goes back to."""
        assert location.startswith(f"{notes.OIDC}/auth?")
        asked = {k: v[0] for k, v in parse_qs(urlsplit(location).query).items()}
        assert asked["redirect_uri"] == f"{notes.APP_URL}/auth/callback" and asked["code_challenge_method"] == "S256"
        code = f"code-{len(self.codes)}"
        self.codes[code] = asked["code_challenge"]
        return asked, f"/auth/callback?state={asked['state']}&code={code}&iss={notes.ISSUER}"

    def answer(self) -> httpx.Response:
        org = self.organisation
        token = self.signer.token("0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d02", tenant_id=org, perms=self.permissions,
                                  tenant=ORGANISATIONS[org][0] if org else None, email="ben@quickstart.test",
                                  ttl=self.ttl, audience=self.audience)
        self.refresh_tokens.append(f"refresh-{len(self.refresh_tokens)}-{time.time_ns()}")
        return httpx.Response(200, json={"access_token": token, "refresh_token": self.refresh_tokens[-1]})

    async def __call__(self, request: httpx.Request) -> httpx.Response:
        if self.down:
            raise httpx.ConnectError("no Keycloak")
        form = {k: v[0] for k, v in parse_qs(request.content.decode()).items()}
        assert form["client_id"] == notes.CLIENT_ID
        if request.url.path.endswith("/logout"):
            self.logouts.append(form)
            return httpx.Response(self.logout_status)
        if form["grant_type"] == "authorization_code":
            hashed = base64.urlsafe_b64encode(hashlib.sha256(form["code_verifier"].encode()).digest()).rstrip(b"=")
            if self.codes.pop(form["code"], None) != hashed.decode():
                return httpx.Response(400, json={"error": "invalid_grant", "error_description": "Code not valid"})
            return self.answer()
        self.refreshes.append(form)
        await asyncio.sleep(0.02)
        if self.refusal:
            return httpx.Response(400, json={"error": "access_denied", "error_description": self.refusal})
        if form["refresh_token"] != self.refresh_tokens[-1] or form["refresh_token"] == getattr(self, "used", None):
            return httpx.Response(400, json={"error": "invalid_grant", "error_description": "Token is not active"})
        self.used = form["refresh_token"]
        for tid, (slug, _) in ORGANISATIONS.items():
            if form.get("matura_tenant") in (tid, slug):
                self.organisation = tid
        return self.answer()

    async def my_tenants(self, token: str):
        assert token
        return [{"id": tid, "slug": slug, "name": name, "selectable": True} for tid, (slug, name) in ORGANISATIONS.items()]


@pytest.fixture
def realm(monkeypatch):
    fake = Realm()
    monkeypatch.setattr(notes, "realm", httpx.AsyncClient(transport=httpx.MockTransport(fake)))
    monkeypatch.setattr(notes, "verifier", Verifier(notes.ISSUER, notes.CLIENT_ID, jwks=fake.issuer.jwks))
    monkeypatch.setattr(notes.matura, "my_tenants", fake.my_tenants)
    for held in (notes.sessions, notes.pending, notes.notes):
        held.clear()
    return fake


def browser() -> httpx.AsyncClient:
    return httpx.AsyncClient(transport=httpx.ASGITransport(notes.app), base_url=notes.APP_URL)


async def sign_in(b: httpx.AsyncClient, realm: Realm, path: str = "/notes") -> httpx.Response:
    """Opens path signed out, signs in, and returns the page the person ends on."""
    r = await b.get(path, headers=HTML)
    assert r.status_code == 303 and r.headers["location"].startswith("/auth/sign-in?")
    r = await b.get(r.headers["location"])
    r = await b.get(realm.authorise(r.headers["location"])[1])
    assert r.status_code == 303, r.text
    return await b.get(r.headers["location"], headers=HTML)


def test_a_member_signs_in_and_reads(realm):
    async def main():
        async with browser() as b:
            assert "Sign in" in (await b.get("/")).text
            r = await sign_in(b, realm, "/notes?from=portal")
            assert r.status_code == 200 and str(r.url).endswith("/notes?from=portal")
            assert "<h1>Notes of Acme</h1>" in r.text and "Signed in as ben@quickstart.test" in r.text
            assert "Switch to Globex &lt;Ltd&gt;" in r.text and "Switch to Acme" not in r.text
            session = next(c for c in b.cookies.jar if c.name == notes.SESSION)
            assert session.has_nonstandard_attr("HttpOnly") and "." not in session.value
            assert (await b.get("/api/notes")).json() == {"organisation": ACME, "items": []}
            # a reader does not write
            r = await b.post("/notes", data={"text": "x"}, headers=OURS)
            assert r.status_code == 403 and r.json() == {"error": "forbidden", "permission": "note.write"}

    asyncio.run(main())


def test_notes_stay_in_their_organisation(realm):
    async def main():
        realm.permissions = ["note.read", "note.write"]
        async with browser() as b:
            await sign_in(b, realm)
            assert (await b.post("/notes", data={"text": "<b>plan</b>"}, headers=OURS)).status_code == 303
            assert "&lt;b&gt;plan&lt;/b&gt;" in (await b.get("/notes", headers=HTML)).text
            r = await b.post("/auth/switch", data={"organisation": "globex"}, headers=OURS)
            assert r.headers["location"] == "/notes" and realm.refreshes[-1]["matura_tenant"] == "globex"
            r = await b.get("/notes", headers=HTML)
            assert "Notes of Globex" in r.text and "plan" not in r.text

    asyncio.run(main())


def test_signed_out(realm):
    async def main():
        async with browser() as b:
            r = await b.get("/api/notes")
            assert r.status_code == 401 and r.json() == {"error": "signed_out", "sign_in_url": "/auth/sign-in"}
            b.cookies.set(notes.SESSION, "made-up")
            assert (await b.get("/api/notes")).status_code == 401

    asyncio.run(main())


def test_a_callback_is_for_the_browser_that_started_it(realm):
    async def main():
        async with browser() as attacker, browser() as victim:
            started = (await attacker.get("/auth/sign-in")).headers["location"]
            _, back = realm.authorise(started)
            await victim.get("/auth/sign-in")  # has a sign-in of its own under way
            for b, address in [(victim, back), (attacker, "/auth/callback?code=x"), (attacker, "/auth/callback?state=&code=x"),
                               (attacker, "/auth/callback?state=made-up&code=x")]:
                r = await b.get(address)
                assert r.status_code == 400 and notes.SESSION not in b.cookies
            started = (await attacker.get("/auth/sign-in")).headers["location"]
            _, back = realm.authorise(started)
            assert (await attacker.get(back.replace("realms/matura", "realms/other"))).status_code == 400  # another issuer
            started = (await attacker.get("/auth/sign-in")).headers["location"]
            _, back = realm.authorise(started)
            assert (await attacker.get(back)).status_code == 303
            assert (await attacker.get(back)).status_code == 400  # once
        assert len(notes.sessions) == 1

    asyncio.run(main())


@pytest.mark.parametrize("path", ["//other.example", "/\\other.example", "https://other.example", "other", "", "/a\nb",
                                  "/" + "a" * 2000])
def test_never_leads_to_another_site(realm, path):
    async def main():
        async with browser() as b:
            r = await b.get("/auth/sign-in", params={"return_to": path})
            r = await b.get(realm.authorise(r.headers["location"])[1])
            assert r.headers["location"] == "/notes"

    asyncio.run(main())


@pytest.mark.parametrize("wrong", ["audience", "key", "code"])
def test_a_token_for_something_else_starts_no_session(realm, wrong):
    async def main():
        async with browser() as b:
            back = realm.authorise((await b.get("/auth/sign-in")).headers["location"])[1]
            if wrong == "audience":
                realm.audience = "another-app"
            elif wrong == "key":
                realm.signer = FakeIssuer(notes.ISSUER, notes.CLIENT_ID)
            else:
                realm.codes.clear()
            r = await b.get(back)
            assert r.status_code == 403 and "Sign-in was refused." in r.text and not notes.sessions

    asyncio.run(main())


def test_refusals_and_outages(realm):
    async def main():
        async with browser() as b:
            asked, _ = realm.authorise((await b.get("/auth/sign-in?organisation=globex&step_up=1")).headers["location"])
            assert asked["matura_tenant"] == "globex" and asked["acr_values"] == "2"
            r = await b.get(f"/auth/callback?state={asked['state']}&error=access_denied&error_description=app_not_enabled")
            assert r.status_code == 403 and "This organisation does not use this app." in r.text
            asked, _ = realm.authorise((await b.get("/auth/sign-in")).headers["location"])
            r = await b.get(f"/auth/callback?state={asked['state']}&error=access_denied&error_description=<script>")
            assert "<script>" not in r.text and "Sign-in was refused." in r.text
            back = realm.authorise((await b.get("/auth/sign-in")).headers["location"])[1]
            realm.down = True
            assert (await b.get(back)).status_code == 503

    asyncio.run(main())


def test_no_organisation(realm):
    async def main():
        realm.organisation = None
        async with browser() as b:
            r = await sign_in(b, realm)
            assert r.status_code == 403 and "No organisation yet" in r.text and notes.PORTAL_URL in r.text
            assert (await b.get("/api/notes")).json() == {"error": "no_organisation"}

    asyncio.run(main())


def test_refreshes_once_and_for_the_same_organisation(realm):
    async def main():
        realm.ttl = 10  # less than the app wants left
        async with browser() as b:
            back = realm.authorise((await b.get("/auth/sign-in")).headers["location"])[1]
            await b.get(back)
            realm.ttl = 300
            answers = await asyncio.gather(*(b.get("/api/notes") for _ in range(5)))
            assert [r.status_code for r in answers] == [200] * 5
            assert [f["matura_tenant"] for f in realm.refreshes] == [ACME]

            session = next(iter(notes.sessions.values()))
            session.who.claims["exp"] = time.time()
            realm.down = True
            assert (await b.get("/api/notes")).status_code == 503 and notes.sessions  # an outage signs nobody out
            realm.down, realm.refusal = False, "session_expired"
            assert (await b.get("/api/notes")).status_code == 401 and not notes.sessions

    asyncio.run(main())


def test_a_refused_switch_keeps_the_organisation(realm):
    async def main():
        async with browser() as b:
            await sign_in(b, realm)
            realm.refusal = "not_a_member"
            r = await b.post("/auth/switch", data={"organisation": "globex"}, headers=OURS)
            assert r.status_code == 403 and "You are not a member of this organisation." in r.text
            assert (await b.get("/api/notes")).json()["organisation"] == ACME
            realm.refusal = "mfa_required"
            r = await b.post("/auth/switch", data={"organisation": "globex"}, headers=OURS)
            assert r.headers["location"] == "/auth/sign-in?organisation=globex&step_up=1"
            r = await b.post("/auth/switch", data={"organisation": "@choose"}, headers=OURS)
            assert r.headers["location"] == "/auth/sign-in?organisation=%40choose"

    asyncio.run(main())


def test_sign_out(realm):
    async def main():
        async with browser() as b:
            for elsewhere in ({}, {"origin": "https://other.example"}, {"origin": "null"}):
                await sign_in(b, realm) if not notes.sessions else None
                for path in ("/auth/sign-out", "/auth/switch", "/notes"):
                    assert (await b.post(path, headers=elsewhere)).status_code == 403
            assert notes.sessions and not realm.logouts
            r = await b.post("/auth/sign-out", headers=OURS)
            assert r.headers["location"] == "/" and realm.logouts[0]["refresh_token"] == realm.refresh_tokens[-1]
            assert not notes.sessions and notes.SESSION not in b.cookies
            await sign_in(b, realm)
            realm.logout_status = 400  # then the browser goes to Keycloak's own sign-out
            r = await b.post("/auth/sign-out", headers=OURS)
            assert r.headers["location"].startswith(f"{notes.OIDC}/logout?") and not notes.sessions

    asyncio.run(main())
