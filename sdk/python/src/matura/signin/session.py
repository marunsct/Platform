# SPDX-License-Identifier: Apache-2.0
"""The session of the sign-in kit (contract §13.3): its contents, how they are sealed, the cookies that carry them, and
the stores that keep them on the server instead."""

from __future__ import annotations

import asyncio
import base64
import binascii
import contextlib
import hashlib
import json
import os
import re
import time
from collections.abc import AsyncIterator, Callable, Mapping, Sequence
from dataclasses import dataclass, replace
from typing import Any, Protocol

from cryptography.exceptions import InvalidTag
from cryptography.hazmat.primitives.ciphers.aead import AESGCM
from cryptography.hazmat.primitives.hashes import SHA256
from cryptography.hazmat.primitives.kdf.hkdf import HKDF

from .rules import PART_LENGTH, b64, compact

#: A session is over this many seconds after its sign-in.
SESSION_SECONDS = 12 * 3600
PARTS = 3
#: Session cookies longer than this together are not read.
MAX_COOKIES = 12_000

_B64URL = re.compile(r"[A-Za-z0-9_-]+")
_STORE_COOKIE = re.compile(r"v1\.s\.([A-Za-z0-9_-]{22})\.([A-Za-z0-9_-]{43})")


def random_text(n: int) -> str:
    return b64(os.urandom(n))


def hashed(text: str) -> str:
    return hashlib.sha256(text.encode()).hexdigest()


# --- sealing -----------------------------------------------------------------------------------------------------------


@dataclass(frozen=True, repr=False)
class SealKey:
    """A key made from a session secret, and the id that values sealed with it carry."""

    key: bytes
    id: str

    @classmethod
    def derive(cls, secret: bytes, info: str) -> SealKey:
        key = HKDF(algorithm=SHA256(), length=32, salt=None, info=info.encode()).derive(secret)
        return cls(key, hashlib.sha256(key).hexdigest()[:8])

    def seal(self, associated: str, text: str, nonce: bytes | None = None) -> str:
        nonce = nonce or os.urandom(12)
        return f"v1.{self.id}.{b64(nonce + AESGCM(self.key).encrypt(nonce, text.encode(), associated.encode()))}"


def unseal(keys: Sequence[SealKey], associated: str, value: str) -> tuple[str, SealKey] | None:
    """The text of a sealed value and the key that opened it; None when none of the keys does."""
    parts = value.split(".")
    if len(parts) != 3 or parts[0] != "v1" or not _B64URL.fullmatch(parts[2]):
        return None
    try:
        raw = base64.urlsafe_b64decode(parts[2] + "=" * (-len(parts[2]) % 4))
    except binascii.Error:
        return None
    if len(raw) < 12 + 16:
        return None
    for k in keys:
        if k.id == parts[1]:
            with contextlib.suppress(InvalidTag):
                return AESGCM(k.key).decrypt(raw[:12], raw[12:], associated.encode()).decode(), k
    return None


def read_secrets(setting: str) -> tuple[list[SealKey], list[SealKey]]:
    """The keys for sessions and for pending sign-ins of a ``session_secret``: base64 of 32 bytes or more, several
    separated by commas. :class:`ValueError`, which does not repeat it, when one is not."""
    sessions, signins = [], []
    for one in setting.split(","):
        text = one.strip().rstrip("=").replace("-", "+").replace("_", "/")
        try:
            raw = base64.b64decode(text + "=" * (-len(text) % 4), validate=True)
        except ValueError:  # also what is not ASCII
            raw = b""
        if len(raw) < 32:
            raise ValueError("session_secret must be base64 of 32 bytes or more, such as openssl rand -base64 32 prints; "
                             "separate several with commas")
        sessions.append(SealKey.derive(raw, "matura-session-v1"))
        signins.append(SealKey.derive(raw, "matura-signin-v1"))
    return sessions, signins


# --- cookies -----------------------------------------------------------------------------------------------------------


def cookie_names(name: str) -> list[str]:
    """The names a session may be under: the bare one and its parts."""
    return [name, *(f"{name}.{i}" for i in range(PARTS))]


def split(name: str, value: str) -> dict[str, str] | None:
    """The cookies that carry a value; None when it is too long for them."""
    if len(value) <= PART_LENGTH:
        return {name: value}
    if len(value) > PART_LENGTH * PARTS:
        return None
    return {f"{name}.{i}": value[at:at + PART_LENGTH] for i, at in enumerate(range(0, len(value), PART_LENGTH))}


