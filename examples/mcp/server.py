# SPDX-License-Identifier: Apache-2.0
"""Notes for agents: an MCP server protected by Matura, with two tools.

    list_notes    the organisation's notes; takes the permission note.read
    add_note      adds one; takes note.write

    /mcp                                         the server (streamable HTTP); every request carries a bearer token
    /.well-known/oauth-protected-resource/mcp    where a client learns which realm gives tokens for it (RFC 9728)
    /healthz                                     200 while the server runs

A token is for this server alone: never send the one a request brought on to another service. Notes live in this process's
memory: a sample. Settings: README.md.
"""

import os
from contextlib import asynccontextmanager
from urllib.parse import urlsplit

from fastapi import FastAPI
from matura import (InvalidToken, KeysUnavailable, Principal, Verifier, bearer, metadata_url, protected_resource_metadata,
                    www_authenticate)
from mcp import MCPError
from mcp.server import MCPServer
from mcp.server.mcpserver import Context
from mcp.server.transport_security import TransportSecuritySettings
from starlette.datastructures import MutableHeaders
from starlette.requests import Request
from starlette.responses import JSONResponse
from starlette.routing import Route

ISSUER = os.environ["MATURA_ISSUER"].rstrip("/")  # the realm, as tokens name it
INTERNAL = os.environ.get("MATURA_ISSUER_INTERNAL", ISSUER).rstrip("/")  # where this server reaches it
CLIENT_ID = os.environ["MATURA_CLIENT_ID"]  # tokens must be for this app
RESOURCE = os.environ.get("MCP_RESOURCE", "http://localhost:6012/mcp")  # this server's address, as in the manifest
REFUSED = -32000  # JSON-RPC's code for an error of the server's own

verifier = Verifier(ISSUER, CLIENT_ID, jwks_url=f"{INTERNAL}/protocol/openid-connect/certs")
notes: dict[str, list[str]] = {}  # by organisation id, which comes from the verified token and from nowhere else
mcp = MCPServer("notes", instructions="Short notes that the people and agents of one organisation share.")


def caller(ctx: Context, permission: str) -> Principal:
    """Who calls the tool. Every tool starts with this line: without the permission the call ends here."""
    state = ctx.request_context.request.state
    if not state.principal.has(permission):
        state.missing = permission
        raise MCPError(REFUSED, f"this takes the permission {permission}, which the token does not have")
    return state.principal


@mcp.tool()
async def list_notes(ctx: Context) -> list[str]:
    """List the organisation's notes, the oldest first."""
    return notes.get(caller(ctx, "note.read").tenant_id, [])


@mcp.tool()
async def add_note(text: str, ctx: Context) -> str:
    """Add a note of up to 500 characters."""
    organisation = caller(ctx, "note.write").tenant_id
    notes[organisation] = [*notes.get(organisation, []), text.strip()[:500]][-100:]
    return "Added."


class Protected:
    """Lets requests with a good token through to the MCP server, and tells the others where to get one."""

    def __init__(self, server):
        self.server = server

    async def __call__(self, scope, receive, send):
        request = Request(scope)
        try:
            token = bearer(request.headers.get("authorization"))
        except InvalidToken:
            return await refusal(401, "send an access token", www_authenticate(RESOURCE))(scope, receive, send)
        try:
            principal = await verifier.averify(token)
        except InvalidToken as e:
            challenge = www_authenticate(RESOURCE, error="invalid_token")
            return await refusal(401, str(e), challenge)(scope, receive, send)
        except KeysUnavailable as e:
            response = refusal(503, "tokens cannot be checked at the moment")
            response.headers["Retry-After"] = str(e.retry_after)
            return await response(scope, receive, send)
        if not principal.tenant_id:
            return await refusal(403, "the token is for no organisation")(scope, receive, send)
        request.state.principal, request.state.missing = principal, None

        async def answer(message):
            if message["type"] == "http.response.start" and request.state.missing:  # a tool refused: see caller
                message = {**message, "status": 403}
                MutableHeaders(scope=message)["WWW-Authenticate"] = www_authenticate(
                    RESOURCE, error="insufficient_scope", scope=request.state.missing)
            await send(message)

        await self.server(scope, receive, answer)


def refusal(status: int, message: str, challenge: str = "") -> JSONResponse:
    return JSONResponse({"jsonrpc": "2.0", "id": None, "error": {"code": REFUSED, "message": message}}, status,
                        {"WWW-Authenticate": challenge} if challenge else None)


where = urlsplit(RESOURCE)
# stateless: every request stands for itself, with its own token. One JSON answer, whose status is known when it starts
server = mcp.streamable_http_app(streamable_http_path=where.path, stateless_http=True, json_response=True,
                                 max_request_body_size=100_000,
                                 transport_security=TransportSecuritySettings(allowed_hosts=[where.netloc]))


@asynccontextmanager
async def lifespan(_: FastAPI):
    async with mcp.session_manager.run():
        yield


app = FastAPI(title="Notes for agents", docs_url=None, redoc_url=None, openapi_url=None, lifespan=lifespan)
app.router.routes.append(Route(where.path, Protected(server)))


@app.get(urlsplit(metadata_url(RESOURCE)).path)
async def metadata():
    return protected_resource_metadata(RESOURCE, [ISSUER], scopes_supported=["note.read", "note.write"],
                                       resource_name="Notes for agents")


@app.get("/healthz")
async def healthz():
    return {"status": "ok"}
