# 23 — Admin console: operator pages and tenant administration

> **Built and merged on 2026-11-27.** Sections 1 to 3 describe the state before that work. What the portal and the
> command line do now: [specification §5.2 and §5.3](../spec/02-technical-specification.md#52-customer-portal-ts3-ts8),
> [the portal guide](../guide/portal.md) and [the operators' guide](../user-guide/operators.md).

Review of 2026-11-26 on branch `launch-readiness` (commit `769065c`). Read from the code and checked on a running
stack (`scripts/e2e.sh portal`, 22 of 22 browser tests passed; screens opened as the seeded operator and owner; the
routes below called with their tokens). Nothing was changed.

The request: "an admin page to create and manage tenants, similar an admin page for each tenant related maintenance".

## 1. Answer

| Page | Exists? | In one sentence |
|---|---|---|
| Operator page to create and manage tenants | **No** | The API is complete (`/admin/v1/...`, spec 02 §5.3, built as "operator console backend", TS10), but the portal has no operator screen at all and the `matura` CLI has no tenant commands, so an operator works with `curl`. |
| Admin page for each tenant | **Partly** | The portal at `/portal/t/{tid}` has ten working pages for owners and admins (people, access, agents, single sign-on, directory sync, audit log). About half of the tenant-administration API has no screen, including everything an owner needs to answer a support access request. |

What an operator sees in the portal today:

- an `operator` badge on their name, and every tenant of the installation in the organisation switcher;
- in a tenant they do not belong to: a note, a **Rename** button, and "Support access needed" on every other page.
  There is no way in the portal to ask for that access;
- on the Roles page: create, edit and delete roles of an app (this changes every tenant);
- no list of tenants, no create, suspend, delete, plan, users, apps, database servers, billing, keys or readiness.

Functional specification CO-2 and OP-1 to OP-3 promise the operator console; doc 20 puts it in milestone M3; doc 21 §5
records only its backend as built. `docs/guide/portal.md` ("Not built yet") lists the tenant-side gaps but does not
mention that the operator console is missing.

## 2. What exists

Portal = a screen in `web/portal/src/pages`. CLI = `cmd/matura`, which has three commands: `check`, `import`,
`version`. Routes are in `internal/api/server.go:137-277` and `api/openapi.yaml`.

### 2.1 Operator capabilities

| Capability | API | Portal | CLI |
|---|---|---|---|
| List tenants (search, status filter, pages, member count) | yes: `GET /admin/v1/tenants` | no. The switcher loads every tenant through `GET /v1/tenants` (`app/queries.ts:39`), with no search or paging | no |
| Installation counts | yes: `GET /admin/v1/stats` | no | no |
| Create a tenant for a customer | partly: `POST /v1/tenants` with `plan`, `kind` and `owner_id` (`handlers.go:43`). The owner must be an existing user id; there is no "owner by email" | no. "Create an organisation" shows only to a person with no organisation (`pages/Home.tsx:60-66`), which an operator never is | `matura import` only (bulk, from Auth0, Clerk or Keycloak) |
| Rename a tenant | yes: `PATCH /v1/tenants/{tid}` | yes: Overview | no |
| Suspend, resume | yes: `POST /admin/v1/tenants/{tid}:suspend`, `:resume` | no | no |
| Delete with grace period, restore | yes: `DELETE /admin/v1/tenants/{tid}`, `:restore` | no | no |
| Set a tenant's plan and limit overrides | yes: `PUT /admin/v1/tenants/{tid}/plan` | no (the plan name shows as a badge) | no |
| See usage against limits | yes: `GET /v1/tenants/{tid}/entitlements` | no | no |
| Define plans | yes: `GET /admin/v1/plans`, `PUT /admin/v1/plans/{id}` | no | no |
| Ask for support access, list, end | yes: `GET`, `POST /admin/v1/tenants/{tid}/support-access`, `{id}:end` | no. Only the refusal is shown (`lib/errors.ts:23`) | no |
| Lift a security policy that locked a tenant out | yes: `PUT /v1/tenants/{tid}/security-policy` | no | no |
| See a tenant's data placements | yes: `GET /v1/tenants/{tid}/placements` | no | no |
| Users across tenants: search, deactivate, delete, revoke tokens | yes: `/admin/v1/users`, `/{uid}`, `{uid}:revoke-tokens` | no | no |
| Import users | yes: `POST /admin/v1/users:import` | no | yes: `matura import` |
| Register an app from its manifest | yes: `PUT /admin/v1/apps/{slug}` | no. The App access page prints the route as a hint (`pages/Apps.tsx:252`) | no. The spec names `matura app apply` (RL-1); it does not exist |
| An app's roles | yes: `/admin/v1/apps/{slug}/roles` | yes: Roles page, shown inside whichever tenant is open | no |
| An app's secrets and webhooks | yes: `/admin/v1/apps/{slug}/secrets`, `/webhooks` | no | no |
| Database servers | yes: `/admin/v1/db-servers`, `/{id}/test` | no | no |
| Billing: customer link, exports, dead letters | yes: `/admin/v1/tenants/{tid}/billing`, `/admin/v1/billing/...` | no | no |
| Installation keys: status, rewrap | yes: `/admin/v1/keys`, `keys:rewrap` | no | no |
| Installation audit log and its verification | yes: `/admin/v1/audit`, `audit:verify` | no | no |
| Readiness score and evidence | yes: `/admin/v1/readiness`, `/admin/v1/evidence` | no | yes: `matura check` |
| Make someone an operator | Keycloak realm role `matura-operator` | no | no |

### 2.2 Tenant administration (owners and admins)

| Capability | API | Portal |
|---|---|---|
| Overview, rename | yes | yes: `Overview.tsx` |
| Members: list, search, change role, remove, leave | yes | yes: `Members.tsx` |
| Members: deactivate and reactivate | yes: `PATCH .../members/{uid}` `status` | no |
| Members: sessions, sign out, reset second factor | yes: `.../members/{uid}/sessions`, `{uid}:sign-out`, `:reset-mfa` | no |
| Invitations: send, resend, revoke | yes | yes: `Invitations.tsx` |
| Invitations in bulk; add directly (verified domains) | yes: `invitations:bulk`, `POST .../members` | no |
| Apps: enable, disable, grant and revoke roles | yes | yes: `Apps.tsx` |
| Workspaces: list, create, rename | yes | yes: `Workspaces.tsx` |
| Workspaces: archive | yes: `PATCH` `status` | no |
| Roles: read | yes | yes: `Roles.tsx` |
| Agents: create, rotate secret, deactivate, delete | yes | yes: `Agents.tsx` |
| Agents: consents | yes: `.../agents/{id}/consents` | no |
| Single sign-on: domains, connect, disconnect | yes | yes: `Sso.tsx` |
| Single sign-on only (`sso_only`) | yes: `PATCH .../sso` | no |
| Directory sync: tokens, group mappings | yes | yes: `Scim.tsx` |
| Audit log: filter, details, verify | yes | yes: `Audit.tsx` |
| Audit log: export, sinks | yes: `.../audit/export`, `.../audit/sinks` | no |
| **Support access: allow, require approval or turn off** | yes: `PATCH /v1/tenants/{tid}` `support_access` (owners only) | **no** |
| **Support access: see requests, approve, deny, revoke** | yes: `GET .../support-access`, `{id}:approve`, `:deny`, `:revoke` | **no** |
| Security policy: second factor, session length, allowed domains, IP allow-list | yes: `.../security-policy` | no |
| Plan, limits and usage | yes: `.../entitlements` | plan badge only |
| Data placements | yes: `.../placements` | a badge per app (`shared · requested`) |
| Access reviews | yes: `.../access-reviews` | no |
| Data: export, retention, legal hold | yes: `.../exports`, `.../retention` | no |
| Encryption keys: status, rotate, own key | yes: `.../keys` | no |
| Delete the organisation, restore it | yes: `DELETE /v1/tenants/{tid}`, `:restore` | no |
| Create another organisation | yes: `POST /v1/tenants` (any signed-in person) | only when the person has none |

There is no tenant command in the CLI.

## 3. Problems seen

1. **The consent rule cannot be used from either side.** An operator is told to "ask one of its owners to approve a
   support access request", but cannot make the request in the portal, and the owner has no screen to see or approve
   it. Nothing in `internal/store/support.go` or `internal/api/console.go` sends the owners a message, so a request
   waits unseen until it lapses after 24 hours.
2. **No tenant list.** The switcher is the only way to reach a tenant. It fetches every tenant in one call and shows
   them in a 288-pixel menu without search. Fine for 2 tenants, unusable for 200.
3. **An operator's Overview shows four dashes** (members, invitations, apps, workspaces) because those calls are
   refused. The member count and usage are available to operators from `/admin/v1/tenants` and `/entitlements`.
4. **A change to every tenant sits inside one tenant.** Role editing is on `/t/{tid}/roles`; an operator must open
   some tenant to edit an app's roles for all of them. The app's tab reads "(off)" because the tenant's app list was
   refused.
5. **The sidebar offers an operator ten pages, nine of which refuse.**
6. **A second organisation cannot be created.** Home redirects to an existing organisation before the button shows.
7. **Status is shown but cannot be acted on.** A suspended or pending-deletion tenant shows a yellow badge; no reason,
   no purge date, no restore.
8. **The route hint `PUT /admin/v1/apps/{slug}`** on the empty App access page is shown to tenant admins, who cannot
   call it.

## 4. Recommended design

### 4.1 One portal, a separate operator area

Add the operator pages to `web/portal` under `/portal/operator/...`. Do not build a second application.

- Same sign-in, API client, design system and embedded build; the server already refuses `/admin/v1` to anyone
  without the operator role, so the area is a view, not a security boundary.
- Load it as a lazy route chunk so tenant users do not download it (bundle budget 170 KB, doc 18).
- Doc 05 asks for a separate admin hostname, passkeys and a 15-minute idle limit for operators. That is a deployment
  and Keycloak matter and does not need a second front end; see decision D4.

### 4.2 Navigation

- The switcher gets a first entry **Installation**, shown only when `me.operator`. Below it are the operator's own
  organisations only. It no longer lists every tenant (`useTenants` stops calling `GET /v1/tenants`).
- In the operator area the sidebar is: Dashboard, Tenants, Users, Apps, Plans, Database servers, Billing, Keys,
  Audit, Readiness. A coloured strip across the top says "Installation" so the two areas cannot be confused.
- **Tenants** is a searchable, paged table: name, slug, status, plan, members, created. **New tenant** is its primary
  button.
- **Tenant detail** (`/operator/tenants/{tid}`) holds what operator scope allows: record, status with reason and
  purge date, plan and overrides with usage, placements, billing customer, support access, and the actions rename,
  suspend, resume, delete, restore, lift the IP allow-list.
- In a tenant, add one page **Settings** (owners and admins; owner-only parts marked): support access, security
  policy, plan and usage, delete organisation. Sidebar groups: People (Members, Invitations), Access (App access,
  Workspaces, Roles, Agents), Security (Single sign-on, Directory sync, Audit log, Settings).
- The switcher gets **Create organisation** at the bottom, subject to decision D2.

### 4.3 Operator access to tenant data

Keep the server rules exactly as they are (spec 02 §5.3, `tenantAccess` in `server.go:631`). The portal only makes
them usable:

1. Tenant detail shows the support access state: none, pending, active until a time, denied, expired, off.
2. **Request support access** asks for a reason and a duration up to 8 hours and calls
   `POST /admin/v1/tenants/{tid}/support-access`.
3. The tenant's owners get an email and see a banner on every page with **Approve** and **Deny**; Settings lists
   every request with who decided and how often it was used, and has **Revoke**.
4. While access is active, tenant detail has **Open organisation**, which goes to the existing `/t/{tid}` pages. They
   stay read-only (already the case: `permissions.ts`). The note at the top changes to "Support access until 14:30,
   read-only" with **End now**.
5. No operator page ever reads members, invitations, grants, workspaces or the tenant's audit log through an
   operator-scope route. Do not add such routes. No impersonation.

### 4.4 Creating a tenant

The operator's form: name, address name (slug, suggested from the name), kind, plan, owner's email. Today the API
takes only an existing user id, so add this (decision D3): the tenant is created with no member and an owner
invitation is sent to the email; the tenant shows "waiting for its owner" until accepted; the operator can resend or
change the address. The operator does not become a member.

### 4.5 Data services

Screens for database servers and placements, and any for Redis or Celery, depend on
[doc 24](24-data-service-tenancy.md). Until it is decided, show placements read-only and leave Database servers out.

## 5. Build plan

One item is one development session: one commit, portal tests in `src/pages/*.test.tsx`, one browser test in
`e2e/tests`, `docs/guide/portal.md` updated, `internal/portal/dist` rebuilt. Sizes: S about half a day, M about a day.
Items that touch the API also update `api/openapi.yaml` and spec 02.

### Phase 1: operator tenants and the consent flow (before 1.0)

| # | Item | Accepted when | Size |
|---|---|---|---|
| A1 | Operator area: `/operator` routes as a lazy chunk, sidebar, guard, **Installation** in the switcher, Dashboard from `/admin/v1/stats`. Switcher lists own organisations only. | operator sees Installation and the counts; an owner does not and gets Not found at `/portal/operator`; the main bundle does not grow by more than 3 KB | M |
| A2 | Tenants table: search, status filter, "load more" on `next_cursor`, link to detail. | with 60 seeded tenants, search by slug finds one; filter "suspended" shows only suspended; page two loads | M |
| A3 | API: create a tenant with `owner_email` (operators only): tenant without members plus an owner invitation. | Go tests: invitation sent; accepting makes the person owner; the operator is not a member; a second owner is not added to a tenant that has one (D8 of doc 22) | M |
| A4 | New tenant dialog (uses A3) and the "waiting for its owner" state with resend. | browser test: operator creates a tenant, the owner accepts from the email, signs in and sees the organisation | M |
| A5 | Tenant detail: record, usage against limits, placements (read-only), rename, suspend with reason, resume. | suspending shows the reason and a member's portal says the organisation is suspended; resume restores it | M |
| A6 | Tenant detail: delete with grace days and typed slug, purge date, restore. | deleted tenant shows the purge date; restore returns the earlier status | S |
| A7 | Plans page (list, create, edit limits) and plan with overrides on tenant detail. | setting `max_members` below usage is accepted and the next invitation accept answers `plan-limit`, shown in plain words | M |
| A8 | Support access, operator side: state, request, end, **Open organisation**, the timed read-only note. | request shows pending; after approval the Members page loads read-only with no buttons; **End now** closes it | M |
| A9 | Support access, tenant side: Settings page with the setting (owners), request list, approve, deny, revoke; banner while one is pending. API: email the owners on a request. | browser test of the whole loop with operator and owner; an admin sees the list but no buttons; with the setting off the operator's request is refused with the reason shown | M |
| A10 | Move role editing to Operator > Apps > app; the tenant Roles page becomes read-only for everyone. Remove the route hint from App access. | roles are edited without opening a tenant; tenant Roles shows no edit controls to an operator | S |

### Phase 2: tenant maintenance the API already has (before 1.0)

| # | Item | Accepted when | Size |
|---|---|---|---|
| B1 | Settings: security policy (second factor, session and idle time, allowed email domains, IP allow-list) and the SSO-only switch. Operator tenant detail: **Lift IP allow-list**. | an allow-list that leaves out the admin's own address is refused with the server's reason; SSO-only cannot be turned on without a connection | M |
| B2 | Members: deactivate, reactivate, sign out, reset second factor, list sessions. | a deactivated member is refused at next token refresh; the last owner cannot be deactivated | M |
| B3 | Settings: plan, limits and usage (read-only); delete organisation (owners, typed name) and the restore screen while deletion is pending. **Create organisation** in the switcher (D2). | a member of a pending-deletion tenant sees the purge date; an owner restores it | M |
| B4 | Audit log: export, and sinks (add, test result, pause, delete). | export downloads the filtered range; a sink with a bad URL shows its last error | M |

### Phase 3: the rest of the operator console

| # | Item | Accepted when | Size | Before 1.0? |
|---|---|---|---|---|
| C1 | Users: search, detail with tenants, deactivate, delete, revoke tokens. | a deactivated user cannot sign in to any tenant | M | yes: there is no other tool for it |
| C2 | Apps: list with tenants using each, register or update from a pasted manifest (shows what will change), secrets (shown once), webhooks with restart and test. | applying the same manifest twice reports no change | M, M | yes for manifest and secrets; webhooks after |
| C3 | Installation audit log with verification. | operator actions of phase 1 appear and the chain verifies | S | yes |
| C4 | Billing: customer link per tenant, dead letters with replay. | a dead letter replays and leaves the list | M | after |
| C5 | Keys: status, rewrap with progress. | rewrap reports counts; a second run reports none left | S | after |
| C6 | Readiness and evidence (what `matura check` prints). | score and gaps match the CLI | S | after |
| C7 | Database servers and placement actions. | defined by doc 24 | M | depends on doc 24 |

### Phase 4: tenant pages after 1.0

Access reviews; data export, retention and legal hold; encryption keys (own key stays preview, doc 22 D2); bulk
invitations; workspace archive; agent consents. One session each.

Total before 1.0: about 18 sessions (phase 1: 10, phase 2: 4, phase 3: 4).

Order: A1, A2, A5, A6, A8, A9 first (the only API change is the email in A9, and they close the consent gap), then A3, A4, A7, A10, then
phase 2, then C1 to C3.

**Status 2026-11-27:** everything planned before 1.0 is built and merged (A1 to A10, B1 to B4, C1 to C3, D2, D4, D9).

**Follow-up decisions, accepted by the owner on 2026-11-27** (to build before 1.0):

- F1: `maturad` refuses a client's service account that holds the operator role, unless a setting allows it.
- F2: `maturad` itself requires that an operator's request carries proof of a second factor.
- F3: applying an app manifest creates and updates the app's Keycloak client, as RL-1 and plan 06 promise.

F1 to F3 were built and merged on 2026-11-27.

## 6. Decisions for the owner

**Decided by the owner on 2026-11-26: every recommendation below is accepted.**

| # | Decision | Recommendation |
|---|---|---|
| D1 | Operator pages inside the portal, or a separate application? | Inside the portal, as a separate area (§4.1). One build, one sign-in, and the server already enforces who may call what. |
| D2 | May any signed-in person create an organisation? The API allows it today; the portal offers it only to someone with none. | Add a setting `MATURA_TENANT_SIGNUP` = `open` or `operators`. Keep `open` as the default (TN-1 says sign-up creates tenants) and show **Create organisation** only then. Choose `operators` for an installation where you onboard each customer yourself. |
| D3 | How does an operator-created tenant get its first owner? | By invitation to an email address (A3). The operator never joins the tenant and no account is added without the person accepting, in line with D1 and D8 of doc 22. |
| D4 | Operator sign-in hardening from doc 05: separate hostname, passkey, 15-minute idle limit. | For 1.0: require a second factor for the `matura-operator` role in the shipped realm and document an IP allow-list for `/admin/v1` and `/portal/operator` at the gateway. No separate hostname. Revisit after the penetration test (V7). |
| D5 | Should operators keep seeing every tenant in the switcher? | No. Tenants are reached from the Tenants table only; the switcher shows the operator's own memberships. |
| D6 | May an operator ever change data inside a tenant (for example to rescue a tenant whose only owner left)? | No new write access. Keep today's exceptions only: the tenant record, lifecycle, plan, and lifting the security policy. A lost owner is handled by reactivating them (doc 22 §10). |
| D7 | Email the tenant's owners when support access is requested? | Yes. Without it the default setting (`approval`) makes support access unusable in practice. |
| D8 | How much before 1.0? | Phases 1 and 2 and C1 to C3. Without phase 1 the product has no operator console although the specification promises one; without A9 the consent rule exists only in the API. |
| D9 | CLI commands for tenants and `matura app apply` (named in RL-1, not built)? | Build `matura app apply` (one small session), so that installations register apps from a script. No tenant commands for 1.0; the console and the API cover it. |
