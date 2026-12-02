# SPDX-License-Identifier: Apache-2.0
"""Field encryption under tenant keys (technical specification §9.2).

A :class:`FieldCipher` gets a data key per tenant from maturad, encrypts fields with it locally (AES-256-GCM), and
stores the data key sealed under the tenant key inside each value, so it can be opened again later, and never again once
the tenant is deleted (crypto-shredding). Every Matura SDK reads and writes the same values::

    mfe1:<base64url wrapped data key>:<base64url nonce || ciphertext and tag>

(both without padding; the additional data is ``tenant:<tenant>|<aad>``).

::

    cipher = FieldCipher(api)                 # one per process; SyncFieldCipher for synchronous code
    sealed = await cipher.encrypt(tenant, email, f"users.email:{user_id}")
    email = (await cipher.decrypt(tenant, sealed, f"users.email:{user_id}")).decode()
"""

from __future__ import annotations

import asyncio
import base64
import binascii
import os
import re
import threading
import time
from collections import OrderedDict
from collections.abc import Callable
from dataclasses import dataclass
from typing import Any

from cryptography.exceptions import InvalidTag
from cryptography.hazmat.primitives.ciphers.aead import AESGCM

from .errors import MaturaAPIError

PREFIX = "mfe1:"
#: A key that opened values is used this long before maturad is asked again, so that a destroyed key stops working.
UNWRAPPED_FOR = 5 * 60.0
_NONCE = 12
_TAG = 16
_B64URL = re.compile(r"[A-Za-z0-9_-]+")


class FieldError(ValueError):
    """The value is not an encrypted field, was changed, or belongs to another tenant or place."""


class TenantKeyDestroyed(Exception):
    """The tenant was deleted and its keys destroyed: the value cannot be decrypted, ever."""


class TenantKeyUnavailable(Exception):
    """The tenant's own key-encryption key (BYOK) refused or was not reachable; try again later."""


def _key_error(exc: MaturaAPIError) -> Exception:
    if exc.status == 410:
        return TenantKeyDestroyed("the tenant's keys were destroyed")
    if exc.status == 503:
        return TenantKeyUnavailable("the tenant's own key is not available")
    return exc


def _encode(b: bytes) -> str:
    return base64.urlsafe_b64encode(b).rstrip(b"=").decode("ascii")


def _decode(s: str) -> bytes:
    if not _B64URL.fullmatch(s) or len(s) % 4 == 1:
        raise FieldError("not an encrypted field")
    try:
        return base64.urlsafe_b64decode(s + "=" * (-len(s) % 4))
    except binascii.Error:
        raise FieldError("not an encrypted field") from None


def _parse(value: str) -> tuple[str, bytes]:
    """The sealed data key (as text) and nonce || ciphertext of a value."""
    if not value.startswith(PREFIX):
        raise FieldError("not an encrypted field")
    wrapped, colon, body = value[len(PREFIX):].partition(":")
    if not colon:
        raise FieldError("not an encrypted field")
    _decode(wrapped)
    sealed = _decode(body)
    if len(sealed) < _NONCE + _TAG:
        raise FieldError("not an encrypted field")
    return wrapped, sealed


def _bytes(v: bytes | str) -> bytes:
    return v.encode() if isinstance(v, str) else bytes(v)


def _aad(tenant: str, aad: bytes | str) -> bytes:
    return b"tenant:" + tenant.encode() + b"|" + _bytes(aad)


def _seal(key: bytearray, wrapped: str, tenant: str, plaintext: bytes | str, aad: bytes | str) -> str:
    nonce = os.urandom(_NONCE)
    try:
        sealed = AESGCM(key).encrypt(nonce, _bytes(plaintext), _aad(tenant, aad))
    finally:
        _wipe(key)
    return PREFIX + wrapped + ":" + _encode(nonce + sealed)


def _open(key: bytearray, tenant: str, sealed: bytes, aad: bytes | str) -> bytes:
    try:
        return AESGCM(key).decrypt(sealed[:_NONCE], sealed[_NONCE:], _aad(tenant, aad))
    except InvalidTag:
        raise FieldError("the field was changed, or belongs to another tenant or place") from None
    finally:
        _wipe(key)


def _wipe(key: bytearray) -> None:
    key[:] = bytes(len(key))


@dataclass(eq=False)
class _Key:
    key: bytearray
    at: float
    wrapped: str = ""


