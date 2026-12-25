# SPDX-License-Identifier: Apache-2.0
"""The sign-in kit in a FastAPI app, against a fake realm. ``test_signin_conformance.py`` runs the checker of contract §13;
here is what it does not see, and what needs an answer it does not give."""

import asyncio
import json
import logging
import pathlib
import time
from urllib.parse import parse_qs, urlsplit

import httpx
import pytest
from fake_realm import ACME, ANA, APP, BETA, OWN, PAGE, SECRET, Browser, FakeRealm, refusal
from fastapi import Depends, FastAPI
from fastapi.exceptions import FastAPIError
from fastapi.responses import HTMLResponse
from signin_app import make

from matura import Revocations
from matura.signin import MemoryStore, Refused, SignIn, rules
from matura.signin import session as sealing

OTHER_SECRET = "ucnGC-TA4zFupyHJpkgmWglBelW6y2fiXZCd_4kQ29k"
COOKIE = "matura_8000"


@pytest.fixture
def realm():
    r = FakeRealm()
    yield r
    r.close()


def kit(realm, **options):
    return SignIn(**{"issuer": realm.issuer, "client_id": "notes", "client_secret": "s3cret", "app_url": APP,
                     "session_secret": SECRET, "matura_url": realm.base, **options})


class Setup:
    def __init__(self, realm, **options):
        self.realm, self.kit = realm, kit(realm, **options)
        self.app = make(self.kit)

    def browser(self):
        return Browser(self.app, self.realm)

    async def signed_in(self, query=""):
        b = self.browser()
        assert (await b.sign_in(query)).status_code == 303
        assert COOKIE in b.cookies
        return b


@pytest.fixture(params=["cookie", "store"])
def either(request, realm):
    """The kit with the cookie, and with a store."""
    return Setup(realm, store=MemoryStore() if request.param == "store" else None)


@pytest.fixture
def cookie(realm):
    return Setup(realm)


@pytest.fixture
def stored(realm):
    return Setup(realm, store=MemoryStore())


def query(answer):
    return {k: v[0] for k, v in parse_qs(urlsplit(answer.headers["location"]).query).items()}


def shows(answer, code):
    """The answer is the kit's own page for this code, with its headers."""
    vectors = json.loads((pathlib.Path(__file__).resolve().parents[3] / "docs/contract/signin-vectors.json").read_text())
    assert answer.text == next(c["html"] for c in vectors["error_page"]["cases"] if c["code"] == code)
    assert vectors["error_page"]["headers"].items() <= {k.title(): v for k, v in answer.headers.items()}.items()


def refused(answer, status, code):
    assert (answer.status_code, answer.headers.get("matura-error")) == (status, code), answer.text
    assert answer.headers["cache-control"] == "no-store"
    if "json" in answer.headers["content-type"]:
        assert answer.json()["error"] == code
    return True


# --- settings ----------------------------------------------------------------------------------------------------------

GOOD = {"issuer": "https://id.example.com/realms/matura/", "client_id": "notes", "app_url": "https://notes.example.com",
        "session_secret": SECRET}


@pytest.mark.parametrize("bad", [
    {"issuer": ""}, {"client_id": ""}, {"app_url": ""}, {"session_secret": ""}, {"session_secret": "c2hvcnQ="},
    {"session_secret": SECRET + ",short"}, {"issuer": "http://id.example.com/realms/matura"}, {"issuer": "id.example.com"},
    {"app_url": "http://notes.example.com"}, {"app_url": "https://notes.example.com/app"}, {"prefix": "auth"}, {"prefix": ""},
    {"prefix": "//x"}, {"after_sign_in": "https://other.example"}, {"after_sign_out": "//other.example"},
    {"sign_out": "never"},
], ids=str)
def test_it_does_not_start_with_bad_settings(bad):
    with pytest.raises(ValueError) as said:
        SignIn(**{**GOOD, **bad})
    assert "c2hvcnQ" not in str(said.value)


def test_good_settings():
    s = SignIn(**GOOD, matura_url="https://matura.example.com/")
    assert s.realm.address.issuer == "https://id.example.com/realms/matura"
    assert s.portal_url == "https://matura.example.com/portal/"
    SignIn(**{**GOOD, "issuer": "http://localhost:6002/realms/matura", "app_url": "http://notes.localhost:8000"})
    assert SECRET not in repr(vars(s)) and SECRET not in repr(vars(s.sessions))


