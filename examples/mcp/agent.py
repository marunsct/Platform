# SPDX-License-Identifier: Apache-2.0
"""An agent that adds a note and reads them all: ``python agent.py [--for TOKEN] "text of the note"``.

It asks Matura for a token of its own, or, with ``--for`` and a person's access token ("-" reads it from standard input),
for one in that person's name, which allows what both of them may do (docs/guide/agents.md). Settings: README.md.
"""

import argparse
import asyncio
import os
import sys

import httpx2
from mcp import Client, MCPError
from mcp.client.streamable_http import streamable_http_client


async def main(text: str, person: str) -> None:
    env = os.environ
    app, resource = env.get("MATURA_CLIENT_ID", "notes-mcp"), env.get("MCP_RESOURCE", "http://localhost:6012/mcp")
    form = {"client_id": env["AGENT_CLIENT_ID"], "client_secret": env["AGENT_CLIENT_SECRET"]}
    if person:
        kind = "urn:ietf:params:oauth:token-type:access_token"
        form |= {"grant_type": "urn:ietf:params:oauth:grant-type:token-exchange", "subject_token": person,
                 "subject_token_type": kind, "requested_token_type": kind, "audience": app}
    else:
        form |= {"grant_type": "client_credentials", "matura_app": app}
    async with httpx2.AsyncClient(timeout=30) as http:
        answer = (await http.post(env["MATURA_ISSUER"] + "/protocol/openid-connect/token", data=form)).json()
        if "access_token" not in answer:
            sys.exit(f"no token: {answer.get('error_description') or answer.get('error')}")
        http.headers["Authorization"] = f"Bearer {answer['access_token']}"  # for 5 minutes: then ask again
        async with Client(streamable_http_client(resource, http_client=http)) as notes:
            print("tools:", ", ".join(t.name for t in (await notes.list_tools()).tools))
            await notes.call_tool("add_note", {"text": text})
            print("notes:", (await notes.call_tool("list_notes")).structured_content["result"])


if __name__ == "__main__":
    options = argparse.ArgumentParser(description="Adds a note, and lists them.")
    options.add_argument("--for", dest="person", default="", metavar="TOKEN", help="act for the person of this token")
    options.add_argument("text")
    given = options.parse_args()
    try:
        asyncio.run(main(given.text, sys.stdin.read().strip() if given.person == "-" else given.person))
    except* MCPError as refused:
        while isinstance(refused, BaseExceptionGroup):
            refused = refused.exceptions[0]
        sys.exit(f"refused: {refused}")
