# SPDX-License-Identifier: Apache-2.0
"""What the sign-in kit's backend asks the realm (contract §13.1), and the sessions that come of it (§13.3, §13.4)."""

from __future__ import annotations

import asyncio
import hmac
import json
import logging
import ssl
import time
from collections import OrderedDict
from collections.abc import Coroutine, Mapping
from typing import Any

import httpx
import jwt

from ..errors import USER_AGENT
from ..principal import Principal
from ..tokens import InvalidToken, KeysUnavailable, PermissionsUnavailable, Verifier
from .rules import RealmAddress, refresh_outcome
from .session import (
    Contents,
    Locks,
    SealKey,
    SessionStore,
    hashed,
    join,
    read_store_cookie,
    store_data,
    unseal,
)

log = logging.getLogger("matura.signin")

#: The longest a call to the realm or to maturad may take, in seconds.
CALL_SECONDS = 10
#: An access token with less than this left is refreshed.
REFRESH_BEFORE = 30
#: How long the result of a refresh is kept for requests that still carry the cookie before it, and how many.
KEEP_SECONDS = 15
KEEP_MAX = 1000


class Unavailable(Exception):
    """The realm or maturad did not answer usefully; nothing is known about the caller."""


class Http:
    """One call at a time, each on a connection of its own: calls are rare, and the kit works in any event loop."""

    def __init__(self) -> None:
        self._tls: ssl.SSLContext | None = None

    async def request(self, method: str, url: str, **kw: Any) -> tuple[int | None, bytes]:
        """The status and body of the answer; (None, b"") without one. Redirects are not followed."""
        self._tls = self._tls or httpx.create_ssl_context()
        try:
            async with (asyncio.timeout(CALL_SECONDS),
                        httpx.AsyncClient(verify=self._tls, timeout=CALL_SECONDS) as client):
                kw["headers"] = {"User-Agent": USER_AGENT, **kw.get("headers", {})}
                answer = await client.request(method, url, **kw)
                return answer.status_code, answer.content
        except (httpx.HTTPError, httpx.InvalidURL, TimeoutError, OSError) as exc:
            log.warning("matura: %s gave no answer: %s", url, type(exc).__name__)
            return None, b""


def read_json(body: bytes) -> dict[str, Any] | None:
    try:
        out = json.loads(body)
    except ValueError:
        return None
    return out if isinstance(out, dict) else None


def claims_of(token: str) -> dict[str, Any]:
    """The claims of a token without judging it: of one this app sealed itself, or to compare before it is judged."""
    try:
        return jwt.decode(token, options={"verify_signature": False})
    except jwt.PyJWTError:
        return {}


class Realm:
    """The realm: its endpoints, read once, the app's calls to them, and the verifier of its tokens."""

    def __init__(self, address: RealmAddress, client_id: str, client_secret: str, http: Http, **verifier: Any):
        self.address = address
        self.client_id = client_id
        self._secret = client_secret
        self._http = http
        self._options = verifier
        self._found: dict[str, Any] | None = None
        self._verifier: Verifier | None = None

    async def discovery(self) -> dict[str, Any]:
        if self._found is None:
            status, body = await self._http.request("GET", self.address.discovery)
            found = read_json(body) if status == 200 else None
            if found is None or found.get("issuer") != self.address.issuer:
                if found is not None:
                    log.error("matura: %s is of the issuer %r, not of the one in the settings", self.address.discovery,
                              found.get("issuer"))
                raise Unavailable("no discovery document")
            self._found = found
        return self._found

    async def endpoint(self, name: str) -> str:
        found = (await self.discovery()).get(name)
        if not isinstance(found, str) or not found:
            raise Unavailable(f"discovery names no {name}")
        return found

    async def browser_endpoint(self, name: str) -> str:
        return self.address.for_browser(await self.endpoint(name))

    async def post(self, endpoint: str, form: Mapping[str, str]) -> tuple[int | None, bytes]:
        try:
            url = self.address.for_backend(await self.endpoint(endpoint))
        except Unavailable:
            return None, b""
        fields = {"client_id": self.client_id, **form}
        if self._secret:
            fields["client_secret"] = self._secret
        return await self._http.request("POST", url, data=fields)

    async def verifier(self) -> Verifier:
        if self._verifier is None:
            jwks = self.address.for_backend(await self.endpoint("jwks_uri"))
            self._verifier = Verifier(self.address.issuer, self.client_id, jwks_url=jwks, **self._options)
        return self._verifier

    async def principal(self, token: str) -> Principal:
        """Who a token is for. Raises :class:`matura.InvalidToken`, or :class:`Unavailable`."""
        verifier = await self.verifier()
        try:
            return await verifier.averify(token)
        except (KeysUnavailable, PermissionsUnavailable) as exc:
            log.warning("matura: %s", exc)
            raise Unavailable(str(exc)) from exc

    async def check(self, token: str) -> Principal:
        """:meth:`principal` without reading the permissions that ``perms_ref`` stands for."""
        verifier = await self.verifier()
        try:
            return await asyncio.to_thread(verifier._verified, token)
        except KeysUnavailable as exc:
            log.warning("matura: %s", exc)
            raise Unavailable(str(exc)) from exc


