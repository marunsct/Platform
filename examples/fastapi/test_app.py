# SPDX-License-Identifier: Apache-2.0
"""The sample app against a fake realm, without Keycloak or maturad, and the twenty checks of the sign-in kit. From the
repository's root, with ``go build -o bin/ ./cmd/matura-conformance`` for the second:

    uv run --project sdk/python --locked pytest examples/fastapi
"""

import importlib.util
import os
import re
import socket
import subprocess
import sys
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
sys.path.insert(0, str(ROOT / "sdk/python/tests"))
from fake_realm import ACME, ANA, APP, SECRET, Browser, FakeRealm

pytestmark = pytest.mark.asyncio
PROGRAM = Path(os.environ.get("MATURA_CONFORMANCE") or ROOT / "bin" / "matura-conformance")
WRITER = {"perms": ["note.read", "note.write"]}


def load():
    """The app as uvicorn starts it: it reads its settings from the environment."""
    spec = importlib.util.spec_from_file_location("notes_app", HERE / "app.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module.app


@pytest.fixture
def realm(monkeypatch):
    fake = FakeRealm()
    for name, value in {"MATURA_ISSUER": fake.issuer, "MATURA_CLIENT_ID": "notes", "MATURA_APP_URL": APP,
                        "MATURA_SESSION_SECRET": SECRET, "MATURA_URL": fake.base}.items():
        monkeypatch.setenv(name, value)
    yield fake
    fake.close()


async def test_a_member_signs_in_and_reads(realm):
    b = Browser(load(), realm)
    start = await b.page("/")
    assert "<h1>Notes</h1>" in start.text and ">Sign in</a>" in start.text
    r = await b.page("/notes?from=portal")
    r = await b.page(b.at_realm(await b.page(r.headers["location"])))
    assert r.headers["location"] == "/notes?from=portal"
    r = await b.page("/notes")
    assert "<h1>Notes of Acme</h1>" in r.text and f"Signed in as {ANA['email']}" in r.text
    assert "Switch to Beta" in r.text and "Switch to Acme" not in r.text
    assert "Your role lets you read notes." in r.text and "New note" not in r.text
    assert r.headers["cache-control"] == "no-store"
    r = await b.post("/notes", text="x")
    assert r.status_code == 403 and r.headers["matura-error"] == "forbidden"
    assert (await b.data("/api/notes")).json() == {"organisation": ACME["tid"], "items": []}


async def test_signing_in_from_the_start_page_opens_the_notes(realm):
    assert (await Browser(load(), realm).sign_in()).headers["location"] == "/notes"


async def test_notes_stay_in_their_organisation(realm):
    realm.claims = WRITER
    b = Browser(load(), realm)
    await b.sign_in()
    r = await b.post("/notes", text="<b>plan</b>")
    assert r.status_code == 303 and r.headers["location"] == "/notes"
    assert "<li>&lt;b&gt;plan&lt;/b&gt;</li>" in (await b.page("/notes")).text
    r = await b.post("/auth/switch", organisation="beta")
    assert r.headers["location"] == "/notes"
    r = await b.page("/notes")
    assert "Notes of Beta" in r.text and "plan" not in r.text
    # the same for an agent's token
    token = realm.tokens(ACME)["access_token"]
    r = await b.send("GET", "/api/notes", {"Authorization": f"Bearer {token}"})
    assert r.json() == {"organisation": ACME["tid"], "items": ["<b>plan</b>"]}


async def test_a_note_comes_from_the_apps_own_page_and_is_short(realm):
    realm.claims = WRITER
    b = Browser(load(), realm)
    await b.sign_in()
    r = await b.post("/notes", {"Origin": "https://other.example"}, text="x")
    assert r.status_code == 403 and r.headers["matura-error"] == "cross_site"
    assert (await b.post("/notes", text="x" * 20_000)).status_code == 413
    await b.post("/notes", text="  ")
    assert (await b.data("/api/notes")).json()["items"] == []


async def test_deleting_takes_the_permission_and_a_second_factor(realm):
    b = Browser(load(), realm)
    await b.sign_in()
    assert (await b.page("/admin")).status_code == 403
    realm.claims = WRITER
    await b.sign_in()
    await b.post("/notes", text="plan")
    r = await b.page("/admin")
    assert "step_up=1" in r.headers["location"]
    assert (await b.post("/admin")).status_code == 401
    r = await b.page(b.at_realm(await b.page(r.headers["location"])))
    assert r.headers["location"] == "/admin"
    assert "Delete all notes" in (await b.page("/admin")).text
    assert (await b.post("/admin")).headers["location"] == "/notes"
    assert "No notes yet." in (await b.page("/notes")).text


async def test_the_page_works_without_the_list_of_organisations(realm):
    b = Browser(load(), realm)
    await b.sign_in()
    realm.down.add("tenants")
    r = await b.page("/notes")
    assert r.status_code == 200 and "<h1>Notes of acme</h1>" in r.text and "Switch to" not in r.text


async def test_sign_out(realm):
    b = Browser(load(), realm)
    await b.sign_in()
    r = await b.post("/auth/sign-out")
    assert r.headers["location"] == "/" and len(realm.named("logout")) == 1
    r = await b.data("/api/notes")
    assert r.status_code == 401 and r.json() == {"error": "signed_out", "sign_in_url": "/auth/sign-in"}


async def test_does_not_start_without_a_session_secret(realm, monkeypatch):
    monkeypatch.delenv("MATURA_SESSION_SECRET")
    with pytest.raises(ValueError, match="session_secret"):
        load()


@pytest.mark.skipif(not PROGRAM.exists() and os.environ.get("CI") != "true",
                    reason="bin/matura-conformance is not built")
async def test_the_twenty_checks():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
    checker = subprocess.Popen(
        [PROGRAM, "signin", "--app", f"http://localhost:{port}", "--issuer-addr", "127.0.0.1:0", "--client-id", "notes",
         "--page", "/notes", "--forbidden", "/admin", "--step-up", "/admin", "--api", "/api/notes"],
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    app = None
    try:
        line = next(x for x in checker.stdout if "MATURA_ISSUER=" in x)
        app = subprocess.Popen([sys.executable, "-m", "uvicorn", "--app-dir", str(HERE), "app:app", "--port", str(port),
                                "--log-level", "warning"], env=os.environ | dict(re.findall(r"(MATURA_\w+)=(\S+)", line)))
        said, _ = checker.communicate(timeout=120)
    finally:
        checker.kill()
        if app is not None:
            app.terminate()
            app.wait(10)
    assert "20 of 20 checks passed" in said, said