def test_settings_from_the_environment(monkeypatch):
    for name, value in {"ISSUER": GOOD["issuer"], "ISSUER_INTERNAL": "http://keycloak:8080/realms/matura", "AUDIENCE": "aud",
                        "CLIENT_SECRET": "x", "APP_URL": "https://a.example", "SESSION_SECRET": f"{SECRET},{OTHER_SECRET}",
                        "URL": "http://maturad:6001", "PORTAL_URL": "https://m.example/portal/"}.items():
        monkeypatch.setenv("MATURA_" + name, value)
    monkeypatch.delenv("MATURA_CLIENT_ID", raising=False)
    s = SignIn.from_env(prefix="/login")
    assert (s.realm.client_id, s.app_url, s.prefix) == ("aud", "https://a.example", "/login")
    assert (s.portal_url, s.realm.address.internal) == ("https://m.example/portal/", "http://keycloak:8080/realms/matura")
    assert len(s.sessions.keys) == 2
    monkeypatch.setenv("MATURA_CLIENT_ID", "id")
    assert SignIn.from_env().realm.client_id == "id"
    assert SignIn.from_env(client_id="given").realm.client_id == "given"


def test_a_dependency_that_was_not_called_is_refused():
    app = FastAPI()
    with pytest.raises(FastAPIError):
        @app.get("/open")
        async def forgot(s=Depends(SignIn(**GOOD).require)):
            ...


async def test_without_install_nothing_is_served(realm):
    app, signin = FastAPI(), kit(realm)

    @app.get("/notes")
    async def notes(s=Depends(signin.require())):
        return "notes"

    client = httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url=APP)
    with pytest.raises(RuntimeError, match=r"signin\.install"):
        await client.get("/notes")


# --- signing in --------------------------------------------------------------------------------------------------------


async def test_sign_in_and_the_session_a_handler_gets(either):
    b = either.browser()
    first = await b.page("/notes?q=a&b=%C3%A9")
    assert (first.status_code, first.headers["cache-control"]) == (303, "no-store")
    assert query(first) == {"return_to": "/notes?q=a&b=%C3%A9"}
    asked = await b.page(first.headers["location"])
    back = await b.page(b.at_realm(asked))
    assert back.headers["location"] == "/notes?q=a&b=%C3%A9"
    assert back.headers["cache-control"] == "no-store"
    assert "ana@example.test" in (await b.page(back.headers["location"])).text
    (exchange,) = either.realm.named("token")
    assert (exchange["client_id"], exchange["client_secret"], exchange["authorization"]) == ("notes", "s3cret", "")
    got = (await b.data("/session")).json()
    assert got["text"] == f"Session(user_id={ANA['sub']!r}, tenant_id={ACME['tid']!r})"
    assert got["token"].count(".") == 2 and got["expires_at"] == pytest.approx(time.time() + 300, abs=5)
    assert [o["slug"] for o in (await b.data("/session/organisations")).json()] == ["acme", "beta"]


async def test_every_sign_in_makes_a_new_session(either):
    b = either.browser()
    ids = []
    for _ in range(2):
        await b.sign_in()
        ids.append((await either.kit.sessions.load(b.cookies)).id)
    assert ids[0] != ids[1]
    if either.kit.sessions.store:
        assert await either.kit.sessions.store.get(ids[0]) is None


async def test_a_session_somebody_else_planted_is_not_ended_by_a_sign_in(stored):
    ana, eve = await stored.signed_in(), stored.browser()
    known = await stored.kit.sessions.load(ana.cookies)
    eve.cookies[COOKIE] = sealing.store_cookie(known.id, "A" * 43)  # the id without its secret half
    refused(await eve.data("/auth/me"), 401, "signed_out")
    eve.cookies[COOKIE] = sealing.store_cookie(known.id, "A" * 43)
    await eve.sign_in()
    assert (await ana.data("/auth/me")).status_code == 200


async def test_two_tabs_sign_in_and_an_old_one_is_forgotten(cookie):
    b = cookie.browser()
    first, second = await b.page("/auth/sign-in?return_to=/a"), await b.page("/auth/sign-in?return_to=/b")
    assert (await b.page(b.at_realm(first))).headers["location"] == "/a"
    assert (await b.page(b.at_realm(second))).headers["location"] == "/b"
    late = await b.page("/auth/sign-in")
    cookie.kit.sessions.now = lambda: time.time() + 601
    refused(await b.page(b.at_realm(late)), 400, "state")


@pytest.mark.parametrize(("answer", "status", "code"), [
    ({"error": "access_denied", "error_description": "not_a_member"}, 403, "not_a_member"),
    ({"error": "access_denied", "error_description": "<script>x</script>"}, 403, "access_denied"),
    ({"error": "server_error"}, 503, "unavailable"),
    ({"error": "login_required"}, 500, "sign_in_failed"),
    ({"iss": "https://other.example"}, 400, "state"),
    ({"iss": None}, 400, "state"),
])
async def test_refused_sign_ins_keep_the_session_there_was(cookie, answer, status, code):
    b = await cookie.signed_in()
    before = b.cookies[COOKIE]
    page = await b.page(b.at_realm(await b.page("/auth/sign-in"), **answer))
    refused(page, status, code)
    shows(page, code)
    assert "<script" not in page.text
    assert b.cookies == {COOKIE: before}


