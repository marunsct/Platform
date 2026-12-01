# Plan: a portal per organisation, role collections and access only through roles, linking Google and GitHub

Date 2026-11-30. Branch `launch-readiness` at `3a66536`, with other builders' uncommitted work in the tree (database
limits, deletion and SSO, SCIM and erasure). Planning only: no product code was changed, nothing was committed, no
container was started, stopped or changed, no `.env` file was read. Also read: the owner's portal
(`/home/arun/Desktop/portal`, branch `hardening/cycle-1` at `151a836`) and AgentCanvas
(`/home/arun/Desktop/AgentCanvas`, branch `claude/release-fixes`).

Marks: **[read]** seen in this repository's code; **[kc-doc]** read today in Keycloak's public documentation
(Server Developer Guide, "Client initiated account linking"); **[to confirm]** a builder proves it with a live test
before relying on it. File:line references are as read today; builders are editing some of these files, so the
function names are the anchor.

The owner asked for three things (numbered as in the request):

1. A launch page where people who are not admins open the apps they have access to; each organisation with a portal
   of its own, either Matura's minimal one or one the organisation built; the owner's portal connected to the
   organisation `demo`.
2. Role collections (roles from several apps in one bundle, given to people), and access to apps only through roles
   or collections for everyone but the owner.
4. Google and GitHub sign-in: is it built, how to turn it on, and linking them to an existing account from the
   account settings.

## 0. Summary

| # | Today | Planned |
|---|---|---|
| 1 Portals | The launch page exists: "Your apps" is the first section of every organisation's home in the admin portal, and an "Apps" menu is in the top bar (§1.1). There is no page without the admin navigation, no address by organisation name, no branding, no way to connect a portal of one's own, and maturad sends no CORS headers. | A built-in portal per organisation at `/portal/o/<name>` (logo, colour, app tiles, my account, switch organisation; no admin navigation), where members land. "Bring your own": the organisation registers its portal's address; Matura makes it an OAuth client bound to that organisation and serves a small, stable Portal API with CORS for the registered origins; a client library, a snippet and a starter. The owner's website gets a signed-in page `/apps` and becomes `demo`'s portal; `test` keeps the built-in one. |
| 2 Roles | No bundles. Owners **and admins** get the app's `owner_role` implicitly; every new member gets every enabled app's default role (six join paths, §2.1). | Role collections, materialised as ordinary grants so tokens, the change feed and the SDKs do not change. Only owners keep the implicit role. Nothing is granted by default. At upgrade nobody loses access: admins' implicit roles become explicit grants, existing grants stay, pending invitations keep what they promised, and owners are told (§2.5). |
| 4 Linking | Google and GitHub sign-in is built and off until four settings are given (§3.1, steps in §3.2). Linking and unlinking already work on Keycloak's own account page, which My account links to; nothing in Matura's portal, no audit in Matura. | "Sign-in methods" on My account: connect through Keycloak's application-initiated action `idp_link`, disconnect through maturad, with a fresh sign-in, protection of the last sign-in method, an audit record and a mail. |

Migrations: `0072_tenant_portal.sql`, `0073_role_collections.sql`, `0074_user_identity.sql`. Realm: two event types
(§3.4); no flow changes. One small fix in AgentCanvas (§1.7).

## 1. Portals

### 1.1 Today

Answer to "how do I access the launch page": open `http://localhost:6001/portal/`, sign in, and the organisation's
home (`/portal/t/<organisation id>`) starts with "Your apps"; the same list is the "Apps" menu in the top bar. A tile
appears for an app when the person holds a role in it.

| What | State | Code |
|---|---|---|
| Launcher data | `GET /v1/tenants/{tid}/launcher`: enabled, active apps in which the caller holds a role; apps without a launch address go to owners and admins only | `internal/api/launcher.go:16-36`, `internal/store/launcher.go:35-96`, route `internal/api/server.go:281` |
| Launcher screen | First section of the organisation's home; "Apps" menu | `web/portal/src/app/Launcher.tsx:95` (`LauncherSection`), `:147` (`AppsMenu`), `web/portal/src/app/TopBar.tsx:92`, `web/portal/src/pages/Overview.tsx:9` |
| Where people land | Everybody, admin or not, on `/t/$tid` (Overview) with the full navigation minus admin-only links; several organisations: asked once per session | `web/portal/src/pages/Home.tsx:22-27`, `web/portal/src/app/nav.ts:39-66`, `:90-92` |
| Addresses | By organisation id only (`/t/$tid`); nothing by name | `web/portal/src/app/router.tsx:36-37` |
| Branding | None. A tenant has `slug`, `name`, `kind`, `status`, `plan`, … and no logo or colour | `internal/store/tenants.go:15` |
| The portal's sign-in client | One public client, `matura-console`, whose redirect URIs are `${MATURA_PUBLIC_URL}/portal/*` (and the accept and consent pages) | `keycloak/realm/matura-realm.json:97-124` |
| Other callers of the API | Tokens must have the audience `matura-api`. One exception: an app's user token on `GET /v1/me/tenants` only | `internal/api/auth.go:176-179`, `:192-201`, `internal/api/server.go:729-734`, `:818`, `internal/api/sync.go:24-66` |
| CORS | None on the API (only `/trust.json` sends `Access-Control-Allow-Origin`) | `internal/api/trust.go:139` |
| The portal's content security policy | Own files only; `connect-src` self and the identity provider; images from self and `data:` | `internal/portal/portal.go:135-143` |
| Clients made by maturad | maturad's service account may manage clients and already makes apps' and agents' clients, with checks on redirect URIs | realm file `:126-141`, `internal/api/appclient.go:41-107`, `internal/keycloak/appclients.go:150`, `internal/keycloak/clients.go:36` |
| AgentCanvas | Launch address `http://localhost:7777/?matura_tenant={tenant}`. Its web app never reads that parameter: `initAuth` uses the session it has, or signs in with no organisation named | AgentCanvas `matura/manifest.json:10-13`, `apps/web/src/api/auth.ts:60-63`, `:156-187` |
| The owner's portal | A public website (products, docs, pricing, help) and the gateway for hosted demos. Server-rendered React on `node:http`, no signed-in area, no OIDC. Pages are cached by path in memory and sent `public, max-age=60`. Its policy has `connect-src 'self'` and `form-action 'self'`. Its documents say the Matura demo runs in development sign-in mode | portal `src/server/routes.ts:30-61`, `src/server/http.ts:36-45` (headers), `:47` and `:209-221` (cache), `decisions.md:13` |

### 1.2 Design: the built-in portal

**Address.** `/portal/o/<organisation's address name>` (for example `http://localhost:6001/portal/o/demo`), inside
the existing portal bundle, so the sign-in client, its redirect URIs and the content security policy stay as they
are. `GET /o/{slug}` on maturad answers 302 to it, as a short address to hand out. Before sign-in the page starts the
sign-in at once, as `/portal/` does; nothing about an organisation is shown to someone who is not signed in.

**Who lands there.** `Home.tsx` sends a person whose role in the chosen organisation is `member` to `/o/<slug>`;
owners and admins go to `/t/$tid` as today and have "Open the portal" on the Overview. A member can still open
`/t/$tid` pages they may read (Members, Roles) from a link "Organisation details" in the user menu; nothing is taken
away, it is only no longer the landing. If the organisation has an external portal and has turned on "send members
there" (§1.3), a member is sent to that address instead (`location.replace`, only to the registered address).

**Branding**, set by owners and admins in Settings, stored in `tenant_portal` (§1.5):

| Field | Rules |
|---|---|
| Logo | `data:` URI, PNG, SVG or WebP, at most 64 KB decoded; shown only in `<img>` (the rules and code of the launch icon, `internal/store/manifest.go:137-157`) |
| Accent colour | `#rrggbb`. The server refuses a colour whose contrast against the portal's light and dark surfaces is below 3:1; text on it is black or white, whichever has at least 4.5:1 |
| Welcome line | Plain text, one line, at most 140 characters |
| Support link | `https:` or `mailto:` address, at most 500 characters |

The colour is applied as a CSS custom property through the CSSOM (as the `Seal` component sets identity colours),
which `style-src 'self'` allows **[to confirm]**. The name shown is the organisation's name.

**Screens** (the redesigned kit: `web/portal/src/ui`; no new components beyond a `UserShell`).

*U1, the organisation's portal, `/o/$slug`.*
- Layout `UserShell`: a top bar and one centred column (`max-w` of the Overview), no rail, no command palette entries
  for admin pages, no breadcrumbs.
