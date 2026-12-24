# 25 — Choosing an organisation after sign-in

> **Built and merged on 2026-11-26.** Sections 1 and 2 describe the state before that work. What is built now:
> [specification §6](../spec/02-technical-specification.md#6-token-mapper-ts5) and
> [designing apps §9.1](../guide/designing-apps-for-matura.md#91-choosing-and-switching-organisation).

Research and plan of 2026-11-26 on branch `launch-readiness` (commit `071a0df`). Nothing was changed in code.

The request: "plan for scenarios where user has access to multiple tenants then he should be provided access to
select the tenants to go to after login."

How to read the marks:

- **[C]** read in the code of this repository (file given).
- **[S]** stated by a primary source fetched on 2026-11-26 (link given).
- **[J]** my judgement, or Keycloak behaviour I expect but did not run. Each one that the design depends on has a test
  in the build plan.

## 1. Answer

| Question | Answer |
|---|---|
| Does a person in several organisations get to choose after sign-in? | **No, nowhere.** An app gets a token for the organisation used last, without asking. The portal opens the organisation remembered in the browser, else the first. The functional specification promises the choice (ID-5: "picks one at sign-in, last used preselected"); it was not built. |
| Can they switch afterwards? | **Portal: yes**, with the switcher. **Apps: only if the app builds it**: a new authorisation request with `matura_tenant=<slug>`. No SDK helps, and the list of organisations the guide tells apps to fetch cannot be fetched with an app's token. |
| What should be built? | **Both kinds of chooser.** A chooser page inside the Keycloak sign-in, shown once per sign-in when the person has several organisations and the app named none: every app gets it with no code. And choosers in the portal and in apps for switching later, backed by one server-side list and a token for the chosen organisation. The server keeps deciding what is allowed; the chooser only asks. |
| Size | 12 sessions before 1.0 (about 9.5 days), 4 after. |

## 2. What happens today

### 2.1 How a token gets its organisation

| Step | Behaviour | Where |
|---|---|---|
| The request | An app may add `matura_tenant=<slug or id>` (and `matura_workspace`) to the authorisation request. Keycloak keeps it as the client-session note `client_request_param_matura_tenant`. | **[C]** `keycloak/extensions/.../MaturaTokenMapper.java:37,73` |
| Every token issue | The mapper sends user, client id, the note, session start and last use to `POST /internal/v1/token-context`; answers are cached 5 seconds per user, client, tenant, workspace and session. No answer means no token. | **[C]** `MaturaTokenMapper.java:66-93`, `MaturaClient.java:47,84-110`, `internal/api/internal.go:60` |
| Named organisation | Must be an active membership, else `not_a_member` (same answer whether or not the slug exists). | **[C]** `internal/store/tokens.go:190-222` |
| No organisation named | Active organisations first, then the one in `app_user.last_tenant_id`, then by name; first row wins. Nobody is asked. | **[C]** `tokens.go:205-206` |
| Remembering | `last_tenant_id` is set at every successful token issue for an app. One value per person, shared by all apps. | **[C]** `tokens.go:141`, `migrations/0005_token_context.sql:3` |
| Checks at every issue | Account active; tenant not suspended (`tenant_suspended`) or pending deletion (`tenant_pending_deletion`); the tenant's session age and idle limits (`session_expired`, and the mapper then ends the whole Keycloak session); app enabled in the tenant (`app_not_enabled`). | **[C]** `tokens.go:69-160,165`, `agenttokens.go:216`, `MaturaTokenMapper.java:84` |
| Not checked at issue | Whether the tenant requires a second factor, and the tenant's IP allow-list. | **[C]** `tokens.go` (no reference to either) |
| Refusals | Reach the app as `error=access_denied` with the code as `error_description`. | **[C]** `internal.go:104-113` |

### 2.2 By number of organisations

| The person has | In an app | In the portal |
|---|---|---|
| None | A token without `tid` ("for onboarding"). The SDKs have `RequireTenant`; nothing tells the person what to do next. | "You are not in any organisation yet" with **Create an organisation**. **[C]** `web/portal/src/pages/Home.tsx:67-85` |
| One | That one. Correct. | Redirect to it. Correct. |
| Several | The last used, silently. A person who has never used an app gets the first by name. | Redirect to the id in `localStorage` (`matura.portal.tenant`), else the first; the choice is per browser and unrelated to the server's `last_tenant_id`. **[C]** `Home.tsx:62-65`, `app/theme.ts:26-41` |
| Several, one suspended or pending deletion | Skipped by the default; refused when named. | Listed like the others; if it is the remembered one, Home opens it and every page answers "suspended". **[C]** `Home.tsx:64`, `internal/api/server.go:659-665` |

### 2.3 The portal

- The portal's client `matura-console` has no Matura mapper: its token carries no organisation. The API decides from
  the organisation in the path and the caller's membership. Switching is navigation, with no new token. **[C]**
  `keycloak/realm/matura-realm.json:69`, `server.go:631-677`
- So a tenant's session limits and second-factor rule are not applied to portal use by the token; the IP allow-list
  is, by the API. **[C]** `server.go:667`, `internal/api/security.go:98`
- The switcher is a menu of every organisation, 288 pixels high, no search, no status shown; it keeps the current
  page when switching. **[C]** `app/Shell.tsx:71-126`
- Deep links work by id only: `/portal/t/{uuid}/members`. The app guide tells apps to link to
  `/portal/<tenant>/members`, which does not exist. **[C]** `app/router.tsx:21`,
  `docs/guide/designing-apps-for-matura.md:291`
- A link into an organisation the person is not in shows the generic not-found state.
- Operators see every tenant in the switcher today; plan 23 (A1, decision D5) changes that to their own
  organisations plus **Installation**.

### 2.4 Sign-in, single sign-on, invitations

- Realm flows: cookie, identity-provider redirector (`kc_idp_hint`), password with Matura's sign-in policy, second
  factor; separate post-login flows for social and tenant identity providers. No step chooses an organisation.
  Keycloak's own organisations feature is not enabled. **[C]** `matura-realm.json` (`authenticationFlows`)
- `GET /v1/sso/discover?email=` (public) returns `{sso, idp_hint, tenant}`; the app is expected to pass both
  `kc_idp_hint` and `matura_tenant`. If it passes only the hint, the person signs in through Acme's provider and may
  get a token for another organisation. **[C]** `server.go:113`, `docs/guide/sso.md:83-97`
- Single sign-on only is decided from the email domain at sign-in, not per organisation at token issue. **[C]**
  `internal/store/sso.go:316-369`
- A second factor is required at sign-in when **any** of the person's organisations requires it. A person who joins
  such an organisation during a session, or whose organisation turns the rule on, keeps getting tokens for it without
  a second factor until the session ends. **[C]** `sso.go:356-362,477`, `tokens.go`
- Accepting an invitation ends on "You can close this page and open your apps; they will show the new organisation."
  There is no link onward and `last_tenant_id` is not changed, so the next app sign-in silently opens the old
  organisation. **[C]** `internal/api/accept.html:113`, `internal/store/invitations.go:348`

### 2.5 What an integrating app can do

| Need | Today | Where |
|---|---|---|
| Sign in to a given organisation | Add `matura_tenant` to the authorisation request by hand. | **[C]** guide §5 rule 5 |
| List the person's organisations | The guide says `GET /v1/me/tenants`. maturad accepts one audience (`MATURA_AUDIENCE`, default `matura-api`); an app's token has the app's client id as audience and is refused. There are no CORS headers on `/v1`. The call works only from the portal. | **[C]** `internal/api/auth.go:164`, guide §9.2, contract §2 (`aud`) |
| Know which organisations have this app enabled | Not possible; `/v1/me/tenants` does not say. Picking one without the app ends in `app_not_enabled`. | **[C]** `internal/store/users.go:134-153` |
| Switch | A full redirect with `matura_tenant`; the Keycloak cookie makes it silent. | **[C]** guide §9.2 |
| SDK help | None. The Go, Python and TypeScript SDKs verify tokens and sync data; none builds a sign-in request, lists organisations or switches. The React components of CO-4 (tenant switcher) were never built. | **[C]** `sdk/*/` (no authorisation code), spec 01 CO-4 |
| Gateway-level apps (level 0) | No way to choose at all. | **[C]** guide §4 |

### 2.6 Agents, delegated tokens, personal tenants

- An agent's token, and a token issued to an agent for a person, always carry the agent's organisation; the person
  must be a member of it. The API refuses such a token on any other organisation. No choice exists or should. **[C]**
  `internal/store/agenttokens.go:14-80`, `server.go:635`
- The tenant kinds `company`, `shared` and `personal` exist in the schema and `POST /v1/tenants` accepts `kind`, but
  the first-sign-in choice of ID-4 (personal use or new company) is not built. A personal tenant is listed and chosen
  like any other. **[C]** `migrations/0001_core.sql:12`, `internal/api/handlers.go:47`

## 3. Gaps

1. **No choice after sign-in** in apps or in the portal (ID-5).
2. **No list an app can read**, and none that says where the app is enabled.
3. **No SDK or documented recipe** for choosing and switching; the portal link form in the guide is wrong.
4. **Two tabs of one app in two organisations may cross over.** The organisation is a note on Keycloak's client
   session, which is one per sign-in session and client. A second authorisation request with another `matura_tenant`
   most likely replaces the note, and the first tab's next refresh then returns a token for the second organisation.
   **[J]**: not run; item T0 tests it. No SDK compares `tid` after a refresh.
5. **A tenant's second-factor rule is not applied when switching into it** (§2.4).
6. **The IP allow-list does not cover app tokens**, only maturad's own API. Not caused by switching, but switching
   makes it visible.
7. **Suspended and pending-deletion organisations** can be the portal's landing page; nothing labels them in the
   switcher.
8. **After an invitation** the person is not taken to the new organisation.
9. **Home-realm discovery** relies on the app passing `matura_tenant`; if it forgets, the wrong organisation opens.
10. **Three memories of "last"**: the server's, the portal's `localStorage`, and nothing per sign-in.

## 4. How comparable products do it

| Product | At sign-in | Switching | Source |
|---|---|---|---|
| Keycloak 26 organisations | The client asks for the scope `organization`: with one membership it is used; with several the person "is prompted to select one when authenticating". `organization:<alias>` names one (refused for a non-member); `organization:*` maps all. | A new authorisation request. | **[S]** [mapping-organization-claims.adoc](https://github.com/keycloak/keycloak/blob/main/docs/documentation/server_admin/topics/organizations/mapping-organization-claims.adoc) |
| Auth0 | Hosted. The app sends `organization`, or the login is set to prompt; people in several are "directed to the Organization Picker after the login flow", which shows the first 20. Tokens carry `org_id`, and "your API should validate the claim". | A new authorisation request with `organization`. | **[S]** [login flows](https://auth0.com/docs/manage-users/organizations/login-flows-for-organizations), [tokens](https://auth0.com/docs/manage-users/organizations/using-tokens) |
| WorkOS AuthKit | Hosted; the access token has `org_id`, `role`, `permissions` for "the organization that was selected at sign-in time". | The refresh call with `organization_id` returns a token for the other organisation; if the session is not authorised for it, an authentication error, and the app starts sign-in for that organisation. | **[S]** [sessions](https://workos.com/docs/authkit/sessions), [SSO](https://workos.com/docs/authkit/sso) |
| Clerk | In the app. With personal accounts off, the session stays `pending` until the person picks or creates an organisation (a ready-made task screen). | A ready-made `<OrganizationSwitcher/>`; "each tab remembers its chosen Organization". | **[S]** [organisations](https://clerk.com/docs/guides/organizations/overview), [session tasks](https://clerk.com/docs/guides/configure/session-tasks) |
| Slack | After confirming identity, a list of the person's workspaces; they open one. | A switcher in the product. | **[S]** [Sign in to Slack](https://slack.com/help/articles/212681477-Sign-in-to-Slack) |

What to take from them **[J]**: the hosted products ask once at sign-in and put one organisation in the token; the
ones developers like for switching do it without a redirect (WorkOS) and give a ready component (Clerk); all of them
make the resource server check the organisation claim.

## 5. Recommended design

### 5.1 Principles

1. One organisation per token, as today. A token is never good for several.
2. One server function answers "which organisations can this person open in this app, and which is preselected".
   The Keycloak chooser, the portal and apps all read it.
3. The chooser asks; `token-context` and the API decide. Nothing new is trusted from the browser.
4. An app that does nothing gets a working choice. An app that wants its own switcher writes a few lines.

### 5.2 The list (server)

A store function `TenantChoices(user, client)` and two routes over it:

- `GET /v1/me/tenants?app=<client id or slug>`: today's fields plus `last_used`, `app_enabled`, `selectable`,
  `reason` (`suspended`, `pending_deletion`, `app_not_enabled`) and `requires_mfa`. Order: last used, other
  selectable ones by name, then the rest. `q=` filters by name or slug.
- `POST /internal/v1/tenant-choices` for Keycloak: the same list for a user and client id, plus `mode`: `fixed` (an
  agent's client, or a client that is not an app, such as the portal's), `none`, `one` or `several`.

Apps may read the first route with **their own user's token**: maturad accepts a token whose audience is an active
app's client id on this route only, and treats `app` as that client. No audience mapper is added to app clients, so
an app's token still cannot manage anything in maturad (decision D8).

`last_tenant_id` is also set when an invitation is accepted.

### 5.3 The chooser inside sign-in (Keycloak)

A step `matura-select-organisation` in the extension, with its own page.

| The request has | Result |
|---|---|
| `matura_tenant=<slug or id>` | No chooser. As today. Deep links and SSO discovery use this. |
| nothing, or `matura_tenant=@choose` | See the rule below. `@choose` always shows the page when there are two or more entries. |
| `matura_tenant=@last` | No chooser; today's rule. For apps that draw their own. |
| `prompt=none` | Never a page: the rule without the page. With `@choose` the answer is `interaction_required`. |

`@` cannot occur in a slug (`^[a-z0-9][a-z0-9-]{0,62}$`, **[C]** `internal/store/metering.go:43`).

The rule when no organisation is named:

1. `fixed` or `none`: continue. (No organisation still gives a token without `tid`.)
2. Exactly one selectable: use it.
3. The person already chose in this sign-in session (user-session note `matura.tenant`) and that organisation is
   selectable for this app: use it. So the page appears once per sign-in, not once per app.
4. Otherwise show the page. Preselected: the organisation whose identity provider was just used, else the last used.

The choice is written to the session note and to `client_request_param_matura_tenant`, so the mapper needs no change
for it.

The page: heading "Choose an organisation", the signed-in email, one button per organisation with name, role and
kind (Personal), a search field above seven entries, unusable entries listed last with the reason in words and not
selectable, and "Sign in as someone else". It is a plain form that works without JavaScript.

Where it runs **[J]**: it must run after a password sign-in, after a silent sign-in by cookie, and after both
identity-provider flows. A Keycloak required action added by `evaluateTriggers` covers all four in one place; the
alternative is an authenticator added to the browser flow (restructured so it follows the cookie step) and to the
two post-login flows. Item K1 starts by proving which one works on the running stack.

### 5.4 Switching without signing in again

The mapper also reads `matura_tenant` from the **token request** (refresh or code exchange), the way it already
reads `audience` for agents (**[C]** `MaturaTokenMapper.java:99-110`), and prefers it to the note. Then:

- an app switches with one refresh call, no redirect, and gets a token for the new organisation or a refusal;
- an app that sends its organisation with every refresh cannot be crossed over by another tab (gap 4);
- the redirect with `matura_tenant` keeps working, and `matura_tenant=@choose` opens the hosted page as a
  zero-code "Switch organisation" button.

Cost: a refresh token then yields tokens for any organisation of that person, where today it yields the one it was
issued for until the next redirect. The realm already rotates refresh tokens and refuses reuse (**[C]**
`matura-realm.json:13-14`), and anyone holding the browser session can already do the redirect (decision D4).

### 5.5 What the server enforces at every token issue

| Rule | State | Client's next step on refusal |
|---|---|---|
| Active member; account active | exists | choose another |
| Tenant suspended or pending deletion | exists | choose another; the portal shows the notice or the restore screen |
| App enabled in the tenant | exists | choose another, or ask an admin |
| Session age and idle limits of the tenant | exists; ends the whole session | sign in again with `matura_tenant` |
| **Second factor required by the tenant** | **new**: the mapper sends the session's authentication level; refusal `mfa_required` unless the level is 2, or the session came through that tenant's own identity provider (its job, spec 02 §16) | redirect with `acr_values=2&matura_tenant=…` |
| Single sign-on only | unchanged: decided by email domain at sign-in. A member from outside the tenant's domains signs in normally, as designed | — |
| IP allow-list | unchanged for 1.0: maturad's API only. Extending it to token issue is item X5 (decision D6) | — |

Apps keep the rule already in the guide: the organisation comes from the verified token, never from a header, body
or URL. A URL that names another organisation than the token means "switch", not "trust".

### 5.6 The portal

Built on plan 23's switcher (own organisations, plus **Installation** for operators).

- **Landing on `/portal/`**: none → today's welcome; one → open it; several → the page **Organisations**
  (`/portal/organisations`) once per sign-in session (the token's `sid` differs from the one stored in the browser),
  otherwise the last used. Last used comes from the browser, else from the server's `last_used`. A suspended or
  pending-deletion organisation is never the automatic landing.
- **Organisations page**: the same list as the switcher at full width: search, role, status in words, **Installation**
  first for operators, **Create organisation** when plan 23 D2 allows it. An operator with no organisation lands on
  the operator dashboard.
- **Deep links** never show the page. `/t/<slug>/…` is accepted and replaced by the id form. A link to an
  organisation the person is not in shows "You are signed in as … and are not a member of this organisation", with
  **Choose an organisation** and **Sign in as someone else**.
- **Switcher**: search above seven entries, status in words, "All organisations" at the bottom, same-page switching
  kept.
- **Suspended**: selectable, opens the notice. **Pending deletion**: selectable, opens the restore screen (plan 23 B3).
- **Invitation accepted**: the page ends with **Open {organisation}**, a link to `/portal/t/{id}`.

The portal's token stays without an organisation; session limits and the second-factor rule therefore reach portal
use only through sign-in, as today. Listed as decision D7, not built here.

### 5.7 Apps

| The app wants | It writes |
|---|---|
| A choice after sign-in | Nothing. The hosted page appears when needed. |
| A "Switch organisation" button | One redirect with `matura_tenant=@choose`. |
| A link that opens a given organisation | The slug in its URL; if the token's `tenant` differs, redirect with `matura_tenant=<slug>`. |
| Its own switcher | `GET /v1/me/tenants?app=…` from its backend with the user's token, then a refresh with `matura_tenant`. On `mfa_required` or `session_expired`, redirect. |
| Safety with several tabs | Send `matura_tenant` with every refresh and compare `tid` afterwards. |

Before 1.0 this is documented with tested snippets for common OIDC libraries and one backend SDK call
(`myTenants`). A browser helper and the React switcher of CO-4 come after.

### 5.8 Special cases

| Case | Behaviour |
|---|---|
| One organisation | Never a chooser, anywhere. |
| No organisation | Hosted page is skipped; the app receives a token without `tid` and sends the person to `/portal/`, which offers to create one or wait for an invitation. |
| Operators | Their own memberships only, in apps and in the portal; the operator role opens nothing in an app. **[C]** `tokens.go:190` |
| Agents and delegated tokens | Never a chooser; the organisation is the agent's. `tenant-choices` answers `fixed`. |
| Personal tenant | Listed like any other, labelled Personal. |
| Many organisations | Search on the page and in the switcher; the list is filtered in the browser up to 200 entries and by `q=` beyond. |
| Signed in through Acme's provider, member of two | Page shown with Acme preselected, unless the app passed `matura_tenant`. |

### 5.9 Accessibility **[J]**

- Hosted page: one `h1`; a list of real buttons in a labelled group; focus starts on the preselected entry, so Enter
  continues; status and reason are text, not colour; unusable entries are announced with their reason; the search
  field has a label and the number of matches is announced; works at 200% zoom and without JavaScript; texts are
  theme messages, so they translate.
- Portal: the switcher's search follows the combobox-with-listbox pattern (arrow keys, Home, End, Escape, type to
  filter); the Organisations page is a list of links. Both are checked with axe in the browser tests.

### 5.10 Overlap with plan 23

| Plan 23 item | Touches | This plan |
|---|---|---|
| A1 (switcher lists own organisations, Installation entry; `useTenants` stops calling `GET /v1/tenants`) | `Shell.tsx`, `queries.ts` | P1 and P2 start after A1 is merged and edit the same two files; the dead branch `tenant_role !== "operator"` in `Home.tsx:64` goes in P1. |
| A5, A6 (status, reason, purge date on the operator's tenant detail) | operator pages | P2 shows status to members in the switcher; same wording. |
| A8, A9 (support access) | Shell note, Settings | No overlap. An operator with support access reaches a tenant from the Tenants table, not from a chooser. |
| A2 | Tenants table | None. |
| B3 (Create organisation in the switcher, restore screen) | `Shell.tsx` | P1 puts the same button on the Organisations page and links pending-deletion entries to B3's screen; if B3 is later, the entry opens the existing notice. |

Plan 24 is not affected.

## 6. Alternatives rejected

| Alternative | Why not |
|---|---|
| Only a chooser inside Keycloak | Switching would always be a full redirect, and the portal (whose token has no organisation) would gain nothing. |
| Only choosers in apps and the portal | Every app must build one before it works for a person in two organisations, and gateway-level apps cannot. It also leaves ID-5 unmet for apps. |
| Turn on Keycloak's organisations and use its selection step | Membership, status, app enablement and policies live in maturad. Keycloak's step knows none of them, and memberships would have to be kept in two places. **[J]** |
| A token that lists all organisations (`organization:*` style) | Breaks "one tenant per token", on which the contract tables, row-level security and every app check rest. |
| Give app clients the `matura-api` audience so they can call the API | An app's token could then manage the tenant as the person. |
| A chooser on every authorisation request | Shown again at each app and each silent renewal. Once per sign-in is what the comparable products do. |
| Remember only in the browser | Wrong on a new device and different in every app. |

## 7. Build plan

One item is one development session and one commit, with tests; items that touch the API update
`api/openapi.yaml` and spec 02; Keycloak items add a live test (`scripts/e2e.sh`). S is about half a day, M about a
day. T = token and server, K = Keycloak, P = portal, X = apps.

### Phase 1: server (before 1.0)

| # | Item | Accepted when | Size |
|---|---|---|---|
| T0 | Tests only, on the running stack: two authorisation requests in one session with different `matura_tenant`, then a refresh of the first; and what a `matura_tenant` form parameter does today. Record the result in spec 02 §6. | the tests state today's behaviour and gap 4 is confirmed or struck out | S |
| T1 | `TenantChoices`; `GET /v1/me/tenants` with `app`, `q` and the new fields; `POST /internal/v1/tenant-choices`; accepting an invitation sets `last_tenant_id`. | Go tests: member of an active, a suspended, a pending-deletion and an app-less tenant gets four entries with the right `selectable` and `reason`, last used first; an agent's client answers `fixed`; nothing about a non-member tenant is returned | M |
| T2 | Mapper prefers `matura_tenant` from the token request and updates the note; `@last` and `@choose` are understood by `token-context` as "none named". | live test: a refresh with `matura_tenant=globex` returns `tid` of Globex; with a tenant the person is not in, `access_denied not_a_member` and the old token keeps working; two tabs that each send their own organisation never cross | M |
| T3 | Second factor at token issue: the mapper sends the session's level; `mfa_required` as in §5.5. | Go tests for level 1 and 2, and for a session through the tenant's own provider; live test: switching into an organisation that requires a second factor is refused, and succeeds after `acr_values=2` | M |

### Phase 2: the hosted chooser (before 1.0)

| # | Item | Accepted when | Size |
|---|---|---|---|
| K1 | Step `matura-select-organisation` with its page and the rule of §5.3, on the password path; realm file updated. Starts by proving the hook (required action or authenticator). | live test: a person in two organisations signs in to the test app, sees both, picks the second, and the token has its `tid`; a person in one sees no page | M |
| K2 | All paths: silent sign-in by cookie into a second app (no page: the session's choice is used), tenant identity provider first and repeat sign-in (page with that tenant preselected), `prompt=none`, `@choose`, `@last`, agent client, no organisation. | one live test per path; `prompt=none` never renders a page | M |
| K3 | Page quality: search above seven, unusable entries with reasons, "Sign in as someone else", message keys, axe check, no-JavaScript check. | axe reports no violation; with 30 seeded organisations, typing a slug leaves one entry; a suspended entry cannot be submitted, and a forged post of its id is refused by `token-context` | S |

### Phase 3: the portal (before 1.0; after plan 23 A1)

| # | Item | Accepted when | Size |
|---|---|---|---|
| P1 | Organisations page; the landing rule of §5.6; slug deep links; the not-a-member page; remove the operator branch in `Home.tsx`. | browser tests: new sign-in with two organisations shows the page; a reload does not; `/portal/t/acme/members` opens Members of Acme; a foreign id shows the not-a-member page; an operator sees Installation first | M |
| P2 | Switcher: search, status in words, "All organisations", keyboard pattern. | with 30 organisations, type-to-filter and Enter switch and keep the page; axe clean | S |
| P3 | Invitation page ends with **Open {organisation}**. | browser test: accept, follow the link, land in the new organisation; the next app sign-in preselects it | S |

### Phase 4: apps (X1, X2 before 1.0)

| # | Item | Accepted when | Size | Before 1.0? |
|---|---|---|---|---|
| X1 | Documentation: contract §2 "Choosing and switching the tenant"; guide §5 and §9 (with the corrected portal link); `sso.md`; spec 01 ID-5 marked built; snippets for one browser and one server OIDC library, run in the e2e notes app. | the notes app shows a "Switch organisation" button that works through `@choose` and a deep link by slug, both in a browser test | S | yes |
| X2 | App tokens may read `GET /v1/me/tenants?app=` (this route only); `myTenants(userToken)` in the Go, Python and TypeScript SDKs. | an app token lists the person's organisations with `app_enabled`; the same token on any other maturad route is refused 401; an agent's delegated token still sees one | M | yes |
| X3 | Browser helper in the TypeScript SDK: `signIn`, `switchTenant`, `ensureTenant(slug)`, `tid` check after refresh, the redirects for `mfa_required` and `session_expired`. | unit tests; the notes app switches without a page load | M | after |
| X4 | `@matura/react` `<OrganisationSwitcher>` (CO-4), same behaviour as the portal's. | used by the notes app; axe clean | M | after |
| X5 | IP allow-list at token issue: the mapper sends the client address; refusal `ip_not_allowed`. Needs Keycloak's proxy settings documented. | a token for a tenant with an allow-list is refused from outside it and issued from inside | S | after (D6) |
| X6 | **Create organisation** on the hosted page for a person with none, under plan 23's `MATURA_TENANT_SIGNUP`. | a new person signing in to an app can create one and continue | S | after |

Total before 1.0: 12 sessions, about 9.5 days (T0 to T3: 3.5; K1 to K3: 2.5; P1 to P3: 2; X1, X2: 1.5).

Order: T0, T1, T2, K1, K2, K3, T3, X1, X2, then P1 to P3 once plan 23's A1 is merged. The server and Keycloak items
do not touch the portal and can run beside plan 23.

**Status 2026-11-26:** everything planned before 1.0 (T0 to T3, K1 to K3, P1 to P3, X1, X2) is built and merged.

## 8. Decisions for the owner

**Decided by the owner on 2026-11-26: every recommendation below is accepted.**

| # | Decision | Recommendation |
|---|---|---|
| D1 | Where is the chooser: inside the Keycloak sign-in, in the app or portal, or both? | Both (§5.3, §5.6, §5.7). The hosted page gives every app the choice with no code; the portal and app switchers give switching without a redirect. |
| D2 | When an app names no organisation, show the hosted chooser by default? This changes today's silent "last used" for existing apps. | Yes. It is what ID-5 promises, and an app that prefers the old behaviour sends `matura_tenant=@last`. |
| D3 | How often is a person asked? | Once per sign-in session, with the last used preselected so Enter continues. The alternative, only when nothing is remembered, is quieter but does not meet "select after login". |
| D4 | Allow switching by refresh (`matura_tenant` on the token request)? A refresh token then works for all of the person's organisations. | Yes. Every check still runs per token, refresh tokens rotate, and the browser session can already switch by redirect. |
| D5 | Enforce a tenant's second-factor rule at token issue (T3)? | Yes, before 1.0. Without it the rule can be bypassed by joining or switching during a session. |
| D6 | Should the IP allow-list also stop tokens for apps (X5)? | After 1.0. Until then state in the security-policy documentation that it covers maturad's API and the portal only. |
| D7 | Should the portal's token also be bound to one organisation, so session limits and the second-factor rule apply to portal use per tenant? | Not for 1.0. It would turn every portal switch into a token request and rework the operator area being built in plan 23. Revisit with the penetration test. |
| D8 | How does an app read the list of organisations? | Its own user token, accepted on that one route (X2). Not the `matura-api` audience. |
| D9 | Suspended and pending-deletion organisations in the list | Shown last with the reason. Not selectable in the hosted chooser; selectable in the portal, where the notice or restore screen is. Hiding them would leave people wondering where the organisation went. |
| D10 | A person with no organisation arriving at an app | Token without `tid` as today; the app sends them to the portal. **Create organisation** on the hosted page later (X6). |
| D11 | How much before 1.0? | Phases 1 to 3 and X1, X2. Without them the product cannot be used sensibly by anyone in two organisations, and the guide describes calls that fail. |
