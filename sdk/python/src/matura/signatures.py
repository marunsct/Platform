# SPDX-License-Identifier: Apache-2.0
"""Webhook signatures (contract §6, §10.2): ``Matura-Signature: t=<unix>,v1=<hex HMAC-SHA256 of "t.body">``."""

from __future__ import annotations

import hashlib
import hmac
import time

TOLERANCE_SECONDS = 300


class BadSignature(Exception):
    """The webhook is not from Matura, was changed, or is too old (answer 401 and do not apply it)."""


def require_secret(secret: str | bytes) -> None:
    """Raise :class:`ValueError` for an empty signing secret: anyone could sign with it."""
    if not secret:
        raise ValueError("matura: the webhook signing secret is empty; is its setting missing?")


def sign(secret: str | bytes, body: bytes, at: int | None = None) -> str:
    key = secret.encode() if isinstance(secret, str) else secret
    t = str(int(time.time()) if at is None else at)
    return f"t={t},v1=" + hmac.new(key, t.encode() + b"." + body, hashlib.sha256).hexdigest()


def verify(secret: str | bytes, header: str | None, body: bytes, now: float | None = None) -> None:
    """Raise :class:`BadSignature` unless ``header`` signs ``body`` with ``secret`` within five minutes.

    Matura sends one ``v1`` value for each secret it signs with: after an operator rotates the endpoint's secret
    (``:rotate-secret``), the new secret's first and the replaced one's until it expires, so a receiver holding either
    accepts the event. A header is accepted when any one matches. An empty ``secret`` raises :class:`ValueError`.
    """
    require_secret(secret)
    if not header:
        raise BadSignature("missing Matura-Signature")
    key = secret.encode() if isinstance(secret, str) else secret
    t, sigs = "", []
    for part in header.split(","):
        k, _, v = part.strip().partition("=")
        if k == "t":
            t = v
        elif k == "v1":
            sigs.append(v)
    # isdigit() alone admits other scripts' digits and superscripts; the length bound keeps int() and the subtraction safe
    if not (t.isascii() and t.isdigit() and len(t) <= 19) or not sigs:
        raise BadSignature("malformed Matura-Signature")
    if abs((time.time() if now is None else now) - int(t)) > TOLERANCE_SECONDS:
        raise BadSignature("signature timestamp is too old or in the future")
    want = hmac.new(key, t.encode() + b"." + body, hashlib.sha256).hexdigest()
    # compare bytes: compare_digest raises TypeError for non-ASCII strings
    if not any(hmac.compare_digest(want.encode(), s.encode("utf-8", "surrogatepass")) for s in sigs):
        raise BadSignature("signature does not match")