- Top bar, left: the logo (or the `Seal` monogram) and the organisation's name. Right: an organisation `Menu` (the
  person's organisations; each opens that organisation's portal, built-in or external, the external ones marked with
  the external-link icon; "All organisations" last), then the `Avatar` menu: My account, Theme, "Manage organisation"
  (owners and admins, to `/t/$tid`), "Installation" (operators), Sign out. A 2 px line in the accent colour under
  the bar.
- Body: `PageHeader` "Your apps" with the welcome line as its description. A search `Input` above the grid when
  there are more than eight apps. The grid and tiles of `Launcher.tsx` (icon or monogram, name, description, the
  person's roles as a caption, "being set up" badge, the whole tile a link, same tab, `rel="noopener noreferrer"`).
- States: three skeleton tiles while loading; `ErrorState` with Retry; empty: `EmptyState` "No apps yet", text "You
  have no access to an app in (organisation). Ask one of its admins." and, when a support link is set, a button to it.
  Not a member, suspended, pending deletion: the existing `NotMember` and tenant states.
- Footer: the support link, and "Powered by (product)".

*U2, My account inside the portal, `/o/$slug/account`:* the existing `AccountPage` in `UserShell` (profile, sign-in
methods of §3.3, organisations, appearance).

*S1, Settings → "Portal"* (a new section file; owners and admins edit branding, owners alone the external portal):
- A `Card` with the portal's address in a `Copy` field and "Open".
- `RadioCards` "Members use": "Matura's portal" / "Our own portal".
- Branding: logo picker with preview and "Remove", colour `Input` (colour and hex), welcome line, support link; a
  live preview `Card` of the top bar and two tiles; Save with the optimistic pattern of the other settings.
- "Our own portal": see §1.3.

### 1.3 Design: bring your own portal

**Registration** (`PUT /v1/tenants/{tid}/portal`, the external part by owners only):

| Field | Rules |
|---|---|
| `url` | Where members are sent. Absolute `https`; `http` only for `localhost`, `127.0.0.1`, `[::1]` and names ending in `.localhost` (the launch address rule, `internal/store/manifest.go:90-135`). No user name, no fragment |
| `redirect_uris` | 1 to 5, same scheme rule, checked with `redirectProblem` (`internal/api/appclient.go:58-81`) and, stricter, **no wildcard** |
| `post_logout_redirect_uris` | 0 to 5, same rules |
| `origins` | Derived from the addresses above; nothing else is accepted |
| `client` | `public` (a browser app: authorisation code with PKCE, no secret) or `confidential` (a server: a secret, shown once) |
| `send_members` | false until the owner turns it on after trying the portal |

maturad then makes or updates one Keycloak client, `matura-portal-<organisation id>`: standard flow only, PKCE S256
required, web origins exactly `origins`, the Matura token mapper as its only mapper (the only type maturad's service
account may add: realm attribute `allowedProtocolMapperTypesForClientAdministrators`, realm file `:42`), name
"(organisation)'s portal". The names `matura-portal-*` join the reserved client ids (`appclient.go:43-44`). The record
is kept as apps' clients are (`internal/store/appclient.go`), so a client maturad did not make is never touched.

**What a token of that client is.** `TokenContextFor` (`internal/store/tokens.go:85`) gets a branch for portal
clients, as it has one for agents (`:94`): the organisation is the client's, whatever `matura_tenant` says; the person
must be an active member (`not_a_member` otherwise), the organisation open, its session limits and second-factor rule
met (`checkSessionLimits`, `checkSecondFactor`, `tokens.go:195-240`). Claims: `tid`, the organisation's name claims,
`tenant_roles`; audience the portal client itself; no app roles, no permissions. So:

- a person who is not a member of that organisation gets **no token at all**, not even an ID token: an organisation
  cannot use its portal client to learn who visits its site;
- the token never has the audience `matura-api`: with it, an owner's token at an external portal would be the whole
  admin API.

**The Portal API** (documented as `docs/spec/04-portal-api.md`, version 1, additive changes only; OpenAPI tag
`portal`). `{org}` is the organisation's address name or id.

| Route | Answer |
|---|---|
| `GET /v1/portal/{org}` | `{"organisation": {id, slug, name, logo, accent, welcome, support_url}, "me": {id, name, email, tenant_role}, "portal": {"mode": "builtin" or "external", "url"}, "links": {"account", "organisations", "manage"}}`; `manage` only for owners and admins |
| `GET /v1/portal/{org}/apps` | `{"items": [{app, name, description, icon, url, roles, state}]}`: the launcher's launchable items for the caller (`store.Launcher`); never the not-launchable ones |

Both accept (a) the console's token, for any organisation the person is an active member of (`tenantAccess(r, tid,
false)`), which is what the built-in portal uses, and (b) a portal client's token, only for the organisation that
client belongs to and only when the token's `tid` is that organisation. A portal client's token is refused on every
other route (401), as an app's token is today outside `/v1/me/tenants` (`server.go:818`); `Operator` is forced false
as in `AuthenticateAppToken` (`auth.go:199`); agents' tokens are refused. There is deliberately **no** list of the
person's other organisations for a portal client: "switch organisation" in an external portal is the link
`links.organisations` to Matura's own page. `Cache-Control: no-store`.

**CORS**, on `/v1/portal/` only. A preflight (`OPTIONS`, no token) is answered when `Origin` is a registered origin
of any enabled external portal (an in-memory set, refreshed on change and every minute): `Access-Control-Allow-Origin`
that origin, `-Allow-Methods: GET`, `-Allow-Headers: Authorization`, `-Max-Age: 600`, `Vary: Origin`. The real answer
carries `Access-Control-Allow-Origin` only when the origin is one of the origins of the portal the token belongs to.
Never `*`, never `Access-Control-Allow-Credentials`: the API takes bearer tokens, not cookies. Keycloak answers the
token endpoint's own CORS from the client's web origins.

**Content security policy.** maturad's own pages do not change: the built-in portal calls nothing new. An external
portal that calls from the browser adds Matura's and the identity provider's origins to its own `connect-src`; one
that signs in on its server (the owner's) needs no change, with one trap: a policy with `form-action 'self'` blocks a
form post that is answered by a redirect to the identity provider in Chromium **[to confirm]**, so sign-in starts
from a link and sign-out navigates from script after a same-origin `fetch`. The guide says both.

**Client library, snippet, starter.**
- `@matura/sdk/portal` (a second entry of `sdk/typescript`, no dependency): for browsers `createPortal({matura,
  issuer, clientId, organisation})` with `signIn()`, `handleCallback()`, `organisation()`, `apps()`, `signOut()`
  (PKCE, state, nonce, tokens in memory, refresh); for servers `authorizationUrl()`, `exchangeCode()`, `refresh()`,
  `verifyIdToken()`, `fetchOrganisation()`, `fetchApps()`.
- `sdk/portal-starter/`: one `index.html`, one `portal.js` (about 150 lines, no build step) and a README: sign in,
  show the logo and name, draw the tiles, sign out. This is also the snippet of `docs/guide/portals.md`.
- The registration dialog shows what to paste: issuer, client id, secret (once), API address, organisation name.

**Screen S1, "Our own portal".** `Input` "Portal address"; a list editor "Addresses the sign-in may return to";
`RadioCards` "It signs in from" (the browser / its server); Save opens `OnceDialog` with the values above and a ready
block of settings; afterwards a `DescriptionList` (client id, origins, state) with "Rotate secret" (confidential
only, `OnceDialog` again), a `Switch` "Send members to this portal" with the text "Until this is on, members land on
Matura's portal; you can try yours at any time", and "Disconnect" (confirm `Dialog`; disables the client, members
land on the built-in portal again). Admins see it read-only.

**Operators.** A setting `MATURA_EXTERNAL_PORTALS` (`on` by default, `off`); the operator's tenant page shows the
mode and address and has "Turn off this organisation's own portal" (`DELETE /admin/v1/tenants/{tid}/portal/external`).

### 1.4 Integrating the owner's portal as `demo`'s portal

The portal has no signed-in area, so the integration adds one and leaves every public page as it is. All of it is
off unless `MATURA_PORTAL_CLIENT_ID` is set, so the existing suite runs unchanged.

| Piece | Design |
|---|---|
| Branch | `feature/matura-portal` from `hardening/cycle-1`; no push (the host has no credentials for it) |
| Settings | `MATURA_PORTAL_CLIENT_ID`, `MATURA_PORTAL_CLIENT_SECRET`, `MATURA_ORGANISATION` (`demo`), `MATURA_ISSUER` (as the browser sees it: `http://localhost:6002/realms/matura`), `MATURA_ISSUER_INTERNAL` (as the container reaches it: `http://host.docker.internal:6002/realms/matura`), `MATURA_API_URL` (default: `MATURA_UPSTREAM`), `PORTAL_SESSION_SECRET` (32 bytes; its own, not the demo gate's). Added to `docker-compose.yml`, `.env.example` and `site.config.ts` |
| Routes (`src/server/routes.ts`) | `page("/apps")` with `cache: false`, `noindex`, not in the sitemap; `GET /auth/sign-in`; `GET /auth/callback`; `POST /auth/sign-out`; `GET /api/portal/apps` (JSON for the island that refreshes the tiles) |
| Sign-in | On the server (confidential client): authorisation code with PKCE, `state` and `nonce` in a signed, `HttpOnly`, `SameSite=Lax` cookie limited to `/auth` for ten minutes; the code is exchanged at `MATURA_ISSUER_INTERNAL`; the ID token is verified with `node:crypto` against the realm's keys (issuer, audience, nonce, expiry). No new dependency |
| Session | A random id in the cookie `ownstack_portal` (host-only, `HttpOnly`, `SameSite=Lax`, `Secure` on https); tokens stay in the server's memory, keyed by a hash of the id, and are refreshed there. A restart signs people in again silently. Nothing is written to disk (the container is read-only) |
| `/apps` | Not signed in: a page "Sign in to open your apps" with a link to `/auth/sign-in` (no automatic redirect, so link checkers and the page tests get a 200). Signed in: the organisation's name and logo from `GET /v1/portal/demo`, the tiles from `/apps`, the person's name, "My account" (Matura's page), Sign out. Refused (`not_a_member`): "You are not a member of this organisation" and Sign out |
| Navigation | `Nav.tsx` gets "My apps" only when the integration is configured: the same HTML for everyone, so the page cache stays correct |
| Headers | `/apps` and `/auth/*` answer `Cache-Control: no-store`. The policy is unchanged: icons are `data:` images, the browser calls only the portal. Sign-out: the island posts with a per-session token, then navigates to the end-session address the server returns |
| Tests | `tests/portal.test.mjs` untouched and green with the integration off. New `tests/matura-portal.test.mjs` with a stub issuer and API in the test process (a generated RSA key): sign-in round trip, wrong `state`, wrong `nonce`, expired session, refresh, `not_a_member`, sign-out, no caching of `/apps`, headers; and the old suite once more with the integration on |
| On Matura | In `demo`'s Settings → Portal: address `http://www.localhost/apps`, return address `http://www.localhost/auth/callback`, after sign-out `http://www.localhost/`, "its server"; the owner copies the client id and secret into the portal's `.env`; then "Send members to this portal". `test` stays on the built-in portal, with a logo and colour of its own |

Conditions and limits, to be said in the portal's documents:
- Matura must run with real sign-in (`MATURA_COMPOSE_AUTH=oidc`). In development sign-in mode there is no identity
  provider to sign in with, and the integration stays off.
- The hosted **demo** of Matura behind the gateway (`matura.demo.<domain>`, `id.demo.<domain>`, both behind the demo
  gate) is another thing and does not change. On a public host the identity provider that `/apps` signs in with must
  be reachable without a demo session, so it cannot be the gated `id.demo` host: a Matura for real accounts, apart
  from the demo one, as the portal's `decisions.md` already proposes. Locally the browser goes to `localhost:6002`
  directly and nothing is in the way.

### 1.5 API, database, settings

- Routes: `GET`/`PUT /v1/tenants/{tid}/portal`; `POST /v1/tenants/{tid}/portal:rotate-secret`;
  `DELETE /v1/tenants/{tid}/portal/external`; `DELETE /admin/v1/tenants/{tid}/portal/external`;
  `GET /v1/portal/{org}`; `GET /v1/portal/{org}/apps`; `OPTIONS /v1/portal/`; `GET /o/{slug}`.
  `GET /v1/me/tenants` and `GET /v1/tenants` items gain `portal: {mode, url}` for the organisation menu.
- `0072_tenant_portal.sql`: table `tenant_portal` (`tenant_id` primary key and foreign key, `mode` `builtin` or
  `external`, `logo`, `accent`, `welcome`, `support_url`, `external_url`, `redirect_uris`, `post_logout_uris`,
  `origins`, `client_id` unique, `client_uuid`, `client_kind`, `send_members`, `version`, `updated_at`), with row-level
  security like every table of a tenant (the loop of `0001_core.sql:212`), and a lookup by `client_id` and by origin
  that runs outside a tenant's scope the way the app lookup of `TokenContextFor` does.
- Events and audit: `tenant.portal.updated`, `tenant.portal.external.connected`, `.disconnected`,
  `.secret_rotated`; the secret is never in an event.
- Clean-up: deleting or purging an organisation deletes its portal client (the purger, `internal/lifecycle/purger.go`,
  where agents' clients go); the tenant export includes the row without the client's internal id.
- Settings: `MATURA_EXTERNAL_PORTALS`; a plan feature `external_portal` beside `self_signup`.

### 1.6 Security analysis

| Threat | Answer |
|---|---|
| An organisation registers a portal to phish other organisations' people or to learn who they are | Tokens of a portal client exist only for active members of that organisation; anyone else is refused before an ID token is made |
| An external portal is compromised and holds an owner's token | The token works on two read-only routes of one organisation. It cannot change anything, and is useless at `matura-api` |
| Open redirect through the registered address or the sign-in | Exact redirect URIs, no wildcards, scheme rules; members are sent only to the stored address; only owners set it; audited; operators can turn it off |
| Another site reads the Portal API from a signed-in browser | No cookies are involved; CORS names registered origins only and the answer checks the token's own portal |
| Finding organisations by guessing names at `/o/<name>` or `/v1/portal/<name>` | Nothing is shown before sign-in; a signed-in non-member gets the same 404 as for an unknown name |
| Script through the logo, colour or texts | Logo only as an `<img>` from a `data:` URI of three types; colour parsed as six hex digits; texts are text; the content security policy is unchanged |
| The organisation's IP allow-list and a portal that calls from its server | The call comes from the portal's server, so that address must be on the list; forwarded headers from a customer's portal are not trusted. Documented |
| A second factor required by the organisation | Enforced when the portal client's token is made, as for apps |
| The portal client used as a way around single sign-on only | It signs in through the same realm flows as every client |
| The owner's portal: session theft, CSRF, fixation, cache leaks | `HttpOnly` host-only cookie, new id at sign-in, `state` and `nonce`, PKCE, per-session token on the sign-out post, `no-store` on signed-in answers, tokens never in the browser |

Residual: an organisation that runs its own portal is trusted with its own members' names and addresses, as it is
already as their admin.

### 1.7 The AgentCanvas fix

`apps/web/src/api/auth.ts`, `initAuth` (`:156-187`): in Matura mode, read `matura_tenant` (the name in
`config.tenant_param`) from the page's address before using a stored session. Accept only an address name
(`[a-z0-9-]{1,63}`) or a UUID. If the current session is already for that organisation, drop the parameter from the
address (`history.replaceState`) and go on. Otherwise `forgetSessionData()`, remove the stored user, and
`signinRedirect` with the parameter (as `switchOrganisation` does at `:45-52`) and `state` set to the address without
it. The redirect guard of `signInAgain` (`:101-109`) stops a loop when Matura refuses. Tests in `auth.test.ts`: no
session, same organisation, other organisation, bad value, refused. This is contract §2.4: an address naming another
organisation means "switch".

### 1.8 Tests

- Go: `tenant_portal` rules, one test per refusal; the client reconciler against `internal/keycloak/keycloaktest`;
  the token context of a portal client (member, non-member, suspended, second factor, session limits, wrong
  organisation asked); the Portal API with both kinds of token; a portal token refused on every other route (a table
  over all routes, like the app-token test); CORS (preflight for a known and an unknown origin, answer for the wrong
  portal's origin); the cross-tenant suite with `tenant_portal`; OpenAPI.
- Portal (vitest): U1 states, the landing rule by role, the organisation menu with an external portal, S1, the
  unsafe-address guard.
- SDK: the portal entry against a stub issuer; the starter loaded in the browser test.
- End to end (Playwright): a member lands on `/o/<slug>`, sees no admin navigation, opens the notes app in that
  organisation; two organisations with different logos; an external portal (the starter served by the test) signs in
  and lists apps; a non-member is refused there.

## 2. Role collections and access only through roles

### 2.1 Today

| What | State | Code |
|---|---|---|
| A grant | One row per person, app, role and optional workspace; made one at a time by owners and admins | `internal/store/migrations/0001_core.sql:92-110`, `internal/store/grants.go:37-103`, `internal/api/handlers.go:696-722` |
| Bundles | None. The only grants made by a rule are those of SCIM groups mapped to one app role, remembered in `scim_managed_grant` and kept in step | `internal/store/scimgroups.go:404`, `:507-591` |
| Owners and **admins** | Both get the manifest's `owner_role` in every enabled app, with no grant row, in tokens and in the launcher | `internal/store/tokens.go:303-322` (`:316-319`), `internal/store/launcher.go:73-76`; agents' tokens and consent use the same function (`agenttokens.go:124`, `:133`, `consents.go:148`, `:152`) |
| `default_role` | Every new member gets the default role of every enabled app, as a real grant, unless an invitation names a role for that app | `grantDefaults`, `internal/store/grants.go:105-137` |
| Where that runs | Adding a member (`members.go:96-106`), owner recovery (`members.go:202`), accepting an invitation (`invitations.go:510`), a first single sign-on (`sso.go:727`), SCIM provisioning (`scim.go:395`), a sign-up link with `grant_defaults`, which is the default (`signup.go:559-562`, `internal/api/signup.go:222`) | |
| Enabling an app later | Gives existing members **nothing** (only SCIM-mapped groups are reconciled) | `internal/store/apps.go:156-212` |
| Existing grants | Stay until revoked. A grant made by default cannot be told from one made by hand: `role_grant` has no source | |
| What the portal says | "New members get the default role …; owners and admins act as …" | `web/portal/src/pages/Apps.tsx:298-301`, `Roles.tsx:116`, `operator/Apps.tsx:95-96` |
| Requirements | RL-4 (default role) and RL-5 (owner and admin imply the owner role) | `docs/spec/01-functional-specification.md:85-86` |

On the owner's stack: AgentCanvas has `default_role: viewer` and `owner_role: admin`, so today every admin of `demo`
and `test` is an AgentCanvas `admin` and every member who joined after it was enabled is a `viewer`.

### 2.2 Design: the access model

1. **Only owners hold an app's `owner_role` implicitly.** `rolesFor` and `Launcher` share one helper,
   `implicitRole(app, tenantRole)`, true for `owner` alone (after the organisation's upgrade step, §2.5).
2. **Nothing is granted by default.** `grantDefaults` becomes `grantOnJoin`: the roles the join names (invitation,
   sign-up link), the collections it names, the collections marked "everyone who joins", and the directory's groups.
   A manifest's `default_role` stays valid and means "the suggested role": it is preselected where an admin picks a
   role.
3. **Everything else is a grant**, made by hand or by a collection. A person with no grant in an app gets a token
   with no roles and no permissions (as today for such a person) and no tile.

Admins still manage access, so an admin can give themselves any role; it is then a grant with their name in the
audit log, not an invisible rule. Owners are the only people whose access cannot be taken away inside an app.

### 2.3 Design: role collections

A collection belongs to one organisation and holds roles of any enabled apps; a role may be limited to one
workspace. It is given to people directly, through an invitation, a sign-up link or a directory group, and can be
marked "everyone who joins".

**Materialised, not computed.** Giving a collection makes ordinary `role_grant` rows, remembered in
`role_collection_grant` exactly as SCIM's are in `scim_managed_grant`. Tokens (`roles`, `perms`), the change feed
(`grant.added`, `grant.revoked`), webhooks, the contract tables, the SDKs, access reviews, exports and agents'
consent therefore need **no change**, and an app cannot tell a role from a collection from one given by hand. The
alternative, joining collections when a token is made, would leave every app's local copy of grants wrong.

Rules of the reconciler (`reconcileCollections(tx, tenant, users)`, modelled on `reconcileGroupGrants`):
- wanted = the roles of every collection the person holds (directly or through a group), for enabled, active apps,
  existing roles and active workspaces, while the person is an active member;
- a wanted role the person already holds by hand gets no second grant (the unique index allows one); when the grant
  by hand is revoked, the reconciler runs in the same transaction and makes the collection's grant;
- a grant a collection made is revoked when no collection of the person wants it any more;
- revoking a collection's grant by hand is refused (409, naming the collection);
- it runs when: a collection's roles change; a collection is given or taken; a person joins, is reactivated or
  leaves; an app is enabled; a role is renamed (`renameRoleInSCIMMappings` is the model, `scimgroups.go:475`) or
  deleted (the item is removed and the change audited); a workspace is archived; a directory group's members change;
- up to 1,000 affected people in the request's transaction, under the lock membership changes take (`lockTenant`);
  above that the request answers 202 and the worker that holds the leader lock applies it in batches of 500, the
  collection showing "applying" meanwhile;
- limits: 100 collections per organisation, 50 roles per collection.

**Where collections can be named**

| Place | Change |
|---|---|
| A member | `POST …/role-collections/{id}/assignments {"user_id"}`; ManageMember drawer |
| Invitation | `collections: [id]` beside `app_roles` (JSON and the CSV column `collections`, names separated by `;`); given at acceptance |
| Sign-up link | `collections: [id]`; a collection holding an app's owner role or a role with `*` is refused, as such roles are today (`checkSignupRoles`, `signup.go:219-239`); editing a collection a live link uses to add one is refused |
| Directory group | A group mapping may name a collection instead of an app and role (`POST …/scim/group-mappings {"group", "collection_id"}`) |
| Single sign-on and SCIM without groups | The mark "everyone who joins" on a collection |
| Workspaces | A role in a collection may name a workspace |
| Agents | Not now: agents keep single grants |

### 2.4 API and database

Routes (owners and admins; members may read the collections they hold through `…/members/{uid}/access` for
themselves):

- `GET`, `POST /v1/tenants/{tid}/role-collections`; `GET`, `PATCH`, `DELETE …/role-collections/{id}` (`PATCH`
  carries `name`, `description`, `on_join`, `items` and the version, like the other records).
- `GET`, `POST …/role-collections/{id}/assignments`; `DELETE …/assignments/{aid}`.
- `GET /v1/tenants/{tid}/members/{uid}/access`: per app, each role with where it comes from
  (`direct`, `collection` with its id and name, `directory`, `owner`).
- `GET /v1/tenants/{tid}/grants` items gain `sources`; the tenant record gains
  `access: {"changed_at", "admins_granted", "to_review"}`.
- `POST /v1/tenants/{tid}/grants:revoke` with a list of ids, for the review screen.

`0073_role_collections.sql`:
- `role_collection` (`id`, `tenant_id`, `name` unique per organisation without regard to case, `description`,
  `on_join`, `state` `ready` or `applying`, `version`, times, `created_by`);
- `role_collection_item` (`tenant_id`, `collection_id`, `app_id`, `role`, `workspace_id`; foreign keys to the
  collection, to `app_role`, and to the workspace of the same tenant);
- `role_collection_assignment` (`id`, `tenant_id`, `collection_id`, `subject` `user` or `group`, `user_id`,
  `group_name`, `source` `manual`, `invitation`, `signup_link` or `directory`, `created_by`, `created_at`);
- `role_collection_grant` (`tenant_id`, `grant_id`, `collection_id`, `user_id`; several collections may stand
  behind one grant);
- `invitation.collections` and `signup_link.collections` (`jsonb`, default `[]`);
- `tenant.access_v2_at timestamptz` (null until the upgrade step of §2.5 has run for the organisation);
- row-level security on the four tables; they join the purge, export and erasure lists (a person's assignments go
  with their membership).

Audit: `role_collection.created`, `.updated` (with the roles added and removed), `.deleted`, `.assigned`,
`.unassigned`; a grant made or revoked by a collection carries the collection in its detail.

App contract: `owner_role` now reads "the role an organisation's **owners** hold without a grant";
`default_role` "the role Matura suggests for a new member; it is not granted by itself". Changed in
`docs/spec/03-app-integration-contract.md`, `docs/spec/01` (RL-4, RL-5), `docs/guide/designing-apps-for-matura.md`,
the three SDK READMEs and the manifest comments (`internal/store/manifest.go:28-29`). The conformance checker picks
the owner role for its test user (`internal/conformance/manifest.go:246-249`); its user must be an owner or hold a
grant **[to confirm]**. Apps that assumed "every member can at least read" must handle a token with no roles.

Assistant catalogue (`internal/assistant/catalogue/catalogue.yaml`): `listRoleCollections`, `getRoleCollection`,
`getMemberAccess` read; `createRoleCollection`, `assignRoleCollection`, `unassignRoleCollection` change;
`updateRoleCollection` change, sensitive when it adds an app's owner role or a `*` role; `deleteRoleCollection`
sensitive with confirmation; a resolver kind `collection`. For §1: `getPortal` read, branding change, the external
portal hand-off to Settings (a secret is shown). For §3: linking and unlinking are `never` (the person's own act);
`listMyIdentities` read. The docs links point at the new guide sections.

### 2.5 The upgrade: nobody is locked out without being told

This is for organisations that exist before the new rules. A new organisation is created with `tenant.access_v2_at`
set: the rules hold from the start, and it has no step, audit record, mail or review.

A one-time step per organisation, run by the worker that holds the leader lock after the migration, each
organisation in one transaction that ends by setting `tenant.access_v2_at`. Until that is set for an organisation,
`implicitRole` still counts its admins, so there is no moment in which someone has lost access.

| Who | What the step does |
|---|---|
| Admins | For every admin and every enabled app with an `owner_role` they do not already hold: an explicit grant of that role, through `createGrant`, so that apps hear of it (`grant.added`). Then the implicit rule ends for the organisation |
| Members with grants | Nothing. Every existing grant stays, including those the default rule made |
| Pending invitations | Each gets, written into its `app_roles`, the default role of every enabled app it does not name: what it promised when it was sent |
| Live sign-up links | Unchanged: `grant_defaults` is stored per link and stays honoured; new links have it off |
| Organisations with single sign-on or a SCIM token | A collection "New members (as before (date))" with each enabled app's default role and "everyone who joins" on, because their people arrive with no admin choosing roles. The owner can turn it off |
| Everyone else who joins later | Gets what the join names, and otherwise nothing |

Telling people:
- an audit record `tenant.access.changed` per organisation with the numbers (admins given roles, invitations
  completed, the collection made);
- one mail to the owners, through the mail outbox, saying the three rules and linking the review screen;
- the Overview's "Needs attention" shows "How access to apps works has changed" to owners and admins until dismissed;
- the review screen (§2.6, R4) lists the grants "probably given automatically": the app's default role, for the
  whole organisation, not from a directory group, made within five seconds of the person's joining. The screen says
  that this is a guess;
- `CHANGELOG.md`, `docs/guide/upgrade.md` and the operators' guide; `matura check` reports organisations whose step
  has not run.

Not done automatically: revoking anything. Removing what the old rule gave is the owner's decision, in one screen.

### 2.6 Screens

Navigation (`nav.ts`), group "Access": "Role collections" after "Roles", admin only, key `c`. Addresses
`/t/$tid/collections` and `/t/$tid/collections/$id`.

*R1, the list.* `PageHeader` "Role collections", description "Bundles of roles from one or more apps. Give a
collection to people instead of giving roles one by one.", primary `Button` "New collection". `FilterBar` with
search. `DataTable`: Name (with the description under it), Apps (up to four app marks, then "+n"), Roles (count),
People (count), Groups (count), a `Badge` "everyone who joins" and a `StatusBadge` "applying" when it is. Row opens
R2. `EmptyState`: "No collections yet", "Make one for each kind of job, for example Analyst: viewer in Notes,
reviewer in AgentCanvas.", the same button. "New collection" is a `FormDialog` (name, description) that opens R2.

*R2, one collection.* Header with the name, an edit `IconButton`, and a `Menu` (Duplicate, Delete with a confirm
`Dialog` that says how many people lose which roles). `Tabs`:
- **Roles**: one `Card` per enabled app (icon, name), its roles as checkboxes with their descriptions; beside a
  ticked role, when the app uses workspaces, a `Combobox` "In" (Whole organisation or a workspace). A role that is
  the app's owner role or holds every permission has a warning `Badge` "full access". Apps that are not enabled are
  listed under `Details` "Not enabled here". A sticky bar appears on change: what the change does ("adds builder in
  AgentCanvas for 12 people; removes viewer in Notes for 12 people"), Cancel, Save.
- **People**: `DataTable` (person, how they got it as a `Badge`: by hand, invitation, sign-up link, group (name)),
  "Add people" (`Combobox`, several), remove per row and in bulk; people who hold it through a group cannot be
  removed here and say why in a `Tooltip`.
- **Directory groups**: group names with a remove button and "Add group" (as on the Directory sync page).
- **Used by**: pending invitations and live sign-up links that name it; the `Switch` "Give to everyone who joins"
  with its text.

*R3, a person's access* (in the `ManageMember` drawer, replacing the roles list): "Collections" as removable chips
with "Add"; then per app the roles in effect, each with its source `Badge` (collection (name), by hand, directory,
owner) and, for roles by hand, remove; "Give a role" as today. A person with nothing: `Alert` "No access to any app".
The Members table gets a column "App access": "(n) apps" or a warning `Badge` "none".

*R4, review after the change* (`/t/$tid/apps?review=defaults`, linked from the notice and the mail): `Alert` with
the three rules; `DataTable` of the grants that were probably automatic (person, app, role, joined, last sign-in),
selectable, with "Revoke selected" (confirm `Dialog`) and "Keep all" (dismisses the notice); a second table "Admins
who were given their role explicitly", with the same actions.

Other screens: the invite dialog and the sign-up link form get "Collections" (multi-select) above "Roles", and an
`Alert` when neither is chosen: "This person will be a member with no access to any app."; the Directory sync page's
mapping form gets "a collection" as a target; App access and Roles lose the old sentences (`Apps.tsx:298-301`,
`Roles.tsx:116` becomes "owners"); the operator's app page says "Role of owners" and "Suggested role".

### 2.7 Security analysis

| Threat | Answer |
|---|---|
| Losing access at the upgrade without notice | §2.5: nothing is revoked; implicit roles become grants before the rule ends; audit, mail and notice |
| A collection as a quiet way to give full access | Owner and `*` roles are marked in the editor; adding one is audited with the people affected, sensitive for the assistant, and refused for collections that sign-up links use |
| An admin raising their own access | Possible, as today, and now always a grant in the audit log. Access reviews list it with its source |
| A grant left behind when a collection or assignment is removed | One reconciler, in the same transaction as the change; a test that walks every trigger; a nightly check that every `role_collection_grant` row has an active grant and the reverse, reported by `matura check` |
| Two changes at once (a role renamed while a collection is saved) | The tenant lock and row locks of `revokeGrant` (`grants.go:168-187`); the rename test (`rolerename_test.go`) extended |
| One organisation's collection naming another's workspace or a foreign app | Composite foreign keys with `tenant_id`; items only for apps enabled there; row-level security; the cross-tenant suite |
| A big collection change holding a long transaction | The 1,000 limit and the batch worker |
| Directory groups: a person removed from a group keeps roles | The group path calls the same reconciler; tested with SCIM `PATCH` |
| Apps that trusted "admins are app admins" | The contract says the rule; the changelog names the change; tokens of admins simply carry their grants |

### 2.8 Tests

- Go store: the reconciler for each trigger in §2.3; by-hand and collection grants meeting in both orders; two
  collections behind one grant; workspace roles; limits; the batch path; rename and delete of a role; purge, export,
  erasure; cross-tenant.
- Go API: every route, by owner, admin, member, other organisation's member, support access; invitations, sign-up
  links and group mappings with collections; `checkSignupRoles` on collections; OpenAPI; the catalogue's test.
- Tokens: an admin without a grant has no roles after the step and the owner role before it; an owner always; a
  member with nothing has an empty token; agents' tokens follow.
- The upgrade step, on a database made by the previous version: each row of §2.5, run twice (the second does
  nothing), interrupted in the middle, and with an app enabled between migration and step.
- Portal: R1 to R4, the invite and link forms, the drawer, the notice.
- End to end: make "Analyst" with roles in two apps, invite someone with it, they accept and see two tiles; change
  the collection and the tile set follows; a plain new member sees the empty state.
- SDK and conformance suites unchanged and green.

## 3. Linking Google and GitHub to an existing account

### 3.1 Today

| What | State | Code |
|---|---|---|
| Sign-in with Google or GitHub | **Built.** The operator gives a client id and secret per provider; maturad makes the Keycloak providers at start and binds them to Matura's own first-sign-in flow, which never links to an unconfirmed account | `internal/social/social.go:137-331`, `internal/api/social.go:48-186`, realm flows `keycloak/realm/matura-realm.json:458-615`, `MaturaSocialAuthenticator.java` |
| Local stack | Four variables in `deploy/compose/.env`, empty by default; an older realm gets the flow from the `keycloak-realm-update` service | `deploy/compose/compose.yaml:13-14`, `:85-99`, `:186-190` |
| The portal knows which are on | `social` in `/portal/config.json` | `internal/portal/portal.go:40-48`, `:164-171` |
| Linking at sign-in | "Continue with Google" for an address that already has a confirmed account asks to add it and for proof of that account | the flow above; `docs/review/2026-11-29-access-features.md` §2.3 |
| Linking from a signed-in account | On Keycloak's account page (Account security → Linked accounts), which My account links to as "Edit profile and security". The realm's `idp_link` action is on | `web/portal/src/pages/Account.tsx:14`, `:126-129`; realm file `:168` |
| In Matura's portal | Nothing: no list of linked accounts, no connect or disconnect | `Account.tsx:105-174` |
| What maturad can see | Credentials of a person (`Credentials`), nothing about linked identities; the route Keycloak would report sign-in events to is a stub | `internal/keycloak/users.go:93`, `internal/api/signinevents.go:9` |
| Tested with real Google or GitHub | Never (the flows were tested with a stand-in provider) | review of 2026-11-29, §2.7 |

So today, once the providers are configured: a signed-in person can open `http://localhost:6002/realms/matura/account`,
"Account security" → "Linked accounts", and link or unlink Google and GitHub there **[to confirm]** with real
providers. It works without new code; it looks like Keycloak, Matura records nothing, and nobody is told.

### 3.2 Turning Google and GitHub on, on the local stack

1. The stack must use real sign-in: `MATURA_COMPOSE_AUTH=oidc` in `deploy/compose/.env`.
2. Google: https://console.cloud.google.com → a project → **Google Auth Platform** (or APIs & Services → OAuth
   consent screen): app name and support address, audience **External**, status **Testing**, add your Google
   addresses under **Test users**. **Clients** → Create client → **Web application**; authorised redirect URI
   `http://localhost:6002/realms/matura/broker/google/endpoint` (with `localhost`, not `127.0.0.1`). Copy the client
   id and secret.
3. GitHub: https://github.com/settings/developers → **OAuth Apps** → New OAuth App (not a GitHub App); homepage
   `http://localhost:6001/portal/`; authorisation callback URL
   `http://localhost:6002/realms/matura/broker/github/endpoint`. Register, **Generate a new client secret**, copy
   both.
4. Add to `deploy/compose/.env`:
   `MATURA_COMPOSE_GOOGLE_CLIENT_ID=…`, `MATURA_COMPOSE_GOOGLE_CLIENT_SECRET=…`,
   `MATURA_COMPOSE_GITHUB_CLIENT_ID=…`, `MATURA_COMPOSE_GITHUB_CLIENT_SECRET=…`.
5. `docker compose -f deploy/compose/compose.yaml up -d` from the repository root. maturad starts again and makes
   the providers within a few seconds.
6. Check: `http://localhost:6001/portal/config.json` shows `"social":["google","github"]`; the sign-in page has both
   buttons; the operator's dashboard shows each as on. `realm-outdated` there means the flow is missing: run the
   same `up` again and read the output of `keycloak-realm-update`.
7. A new GitHub account is asked to confirm its address by a mail from Keycloak, which the local stack catches in
   Mailpit at `http://localhost:6003`.

The same, with screenshots' worth of detail: `docs/user-guide/operators.md:177` onward.

### 3.3 Design

**What Keycloak 26.8 offers.** Client-initiated account linking is an application-initiated action **[kc-doc]**: the
application sends the person to the authorisation endpoint with `kc_action=idp_link:<alias>`; the person needs the
account role `manage-account` or `manage-account-links` and the client must get those roles in scope. The older
`/broker/{alias}/link` endpoint with a hash is off by default and may be removed; it is not used. Unlinking has no
such action: it is done through the admin API (`DELETE /admin/realms/{realm}/users/{id}/federated-identity/{alias}`),
for which maturad's service account already has `manage-users`.

**Connect** (no new maturad route for the act itself): the portal calls its existing sign-in
(`auth.login(returnTo, extra)`, `web/portal/src/lib/auth.ts:182`) with `kc_action: "idp_link:google"` and
`max_age: "300"`, so a session older than five minutes signs in again first; with a second factor on the account,
also `acr_values: "2"`. Keycloak sends the person to Google, links the identity to the account that is signed in,
and returns with `kc_action_status` (`success`, `cancelled`, `error`) **[to confirm]**. The portal then calls
`POST /v1/me/identities:sync`.

**What maturad adds**

| Route | Does |
|---|---|
| `GET /v1/me/identities` | From Keycloak: `{"password": bool, "passkeys": n, "providers": [{"alias": "google", "name": "Google", "linked": true, "username": "ann@gmail.com", "since": …, "can_unlink": false, "reason": "last-sign-in-method"}], "organisation_sso": [{"organisation", "linked": true}], "can_link": true}`. Only the providers that are on (`socialProviders`, `internal/api/social.go:91`). It also runs the sync |
| `POST /v1/me/identities:sync` | Compares Keycloak's links with `user_identity` and records what changed: an audit record and a mail for each new or vanished link, whoever made it (so links made on Keycloak's page are recorded too, when next seen) |
| `DELETE /v1/me/identities/{alias}` | Unlinks, after the checks below |

Checks before unlinking:
1. `alias` is `google` or `github` (`social.Reserved`, `internal/social/social.go:60`); an organisation's own
   provider is never unlinked here.
2. The token's `auth_time` is at most five minutes old; otherwise 401 with
   `insufficient_user_authentication` and `max_age=300`, and the portal signs in again and retries (`auth_time` is
   added to the claims maturad reads, `internal/api/auth.go:158-173`; that the console's access token carries it is
   **[to confirm]**).
3. If the person has a second factor, the token must show it (`acr` 2; the portal's step-up exists,
   `auth.ts:295`).
4. Another way in remains: a password, a passkey, or another linked identity that is on. Otherwise 409
   `last-sign-in-method`: "Set a password first" (the row offers it, `kc_action=UPDATE_PASSWORD`).

Connecting is hidden (`can_link: false`, reason `sso-only`) for a person whose address is in a domain of an
organisation with single sign-on only: such a sign-in would be refused anyway (`internal/store/sso.go`,
`SignInPolicy`).

`0074_user_identity.sql`: `user_identity` (`user_id`, `alias`, `external_username`, `first_seen_at`,
primary key `(user_id, alias)`); erased with the person; in `GET /v1/me/export`.

Audit: `account.identity.linked` and `.unlinked` with the provider and the external user name, in the installation's
audit log and in each of the person's organisations', where signing out everywhere is recorded today
(`internal/api/sessions.go`). Mail, through the outbox: "Google was connected to your Matura account" / "was
disconnected", with "If this was not you, change your password and sign out everywhere".

**Screen: My account → "Sign-in methods"** (a `Section` between the profile card and "Security", in a `Card` with
one row per method):
- **Password**: "Set" or "Not set"; link "Change" or "Set a password".
- **Google**, **GitHub** (only those that are on): not linked: `Button` "Connect"; linked: "Connected as
  ann@gmail.com" and the date, `Button` "Disconnect", disabled with a `Tooltip` "This is your only way to sign in.
  Set a password first." when it is.
- **(Organisation)'s single sign-on**: read-only, "Managed by (organisation)".
- **Passkeys and second factor**: the existing rows and links.
- Disconnect opens a `Dialog`: "Disconnect Google? You will no longer be able to sign in with ann@gmail.com."
  After a return from Keycloak a `Toast`: "Google connected", "Connecting was cancelled", or the error (an identity
  that is already linked to another account: "That Google account is connected to another Matura account").
- With no provider on, the section shows the password row only.

### 3.4 Realm changes

- `enabledEventTypes` gains `FEDERATED_IDENTITY_LINK`, `REMOVE_FEDERATED_IDENTITY` and their `_ERROR` forms, in the
  realm file (`:15-30`) and, for an existing realm, as a rule of `keycloak/update_realm.py`.
- Confirm, and only if needed fix in the same script: users have the account role `manage-account` (Keycloak's
  default roles) and `matura-console` gets it in scope (full scope is Keycloak's default; the realm file does not
  set it) **[to confirm]**.
- No flow changes. To confirm with the live test: that linking through the action does not run the first-sign-in
  flow (the person is already known) and what the post-sign-in flow does on that path.

### 3.5 Security analysis

| Threat | Answer |
|---|---|
| Someone at an unlocked browser links their own Google account | A sign-in at most five minutes old, and the second factor when the account has one; a mail to the account's address; the link is visible on My account; audit |
| A crafted link makes a signed-in person start a linking | The action still needs a fresh sign-in at Keycloak and the person's own choice of account at the provider; the mail and the audit record tell them; the old endpoint that needed its own CSRF care is not used |
| Linking an identity that belongs to another account | Keycloak refuses an identity that is already linked; shown as an error |
| Locking oneself out by unlinking | The last-method check; organisation providers are not unlinkable here |
| Unlinking through maturad with a stolen token | Fresh `auth_time`, the second factor, person-only route (`personOnly`), rate limit per user; the admin call is made for the token's own subject only |
| Getting around single sign-on only | Hidden in the portal, and the sign-in policy refuses the social sign-in itself, before and after linking |
| A linked account with another address than the Matura account's | Allowed: that is what linking is. The account's address stays the one Matura knows; invitations still need that address confirmed |
| The link survives a change of mind by the operator | Turning a provider off disables it in Keycloak (`social.go`: not deleted), so its links cannot be used; they show as "off" and can be removed |

Residual: whoever controls a linked Google or GitHub account can sign in. Organisations that do not accept that use
single sign-on only or require a second factor.

### 3.6 Tests

- Go: the three routes against `keycloaktest` (extended with federated identities): each check of unlinking, the
  sync's audit and mail for a link made elsewhere, no provider on, single-sign-on-only address, another person's
  alias, erasure and export.
- Portal: the section's rows and states, the return with each `kc_action_status`, the retry after
  `insufficient_user_authentication`.
- Live (`scripts/e2e_identity.py`, with its stand-in provider): link from the portal, sign in with it, unlink,
  refuse the last method, an identity already linked elsewhere, an old session made to sign in again.
- By hand once with the owner's Google and GitHub clients (acceptance checks 24 to 27).

## 4. Documents to change with the code

New: `docs/guide/portals.md` (the built-in portal, branding, your own portal, the snippet), `docs/spec/04-portal-api.md`.
Changed: `docs/spec/01` (RL-4, RL-5, new RL lines), `docs/spec/02` (token context of portal clients, CORS),
`docs/spec/03` (§2.4 launch addresses must honour `matura_tenant`; `owner_role`, `default_role`),
`docs/guide/designing-apps-for-matura.md`, `docs/guide/portal.md`, `docs/guide/scim.md`, `docs/guide/sso.md`,
`docs/guide/upgrade.md`, `docs/guide/assistant.md`, the user guides (members, organisation admins, operators),
`api/openapi.yaml`, `CHANGELOG.md`, `HANDOVER.md`, the SDK READMEs. In the portal repository: `README.md`,
`docs/GETTING-STARTED.md`, `docs/OPERATIONS.md`, `decisions.md`. In AgentCanvas: its Matura guide.

## 5. Work packages

The tree is being changed now by the review-fix builders in files these packages need (`internal/api/server.go`,
`internal/config/config.go`, `internal/store/sso.go`, `scim*.go`, `members.go`, `grants.go`, `users.go`,
`internal/lifecycle/purger.go`, `internal/privacy/worker.go`, `api/openapi.yaml`, the catalogue). **Start after they
have landed.** WP-0 goes first and alone; after it no two packages edit the same file. The portal bundle
(`internal/portal/dist`) is built once, in WP-9.

| WP | Contents | Owns | Needs | Model |
|---|---|---|---|---|
| **0 Scaffold** | The three migrations; config (`MATURA_EXTERNAL_PORTALS`); every new route registered to a stub (501) in the file of its package; OpenAPI entries; the one-line calls into new files (`TokenContextFor` → portal branch; `revokeGrant`, `EnableApp`, role rename and delete, SCIM group changes → `reconcileCollections`; purge, export, erasure lists); `auth_time` in the claims; portal: `router.tsx`, `nav.ts`, `lib/types.ts`, `lib/endpoints.ts`, `Shell.tsx` (choice of `UserShell`), the Settings page's slot | `internal/store/migrations/0072-0074`, `internal/config/*`, `internal/api/server.go`, `internal/api/auth.go`, `cmd/maturad/main.go`, `api/openapi.yaml`, `deploy/compose/compose.yaml`, `deploy/helm/**`, and the portal files named | the running builders | **Opus** (row-level security in three migrations, shared files) |
| **A1 Portal backend** | §1.3, §1.5: `tenant_portal` store, the Keycloak client, the portal token context, the Portal API, CORS, `/o/{slug}`, operator switch, purge hook | new `internal/store/portal.go`, `internal/store/portaltokens.go`, `internal/api/portalsettings.go`, `internal/api/portalapi.go`, `internal/api/cors.go`, `internal/keycloak/portalclients.go`, their tests | 0 | **Opus** |
| **A2 Built-in portal** | §1.2 screens U1, U2, S1; the landing rule; the organisation menu | new `web/portal/src/app/UserShell.tsx`, `pages/OrgPortal.tsx`, `pages/settings/Portal.tsx`; `pages/Home.tsx`, `app/OrganisationSwitcher.tsx`, `pages/Organisations.tsx`; tests | 0 (stubs), A1 for end to end | Sonnet |
| **A3 Library, starter, guide** | `@matura/sdk/portal`, `sdk/portal-starter/`, `docs/guide/portals.md`, `docs/spec/04-portal-api.md` | `sdk/typescript/src/portal*`, its tests and `package.json` exports, `sdk/portal-starter/**`, the two documents | A1's route shapes (fixed in §1.3) | Sonnet |
| **A4 The owner's portal** | §1.4, in `/home/arun/Desktop/portal` on a new branch | that repository: `src/lib/matura.ts`, `src/lib/session.ts`, `src/api/auth-*.ts`, `src/api/portal-apps.ts`, `src/pages/apps.tsx`, `src/ui/AppTiles.tsx`, `routes.ts`, `Nav.tsx`, `site.config.ts`, `docker-compose.yml`, `.env.example`, `tests/matura-portal.test.mjs`, its documents | A1 | **Opus** (OIDC on a server, sessions, token checks by hand) |
| **A5 AgentCanvas** | §1.7 | AgentCanvas `apps/web/src/api/auth.ts`, `auth.test.ts`, its Matura guide | none | Sonnet |
| **B1 Access model and collections** | §2.2 to §2.5: store, reconciler, batch worker, routes, the upgrade step, `implicitRole`, audit, mail | new `internal/store/collections.go`, `internal/store/accessupgrade.go`, `internal/api/collections.go`, `internal/access/collections_worker.go`; `internal/store/tokens.go`, `launcher.go`, `grants.go`, `roles.go`, `manifest.go` (comments), `accessreviews.go`; tests | 0 | **Opus** |
| **B2 Joins** | Collections in invitations, sign-up links, group mappings; "everyone who joins" on every join path; no default grants | `internal/store/invitations.go`, `signup.go`, `scimgroups.go`, `scim.go`, `sso.go` (the join's last lines), `members.go`, `internal/api/invitations.go`, `signup.go`, `scim_admin.go`, `userimport.go`; tests | B1 | **Opus** |
| **B3 Collections screens** | §2.6 | new `web/portal/src/pages/Collections.tsx`, `Collection.tsx`, `app/AccessReview.tsx`; `pages/ManageMember.tsx`, `Members.tsx`, `InviteDialog.tsx`, `Invitations.tsx`, `app/SignupLinks.tsx`, `pages/Apps.tsx`, `Roles.tsx`, `Scim.tsx`, `OverviewAdmin.tsx`, `operator/Apps.tsx`; tests | 0 (stubs), B1 and B2 for end to end | Sonnet |
| **C1 Linking backend** | §3.3 routes, checks, sync, audit, mail; the fake's federated identities | new `internal/api/identities.go`, `internal/store/identities.go`, `internal/keycloak/federated.go`, `internal/keycloak/keycloaktest/*`; tests | 0 | **Opus** |
| **C2 Linking screen and realm** | §3.3 screen, §3.4, the live test | `web/portal/src/pages/Account.tsx`, new `app/SignInMethods.tsx`, `lib/auth.ts` (the return with `kc_action_status`), `keycloak/realm/matura-realm.json`, `keycloak/update_realm.py`, `deploy/test_realm_update.py`, `scripts/e2e_identity.py`; tests | C1 | Sonnet |
| **9 Integrate** | The assistant catalogue; conformance and contract documents; the remaining documents of §4; `internal/portal/dist`; the whole suite; the acceptance checks; the by-hand checks with the owner | `internal/assistant/catalogue/**`, `internal/conformance/**`, `internal/portal/dist/**`, `docs/**` except A3's two and this file, `CHANGELOG.md`, `HANDOVER.md`, `e2e/**` | all | Sonnet, with the catalogue's classes reviewed by the reviewer model |

Order: 0; then A1, A2, A3, A5, B1, B3, C1 in parallel; B2 after B1, A4 after A1, C2 after C1; then 9. A5 and C1/C2
can ship alone. Environment: no Go on the host (Go builds and tests run in Docker), no push credentials.

## 6. Acceptance checks

On the local stack with real sign-in, on the existing database and realm (the upgrade is part of the check).

**Upgrade**
1. `up --build`: migrations `0072` to `0074` applied; every organisation, member, app and grant is there.
2. After the step: each admin of `demo` and `test` holds AgentCanvas `admin` as a grant and still opens it; the audit
   log of each has `tenant.access.changed`; the owner's mailbox (Mailpit) has the mail; the Overview shows the
   notice; a second start changes nothing.

**Portals**
3. A member of `test` who opens `http://localhost:6001/portal/` lands on `/portal/o/test`: logo, colour, their
   tiles, no admin navigation. An admin lands on the Overview and has "Open the portal".
4. `demo` and `test` show different logos and colours. `http://localhost:6001/o/test` leads to the same page.
5. Someone who is not a member of `test` gets the same answer at `/portal/o/test` as at `/portal/o/nothing`.
6. In `demo`: registering `http://www.localhost/apps` shows a client id and secret once. A wildcard return address,
   and an `http` address on a host that is not local, are refused (422).
7. With the values in the portal's `.env`: `http://www.localhost/apps` → "Sign in" → Keycloak → back, with `demo`'s
   name and the AgentCanvas tile. A person who is not in `demo` is told so and no token was issued (Keycloak's
   event log shows the refused code exchange).
8. With "Send members" on, a member of `demo` who opens Matura's portal arrives at `http://www.localhost/apps`.
9. `curl` with a portal client's token: 200 on `/v1/portal/demo` and `/v1/portal/demo/apps`; 401 on `/v1/me`,
   `/v1/tenants`, `/v1/portal/test`. A preflight from an unregistered origin gets no CORS headers.
10. The starter (`sdk/portal-starter`) served on another port and registered for `test` as a browser app signs in
    and lists the tiles.
11. The portal's existing tests pass with the integration off and on; its public pages are byte for byte as before
    when it is off.
12. The AgentCanvas tile of `demo`, clicked while AgentCanvas is open in `test`, opens it in `demo`; the address
    bar loses the parameter.

**Roles**
13. A new invitation with nothing chosen warns; the person who accepts is a member with an empty portal and a token
    without roles.
14. A collection "Analyst" with a role in each of two apps, given to a person: two grants, two tiles, an audit
    record; removing one role from the collection removes that grant and tile for everyone who holds it.
15. Revoking by hand a grant a collection made is refused with the collection's name.
16. A promoted admin gets nothing implicitly; the owner still opens every app.
17. An invitation that was pending before the upgrade still gives the default roles it promised.
18. A sign-up link refuses a collection that holds an app's owner role.
19. A directory group mapped to a collection: adding and removing a person through SCIM gives and takes the roles.
20. The review screen lists the earlier automatic grants; "Revoke selected" removes them and the notice goes.
21. A collection given to 1,500 people (seeded) answers 202, shows "applying", and ends with every grant in place.

**Linking**
22. With no provider configured: My account shows the password row only.
23. Steps of §3.2: both buttons on the sign-in page.
24. Signed in with a password: "Connect" Google asks for the password again when the session is older than five
    minutes, returns with "Google connected"; the mail arrives; the audit log has the record; signing in with Google
    reaches the same account.
25. "Disconnect" works; for an account made by Google with no password it is disabled, and the API answers 409.
26. Connecting a Google account that another Matura account uses shows the error and links nothing.
27. A link made on Keycloak's own page appears on My account and is audited at that moment.

**Everywhere**: `make test`, the extension's tests, the portal's typecheck, tests and size budget, the SDK suites,
`deploy/test.sh --live`, Playwright, `scripts/e2e_identity.py`, `TestOpenAPIMatchesRoutes`, the cross-tenant suite
with the five new tables, the conformance run of AgentCanvas.

## 7. Decisions for the owner

| # | Decision | Recommendation |
|---|---|---|
| D1 | At the upgrade, should existing people keep the access the old rules gave them (admins' implicit roles turned into grants, default grants kept and listed for review), or lose it at once? | Keep and review (§2.5). The new rules apply to everyone from then on, nobody is locked out, and one screen removes what you do not want. |
| D2 | Organisations whose people arrive through single sign-on or SCIM: give them a collection "everyone who joins" holding the former default roles, or let their newcomers start with nothing? | Make the collection, visibly, and tell the owner; they can switch it off. Otherwise a directory keeps creating members who can open nothing. |
| D3 | Who may connect an external portal: every organisation's owner (operators can forbid it), or only after an operator approves each one? | Owners, with `MATURA_EXTERNAL_PORTALS=on` as the default: the portal's tokens exist only for that organisation's own members and can only read two routes. |
| D4 | Your portal: a signed-in page `/apps` inside the existing website, signing in on its server, or a separate small app beside it? | Inside the website (§1.4): one address for your customers, no tokens in the browser, the public pages untouched, off by default. |
| D5 | Where members of an organisation with its own portal land when they open Matura's address | On the organisation's portal, once its owner has turned "Send members" on; Matura's portal stays reachable for the account page and for admins. |
| D6 | A domain of its own for an organisation's built-in portal (`apps.acme.com`) | Later. It needs certificates, a redirect URI per domain and cookie care; `/portal/o/<name>` and the external portal cover today's need. |
| D7 | Should disconnecting Google or GitHub need a sign-in from the last five minutes (and the second factor when there is one)? | Yes. It is one extra prompt on a rare action, and it is what stops a borrowed browser from changing how an account is entered. |

## 8. Seen on the way, not part of this plan

- `GET /v1/apps` still gives every signed-in person every app's manifest, launch address included
  (`internal/api/server.go` route list; noted on 2026-11-29). The Portal API does not use it.
- `POST /internal/v1/sign-in-events` is a stub (`internal/api/signinevents.go:9`); a Keycloak event listener that
  feeds it would make §3.3's sync exact instead of "when next seen".
- The owner's portal documents the Matura demo in development sign-in mode, in which anyone is whoever they say; a
  public gateway must not point at a Matura that holds real accounts (its `decisions.md:13-17` says so too).
- Enabling an app gives existing members nothing today (`internal/store/apps.go:156-212`), which already surprises:
  the App access page's sentence says "new members". Collections with "everyone who joins" do not change that for
  people who are already members; the collection's People tab does ("Add people" → all members).

## 9. Not verified

- Nothing was run. No container was touched and no `.env` file was read, so which sign-in mode the owner's stack
  runs in is not known here; §1.4 and §3.2 need `oidc`.
- Keycloak: the `kc_action=idp_link:<alias>` action and its conditions are from the public documentation of the
  current release, not from the 26.8.2 tag. Not confirmed there: the name and values of the status parameter on
  return, whether `max_age` is honoured together with `kc_action`, whether the first-sign-in or post-sign-in flow
  runs on that path, whether the account page lists organisations' own providers, whether Keycloak's own page
  refuses to remove the last sign-in method, whether the console's access token carries `auth_time`, and whether the
  token endpoint may be called on another host name than the issuer's (the owner's portal does, from its container).
- Chromium's handling of `form-action` on a redirect after a form post, and CSSOM-set custom properties under
  `style-src 'self'`, are from knowledge, not from a test.
- The conformance checker's use of `owner_role` was read in one place only.
- File:line references in files the running builders are editing may have moved.
