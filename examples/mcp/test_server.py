# SPDX-License-Identifier: Apache-2.0
"""The MCP server and its agent against a fake realm. From the repository's root:

    uv run --project examples/mcp --locked pytest examples/mcp
"""

import asyncio
import importlib.util
import os
import socket
import sys
import threading
import time
from pathlib import Path

import httpx
import pytest
import uvicorn

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parents[1] / "sdk/python/tests"))
from fake_realm import ACME, ANA, BETA, FakeRealm

READ, WRITE = ["note.read"], ["note.read", "note.write"]


def load(name):
    """A file of the example as Python starts it: it reads its settings from the environment."""
    spec = importlib.util.spec_from_file_location(f"notes_mcp_{name}", HERE / f"{name}.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@pytest.fixture
def realm(monkeypatch):
    fake = FakeRealm()
    fake.keys.audience = "notes-mcp"
    for name, value in {"MATURA_ISSUER": fake.issuer, "MATURA_CLIENT_ID": "notes-mcp"}.items():
        monkeypatch.setenv(name, value)
    monkeypatch.delenv("MATURA_ISSUER_INTERNAL", raising=False)
    yield fake
    fake.close()


@pytest.fixture
def served(realm, monkeypatch):
    """The server's address on this computer; an agent's settings are in the environment."""
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
    monkeypatch.setenv("MCP_RESOURCE", f"http://localhost:{port}/mcp")
    monkeypatch.setenv("AGENT_CLIENT_ID", "agent-1")
    monkeypatch.setenv("AGENT_CLIENT_SECRET", "s3cret&more")
    server = uvicorn.Server(uvicorn.Config(load("server").app, port=port, log_level="warning"))
    thread = threading.Thread(target=server.run, daemon=True)
    thread.start()
    while not server.started:
        time.sleep(0.02)
    yield f"http://localhost:{port}"
    server.should_exit = True
    thread.join(10)


@pytest.fixture
def http(served):
    return httpx.AsyncClient(base_url=served)


def metadata(served):
    return served + "/.well-known/oauth-protected-resource/mcp"


def token(realm, perms, org=ACME, **more):
    return realm.keys.token(ANA["sub"], tenant_id=org["tid"], tenant=org["tenant"], perms=perms, **more)


async def call(http, access_token, method="tools/list", **params):
    headers = {"Accept": "application/json, text/event-stream"}
    if access_token:
        headers["Authorization"] = f"Bearer {access_token}"
    return await http.post("/mcp", json={"jsonrpc": "2.0", "id": 1, "method": method, "params": params}, headers=headers)


async def tool(http, access_token, name, **arguments):
    return await call(http, access_token, "tools/call", name=name, arguments=arguments)


async def test_the_metadata_names_the_resource_and_the_issuer(realm, served, http):
    r = await http.get(metadata(served))
    assert r.status_code == 200
    assert r.json()["resource"] == served + "/mcp" and r.json()["authorization_servers"] == [realm.issuer]
    assert r.json()["scopes_supported"] == ["note.read", "note.write"]


async def test_no_token_gets_the_challenge(served, http):
    r = await call(http, "")
    assert r.status_code == 401
    assert r.headers["www-authenticate"] == f'Bearer resource_metadata="{metadata(served)}"'
    assert (await http.get("/mcp")).status_code == 401
    assert (await http.get("/healthz")).status_code == 200


async def test_a_token_that_is_not_for_this_server_is_refused(realm, served, http):
    other = FakeRealm(realm.issuer)  # signs with another key
    other.close()
    for bad in (token(realm, WRITE, audience="notes"), token(realm, WRITE, ttl=-60),
                other.keys.token(ANA["sub"], tenant_id=ACME["tid"], audience="notes-mcp", perms=WRITE), "x"):
        r = await call(http, bad)
        assert r.status_code == 401 and 'error="invalid_token"' in r.headers["www-authenticate"]
        assert metadata(served) in r.headers["www-authenticate"]
    r = await call(http, realm.keys.token(ANA["sub"], perms=WRITE))  # of nobody's organisation
    assert r.status_code == 403


async def test_the_tools_check_permissions_and_keep_to_the_organisation(realm, http):
    r = await call(http, token(realm, READ))
    assert r.status_code == 200 and {t["name"] for t in r.json()["result"]["tools"]} == {"list_notes", "add_note"}
    r = await tool(http, token(realm, WRITE), "add_note", text="plan")
    assert r.status_code == 200 and not r.json()["result"].get("isError")
    r = await tool(http, token(realm, READ), "list_notes")
    assert r.json()["result"]["structuredContent"] == {"result": ["plan"]}
    r = await tool(http, token(realm, READ, BETA), "list_notes")
    assert r.json()["result"]["structuredContent"] == {"result": []}


async def test_adding_without_the_permission_names_what_it_takes(realm, served, http):
    r = await tool(http, token(realm, READ), "add_note", text="no")
    assert r.status_code == 403
    challenge = r.headers["www-authenticate"]
    assert 'error="insufficient_scope"' in challenge and 'scope="note.write"' in challenge and metadata(served) in challenge
    assert "note.write" in r.json()["error"]["message"] and r.json()["id"] == 1  # MCP clients show this one
    assert (await tool(http, token(realm, []), "list_notes")).headers["www-authenticate"].endswith('scope="note.read"')
    r = await tool(http, token(realm, READ), "list_notes")
    assert r.json()["result"]["structuredContent"] == {"result": []}


async def test_realm_keys_not_available(realm, http):
    realm.down.add("certs")
    r = await call(http, token(realm, READ))
    assert r.status_code == 503 and int(r.headers["retry-after"]) > 0


async def test_does_not_start_without_its_settings(realm, monkeypatch):
    monkeypatch.delenv("MATURA_ISSUER")
    with pytest.raises(KeyError, match="MATURA_ISSUER"):
        load("server")


# --- the agent ---


async def agent(*arguments):
    process = await asyncio.create_subprocess_exec(sys.executable, str(HERE / "agent.py"), *arguments, env=os.environ,
                                                   stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.STDOUT)
    said, _ = await asyncio.wait_for(process.communicate(), 60)
    return process.returncode, said.decode()


async def test_the_agent_calls_both_tools(realm, served):
    realm.token_answers = [(200, {"access_token": token(realm, WRITE, kind="agent")})]
    code, said = await agent("plan the launch")
    assert code == 0 and "plan the launch" in said, said
    assert realm.named("token") == [{"grant_type": "client_credentials", "client_id": "agent-1", "client_secret": "s3cret&more",
                                     "matura_app": "notes-mcp", "authorization": ""}]


async def test_the_agent_acts_for_a_person_with_no_more_than_the_person_may(realm, served):
    realm.token_answers = [(200, {"access_token": token(realm, READ, act={"sub": "a", "kind": "agent"})})]
    code, said = await agent("--for", "ana's token", "plan the launch")
    asked = realm.named("token")[0]
    assert asked["grant_type"].endswith(":token-exchange") and asked["subject_token"] == "ana's token"
    assert asked["audience"] == "notes-mcp"
    assert code == 1 and "note.write" in said and "Traceback" not in said, said


async def test_the_agent_says_why_it_got_no_token(realm, served):
    realm.token_answers = [(400, {"error": "access_denied", "error_description": "app_not_enabled"})]
    code, said = await agent("x")
    assert code == 1 and "app_not_enabled" in said and "Traceback" not in said and "s3cret" not in said, said
