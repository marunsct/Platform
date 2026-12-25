# SPDX-License-Identifier: Apache-2.0
"""Write docs/contract/signin-vectors.json: the sign-in kit's test vectors (contract §13), read by every SDK's tests.

    python3 scripts/gen_signin_vectors.py            write the file
    python3 scripts/gen_signin_vectors.py --check    exit 1 when the file is not what this script writes

Needs `cryptography`. Every run writes the same bytes: nonces are fixed, and the logout tokens are signed with a key
derived from a phrase below, which signs nothing else. This is an implementation of its own, not a caller of an SDK.
"""

from __future__ import annotations

import base64
import hashlib
import hmac
import html
import json
import pathlib
import sys

from cryptography.hazmat.primitives import hashes
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.hazmat.primitives.asymmetric.utils import decode_dss_signature
from cryptography.hazmat.primitives.ciphers.aead import AESGCM

FILE = pathlib.Path(__file__).resolve().parents[1] / "docs" / "contract" / "signin-vectors.json"
NOW = 1792140360  # 2026-10-17T09:26:00Z
ISSUER = "https://id.example.com/realms/matura"
APP = "https://notes.example.com"
CLIENT = "notes"
T1, T2 = "0192b7a4-6000-7000-8000-000000000001", "0192b7a4-6000-7000-8000-000000000002"
U1 = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d11"
SESSION_INFO, SIGNIN_INFO = "matura-session-v1", "matura-signin-v1"
PART, PARTS, CAP = 3800, 3, 12000
ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"


def b64(raw: bytes) -> str:
    return base64.urlsafe_b64encode(raw).decode().rstrip("=")


def compact(value: object) -> str:
    return json.dumps(value, separators=(",", ":"), ensure_ascii=False)


def fixed(label: str, n: int) -> bytes:
    """n bytes that look random and are the same in every run."""
    out, i = b"", 0
    while len(out) < n:
        out, i = out + hashlib.sha256(f"matura signin vectors: {label}: {i}".encode()).digest(), i + 1
    return out[:n]


# --- the kit's cryptography (contract §13.3) ---

SECRETS = {
    "first": base64.b64encode(fixed("secret one", 32)).decode(),
    "second": b64(fixed("secret two", 32)),  # base64url without padding is accepted too
    "long": base64.b64encode(fixed("secret three", 48)).decode(),
}


def secret_bytes(text: str) -> bytes:
    text = text.strip().rstrip("=").replace("-", "+").replace("_", "/")
    return base64.b64decode(text + "=" * (-len(text) % 4), validate=True)


def derive(secret: str, info: str) -> bytes:
    """HKDF-SHA-256 (RFC 5869), empty salt, 32 bytes: one block."""
    prk = hmac.new(b"\0" * 32, secret_bytes(secret), hashlib.sha256).digest()
    return hmac.new(prk, info.encode() + b"\x01", hashlib.sha256).digest()


def key_id(key: bytes) -> str:
    return hashlib.sha256(key).hexdigest()[:8]


def seal(secret: str, info: str, aad: str, nonce: bytes, plaintext: str) -> str:
    key = derive(secret, info)
    return f"v1.{key_id(key)}.{b64(nonce + AESGCM(key).encrypt(nonce, plaintext.encode(), aad.encode()))}"


def sealed_length(plaintext: str) -> int:
    n = 12 + len(plaintext.encode()) + 16
    return 12 + (n * 4 + 2) // 3


# --- sections ---

def keys() -> list[dict]:
    out = []
    for name, secret in SECRETS.items():
        row = {"name": name, "secret": secret, "secret_hex": secret_bytes(secret).hex()}
        for use, info in (("session", SESSION_INFO), ("signin", SIGNIN_INFO)):
            key = derive(secret, info)
            row[use] = {"info": info, "key_hex": key.hex(), "key_id": key_id(key)}
        out.append(row)
    return out


def secrets_setting() -> list[dict]:
    short = base64.b64encode(fixed("short", 31)).decode()
    return [
        {"name": "one", "value": SECRETS["first"], "secrets": 1},
        {"name": "two, the first seals", "value": f"{SECRETS['first']},{SECRETS['second']}", "secrets": 2},
        {"name": "spaces around the comma", "value": f"{SECRETS['first']} , {SECRETS['second']}", "secrets": 2},
        {"name": "empty", "value": "", "secrets": None},
        {"name": "31 bytes", "value": short, "secrets": None},
        {"name": "one of two is too short", "value": f"{SECRETS['first']},{short}", "secrets": None},
        {"name": "an empty entry", "value": f"{SECRETS['first']},", "secrets": None},
        {"name": "not base64", "value": "change-me! change-me! change-me! change-me! change-me!", "secrets": None},
    ]


