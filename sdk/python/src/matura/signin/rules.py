# SPDX-License-Identifier: Apache-2.0
"""The rules of the sign-in kit that need no request and no network (contract §13): what is accepted, what is sent, and
what an answer of the realm means. ``docs/contract/signin-vectors.json`` tests each of them."""

from __future__ import annotations

import base64
import hashlib
import hmac
import json
import re
from collections.abc import Mapping
from dataclasses import dataclass
from typing import Any

import jwt

from ..tokens import ALGORITHMS, InvalidToken, Verifier

#: The error page's status and text, by code.
ERRORS: dict[str, tuple[int, str]] = {
    "state": (400, "This sign-in was started somewhere else or took too long. Start again."),
    "not_a_member": (403, "You are not a member of this organisation."),
    "app_not_enabled": (403, "This organisation does not use this app."),
    "tenant_suspended": (403, "This organisation is suspended."),
    "tenant_pending_deletion": (403, "This organisation is being deleted."),
    "no_organisation": (403, "You do not belong to an organisation yet."),
    "access_denied": (403, "Sign-in was refused."),
    "step_up_failed": (403, "This needs your second factor, and the sign-in did not include it."),
    "forbidden": (403, "You do not have the permission this needs. Ask an administrator of your organisation."),
    "sign_in_failed": (500, "Sign-in did not work. Try again."),
    "session_too_large": (500, "This sign-in is too large for a cookie. Give the sign-in kit a session store."),
    "unavailable": (503, "Sign-in is not available right now. Try again in a moment."),
}
#: What a step-up route answers a bearer token without a second factor (RFC 9470).
STEP_UP_CHALLENGE = 'Bearer realm="matura", error="insufficient_user_authentication", acr_values="2"'
#: Refusals that are JSON whoever asks.
STATUS = {"signed_out": 401, "step_up_required": 401, "invalid_token": 401, "cross_site": 403, "key_not_allowed": 403,
          "too_many_permissions": 400, "permissions_not_expanded": 500}

#: Longest value of one cookie, in characters.
PART_LENGTH = 3800
PENDING_SECONDS = 600
PENDING_MAX = 3
LEEWAY = 30

_LOCAL_PATH = re.compile(r"/(?:[!-.0-\[\]-~][!-~]*)?")
_ORGANISATION = re.compile(r"[a-z0-9-]{1,63}|@choose|@last")
_ORIGIN = re.compile(r"(https?)://(\[[0-9a-f:.]+\]|[a-z0-9._-]+)(?::([0-9]{1,5}))?/?", re.IGNORECASE)
_LOGOUT_EVENT = "http://schemas.openid.net/event/backchannel-logout"


def compact(value: Any) -> str:
    return json.dumps(value, separators=(",", ":"), ensure_ascii=False)


def b64(raw: bytes) -> str:
    return base64.urlsafe_b64encode(raw).rstrip(b"=").decode()


# --- addresses ---------------------------------------------------------------------------------------------------------


def is_local_path(value: str) -> bool:
    """Whether a browser may be sent to ``value``: a path of this app and nothing that leads out of it."""
    return len(value) <= 2000 and _LOCAL_PATH.fullmatch(value) is not None


def names_organisation(value: str) -> bool:
    return _ORGANISATION.fullmatch(value) is not None


def is_this_computer(host: str) -> bool:
    return host in ("localhost", "127.0.0.1", "[::1]") or host.endswith(".localhost")


def _origin(url: str) -> tuple[str, str, str] | None:
    m = _ORIGIN.fullmatch(url)
    return (m[1].lower(), m[2].lower(), m[3] or "") if m else None


def app_origin(value: str) -> str:
    """The app's origin as a browser writes it, or :class:`ValueError`: https, or http on this computer."""
    found = _origin(value)
    if found is None:
        raise ValueError("app_url must be the app's origin, such as https://notes.example.com or http://localhost:8000")
    scheme, host, port = found
    if scheme == "http" and not is_this_computer(host):
        raise ValueError("app_url must be https, or http on localhost")
    if port == {"http": "80", "https": "443"}[scheme]:
        port = ""  # browsers leave it out of Origin
    return f"{scheme}://{host}" + (f":{port}" if port else "")


