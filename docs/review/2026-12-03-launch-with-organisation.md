# Launch with the organisation already chosen (P4 spike)

*2026-12-03 · spike for package P4 of [plug-and-play](2026-12-02-plug-and-play.md) §7 · branch `launch-readiness` ·
read-only: nothing was built, run or changed for this document.*

The question: can the app tile open a Matura address that records the chosen organisation for the person's sign-in
session and the app's client, then send the browser to the app's plain address, so that a standard OIDC app gets a
token for that organisation without sending `matura_tenant`?

How to read the marks:

- **[C]** read in the code of this repository (file given).
- **[S]** read in a primary source fetched on 2026-12-03 (section 9).
- **[J]** my judgement, or behaviour I expect and did not run. Each one the design depends on has a test in section 7.

## 1. Verdict

**Works, with one change on each side.** Keycloak needs no new endpoint and no change to the token mapper.

| Question | Answer |
|---|---|
| Can the choice be set outside an authorisation request? | **Not inside Keycloak, and it does not need to be.** Keycloak has no admin call that writes a note on a sign-in session; a new endpoint in the extension could, but is the wrong place (section 4). The choice is recorded **in maturad** instead, and Keycloak's chooser step, which already asks maturad at every browser sign-in, reads it. |
| What must change? | **maturad:** a small table, a launch address, one field more in the answer to `tenant-choices`. **Keycloak extension:** the chooser sends the sign-in session's id and honours the recorded choice (about 30 lines in `MaturaOrganisationChooser`, none in `MaturaTokenMapper`). **Portal:** the tile uses the address maturad gives. |
| Does a standard OIDC app then get the right token? | **Yes, when it starts a sign-in.** An app that is not signed in gets a token for the launched organisation with no page. An app that is **already signed in** to another organisation stays there until it sends a new authorisation request: nothing Matura does may change that from outside (section 5.3). The fix is configuration: make `launch.url` the app's "start sign-in" address (section 3.5). |
| Size of the build | **M: 5 to 6 days** (section 8). |

## 2. What the code does today

### 2.1 How a token gets its organisation

| Step | Behaviour | Where |
|---|---|---|
| Authorisation request | Keycloak keeps every parameter it does not know as a client note `client_request_param_<name>` on the authentication session. So `matura_tenant` becomes `client_request_param_matura_tenant`. | **[S]** `AuthorizationEndpoint.updateAuthenticationSession`, `AuthzEndpointRequestParser.extractAdditionalReqParams` |
| End of sign-in | The notes are copied to the client session with `setNote`, one per sign-in session and client; a note with the same name is replaced. | **[S]** `TokenManager.attachAuthenticationSession`; **[C]** technical specification §6 ("measured on Keycloak 26.8.2") |
| Every token | The mapper takes the organisation from the token request's `matura_tenant` (code exchange or refresh only), else from the client-session note, and sends it to `POST /internal/v1/token-context`. With none, maturad uses the one used last. No answer, no token. | **[C]** `MaturaTokenMapper.java:92-109,194-217`; `internal/store/tokens.go:170,304` |
| The chooser | A required action whose `evaluateTriggers` runs at every browser sign-in to an app, also a silent one by cookie. It asks `POST /internal/v1/tenant-choices` (user, client, identity provider) and decides. | **[C]** `MaturaOrganisationChooser.java:84-112`; **[S]** `AuthenticationManager.actionRequired` calls `evaluateRequiredActionTriggers` |
| The chooser's rule | Request names one, or `@last`: leave. Nothing to choose: leave. `@choose` with two or more: page. Exactly one selectable: use it. Else the one chosen on the page earlier in this sign-in session (user-session note `matura.tenant`): use it. Else with `prompt=none`: the preselected one. Else: the page. | **[C]** `MaturaOrganisationChooser.java:54-72` |
| Result | Written to the authentication session's `client_request_param_matura_tenant`: "as if the app had asked for it". | **[C]** `MaturaOrganisationChooser.java:109-111,140` |

### 2.2 What a plain OIDC app gets today

A person in organisations A and B clicks the tile of app X in B's portal. X is a standard OIDC app and sends no
`matura_tenant`.

| X is | Result today |
|---|---|
| not signed in | The chooser's page, although the person has just said "B" by clicking in B's portal. With `prompt=none`: the organisation used last in **any** app, which may be A. |
| signed in to A | X stays in A. |

