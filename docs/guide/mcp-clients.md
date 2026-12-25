# Outside MCP clients: connect an AI assistant to an app

A member points an AI assistant, such as Claude, at the MCP server of an app on Matura. The assistant sends them to sign
in, Matura asks what it may do for them, and it is connected. Nobody registers the assistant beforehand.

This is **off** until an operator names the hosts such programs may come from, and then off in every organisation until its
owner turns it on.

## How it works

The program is known by the `https://` address of a document that describes it
([client ID metadata document](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/client-registration)),
which it sends as its client id. Keycloak reads the document, and only from the hosts you list. The token the program gets:

- is for one app, the one whose `auth.resources` names the `resource` the program asked for, in one organisation;
- holds the permissions the person ticked, cut at every token to what they may do then, and never a role;
- names the program: `act` is `{"kind": "client", "client_id": "https://…"}` ([contract §2](../spec/03-app-integration-contract.md));
- can be renewed until the connection ends: after 1, 7, 30 or 90 days, as the person chose.

The app's MCP server needs nothing more than [agents §5](agents.md#5-mcp-servers-keycloak-as-the-authorisation-server) says:
its resource in the manifest, the metadata, and the usual check of the token.

## Turn it on

1. **Operator: name the hosts.** One list, for maturad and for the realm:

   | Installation | Setting |
   |---|---|
   | Helm chart | `maturad.mcpClientHosts: [claude.ai]` |
   | Single server | `MATURA_MCP_CLIENT_HOSTS='claude.ai'` in `prod.env`, then `matura-compose up` |
   | Development stack | `MATURA_COMPOSE_MCP_CLIENT_HOSTS=claude.ai` in `deploy/compose/.env` |
   | Your own | `MATURA_MCP_CLIENT_HOSTS` for maturad, and `keycloak/update_realm.py --mcp-hosts claude.ai --apply` |

   Names are separated by commas; `*.example.com` stands for a domain and every name under it. Keycloak must run Matura's
   image of this release and reach these hosts over https. If you set `KC_FEATURES` yourself, keep `cimd` in it.

2. **Owner: let them in.** In the portal, **Settings › Security policy › Outside programs**. Only owners turn it on; admins may turn it off.

3. **Member: connect.** Give the program the address of the app's MCP server. After the sign-in, Matura's page shows the host
   the program comes from, the name it gives itself, where the answer goes, and the permissions, each with a box.

**List only hosts whose publisher you trust.** Whoever can put a file on a host can describe a program there, and Keycloak
fetches documents from it, also when its name leads to an address inside your network.

| Program | Hosts to list | Tested |
|---|---|---|
| The scripted client of Matura's CI | its own | in every CI run (`scripts/ci/test-keycloak.sh`) |
| Claude Code, Claude Desktop | `claude.ai` | not yet; hosts from Keycloak's guide |
| VS Code | `vscode.dev`, `code.visualstudio.com` | not yet; hosts from Keycloak's guide |
| ChatGPT | none | cannot connect: Keycloak 26.8 refuses its document |

## See and end what is connected

A person sees their connections under **My account › Connected programs**, and owners and admins those of the organisation
under **Agents › Connected programs**. **Disconnect** ends one at once: the program gets no more tokens, and those it holds
are revoked (an app that does not follow revocations takes them for five minutes at most). So does leaving the
organisation. Turning the organisation's switch off, or taking a host off the list, stops tokens and keeps the
connections; they work again when it is turned back on. The audit log has `outside_client.consent_granted` and
`outside_client.consent_withdrawn`.

A program that runs on the person's own computer is asked about at every sign-in, with a warning: any program there can say
that it is this one.

## What it does not do

- **No registration by the program itself** (RFC 7591), which the MCP specification has deprecated: a program that can do
  nothing else does not connect. Give it an [agent](agents.md) of the organisation instead.
- Keycloak's support for these documents is experimental in 26.8. Matura sets what the client may be on every reading of the
  document: the authorisation code with PKCE and nothing else, whatever the document asks for.
- A refusal at the sign-in reaches the program as `access_denied`; a connection that ended, as `invalid_grant` at its next
  token, on which it should send the person to sign in again.