def check_issuer(value: str) -> str:
    """The issuer without a trailing ``/``, or :class:`ValueError`."""
    scheme, _, rest = value.partition("://")
    host = rest.split("/", 1)[0]
    found = _origin(f"{scheme}://{host}")
    if found is None:
        raise ValueError("issuer must be the realm's address, such as https://id.example.com/realms/matura")
    if found[0] == "http" and not is_this_computer(found[1]):
        raise ValueError("issuer must be https, or http on localhost")
    return value.rstrip("/")


@dataclass(frozen=True)
class CookieNames:
    session: str
    signin: str
    retry: str
    secure: bool

    @classmethod
    def of(cls, origin: str) -> CookieNames:
        scheme, _, port = _origin(origin)  # type: ignore[misc]
        if scheme == "https":
            return cls("__Host-matura", "__Host-matura_signin", "__Host-matura_retry", True)
        port = port or "80"  # apps on one localhost share their cookies
        return cls(f"matura_{port}", f"matura_signin_{port}", f"matura_retry_{port}", False)


@dataclass(frozen=True)
class RealmAddress:
    """The realm as the browser sees it (``issuer``) and as this backend reaches it (``internal``, if different)."""

    issuer: str
    internal: str = ""

    @property
    def discovery(self) -> str:
        return (self.internal or self.issuer) + "/.well-known/openid-configuration"

    def for_backend(self, found: str) -> str:
        if self.internal and found.startswith(self.issuer + "/"):
            return self.internal + found[len(self.issuer):]
        return found

    def for_browser(self, found: str) -> str:
        if self.internal and found.startswith(self.internal + "/"):
            return self.issuer + found[len(self.internal):]
        return found


# --- requests ----------------------------------------------------------------------------------------------------------


def same_site(origin: str, headers: Mapping[str, str]) -> bool:
    """Whether a request that changes something comes from the app's own pages."""
    sent = headers.get("origin")
    return sent == origin or (sent in (None, "", "null") and headers.get("sec-fetch-site") == "same-origin")


def wants_page(method: str, headers: Mapping[str, str]) -> bool:
    return (method in ("GET", "POST") and "text/html" in (headers.get("accept") or "").lower()
            and headers.get("sec-fetch-mode") in (None, "", "navigate"))


def is_navigation(method: str, headers: Mapping[str, str]) -> bool:
    return method == "GET" and wants_page(method, headers)


# --- pending sign-ins --------------------------------------------------------------------------------------------------


def pending(state: str, verifier: str, return_to: str, organisation: str, step_up: bool, attempt: int,
            now: int) -> dict[str, Any]:
    return {"s": state, "c": verifier, "r": return_to, "o": organisation, "u": step_up, "n": attempt, "t": now}


def read_pending(text: str | None) -> dict[str, Any]:
    held = json.loads(text) if text else None
    return held if isinstance(held, dict) and held.get("v") == 1 else {"v": 1, "p": []}


def _fresh(held: dict[str, Any], now: int) -> list[dict[str, Any]]:
    return [p for p in held["p"] if now - p["t"] <= PENDING_SECONDS]


def _sealed_length(text: str) -> int:
    raw = 12 + len(text.encode()) + 16
    return len("v1.00000000.") + (raw * 4 + 2) // 3


def add_pending(held: dict[str, Any], new: dict[str, Any], now: int) -> dict[str, Any]:
    kept = [*_fresh(held, now), new][-PENDING_MAX:]
    while len(kept) > 1 and _sealed_length(compact({"v": 1, "p": kept})) > PART_LENGTH:
        del kept[0]
    return {"v": 1, "p": kept}


def take_pending(held: dict[str, Any], state: str, now: int) -> tuple[dict[str, Any] | None, dict[str, Any]]:
    """The pending sign-in with this state, and the others."""
    kept = _fresh(held, now)
    found = next((p for p in kept if state and hmac.compare_digest(p["s"].encode(), state.encode())), None)
    return found, {"v": 1, "p": [p for p in kept if p is not found]}


