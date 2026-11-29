# SPDX-License-Identifier: Apache-2.0
"""Access-token verification against the Matura realm's signing keys (contract §2, level 1)."""

from __future__ import annotations

import asyncio
import math
import threading
import time
from collections.abc import Callable
from typing import Any

import jwt
from jwt import PyJWK, PyJWKClient, PyJWKSet

from .principal import Principal
from .revocations import Revocations

ALGORITHMS = ["RS256", "RS384", "RS512", "ES256", "ES384", "PS256"]


class InvalidToken(Exception):
    """The token is missing, malformed, expired, for another audience, signed by an unknown key or not an access token
    (answer 401)."""


class KeysUnavailable(Exception):
    """No signing key has been loaded because the JWKS endpoint failed, so no token can be judged: answer 503 with
    ``Retry-After`` (``retry_after``, seconds) and let the caller retry; it is not signed out. It is not an
    :class:`InvalidToken`."""

    def __init__(self, message: str, retry_after: int = 10):
        super().__init__(message)
        self.retry_after = retry_after


class Verifier:
    """Verifies Matura access tokens: signature (JWKS, cached), issuer, audience (the app's client id), expiry, and
    that it is an access token: ID, refresh and logout tokens are refused (contract §2.1).

    ``jwks`` (a JWK Set dict) skips the network, for tests with :class:`matura.testing.FakeIssuer`.
    ``revocations`` (a :class:`matura.Revocations`) makes revoked tokens fail before they expire.

    Keys come from the realm's JWKS endpoint, cached for ``jwks_cache_seconds``; a token with an unknown ``kid``
    triggers one refetch, so key rotation works without a restart. While the endpoint is down, the keys already known
    keep working. It is asked at most every ``jwks_refetch_min_seconds`` and each fetch may take ``jwks_timeout``
    seconds. A token with an unknown ``kid`` waits at most ``jwks_unknown_kid_wait`` seconds for another caller's
    fetch while other keys are held, and is then refused; with no keys at all, callers wait for the fetch, and
    :class:`KeysUnavailable` is raised when it fails. ``clock`` (seconds, for tests) times the cache; it does not
    affect ``exp``. Thread-safe.
    """

    def __init__(
        self,
        issuer: str,
        audience: str,
        *,
        jwks_url: str | None = None,
        jwks: dict[str, Any] | None = None,
        leeway: int = 30,
        jwks_cache_seconds: int = 300,
        revocations: Revocations | None = None,
        jwks_refetch_min_seconds: float = 10,
        jwks_timeout: float = 10,
        jwks_unknown_kid_wait: float = 2,
        clock: Callable[[], float] = time.monotonic,
    ):
        self.issuer = issuer.rstrip("/")
        self.audience = audience
        self.leeway = leeway
        self.revocations = revocations
        self._static = PyJWKSet.from_dict(jwks) if jwks is not None else None
        url = jwks_url or f"{self.issuer}/protocol/openid-connect/certs"
        # the client only fetches: caching is here, so that an expired cache still serves during an outage
        self._client = None if self._static else PyJWKClient(url, cache_jwk_set=False, timeout=jwks_timeout)
        self._cache_seconds = jwks_cache_seconds
        self._refetch_min = jwks_refetch_min_seconds
        self._unknown_wait = jwks_unknown_kid_wait
        self._clock = clock
        self._keys: list[PyJWK] = []
        self._fetched_at = float("-inf")  # last successful fetch
        self._tried_at = float("-inf")  # last finished attempt
        self._fetch_error = ""
        self._fetching = threading.Lock()  # one fetch at a time

    def _key(self, token: str) -> Any:
        try:
            kid = jwt.get_unverified_header(token).get("kid")
        except jwt.PyJWTError:
            raise InvalidToken("malformed token") from None
        if self._static is not None:
            found = _find(self._static.keys, kid)
        else:
            found = self._fetched_key(kid)
        if found is None:
            if self._static is None and not self._keys and self._fetch_error:
                raise KeysUnavailable(f"cannot find the token's signing key: {self._fetch_error}",
                                      math.ceil(self._refetch_min))
            raise InvalidToken("token signed with an unknown key")
        return found.key

    def _may_fetch(self) -> bool:
        return self._clock() - self._tried_at >= self._refetch_min

    def _fetched_key(self, kid: str | None) -> PyJWK | None:
        def stale() -> bool:
            return self._clock() - self._fetched_at > self._cache_seconds and self._may_fetch()

        def unknown() -> bool:
            return _find(self._keys, kid) is None and self._may_fetch()

        if _find(self._keys, kid) is not None:
            if stale():
                # a caller whose key is already known does not wait for another caller's fetch
                self._refresh(stale, timeout=0)
        elif unknown():
            # an unknown kid usually means the realm rotated its keys: refetch once, but not more than every few
            # seconds. Anyone can send one, so it does not wait long while there are keys to serve others with
            self._refresh(unknown, timeout=self._unknown_wait if self._keys else -1)
        return _find(self._keys, kid)

    def _refresh(self, needed: Callable[[], bool], *, timeout: float) -> None:
        """Refetch the keys while still needed; when that fails, keep the ones already known. ``timeout`` is how long
        to wait for another caller's fetch (-1: until it ends)."""
        if not self._fetching.acquire(timeout=timeout):
            return
        try:
            if not needed():
                return
            assert self._client is not None
            try:
                self._keys = self._client.get_jwk_set(refresh=True).keys
                self._fetched_at, self._fetch_error = self._clock(), ""
            except Exception as exc:  # noqa: BLE001 - PyJWT lets some network and parse errors through
                self._fetch_error = str(exc) or type(exc).__name__
            self._tried_at = self._clock()
        finally:
            self._fetching.release()

    def verify(self, token: str) -> Principal:
        """Verify synchronously (fetches keys on a cache miss). Raises :class:`InvalidToken`, or
        :class:`KeysUnavailable` when no signing key could be loaded."""
        key = self._key(token)
        try:
            claims = jwt.decode(
                token, key, algorithms=ALGORITHMS, audience=self.audience, issuer=self.issuer, leeway=self.leeway,
                options={"require": ["exp", "iss", "sub", "aud"]},
            )
        except jwt.ExpiredSignatureError:
            raise InvalidToken("token expired") from None
        except jwt.PyJWTError as exc:
            raise InvalidToken(f"invalid token: {exc}") from None
        _check_access_token(jwt.get_unverified_header(token), claims)  # the header is covered by the signature
        if self.revocations is not None and self.revocations.revoked(claims):
            raise InvalidToken("token revoked")
        return Principal.from_claims(claims)

    async def averify(self, token: str) -> Principal:
        """Verify without blocking the event loop when keys must be fetched."""
        if self._static is not None:
            return self.verify(token)
        return await asyncio.to_thread(self.verify, token)


