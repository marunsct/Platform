# Examples

Small apps to run and to copy from. The web apps are the same one, "Notes", in each stack: the same addresses (`/`, `/notes`,
`/admin`, `/api/notes`, `/healthz`), pages and permissions.

| Example | Stack | Port | Shows |
|---|---|---|---|
| [`fastapi`](fastapi/README.md) | Python, FastAPI | 6010 | sign-in, switching organisation, permissions, a second factor; `make quickstart` starts it |
| [`go`](go/README.md) | Go, `net/http` | 6011 | the same |
| [`mcp`](mcp/README.md) | Python, FastAPI, MCP | 6012 | an MCP server that agents call with Matura's tokens, and such an agent |
| [`nextjs`](nextjs/README.md) | TypeScript, Next.js | 6013 | the same as `fastapi`, with server actions and the React components |
| [`express`](express/README.md) | JavaScript, Express | 6014 | the same as `fastapi` |

Each has a `matura.yaml` that registers it, a `Dockerfile` (built from the repository's root), tests that need neither
Matura nor Keycloak, and no secret: a web app does not start until you make its `MATURA_SESSION_SECRET`.

They are samples: what people write stays in memory and is gone after a restart. For real data see
[designing an app](../docs/guide/designing-apps-for-matura.md). To use Matura in an app you have, start with
[the developer guide](../docs/user-guide/developers.md).