async def test_an_issuer_is_needed_only_when_discovery_says_so(realm):
    realm.discovery_changes = {"authorization_response_iss_parameter_supported": False}
    s = Setup(realm)
    b = s.browser()
    assert (await b.page(b.at_realm(await b.page("/auth/sign-in"), iss=None))).status_code == 303
    refused(await b.page(b.at_realm(await b.page("/auth/sign-in"), iss="https://other.example")), 400, "state")


async def test_refusals_that_start_the_sign_in_once_more(cookie):
    b = cookie.browser()
    first = await b.page("/auth/sign-in?organisation=beta&return_to=/notes")
    denied = {"error": "access_denied", "error_description": "mfa_required", "code": None}
    again = await b.page(b.at_realm(first, **denied))
    assert (query(again)["acr_values"], query(again)["matura_tenant"]) == ("2", "beta")
    assert query(again)["state"] != query(first)["state"]
    refused(await b.page(b.at_realm(again, **denied)), 403, "step_up_failed")

    cookie.realm.token_answers = [refusal("session_expired")]
    again = await b.page(b.at_realm(await b.page("/auth/sign-in?organisation=@choose&return_to=/notes")))
    assert "matura_tenant" not in query(again) and "acr_values" not in query(again)
    assert (await b.page(b.at_realm(again))).headers["location"] == "/notes"


async def test_a_sign_in_without_an_organisation_or_a_second_factor(realm):
    s = Setup(realm, portal_url='https://m.example/portal/?a=1&b="2"')
    b = s.browser()
    realm.claims = {"tid": None, "tenant": None}
    page = await b.sign_in()
    refused(page, 403, "no_organisation")
    assert "https://m.example/portal/?a=1&amp;b=&quot;2&quot;" in page.text
    realm.claims = {"acr": "1"}
    realm.token_answers = [(200, realm.tokens(ACME, acr="1"))]
    refused(await b.sign_in("?step_up=1"), 403, "step_up_failed")
    realm.token_answers = [(200, {"access_token": realm.tokens(ACME)["access_token"]})]
    refused(await b.sign_in(), 500, "sign_in_failed")  # no refresh token
    assert COOKIE not in b.cookies


async def test_an_organisation_no_request_may_name(cookie):
    b = cookie.browser()
    for bad in ("Acme", "@other", "a.b", "a" * 64):
        refused(await b.page(f"/auth/sign-in?organisation={bad}"), 403, "not_a_member")
    assert cookie.realm.calls == []


async def test_the_realm_is_down_at_sign_in_and_comes_back(cookie):
    b = cookie.browser()
    cookie.realm.down = {"openid-configuration"}
    page = await b.page("/auth/sign-in")
    refused(page, 503, "unavailable")
    assert page.headers["retry-after"] == "5"
    cookie.realm.down = set()
    assert (await b.sign_in()).status_code == 303


async def test_discovery_of_another_issuer_is_not_used(realm):
    realm.discovery_changes = {"issuer": "https://other.example"}
    refused(await Setup(realm).browser().page("/auth/sign-in"), 503, "unavailable")


async def test_an_internal_address_of_the_realm():
    realm = FakeRealm("https://id.example.com/realms/matura")
    try:
        s = Setup(realm, internal_issuer=realm.reached)
        b = s.browser()
        asked = await b.page("/auth/sign-in")
        assert asked.headers["location"].startswith("https://id.example.com/realms/matura/protocol/openid-connect/auth?")
        assert (await b.page(b.at_realm(asked))).headers["location"] == "/"
        assert (await b.data("/auth/me")).status_code == 200
        realm.logout_status = 500
        out = await b.post("/auth/sign-out")
        assert out.headers["location"].startswith("https://id.example.com/realms/matura/protocol/openid-connect/logout?")
        assert [name for name, _ in realm.calls if name in ("token", "logout")] == ["token", "logout"]
    finally:
        realm.close()


async def test_an_app_shows_its_page_when_matura_does_not_answer(cookie):
    @cookie.app.get("/mine")
    async def mine(s=Depends(cookie.kit.require())):
        try:
            return len(await s.organisations())
        except Refused as exc:
            return str(exc)

    b = await cookie.signed_in()
    assert (await b.data("/mine")).json() == 2
    cookie.realm.down = {"tenants"}
    assert (await b.data("/mine")).json() == "unavailable"