SESSION = {"v": 1, "id": b64(fixed("session id", 16)), "iat": NOW - 600, "end": NOW - 600 + 43200, "exp": NOW + 240,
           "at": "header.claims.signature", "rt": "the-refresh-token", "rexp": NOW + 1800, "sid": "keycloak-session-1"}
STATES = [b64(fixed(f"state {i}", 32)) for i in range(5)]
VERIFIERS = [b64(fixed(f"verifier {i}", 48)) for i in range(5)]


def pending(i: int, age: int, return_to: str = "/", organisation: str = "", step_up: bool = False, tries: int = 0) -> dict:
    return {"s": STATES[i], "c": VERIFIERS[i], "r": return_to, "o": organisation, "u": step_up, "n": tries, "t": NOW - age}


def sealing() -> list[dict]:
    host, dev = "__Host-matura", "matura_8000"
    rows = [
        ("a session on https", "first", "session", host, compact(SESSION)),
        ("a session on http://localhost:8000", "first", "session", dev, compact(SESSION)),
        ("a session under the second secret", "second", "session", host, compact(SESSION)),
        ("a session under the long secret", "long", "session", host, compact(SESSION)),
        ("a pending sign-in", "first", "signin", "__Host-matura_signin",
         compact({"v": 1, "p": [pending(0, 5, "/notes?q=a&b=%C3%A9", "acme")]})),
        ("text outside ASCII is UTF-8", "first", "session", host, compact({**SESSION, "sid": "séance-✓"})),
        ("a session's record in a store", "first", "session", f"matura-store:{SESSION['id']}",
         compact({**SESSION, "h": hashlib.sha256(b64(fixed("cookie half", 32)).encode()).hexdigest()})),
    ]
    out = []
    for i, (name, secret, use, aad, plaintext) in enumerate(rows):
        nonce = fixed(f"nonce {i}", 12)
        info = SESSION_INFO if use == "session" else SIGNIN_INFO
        out.append({"name": name, "secret": SECRETS[secret], "use": use, "associated_data": aad,
                    "nonce_hex": nonce.hex(), "plaintext": plaintext,
                    "value": seal(SECRETS[secret], info, aad, nonce, plaintext)})
    return out


def opening() -> list[dict]:
    host, text = "__Host-matura", compact(SESSION)
    one, two = SECRETS["first"], SECRETS["second"]
    good = seal(one, SESSION_INFO, host, fixed("open 1", 12), text)
    old = seal(two, SESSION_INFO, host, fixed("open 2", 12), text)
    kid, body = good.split(".")[1:]
    middle = len(body) // 2
    changed = body[:middle] + ("A" if body[middle] != "A" else "B") + body[middle + 1:]
    rows: list[tuple[str, list[str], str, str, bool | None]] = [
        # the last column: None does not open; else whether the next change of the session seals it under another key
        ("the only secret", [one], host, good, False),
        ("the first of two secrets", [one, two], host, good, False),
        ("the second of two secrets: opens, and is sealed again with the first", [one, two], host, old, True),
        ("a secret taken off the list", [one], host, old, None),
        ("an unknown key id", [one], host, f"v1.00000000.{body}", None),
        ("another key's id on this value", [one, two], host, f"v1.{old.split('.')[1]}.{body}", None),
        ("one changed character", [one], host, f"v1.{kid}.{changed}", None),
        ("cut short", [one], host, good[:-40], None),
        ("cut to less than a nonce and a tag", [one], host, f"v1.{kid}.{body[:20]}", None),
        ("nothing after the key id", [one], host, f"v1.{kid}.", None),
        ("another version", [one], host, "v2" + good[2:], None),
        ("another cookie's name", [one], "matura_8000", good, None),
        ("a pending sign-in's value as a session", [one], host,
         seal(one, SIGNIN_INFO, host, fixed("open 3", 12), text), None),
        ("a store's cookie", [one], host, f"v1.s.{SESSION['id']}.{b64(fixed('cookie half', 32))}", None),
        ("not base64url", [one], host, f"v1.{kid}.****", None),
        ("empty", [one], host, "", None),
    ]
    return [{"name": name, "use": "session", "secrets": secrets, "associated_data": aad, "value": value,
             "opens": again is not None, "plaintext": text if again is not None else None, "reseal": bool(again)}
            for name, secrets, aad, value, again in rows]