class Sessions:
    """Reads, refreshes and ends sessions, in cookies or in ``store``. A session is refreshed by one caller at a time."""

    def __init__(self, realm: Realm, keys: list[SealKey], cookie: str, store: SessionStore | None):
        self.realm = realm
        self.keys = keys
        self.cookie = cookie
        self.store = store
        self.now = time.time
        self.clock = time.monotonic
        self._locks = Locks()
        # without a store, by the SHA-256 of the refresh token that was used: the session after it, or why there is none
        self._kept: OrderedDict[str, tuple[float, Contents | str]] = OrderedDict()
        self._running: set[asyncio.Task[Any]] = set()

    # --- reading ---

    async def load(self, cookies: Mapping[str, str]) -> Contents | None:
        """The session of a request's cookies; None without one, and when it does not open or is over."""
        value = join(self.cookie, cookies)
        if self.store is None:
            return self._opened(self.cookie, value)
        named = read_store_cookie(value)
        held = await self._record(named[0]) if named else None
        return held if held and named and hmac.compare_digest(held.h, hashed(named[1])) else None

    async def _record(self, session_id: str) -> Contents | None:
        assert self.store is not None
        return self._opened(store_data(session_id), await self.store.get(session_id) or "")

    def _opened(self, associated: str, value: str) -> Contents | None:
        found = unseal(self.keys, associated, value)
        held = Contents.read(found[0]) if found else None
        return None if held is None or held.over(self.now()) else held

    def due(self, held: Contents) -> bool:
        return held.exp - self.now() < REFRESH_BEFORE

    # --- writing ---

    def sealed(self, held: Contents) -> str:
        return self.keys[0].seal(self.cookie, held.text())

    async def put(self, held: Contents) -> None:
        assert self.store is not None
        await self.store.set(held.id, held.sid, self.keys[0].seal(store_data(held.id), held.text()),
                             max(1, int(held.end - self.now())))

    def with_answer(self, held: Contents, body: bytes) -> Contents | None:
        """The session with the tokens of a token answer; None when the answer lacks one. They are not judged yet."""
        said = read_json(body) or {}
        access, refresh, life = said.get("access_token"), said.get("refresh_token"), said.get("refresh_expires_in")
        if not isinstance(access, str) or not isinstance(refresh, str) or not refresh:
            return None
        claims = claims_of(access)
        exp, sid = claims.get("exp"), claims.get("sid")
        if not isinstance(exp, (int, float)):
            return None
        lives = isinstance(life, (int, float)) and life > 0
        return held.with_tokens(at=access, exp=int(exp), rt=refresh, rexp=int(self.now() + life) if lives else 0,
                                sid=sid if isinstance(sid, str) else "")

    # --- refreshing ---

    async def renew(self, held: Contents, organisation: str | None = None) -> tuple[Contents | None, str]:
        """The session after ``held``: refreshed for its own organisation unless another request has just done so, or for
        ``organisation``. Or None and the outcome of contract §13.4: ``signed_out`` when it has ended here."""
        return await self._finish(self._renew(held, organisation))

    async def _finish(self, work: Coroutine[Any, Any, Any]) -> Any:
        # to its end even when the caller goes away: a used refresh token's successor must not be lost
        task = asyncio.ensure_future(work)
        self._running.add(task)
        task.add_done_callback(self._running.discard)
        return await asyncio.shield(task)

    def _lock(self, held: Contents) -> Any:
        return self.store.lock(held.id) if self.store is not None else self._locks(held.id)

    async def _renew(self, held: Contents, organisation: str | None) -> tuple[Contents | None, str]:
        async with self._lock(held):
            newest = await self._newest(held)
            if isinstance(newest, str):
                return None, newest
            if organisation is None and newest.at != held.at:
                if self.store is None and claims_of(newest.at).get("tid") != claims_of(held.at).get("tid"):
                    return None, "spent"  # nothing runs in an organisation its sender did not see
                if not self.due(newest) and await self._accepted(newest):
                    return newest, ""
            return await self._refresh(newest, organisation or str(claims_of(newest.at).get("tid") or ""))

    async def _newest(self, held: Contents) -> Contents | str:
        """The newest session known for this one, or why there is none. The lock is held."""
        if self.store is not None:
            found = await self._record(held.id)
            return found if found and found.h == held.h else "signed_out"
        while True:
            at, result = self._kept.get(hashed(held.rt), (0.0, None))
            if result is None or self.clock() - at >= KEEP_SECONDS:
                return held
            if isinstance(result, str) or result.rt == held.rt:
                return result
            held = result

    def _keep(self, token: str, result: Contents | str) -> None:
        key, now = hashed(token), self.clock()
        self._kept.pop(key, None)
        self._kept[key] = (now, result)
        while len(self._kept) > KEEP_MAX or now - next(iter(self._kept.values()))[0] >= KEEP_SECONDS:
            self._kept.popitem(last=False)

    async def _accepted(self, held: Contents) -> bool:
        try:
            await self.realm.check(held.at)
        except InvalidToken:
            return False
        except Unavailable:  # nobody can say; the request finds out itself
            pass
        return True

    async def _refresh(self, held: Contents, organisation: str) -> tuple[Contents | None, str]:
        status, body = await self.realm.post("token_endpoint", {
            "grant_type": "refresh_token", "refresh_token": held.rt, "matura_tenant": organisation})
        if status != 200 or read_json(body) is None:
            outcome = refresh_outcome(status, body)
            if outcome == "unavailable":
                log.warning("matura: a refresh was answered %s", status)
            elif outcome in ("spent", "session_expired") and self.store is not None:
                await self.store.delete(held.id)
                outcome = "signed_out" if outcome == "spent" else outcome
            elif outcome == "spent":
                self._keep(held.rt, outcome)
            return None, outcome
        new = self.with_answer(held, body)
        before, after = claims_of(held.at), claims_of(new.at) if new else {}
        if (new is None or after.get("sub") != before.get("sub") or not after.get("tid")
                or organisation not in (after["tid"], after.get("tenant")) or not await self._accepted(new)):
            log.warning("matura: a refresh gave no token for the same person and the organisation asked for")
            await self._end(held)
            return None, "signed_out"
        if self.store is None:
            self._keep(held.rt, new)
        elif await self.store.get(held.id) is None:  # a back-channel logout was faster
            return None, "signed_out"
        else:
            await self.put(new)
        return new, ""

    # --- ending ---

    async def _end(self, held: Contents) -> None:
        if self.store is not None:
            await self.store.delete(held.id)
        else:
            self._keep(held.rt, "signed_out")

    async def sign_out(self, held: Contents, everywhere: bool) -> bool:
        """End the newest session known for this one, here and at the realm. False when the realm did not end its own."""
        return await self._finish(self._sign_out(held, everywhere))

    async def _sign_out(self, held: Contents, everywhere: bool) -> bool:
        async with self._lock(held):
            newest = await self._newest(held)
            if isinstance(newest, str):  # with "spent" another process holds the token that would end it at the realm
                return newest == "signed_out" or not everywhere
            await self._end(newest)
            if everywhere:
                status, _ = await self.realm.post("end_session_endpoint", {"refresh_token": newest.rt})
                return status is not None and 200 <= status <= 299
            status, _ = await self.realm.post("revocation_endpoint",
                                              {"token": newest.rt, "token_type_hint": "refresh_token"})
            if status != 200:
                log.warning("matura: the realm answered %s to a revocation", status)
            return True
