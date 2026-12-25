# SPDX-License-Identifier: Apache-2.0
"""API keys (:mod:`matura.apikeys`), and the sign-in kit's routes that take them."""

import json

import httpx
import pytest
from fake_realm import APP, SECRET, FakeRealm
from signin_app import make

from matura import APIKeysUnavailable, ApiKeys, MaturaAPI, Principal
from matura.signin import SignIn

KEY = "mk_" + "a" * 43
HOLDER = {"sub": "u1", "kind": "human", "email": "ana@acme.example", "name": "Ana Ito", "tid": "t1", "tenant": "acme",
          "wid": "w1", "troles": [], "roles": [], "perms": ["note.read"],
          "api_key": {"id": "k1", "name": "nightly export", "expires_at": "2027-03-01T10:00:00.123456Z"}}


class Maturad:
    def __init__(self):
        self.answers = {KEY: {"active": True, "ttl": 60, "principal": HOLDER}}
        self.asked: list[str] = []
        self.status = 200
        self.now = 1000.0

    def keys(self, **options) -> ApiKeys:
        def handler(request: httpx.Request) -> httpx.Response:
            assert (request.method, request.url.path) == ("POST", "/v1/apps/notes/api-keys:verify")
            assert request.headers["authorization"].startswith("Basic ")
            assert "idempotency-key" not in request.headers
            key = json.loads(request.content)["key"]
            self.asked.append(key)
            if self.status == 0:
                raise httpx.ConnectError("no route")
            if self.status != 200:
                return httpx.Response(self.status, json={"type": "urn:matura:problem:rate-limited"})
            return httpx.Response(200, json=self.answers.get(key, {"active": False}))

        client = httpx.AsyncClient(transport=httpx.MockTransport(handler))
        return ApiKeys(MaturaAPI("http://maturad", "notes", "notes", "s", client=client), clock=lambda: self.now, **options)


async def test_a_key_becomes_a_principal():
    p = await Maturad().keys().verify(KEY)
    assert (p.user_id, p.tenant_id, p.tenant_slug, p.workspace_id, p.kind) == ("u1", "t1", "acme", "w1", "human")
    assert p.has("note.read") and not p.has("note.write") and p.roles == () == p.tenant_roles
    assert (p.api_key.id, p.api_key.name, p.api_key.expires_at.year) == ("k1", "nightly export", 2027)
    assert p.mfa is False and p.actor is None


async def test_no_answer_makes_a_key_a_second_factor_or_an_agent():
    m = Maturad()
    m.answers[KEY] = {"active": True, "ttl": 60, "principal": {**HOLDER, "acr": "2", "amr": ["mfa"], "act": {"sub": "a1"}}}
    p = await m.keys().verify(KEY)
    assert p.mfa is False and p.actor is None


def test_a_token_is_never_taken_for_a_key():
    assert Principal.from_claims({"sub": "u1", "api_key": {"id": "k1"}}).api_key is None


async def test_answers_are_kept_a_minute_and_refusals_ten_seconds():
    m = Maturad()
    keys = m.keys()
    other = "mk_" + "b" * 43
    await keys.verify(KEY)
    assert await keys.verify(other) is None
    m.now += 9
    assert await keys.verify(KEY) and await keys.verify(other) is None
    assert m.asked == [KEY, other]
    m.now += 1
    await keys.verify(other)
    assert m.asked == [KEY, other, other]
    m.now += 50
    m.answers.clear()  # revoked
    assert await keys.verify(KEY) is None
    assert KEY not in repr(vars(keys))


async def test_an_answer_is_kept_no_longer_than_maturad_says():
    m = Maturad()
    m.answers[KEY]["ttl"] = 5
    keys = m.keys()
    await keys.verify(KEY)
    m.now += 5
    await keys.verify(KEY)
    assert len(m.asked) == 2


async def test_wrong_keys_push_out_no_working_one():
    m = Maturad()
    keys = m.keys(max_entries=3)
    await keys.verify(KEY)
    for i in range(10):
        await keys.verify("mk_" + f"{i:043}")
    await keys.verify(KEY)
    assert m.asked.count(KEY) == 1


@pytest.mark.parametrize("value", ["", "mk_", "mk_short", KEY + "a", KEY[:-1] + "!", KEY + "\n", "eyJhbGciOi.x.y"])
async def test_what_cannot_be_a_key_is_not_asked_about(value):
    m = Maturad()
    assert await m.keys().verify(value) is None
    assert m.asked == []


@pytest.mark.parametrize("status", [0, 401, 429, 500, 503])
async def test_nothing_stale_while_maturad_is_away(status):
    m = Maturad()
    keys = m.keys()
    assert await keys.verify(KEY)
    m.status = status
    m.now += 59
    assert await keys.verify(KEY)
    m.now += 1
    with pytest.raises(APIKeysUnavailable) as said:
        await keys.verify(KEY)
    assert KEY not in str(said.value)
    assert len(m.asked) == 2  # one try: the caller waits
    m.status = 200
    assert await keys.verify(KEY)