async def test_a_page_of_the_apps_own_for_errors(realm):
    async def later(code):
        return f"<p>oh: {code}</p>"

    for page in (lambda code: HTMLResponse(f"<p>oh: {code}</p>"), later):
        b = Setup(realm, error_page=page).browser()
        got = await b.page("/auth/callback?state=x")
        refused(got, 400, "state")
        assert got.text == "<p>oh: state</p>" and "frame-ancestors" in got.headers["content-security-policy"]


# --- the app's own routes ----------------------------------------------------------------------------------------------


async def test_a_request_that_changes_something_must_come_from_the_app(cookie):
    cookie.realm.claims = {"perms": ["note.write"]}
    b = await cookie.signed_in()
    assert (await b.send("POST", "/notes", OWN)).json() == {"by": ANA["sub"]}
    assert (await b.send("POST", "/notes", {"Sec-Fetch-Site": "same-origin"})).status_code == 200
    for bad in ({}, {"Origin": "https://other.example"}, {"Origin": "null"}, {"Sec-Fetch-Site": "same-site"}):
        refused(await b.send("POST", "/notes", {**PAGE, **bad}), 403, "cross_site")
    refused(await cookie.browser().send("POST", "/notes", {}), 403, "cross_site")  # before anything else
    answer = await cookie.browser().send("POST", "/notes", {**OWN, **PAGE})
    refused(answer, 401, "signed_out")
    assert answer.json()["sign_in_url"] == "/auth/sign-in"


async def test_permissions_come_before_step_up(cookie):
    b = await cookie.signed_in()
    answer = await b.data("/admin")
    refused(answer, 403, "forbidden")
    assert answer.json()["permission"] == "note.write"
    page = await b.page("/admin")
    refused(page, 403, "forbidden")
    shows(page, "forbidden")
    assert '<a href="/">Back to the app</a>' in page.text
    cookie.realm.claims = {"perms": ["note.write"]}
    b = await cookie.signed_in()
    refused(await b.data("/admin"), 401, "step_up_required")
    to = await b.page("/admin?x=1")
    assert query(to) == {"step_up": "1", "organisation": ACME["tid"], "return_to": "/admin?x=1"}
    assert (await b.page(b.at_realm(await b.page(to.headers["location"])))).headers["location"] == "/admin?x=1"
    assert (await b.page("/admin")).status_code == 200


async def test_the_address_to_come_back_to_stays_in_the_app(cookie):
    app = cookie.app

    @app.get("/{path:path}")
    async def anything(path: str, s=Depends(cookie.kit.require())):
        return path

    for path in ("//other.example/x", "/x?" + "a" * 2000):
        assert query(await cookie.browser().page(APP + path)) == {"return_to": "/"}


async def test_bearer_tokens(cookie):
    b, issuer = await cookie.signed_in(), cookie.realm.keys
    bot = {"tenant_id": ACME["tid"], "tenant": "bots", "perms": ["note.read"]}

    async def send(token, path="/api/notes", method="GET", scheme="Bearer"):
        return await b.send(method, path, {**PAGE, "Authorization": f"{scheme} {token}"})

    assert (await send(issuer.token(**bot))).json() == {"organisation": "bots"}
    assert (await send(issuer.token(**bot), method="POST", scheme="bearer")).status_code == 200  # no cross-site rule
    for bad in ("", "x.y.z", issuer.token(**bot, audience="other"), issuer.token(**bot, ttl=-60)):
        answer = await send(bad)  # the good cookie beside it does not help
        refused(answer, 401, "invalid_token")
        assert answer.headers["www-authenticate"].startswith("Bearer")
    refused(await send(issuer.token(perms=["note.read"])), 403, "no_organisation")
    refused(await send(issuer.token(**{**bot, "perms": []})), 403, "forbidden")
    weak = await send(issuer.token(**bot), "/api/secret")
    refused(weak, 401, "step_up_required")  # and no redirect
    assert weak.json() == {"error": "step_up_required"}
    assert weak.headers["www-authenticate"] == \
        'Bearer realm="matura", error="insufficient_user_authentication", acr_values="2"'
    refused(await cookie.browser().send("GET", "/notes", {"Authorization": "Bearer " + issuer.token(**bot)}), 401,
            "signed_out")  # a route that does not take one
    assert (await send("eDp5", scheme="Basic")).json() == {"organisation": "acme"}  # not ours to judge


