# SPDX-License-Identifier: Apache-2.0
"""Fetching the realm's keys: cached, rotated, and kept through an outage (as in the Go and TypeScript SDKs)."""

import json
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import pytest

from matura import InvalidToken, Verifier
from matura.testing import FakeIssuer
from matura.tokens import KeysUnavailable


class Realm:
    """A certs endpoint serving ``keys``; ``mode`` is "up", "down" (503), "garbage" or "hang"."""

    def __init__(self, keys):
        self.keys, self.mode, self.fetches = keys, "up", 0
        self.release = threading.Event()
        realm = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                realm.fetches += 1
                if realm.mode == "hang":
                    realm.release.wait(10)
                    if realm.mode == "hang":  # released while still hanging: no answer
                        return
                self.send_response(503 if realm.mode == "down" else 200)
                self.end_headers()
                self.wfile.write(b"<html>" if realm.mode == "garbage" else json.dumps(realm.keys).encode())

            def log_message(self, *a):
                pass

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_port}/certs"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self):
        self.release.set()
        self.server.shutdown()
        self.server.server_close()


@pytest.fixture
def issuers():
    a = FakeIssuer(audience="notes")
    return a, FakeIssuer(issuer=a.issuer, audience="notes")


@pytest.fixture
def realm(issuers):
    r = Realm(issuers[0].jwks)
    yield r
    r.close()


def verifier(issuer, url, clock, **kw):
    return Verifier(issuer.issuer, "notes", jwks_url=url, clock=lambda: clock[0], **kw)


@pytest.mark.parametrize("outage", ["down", "garbage", "hang"])
def test_known_keys_keep_working_through_an_outage(issuers, realm, outage):
    a, stranger = issuers
    clock = [1000.0]
    v = verifier(a, realm.url, clock, jwks_timeout=0.5)
    token = a.token()
    v.verify(token)
    v.verify(token)
    assert realm.fetches == 1, "keys are cached"

    realm.mode = outage
    clock[0] += 301  # the cache expired and the endpoint is gone
    for _ in range(3):
        v.verify(token)
        with pytest.raises(InvalidToken, match="unknown key"):
            v.verify(stranger.token())
    assert realm.fetches == 2, "one attempt per back-off window"
    clock[0] += 11
    v.verify(token)
    assert realm.fetches == 3


def test_rotation_refetches_at_most_every_interval(issuers, realm):
    a, b = issuers
    clock = [1000.0]
    v = verifier(a, realm.url, clock)
    v.verify(a.token())
    realm.keys = b.jwks
    with pytest.raises(InvalidToken):
        v.verify(b.token())  # too soon after the last fetch
    assert realm.fetches == 1
    clock[0] += 11
    v.verify(b.token())
    assert realm.fetches == 2


def test_without_any_key_the_endpoint_is_asked_once_per_window(issuers, realm):
    a, _ = issuers
    clock = [1000.0]
    v = verifier(a, realm.url, clock)
    realm.mode = "down"
    for _ in range(4):
        with pytest.raises(KeysUnavailable, match="cannot find the token's signing key") as refused:
            v.verify(a.token())
        assert not isinstance(refused.value, InvalidToken)
        assert refused.value.retry_after == 10
    assert realm.fetches == 1
    realm.mode = "up"
    clock[0] += 11
    v.verify(a.token())
    assert realm.fetches == 2


def test_a_hanging_endpoint_does_not_hold_callers_with_a_known_key(issuers, realm):
    a, _ = issuers
    clock = [1000.0]
    v = verifier(a, realm.url, clock, jwks_timeout=5)
    token = a.token()
    v.verify(token)
    realm.mode = "hang"
    clock[0] += 301
    first = threading.Thread(target=v.verify, args=(token,))
    first.start()
    deadline = time.monotonic() + 5
    while realm.fetches < 2 and time.monotonic() < deadline:
        time.sleep(0.01)
    start = time.monotonic()
    v.verify(token)
    assert time.monotonic() - start < 1
    realm.release.set()
    first.join(10)
    assert not first.is_alive()


def test_an_unknown_kid_does_not_wait_long_for_a_hanging_fetch(issuers, realm):
    a, stranger = issuers
    clock = [1000.0]
    v = verifier(a, realm.url, clock, jwks_timeout=8, jwks_unknown_kid_wait=0.3)
    token = a.token()
    v.verify(token)
    realm.mode = "hang"
    clock[0] += 301

    def junk():
        with pytest.raises(InvalidToken, match="unknown key"):
            v.verify(stranger.token())

    first = threading.Thread(target=junk)  # the caller that makes the fetch
    first.start()
    deadline = time.monotonic() + 5
    while realm.fetches < 2 and time.monotonic() < deadline:
        time.sleep(0.01)
    start = time.monotonic()
    junk()
    took = time.monotonic() - start
    assert 0.25 <= took < 2, took
    assert realm.fetches == 2
    realm.release.set()
    first.join(10)
    assert not first.is_alive()


def test_a_first_fetch_is_waited_for(issuers, realm):
    a, _ = issuers
    v = verifier(a, realm.url, [1000.0], jwks_unknown_kid_wait=0.05)
    realm.mode = "hang"
    done = []
    threads = [threading.Thread(target=lambda: done.append(v.verify(a.token()))) for _ in range(3)]
    for t in threads:
        t.start()
    time.sleep(0.3)  # longer than an unknown kid waits when there are keys
    assert not done
    realm.mode = "up"
    realm.release.set()  # the hanging fetch is answered
    for t in threads:
        t.join(10)
        assert not t.is_alive()
    assert len(done) == 3 and realm.fetches == 1
