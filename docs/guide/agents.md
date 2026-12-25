# Agents and service accounts

This guide is for tenant administrators who give scripts, integrations and AI agents their own identity, and for app
developers whose apps accept calls from them, including apps that expose an MCP server. Reference: [technical
specification §20](../spec/02-technical-specification.md#20-agent-identity-ts15) and [contract
§2](../spec/03-app-integration-contract.md#2-the-access-token).

Two kinds of non-human principal belong to a tenant:

| Kind | For | Acts |
|---|---|---|
| `service` | scripts, integrations, CI jobs | as itself |
| `agent` | AI agents | as itself, or for a person who delegates to it |

Each is a Keycloak confidential client. Its tokens carry the tenant, roles and permissions like a person's, plus
`kind`. A token an agent gets for a person carries the person as `sub`, the agent in `act`, and only the permissions
both of them have.

## 1. Create an agent

Owners and admins create agents. Grants work as for people: name an app and one of its roles.

```sh
curl -X POST "$MATURA/v1/tenants/$TID/agents" -H "Authorization: Bearer $TOKEN" \
     -H 'Content-Type: application/json' -d '{
       "kind": "agent", "name": "Report bot", "description": "Writes the weekly report",
       "expires_at": "2027-01-31T00:00:00Z",
       "grants": [{"app": "agentcanvas", "role": "runner"}]}'
# → {"id": "9a1a…", "client_id": "agent-3f9c2a1b7d4e", "client_secret": "kq7…",
#    "token_endpoint": "https://id.example.com/realms/matura/protocol/openid-connect/token", "grants": […], …}
```

- **The secret is shown once.** Store it in the agent's secret store. Matura does not keep a copy.
- `owner_id` is the person responsible for the agent. The default is you.
- After `expires_at`, no token is issued for the agent or on its behalf.
- Add or remove roles later on the portal's **Agents** page (**Change roles**), or with
  `POST /v1/tenants/{tid}/grants` (`user_id` = the agent's `id`) and `DELETE …/grants/{id}`.
- The plan's `max_agents` limits how many agents and service accounts a tenant has. Agents do not count as members.

Manage it:

| Do | Call |
|---|---|
| List or read | `GET …/agents`, `GET …/agents/{id}` |
| Rename, change owner or expiry | `PATCH …/agents/{id}` with `name`, `description`, `owner_id`, `expires_at` (null removes it) |
| **Stop it now** (kill switch) | `PATCH …/agents/{id}` with `{"status": "deactivated"}`; `"active"` turns it back on |
| Rotate the secret | `POST …/agents/{id}:rotate-secret` (the old secret stops at once) |
| Delete | `DELETE …/agents/{id}` |

Deactivation stops new tokens at once. This covers the agent's own tokens and tokens for people it acts for. Tokens
already issued are revoked at once; an app that does not follow revocations accepts them for up to 5 minutes. Every change is in the tenant's audit log (`agent.*`).

### What an agent did

On the portal's **Agents** page, **Activity** shows what the agent did and for whom, what was refused, who allowed it to act
for them, and what people decided about it. By API: `GET …/audit?actor=<agent id>` (`&outcome=refused` for refusals), `GET
…/agents/{id}/consents` and `GET …/agents/{id}/oversight`.

- What it does **inside an app** is there when the app [reports it](#6-human-oversight-and-your-apps-own-actions).
- A token that Matura refuses is recorded as `agent.token_refused` with the reason. After the first five for one reason
  and person, one a minute is. What Keycloak refuses itself is not there: a wrong secret, or a deactivated agent.
- Tokens that are issued are not listed; `last_token_at` says when the last one was, to within five minutes.

## 2. The agent's own token

Use the client-credentials grant. Name the app with `matura_app`, `audience` or `resource`: by its slug, its client id
or one of its resources. A slug works for an app the agent has a role in; if it is also another app's client id, it
means that other app. Leave the name out when the agent has roles in one app only. The token's `aud` is the app's client
id.

```sh
curl -s "$TOKEN_ENDPOINT" -d grant_type=client_credentials \
     -d client_id=agent-3f9c2a1b7d4e -d client_secret="$SECRET" -d matura_app=agentcanvas
```

```json
{"sub": "9a1a…", "azp": "agent-3f9c2a1b7d4e", "aud": "agentcanvas", "kind": "agent",
 "tid": "…", "tenant": "acme", "troles": ["member"], "roles": ["runner"], "perms": ["run.start", "workflow.read"]}
```

## 3. Acting for a person (delegation, RFC 8693)

The agent exchanges a person's access token for one in that person's name. It uses Keycloak's standard token
exchange, which Matura turns on for every agent client:

```sh
curl -s "$TOKEN_ENDPOINT" -d grant_type=urn:ietf:params:oauth:grant-type:token-exchange \
     -d client_id=agent-3f9c2a1b7d4e -d client_secret="$SECRET" \
     -d subject_token="$USER_ACCESS_TOKEN" -d subject_token_type=urn:ietf:params:oauth:token-type:access_token \
     -d requested_token_type=urn:ietf:params:oauth:token-type:access_token -d audience=agentcanvas
```

```json
{"sub": "<Ana>", "azp": "agent-3f9c2a1b7d4e", "aud": "agentcanvas", "kind": "human",
 "act": {"sub": "9a1a…", "kind": "agent", "client_id": "agent-3f9c2a1b7d4e"},
 "roles": ["viewer"], "perms": ["workflow.read"]}
```

- **Permissions are the intersection.** If Ana may read and write workflows and the agent may read workflows and
  start runs, the token allows reading workflows only. An owner's `*` gives the agent's own permissions. The token
  has the tenant role only when both share it, so it has none for an owner. Delegated tokens never manage the tenant.
- **Ana must be an active member of the agent's tenant.** Her organisation's session limits still apply.
- **Keycloak lets the agent exchange a token only if the agent is in that token's audience.** There are three ways:
  - **The app's manifest says so:** `"auth": {"delegation": "organisation_agents"}`. A person's token for the app then
    names the AI agents of their organisation that are active and hold a role in the app, from the next sign-in or
    refresh on. Service accounts and other organisations' agents are never named. A token names 20 agents at most, the
    oldest; with more, the newest cannot exchange tokens and maturad's log says so. `aud` is then an array
    (`["agentcanvas", "agent-3f9c2a1b7d4e"]`), which the SDKs accept.
  - The person signs in to the agent's client.
  - The app's client in Keycloak adds one agent as an audience: an `oidc-audience-mapper` with
    `included.client.audience` set to the agent's client id. With the manifest setting it is not needed.
- **An app that turns delegation on** gives an agent a person's token only for that person's own request, and only the
  access token: a refresh token used a second time ends the person's sign-in to the app. Set `"consent": "required"`
  on the agents of such an app, so that each person decides.

- **Consent.** Create the agent with `"consent": "required"` (or `PATCH` it later) and it gets a delegated token
  for Ana only after she approves it. Until then token requests fail with `consent_required`, whose description
  names the consent screen: send Ana to `<maturad>/agents/consent?client_id=<agent client id>`. There she sees what
  the agent could do for her in each app, can untick permissions and pick an expiry, and allows or refuses it. What
  she unticks in one app stays allowed in another only if it is ticked there. A narrowed consent gives tokens with
  only the `perms` she allowed in the token's app and no `roles`; an app with nothing ticked gets a token without
  permissions. A page of your own sends the same as `POST /v1/me/consents`
  `{"client_id": …, "apps": [{"app": "agentcanvas", "permissions": ["workflow.read"]}]}`, with the `slug` of each app
  in `GET /v1/me/consent-request`; `permissions` in place of `apps` allows the same names in every app. She lists and withdraws her consents with
  `GET /v1/me/consents` and `DELETE /v1/me/consents/{id}`; admins see and withdraw them under
  `/v1/tenants/{tid}/agents/{id}/consents`. Withdrawing stops new tokens and revokes the ones the agent holds for
  her at once (technical specification §21). With `"consent": "implicit"` (the default) the admin who created the
  agent approved it for every member.

## 4. Checking agent tokens in an app

Nothing changes for permission checks. Check `perms` as for a person. The SDKs also expose who is acting:

```python
p = verifier.verify(token)
p.kind            # "human", "service" or "agent"
p.actor           # Actor(sub=…, kind="agent", client_id=…) on a delegated token, else None; kind "client": an outside program
p.is_delegated
```

```ts
p.kind; p.actor?.sub; p.isDelegated;
```

```go
p.Kind; p.Actor /* *matura.Actor or nil */; p.IsDelegated()
```

Record both identities in your own audit trail. For example: "Report bot (agent) for Ana: exported workflow 12".
Agents appear in `matura_user` with their `kind`, and in `matura_membership` and `matura_role_grant` like people.
Other languages read the `kind` and `act` claims directly. The [test vectors](../contract/test-vectors.json) include
an agent token and a delegated token.

maturad's own audit log records delegated calls to its API with `actor.kind: "agent"`, `actor.id` = the agent, and
`actor.on_behalf_of` = the person. Filtering by the person's id (`?actor=`) also finds what agents did for them.

## 5. MCP servers: Keycloak as the authorisation server

An app that exposes an MCP server, or any API that agents call, is an OAuth protected resource. MCP clients find out
where to get tokens from the resource's metadata ([RFC 9728](https://www.rfc-editor.org/rfc/rfc9728)).

1. **Name the resource in the app's manifest.** Then a token request with `resource=<its URL>` gets a token for the
   app, with the app's client id in `aud`:

   ```json
   {"slug": "agentcanvas", "auth": {"redirect_uris": ["…"], "resources": ["https://canvas.example.com/mcp"]}, …}
   ```

2. **Serve the metadata** at `/.well-known/oauth-protected-resource` plus the resource's path, and point 401 answers
   at it. The SDKs build both:

   ```python
   from matura import protected_resource_metadata, metadata_url, www_authenticate

   RESOURCE = "https://canvas.example.com/mcp"
   ISSUER = "https://id.example.com/realms/matura"

   @app.get("/.well-known/oauth-protected-resource/mcp")
   def prm():
       return protected_resource_metadata(RESOURCE, [ISSUER], resource_name="AgentCanvas MCP")

   # on a missing or invalid token:
   raise HTTPException(401, headers={"WWW-Authenticate": www_authenticate(RESOURCE)})
   # → Bearer resource_metadata="https://canvas.example.com/.well-known/oauth-protected-resource/mcp"
   ```

   TypeScript: `protectedResourceMetadata(resource, [issuer])`, `wwwAuthenticate(resource)`, `metadataUrl(resource)`.
   Go: `matura.NewResourceMetadata(resource, issuer)`, `matura.WWWAuthenticate(resource, matura.Challenge{})`,
   `matura.MetadataURL(resource)`.

3. **Verify tokens as usual.** Use the app's client id as the audience (the SDK `Verifier`), then check `perms`. A
   token missing a permission gets 403. You may add `error="insufficient_scope"` to the challenge.

The client reads the metadata and then Keycloak's discovery document at
`<issuer>/.well-known/openid-configuration`. It gets a token in one of two ways:

- as the agent itself, with client credentials;
- for a person, with the authorisation-code flow or the token exchange in §3.

A program that nobody registered, such as an AI assistant a member uses, can connect too once the installation and the
organisation allow it: [outside MCP clients](mcp-clients.md).

maturad does the same for its own API. `GET /.well-known/oauth-protected-resource` names the realm, and maturad's
401 answers point to it. An agent asks for `audience=<MATURA_AUDIENCE>` (default `matura-api`) to call maturad. On
maturad's API, agents act as tenant members and never as admins or operators.

A token for maturad, the agent's own or a delegated one, works only in the agent's organisation (403
`token-tenant-mismatch` elsewhere). It cannot act on the person's account (sessions, second factors, consents,
export, erasure), create an organisation, accept an invitation or leave an organisation: the person does those
themselves.

## 6. Human oversight and your app's own actions

When a person approves, rejects, overrides, interrupts or stops something an agent did, have the app record it:

```sh
curl -u "$APP_ID:$APP_SECRET" -X POST "$MATURA/v1/apps/agentcanvas/tenants/$TID/oversight" -d '{
  "id": "run-42-approval", "kind": "approval", "agent_id": "'$AGENT'", "person_id": "'$ANA'",
  "action": "send the weekly report to the board"}'
```

The record lands in the tenant's audit log, with the person as actor and the EU AI Act articles it evidences
(Art. 12, 14 and 26). A tenant with agents keeps its audit log at least six months. Readiness reports whether
every agent has an owner and whether oversight is recorded.

**Ask a person first.** When an agent may prepare something but a person decides, such as sending a mail or paying, have
the app ask before it acts. Which actions need this is for your app's code to say:

```python
await api.request_approval(p.tenant_id, id=run.id, person=p.user_id, agent=p.actor.sub,
                           permission="report.send", summary="Send the weekly report to the board")
if await api.approved(p.tenant_id, run.id):      # waits for the answer, and uses it
    send(report)
```

TypeScript: `requestApproval` and `approved`; Go: `RequestApproval` and `Approved`. Without an SDK:

| Call under `/v1/apps/{app}/tenants/{tid}` | Answer |
|---|---|
| `POST /approvals` `{id, person_id, agent_id, permission, summary, expires_in}` | 201 with `state`, `expires_at` and `url`, where the person answers. The same `id` again: 200, as it is now |
| `GET /approvals/{id}` | `state`: `pending`, `approved`, `refused`, `expired` or `used` |
| `POST /approvals/{id}:use` | 200 once: act now. Otherwise 409 `approval-not-usable` with `state` |

- **Who answers:** only the person named, signed in to the portal; not an admin in their place, and never the agent. They
  need the permission themselves, in the whole organisation (a role in one workspace is not enough), and so does the agent.
- **What they see:** "Report bot (agent) wants to use **report.send** in AgentCanvas, in Acme", and below it "AgentCanvas
  says:" with your `summary`: one line of 200 characters, never a link. They find it under **My account**, by a line on
  the pages where they land, and by mail when a mail server is set (one a minute at most). Show them `url` in your app too.
- **How long:** `expires_in` is 60 to 86,400 seconds, 600 by default, for the answer and its use together. People away from
  the browser take longer than ten minutes.
- **Act only on a 200 from `:use`**, right before the action. Seeing `approved` is not enough: two workers may both see it. `:use`
  also checks again that the person and the agent still hold the permission, so switching the agent off stops it. Without
  an SDK, send no `Idempotency-Key` with `:use`, or a new one for each action: a repeated key repeats the first answer.
- **The event** `matura.approval.decided` tells your app at once; the SDK helpers otherwise ask every 2 seconds.
- **Limits:** 12 requests a minute for each app and organisation, 24 at once; 20 waiting for one person in an organisation.

The answer is an oversight record as above, written by Matura: `answered_in` is `matura` in its data, which an app's own
record cannot have. **It proves that this person approved these words, not what your app then did.** Matura cannot stop an
app that acts without asking, and there is no record then.

**Your app's own actions.** Matura records what happens at Matura. What people and agents do inside your app appears in
the organisation's audit log when your app writes it there:

```sh
curl -u "$APP_ID:$APP_SECRET" -X POST "$MATURA/v1/apps/agentcanvas/tenants/$TID/audit" \
     -H 'Idempotency-Key: run-42' -d '{"events": [{
  "id": "run-42-export", "name": "workflow.exported", "summary": "Exported workflow 12 as PDF",
  "for": "'$ANA'", "agent": "'$AGENT'", "data": {"workflow": 12}}]}'
```

The portal shows "AgentCanvas: Report bot (agent) for Ana Ito: Exported workflow 12 as PDF." The action is
`app.event.agentcanvas.workflow.exported`. Who did it:

| The event names | Actor |
|---|---|
| `agent`, with or without `for` | the agent, on behalf of the person in `for` |
| `for` only | that person |
| neither | your app |

So `?actor=<id>` finds it beside what the same person or agent did at Matura. It is your app's word, and the log says so ("Ana Ito, reported by
AgentCanvas"). Matura checks that the agent is the organisation's and that the person was a member at the event's `time`, so
send the `time`: what somebody did is still theirs when they have left before it arrives. A person who was not a member
then is not shown as the actor. The event is recorded as your app's or the agent's, with the id under `unconfirmed_for`; the
answer is the same. Set `"outcome": "refused"` for what your app refused.

- **What belongs in it:** what an admin or auditor would ask about, such as exports, deletions, sharing, changed settings
  and what agents did. Not every read or click, and not your debug log.
- **Name people with `for` only.** When a person is erased, the log hides their name and address where they are a whole
  value, not inside a `summary`, an `id` or a text in `data`.
- **Limits:** 50 events a request; 12 requests a minute for each app and organisation, 24 at once. One wrong event refuses
  the request, and `event` in the answer is its place. The same `Idempotency-Key` and body is recorded once for 24 hours.
- **In the SDKs**, `AuditQueue` (Python, Go) and `auditQueue` (TypeScript) send events beside your requests, in batches,
  and again while maturad is away. The queue is in memory: close it when your app stops.

## 7. Not built yet

- Per-tool scopes: consent and approvals name permissions, not MCP tools. Give a tool that matters a permission of its own.
- Approvals answered inside your app's own page.
- Dynamic registration (RFC 7591) of MCP clients outside the installation; those with a metadata document
  [can connect](mcp-clients.md).
- Agent grants issued by a customer's identity provider.
- SCIM provisioning of agents.
- OpenFGA relations.

A route that needs a second factor (`step_up` in the sign-in kits) answers a token without one 401 and
`WWW-Authenticate: Bearer error="insufficient_user_authentication", acr_values="2"`
([RFC 9470](https://www.rfc-editor.org/rfc/rfc9470)). An agent cannot give a second factor: ask for an approval (§6).