@dataclass(eq=False)
class _Flight:
    """One request for a new data key, shared by everyone who asks while it runs."""

    done: Any  # an asyncio.Task or a threading.Event
    key: _Key | None = None
    error: Exception | None = None

    def result(self) -> tuple[bytearray, str]:
        if self.error is not None:
            raise self.error.with_traceback(None)
        if self.key is None:
            raise TenantKeyUnavailable("the request for a data key was interrupted; try again")
        return bytearray(self.key.key), self.key.wrapped


class _Cipher:
    """The data keys held. Plaintext data keys are kept in memory only: a tenant's key for new values for ``max_age``
    seconds, keys that opened values for 5 minutes, at most ``max_keys`` of each. A key that leaves the cache is
    overwritten (on a best-effort basis: Python and its libraries may have copied it)."""

    def __init__(self, api: Any, *, max_age: float = 3600.0, max_keys: int = 10_000,
                 clock: Callable[[], float] = time.monotonic):
        self.api = api
        self.max_age = max_age if max_age > 0 else 3600.0
        self.max_keys = max_keys if max_keys > 0 else 10_000
        self._clock = clock
        self._reset()

    def _reset(self) -> None:
        self._lock = threading.Lock()
        self._current: OrderedDict[str, _Key] = OrderedDict()  # tenant -> key for new values, oldest first
        self._minting: dict[str, _Flight] = {}
        self._recent: OrderedDict[tuple[str, str], _Key] = OrderedDict()  # (tenant, wrapped), used last at the end
        self._by_age: OrderedDict[tuple[str, str], None] = OrderedDict()  # unwrapped longest ago first
        self._forgets = 0  # so that an answer older than a forget is not kept

    def forget(self, tenant: str) -> None:
        """Drop and overwrite the cached keys of a tenant (on ``matura.tenant.deleted``). Other tenants' keys stay."""
        tenant = str(tenant)
        with self._lock:
            self._forgets += 1
            self._minting.pop(tenant, None)
            self._drop_current(tenant)
            for held in [k for k in self._recent if k[0] == tenant]:
                self._drop(held)

    def _held_current(self, tenant: str) -> tuple[bytearray, str] | None:
        k = self._current.get(tenant)
        if k is None or self._clock() - k.at >= self.max_age:
            return None
        return bytearray(k.key), k.wrapped

    def _drop_current(self, tenant: str) -> None:
        k = self._current.pop(tenant, None)
        if k is not None:
            _wipe(k.key)

    def _drop(self, held: tuple[str, str]) -> None:
        k = self._recent.pop(held, None)
        self._by_age.pop(held, None)
        if k is not None:
            _wipe(k.key)

    def _remember(self, held: tuple[str, str], key: bytearray) -> None:
        """Keep an opened data key, which the cache then owns. ``_lock`` is held."""
        now = self._clock()
        while self._by_age:
            oldest = next(iter(self._by_age))
            if now - self._recent[oldest].at < UNWRAPPED_FOR:
                break
            self._drop(oldest)
        self._drop(held)
        while len(self._recent) >= self.max_keys:
            self._drop(next(iter(self._recent)))
        self._recent[held] = _Key(key, now)
        self._by_age[held] = None

    def _held_opened(self, held: tuple[str, str]) -> bytearray | None:
        k = self._recent.get(held)
        if k is None or self._clock() - k.at >= UNWRAPPED_FOR:
            return None
        self._recent.move_to_end(held)
        return bytearray(k.key)

    def _minted(self, tenant: str, flight: _Flight, answer: dict[str, Any] | None) -> None:
        """Record how the request for a new data key ended, and keep the key unless the tenant was forgotten."""
        with self._lock:
            if answer is not None:
                flight.key = _Key(bytearray(answer["plaintext"]), self._clock(), _encode(answer["wrapped"]))
            if self._minting.get(tenant) is not flight:
                return
            del self._minting[tenant]
            if flight.key is None:
                return
            now = self._clock()
            for t, old in list(self._current.items()):
                if t == tenant or now - old.at >= self.max_age:
                    self._drop_current(t)
            while len(self._current) >= self.max_keys:
                self._drop_current(next(iter(self._current)))
            self._current[tenant] = _Key(bytearray(flight.key.key), flight.key.at, flight.key.wrapped)
            self._remember((tenant, flight.key.wrapped), bytearray(flight.key.key))

    def _keep_unwrapped(self, held: tuple[str, str], key: bytes, forgets: int) -> None:
        with self._lock:
            if self._forgets == forgets:
                self._remember(held, bytearray(key))