def _find(keys: list[PyJWK], kid: str | None) -> PyJWK | None:
    return next((k for k in keys if k.public_key_use in ("sig", None) and (kid is None or k.key_id == kid)), None)


def _check_access_token(header: dict[str, Any], claims: dict[str, Any]) -> None:
    """Refuse the other tokens an issuer signs with the same keys (contract §2.1): an ID token names the app as its
    audience too. Keycloak sets the ``typ`` claim (``Bearer``, ``ID``, ``Refresh``, ``Logout``); without it, a claim
    only ID or logout tokens carry gives them away."""
    if "typ" in header:
        h = header["typ"]
        if not isinstance(h, str) or h.lower() not in ("jwt", "at+jwt", "application/at+jwt"):
            raise InvalidToken(f"invalid token: not an access token (header typ {h})")
    if "typ" in claims:
        if claims["typ"] != "Bearer":
            raise InvalidToken(f"invalid token: not an access token (typ {claims['typ']})")
        return
    for marker in ("nonce", "at_hash", "c_hash", "events"):
        if marker in claims:
            raise InvalidToken(f'invalid token: not an access token (it has the "{marker}" claim)')


def bearer(authorization: str | None) -> str:
    """The token of an ``Authorization: Bearer …`` header."""
    if not authorization:
        raise InvalidToken("sign in: send Authorization: Bearer <token>")
    scheme, _, token = authorization.partition(" ")
    if scheme.lower() != "bearer" or not token.strip():
        raise InvalidToken("expected Authorization: Bearer <token>")
    return token.strip()