The launch address of the contract (§2.4, `launch.url` with `{tenant}`) solves both, but only for an app that reads
the address and sends `matura_tenant`: that is Matura-specific code (plug-and-play §4, row 6).

### 2.3 The facts the design rests on

| Fact | Source |
|---|---|
| The portal's token carries `sid`, the id of the Keycloak sign-in session; maturad already reads it (`Principal.SessionID`) and uses it to keep "this session" when ending others. | **[C]** `internal/api/auth.go:37,242,327`, `sessions.go:145-157`; **[S]** `TokenManager.initToken`: `token.setSessionId(userSession.getId())` |
| For a browser that is already signed in, the authentication session of a new authorisation request has the sign-in session's id as its parent id. The chooser already relies on this to find the page's earlier choice. | **[S]** `AuthorizationEndpointBase.createAuthenticationSession` (`createRootAuthenticationSession(realm, userSessionId)`); **[C]** `MaturaOrganisationChooser.java:187-199` |
| For a fresh sign-in, the new sign-in session takes the parent id too, so the id the chooser sees is always the id tokens will carry as `sid`. | **[S]** `AuthenticationProcessor.attachSession` |
| `tenant-choices` is not cached and grants nothing; `token-context` decides at every token. | **[C]** `MaturaClient.java:164-180`, `internal/api/internal.go:137-160` |
| A launch address may have no placeholder; it must be on the origin of one of the app's redirect URIs. | **[C]** `internal/store/manifest.go:98-131` |
| The realm rotates refresh tokens, and access tokens live 300 seconds. | **[C]** `keycloak/realm/matura-realm.json` (`revokeRefreshToken: true`, `accessTokenLifespan: 300`) |

## 3. The mechanism

### 3.1 In one picture

```
Portal (B's apps)            maturad                        Keycloak                     App X (plain OIDC)
  |  GET …/launcher  ---------> |  items[].url = /v1/launch?t=<ticket>                        |
  |  click tile  -------------> |  GET /v1/launch?t=…                                         |
  |                             |  check ticket; record (user, sid, client X) -> B            |
  |  <---- 303 to X's plain launch address ---------------------------------------------->    |
  |                                                          | <--- authorisation request ---- |  (no matura_tenant)
  |                             | <-- tenant-choices(user, client X, session id) --           |
  |                             | --- mode, items, chosen = B ------------------->            |
  |                                                          |  chooser: use B, no page       |
  |                             | <-- token-context(user, X, tenant B) (decides) --           |
  |                                                          | ---- code, then token tid=B --> |
```

### 3.2 maturad

**The ticket.** For every launchable item, the launcher's answer (`GET /v1/tenants/{tid}/launcher`, and
`GET /v1/portal/{org}/apps` of an organisation's own portal) gives the address `/v1/launch?t=<ticket>` as `url`,
and the app's own expanded address as `app_url` for display. The ticket is
`base64url(payload) + "." + base64url(HMAC-SHA256(key, payload))`, the payload being the user id, the `sid` of the
token that asked, the app's client id, the organisation id and an expiry 10 minutes ahead. The key is one of
maturad's own, 32 random bytes, kept the way its other secrets are (the builder chooses the place in
`internal/secrets`), with the previous key accepted during a rotation. A token without `sid` (a service account, an
agent) gets the app's address as today, and no ticket.

**The launch address.** `GET /v1/launch?t=…`, public route, no cookie and no bearer token: the ticket is the proof.