@pytest.mark.parametrize("answer", [{}, {"active": True}, {"active": True, "ttl": 60, "principal": {**HOLDER, "tid": ""}}])
async def test_an_answer_that_makes_no_sense_accepts_nobody(answer):
    m = Maturad()
    m.answers[KEY] = answer
    with pytest.raises(APIKeysUnavailable):
        await m.keys().verify(KEY)


# --- the sign-in kit ---------------------------------------------------------------------------------------------------


@pytest.fixture
def realm():
    r = FakeRealm()
    yield r
    r.close()


async def ask(realm, path, key=KEY, method="GET", **options):
    app = make(SignIn(issuer=realm.issuer, client_id="notes", client_secret="s3cret", app_url=APP, session_secret=SECRET,
                      matura_url=realm.base, **options))
    async with httpx.AsyncClient(transport=httpx.ASGITransport(app), base_url=APP) as c:
        return await c.request(method, path, headers={"Authorization": f"Bearer {key}"})


async def test_a_bearer_route_takes_a_key(realm):
    m = Maturad()
    for method in ("GET", "POST"):
        answer = await ask(realm, "/api/notes", method=method, api_keys=m.keys())
        assert (answer.status_code, answer.json()) == (200, {"organisation": "acme"})


async def test_what_the_kit_refuses(realm):
    def says(answer, status, code):
        assert (answer.status_code, answer.json()["error"], answer.headers["matura-error"]) == (status, code, code)

    m = Maturad()
    says(await ask(realm, "/api/secret", api_keys=m.keys()), 403, "key_not_allowed")  # a second factor is needed
    says(await ask(realm, "/api/notes", "mk_" + "b" * 43, api_keys=m.keys()), 401, "invalid_token")
    says(await ask(realm, "/api/notes"), 401, "invalid_token")  # no verifier
    says(await ask(realm, "/notes", api_keys=m.keys()), 401, "signed_out")  # not a bearer route
    m.answers[KEY] = {"active": True, "ttl": 60, "principal": {**HOLDER, "perms": []}}
    says(await ask(realm, "/api/notes", api_keys=m.keys()), 403, "forbidden")
    m.status = 503
    answer = await ask(realm, "/api/notes", api_keys=m.keys())
    says(answer, 503, "unavailable")
    assert answer.headers["retry-after"] == "5"


async def test_a_handler_does_not_get_the_key(realm):
    from fastapi import Depends, FastAPI

    from matura.signin import Session

    signin = SignIn(issuer=realm.issuer, client_id="notes", app_url=APP, session_secret=SECRET, matura_url=realm.base,
                    api_keys=Maturad().keys())
    app = FastAPI()
    signin.install(app)

    @app.get("/x")
    async def x(s: Session = Depends(signin.require(bearer=True))):
        return {"token": s.access_token, "text": repr(s), "until": s.expires_at.year, "key": s.principal.api_key.name}

    @app.get("/mine")
    async def mine(s: Session = Depends(signin.require(bearer=True))):
        return await s.organisations()

    async with httpx.AsyncClient(transport=httpx.ASGITransport(app), base_url=APP) as c:
        answer = await c.get("/x", headers={"Authorization": f"Bearer {KEY}"})
        assert answer.json() == {"token": "", "text": "Session(user_id='u1', tenant_id='t1')", "until": 2027,
                                 "key": "nightly export"}
        answer = await c.get("/mine", headers={"Authorization": f"Bearer {KEY}"})
        assert (answer.status_code, answer.json()) == (403, {"error": "key_not_allowed"})


def test_keys_from_the_environment(monkeypatch):
    for name, value in {"MATURA_ISSUER": "https://id.example.com/realms/matura", "MATURA_CLIENT_ID": "notes-web",
                        "MATURA_APP_URL": "https://notes.example.com", "MATURA_SESSION_SECRET": SECRET,
                        "MATURA_URL": "https://matura.example.com"}.items():
        monkeypatch.setenv(name, value)
    for name in ("MATURA_APP_SECRET", "MATURA_APP", "MATURA_CLIENT_SECRET"):
        monkeypatch.delenv(name, raising=False)
    assert SignIn.from_env().api_keys is None
    monkeypatch.setenv("MATURA_APP_SECRET", "mts_x")
    assert SignIn.from_env().api_keys._client.app == "notes-web"
    monkeypatch.setenv("MATURA_APP", "notes")
    assert SignIn.from_env().api_keys._client.app == "notes"
    assert SignIn.from_env(api_keys=None).api_keys is None