async def test_permissions_by_reference(realm):
    realm.claims = {"perms": None, "perms_ref": "r1", "roles": ["editor"]}
    b = await Setup(realm).signed_in()
    refused(await b.data("/admin"), 500, "permissions_not_expanded")
    refused(await b.data("/auth/me?permission=note.write"), 500, "permissions_not_expanded")
    me = (await b.data("/auth/me")).json()
    assert me["permissions_ref"] is True and "permissions" not in me
    down = False

    async def role_permissions(roles):
        if down:
            raise ConnectionError
        return ["note.write"] if "editor" in roles else []

    b = await Setup(realm, role_permissions=role_permissions).signed_in()
    refused(await b.data("/admin"), 401, "step_up_required")
    me = (await b.data("/auth/me?permission=note.write&permission=note.x")).json()
    assert me["permissions"] == ["note.write"] and me["allowed"] == {"note.write": True, "note.x": False}
    down = True
    answer = await b.data("/notes")
    refused(answer, 503, "unavailable")
    assert COOKIE in b.cookies


async def test_me_and_organisations(cookie):
    b = await cookie.signed_in()
    assert (await b.data("/auth/me")).json() == {
        "user": {"id": ANA["sub"], "email": ANA["email"], "name": "Ana"},
        "organisation": {"id": ACME["tid"], "slug": "acme"}, "organisation_roles": ["member"], "roles": [],
        "permissions": ["note.read"], "step_up": False, "portal_url": cookie.realm.base + "/portal/"}
    refused(await b.data("/auth/me?" + "&".join(["permission=x"] * 21)), 400, "too_many_permissions")
    listed = (await b.data("/auth/organisations")).json()["organisations"]
    assert listed[0] == {"id": ACME["tid"], "slug": "acme", "name": "Acme", "selectable": True, "reason": None,
                         "requires_mfa": False, "current": True}
    assert not listed[1]["current"]
    assert cookie.realm.named("tenants")[0]["authorization"].startswith("Bearer ey")
    cookie.realm.down = {"tenants"}
    refused(await b.data("/auth/organisations"), 503, "unavailable")
    refused(await b.data("/session/organisations"), 503, "unavailable")


async def test_without_matura_url_there_is_no_list(realm):
    b = await Setup(realm, matura_url="").signed_in()
    assert (await b.data("/auth/organisations")).status_code == 404
    assert (await b.data("/auth/me")).json()["portal_url"] is None


# --- cookies on answers ------------------------------------------------------------------------------------------------


@pytest.mark.parametrize("path", ["/old", "/export", "/broken", "/nothing-here"])
async def test_a_refreshed_session_reaches_the_browser_whatever_the_answer(cookie, path):
    cookie.realm.life = 20
    b = await cookie.signed_in()
    before = b.cookies[COOKIE]
    answer = await b.page(path)
    assert answer.status_code == {"/old": 307, "/export": 200, "/broken": 500, "/nothing-here": 404}[path]
    if path == "/nothing-here":  # not a protected route: nothing is refreshed
        assert b.cookies[COOKIE] == before
        return
    assert b.cookies[COOKIE] != before
    assert answer.headers.get_list("cache-control") == ["no-store"]
    assert len(cookie.realm.refreshes()) == 1
    assert (await b.page("/export")).headers["cache-control"] == "public, max-age=60"


async def test_attributes_on_https(realm):
    s = Setup(realm, app_url="https://notes.example.com")
    b = Browser(s.app, realm, "https://notes.example.com")
    asked = await b.page("/auth/sign-in")
    assert asked.headers["set-cookie"].startswith("__Host-matura_signin=v1.")
    lines = (await b.page(b.at_realm(asked))).headers.get_list("set-cookie")
    assert sorted(x.split("=")[0] for x in lines) == ["__Host-matura", "__Host-matura_signin"]
    assert all(x.endswith("; Path=/; HttpOnly; SameSite=Lax; Secure") for x in lines)


async def test_a_session_in_parts_and_back_in_one(cookie):
    cookie.realm.claims = {"pad": "x" * 3000}
    b = cookie.browser()
    await b.sign_in()
    assert sorted(b.cookies) == [COOKIE + ".0", COOKIE + ".1"]
    assert (await b.data("/auth/me")).status_code == 200
    cookie.realm.claims = {}
    await b.sign_in()
    assert sorted(b.cookies) == [COOKIE]


async def test_a_session_is_over_after_twelve_hours_and_when_both_tokens_are(cookie):
    b = await cookie.signed_in()
    held = await cookie.kit.sessions.load(b.cookies)
    assert held.end - held.iat == 12 * 3600
    now = int(time.time())
    for over in ({"end": now}, {"exp": now - 1, "rexp": now}):
        b.cookies = {COOKIE: cookie.kit.sessions.sealed(held.with_tokens(**over))}
        refused(await b.data("/auth/me"), 401, "signed_out")
        assert b.cookies == {}
    b.cookies = {COOKIE: cookie.kit.sessions.sealed(held.with_tokens(exp=now - 1, rexp=0))}
    assert (await b.data("/auth/me")).status_code == 200
    assert len(cookie.realm.refreshes()) == 1


