# SPDX-License-Identifier: Apache-2.0
"""The sign-in kit against docs/contract/signin-vectors.json: every section, as its ``about`` explains it."""

import hashlib
import json
import pathlib

import pytest

from matura import InvalidToken, Verifier
from matura.signin import page, rules, session

VECTORS = json.loads((pathlib.Path(__file__).resolve().parents[3] / "docs/contract/signin-vectors.json")
                     .read_text(encoding="utf-8"))
#: The sections a test below reads; a new one in the file fails test_every_section_is_read.
READ = {"keys", "secrets_setting", "sealing", "opening", "splitting", "return_to", "app_url", "endpoints", "authorization",
        "organisation", "pending_signins", "cross_site", "navigation", "errors", "error_page", "callback_errors", "token_errors",
        "store", "logout_tokens"}


def each(section, *path):
    cases = VECTORS[section]
    for p in path:
        cases = cases[p]
    return pytest.mark.parametrize("v", cases, ids=lambda v: str(v.get("name", v.get("value", "")))[:40] or None)


def keys(use, *secrets):
    sessions, signins = session.read_secrets(",".join(secrets))
    return sessions if use == "session" else signins


def test_every_section_is_read():
    assert set(VECTORS["about"]) == READ


@each("keys")
def test_keys(v):
    for use in ("session", "signin"):
        (key,) = keys(use, v["secret"])
        assert (key.key.hex(), key.id) == (v[use]["key_hex"], v[use]["key_id"])


@each("secrets_setting")
def test_secrets_setting(v):
    if v["secrets"] is None:
        with pytest.raises(ValueError) as refused:
            session.read_secrets(v["value"])
        assert not v["value"] or v["value"] not in str(refused.value)
    else:
        assert len(session.read_secrets(v["value"])[0]) == v["secrets"]


@each("sealing")
def test_sealing(v):
    (key,) = keys(v["use"], v["secret"])
    assert key.seal(v["associated_data"], v["plaintext"], bytes.fromhex(v["nonce_hex"])) == v["value"]
    assert session.unseal([key], v["associated_data"], v["value"]) == (v["plaintext"], key)
    assert key.seal("x", "same") != key.seal("x", "same")  # a random nonce each time


def test_the_contents_are_written_as_the_vectors_have_them():
    for v in VECTORS["sealing"]:
        if v["use"] == "session":
            assert session.Contents.read(v["plaintext"]).text() == v["plaintext"]
        else:
            assert rules.compact(rules.read_pending(v["plaintext"])) == v["plaintext"]


@each("opening")
def test_opening(v):
    held = keys(v["use"], *v["secrets"])
    got = session.unseal(held, v["associated_data"], v["value"])
    assert (got is not None) == v["opens"]
    if got:
        assert got[0] == v["plaintext"]
        assert (got[1].id != held[0].id) == v["reseal"]