def join(name: str, cookies: Mapping[str, str]) -> str:
    """The value of a request's session cookies; ``""`` without one, and when they are too long to be read."""
    if sum(len(cookies.get(n, "")) for n in cookie_names(name)) > MAX_COOKIES:
        return ""
    if name in cookies:
        return cookies[name]
    out = ""
    for n in cookie_names(name)[1:]:
        if n not in cookies:
            break
        out += cookies[n]
    return out


# --- contents ----------------------------------------------------------------------------------------------------------


@dataclass(frozen=True, repr=False)
class Contents:
    """What a session holds. Never shown: it has the tokens."""

    id: str
    iat: int
    end: int
    exp: int
    at: str
    rt: str
    rexp: int
    sid: str
    h: str = ""

    def text(self) -> str:
        fields: dict[str, Any] = {"v": 1, "id": self.id, "iat": self.iat, "end": self.end, "exp": self.exp, "at": self.at,
                                  "rt": self.rt, "rexp": self.rexp, "sid": self.sid}
        return compact({**fields, "h": self.h} if self.h else fields)

    @classmethod
    def read(cls, text: str) -> Contents | None:
        try:
            held = json.loads(text)
            return cls(**held) if held.pop("v") == 1 else None
        except (ValueError, TypeError, KeyError, AttributeError):  # another version's
            return None

    def over(self, now: float) -> bool:
        return now >= self.end or (now >= self.exp and bool(self.rexp) and now >= self.rexp)

    def with_tokens(self, **tokens: Any) -> Contents:
        return replace(self, **tokens)


# --- stores ------------------------------------------------------------------------------------------------------------


def store_cookie(session_id: str, half: str) -> str:
    return f"v1.s.{session_id}.{half}"


def read_store_cookie(value: str) -> tuple[str, str] | None:
    m = _STORE_COOKIE.fullmatch(value)
    return (m[1], m[2]) if m else None


def store_data(session_id: str) -> str:
    """The associated data of a stored record: a record copied to another id does not open."""
    return f"matura-store:{session_id}"


class SessionStore(Protocol):
    """Where sessions are kept when they are not in the cookie, shared by all processes of the app. ``contents`` is
    sealed text; ``sid`` is the Keycloak session, for back-channel logout (it may be empty)."""

    async def get(self, id: str) -> str | None: ...

    async def set(self, id: str, sid: str, contents: str, ttl: int) -> None:
        """Keep ``contents`` for ``ttl`` seconds, in place of what is there."""

    async def delete(self, id: str) -> None: ...

    async def delete_by_sid(self, sid: str) -> None: ...

    def lock(self, id: str) -> contextlib.AbstractAsyncContextManager[Any]:
        """A lock one holder has at a time, across all processes. It is held while the realm answers a refresh: let it
        end by itself after 30 seconds, not sooner."""
        ...


class Locks:
    """A lock per name in this process, kept only while somebody holds it or waits for it."""

    def __init__(self) -> None:
        self._held: dict[str, tuple[asyncio.Lock, list[None]]] = {}

    @contextlib.asynccontextmanager
    async def __call__(self, name: str) -> AsyncIterator[None]:
        lock, users = self._held.setdefault(name, (asyncio.Lock(), []))
        users.append(None)
        try:
            async with lock:
                yield
        finally:
            users.pop()
            if not users:
                del self._held[name]

    def __len__(self) -> int:
        return len(self._held)


class MemoryStore:
    """A :class:`SessionStore` in this process's memory, for tests and apps of a single process: a restart signs
    everybody out."""

    def __init__(self, clock: Callable[[], float] = time.monotonic) -> None:
        self._rows: dict[str, tuple[str, str, float]] = {}  # id: (sid, contents, until)
        self._clock = clock
        self._purged = clock()
        self.lock = Locks()

    async def get(self, id: str) -> str | None:
        row = self._rows.get(id)
        return row[1] if row and self._clock() < row[2] else None

    async def set(self, id: str, sid: str, contents: str, ttl: int) -> None:
        now = self._clock()
        if now - self._purged > 60:
            self._rows, self._purged = {k: r for k, r in self._rows.items() if now < r[2]}, now
        self._rows[id] = (sid, contents, now + ttl)

    async def delete(self, id: str) -> None:
        self._rows.pop(id, None)

    async def delete_by_sid(self, sid: str) -> None:
        for id in [k for k, r in self._rows.items() if r[0] == sid]:
            del self._rows[id]