# --- refreshing --------------------------------------------------------------------------------------------------------


async def test_many_requests_at_once_refresh_once(either):
    either.realm.life, either.realm.delay = 20, 0.1
    b = await either.signed_in()
    answers = await asyncio.gather(*(b.clone().page("/notes") for _ in range(8)))
    assert {a.status_code for a in answers} == {200}
    (refresh,) = either.realm.refreshes()
    assert refresh["matura_tenant"] == ACME["tid"]
    assert len(either.kit.sessions._locks) == 0


async def test_a_refresh_is_finished_when_the_browser_has_gone(cookie):
    cookie.realm.life, cookie.realm.delay = 20, 0.2
    b = await cookie.signed_in()
    gone = asyncio.ensure_future(b.clone().page("/notes"))
    while not cookie.realm.refreshes():
        await asyncio.sleep(0.01)
    gone.cancel()
    assert (await b.page("/notes")).status_code == 200
    assert len(cookie.realm.refreshes()) == 1


async def test_a_spent_refresh_token_is_tried_once_more_by_a_page(cookie):
    cookie.realm.life = 20
    b = await cookie.signed_in()
    cookie.realm.sessions.clear()  # another process was first
    answer = await b.data("/notes")
    refused(answer, 401, "signed_out")
    assert COOKIE in b.cookies
    first = await b.page("/notes?x=1")
    assert (first.status_code, first.headers["location"]) == (303, "/notes?x=1")
    assert sorted(b.cookies) == [COOKIE, "matura_retry_8000"]
    second = await b.page("/notes?x=1")
    assert second.headers["location"].startswith("/auth/sign-in?return_to=")
    assert b.cookies == {}
    assert len(cookie.realm.refreshes()) == 1


async def test_a_spent_refresh_token_with_a_store_is_the_end(stored):
    stored.realm.life = 20
    b = await stored.signed_in()
    stored.realm.sessions.clear()
    assert (await b.page("/notes")).headers["location"].startswith("/auth/sign-in?return_to=")
    assert b.cookies == {} and stored.kit.sessions.store._rows == {}


async def test_an_old_cookie_after_a_switch_does_not_act_in_the_new_organisation(cookie):
    cookie.realm.life = 20
    b = await cookie.signed_in()
    old = b.clone()
    assert (await b.page("/notes")).status_code == 200  # refreshed
    assert (await b.post("/auth/switch", organisation="beta")).status_code == 303
    refused(await old.data("/notes"), 401, "signed_out")
    assert COOKIE in old.cookies  # another request's answer has replaced it
    assert "beta" in (await b.page("/notes")).text


async def test_an_old_cookie_after_a_sign_out_finds_no_session(cookie):
    cookie.realm.life = 20
    b = await cookie.signed_in()
    old = b.clone()
    assert (await b.page("/notes")).status_code == 200
    assert (await b.post("/auth/sign-out")).status_code == 303
    assert (await old.page("/notes")).headers["location"].startswith("/auth/sign-in")
    assert old.cookies == {} and len(cookie.realm.refreshes()) == 1


async def test_results_are_kept_for_fifteen_seconds_and_not_without_end(cookie):
    sessions, now = cookie.kit.sessions, 1000.0
    sessions.clock = lambda: now
    for i in range(1200):
        sessions._keep(f"t{i}", "spent")
    assert len(sessions._kept) == 1000
    now += 15
    sessions._keep("new", "spent")
    assert len(sessions._kept) == 1


@pytest.mark.parametrize("code", ["not_a_member", "app_not_enabled", "tenant_suspended", "tenant_pending_deletion"])
async def test_refusals_at_a_refresh_keep_the_session(either, code):
    either.realm.life = 20
    b = await either.signed_in()
    either.realm.token_answers = [refusal(code), refusal(code)]
    refused(await b.data("/notes"), 403, code)
    assert rules.ERRORS[code][1] in (await b.page("/notes")).text
    assert (await b.page("/notes")).status_code == 200


async def test_step_up_and_an_ended_session_at_a_refresh(either):
    either.realm.life = 20
    b = await either.signed_in()
    either.realm.token_answers = [refusal("mfa_required")]
    assert query(await b.page("/notes")) == {"step_up": "1", "organisation": ACME["tid"], "return_to": "/notes"}
    either.realm.token_answers = [refusal("session_expired")]
    assert query(await b.page("/notes")) == {"organisation": ACME["tid"], "return_to": "/notes"}
    assert b.cookies == {}


