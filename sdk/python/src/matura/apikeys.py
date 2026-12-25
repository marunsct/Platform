# SPDX-License-Identifier: Apache-2.0
"""API keys: verifying what a script sends in place of an access token (contract §8, docs/guide/api-keys.md).

::

    keys = ApiKeys(MaturaAPI(MATURA_URL, "notes", CLIENT_ID, MATURA_APP_SECRET))
    principal = await keys.verify(key)   # None: not a key that works here
"""

from __future__ import annotations

import hashlib
import re
import time
from collections import OrderedDict
from collections.abc import Callable
from dataclasses import replace
from datetime import datetime
from typing import Any

import httpx

from .errors import no_retry
from .feed import MaturaAPI, _seg
from .principal import APIKey, Principal

#: Starts every API key.
API_KEY_PREFIX = "mk_"
_KEY = re.compile(r"mk_[A-Za-z0-9_-]{43}")


class APIKeysUnavailable(Exception):
    """maturad did not answer, so the key can be neither accepted nor refused: answer 503 with ``Retry-After``
    (``retry_after``, seconds)."""

    retry_after = 5


def is_api_key(value: str) -> bool:
    """Whether a bearer value is meant as an API key, not as an access token."""
    return value.startswith(API_KEY_PREFIX)


class ApiKeys:
    """Asks maturad whom an API key acts as, and keeps the answer: a working key's for as long as maturad allows, at
    most ``ttl`` seconds, a refused one's for ``negative_ttl``. So a key that was revoked, or whose holder lost a
    permission, stops within 60 seconds. When maturad does not answer, nothing older is used:
    :class:`APIKeysUnavailable`.

    The cache holds at most ``max_entries`` working and as many refused keys, by their SHA-256. ``clock`` (seconds) is
    for tests. One per process and event loop."""

    def __init__(self, client: MaturaAPI, *, ttl: float = 60, negative_ttl: float = 10, max_entries: int = 10_000,
                 clock: Callable[[], float] = time.monotonic):
        self._client = client
        self._ttl, self._negative_ttl, self._max = ttl, negative_ttl, max_entries
        self._clock = clock
        # apart, so that wrong keys push out no working one
        self._good: OrderedDict[bytes, tuple[float, Principal]] = OrderedDict()
        self._bad: OrderedDict[bytes, tuple[float, None]] = OrderedDict()

    async def verify(self, key: str) -> Principal | None:
        """The principal the key acts as, with ``api_key`` set; ``None`` for a key that does not work at this app."""
        if not _KEY.fullmatch(key):
            return None
        digest = hashlib.sha256(key.encode()).digest()
        asked = self._clock()  # an answer counts from before it was given
        for held in (self._good, self._bad):
            entry = held.get(digest)
            if entry is not None:
                if asked < entry[0]:
                    return entry[1]
                del held[digest]
        try:
            with no_retry():
                answer = await self._client._send("POST", f"/v1/apps/{_seg(self._client.app)}/api-keys:verify",
                                                  {"key": key}, safe=True)
            principal, ttl = _read(answer)
        except (httpx.HTTPError, ValueError, KeyError, TypeError, AttributeError) as exc:
            raise APIKeysUnavailable(f"maturad did not verify an API key: {exc}") from exc
        if principal is None:
            self._keep(self._bad, digest, (asked + self._negative_ttl, None))
        else:
            self._keep(self._good, digest, (asked + min(ttl, self._ttl), principal))
        return principal

    def _keep(self, held: OrderedDict[bytes, Any], digest: bytes, entry: tuple[float, Any]) -> None:
        held.pop(digest, None)
        while held and len(held) >= self._max:
            held.popitem(last=False)
        held[digest] = entry

    async def aclose(self) -> None:
        """Close the client."""
        await self._client.aclose()


def _read(answer: dict[str, Any]) -> tuple[Principal | None, float]:
    if answer["active"] is not True:
        return None, 0
    claims = answer["principal"]
    key = claims["api_key"]
    if not claims["sub"] or not claims["tid"]:
        raise ValueError("the answer names no holder or organisation")
    held = APIKey(id=str(key["id"]), name=str(key["name"]), expires_at=datetime.fromisoformat(key["expires_at"]))
    # whatever the answer says: a key is nobody's second factor, and no agent acts through one
    principal = replace(Principal.from_claims(claims), api_key=held, mfa=False, actor=None)
    return principal, float(answer["ttl"])
