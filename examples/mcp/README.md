# Notes for agents: an MCP server protected by Matura

| File | Holds |
|---|---|
| [`server.py`](server.py) | the server: two tools, `list_notes` (takes `note.read`) and `add_note` (`note.write`), and the check of every token |
| [`agent.py`](agent.py) | an agent: gets a token, calls both tools |
| [`matura.yaml`](matura.yaml) | the manifest: the permissions, the roles, and the server's address in `auth.resources` |

FastAPI, the Matura SDK, and the [Model Context Protocol's Python library](https://pypi.org/project/mcp/) (MIT), at the
versions of `uv.lock`.

## Run it against the quick start

From the repository's root, with [uv](https://docs.astral.sh/uv/) and Go (for the `matura` command):

1. `make quickstart`, then as the operator Olga (the quick start prints the passwords) `go run ./cmd/matura login` and
   `go run ./cmd/matura app apply examples/mcp/matura.yaml`.
2. At http://localhost:6001/portal/ as Ana: enable **Notes (MCP)** under **App access**, then create an agent under
   **Agents** with the role `writer` in it. Its client id and secret are shown once.
3. Start the server, which keeps no secret:

   ```sh
   export MATURA_ISSUER=http://localhost:6002/realms/matura MATURA_CLIENT_ID=notes-mcp
   uv run --project examples/mcp uvicorn --app-dir examples/mcp server:app --port 6012
   ```

4. In another terminal, with the same two settings, run the agent:

   ```sh
   export AGENT_CLIENT_ID=agent-… AGENT_CLIENT_SECRET=…
   uv run --project examples/mcp examples/mcp/agent.py "Plan the launch"
   ```

With the role `reader` the same command is refused: `add_note` needs `note.write`. `--for <token>` (`-` reads it from
standard input) acts for a person, with what both may do; the person's token must name the agent as an audience
([agents guide §3](../../docs/guide/agents.md#3-acting-for-a-person-delegation-rfc-8693)).

`MCP_RESOURCE` is the server's own address as clients use it (`http://localhost:6012/mcp`); the manifest lists the same.
Tests: `uv run --project examples/mcp --locked pytest examples/mcp`.

## Before you copy it

- **Never send on the token a request brought.** It is for this server. To call another service, get a token for that one.
- Every request carries its own token and is checked by itself; there is no MCP session to steal. A call without the
  permission gets 403 with `insufficient_scope` and the permission's name.
- Notes live in one process's memory. A real server keeps them in its database, with the organisation's id on every row,
  and the [contract tables](../../docs/guide/designing-apps-for-matura.md) beside them.
- Serve it over HTTPS. A revoked token is accepted until it ends, at most 5 minutes, unless the server
  [follows revocations](../../sdk/python/README.md).