async def test_the_realm_is_down_at_a_refresh(either):
    either.realm.life = 20
    b = await either.signed_in()
    either.realm.down = {"token"}
    assert (await b.page("/notes")).status_code == 200  # the token has not expired yet
    either.kit.sessions.now = lambda: time.time() + 21
    refused(await b.data("/notes"), 503, "unavailable")
    either.realm.down = set()
    assert (await b.page("/notes")).status_code == 200


@pytest.mark.parametrize("wrong", [{"sub": "somebody-else"}, BETA, {"aud": "other"}, {"tid": None, "tenant": None}])
async def test_a_refresh_must_give_a_token_for_the_same_person_and_organisation(either, wrong):
    either.realm.life = 20
    b = await either.signed_in()
    either.realm.token_answers = [(200, either.realm.tokens(ACME, **wrong))]
    refused(await b.data("/notes"), 401, "signed_out")
    assert b.cookies == {}


async def test_revoked_tokens(realm):
    revocations = Revocations()
    s = Setup(realm, revocations=revocations)
    b = await s.signed_in()

    def revoke(id, ago):
        revocations.add({"id": id, "user_id": ANA["sub"], "not_before": time.time() - ago})

    realm.claims = {"iat": int(time.time()) + 20}  # what the refresh gives was issued after the revocation
    revoke("r1", 0)
    assert (await b.data("/notes")).status_code == 200
    assert len(realm.refreshes()) == 1
    revoke("r2", -30)
    refused(await b.data("/notes"), 401, "signed_out")
    b = await Setup(realm).signed_in()
    realm.down = {"token"}
    s.kit.sessions._kept.clear()
    refused(await _moved(b, s).data("/notes"), 503, "unavailable")  # a revoked token does not serve meanwhile


def _moved(b, to):
    other = to.browser()
    other.cookies = dict(b.cookies)
    return other


# --- switching and signing out -----------------------------------------------------------------------------------------


async def test_switch_for_pages_and_for_programs(either):
    b = await either.signed_in()
    api = {"Accept": "application/json", "Sec-Fetch-Mode": "cors"}
    answer = await b.post("/auth/switch", api, organisation="beta")
    assert answer.json() == {"organisation": {"id": BETA["tid"], "slug": "beta"}}
    answer = await b.post("/auth/switch", organisation=ACME["tid"], return_to="/notes")
    assert (answer.status_code, answer.headers["location"]) == (303, "/notes")
    assert (await b.post("/auth/switch", organisation="beta", return_to="//x.example")).headers["location"] == "/"
    refused(await b.post("/auth/switch", api, organisation="gamma"), 403, "not_a_member")
    refused(await b.post("/auth/switch", api), 403, "not_a_member")
    assert (await b.data("/auth/me")).json()["organisation"]["slug"] == "beta"
    to = "/auth/sign-in?organisation=%40choose&return_to=%2Fnotes"
    assert (await b.post("/auth/switch", organisation="@choose", return_to="/notes")).headers["location"] == to
    assert (await b.post("/auth/switch", api, organisation="@choose", return_to="/notes")).json() == {"redirect": to}
    either.realm.token_answers = [refusal("mfa_required")]
    answer = await b.post("/auth/switch", api, organisation="acme")
    refused(answer, 401, "step_up_required")
    assert answer.json()["sign_in_url"] == "/auth/sign-in?step_up=1&organisation=acme"
    either.realm.token_answers = [refusal("session_expired")]
    assert query(await b.post("/auth/switch", organisation="acme")) == {"organisation": "acme", "return_to": "/"}
    refused(await b.post("/auth/switch", api, organisation="acme"), 401, "signed_out")


async def test_sign_out_everywhere(either):
    b = await either.signed_in()
    assert (await b.post("/auth/sign-out", {"Accept": "application/json"})).json() == {"redirect": "/"}
    (call,) = either.realm.named("logout")
    assert (call["client_id"], call["client_secret"]) == ("notes", "s3cret") and call["refresh_token"]
    assert b.cookies == {}
    assert (await b.post("/auth/sign-out")).headers["location"] == "/"  # without a session
    assert len(either.realm.named("logout")) == 1


async def test_sign_out_that_the_realm_does_not_take(realm):
    s = Setup(realm, after_sign_out="/bye")
    b = await s.signed_in()
    realm.logout_status = 400
    to = await b.post("/auth/sign-out")
    assert to.headers["location"].startswith(realm.issuer + "/protocol/openid-connect/logout?")
    assert query(to) == {"client_id": "notes", "post_logout_redirect_uri": APP + "/bye"}
    assert b.cookies == {}