def authorization_parameters(client_id: str, redirect_uri: str, p: dict[str, Any]) -> dict[str, str]:
    q = {"response_type": "code", "client_id": client_id, "redirect_uri": redirect_uri, "scope": "openid",
         "state": p["s"], "code_challenge": b64(hashlib.sha256(p["c"].encode()).digest()),
         "code_challenge_method": "S256"}
    if p["o"]:
        q["matura_tenant"] = p["o"]
    if p["u"]:
        q["acr_values"] = "2"
    return q


# --- what the realm answers --------------------------------------------------------------------------------------------

_TENANT_REFUSALS = ("not_a_member", "app_not_enabled", "tenant_suspended", "tenant_pending_deletion")


def callback_outcome(error: str, description: str | None, second: bool) -> str:
    """What ``error=…`` at the callback leads to: a code of :data:`ERRORS`, or ``again`` or ``again_with_step_up`` for one
    more authorisation request. ``second``: this was that request."""
    if error in ("temporarily_unavailable", "server_error"):
        return "unavailable"
    if error != "access_denied":
        return "sign_in_failed"
    if description in _TENANT_REFUSALS:
        return description  # type: ignore[return-value]
    if description == "mfa_required":
        return "step_up_failed" if second else "again_with_step_up"
    if description == "session_expired" and not second:
        return "again"
    return "access_denied"


def _token_error(status: int | None, body: bytes) -> tuple[str, str]:
    """The error and its description of a refused token request; ``unavailable`` when nobody judged it."""
    try:
        said = json.loads(body)
    except ValueError:
        said = None
    if not isinstance(said, dict):
        said = {}
    error, description = said.get("error"), said.get("error_description")
    if status is None or status == 429 or status >= 500 or error == "temporarily_unavailable":
        return "unavailable", ""
    return error if isinstance(error, str) else "", description if isinstance(description, str) else ""


def exchange_outcome(status: int | None, body: bytes, second: bool) -> str:
    """What a refused code exchange leads to, as :func:`callback_outcome`."""
    error, description = _token_error(status, body)
    if error == "unavailable":
        return error
    return callback_outcome(error, description, second) if error == "access_denied" else "sign_in_failed"


def refresh_outcome(status: int | None, body: bytes) -> str:
    """What a refused refresh means: a code of :data:`ERRORS`, ``step_up_required``, ``session_expired``, or ``spent``
    when the refresh token is not accepted."""
    error, description = _token_error(status, body)
    if error == "invalid_grant":
        return "spent"
    if error != "access_denied":
        return "unavailable"
    if description == "session_expired":
        return description
    return "step_up_required" if description == "mfa_required" else callback_outcome(error, description, True)


def logout_sid(verifier: Verifier, token: str, now: float) -> str:
    """The Keycloak session a back-channel logout token ends, or :class:`matura.InvalidToken`."""
    key = verifier._key(token)
    try:
        c = jwt.decode(token, key, algorithms=ALGORITHMS, audience=verifier.audience, issuer=verifier.issuer,
                       options={"require": ["iss", "aud", "iat"], "verify_exp": False, "verify_iat": False,
                                "verify_nbf": False})
        header = jwt.get_unverified_header(token)
    except (jwt.PyJWTError, TypeError, ValueError) as exc:
        raise InvalidToken(f"invalid logout token: {exc}") from None
    times = [c[name] for name in ("iat", "exp", "nbf") if name in c]
    events, sid = c.get("events"), c.get("sid")
    wrong = (
        "header typ" if str(header.get("typ", "JWT")).lower() not in ("jwt", "logout+jwt")
        else "typ" if c.get("typ", "Logout") != "Logout"
        else "events" if not isinstance(events, dict) or not isinstance(events.get(_LOGOUT_EVENT), dict)
        else "nonce" if "nonce" in c
        else "a time" if any(isinstance(t, bool) or not isinstance(t, (int, float)) for t in times)
        else "iat" if c["iat"] > now + LEEWAY or ("exp" not in c and now - c["iat"] > 300 + LEEWAY)
        else "exp" if "exp" in c and now >= c["exp"] + LEEWAY
        else "nbf" if "nbf" in c and c["nbf"] > now + LEEWAY
        else "sid" if not isinstance(sid, str) or not sid
        else ""
    )
    if wrong:
        raise InvalidToken(f"invalid logout token: {wrong}")
    return sid  # type: ignore[return-value]
