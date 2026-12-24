# The in-product assistant

For operators. The assistant is a panel in the portal where a member of an organisation asks questions about Matura
and asks for things to be done. It answers from the documentation that ships inside this version of maturad, reads
the organisation's data with that person's own permissions, and proposes changes that the person confirms one by one.
It is not one of an organisation's [agents](agents.md), which are machine identities.

It is off until an operator turns it on: a new installation makes no connection to any model.

## What it can do

| Level (**What it may do**) | The assistant |
|---|---|
| `answers` (**Answer from the documentation**) | answers questions from the embedded guides, the specification and the changelog, and cites the sections it read |
| `read` (**Also look things up in the organisation**) | also reads what the person may read through the API: members, invitations, apps, roles, workspaces, the security policy, recent audit events |
| `all` (**Also prepare changes**) | also proposes changes (invite someone, grant a role, create a workspace…) on a card the person confirms, and offers owners and admins [task forms](#task-forms) |

Whatever the level:

- It calls Matura's own API, in maturad, with the token of the person who asked. It can never do more than that person
  can: a member who asks for an admin's action is told why not.
- It works inside one organisation, the one open in the portal. It cannot reach another organisation or the operator
  API.
- Anything that needs a secret typed in (an identity provider, Google or GitHub client secrets, a service instance)
  is never done by the assistant: it offers a button that opens the right page.
- Values shown once (agent secrets, invitation links, SCIM tokens) go from maturad straight to the person's screen and
  never to the model.

## Turning it on

Open **Installation** › **Assistant** (`/portal/operator/assistant`, in the **Platform** group). The page shows the
status at the top, then the form:

| Field | What to enter |
|---|---|
| **Provider** | **Anthropic**, **OpenAI** or **Local model** (Ollama, vLLM, llama.cpp or any server that speaks the OpenAI Chat Completions format) |
| **Address** | Filled in for Anthropic and OpenAI; required for a local model. See [the rules](#rules-for-the-models-address) |
| **Model name** | The model's id, as the server calls it |
| **API key** | Stored sealed with the installation's key and never shown again. Optional for a local model |
| **Where answers come from** | The sentence everyone using the assistant sees, such as "Model: Claude, at Anthropic, under Acme's agreement". Required to turn it on |
| **What it may do** | The [level](#what-it-can-do) |
| **Effort** | How much the model thinks before it answers (Anthropic and OpenAI); **Default** is the provider's |
| **For organisations that have not chosen** | [Which organisations get it](#which-organisations-get-it) |

**No model has been evaluated with the assistant yet.** Use the level **Answer from the documentation** or **Also
look things up in the organisation** with a model you have not tried yourself, a small local one above all. Whatever the
model, a change is made only when the person confirms its card.

Then click **Test connection**, which tries what the form holds without saving it, and **Turn on** (it saves too).
**Save** keeps changes, **Turn off** stops it. Every replica follows a change within 10 seconds; no restart is
needed. Each change is recorded on the installation's audit log as `assistant.settings.updated`, naming the fields
that changed and what happened to the key, never the key.

Once a key is stored the page shows **Key set**, its fingerprint and date, with **Replace** and **Remove**. Changing
the provider, or the address's host, removes the stored key unless you enter one: a key never follows a changed
address.

### Anthropic

1. Make an API key in the Anthropic Console, under your organisation's agreement with Anthropic.
2. **Provider**: **Anthropic**. Keep the address `https://api.anthropic.com` unless you use a gateway.
3. **Model name**: `claude-opus-5-5` is filled in; a cheaper or faster model works too.
4. Paste the key, write the **Where answers come from** sentence, choose the level, click **Test connection**, then
   **Turn on**.

The tick box **Let Anthropic answer a declined request with another model** (Anthropic only) turns on Anthropic's
server-side refusal fallback.

### OpenAI

1. Make an API key in the OpenAI platform.
2. **Provider**: **OpenAI**. Keep the address `https://api.openai.com/v1` unless you use a gateway.
3. **Model name**: required; type the id of a model that can call tools.
4. Paste the key, write the sentence, choose the level, **Test connection**, **Turn on**.

### A local model with Ollama on the Compose stack

Nothing leaves your machine. On the [local stack](../user-guide/getting-started.md#how-to-start-matura):

1. In `deploy/compose/compose.yaml`, uncomment the `ollama` service at the end (the lines from `# ollama:` to its
   `volumes:`) and the `# ollama:` line under `volumes:`.
2. Start it, and fetch a model (`llama3.1` here; any model Ollama offers works):

   ```sh
   docker compose -f deploy/compose/compose.yaml up -d
   docker compose -f deploy/compose/compose.yaml exec ollama ollama pull llama3.1
   ```

3. Open http://localhost:6001/portal/operator/assistant. **Provider**: **Local model**.
4. **Address**: `http://ollama:11434/v1` (the button **Ollama in Compose** fills it in). **Model name**: `llama3.1`.
   Leave **API key** empty.
5. **Where answers come from**: for example "Model: Llama 3.1, running on this installation".
6. **What it may do**: `answers` for a small model that cannot call tools; `read` or `all` only for one that can.
7. Click **Test connection**. **The connection works** means the model called the test tool. **The model answers, but
   cannot use tools** means: keep `answers`, or pull a model that supports tool calling.
8. Click **Turn on**. Open an organisation: the **Assistant** button is in the top bar.

Ollama running on your computer itself, not in Compose, is `http://host.docker.internal:11434/v1` on Docker Desktop.
The Compose file does not map that name on Linux.

### On Kubernetes

The chart's `assistant.enabled: true` (the default) lets the page decide; configure the model on the same page.
A model server in the cluster at a private address must be listed in `networkPolicy.egress.maturadTo` when
`networkPolicy.egress.enabled` is on, and an ingress must not buffer the answers, which stream. Both, and the limits:
[Kubernetes guide](kubernetes.md#the-in-product-assistant).

## Which organisations get it

Each organisation's owners choose in **Settings** › **Assistant**, under **Assistant in this organisation**:
**The installation's default**, **On** or **Off**. Admins see the choice; only owners change it, and the change is on
the organisation's audit log.

For organisations that have not chosen, the operator's **For organisations that have not chosen** decides:

| Choice | Organisations that have not chosen |
|---|---|
| **Automatic** (the default) | on when the model runs at a private or loopback address (a local model), off for an external provider |
| **On** | on |
| **Off** | off |

A plan can leave it out: `"features": {"assistant": false}` in the plan's limits, or `max_assistant_tokens_month: 0`.
A positive `max_assistant_tokens_month` caps the tokens an organisation uses in a calendar month; its owners see the
use against it in **Settings**.

## Privacy: what is sent where

| Question | Answer |
|---|---|
| **What goes to the model** | The person's messages; sections of the documentation; and the results of the reads a question needed, with secrets removed and only the fields the assistant's catalogue allows. Those results can include members' names, email addresses and roles |
| **What never goes** | Passwords, tokens, client secrets, invitation links and every other value shown once. A message that looks like a secret (a token, a key) is refused before it is sent. The person's own token is used by maturad only |
| **Where it goes** | Only to the provider you configured. With Anthropic or OpenAI that is a transfer of personal data to a processor you chose; its own retention of what it receives is governed by your agreement with it (some offer their models only with a minimum retention period). A local model keeps everything inside the installation |
| **What people are told** | Your **Where answers come from** sentence is under the panel's message box, beside **What is sent?**, which explains what goes to the model (also under **More** › **About and privacy**). The first time a person opens the panel in an organisation, the welcome shows the same; owners see it in **Settings** |
| **What Matura keeps** | Conversations, so that a person can continue one and confirm a change. Their content is sealed with the organisation's key. They are deleted 30 days after their last message (`MATURA_ASSISTANT_RETENTION_DAYS`), with the person's account, and with the organisation when it is purged; they are part of the person's data export |
| **Who can read a conversation** | Only the person who had it. Owners, admins and operators cannot list or read members' conversations. People delete their own, one or all, under the panel's history |

Prompts, answers and tool results are not written to maturad's logs.

## Confirmation and the audit log

The assistant never changes anything by itself. A change it proposes appears as a card written by maturad from the
exact API call, not from the model's words: what will happen, with names and facts, and the request behind
**Technical details**. Nothing happens until the person clicks the card's button, which names the act (**Send
invitation**, **Give access**, **Give collection**, **Create link**, **Create workspace**…) or reads **Confirm**;
**Cancel** drops it. A sensitive change (removing a member, changing the security policy, turning self sign-up on…)
also asks the person to type a word shown on the card. A card expires after ten minutes and works once. If the
assistant had just read text written by someone in the organisation, the card says so, so that an instruction
planted in a name or a description cannot slip through unnoticed.

A confirmed change is the same API call the portal makes and writes the same audit event, with the person as the
actor, marked **via assistant**. The audit log can be filtered on that mark.

### What the assistant will not do after reading your data

Once a conversation has read text written in the organisation (names, descriptions, audit data), maturad applies
these rules until the conversation ends, whatever the model says:

- **It proposes these only when the person named the target**: a sensitive change; one whose effect leaves the
  organisation (an invitation, a destination for data, a sign-up link); and one that can give more access (an app
  role, a role collection, a member's role, a group mapping, an agent, enabling an app). What counts is what the
  person typed: the email address, the id, a name of two words or more, or a single name of at least five letters
  that is not an everyday word. A clicked choice and the label of a question do not count, with one exception: the
  member, app, workspace or role collection that the person chose in a question maturad wrote ("Which member?") counts
  as named, that record only.
- **A change without a target** (the security policy, a setting) needs a request to change it in the person's own
  message. A question about it is not one.
- **A portal page is offered without values.** The person types them, and the button says why.
- **Its cards are confirmed one by one**, never several with one press.

In every conversation, a proposal needs its record: when the member, app or other record does not exist in the
organisation, or cannot be looked up at that moment, no card is made.

## Task forms

For the tasks it knows end to end, the assistant shows a form instead of asking question after question. maturad
writes the form from its task registry (`internal/assistant/tasks.yaml`): every label, help text, choice and default
is the server's, never the model's. Offered to owners and admins, at level `all` only:

| Task | Form | Makes |
|---|---|---|
| **Invite someone** (`invite_member`) | email, organisation role; then role collections and app roles | an invitation (`createInvitation`); inviting an owner is a sensitive card that asks for the address to be typed |
| **Give access to an app** (`grant_app_role`) | member, app, role, workspace (only for an app whose roles are per workspace) | a grant (`createGrant`) |
| **Give a role collection** (`give_collection`) | role collection, member | the collection given to that member (`assignRoleCollection`) |
| **Set up self sign-up** (`create_signup_link`) | label, domains, expiry, how many people; then collections (only those without full access) and app roles | a sign-up link (`createSignupLink`), a sensitive card that asks for the organisation's address name to be typed |
| **Create a workspace** (`create_workspace`) | name | a workspace (`createWorkspace`) |

- **Starting one.** The welcome's **Do** cards, the **Next** steps under an answer and after a confirmed change open
  a form without any model call. The model starts one too (`start_task`) when the person asks in words, filling in
  what the sentence held; such values are tagged **Suggested**. An address to invite or a domain is never filled in
  by the model after it has read text written in the organisation: the person types it.
- **Submitting** makes a proposal through the same checks as any other (catalogue class, the API's schema, the card,
  the taint rule, limits) and shows its card in place of the form. **Nothing runs until the card is confirmed.**
  **Edit** returns to the form and replaces the waiting proposal. **Cancel** closes the form.
- **No default roles.** No role is preselected; with no collection and no app role a person who joins gets no access
  to any app, and the help text says so. The sign-up link form always sends `grant_defaults: false`.
- **No secrets.** No form has a field for a password, key, token or secret, and a value that looks like one is refused
  at its field. Tasks that need one (connecting an identity provider, an organisation's own portal) are handed off to
  their page.
- **More than 50 records.** A choice lists the first 50 members, apps, workspaces or role collections and says so;
  typing a name (or a member's address) searches the others, in forms and in the assistant's questions. In the
  invitation and sign-up link forms the apps of **App roles** are the first 50 only.
- **Limits.** Opening a form from the panel is not a message and does not count against the day's messages, so forms
  work when those are used up. A conversation holds at most 20 open forms.
- The model is told that a form was submitted or cancelled, never the values.

## Limits

| For | Limit | When it is reached |
|---|---|---|
| A person | 10 messages a minute, 200 a day, one answer at a time | the message is refused, with the time to wait |
| An answer | 12 tool calls, 3 proposals, 120 seconds, 4,000 output tokens, 150,000 input tokens | the answer ends, keeps what it holds and says why |
| An organisation, per month | the plan's `max_assistant_tokens_month` ([above](#which-organisations-get-it)) | refused until next month |
| An organisation, per day | its share of the installation's daily budget: 25 % | refused until midnight UTC; other organisations go on |
| The installation, per day | an optional token budget (none by default) | refused until midnight UTC |
| A replica of maturad | 16 answers at a time, at most a quarter of them for one organisation | the person is asked to try again in a few seconds |

Those with a number are settings of maturad, except the 3 proposals: [the table](kubernetes.md#the-in-product-assistant).

- **The organisation's share and quarter** hold only while the installation has another active organisation. The only
  organisation of an installation may use the whole budget and every place.
- **Input tokens** are counted over all the model requests of an answer. Each request sends the conversation and what
  was read so far again, so an answer that reads much uses many times what it reads. They include those the provider
  read from or wrote to its prompt cache.
- **Budgets hold inside an answer too.** An answer that starts within the plan's limit, the organisation's share or
  the installation's budget stops when its own use reaches it, and says which one it was. Its last request may go a
  little over, and so may answers that run at the same time: each counts its own use against what was left when it
  started.
- **One result** of a read reaches the model as at most 16 KB: longer lists are cut to their first entries, and the
  model is told.
- **No daily budget:** the page says so. Usage is then limited only by the plan and the limits above.

**Stop** ends an answer at once, whichever replica writes it (within a second or so when it is another than the one
asked): maturad closes its request to the model, starts no further read or proposal, keeps what was written and counts
its tokens. Where the model's server had not reported them yet, they are estimated. A proposal shown before stays, to
confirm or cancel. Closing the panel or losing the connection does not stop an answer.

**When the model's server fails.** A request that fails at once (overloaded, a server error, a lost connection) before
anything of the answer was shown is sent once more. After three failures in a row the assistant says it is
unavailable for a minute; the rest of the portal is not affected. An answer that ran out of its own time and a model that wrote a tool call
wrongly are not such failures. When the server limits requests (429) and says how long to wait, maturad sends none until
then, for a minute at most.

The page's **Used today** shows messages, tool calls and tokens across
every organisation since midnight UTC.

## Turning it off

| Where | Effect |
|---|---|
| **Turn off** on Installation › Assistant | Nobody sees it; no connection is made. The configuration stays for later |
| `MATURA_ASSISTANT=off` (Compose: `MATURA_COMPOSE_ASSISTANT=off` in `deploy/compose/.env`; chart: `assistant.enabled: false`), then restart | The assistant does not exist on the installation, whatever the page says: its routes answer 404 (only `GET /v1/assistant` answers, with `{"enabled": false}`), the portal loads none of its code, and the page says it is turned off in the installation's configuration |
| **Off** in an organisation's **Settings** | Off for that organisation only |

## Rules for the model's address

Only operators set the address. maturad checks it when it is saved, after the name is resolved, and again at every
connection:

1. `http` or `https`; no user name or password, query or fragment; at most 2048 characters.
2. Never allowed, for any provider: cloud metadata and link-local addresses (169.254.0.0/16, fe80::/10, AWS's
   fd00:ec2::254, Alibaba's 100.100.100.200, Azure's 168.63.129.16), metadata host names such as
   `metadata.google.internal`, unspecified, multicast, broadcast and reserved addresses, and tunnelling addresses that
   hide one of these.
3. Plain `http` only for **Local model**, and only when every address of the host is loopback, private (RFC 1918,
   fc00::/7) or shared (100.64.0.0/10, as on Tailscale). Compose and Kubernetes service names qualify. Anthropic and
   OpenAI are always `https`.
4. Otherwise public, private and loopback addresses are allowed, so a gateway on your network works.
5. Redirects are never followed, so the key in the request cannot be sent elsewhere.
6. `https` requests honour `HTTPS_PROXY` and `NO_PROXY`; plain `http` to a local model never uses a proxy.

## When the connection test fails

**Test connection** sends the tools of the chosen level, as a real question does, so a server that refuses one of
them fails the test. It shows a title, one sentence of advice, the server's own short message and a code.

| Code | What to check |
|---|---|
| `auth` | The server refused the API key. Enter it again |
| `permission` | The key may not use this model |
| `not_found` | The model id or the address. An OpenAI-compatible server's address ends in `/v1`; for Ollama, `ollama pull` the model first |
| `rate_limited`, `overloaded` | The server is busy or the key's limit is reached. Try later |
| `timeout`, `unreachable` | The server runs, the address and DNS are right, and network rules let maturad reach it |
| `tls` | The server's certificate is not trusted |
| `refused_address` | The address breaks [the rules](#rules-for-the-models-address), such as plain `http` to a public address |
| `protocol` | The address answered, but not like a model server (often a redirect or a web page) |
| `config` | A field is missing: the form names it |

**The model answers, but cannot use tools**: it cannot read or propose anything. Use level `answers`, or a model that
supports tool calling.

## Development and tests

On a development installation (`MATURA_ENV=development`, as on the Compose stack) a fourth provider, `fake`, answers
from a script instead of a model. It is chosen only through the API, never on the page:

```sh
curl -X PATCH http://localhost:6001/admin/v1/assistant -H 'If-Match: "<version>"' -H 'Content-Type: application/json' \
  -d '{"enabled": true, "provider": "fake", "model": "fake", "label": "Model: the development fake", "level": "all"}'
```

(with an operator's credentials; `GET /admin/v1/assistant` gives the version). `MATURA_ASSISTANT_FAKE_SCRIPT` names a
JSON file with its replies, in order; maturad refuses the setting outside development:

```json
{"replies": [
  {"tool_calls": [{"name": "create_workspace", "input": {"name": "Launch planning", "reason": "You asked for it."}}]},
  {"text": "I have proposed creating the workspace **Launch planning**."}
]}
```

Each reply is either `text` or `tool_calls` (a tool's `name` and its `input`). The fake starts again from its first
reply each time the configuration is saved. The end-to-end test `e2e/tests/assistant.spec.ts` uses it with
`e2e/fixtures/assistant-fake.json`, so no real provider is called.
