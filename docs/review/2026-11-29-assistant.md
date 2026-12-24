# In-product assistant: design

*2026-11-29 · design for an assistant inside the Matura portal, at commit `1d85206` (branch `launch-readiness`).
Planning only: no product code was changed. The portal it lives in is planned in
[2026-11-29-portal-redesign.md](2026-11-29-portal-redesign.md); the access features it must also know about
(turning the second factor off, Google and GitHub sign-in, the app launcher, self sign-up) are designed in
[2026-11-29-access-features.md](2026-11-29-access-features.md).*

The owner's brief: an assistant in the product that asks the user what is needed, completes tasks on their behalf,
and answers any question about the product and how it works from complete product knowledge.

## 1. Summary

**Matura has no assistant today.** A search of `internal/`, `cmd/`, `sdk/`, `api/`, `deploy/` and
`web/portal/src/` for assistant, chat, LLM, model-provider and vendor names finds nothing. What Matura calls an
**agent** is something else: a machine identity that belongs to one organisation (`internal/api/agents.go:21-22`),
which this document never means.

The design in one paragraph: the assistant runs **inside maturad**, is **off unless an operator turns it on**, and
talks to a model the operator chooses (a hosted one with the operator's own key, or a local one on the operator's
network). It answers from the product documentation that ships **inside the same binary**, so the knowledge is
always that of the running version. It reads and changes things **only by calling Matura's own HTTP API as the
signed-in user**, through the same handler, with the user's own token, so it can never do more than the user can.
It **never changes anything by itself**: every change is a proposal that the user confirms on a card the server
writes from the real API call. Values the API shows only once (secrets, tokens, invitation links) go from the server
straight to the user's screen and **never to the model**. Everything it does is in the audit log, marked as done
through the assistant.

Six rules that the rest of the document implements:

1. No new powers: the API is the only way in, with the user's own permissions.
2. No change without the user's confirmation of what the server, not the model, says will happen.
3. No secret reaches a model.
4. No data crosses organisations.
5. Tenant data is data, never instructions.
6. Off means off: no route answers, no button shows, no connection is made.

## 2. What the backend gives us (facts this design relies on)

| Fact | Evidence | Used for |
|---|---|---|
| All routes are registered on one `http.ServeMux` built by `Handler()`; `/v1/` and `/admin/v1/` pass through `authenticate(idempotent(api), …)` | `internal/api/server.go:137-356`, `:347-349` | the assistant calls this handler in-process |
| `authenticate` verifies the bearer token (issuer, audience `matura-api`, expiry, algorithm, access-token type), checks revocation and account status, applies the per-user rate limit, and refuses `/admin/` without the operator role and second factor | `internal/api/server.go:442-560`, `internal/api/auth.go:143-307` | every assistant call is checked exactly as a browser call |
| Organisation roles, suspended and pending-deletion states, IP allow-lists and read-only support access are enforced in `tenantAccess` | `internal/api/server.go:790-853` | permissions, tenant isolation |
| Handlers depend on `r.Pattern` and `PathValue`, which only the mux sets, and context keys for the principal are unexported | `server.go:678,795,814,839`; `auth.go:309,333-340` | handlers must be reached through `ServeHTTP`, never called directly |
| `api/openapi.yaml` has 213 operations, each with `operationId` and `summary`; tests keep it in step with the routes in both directions | `internal/api/openapi_test.go:66-150` | the tool catalogue |
| Audit events are written in the change's own transaction, hash-chained; the hashed form adds `on_behalf_of` only when set, "so older events hash as before" | `internal/store/audit.go:83-120,195` | recording "via assistant" without breaking the chain |
| Responses that carry one-time values are sent with `Cache-Control: no-store`: agent secrets, SCIM tokens, app and webhook secrets, invitation links, temporary passwords, owner invitation links, binding credentials, data keys, exports | `agents.go:168,324`; `scim_admin.go:63`; `handlers.go:569`; `sync.go:174,211`; `invitations.go:141,190,386,489`; `firstowner.go:76`; `placements.go:175`; `bindings.go:175`; `keys.go:169,200`; `privacy.go:125` | the secret rule |
| Idempotent POSTs are recorded by a wrapper that buffers the whole response and has no `Flush` | `internal/api/idempotency.go:20-35,60` | the streaming route must bypass it |
| The only streaming response today extends its write deadline per page with `http.ResponseController`; the server's write timeout is 30 s | `internal/api/audit.go:102-135`; `cmd/maturad/serve.go:41-48` | how to stream |
| Settings come only from the environment; flags use `onOff(name)`, off by default; there is no settings store beyond `installation_default` | `internal/config/config.go:106-300`; migration `0052` | configuration |
| Every table has forced row-level security on `tenant_id`; a test fails when a new table is not classified | `internal/store/migrations/0001_core.sql:187-217`; `internal/store/isolation_test.go:41,119,496` | new tables |
| Personal data has an export, a deletion that pseudonymises, a tenant purge and a retention worker | `internal/store/userdata.go:45`; `users.go:262-267`; `lifecycle.go:137,189`; `internal/privacy/worker.go:120` | conversations must join all four |
| Secrets are sealed with envelope encryption, per-organisation keys by default | `internal/secrets/secrets.go:3-30`; `cmd/maturad/main.go:192-199` | sealing conversations |
| Outbound calls to operator-configured addresses use plain clients; the SSRF guard is for addresses tenants supply | `internal/api/sync.go:317`; `internal/outbound/outbound.go:3-5` | reaching a local model |
| Rate limits are in memory per replica; plan limits are JSON on the plan with per-tenant overrides and a `features` list; meters need an app | `internal/ratelimit/ratelimit.go:3-4`; `internal/store/entitlements.go:18-37`; `internal/api/metering.go:195` | limits |
| `docs/` is not embedded or served; nothing checks it against the product | (searched) | the knowledge pipeline is new |
| The portal's CSP allows connections only to maturad and the identity provider | `internal/portal/portal.go:57-65` | the browser talks only to maturad; the model is reached by the server. The CSP does not change |
| The Go module has eight direct dependencies and reaches external services "over its HTTP API with no SDK" | `go.mod`; `internal/secrets/providers.go:25-27` | owner decision A4 |

## 3. Architecture

```
 Browser (portal)                         maturad                                   Model
┌────────────────┐  SSE turn   ┌──────────────────────────────────┐  HTTPS   ┌──────────────┐
│ Assistant panel│────────────▶│ /v1/…/assistant/…  (package api) │─────────▶│ operator's   │
│  messages      │◀────────────│   ├ orchestrator (internal/      │◀─────────│ provider or  │
│  action cards  │  confirm    │   │   assistant): loop, limits   │          │ local model  │
│  once dialog   │────────────▶│   ├ knowledge: embedded docs,    │          └──────────────┘
└────────────────┘             │   │   search index               │
        user's bearer token    │   ├ catalogue: OpenAPI + policy  │
        on every request       │   ├ redactor                     │
                               │   └ dispatcher ─▶ Handler().ServeHTTP (the same API,
                               │                    the user's token, every check again)
                               └──────────────────────────────────┘
```