class FieldCipher(_Cipher):
    """Encrypts and decrypts fields of one app for any tenant, with a :class:`matura.MaturaAPI`. ``tenant`` is the
    tenant's id as the token carries it; ``aad`` binds a value to its place (say the table, column and row id), and
    :meth:`decrypt` must be given the same. For synchronous code, :class:`SyncFieldCipher`."""

    async def encrypt(self, tenant: str, plaintext: bytes | str, aad: bytes | str = b"") -> str:
        """A text value (``mfe1:…``) to store instead of ``plaintext``."""
        tenant = str(tenant)
        key, wrapped = await self._key_for(tenant)
        return _seal(key, wrapped, tenant, plaintext, aad)

    async def decrypt(self, tenant: str, value: str, aad: bytes | str = b"") -> bytes:
        """Open a value :meth:`encrypt` made for the same tenant and ``aad``. Raises :class:`FieldError`,
        :class:`TenantKeyDestroyed` or :class:`TenantKeyUnavailable`."""
        tenant = str(tenant)
        wrapped, sealed = _parse(value)
        held = (tenant, wrapped)
        with self._lock:
            key = self._held_opened(held)
            forgets = self._forgets
        if key is None:
            try:
                answer = await self.api.unwrap_data_key(tenant, _decode(wrapped))
            except MaturaAPIError as exc:
                raise _key_error(exc) from exc
            key = bytearray(answer)
            self._keep_unwrapped(held, answer, forgets)
        return _open(key, tenant, sealed, aad)

    async def _key_for(self, tenant: str) -> tuple[bytearray, str]:
        """The data key for the tenant's new values, asked for once however many callers ask at the same time."""
        loop = asyncio.get_running_loop()
        with self._lock:
            held = self._held_current(tenant)
            if held is not None:
                return held
            flight = self._minting.get(tenant)
            if flight is None or flight.done.done() or flight.done.get_loop() is not loop:
                flight = self._minting[tenant] = _Flight(None)
                # a task of its own: a caller that gives up must not fail the others who wait for this key
                flight.done = loop.create_task(self._mint(tenant, flight))
        await asyncio.shield(flight.done)
        return flight.result()

    async def _mint(self, tenant: str, flight: _Flight) -> None:
        answer = None
        try:
            answer = await asyncio.wait_for(self.api.new_data_key(tenant), 10.0)
        except MaturaAPIError as exc:
            flight.error = _key_error(exc)
        except Exception as exc:  # noqa: BLE001 - given to every caller that waits
            flight.error = exc
        finally:
            self._minted(tenant, flight, answer)


class SyncFieldCipher(_Cipher):
    """:class:`FieldCipher` for synchronous code, with a :class:`matura.SyncMaturaAPI`. Thread safe."""

    def __init__(self, api: Any, **options: Any):
        super().__init__(api, **options)
        self._pid = os.getpid()

    def _after_fork(self) -> None:
        if self._pid != os.getpid():  # a forked worker has none of its parent's threads, and fetches its own keys
            self._reset()
            self._pid = os.getpid()

    def encrypt(self, tenant: str, plaintext: bytes | str, aad: bytes | str = b"") -> str:
        """A text value (``mfe1:…``) to store instead of ``plaintext``."""
        self._after_fork()
        tenant = str(tenant)
        key, wrapped = self._key_for(tenant)
        return _seal(key, wrapped, tenant, plaintext, aad)

    def decrypt(self, tenant: str, value: str, aad: bytes | str = b"") -> bytes:
        """Open a value :meth:`encrypt` made for the same tenant and ``aad`` (see :meth:`FieldCipher.decrypt`)."""
        self._after_fork()
        tenant = str(tenant)
        wrapped, sealed = _parse(value)
        held = (tenant, wrapped)
        with self._lock:
            key = self._held_opened(held)
            forgets = self._forgets
        if key is None:
            try:
                answer = self.api.unwrap_data_key(tenant, _decode(wrapped))
            except MaturaAPIError as exc:
                raise _key_error(exc) from exc
            key = bytearray(answer)
            self._keep_unwrapped(held, answer, forgets)
        return _open(key, tenant, sealed, aad)

    def _key_for(self, tenant: str) -> tuple[bytearray, str]:
        with self._lock:
            held = self._held_current(tenant)
            if held is not None:
                return held
            flight = self._minting.get(tenant)
            mine = flight is None
            if flight is None:
                flight = self._minting[tenant] = _Flight(threading.Event())
        if not mine:
            flight.done.wait()
            return flight.result()
        answer = None
        try:
            answer = self.api.new_data_key(tenant)
        except MaturaAPIError as exc:
            flight.error = _key_error(exc)
        except Exception as exc:  # noqa: BLE001 - given to every caller that waits
            flight.error = exc
        finally:
            self._minted(tenant, flight, answer)
            flight.done.set()
        return flight.result()