@pytest.mark.parametrize("v", VECTORS["splitting"]["split"], ids=lambda v: str(v["length"]))
def test_split(v):
    name, alphabet = VECTORS["splitting"]["name"], VECTORS["splitting"]["alphabet"]
    value = (alphabet * (v["length"] // len(alphabet) + 1))[:v["length"]]
    parts = session.split(name, value)
    if "error" in v:
        assert parts is None
        return
    assert {k: len(p) for k, p in parts.items()} == v["set"]
    assert [n for n in session.cookie_names(name) if n not in parts] == v["clear"]
    assert session.join(name, parts) == value


@each("splitting", "join")
def test_join(v):
    assert (session.join(VECTORS["splitting"]["name"], v["cookies"]) or None) == v["value"]


@pytest.mark.parametrize("v", VECTORS["splitting"]["cap"])
def test_cap(v):
    cookies = {name: "a" * n for name, n in v["lengths"].items()}
    assert bool(session.join(VECTORS["splitting"]["name"], cookies)) == v["read"]


@each("return_to")
def test_return_to(v):
    assert rules.is_local_path(v["value"]) == v["accepted"]


@each("app_url")
def test_app_url(v):
    if v["origin"] is None:
        with pytest.raises(ValueError):
            rules.app_origin(v["value"])
        return
    origin = rules.app_origin(v["value"])
    names = rules.CookieNames.of(origin)
    assert (origin, names.secure) == (v["origin"], v["secure"])
    assert {"session": names.session, "signin": names.signin, "retry": names.retry} == v["cookies"]


@each("endpoints")
def test_endpoints(v):
    realm = rules.RealmAddress(v["issuer"], v["internal_issuer"] or "")
    assert realm.discovery == v["discovery"]
    for c in v["cases"]:
        assert getattr(realm, "for_" + c["use"])(c["found"]) == c["address"]


@each("authorization")
def test_authorization(v):
    pending = rules.pending(v["state"], v["verifier"], "/", v["organisation"], v["step_up"], 0, VECTORS["now"])
    assert rules.authorization_parameters(v["client_id"], v["app_url"] + v["prefix"] + "/callback",
                                          pending) == v["parameters"]


@each("organisation")
def test_organisation(v):
    assert rules.names_organisation(v["value"]) == v["accepted"]


@each("pending_signins", "add")
def test_pending_add(v):
    after = rules.add_pending(rules.read_pending(v["before"]), v["new"], v["now"])
    assert rules.compact(after) == v["after"]


@each("pending_signins", "take")
def test_pending_take(v):
    found, after = rules.take_pending(rules.read_pending(v["before"]), v["state"], v["now"])
    assert found == v["found"]
    assert (rules.compact(after) if after["p"] else None) == v["after"]


@pytest.mark.parametrize("v", VECTORS["cross_site"])
def test_cross_site(v):
    headers = {k.lower(): x for k, x in v["headers"].items()}
    assert rules.same_site(v["app_url"], headers) == v["accepted"]


@pytest.mark.parametrize("v", VECTORS["navigation"])
def test_navigation(v):
    headers = {k.lower(): x for k, x in v["headers"].items()}
    assert rules.is_navigation(v["method"], headers) == v["navigation"]
    assert rules.wants_page(v["method"], headers) == v["page"]


def test_errors():
    assert rules.ERRORS == {v["code"]: (v["status"], v["text"]) for v in VECTORS["errors"]}


def test_error_page():
    assert page.HEADERS == VECTORS["error_page"]["headers"]
    assert {v["code"] for v in VECTORS["error_page"]["cases"]} == set(rules.ERRORS)
    for v in VECTORS["error_page"]["cases"]:
        assert page.error_page(v["code"], v["prefix"], v["portal_url"]) == v["html"]


@pytest.mark.parametrize("v", VECTORS["callback_errors"])
def test_callback_errors(v):
    assert rules.callback_outcome(v["error"], v["error_description"], False) == v["first"]
    assert rules.callback_outcome(v["error"], v["error_description"], True) == v["second"]


@pytest.mark.parametrize("v", VECTORS["token_errors"])
def test_token_errors(v):
    body = (v["body"] or "").encode()
    assert rules.exchange_outcome(v["status"], body, False) == v["code_first"]
    assert rules.exchange_outcome(v["status"], body, True) == v["code_second"]
    assert rules.refresh_outcome(v["status"], body) == v["refresh"]


def test_store():
    v = VECTORS["store"]
    assert session.store_cookie(v["id"], v["half"]) == v["cookie"]
    assert session.read_store_cookie(v["cookie"]) == (v["id"], v["half"])
    assert hashlib.sha256(v["half"].encode()).hexdigest() == session.hashed(v["half"]) == v["h"]
    assert session.store_data(v["id"]) == v["associated_data"]
    for other in ("v1.s." + v["id"], v["cookie"] + ".x", "v1.s.../../x." + v["half"], "v1.6f918e8a.abc", ""):
        assert session.read_store_cookie(other) is None


@each("logout_tokens", "cases")
def test_logout_tokens(v):
    t = VECTORS["logout_tokens"]
    verifier = Verifier(t["issuer"], t["client_id"], jwks=t["jwks"])
    if v["valid"]:
        assert rules.logout_sid(verifier, v["token"], t["now"]) == v["sid"]
    else:
        with pytest.raises(InvalidToken):
            rules.logout_sid(verifier, v["token"], t["now"])