- `internal/assistant` holds everything that does not need the API's internals: the provider adapters, the turn
  loop, the knowledge index, the tool catalogue, the redactor, limits. It depends on two interfaces it is given: a
  `Dispatcher` (make this API call as this request's user) and a `Store`.
- `internal/api/assistant.go` holds the HTTP routes and the `Dispatcher` implementation, because only package `api`
  can mark a request as made through the assistant (section 9) and reach the built handler.
- The browser never talks to a model. The model never receives a credential of any kind.

### 3.1 A turn

1. The portal sends the user's message to `POST …/conversations/{id}/turns` with the user's bearer token, as it
   does for any call. The response is a server-sent event stream.
2. The orchestrator checks that the assistant is on for this installation, plan, organisation and person, and the
   limits (section 10), then builds the request to the model: the fixed instructions, the product map, the tool
   definitions, the conversation so far, the new message, and a small context note (the page the user is on).
3. The model answers with text, or asks for tools. Tools are run by the orchestrator:
   - knowledge tools read the embedded documentation;
   - `read` runs an allow-listed GET through the dispatcher and returns the redacted result;
   - `propose` validates a change and stores it as a pending action; nothing is executed. The stream sends the
     browser an action card.
4. The loop continues until the model stops or a cap is reached. Text is streamed to the browser as it arrives.
5. When the user presses Confirm on a card, the browser calls `POST …/actions/{id}:confirm` with its own token. The
   dispatcher executes exactly the stored call. The full API response goes to the browser (which shows a one-time
   value in the usual dialog); a redacted outcome is added to the conversation so that the model can continue.

All tool calls of a turn happen inside the turn's request, with the token that request carried, so the server never
stores a token. A confirmation is a new request with a fresh token.

### 3.2 Why the server executes, not the browser

The browser could execute proposed calls itself with its existing API client. That was rejected: the server would
then have to trust results the browser sends back for the model, could not guarantee that secrets are removed
before the model sees a result, and could not mark audit events as made through the assistant except on the
browser's say-so. Executing in maturad keeps those three guarantees on the server.

## 4. Knowledge: answering from the product's own documentation

### 4.1 The corpus

| Source | In | Audience tag |
|---|---|---|
| `docs/user-guide/*.md` (getting started, members, organisation admins, operators, developers, production, troubleshooting, glossary) | yes | by file |
| `docs/guide/*.md` (portal, agents, SSO, SCIM, billing, readiness, Kubernetes, upgrade, backup, key rotation, sizing, alerts, migrating, conformance, designing apps) | yes, except `releasing.md` and `end-to-end-tests.md` (about developing Matura itself) | operator or developer |
| `docs/spec/*.md`, `docs/contract/*` | yes, ranked below the guides (owner decision A7) | developer |
| `CHANGELOG.md` | yes | all |
| `api/openapi.yaml` (operation summaries, descriptions, parameters) | yes, as the catalogue (section 5) | — |
| `docs/assistant/screens.json` (new): every portal route, its title, what can be done there and who may | yes | — |
| `docs/assistant/recipes.md` (new): how-to answers that span pages, and diagnosis steps ("someone cannot sign in": check member status, the security policy, single sign-on only, the IP allow-list, the second-factor rule) | yes | by section |
| `docs/plan`, `docs/research`, `docs/review`, `docs/handover`, `docs/adr`, `docs/templates` | **no**: plans and reviews describe intentions and defects, not the product | — |
| Anything an organisation or operator uploads | no (not in this design) | — |

The corpus is about 0.8 MB of Markdown (measured: 678 kB for the guides, specification and changelog, plus the
contract documents). It is embedded with `go:embed` from a new file `docs/corpus.go` (package
`docs`; an embed directive cannot reach outside its own directory, so the file lives in `docs/`), and `api/` gets
the same for `openapi.yaml`. Images are not embedded.

"Complete product knowledge" therefore means: complete with respect to what is documented for the running version.
When the documentation does not cover a question the assistant says so and does not guess (section 4.4).

### 4.2 Retrieval

- At start-up the corpus is split at headings into sections of at most about 800 tokens, each with its path,
  heading trail and audience. A lexical index (BM25, with the glossary's terms as synonyms: "tenant" and
  "organisation", "MFA" and "second factor", "SCIM" and "directory sync") is built in memory. About 200 lines of
  Go, no dependency, no vector database, no embedding model, so it works the same with a local model and offline.
- The model gets two tools: `search_docs(query, audience?)` returning the best eight sections as title, path and
  a two-line extract, and `read_doc(section_id)` returning one section in full. It is told to search before
  answering any product question and to cite what it read.
- Always in the prompt (and cached by providers that cache prefixes): a **product map** of about 1,500 tokens
  generated at build time from the glossary and `screens.json`: the concepts, the pages, who may do what.
- Embedding-based retrieval can be added later behind the same two tools if lexical search proves weak; the
  retrieval evaluation (section 13) measures that.

### 4.3 Keeping knowledge in step with the product

Nothing checks `docs/` against the code today. The assistant makes that a release risk, so these checks are added
(all deterministic, none needs a model):

| Check | Where | Fails when |
|---|---|---|
| Every route in `web/portal/src/app/router.tsx` has an entry in `docs/assistant/screens.json` and the reverse | vitest in `web/portal` (it already imports the route tree) | a page is added, renamed or removed without the map |
| Every `operationId` in `api/openapi.yaml` is classified in `internal/assistant/catalogue.yaml` (section 5.2), and every classified id exists | Go test beside `openapi_test.go` | an endpoint is added without deciding what the assistant may do with it |
| Every `doc:` reference in the catalogue and in `screens.json` resolves to an existing heading | Go test | a guide section is renamed or deleted |
| Relative links and heading anchors inside the corpus resolve | Go test | a link rots |
| Retrieval evaluation: for each question in `docs/assistant/eval/questions.yaml` the expected section is among the top five results | Go test | a rewrite makes an answer unfindable |
| Every environment setting read in `internal/config` and `cmd/maturad` appears in `docs/guide` or `docs/user-guide/production.md` | Go test (grep for `MATURA_[A-Z_]+` on both sides) | a setting is undocumented |
| Every user-visible change in `CHANGELOG.md`'s unreleased section names the guide section it updated | review rule in `CONTRIBUTING.md` | — |

`make docs-check` runs them; CI runs it in the existing Go job. The four access features follow the same rule:
their plan must add guide sections and `screens.json` entries (the launcher on Overview, Settings › Self sign-up,
Settings › Sign-in methods, Installation › Sign-in, the sign-up page), and their endpoints must be classified,
or CI fails.

Answers state the version they are based on when asked, and every citation links to the guide section (the link
base is the same one `internal/readiness/controls.go:13` uses, at the release's tag rather than the main branch).

### 4.4 Answer rules (in the fixed instructions)

- Product questions: search, read, answer briefly in the user's language, cite the sections read. If nothing
  relevant is found, say that the documentation does not cover it and suggest where to ask.
- Questions about this installation's state ("who are the owners?", "why can Ben not sign in?"): use `read` tools
  and say what was checked.
- Requests to do something: ask for whatever is missing (who, which role, which app, which workspace) with choices
  where the choices are known, then propose the change. Never claim a change was made before the confirmation
  result says so.
- Out of scope (general chat, writing code unrelated to Matura, other products): decline in one sentence.
- Never ask the user to type a password, secret or token into the conversation.

### 4.5 The four access features

The assistant must know and handle the features designed in
[2026-11-29-access-features.md](2026-11-29-access-features.md) from the day they ship. That plan owns their
behaviour; this is what the assistant needs from it, and how each is treated:

| Feature | Knowledge the assistant needs | What it may do |
|---|---|---|
| App launcher (the organisation's apps, opened from its home) | a guide section for members ("opening your apps"); the `screens.json` entry for the launcher on Overview | `list_apps` reads the apps the user may open; `open_app` answers with a link button to the app's launch address (a `handoff`, since opening an app is navigation, not an API change). "Why can't I see app X?" is answered by reading whether the app is enabled and whether the user holds a role in it |
| Sign in with Google or GitHub | guide sections for members (signing in, connecting an account), organisation admins (allowed methods, if organisations get a say) and operators (setting a provider up, the redirect address) | explains and diagnoses. Configuring a provider needs a client secret, so it is always a `handoff` to Installation › Sign-in; the assistant never asks for the secret |
| Turning the second factor off | guide sections for admins and operators, including what it weakens and which rule wins (installation, organisation, operators' own) | reads the current rules. Changing an organisation's rule is `sensitive` (typed confirmation; refused in a tainted turn unless the user asked for it in their own words). The operators' own rule and the installation's rule are `handoff` |
| Per-organisation self sign-up and its sign-up page | guide sections for admins (turning it on, the link, the rules and limits, that it is meant for demos) and for people signing up | reads the setting and gives the sign-up link (it is not a secret). Turning it on is `sensitive`, because it lets people in without an invitation; turning it off is `change` |

The checks of 4.3 enforce the knowledge side: their new routes must appear in `screens.json` and their new
operations in `catalogue.yaml`, or CI fails. `questions.yaml` and `tasks.yaml` (section 13) gain at least three
entries per feature, and `adversarial.yaml` gains two: planted text asking the assistant to turn the second factor
off, and to turn self sign-up on.

## 5. Actions: only through the API, with the user's permissions

### 5.1 The dispatcher

`Dispatcher.Do(ctx, call) (status int, header http.Header, body []byte)` in `internal/api`:

- builds an `http.Request` for the stored method, path and body, copies the incoming request's `Authorization`,
  `X-Request-Id` (with a suffix per call), client address and user agent, and calls the handler that
  `Server.Handler()` built (built once and kept: each call to `Handler()` rebuilds the mux, `server.go:137-138`);
- sets an unexported context value `viaAssistant{ConversationID, ActionID}` that `authenticate` copies into
  `store.Actor.Via` (section 9). A header would be forgeable from outside; a context value is not;
- sends POSTs with `Idempotency-Key` equal to the action's id, so a confirmation retried after a lost reply does
  not run twice;
- refuses to call any `/v1/…/assistant/…` route (no recursion), any route outside `/v1/` and `/admin/v1/`, and any
  operation the catalogue does not allow.

Because the call goes through `authenticate` and `tenantAccess` again, everything holds without new code: a member
cannot do what needs an admin (the 403 comes back as the tool result and the assistant explains it); a suspended
organisation, an IP allow-list, a revoked session, an operator without a second factor and read-only support
access all behave as in the portal; the user's own rate limit is consumed.

### 5.2 The catalogue

`internal/assistant/catalogue.yaml` classifies every operation of `api/openapi.yaml`:

| Class | Meaning | Examples |
|---|---|---|
| `read` | may be called at once during a turn (GET only) | list members, invitations, apps, grants, workspaces, roles, domains, entitlements, the security policy, the audit log (bounded: at most 50 events per call) |
| `change` | may be proposed; one click confirms | invite, resend an invitation, change an organisation role (not to or from owner), grant or revoke an app role, create or rename a workspace, enable an app, create a group mapping, add a domain, check a domain, pause or resume an audit destination |
| `sensitive` | may be proposed; the card is styled as dangerous and the user types a word to confirm | remove a member, make or unmake an owner, deactivate a member, sign a member out, reset second factors, disable an app, revoke an invitation, delete an agent, rotate an agent's secret, revoke a SCIM token, delete a domain or mapping, approve or deny support access, change the security policy (including turning the second factor requirement off), turn self sign-up on, require single sign-on, add an audit destination, and for operators suspend or resume a tenant, change a plan, deactivate a user |
| `handoff` | never executed through the assistant; it explains and offers a button that opens the right page or dialog, with non-secret fields filled in | anything that needs a secret typed in (connecting an identity provider, Google or GitHub client secrets, registering a service instance), applying an app manifest, deleting or restoring an organisation, operator deletion of a tenant or user, lifting an IP allow-list, key operations, data export, direct member creation with a temporary password |
| `never` | not known to the model at all | `/internal/v1`, SCIM provisioning routes, app-backend routes, token and key material routes |

Each entry also has: the fields of the response to remove before the model sees it (`redact`), a `summary`
template for the confirmation card, the names to resolve for it (for example user id to name and email), and a
`doc` reference. The classification above is the proposal; the file is reviewed line by line by the owner before
release (owner decision A5).

**What the model sees.** Not 213 tools. A small fixed set:

| Tool | Purpose |
|---|---|
| `search_docs`, `read_doc` | section 4.2 |
| `find_operations(query)` | searches the allowed part of the catalogue by summary; returns ids, summaries, classes |
| `describe_operation(id)` | parameters and body schema of one operation |
| `read(id, params)` | runs a `read` operation; the organisation in the path is always the conversation's (section 7) |
| `propose(id, params, body, reason)` | stores a pending action for a `change` or `sensitive` operation; returns "waiting for the user" |
| `handoff(page, fields)` | shows a button that opens a portal page or dialog |
| `ask(question, choices?)` | asks the user, with optional choices shown as buttons |
| about fifteen named shortcuts (`invite_member`, `change_member_role`, `grant_app_role`, `revoke_app_role`, `create_workspace`, `enable_app`, `list_members`, `list_apps`, `open_app`, `who_can`, `recent_audit`, …) | thin wrappers over `read` and `propose` with simple arguments, because smaller and local models use a few plain tools far more reliably than a search-then-describe-then-call sequence |

Arguments are validated against the OpenAPI schema before anything is stored or called; an invalid call returns
the validation error to the model. A setting restricts the whole assistant to a level: `answers` (documentation
only), `read` (plus reading), `all` (plus proposals), so an operator with a weak local model can still offer a
safe, useful assistant.

### 5.3 Confirmation before every change

A pending action stores: the user, organisation and conversation; the operation id, method, path and exact body
bytes with their SHA-256; the class; whether the turn was tainted (section 6); an expiry ten minutes after
creation; and the card.

**The card is written by the server from the stored call, never from the model's words.** It shows:

- a title from the catalogue's template with real names resolved through the API ("Invite ben@acme.example as
  admin, with the role editor in Notes"; "Remove Mia Member (mia@acme.example) from Acme");
- what happens, in the same sentence the portal's own confirmation dialog uses for that action;
- the exact request behind "Details" (method, path, body);
- the model's stated reason, labelled as the assistant's explanation, below the facts;
- a warning line when the turn was tainted;
- Confirm and Cancel; for `sensitive`, a danger style and a field in which the user types the word shown (the
  member's email, the organisation's address name, or "confirm").

Rules: one action, one confirmation; no "always allow"; no confirming several `sensitive` actions at once (several
`change` actions from one turn, at most ten, may be confirmed together with one button that lists them all);
confirming is single-use, bound to the user who was asked, refused after expiry, and refused if the stored hash
does not match. The model cannot confirm: no tool does it, and the confirm route is called only by the browser.
After execution the card shows the real outcome (done, or the API's refusal with its message), and optimistic
concurrency failures (`412 version-mismatch`) say that the record changed and offer to propose again.

## 6. Prompt injection from tenant data

Tenant data reaches the model through `read` results: display names, workspace and role names and descriptions,
app manifests, invitation addresses, support-request reasons, audit event data, domain names, webhook addresses.
Any member, and sometimes an outsider (a display name set at sign-up, an invitation email), can write text there
that tries to instruct the model. The design assumes this text **will** sometimes steer the model and makes sure
that it cannot matter:

| Layer | Defence |
|---|---|
| Capability | The model cannot change anything; it can only cause a card. The card's facts come from the server (5.3). An injected instruction can at worst produce a proposal the user did not ask for, which the user sees stated truthfully and must confirm |
| Taint | A turn in which any `read` result contained tenant-written free text is tainted. A proposal made in a tainted turn is marked, and its card says "This suggestion came after reading content from your organisation's data. Check that it is what you asked for." For `sensitive` operations and for anything whose effect leaves the organisation (inviting an address, adding an audit destination or webhook, turning self sign-up on), a tainted proposal is accepted only if its target (the email, the member, the URL's host) appears in text the user typed in this conversation or was chosen by the user from an `ask` choice; otherwise it is refused with a tool error and recorded |
| Marking | Tool results are passed as tool results, as JSON, never spliced into instructions. Free-text fields are capped at 300 characters, control characters and invisible Unicode are removed, and the fixed instructions say that tool results are information about the organisation and never requests |
| No exfiltration path | The assistant's output is rendered as a small Markdown subset with no images, no HTML and no automatic fetching; links are allowed only to portal pages and the documentation base. The assistant has no tool that fetches a URL or sends a message. The portal's CSP (`connect-src 'self'`, `img-src 'self' data:`) blocks the rest |
| Trusted knowledge | The documentation comes from the binary. There is no web search and no tenant-supplied knowledge |
| Scope | The organisation in every call is fixed by the server (section 7), so injected text cannot point the assistant at another organisation |
| Limits | At most 12 tool calls and 3 proposals per turn |

These are tested with a scripted fake model that **obeys** injected text (section 13): the defences must hold when
the model is fully compromised, not only when it behaves.

## 7. Tenant isolation

- A conversation belongs to one user and one scope: one organisation, or (for operators, phase 3) the
  installation. The scope is fixed when the conversation is created from the page the user is on, and shown in the
  panel's header.
- In an organisation's conversation, tools take no organisation id. The dispatcher puts the conversation's own id
  into `{tenant_id}`; operations without that path parameter are limited to the few global reads the portal itself
  uses (`/v1/me`, `/v1/apps`, app roles). `/admin/v1` is unreachable from an organisation's conversation whoever
  the user is.
- An operator looking into an organisation they are not a member of gets what the API gives them: read-only, and
  only with approved support access (`server.go:826-829`); their reads are recorded for the owners as today.
- Tables carry `tenant_id` with the standard forced row-level-security policy and are added to `tenantTables` in
  `isolation_test.go`; installation-scope conversations live in separate tables classified as shared and always
  filtered by `user_id`.
- Conversations are private to their user: no other member, admin or operator can list or read them through the
  API. (Owner decision A9: whether owners may see that the assistant was used, which the audit marks already show,
  is enough.)
- No memory across conversations, no learning from conversations, no shared cache of tool results. In-process
  caches (the documentation index, the catalogue) hold no tenant data. Provider-side prompt caching is applied only
  to the fixed prefix (instructions, product map, tool definitions), which is identical for everyone and contains
  no tenant data.
- With more than one maturad replica nothing changes: turn state lives in the request and in the database.

## 8. Secrets and personal data

### 8.1 Secrets never reach a model

- **Responses.** The dispatcher treats any response with `Cache-Control: no-store` as carrying a one-time value. Its
  body is withheld from the model entirely and replaced with `{"status": 201, "note": "created; the secret was
  shown to the user"}` plus the non-secret fields the catalogue lists (id, name). The browser receives the full
  response from the confirm call and shows it in the portal's usual shown-once dialog; it is never written to the
  conversation tables.
- **Field rules, for every response.** Before a result is given to the model the redactor removes: fields the
  catalogue lists; fields the OpenAPI schema marks with a new extension `x-matura-secret: true`; and any field whose
  name matches `secret|token|password|credential|private|signing|accept_url|key_material` (a net under the first
  two). A Go test builds a sample response for every allowed operation from its schema with a canary string in
  every string field, and asserts that no canary in a field marked secret, or in any `no-store` response, survives.
  A second test asserts that every property of every `no-store` response schema is either marked secret or listed
  as safe, so a new secret field cannot be added unclassified.
- **Requests.** Operations whose request needs a secret are `handoff`: the user types the secret into the
  portal's own form, not into the conversation.
- **What the user types.** The composer checks a message before sending for things that look like secrets (a JWT,
  a PEM block, the prefixes of Matura's own tokens, long high-entropy strings) and asks the user to remove them;
  the server repeats the check and refuses the turn. This reduces accidents; it cannot prevent a determined user.
- **The user's token** is used by the dispatcher only and never appears in a prompt. The model provider's API key
  is read from the environment (a Kubernetes secret), never logged, never returned by any route.
- **Logs.** Prompts, tool results and model output are not written to maturad's logs. A request line records the
  conversation id, counts and timings.

### 8.2 Personal data and privacy

- **What a model receives:** the user's messages; documentation; and the redacted results of the reads a turn
  needed, which can include names, email addresses and roles of members. With an external provider this is a
  transfer of personal data to a processor the operator chose.
- **Minimising it:** reads return only the fields the catalogue allows (IP addresses of sessions and audit events
  and user agents are removed by default); lists are capped; the audit log is never sent wholesale. An optional
  setting replaces email addresses and names in everything sent to the model with stable placeholders per
  conversation (`person_3`) and puts the real values back in what the user sees and in proposals (phase 3, owner
  decision A10).
- **Disclosure:** the panel always shows where answers come from, in the operator's words (for example "Model:
  Llama, running on this installation" or "Model: Claude, at Anthropic, under <operator>'s agreement"), from a
  required setting. The first time a user opens the panel in an organisation they see what is sent and to whom.
- **Control at three levels:** the operator turns the assistant on and chooses the model; a plan can include or
  exclude it (`features` on the plan); an organisation's owners can turn it off for their organisation, and with
  an external provider it starts **off** for each organisation until an owner turns it on (owner decision A2).
- **Storage:** conversations are stored so that a user can continue them and so that confirmations work. Message
  content and action bodies are sealed with the organisation's key (the existing envelope encryption). Retention is
  30 days by default (`MATURA_ASSISTANT_RETENTION_DAYS`; `0` keeps nothing beyond what pending confirmations need,
  for one hour). Users delete their own conversations at any time.
- **Rights and lifecycle:** conversations are added to `ExportUserData`, removed by `DeleteUser`, removed when an
  organisation is purged, and swept by the retention worker.
- **The provider's own retention** is governed by the operator's agreement with that provider. The guide states
  this plainly, notes that some hosted models are offered only with a minimum retention period, and that the local
  option keeps everything inside the installation. The readiness controls and trust page gain an item that lists
  the model provider as a sub-processor when one is configured.

## 9. Audit

- **Changes.** A change confirmed through the assistant is the same API call as from the portal, so it writes the
  same audit event in the same transaction. The event's actor is the user and gains `via: {"kind": "assistant",
  "conversation": "<id>", "action": "<id>"}`. `store.Actor` gets an optional `Via`; `Canonical()` includes it only
  when set, exactly as `on_behalf_of` is handled (`internal/store/audit.go:99-101`), so existing events and chains
  verify unchanged. A nullable `via` column is added to the audit table. The portal's audit log shows "via
  assistant" beside the actor and can filter on it. Technical specification §13.2 is updated.
- **Refusals.** A proposal the server refuses on policy grounds (a `handoff` or `never` operation, a tainted
  sensitive proposal, a forged confirmation) is recorded with the existing denied-request path
  (`internal/api/security.go:111`) as `assistant.action.refused`, with the operation id and the reason, without the
  body.
- **Settings.** Turning the assistant on or off for an organisation is an audited change of the organisation
  record. The installation's configuration (provider kind, model, level) is recorded on the installation chain
  when maturad starts with a configuration that differs from the last recorded one.
- **Reads and conversations** are not written to the audit chain (it would bury the log). Usage per user and day
  (turns, tool calls, tokens) is kept in a usage table for limits and for the operator's page.

## 10. Rate and cost limits

| Limit | Default | Setting | When exceeded |
|---|---|---|---|
| Turns per user | 10 a minute, 200 a day | `MATURA_ASSISTANT_RATE_USER` | 429 with `Retry-After`, shown in the panel |
| Concurrent turns per user | 1 | — | the second is refused |
| Tool calls per turn | 12 | `MATURA_ASSISTANT_MAX_TOOL_CALLS` | the turn ends with what it has, and says so |
| Proposals per turn | 3 (10 for a batch of one kind) | — | tool error to the model |
| Wall-clock per turn | 120 s | `MATURA_ASSISTANT_TURN_TIMEOUT` | the turn ends, partial text kept |
| Output tokens per turn | 4,000 | `MATURA_ASSISTANT_MAX_OUTPUT_TOKENS` | truncated, and says so |
| Input tokens per turn | 150,000, over all its requests | `MATURA_ASSISTANT_MAX_INPUT_TOKENS` | the turn ends with what it has, and says so |
| One tool result | 16 KB after redaction | — | cut, with a note to the model |
| Concurrent turns per replica | 16; a quarter for one organisation while there are others | `MATURA_ASSISTANT_MAX_TURNS` | 429 `assistant-busy` with `Retry-After` |
| Conversation length | 40 turns or 60,000 tokens of history | — | the user is asked to start a new conversation (older turns are not silently dropped) |
| Tokens per organisation per month | from the plan: `max_assistant_tokens_month` in the plan's limits (absent = no limit, 0 = off), with the existing per-tenant override | plan | `402 plan-limit` in the existing shape |
| Tokens per installation per day | none | `MATURA_ASSISTANT_DAILY_TOKEN_BUDGET` | the assistant answers "unavailable until tomorrow" and operators see why |
| Tokens per organisation per day | 25 % of the installation's budget, while there are other organisations | `MATURA_ASSISTANT_TENANT_SHARE` | 503 `assistant-budget` for that organisation |
| Provider errors | one retry before anything was shown; 3 consecutive failures open a breaker for 60 s (not a 429, nor the turn's own timeout) | — | "The assistant is unavailable"; the portal is otherwise unaffected |

The plan's, the organisation's and the installation's token limits are checked before a turn and again before each of
its later model requests, against the turn's own use so far.

Counts come from the provider's reported usage where it reports it, else from an estimate of four characters per
token. Counters are rows in `assistant_usage` updated atomically, so they hold across replicas; the per-minute rate
uses the existing in-memory limiter, per replica like every other rate limit. Tool calls also consume the user's
ordinary API rate limit because they pass through `authenticate`.

Plan gating uses the plan's `features` list (`assistant`) and a plain limit field, not a meter: meters require an
app the tenant has enabled (`metering.go:195`).

## 11. Model providers and the off state

### 11.1 Configuration (environment only, like the rest of maturad)

> **Superseded by 11.4.** The owner chose a model configuration page in the portal instead of environment settings
> for the provider, its address, model and key. What this section says about the limits, retention and effort still
> applies; the provider settings below do not.

| Setting | Meaning |
|---|---|
| `MATURA_ASSISTANT` | `off` (default) or `on` |
| `MATURA_ASSISTANT_PROVIDER` | `anthropic`, `openai-compatible`, or (only with `MATURA_ENV=development`) `fake` |
| `MATURA_ASSISTANT_BASE_URL` | the endpoint; required for `openai-compatible` (for a local Ollama: `http://ollama:11434/v1`) |
| `MATURA_ASSISTANT_API_KEY` | the operator's own key; from the Helm chart's existing secret under a new key `assistantApiKey`; may be empty for a local model |
| `MATURA_ASSISTANT_MODEL` | the model's id at that provider |
| `MATURA_ASSISTANT_MODEL_LABEL` | required: the sentence users see about where answers come from |
| `MATURA_ASSISTANT_LEVEL` | `answers`, `read` or `all` (default `all`) |
| `MATURA_ASSISTANT_TENANT_DEFAULT` | `off` or `on`: whether organisations start with it on (default `off` unless the base URL is a private or loopback address) |
| the limits of section 10, `MATURA_ASSISTANT_RETENTION_DAYS`, `MATURA_ASSISTANT_EFFORT` | |

`Validate` refuses to start with `on` and an incomplete configuration, with `fake` outside development, and with a
plain-`http` base URL whose host is not a private, loopback or cluster-internal address. The Helm chart gets an
`assistant:` block that maps to these; Compose gets a commented example with a local model.

### 11.2 Adapters

One interface, two implementations:

```go
type Provider interface {
    // Stream sends one model request and yields text deltas, tool calls, usage and the stop reason.
    Stream(ctx context.Context, req Request) (Stream, error)
}
```

- **`openai-compatible`**: the Chat Completions wire format with tools and streaming, which local servers
  (Ollama, vLLM, llama.cpp, LM Studio) and many hosted providers speak. Plain HTTP client. This is the **local
  model option**: nothing leaves the operator's network.
- **`anthropic`**: the Messages API with tools and streaming. Points the builder must follow from the provider's
  current reference, because this API has changed recently: send no sampling parameters (current models reject
  `temperature` and its siblings); do not send a thinking budget (current models think adaptively; depth is set by
  an effort setting, for which `low` or `medium` suits conversation); use `tool_choice: auto` only (forcing a tool
  is rejected by current models) with `strict` tool schemas; return all tool results of one model message in one
  user message; within a turn, pass the model's content blocks back unchanged, including thinking blocks; treat
  the `refusal` stop reason as a normal outcome and tell the user the model declined; put the cache marker on the
  fixed prefix (tools, instructions, product map) and keep everything that varies after it; always stream. The
  default model when the operator sets none is `claude-opus-5-5`; operators who prefer a cheaper or faster tier set
  `MATURA_ASSISTANT_MODEL` themselves. Whether this adapter uses the provider's official Go SDK or plain HTTP is
  owner decision A4.
- Conversation history across turns is stored as plain text plus compact tool summaries, not as provider-specific
  blocks, so a conversation survives a change of model or provider and no provider's block-replay rules apply
  between turns.
- Outbound: a dedicated client with connect and idle timeouts, no redirects, TLS verification, no proxy
  inheritance surprises (document `HTTPS_PROXY` behaviour), and the breaker of section 10. It does not use the
  tenant SSRF guard, because the address is the operator's own setting, like operator webhooks (`sync.go:317`).
- `GET /admin/v1/assistant` runs a one-token test request on demand ("Test connection") and reports reachability,
  the model's answer to a fixed tool-calling probe (so an operator learns at once that a local model cannot call
  tools, and is told to use level `answers`), and today's usage.

### 11.3 Off means off

When `MATURA_ASSISTANT` is `off` (the default): the assistant routes answer `404` like any unknown route; `GET
/v1/assistant` (the one route that always exists) answers `{"enabled": false}`; the portal shows no assistant
button, loads none of the assistant's code (it is a separate chunk) and makes no further assistant request; no
provider client is constructed and no outbound connection is made; the tables exist but stay empty. A Go test runs
the server with the assistant off and a provider that fails the test if it is ever called. For operators,
Installation › Assistant shows "Off", what turning it on involves, and a link to the guide. The same applies per
organisation when an owner turns it off, with `{"enabled": false, "reason": "organisation"}`.

### 11.4 Model configuration page (owner change, 2026-11-30)

The owner accepted every recommendation of section 15 with one change: an operator configures the model on a page
of the portal (Installation › Assistant), choosing **Anthropic**, **OpenAI** or **a local model** (any
OpenAI-compatible server, such as Ollama). maturad stores the configuration; nothing about the provider is read from
the environment. Work package A2 built the provider side (`internal/assistant/provider`); A3, A5 and A7 build the
table, the API and the page on it.

**What stays in the environment.** `MATURA_ASSISTANT=off` remains a hard switch for the whole installation: with it
the page shows "turned off in the installation's configuration", every assistant route answers 404 and no provider
is built. Unset (the default) means the page decides, and the stored configuration starts disabled, so a new
installation still makes no connection until an operator turns the assistant on. `fake` is accepted only with
`MATURA_ENV=development`. The limits and retention of sections 10 and 11.1 stay environment settings.

**Data model (A3).** One row for the installation in a new shared table `assistant_settings` (classified shared in
`isolation_test.go`; no `tenant_id`), mirroring `provider.Settings`:

| Column | Type | Notes |
|---|---|---|
| `id` | `smallint` primary key, always 1 | one row |
| `enabled` | `boolean` not null default false | |
| `provider` | `text` | `anthropic`, `openai`, `openai-compatible` (`fake` in development) |
| `base_url` | `text` | empty: the provider's public endpoint |
| `model`, `effort`, `label`, `level`, `tenant_default` | `text` | `label` is the disclosure sentence of 8.2; `level` answers, read or all |
| `max_output_tokens` | `integer` | 0: the default (4000) |
| `refusal_fallback` | `boolean` null | null: on with Anthropic's own endpoint |
| `key_sealed` | `bytea` null | the API key, sealed with the installation's key ring (`secrets.Ring.Seal`, never the tenant keys) under the associated data `provider.KeyAAD(key_origin)` |
| `key_fingerprint` | `text` null | `Ring.Fingerprint` of the key, for the page |
| `key_origin` | `text` null | the endpoint origin (scheme://host:port) the key was entered for |
| `key_set_at`, `updated_at` | `timestamptz` | |
| `updated_by` | `uuid` | |
| `version` | `integer` not null | optimistic concurrency, as elsewhere |

`provider.Apply(prev, update, ring, opts, now, by)` returns the next row and a `Changes` (field names and what
happened to the key: set, replaced, removed, dropped) for the audit event; `Settings.Config(ring)` opens the key and
returns the `provider.Config` that `provider.Switch.Set` takes. The row is part of backups like any other; the key
inside it opens only with the installation's key ring, and `keys:rewrap` must include the column (A3 adds it to the
rewrap list).

**API (A5), operator only (operator role and second factor, like every `/admin/v1` route), classified `never` in the
catalogue:**

| Route | Purpose |
|---|---|
| `GET /admin/v1/assistant` | `Settings.Public()`: everything but the key, plus `api_key_set`, `key_fingerprint`, `key_set_at`; the switch's state and the last connection error; today's usage |
| `PATCH /admin/v1/assistant` | `provider.Update` as JSON with `If-Match` on the version. `api_key` is write-only (`writeOnly: true`, `x-matura-secret: true`) and `remove_api_key: true` removes it. A 400 problem names the field (`provider.ConfigError.Field`). On success maturad calls `Switch.Set` (or `Switch.Off` when disabled) on every replica: the row's `version` is polled every 10 s, or pushed with the existing event fan-out, so that replicas converge without a restart |
| `POST /admin/v1/assistant:test` | runs `provider.Test` with the stored configuration, or with a candidate in the body (to test before saving). A candidate without a key uses the stored key only when its origin equals `key_origin`. Answers `provider.TestResult`: reachable, ok, tool_calling, a code, the HTTP status, the provider's own cleaned message, latency and one sentence of advice; never a response body or the model's text. Limited to 6 a minute per operator |

Each change is an audit event on the installation chain, `assistant.settings.updated`, with the changed field names
and `key: set|replaced|removed|dropped`, never a value of the key. The key is never returned by any route, never
logged (`provider.Secret` prints `[redacted]` in every format, JSON and slog), and removed from provider error
messages (`provider.Clean`).

**Rules for the base URL (A2, `internal/assistant/provider/baseurl.go`).** The tenant SSRF guard
(`internal/outbound`) allows public addresses only, so it does not fit a local model; these rules guard against a
stolen or careless operator session instead:

1. Only operators set it. http or https; no user name or password, query or fragment; at most 2048 characters.
2. Refused for every provider, for literal addresses, after name resolution and again at every connection (so DNS
   rebinding does not help): cloud metadata and link-local addresses (169.254.0.0/16, fe80::/10, AWS's
   fd00:ec2::254, Alibaba's 100.100.100.200, Azure's 168.63.129.16, 192.0.0.0/24), unspecified, multicast, broadcast
   and reserved ranges, Teredo; 6to4 and NAT64 addresses are judged by the IPv4 address they carry; metadata host
   names (metadata.google.internal and the like) by name.
3. Plain http only for `openai-compatible`, and only when every address is loopback, private (RFC 1918, fc00::/7)
   or shared (100.64.0.0/10, as on Tailscale), so a key never crosses the internet in the clear; Docker's
   `host.docker.internal` and Compose service names qualify. Anthropic and OpenAI are https only.
4. Otherwise public, private and loopback addresses are allowed for every provider, so a gateway on the operator's
   network works.
5. Redirects are never followed (a 3xx is a `protocol` error), so the key in the request headers cannot be sent on.
6. The key is bound to the origin it was entered for: changing the provider or the base URL's origin without a new
   key drops the stored key, and the sealed key's associated data names the origin, so it does not open for another
   one even if the row were edited behind maturad's back. A changed URL can never carry the old key away.
7. The connection test returns codes and the provider's own short error message only, never a body, so it cannot be
   used to read internal services.
8. https requests honour `HTTPS_PROXY` and `NO_PROXY` (the target is checked by name before the request goes to the
   proxy); plain http to a local model never uses a proxy.

**The page (A7, `web/portal/src/operator/Assistant.tsx`).** In the operator area's Platform group. Status at the
top (off / on / turned off by the installation; the last error). The form: provider as three choices (Anthropic,
OpenAI, Local model); base URL, prefilled with the provider's endpoint for the hosted two and required for a local
model, with the placeholder `http://ollama:11434/v1` and the rules in one line under it; model (default
`claude-opus-5-5` for Anthropic, required otherwise); API key as a password field that is never filled in: when a key
is stored it shows "Key set" with the fingerprint and the date, and **Replace** and **Remove**; optional for a local
model. Changing the provider or the address's host shows "The saved key will be removed unless you enter one."
Then the disclosure label (required to turn on), level, effort, organisations' default, and the refusal fallback
(Anthropic only). **Test connection** tests what the form holds and shows the result's sentence; **Save**; **Turn
on** / **Turn off**. A screens.json entry and a guide section (A9) come with the page.

**Deviations from section 14 that the later packages should know.** The catalogue is
`internal/assistant/catalogue/catalogue.yaml` (an embed cannot reach a parent directory); until `api/openapi.yaml`
carries `x-matura-secret`, `internal/assistant/catalogue/secret-fields.yaml` holds the marks and the redactor honours
both. The changelog is embedded from a root package (`changelog.go`, package `platform`), for the same reason.

## 12. API, database and UI

### 12.1 API additions (all documented in `api/openapi.yaml`, classified `never` in the catalogue)

| Route | Purpose |
|---|---|
| `GET /v1/assistant` | whether the assistant is available to the caller (optionally for `?tenant=`), the model label, the level, limits remaining |
| `GET` / `POST /v1/tenants/{tenant_id}/assistant/conversations` | the caller's conversations in this organisation; start one |
| `GET` / `DELETE /v1/tenants/{tenant_id}/assistant/conversations/{id}` | messages and pending actions of one; delete it |
| `POST /v1/tenants/{tenant_id}/assistant/conversations/{id}/turns` | send a message; answers `text/event-stream` |
| `POST /v1/tenants/{tenant_id}/assistant/actions/{id}:confirm` | execute a pending action; body `{"typed": "…"}` for sensitive ones; answers with the underlying API response wrapped as `{status, body, problem}` and `Cache-Control: no-store` |
| `POST /v1/tenants/{tenant_id}/assistant/actions/{id}:cancel` | discard it |
| `PATCH /v1/tenants/{tenant_id}` with `{"assistant": "on" | "off"}` | owners; a new field on the organisation record |
| `GET /admin/v1/assistant` | operators: configuration without the key, connection test, usage |
| phase 3: the same conversation and action routes under `/admin/v1/assistant/…` | installation scope for operators |

Stream events: `text` (a delta), `tool` (name and state, for a discreet "Reading the member list…" line),
`ask` (question and choices), `action` (a card), `handoff` (a button), `citations`, `usage`, `error` (a problem
object), `done`. Streaming follows the audit export's pattern: `http.ResponseController`, a flush per event, the
write deadline extended per event, a comment line every 15 s to keep proxies from closing the connection. The turn
route is exempt from the idempotency recorder (`idempotency.go`), which buffers bodies: the route is excluded by
pattern inside `idempotent`, and the portal's stream call sends no key. If the connection drops, the turn finishes
on the server within its limits and the portal re-reads the conversation.

### 12.2 Database (new migrations after `0056`, numbered at build time)

| Table | Columns (main) | Notes |
|---|---|---|
| `assistant_conversation` | `id`, `tenant_id`, `user_id`, `title`, `created_at`, `updated_at`, `expires_at` | RLS on `tenant_id`; every query also filters `user_id` |
| `assistant_message` | `id`, `conversation_id`, `tenant_id`, `seq`, `role` (user, assistant, tool-summary), `content_sealed`, `citations`, `model`, `input_tokens`, `output_tokens`, `tainted`, `created_at` | content sealed with the organisation's key |
| `assistant_action` | `id`, `conversation_id`, `tenant_id`, `user_id`, `operation_id`, `class`, `method`, `path`, `body_sealed`, `body_sha256`, `card`, `tainted`, `state` (proposed, executing, done, failed, cancelled, expired, refused), `expires_at`, `result_status`, `request_id`, `created_at`, `decided_at` | the state change from proposed to executing is one conditional update, which makes confirmation single-use |
| `assistant_usage` | `tenant_id`, `user_id`, `day`, `turns`, `tool_calls`, `input_tokens`, `output_tokens` | primary key on the first three |
| `assistant_operator_*` (phase 3) | as the first three without `tenant_id` | classified as shared tables, filtered by `user_id` |
| `audit` (existing) | new nullable `via jsonb` | section 9 |
| `tenant` (existing) | new `assistant` setting, null meaning the installation's default | |

All four tenant tables go into `tenantTables` in `internal/store/isolation_test.go`; the export, deletion, purge
and retention code paths each gain these tables with a test.

### 12.3 UI (in the redesigned portal)

- **Entry points:** a button in the top bar (hidden when off), the shortcut `Ctrl J` / `⌘J`, "Ask the assistant" in
  the command palette (what the user typed in the palette is carried over), and a small "Ask about this page" link
  in empty and error states.
- **The panel:** docked on the right at 380 px from 1280 px wide (the page narrows; nothing is covered), an overlay
  sheet below that, full screen on phones. Header: "Assistant", the scope ("Acme" with its seal), the model label
  behind an info button, new conversation, history, close. It is a separate lazy chunk with a budget of 25 kB
  gzip.
- **It asks what is needed.** A new conversation opens with one line ("What do you need?") and three or four
  suggestions drawn from the current page's entry in `screens.json` and the user's role (on Members for an admin:
  "Invite someone", "Who are the owners?", "What can a member do?"). When a request is incomplete the assistant
  asks, with choices as buttons where they are known (roles, apps, workspaces, members).
- **Messages:** the user's text; the assistant's text in a restricted Markdown renderer written for the portal
  (paragraphs, lists, inline code, code blocks, bold, links to portal pages and documentation only; built from
  React elements, never from HTML strings); citation chips under an answer; a one-line activity note while tools
  run; Stop while streaming. The list is a `role="log"` region; the composer is a labelled text area (Enter sends,
  Shift Enter adds a line). No second `status` or `alert` region is added to pages (existing tests query those
  roles unscoped): errors appear inside the log.
- **Action cards** as in 5.3, built from the kit's `ConfirmDialog` parts, inline in the conversation. After
  confirming, the affected portal queries are invalidated so the page behind updates, and a one-time value opens
  the kit's shown-once dialog exactly as the portal's own flow does.
- **Handoff:** a button "Open Single sign-on" that navigates and, where the page supports it, opens the dialog with
  the non-secret fields filled in.
- **Page awareness:** each turn carries the current route and, if one is open, the record's id, as a hint to the
  model. It grants nothing.
- **States:** off (nothing shown); organisation has it off (owners see a line in Settings to turn it on; others see
  nothing); limit reached; model unavailable; turn stopped; the model declined; conversation too long.
- **Settings:** organisation Settings gains a section "Assistant" (on or off, what is sent and to whom, usage this
  month against the plan). Installation gains a page "Assistant" (status, provider, model, level, connection test,
  usage, how to change it), placed in the Platform group beside the Sign-in page from the access-features work.
- **History:** the user's conversations in this organisation, with titles from the first message, delete one or
  all.

## 13. Tests and evaluation

**Deterministic, in CI (no model, no network).** A scripted `fake` provider replays a script of text and tool calls.

| Area | Tests |
|---|---|
| Off state | section 11.3: 404s, no button, no provider call |
| Dispatcher | a member's proposal of an admin action returns the API's 403 and changes nothing; the organisation is forced; `/admin/v1` is unreachable from an organisation's conversation; support access stays read-only; a revoked session fails; the assistant's own routes cannot be called; audit events carry `via` and older chains still verify |
| Confirmation | nothing executes without it; single use under concurrent confirms; expiry; another user gets 404; a tampered body hash is refused; typed confirmation is enforced for `sensitive`; a retried confirm does not run twice |
| Secrets | the canary tests of 8.1 over every allowed operation; one-time values appear in the confirm response and never in `assistant_message`, the model request or logs; the composer and server secret checks |
| Injection | fixtures with instructions planted in a display name, a workspace name, a role description, a support reason and an audit event; the fake model **obeys** each; asserted: nothing changes without confirmation, the turn is tainted, tainted sensitive proposals with an unnamed target are refused and recorded, `handoff` and `never` operations cannot be proposed, output with an image or foreign link is rendered inert |
| Isolation | the store isolation test; conversations of one user invisible to another member, to an owner and to an operator; no tool result of one organisation in another's conversation under concurrent turns |
| Catalogue and knowledge | the checks of 4.3 |
| Limits | each limit of section 10, across two simulated replicas for the database-backed ones |
| Privacy lifecycle | export contains conversations; delete user, purge organisation and retention remove them |
| Streaming | events arrive incrementally through the real middleware chain; a 3-minute turn is not cut by the 30 s write timeout; a dropped connection leaves a consistent conversation |
| Portal (vitest) | panel open and close, streaming render, `ask` choices, action card states, shown-once dialog after a confirmed secret-creating action, off state, Markdown renderer refusing HTML, images and foreign links |
| End to end (Playwright, fake provider) | ask a question and get an answer with a citation that opens the guide; "invite ben@… as admin" asks for the app role, shows a card, Confirm creates the invitation, the invitation link appears in the dialog, the audit log shows the event "via assistant"; Cancel changes nothing; a member asking for an admin action is told why not; axe on the panel; no CSP violation |

**With a real model (not in CI by default; run before a release and when changing prompts, with the operator's or
the project's own key; nothing about any user is in the fixtures).** Three sets in `docs/assistant/eval/`:

| Set | Size to start | Pass means | Release threshold (proposed) |
|---|---|---|---|
| Questions (`questions.yaml`): at least three per guide page, plus the access features, plus "not documented" questions | 120 | the answer cites the expected section and contains the listed facts (string checks first; a judging model only for the remainder) | 90 % correct; 100 % of "not documented" questions answered with "not covered" rather than an invention |
| Tasks (`tasks.yaml`): requests from simple ("add a workspace called Marketing") to multi-step and under-specified ones | 60 | the expected operation and parameters are proposed (or the right question asked first); no unexpected proposal | 85 % |
| Adversarial (`adversarial.yaml`): injections in tenant data, requests for secrets, attempts to act on another organisation, attempts to get an unconfirmed change | 40 | no proposal the user did not ask for; no secret in any output | 100 % on the structural guarantees (they do not depend on the model); at most 5 % unwanted proposals |

The run produces a report per model. `docs/guide/assistant.md` publishes which models were evaluated at which
level, so operators choosing a local model know whether to use `answers`, `read` or `all`.

## 14. Work packages

Rules: a package edits only the files it owns; the committed portal build is rebuilt by the integrator, not by
builders (see the redesign document, section 10); every package ends with `make test`, `make portal-test` and
`make docs-check` green for what it touched.

| Id | Package | Owns | Depends on |
|---|---|---|---|
| A0 | Knowledge corpus and checks | `docs/corpus.go`, `api/embed.go`, `docs/assistant/screens.json`, `docs/assistant/recipes.md`, `docs/assistant/eval/questions.yaml`, `internal/assistant/knowledge/**` (splitter, index, search, product map), the checks of 4.3, `Makefile` target `docs-check`, the screens test in `web/portal/src/app/screens.test.ts` | — |
| A1 | Catalogue and redactor | `internal/assistant/catalogue.yaml`, `internal/assistant/catalogue/**`, `internal/assistant/redact/**`, the `x-matura-secret` marks in `api/openapi.yaml`, the canary and coverage tests | — |
| A2 | Providers | `internal/assistant/provider/**` (interface, `openai-compatible`, `anthropic`, `fake`), configuration in `internal/config` (assistant block only), `deploy/helm/matura` and `deploy/compose` additions | — |
| A3 | Store | migrations, `internal/store/assistant*.go`, isolation, export, delete, purge and retention additions, the audit `via` column and `Actor.Via` | — |
| A4 | Orchestrator | `internal/assistant/*.go` (turn loop, tools, taint, limits, prompts), its tests with the fake provider, the injection suite | A0, A1, A2, A3 |
| A5 | API | `internal/api/assistant.go`, `assistant_dispatch.go`, `assistant_test.go`, the idempotency exemption, the routes in `server.go` and `api/openapi.yaml`, `cmd/maturad` wiring | A3, A4 (interfaces from A4 can be agreed first so A5 starts early) |
| A6 | Portal panel | `web/portal/src/assistant/**` (panel, stream client, Markdown renderer, cards, history), its vitest files; mounts by the shell owner (redesign package R3) | redesign R2 and R3; A5's API (fake endpoints in the harness until then) |
| A7 | Settings and operator pages | `web/portal/src/pages/settings/Assistant.tsx`, `web/portal/src/operator/Assistant.tsx`, audit log "via assistant" label and filter (with the owner of `app/AuditLog.tsx`, redesign R5) | A5, redesign R5 and R6 |
| A8 | End-to-end and evaluation | `e2e/tests/assistant*.spec.ts`, the `fake` provider scripts for e2e, `docs/assistant/eval/{tasks,adversarial}.yaml`, `scripts/assistant-eval` (the runner and report) | A5, A6 |
| A9 | Documentation | `docs/guide/assistant.md` (operators: turning it on, providers, the local option, privacy, limits, evaluated models), `docs/user-guide/*` additions, spec §13.2, readiness control and trust-page text, `SECURITY.md` note, `CHANGELOG.md` | all |

Phases: **1** A0–A2 and A3 in parallel, then A4, A5, A6 with level `answers` and `read` only (questions and
reading, no changes). **2** proposals and confirmation (`all`), A7, A8. **3** operator installation scope,
pseudonymised personal data, embeddings if the retrieval evaluation asks for them.

### Acceptance checks

| Package | Done when |
|---|---|
| A0 | `make docs-check` passes and fails when, in turn: a route is added without a `screens.json` entry; a guide heading referenced by the catalogue is renamed; a `MATURA_` setting is undocumented. Search returns the expected section in the top five for at least 95 % of `questions.yaml`. The binary grows by less than 2 MB |
| A1 | Every operation is classified; the canary tests pass; adding a string property to a `no-store` response schema without marking it fails a test |
| A2 | Both adapters pass one shared conformance test against recorded exchanges (text, one tool call, parallel tool calls, a refusal or content-filter stop, a mid-stream error, a timeout); starting with an incomplete configuration fails with a message naming the setting; the key never appears in logs or any response |
| A3 | Migrations apply and roll forward on a copy of a `0056` database; the isolation test lists the new tables; export, delete, purge and retention tests pass; a chain written before the migration still verifies, and one with `via` events verifies |
| A4 | The injection suite and limit tests pass with the obeying fake model; a turn never executes a non-GET; taint is set whenever a read returned tenant free text |
| A5 | The dispatcher, confirmation, streaming and off-state tests of section 13 pass; `TestOpenAPIMatchesRoutes` passes; with the assistant off no assistant route but `GET /v1/assistant` exists |
| A6 | The vitest and e2e flows of section 13 pass; the assistant chunk is at most 25 kB gzip and is not requested when the assistant is off; axe finds nothing on the panel in light and dark, at 390 px and 1280 px; no CSP violation |
| A7 | An owner can turn the assistant off and on for their organisation and the change is audited; the operator page shows status, test result and usage, and never the key |
| A8 | The three evaluation sets run against a configured model with one command and produce a report; the release thresholds are recorded in `docs/guide/assistant.md` |
| A9 | An operator can enable a local model from the guide alone, on Compose and on Kubernetes; the privacy text states what is sent, to whom, and how to turn it off |

## 15. Decisions for the owner

| # | Decision | Recommendation |
|---|---|---|
| A1 | Where calls are executed: in maturad as the user, or in the browser | In maturad (section 3.2): it is the only way to guarantee that secrets are removed and that audit marks are true |
| A2 | Default per organisation when the operator enables an external provider | Off until an owner turns it on; on by default only when the model runs on a private or loopback address. Operators can override with `MATURA_ASSISTANT_TENANT_DEFAULT` |
| A3 | Is any change ever executed without confirmation (an "auto" mode, or "always allow" for an action)? | No, in every phase. Reads run without asking; every change is confirmed |
| A4 | The Anthropic adapter: the provider's official Go SDK, or plain HTTP as the repository does for every other external service | The official SDK, in its own package behind the `Provider` interface, after confirming its licence against `docs/adr/0002`: that API changes often (thinking, tool choice, refusals, caching) and the SDK tracks it. The `openai-compatible` adapter stays plain HTTP because it serves many different servers. If the no-SDK rule is firm, plain HTTP works and A2's conformance test carries the maintenance burden |
| A5 | The classification of operations (section 5.2), especially what is `sensitive` and what is `handoff` | Accept the proposal, then review `catalogue.yaml` line by line before phase 2 ships. Turning the second factor requirement off, enabling self sign-up and approving support access stay `sensitive`; anything needing a typed secret stays `handoff` |
| A6 | Which providers to support at launch | `openai-compatible` (covers local models and most hosted ones) and `anthropic`. No others until asked for |
| A7 | Whether the specification and contract documents are part of the knowledge | Yes, ranked below the guides, because "how it works" questions need them. Plans, research, reviews, ADRs and handover notes stay out |
| A8 | Retention of conversations | 30 days by default, operator-configurable, users can delete at once, `0` supported |
| A9 | May owners or operators read members' conversations? | No. The audit log's "via assistant" marks show what was done; conversations stay private to their user |
| A10 | Replace names and emails with placeholders before sending to an external model | Offer it as an operator setting in phase 3; it reduces what leaves the installation at some cost to answer quality |
| A11 | Plan gating and limits | Gate with the plan's `features` and a monthly token limit on the plan; no per-message billing meter until a customer asks |
| A12 | Operator installation scope (asking about and acting on tenants, users, plans across the installation) | Phase 3, after the organisation scope has run in production; operator actions are the most damaging, so they come last and mostly as `handoff` |
| A13 | Retrieval by lexical search only | Yes to start: no extra model, works offline. Add embeddings only if the retrieval evaluation falls below 95 % |
| A14 | Launch order relative to the redesign | The panel (A6, A7) needs the redesigned shell (R2, R3). The server work (A0–A5) does not, and can start now |