def splitting() -> dict:
    name = "__Host-matura"
    every = [name, *(f"{name}.{i}" for i in range(PARTS))]
    split = []
    for length in (1, 3799, 3800, 3801, 7600, 7601, 11400, 11401):
        if length <= PART:
            sizes = {name: length}
        elif length <= PART * PARTS:
            sizes = {f"{name}.{i}": min(PART, length - i * PART) for i in range((length + PART - 1) // PART)}
        else:
            split.append({"length": length, "error": "session_too_large"})
            continue
        split.append({"length": length, "set": sizes, "clear": [n for n in every if n not in sizes]})
    join = [
        {"name": "one cookie", "cookies": {name: "abc"}, "value": "abc"},
        {"name": "two parts", "cookies": {f"{name}.0": "abc", f"{name}.1": "de"}, "value": "abcde"},
        {"name": "parts in any order", "cookies": {f"{name}.2": "f", f"{name}.0": "abc", f"{name}.1": "de"}, "value": "abcdef"},
        {"name": "the bare name wins over left-over parts", "cookies": {name: "abc", f"{name}.0": "old"}, "value": "abc"},
        {"name": "a part is missing: what comes before it", "cookies": {f"{name}.0": "abc", f"{name}.2": "f"}, "value": "abc"},
        {"name": "the first part is missing", "cookies": {f"{name}.1": "de"}, "value": None},
        {"name": "a fourth part is not read", "cookies": {f"{name}.0": "a", f"{name}.1": "b", f"{name}.2": "c", f"{name}.3": "d"},
         "value": "abc"},
        {"name": "another cookie", "cookies": {"matura": "abc"}, "value": None},
    ]
    cap = [{"lengths": {name: CAP}, "read": True}, {"lengths": {name: CAP + 1}, "read": False},
           {"lengths": {f"{name}.0": 5000, f"{name}.1": 5000, f"{name}.2": 2000}, "read": True},
           {"lengths": {f"{name}.0": 5000, f"{name}.1": 5000, f"{name}.2": 2001}, "read": False}]
    return {"name": name, "alphabet": ALPHABET, "split": split, "join": join, "cap": cap}


def return_to() -> list[dict]:
    yes = ["/", "/ok", "/ok?x=1", "/ok?x=1&y=%2F%2Fother.example", "/a//b", "/notes/1#top", "/ok?next=https://other.example/",
           "/%C3%A9t%C3%A9", "/%5Cother.example", "/%2F/other.example", "/.//other.example", "/@other.example", "/:80",
           '/ok?q="x"', "/" + "a" * 1999]
    no = ["", "//", "//other.example", "///other.example", "//other.example/ok", "/\\other.example", "/\\/other.example",
          "\\\\other.example", "https://other.example", "https:other.example", "HTTPS://other.example/ok", "javascript:alert(1)",
          "data:text/html,x", "ok", "?x=1", "#top", " /ok", "/ok\n", "/ok\r\nSet-Cookie: a=b", "/\t/other.example", "/\n/other.example",
          "/ok\x00", "/ok\x7f", "/a b", "/été", "/ok\u2028", "@other.example", "/" + "a" * 2000]
    return [{"value": v, "accepted": True} for v in yes] + [{"value": v, "accepted": False} for v in no]


def app_url() -> list[dict]:
    def names(prefix: str, suffix: str) -> dict:
        return {k: f"{prefix}{base}{suffix}" for k, base in
                (("session", "matura"), ("signin", "matura_signin"), ("retry", "matura_retry"))}

    rows = [
        ("https://notes.example.com", "https://notes.example.com", None),
        ("https://notes.example.com/", "https://notes.example.com", None),
        ("https://notes.example.com:8443", "https://notes.example.com:8443", None),
        ("https://notes.example.com:443", "https://notes.example.com", None),
        ("https://localhost:8000", "https://localhost:8000", None),
        ("http://localhost:8000", "http://localhost:8000", 8000),
        ("http://localhost", "http://localhost", 80),
        ("http://localhost:80", "http://localhost", 80),
        ("http://127.0.0.1:8000/", "http://127.0.0.1:8000", 8000),
        ("http://[::1]:8000", "http://[::1]:8000", 8000),
        ("http://notes.localhost:8000", "http://notes.localhost:8000", 8000),
    ]
    out = [{"value": v, "origin": origin, "secure": port is None,
            "cookies": names("__Host-", "") if port is None else names("", f"_{port}")} for v, origin, port in rows]
    for bad in ("", "notes.example.com", "http://notes.example.com", "http://localhost.example.com", "http://10.0.0.5:8000",
                "http://127.0.0.1.example.com", "ftp://localhost", "https://notes.example.com/app", "https://notes.example.com/?x=1",
                "https://notes.example.com/#x", "https://user@notes.example.com", "https://"):
        out.append({"value": bad, "origin": None})
    return out


def endpoints() -> list[dict]:
    inside = "http://keycloak:8080/realms/matura"
    path = "/protocol/openid-connect"
    return [
        {"name": "no internal address", "issuer": ISSUER, "internal_issuer": None,
         "discovery": f"{ISSUER}/.well-known/openid-configuration",
         "cases": [{"found": f"{ISSUER}{path}/token", "use": "backend", "address": f"{ISSUER}{path}/token"},
                   {"found": f"{ISSUER}{path}/auth", "use": "browser", "address": f"{ISSUER}{path}/auth"}]},
        {"name": "an internal address", "issuer": ISSUER, "internal_issuer": inside,
         "discovery": f"{inside}/.well-known/openid-configuration",
         "cases": [
             {"found": f"{ISSUER}{path}/token", "use": "backend", "address": f"{inside}{path}/token"},
             {"found": f"{inside}{path}/token", "use": "backend", "address": f"{inside}{path}/token"},
             {"found": f"{ISSUER}{path}/auth", "use": "browser", "address": f"{ISSUER}{path}/auth"},
             {"found": f"{inside}{path}/logout", "use": "browser", "address": f"{ISSUER}{path}/logout"},
             {"found": f"{ISSUER}-two{path}/token", "use": "backend", "address": f"{ISSUER}-two{path}/token"}]},
    ]


def authorization() -> list[dict]:
    def case(name: str, i: int, organisation: str, step_up: bool) -> dict:
        params = {"response_type": "code", "client_id": CLIENT, "redirect_uri": f"{APP}/auth/callback", "scope": "openid",
                  "state": STATES[i], "code_challenge": b64(hashlib.sha256(VERIFIERS[i].encode()).digest()),
                  "code_challenge_method": "S256"}
        if organisation:
            params["matura_tenant"] = organisation
        if step_up:
            params["acr_values"] = "2"
        return {"name": name, "client_id": CLIENT, "app_url": APP, "prefix": "/auth", "state": STATES[i],
                "verifier": VERIFIERS[i], "organisation": organisation, "step_up": step_up, "parameters": params}

    return [case("plain", 0, "", False), case("an organisation", 1, "acme", False),
            case("Matura's page", 2, "@choose", False), case("step-up in an organisation", 3, T1, True)]


def organisation() -> list[dict]:
    yes = ["acme", "a", "acme-2", "0", T1, "@choose", "@last", "a" * 63]
    no = ["", "Acme", "a" * 64, "acme corp", "acme/../x", "@other", "@", "été", "acme\n", "a.b", "<b>"]
    return [{"value": v, "accepted": True} for v in yes] + [{"value": v, "accepted": False} for v in no]


def pending_signins() -> dict:
    def contents(*entries: dict) -> str:
        return compact({"v": 1, "p": list(entries)})

    long = "/" + "a" * 1999
    add = []
    for name, before, new in (
        ("the first", None, pending(0, 0)),
        ("a third", contents(pending(0, 60), pending(1, 30)), pending(2, 0, "/notes", "acme")),
        ("a fourth drops the oldest", contents(pending(0, 60), pending(1, 30), pending(2, 5)), pending(3, 0)),
        ("one older than 600 seconds is dropped", contents(pending(0, 601), pending(1, 600)), pending(2, 0)),
        ("the oldest are dropped until the sealed value has at most 3800 characters",
         contents(pending(0, 60, long), pending(1, 30, "/b")), pending(2, 0, long)),
    ):
        kept = json.loads(before)["p"] if before else []
        entries = [p for p in kept if NOW - p["t"] <= 600] + [new]
        entries = entries[-3:]
        while len(entries) > 1 and sealed_length(contents(*entries)) > PART:
            entries.pop(0)
        after = contents(*entries)
        assert sealed_length(after) <= PART
        add.append({"name": name, "now": NOW, "before": before, "new": new, "after": after})
    three = [pending(0, 60, "/a"), pending(1, 30, "/b", "acme", True), pending(2, 5, "/c")]
    take = [
        {"name": "the middle one", "now": NOW, "before": contents(*three), "state": STATES[1], "found": three[1],
         "after": contents(three[0], three[2])},
        {"name": "the last one left: the cookie is cleared", "now": NOW, "before": contents(three[0]), "state": STATES[0],
         "found": three[0], "after": None},
        {"name": "an unknown state", "now": NOW, "before": contents(*three), "state": STATES[4], "found": None,
         "after": contents(*three)},
        {"name": "an empty state", "now": NOW, "before": contents(*three), "state": "", "found": None, "after": contents(*three)},
        {"name": "601 seconds old", "now": NOW, "before": contents(pending(0, 601), three[2]), "state": STATES[0], "found": None,
         "after": contents(three[2])},
        {"name": "no cookie", "now": NOW, "before": None, "state": STATES[0], "found": None, "after": None},
    ]
    return {"add": add, "take": take}


def cross_site() -> list[dict]:
    rows = [
        ({"Origin": APP}, True), ({"Origin": APP, "Sec-Fetch-Site": "same-origin"}, True),
        ({"Sec-Fetch-Site": "same-origin"}, True),
        # a page with the referrer policy "no-referrer" sends Origin: null with its own forms
        ({"Origin": "null", "Sec-Fetch-Site": "same-origin"}, True),
        ({}, False), ({"Origin": "null"}, False), ({"Origin": "null", "Sec-Fetch-Site": "cross-site"}, False),
        ({"Sec-Fetch-Site": "same-site"}, False), ({"Sec-Fetch-Site": "cross-site"}, False), ({"Sec-Fetch-Site": "none"}, False),
        ({"Origin": "https://other.example"}, False),
        ({"Origin": "https://other.example", "Sec-Fetch-Site": "same-origin"}, False),
        ({"Origin": "https://sub.notes.example.com", "Sec-Fetch-Site": "same-site"}, False),
        ({"Origin": "http://notes.example.com"}, False), ({"Origin": "https://notes.example.com:8443"}, False),
        ({"Origin": "https://notes.example.com.other.example"}, False),
        ({"Referer": f"{APP}/notes"}, False),
    ]
    return [{"app_url": APP, "headers": h, "accepted": ok} for h, ok in rows]


def navigation() -> list[dict]:
    html = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
    rows = [
        ("GET", {"Accept": html, "Sec-Fetch-Mode": "navigate"}, True), ("GET", {"Accept": html}, True),
        ("GET", {"Accept": "Text/HTML"}, True), ("GET", {"Accept": html, "Sec-Fetch-Mode": "cors"}, False),
        ("GET", {"Accept": html, "Sec-Fetch-Mode": "same-origin"}, False), ("GET", {"Accept": "*/*"}, False),
        ("GET", {"Accept": "application/json"}, False), ("GET", {}, False),
        ("GET", {"Accept": "*/*", "Sec-Fetch-Mode": "navigate"}, False), ("HEAD", {"Accept": html}, False),
        ("POST", {"Accept": html, "Sec-Fetch-Mode": "navigate"}, False),
    ]
    return [{"method": m, "headers": h, "navigation": n, "page": n or m == "POST"} for m, h, n in rows]


def errors() -> list[dict]:
    rows = [
        ("state", 400, "This sign-in was started somewhere else or took too long. Start again."),
        ("not_a_member", 403, "You are not a member of this organisation."),
        ("app_not_enabled", 403, "This organisation does not use this app."),
        ("tenant_suspended", 403, "This organisation is suspended."),
        ("tenant_pending_deletion", 403, "This organisation is being deleted."),
        ("no_organisation", 403, "You do not belong to an organisation yet."),
        ("access_denied", 403, "Sign-in was refused."),
        ("step_up_failed", 403, "This needs your second factor, and the sign-in did not include it."),
        ("forbidden", 403, "You do not have the permission this needs. Ask an administrator of your organisation."),
        ("sign_in_failed", 500, "Sign-in did not work. Try again."),
        ("session_too_large", 500, "This sign-in is too large for a cookie. Give the sign-in kit a session store."),
        ("unavailable", 503, "Sign-in is not available right now. Try again in a moment."),
    ]
    return [{"code": c, "status": s, "text": t} for c, s, t in rows]


STYLE = (
    ":root{color-scheme:light dark}"
    "body{margin:0;font:1rem/1.5 system-ui,sans-serif;color:#1b1d21;background:#fff}"
    "main{max-width:30rem;margin:0 auto;padding:15vh 1.25rem 2rem}"
    "h1{margin:0 0 .5rem;font-size:1.5rem;line-height:1.25}"
    "p{margin:0 0 1rem}"
    "ul{margin:0;padding:0;list-style:none}"
    "a{display:inline-block;padding:.625rem 0;color:#0b57d0}"
    "@media(prefers-color-scheme:dark){body{color:#e6e8eb;background:#17181b}a{color:#a8c7fa}}"
)


def error_page() -> dict:
    """The kits' own page for a refusal, byte for byte."""
    sign_in, choose, portal, back = "Sign in again", "Choose another organisation", "Open the portal", "Back to the app"
    links = {
        "state": [sign_in], "not_a_member": [choose], "app_not_enabled": [choose], "tenant_suspended": [choose],
        "tenant_pending_deletion": [choose], "no_organisation": [portal, sign_in], "access_denied": [sign_in, choose],
        "step_up_failed": [sign_in], "forbidden": [choose, sign_in], "sign_in_failed": [sign_in],
        "session_too_large": [choose], "unavailable": [sign_in],
    }

    def case(row: dict, prefix: str = "/auth", portal_url: str | None = None) -> dict:
        to = {sign_in: f"{prefix}/sign-in", choose: f"{prefix}/sign-in?organisation=%40choose", portal: portal_url, back: "/"}
        heading = "No access" if row["status"] == 403 else "Sign-in failed"
        listed = "".join(f'<li><a href="{html.escape(to[name])}">{name}</a></li>\n'
                         for name in [*links[row["code"]], back] if to[name])
        return {"code": row["code"], "prefix": prefix, "portal_url": portal_url, "html": (
            '<!doctype html>\n<html lang="en">\n<head>\n<meta charset="utf-8">\n'
            '<meta name="viewport" content="width=device-width, initial-scale=1">\n'
            f"<title>{heading}</title>\n<style>{STYLE}</style>\n</head>\n<body>\n<main>\n<h1>{heading}</h1>\n"
            f"<p>{html.escape(row['text'])}</p>\n<ul>\n{listed}</ul>\n</main>\n</body>\n</html>\n")}

    rows = {row["code"]: row for row in errors()}
    digest = base64.b64encode(hashlib.sha256(STYLE.encode()).digest()).decode()
    return {
        "headers": {
            "Content-Type": "text/html; charset=utf-8",
            "Content-Security-Policy": f"default-src 'none'; style-src 'sha256-{digest}'; base-uri 'none'; form-action 'none'; "
                                       "frame-ancestors 'none'",
            "X-Frame-Options": "DENY",
            "Referrer-Policy": "no-referrer",  # the address of a callback holds a code
        },
        "cases": [case(row) for row in rows.values()] + [
            case(rows["no_organisation"], portal_url="https://id.example.com/portal/?a=1&b=2"),
            case(rows["forbidden"], prefix="/account/matura"),
        ],
    }


REFUSALS = ["not_a_member", "app_not_enabled", "tenant_suspended", "tenant_pending_deletion"]


def callback_errors() -> list[dict]:
    """The authorisation answer's error, and what the callback does the first time and after its own second attempt."""
    rows = [("access_denied", r, r, r) for r in REFUSALS] + [
        ("access_denied", "mfa_required", "again_with_step_up", "step_up_failed"),
        ("access_denied", "session_expired", "again", "access_denied"),
        ("access_denied", None, "access_denied", "access_denied"),
        ("access_denied", "<script>alert(1)</script>", "access_denied", "access_denied"),
        ("temporarily_unavailable", "authentication_expired", "unavailable", "unavailable"),
        ("server_error", None, "unavailable", "unavailable"),
        ("login_required", None, "sign_in_failed", "sign_in_failed"),
        ("interaction_required", None, "sign_in_failed", "sign_in_failed"),
        ("invalid_request", "not_a_member", "sign_in_failed", "sign_in_failed"),
    ]
    return [{"error": e, "error_description": d, "first": a, "second": b} for e, d, a, b in rows]


def token_errors() -> list[dict]:
    """The token endpoint's answer: what it means, for a code exchange (as in callback_errors) and for a refresh."""
    def row(status: int | None, body: object, code: str, second: str, refresh: str) -> dict:
        text = body if isinstance(body, str) or body is None else compact(body)
        return {"status": status, "body": text, "code_first": code, "code_second": second, "refresh": refresh}

    def denied(description: str) -> dict:
        return {"error": "access_denied", "error_description": description}

    return [row(403, denied(r), r, r, r) for r in REFUSALS] + [
        row(400, denied("not_a_member"), "not_a_member", "not_a_member", "not_a_member"),
        row(403, denied("mfa_required"), "again_with_step_up", "step_up_failed", "step_up_required"),
        row(403, denied("session_expired"), "again", "access_denied", "session_expired"),
        row(403, denied("something new"), "access_denied", "access_denied", "access_denied"),
        row(400, {"error": "invalid_grant", "error_description": "Token is not active"}, "sign_in_failed", "sign_in_failed", "spent"),
        row(400, {"error": "invalid_grant", "error_description": "not_a_member"}, "sign_in_failed", "sign_in_failed", "spent"),
        # the app's own settings are wrong: the session is kept, and the log says it
        row(401, {"error": "invalid_client"}, "sign_in_failed", "sign_in_failed", "unavailable"),
        row(400, {"error": "unauthorized_client"}, "sign_in_failed", "sign_in_failed", "unavailable"),
        row(404, "<html>not found</html>", "sign_in_failed", "sign_in_failed", "unavailable"),
        row(503, {"error": "temporarily_unavailable", "error_description": "matura_unavailable"}, "unavailable", "unavailable",
            "unavailable"),
        row(429, "", "unavailable", "unavailable", "unavailable"),
        row(502, "<html>bad gateway</html>", "unavailable", "unavailable", "unavailable"),
        row(500, denied("not_a_member"), "unavailable", "unavailable", "unavailable"),
        row(None, None, "unavailable", "unavailable", "unavailable"),
    ]


def logout_tokens() -> dict:
    order = 0xFFFFFFFF00000000FFFFFFFFFFFFFFFFBCE6FAADA7179E84F3B9CAC2FC632551

    def key(label: str) -> ec.EllipticCurvePrivateKey:
        return ec.derive_private_key(int.from_bytes(fixed(label, 32), "big") % (order - 1) + 1, ec.SECP256R1())

    good, stranger = key("logout key"), key("logout stranger")
    pub = good.public_key().public_numbers()
    jwk = {"kty": "EC", "crv": "P-256", "kid": "signin-key-1", "use": "sig", "alg": "ES256",
           "x": b64(pub.x.to_bytes(32, "big")), "y": b64(pub.y.to_bytes(32, "big"))}

    def sign(claims: dict, k: ec.EllipticCurvePrivateKey = good, typ: str | None = "logout+jwt", alg: str = "ES256") -> str:
        header = {"alg": alg, "kid": "signin-key-1"} | ({"typ": typ} if typ else {})
        data = f"{b64(compact(header).encode())}.{b64(compact(claims).encode())}"
        if alg == "none":
            return data + "."
        r, s = decode_dss_signature(k.sign(data.encode(), ec.ECDSA(hashes.SHA256(), deterministic_signing=True)))
        return f"{data}.{b64(r.to_bytes(32, 'big') + s.to_bytes(32, 'big'))}"

    event = "http://schemas.openid.net/event/backchannel-logout"
    base = {"typ": "Logout", "iss": ISSUER, "aud": CLIENT, "sub": U1, "iat": NOW - 1, "exp": NOW + 119, "jti": "logout-1",
            "sid": "keycloak-session-1", "events": {event: {}}}

    def less(*names: str) -> dict:
        return {k: v for k, v in base.items() if k not in names}

    rows = [
        ("valid", sign(base), True), ("a header of typ JWT", sign(base, typ="JWT"), True),
        ("no header typ", sign(base, typ=None), True), ("no typ claim", sign(less("typ")), True),
        ("no exp, issued just now", sign(less("exp")), True), ("aud is a list", sign({**base, "aud": [CLIENT, "other"]}), True),
        ("no sub", sign(less("sub")), True),
        ("no sid", sign(less("sid")), False), ("an empty sid", sign({**base, "sid": ""}), False),
        ("no exp, issued 331 seconds ago", sign({**less("exp"), "iat": NOW - 331}), False),
        ("no iat", sign(less("iat")), False), ("issued 60 seconds ahead", sign({**base, "iat": NOW + 60}), False),
        ("expired", sign({**base, "iat": NOW - 200, "exp": NOW - 60}), False),
        ("another audience", sign({**base, "aud": "billing"}), False),
        ("another issuer", sign({**base, "iss": "https://id.other.example/realms/matura"}), False),
        ("no events", sign(less("events")), False), ("another event", sign({**base, "events": {"https://other.example/event": {}}}), False),
        ("events is not an object", sign({**base, "events": event}), False),
        ("a nonce", sign({**base, "nonce": "n-1"}), False),
        ("an access token", sign({**less("events"), "typ": "Bearer"}, typ="JWT"), False),
        ("an access token with the event", sign({**base, "typ": "Bearer"}, typ="JWT"), False),
        ("an ID token with the event", sign({**base, "typ": "ID"}, typ="JWT"), False),
        ("an at+jwt header", sign(base, typ="at+jwt"), False),
        ("signed by an unknown key", sign(base, k=stranger), False), ("alg none", sign(base, alg="none"), False),
        ("not a token", "logout", False),
    ]
    return {"issuer": ISSUER, "client_id": CLIENT, "now": NOW, "jwks": {"keys": [jwk]},
            "cases": [{"name": n, "token": t, "valid": ok, "sid": "keycloak-session-1" if ok else None} for n, t, ok in rows]}


def store() -> dict:
    half = b64(fixed("cookie half", 32))
    return {"id": SESSION["id"], "half": half, "cookie": f"v1.s.{SESSION['id']}.{half}",
            "h": hashlib.sha256(half.encode()).hexdigest(), "associated_data": f"matura-store:{SESSION['id']}"}


def build() -> str:
    doc = {
        "description": "Test vectors of the sign-in kit (contract §13), written by scripts/gen_signin_vectors.py. The meaning "
                       "of each section is in 'about'. Every secret and key here was made for this file.",
        "contract": "matura.signin.v1",
        "about": {
            "keys": "Both keys and key ids of each secret (§13.3).",
            "secrets_setting": "Values of session_secret; 'secrets' is how many it holds, null: the kit refuses to start.",
            "sealing": "Sealing 'plaintext' with this nonce gives exactly 'value'. 'use' names the key.",
            "opening": "What opens with these secrets, tried by key id; 'reseal': the next change of the session is sealed under "
                       "another key id.",
            "splitting": "split: a value of 'length' characters (the alphabet repeated) becomes these cookies, given as lengths; "
                         "'clear' are the names to clear when the request carried all four. join: the value read from the "
                         "request's cookies. cap: lengths of the session cookies of a request, and whether they are read at all.",
            "return_to": "Accepted as it is, or replaced by after_sign_in.",
            "app_url": "origin null: the kit refuses to start. 'secure': the cookies carry Secure. All have Path=/.",
            "endpoints": "The address used for an address found in discovery.",
            "authorization": "The authorisation request's parameters: these and no others.",
            "organisation": "Values of 'organisation' at /sign-in and /switch; another one is answered as not_a_member.",
            "pending_signins": "The contents of the pending sign-ins' cookie before and after. add: at /sign-in. take: at /callback.",
            "cross_site": "Whether a request that changes something is accepted, by its headers.",
            "navigation": "'navigation': whether require redirects. 'page': whether a refusal is a page (else JSON); for POST, at "
                          "/switch and /sign-out.",
            "errors": "Status and default text of the error page, by code.",
            "error_page": "The kits' own page for each code, and its headers. 'portal_url' null: not known.",
            "callback_errors": "The outcome of error=… at /callback. 'again' and 'again_with_step_up' start one more "
                               "authorisation request at once; 'second' is the outcome when the pending sign-in was that one (n = 1).",
            "token_errors": "The outcome of a refused token request (status null: no answer). 'spent': the refresh token is not "
                            "accepted (§13.4).",
            "store": "The cookie and the record's fields when the kit has a store; the sealed record is in 'sealing'.",
            "logout_tokens": "Back-channel logout tokens to verify with 'now', 30 seconds of leeway; 'sid' names the sessions to end.",
        },
        "now": NOW, "keys": keys(), "secrets_setting": secrets_setting(), "sealing": sealing(), "opening": opening(),
        "splitting": splitting(), "return_to": return_to(), "app_url": app_url(), "endpoints": endpoints(),
        "authorization": authorization(), "organisation": organisation(), "pending_signins": pending_signins(),
        "cross_site": cross_site(), "navigation": navigation(), "errors": errors(), "error_page": error_page(),
        "callback_errors": callback_errors(), "token_errors": token_errors(), "store": store(), "logout_tokens": logout_tokens(),
    }
    return json.dumps(doc, indent=1, ensure_ascii=True) + "\n"


def main() -> int:
    text = build()
    if "--check" in sys.argv[1:]:
        if FILE.exists() and FILE.read_text(encoding="utf-8") == text:
            return 0
        print(f"{FILE} is not what this script writes: run python3 scripts/gen_signin_vectors.py", file=sys.stderr)
        return 1
    FILE.write_text(text, encoding="utf-8")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