async def test_sign_out_of_the_app_only(realm):
    b = await Setup(realm, sign_out="app").signed_in()
    (token,) = realm.sessions
    assert (await b.post("/auth/sign-out")).headers["location"] == "/"
    (call,) = realm.named("revoke")
    assert (call["token"], call["client_id"]) == (token, "notes")
    assert realm.named("logout") == [] and b.cookies == {}


# --- the store ---------------------------------------------------------------------------------------------------------


async def test_a_store_holds_sealed_records_and_the_cookie_only_a_reference(stored):
    b = await stored.signed_in()
    before = b.cookies[COOKIE]
    ((id, (sid, contents, _)),) = stored.kit.sessions.store._rows.items()
    assert before.startswith(f"v1.s.{id}.") and sid == "kc-1"
    assert contents.startswith("v1.") and "eyJ" not in contents
    await b.post("/auth/switch", organisation="beta")
    assert b.cookies[COOKIE] == before
    other = await stored.signed_in()
    rows = stored.kit.sessions.store._rows
    theirs = other.cookies[COOKIE].split(".")[2]
    rows[theirs] = rows[id]  # a record under another id does not open
    refused(await other.data("/auth/me"), 401, "signed_out")


async def test_backchannel_logout(stored):
    b, issuer = await stored.signed_in(), stored.realm.keys
    stored.realm.claims = {"sid": "kc-2"}
    other = await stored.signed_in()

    def token(**claims):
        return issuer.token(ANA["sub"], **{"typ": "Logout", "sid": "kc-1", "events": {
            "http://schemas.openid.net/event/backchannel-logout": {}}, **claims})

    async def call(logout_token):
        return await stored.browser().send("POST", "/auth/backchannel-logout", data={"logout_token": logout_token})

    for bad in ("", "x", token(typ="Bearer"), token(sid=None), token(aud="other"), token(events={}), token(nonce="n")):
        refused(await call(bad), 400, "invalid_token")
    assert (await b.data("/auth/me")).status_code == 200
    answer = await call(token())
    assert (answer.status_code, answer.headers["cache-control"]) == (200, "no-store")
    refused(await b.data("/auth/me"), 401, "signed_out")
    assert (await other.data("/auth/me")).status_code == 200


async def test_a_backchannel_logout_that_cannot_be_checked_may_be_sent_again(realm):
    s = Setup(realm, store=MemoryStore())
    token = realm.keys.token(typ="Logout", sid="kc-1", events={"http://schemas.openid.net/event/backchannel-logout": {}})
    for down in ("openid-configuration", "certs"):
        realm.down = {down}
        answer = await s.browser().send("POST", "/auth/backchannel-logout", data={"logout_token": token})
        refused(answer, 503, "unavailable")
        assert answer.headers["retry-after"] == "5"


async def test_backchannel_logout_during_a_refresh_wins(stored):
    stored.realm.life, stored.realm.delay = 20, 0.2
    b = await stored.signed_in()
    asked = asyncio.ensure_future(b.data("/notes"))
    while not stored.realm.refreshes():
        await asyncio.sleep(0.01)
    await stored.kit.sessions.store.delete_by_sid("kc-1")
    refused(await asked, 401, "signed_out")
    assert stored.kit.sessions.store._rows == {}


async def test_without_a_store_there_is_no_backchannel_logout(cookie):
    assert (await cookie.browser().post("/auth/backchannel-logout", logout_token="x")).status_code == 404


async def test_the_memory_store_forgets():
    now = 0.0
    store = MemoryStore(clock=lambda: now)
    await store.set("a", "s", "one", 10)
    assert await store.get("a") == "one"
    now = 10.0
    assert await store.get("a") is None
    now = 100.0
    await store.set("b", "s", "two", 10)
    assert list(store._rows) == ["b"]


# --- what is never logged ----------------------------------------------------------------------------------------------


async def test_logs_hold_no_secrets(cookie, caplog):
    caplog.set_level(logging.DEBUG)
    cookie.realm.life = 20
    b = await cookie.signed_in()
    cookie.realm.down = {"token", "tenants"}
    await b.page("/notes")
    await b.data("/auth/organisations")
    cookie.realm.down = set()
    await b.page("/notes")
    cookie.realm.token_answers = [(200, cookie.realm.tokens(ACME, aud="other"))]
    await b.sign_in()
    kit_logs = "\n".join(r.getMessage() for r in caplog.records if r.name.startswith("matura"))
    assert kit_logs
    for secret in ("eyJ", "refresh-", "c0de", "s3cret", "v1.", SECRET):
        assert secret not in kit_logs