| Check | Otherwise |
|---|---|
| Signature and expiry | 303 to the portal page `/portal/t/{tid}/apps?open=<app>` when the payload can be read; that page asks "Open X in B?" and continues with a fresh ticket after one click. An unreadable ticket: 400 |
| `Sec-Purpose` or `Purpose` says `prefetch` | 204, nothing recorded |
| The person is still an active member and the app is still enabled (the launcher's own query for one app) | 303 to the portal's apps page with the reason |

Then it writes the record and answers `303` to the app's launch address, expanded as today, with
`Cache-Control: no-store` and `Referrer-Policy: no-referrer`. The redirect target comes only from the stored
manifest, never from the request, so the route is not an open redirector.

**The record.** A new table (migration number: the next free above 0100; additive):

```sql
CREATE TABLE launch_choice (
    user_id    uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    session_id text NOT NULL,          -- Keycloak sign-in session (sid)
    client_id  text NOT NULL,          -- the app's client
    tenant_id  uuid NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
    chosen_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, session_id, client_id)
);
```

One row per person, sign-in session and client; a new launch replaces it. Rows older than 12 hours are ignored and
removed by the existing hourly housekeeping (a Keycloak sign-in session lives at most 10 hours by default). Rows of a
session ended through `DELETE /v1/me/sessions…` are removed at once. It is not a tenant-owned table: it holds no
tenant data, only ids, and belongs with `app_user.last_tenant_id`.

**`tenant-choices`.** The request gains `session_id`; the answer gains `chosen` and `chosen_at` (Unix ms) when a
record exists for that user, session and client and its organisation is selectable for the app now. Old extension
jars send no `session_id` and get no `chosen`: nothing changes for them.

`token-context` is **not** changed. It never reads the record.

### 3.3 Keycloak extension

- `MaturaClient.tenantChoices` sends `session_id`: `auth.getParentSession().getId()`.
- `MaturaClient.Choices` carries `chosen` and `chosenAt`.
- `MaturaOrganisationChooser.decide` gets one more rule, after the rules for a named organisation, `fixed`/`none`
  and `@choose`, and before the rule for `one`: **a recorded choice that is selectable is used, with no page**, also
  with `prompt=none`.
- **The newer choice wins.** When the person picks on the chooser's page, `processAction` also writes the time to a
  user-session note (`matura.tenant_at`). `decide` uses the page's choice instead of the recorded one when its time
  is later. A page choice without a time counts as older.
- The mapper, the page and the realm file stay as they are. No new flow step, no new endpoint, no new provider.

### 3.4 Portal

The tile's link is the `url` the API gives: a plain `<a href target="_blank" rel="noopener">`. Middle click, "open in
new tab" and an organisation's own portal work without script. The launcher is already fetched with `no-store`; the
page fetches it again when the tab gets focus after more than 5 minutes, so that tickets are rarely expired. The
page handles `?open=<app>` (expired ticket): it shows the question and a button.

### 3.5 The manifest

No new field is needed for P4. The existing `launch.url` decides:

| `launch.url` | Meaning |
|---|---|
| has `{tenant}` or `{tenant_id}` | today's contract: the app reads the address and sends `matura_tenant`. The record is written too and changes nothing, because a named organisation wins |
| a plain page, e.g. `https://x.example/` | works when the app is not signed in; an app signed in to another organisation stays there |
| **the app's "start sign-in" address**, e.g. `https://x.example/oauth2/authorization/matura`, `/login/generic_oauth`, `/auth/login` | **recommended for the `oidc` profile.** The app starts a new authorisation request every time, signed in or not, and so always lands in the launched organisation |

The third row is OpenID Connect's "initiating login from a third party" (Core §4): the login initiation endpoint
receives `iss` (required) and optionally `target_link_uri`, and the app sends an authentication request **[S]**. Most
OIDC libraries have such an address whether or not they honour `iss`. The integration block (P2) should say, for the
`oidc` profile, that `launch.url` is expected to be this address, and the manifest check can warn when it has no
placeholder and no path.

**Not verified:** which of our candidate apps expose such an address. For AgentCanvas nothing changes: its address
has `{tenant}` and its own code switches.

### 3.6 The gateway (P6)

`matura-gateway` uses the same record. Its launch address `/_matura/launch` starts a new authorisation request
**without** `matura_tenant`, whether or not it holds a session; the recorded choice then decides. So only a click in
the portal by the signed-in person can move a gateway session to another organisation without a page, and a forged
link to `/_matura/launch` moves nothing (design document §6).

## 4. Alternatives looked at

| Alternative | Why not |
|---|---|
| **An endpoint in the Keycloak extension** (`RealmResourceProvider`) that reads the identity cookie, writes a note on the sign-in session and redirects | A state-changing GET authenticated by a cookie: it needs a signed ticket from maturad anyway to stop forged links, plus a redirect allow-list it must fetch from maturad. It uses `AuthenticationManager.authenticateIdentityCookie`, which is Keycloak's internal API and not the documented SPI **[S]**, so every Keycloak upgrade can break it. The documentation for custom endpoints does not describe authenticating a browser at all **[S]**. More Java, more surface, no gain over 3.2 |
| **Keycloak's Admin REST API** | It lists and deletes sessions; I found no call that writes a session note. **[J]** from the published API; not exhaustively checked |
| **Change what a refresh returns** (maturad overrides the client session's organisation with the recorded one) | Would move a running app to another organisation under its feet: section 5.3. Rejected on principle |
| **The portal page posts the choice, then navigates** (`POST …/launcher/{app}:open` with the portal's bearer token) | Works and is simpler (no ticket, no key). But the tile becomes script, an organisation's own portal needs a second route with CORS, and a link to a portal route that posts for the person can be forged like today's `?matura_tenant=`. Kept as the fallback for an expired ticket, behind a click |
| **No extension change:** maturad answers `mode: one` with the launched organisation while a record is fresh | Works with the jar that is deployed today, because `decide` uses `preselected` for `one` **[C]**. But the jar sends no session id, so the record could only be per person and client, and the answer would misreport the mode. Usable for 60 seconds per launch as a stop-gap if the owner wants P4 before the Keycloak image is rebuilt. Not recommended |
| **Keep the record as "one shot"**, used once | An app whose own session ends while the Keycloak session lives would show the chooser's page in the middle of work. The page's own choice already lasts for the sign-in session; the record should behave the same |

## 5. Security analysis

### 5.1 What the record can and cannot do

The record is **an answer to a question the chooser would otherwise put to the person**. It grants nothing:

- `token-context` checks membership, the organisation's state, the app being enabled, session limits and the second
  factor at every token, whatever was recorded **[C]** (technical specification §6, the table "What is checked at
  every token issue").
- `tenant-choices` returns `chosen` only when that organisation is selectable for this person and app now.
- A request that names its organisation (`matura_tenant=<slug>`, `@last`) is not touched; `@choose` still shows the
  page.

### 5.2 Forged requests (CSRF)

| Attack | Result |
|---|---|
| A page on another site links or redirects the victim to `/v1/launch?t=…` | It needs a ticket for the victim's user id and `sid`, signed with maturad's key. Tickets are only given to a caller that proves both with the victim's bearer token. The route reads no cookie, so the browser adds nothing an attacker could ride on |
| The attacker sends the victim a ticket of **their own** | The record is written for the attacker's user and session. The victim's browser is sent to the app's plain address and signs in as the victim, in the victim's own choice. Nothing of the victim's changes |
| The attacker replays a ticket of the victim's that they saw | They need the address first: it is in the victim's portal page and browser history only (`no-referrer`, `no-store`, the app never sees it). The effect would be to record, again, a choice the victim made, for at most 10 minutes |
| A link to the app's plain address | Changes nothing: only the record decides, and only a ticket writes it |
| A link to the portal's `?open=<app>` page | The page asks and waits for a click. One click by the victim, on a Matura page that names the app and the organisation, is the same act as clicking the tile |
| Link prefetch by the browser or a mail scanner | Prefetch headers are answered 204. A scanner that fetches without them writes a record that the person's own later click would also write; it cannot choose another organisation than the ticket's |

This is **stronger than today's launch address**: `https://x.example/?matura_tenant=b` can be sent to anyone by
anyone, and the contract tells the app to treat it as "switch" (§2.4).

### 5.3 Token substitution

The danger to exclude: an app that works for A receives, without a new sign-in, tokens for B, and writes A's data
into B or shows B's data under A's name.

- The record is read **only** in the chooser, that is, only at an authorisation request. A refresh never reads it.
  This must stay so: it is the first acceptance test.
- At an authorisation request the app receives a new code and new tokens and builds its session from them, as after
  any sign-in. The organisation of a session changes only there, which is where a person changing organisation by
  the chooser's page changes it today.
- A standard OIDC app has one session per browser. After a launch for B and a new sign-in, **every** tab of that app
  is in B. A form that was open for A in another tab is sent in B's session. This is true of any single-session app
  today (contract §2.4, "Several tabs") and P4 makes it more frequent, because launching becomes the normal way to
  switch. No setting removes it; only an app that keeps the organisation per tab, or the person, does. The guide must
  say: "An app without Matura code is open in one organisation per browser at a time."

### 5.4 Two tabs, two browsers, two devices

| Case | Result |
|---|---|
| Two tabs of the portal, A and B; the person launches X from both | The later launch replaces the record. An app that starts a sign-in on each launch ends in the later organisation in all its tabs (5.3). An app that is already signed in and does not start one stays where it was |
| X is Matura-aware and sends `matura_tenant` with every refresh | Unaffected: a named organisation wins everywhere **[C]** |
| The same person on another device or browser profile | Another Keycloak session, another `sid`: no record matches, the chooser's page appears. The record never crosses sessions |
| The person signs out and in again | A new `sid`; the old record matches nothing and is removed after 12 hours |
| Another person uses the same browser after sign-out | The key includes the user id and the session id; nothing of the first person's matches |
| The person launches B, later picks A on the chooser's page (`@choose`), later the app signs in again silently | A: the newer choice wins (3.3) |

### 5.5 Revocation and removal

| Event | Effect |
|---|---|
| The person is removed from B, B is suspended or pending deletion, or X is switched off in B, after the launch | `tenant-choices` no longer returns `chosen`; the chooser falls back to its normal rule. Had the sign-in already finished, `token-context` refuses the next token (`not_a_member`, `tenant_suspended`, …): at most one token lifetime, as today |
| The session is ended in Matura or Keycloak | Refreshes fail; the record is removed or never matches again |
| The organisation or the person is deleted | The rows go with them (`ON DELETE CASCADE`) |
| A ticket leaks from a log | maturad must not log the query of `/v1/launch` (the access log already omits queries on other routes: the builder checks, and masks `t` if not) |

### 5.6 What the record reveals

A row says that a person opened an app for an organisation at a time. It is not shown by any API. It should be
added to the data map of maturad's own tables as personal data with 12 hours' retention, and to the export of a
person's data only if the owner wants it there (open question 3).

## 6. What this does not solve

1. An app that is signed in and whose launch address does not start a sign-in (section 3.5, row 2).
2. Two organisations in two tabs of one app without app code (5.3).
3. A person who opens the app by a bookmark, not the tile: the chooser's page, or the session's earlier choice, as
   today.
4. An app that asks with `prompt=none` on every page load and names no organisation gets the recorded one each
   time; that is the intended result, and the same as the session's page choice today.

## 7. Test plan

Nothing here was run. Marks say where each test goes.

**Unit, extension (`MaturaOrganisationChooserTest`)**: the `decide` table with a recorded choice against: a named
organisation, `@last`, `@choose`, `fixed`, `none`, `one`, `several`, `prompt=none`, a record that is not selectable,
a page choice older and newer than the record, a page choice without a time. `MaturaClientTest`: `session_id` is
sent; an answer without `chosen` parses.

**API, maturad (Go, Postgres)**:

- the launcher gives a ticket address for a token with `sid` and the plain address for one without;
- `/v1/launch`: a good ticket writes the row and redirects to the manifest's address only; a changed byte, another
  key, an expired ticket, an unreadable one; the person removed, the app switched off, the organisation suspended
  between listing and click; prefetch headers; the same ticket twice;
- `tenant-choices`: `chosen` only for the same user, session and client; not for another user with the same session
  id, another session, another client; not when not selectable; not after 12 hours;
- **`token-context` with a record for B and a request that names A answers A; with none named it answers the one
  used last, not the record** (the substitution test);
- ending the session removes the row; deleting the organisation or the person removes it; the schema-compatibility
  list has the migration.

**End to end (the project's suite, `scripts/e2e.sh`, mock identity provider; a new fixture: a plain OIDC app that
never sends `matura_tenant`, with a page address and a "start sign-in" address)**:

1. A person in A and B, the fixture not signed in: tile in B, token `tid` = B, no chooser page.
2. Then the tile in A with the "start sign-in" address: `tid` = A.
3. The same with the plain page address: the fixture stays in B (documents the limit).
4. Two portal tabs, launches from both: the later one wins after the next sign-in; a refresh in between keeps its
   organisation.
5. A second browser context of the same person: the chooser's page appears.
6. `@choose` after a launch shows the page; the page's choice then beats the older record.
7. The person is removed from B between click and sign-in: the page or the other organisation, never B.
8. A forged address (ticket of another person, changed organisation id): refused; the victim's next sign-in is
   unchanged.
9. An expired ticket: the portal's question, one click, then as 1.
10. An organisation's own portal: its tiles launch the same way.
11. The existing chooser tests and AgentCanvas's `{tenant}` launch still pass unchanged.

**Upgrade**: maturad with P4 and the old extension jar (no `session_id`): launches behave as today. New jar and old
maturad (no `chosen`): as today.

## 8. Build package

**P4 — launch with the organisation already chosen. Size M: 5 to 6 days. Model: Opus 5.5 builds; Fable 5.2 reviews
the security cases of section 5 before merge.**

| Part | Files | Days |
|---|---|---|
| Record, ticket, route | new migration; `internal/store/launchchoice.go`; `internal/store/launcher.go` (`app_url`); `internal/api/launcher.go`, `portalapi.go`, new `launch.go`; `internal/store/choices.go` and `internal/api/internal.go` (`session_id`, `chosen`); session removal in `sessions.go`; housekeeping; `api/openapi.yaml` | 2 |
| Extension | `MaturaClient.java`, `MaturaOrganisationChooser.java`, their tests; the Keycloak image is rebuilt (`keycloak/Dockerfile` builds the jar) | 1 |
| Portal | tile link, refetch on focus, the `?open=` question; `web/portal` tests; `make portal` | 1 |
| End to end | the plain OIDC fixture and the cases of section 7 | 1 |
| Documents | contract §2.4 (a row "Nothing at all: the portal's tile settles it", the launch address paragraph, "several tabs"); technical specification §6 (the chooser's rule, the route, the table); `designing-apps-for-matura.md`; `docs/guide/upgrade.md` (rebuild the Keycloak image; order does not matter); `CHANGELOG.md`; the assistant's knowledge if the apps page changes | 0.5 to 1 |

Depends on nothing. P6 depends on it. It touches the launcher, which P0 and P1 touched: the builder reads their
changes first. Rolling upgrade is safe in both orders (section 7, "Upgrade").

## 9. Open questions for the owner

1. **Ticket address or post-then-navigate?** I recommend the ticket address (section 3.2): a plain link that cannot be
   forged. It costs one more key in maturad.
2. **How long does a recorded choice count?** I recommend the whole sign-in session (12-hour cap), like the page's
   choice. The alternative is a few minutes, after which the chooser's page returns.
3. **Is the record part of a person's data export?** I recommend no (it is a 12-hour technical note), but that it is
   listed in the data map.
4. **Should the manifest check warn** when an `oidc`-profile app's `launch.url` looks like a plain page? I recommend a
   warning, not a refusal.

## 10. Sources

Keycloak source read at tag `26.8.2`, the version this repository builds (`keycloak/Dockerfile`), except the two
marked 26.4.0, which I read at that tag and did not re-read at 26.8.2.

| Fact | Source |
|---|---|
| Unknown request parameters become client notes with the prefix `client_request_param_` (26.4.0) | https://github.com/keycloak/keycloak/blob/26.4.0/services/src/main/java/org/keycloak/protocol/oidc/endpoints/AuthorizationEndpoint.java , https://github.com/keycloak/keycloak/blob/26.4.0/services/src/main/java/org/keycloak/protocol/oidc/endpoints/request/AuthzEndpointRequestParser.java |
| The sign-in session is created with the authentication session's parent id (26.4.0) | https://github.com/keycloak/keycloak/blob/26.4.0/services/src/main/java/org/keycloak/authentication/AuthenticationProcessor.java |
| A signed-in browser's new authentication session takes the sign-in session's id | https://github.com/keycloak/keycloak/blob/26.8.2/services/src/main/java/org/keycloak/protocol/AuthorizationEndpointBase.java |
| Notes are copied to the client session with `setNote`; `sid` is the sign-in session's id | https://github.com/keycloak/keycloak/blob/26.8.2/services/src/main/java/org/keycloak/protocol/oidc/TokenManager.java |
| Required-action triggers are evaluated from `actionRequired` and `nextRequiredAction`; `authenticateIdentityCookie` is a method of the internal `AuthenticationManager` | https://github.com/keycloak/keycloak/blob/26.8.2/services/src/main/java/org/keycloak/services/managers/AuthenticationManager.java |
| Required actions and custom REST endpoints as documented for 26.8.2 | https://www.keycloak.org/docs/latest/server_development/index.html |
| Initiating login from a third party | https://openid.net/specs/openid-connect-core-1_0.html#ThirdPartyInitiatedLogin |

Not verified: anything on a running Keycloak; the Admin REST API's full list of calls; how maturad's access log
treats query strings; which housekeeping job is the right home for the clean-up.
