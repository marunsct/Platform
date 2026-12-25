# Functional specification — identity, tenancy, users, roles and data placement

*The requirements of identity, tenancy, users, roles, data placement and app integration, with what 1.0 has of each:
**built**, **partly** (with what is missing) or **after 1.0**. How it works is in the
[technical specification](02-technical-specification.md). Audit, privacy, readiness, single sign-on, SCIM, agents and
billing are specified there too (§13 to §22); "M1" and "TS5" name milestones and sprints of
[the plan](../plan/20-end-to-end-delivery-plan.md).*

## 1. Purpose

Matura gives any app (DevFlow, AgentCanvas, or someone else's) sign-in, tenants, user management and role assignment,
and decides where each tenant's data lives, so the app does not build any of it. The app adds the Matura SDK, ships a
manifest, and keeps a small set of shared tables that Matura keeps current.

## 2. People

| Who | What they do |
|---|---|
| **End user** | signs up or is invited, signs in, switches between tenants and workspaces, manages their own profile and sessions |
| **Tenant owner / admin** | runs one customer account: invites and removes members, assigns roles per app and workspace, creates workspaces, sees which apps the tenant uses and where its data lives |
| **Operator** | runs the Matura installation: creates and suspends tenants, registers apps and database servers, sets plans and the data mode each plan requires |
| **App developer** | writes the app's manifest, integrates the SDK, runs the app's migrations |
| **The app** (machine) | verifies tokens, reads the principal, enforces roles, keeps contract tables in sync, runs migrations when a placement is ready |

## 3. Concepts

| Term | Meaning |
|---|---|
| Installation | one Matura deployment |
| Tenant | a customer account: `company`, `shared` (holds individuals) or `personal` |
| Workspace | a space inside a tenant where an app keeps data; every tenant has a default workspace |
| User | one person, one account across all tenants; credentials live in Keycloak |
| Membership | a user's place in a tenant, with a tenant role: `owner`, `admin`, `billing` or `member` |
| App | a registered application with a manifest: redirect URIs, roles, permissions, supported data modes |
| Role | an app-defined role (e.g. AgentCanvas `builder`) with a list of permissions |
| Role grant | a role given to a user (later also a group or service account) for one app, in one tenant, optionally narrowed to one workspace |
| Database server | a Postgres server registered with Matura so Matura can create databases and schemas on it |
| Placement | where one tenant's data lives for one app: mode (`shared`, `schema`, `database`) and manager (`app`, `platform`) |

## 4. Functional requirements

Requirement ids are stable; acceptance criteria are tested by the sprint named.

### 4.1 Sign-up and sign-in (ID)

| Id | Requirement | Acceptance | Sprint | Status |
|---|---|---|---|---|
| ID-1 | Users sign up with email and password and must verify the email before they can use any app | an unverified user is sent to the verify page; the link expires after 24 h | TS4 | built; a link in an email works for 5 minutes (the realm's setting) |
| ID-2 | Users sign in with email and password, Google or GitHub; a social login with a verified email that matches an existing account links to it after the user confirms | linking asks for the existing password once | TS4 | built |
| ID-3 | Forgotten password: reset link by email, single use, 30 min | old sessions are ended after a reset | TS4 | built; the link works for 5 minutes (the realm's setting) |
| ID-4 | On first sign-in without an invitation the user chooses: personal use (joins the shared tenant with a private workspace) or a new company tenant (becomes its owner) | both paths end in the app with a valid token | TS4 | partly: a person creates an organisation or joins one; a private workspace in a shared tenant for personal use is not offered |
| ID-5 | A user who belongs to several tenants picks one at sign-in (last used preselected) and can switch without signing in again | the new token carries the new tenant; the app shows that tenant's data only (technical specification §6) | TS5 | built |
| ID-6 | Signing out of one app ends the session for every app in the installation (single sign-out) | the other app's next request is refused within the token lifetime (5 min) | TS5 | built |
| ID-7 | Apps get a short-lived access token (5 min) and a rotating refresh token; tokens carry user, tenant, workspace, roles and a version (contract §2) | token under 2 KB | TS5 | built |
| ID-8 | Machine clients (an app's background workers) use client credentials and act on one tenant at a time | a worker token names its tenant and is refused for another tenant | TS7 | built |
| ID-9 | A signed-in user connects Google or GitHub to their account from the account page and disconnects it there. Disconnecting needs a sign-in from the last five minutes (and the second factor when the account has one) and is refused when it is the account's last way in. Every change, wherever made, is audited and mailed to the user | an old session is made to sign in again; an account made by Google with no password cannot disconnect it (409); a link made on Keycloak's page is audited when next seen | portals plan §3 | built |

### 4.2 Tenants and workspaces (TN)

| Id | Requirement | Acceptance | Sprint | Status |
|---|---|---|---|---|
| TN-1 | Operators and sign-up create tenants with a unique slug, name, kind and plan | duplicate slug refused with a clear error | TS2 | built |
| TN-2 | Every tenant gets a default workspace; admins can create, rename and archive more | an archived workspace is read-only in apps | TS2 / TS8 | built |
| TN-3 | Tenant states: `provisioning`, `active`, `suspended`, `pending_deletion`, `deleting`, `deleted`. Operators suspend (with a reason) and resume; a suspended tenant refuses sign-in and its API to everyone, owners included, except operators. Owners and operators delete a tenant: it is `pending_deletion` and restorable by an owner or operator for a grace period (default 30 days, configurable), then purged | tested per state: token refused, API 403 `tenant-suspended`, restore before the purge, purge after it | TS2 / TS10 | built |
| TN-4 | No user, admin or app can read or change another tenant's data through the API | the cross-tenant suite calls every route as tenant B with tenant A's ids and gets 404 | TS2 | built |
| TN-5 | Deleting a tenant asks every app with a placement to delete its data, and completes only when each app confirms or the operator overrides with a reason | the deletion record lists each app's confirmation | TS7b | built |
| TN-6 | Plans set limits (members, workspaces, which apps) and features; operators move a tenant to a plan and override single limits for it. Adding a member, accepting an invitation, creating a workspace and enabling an app over the limit are refused with `plan-limit` naming the limit; the tenant sees its plan, limits and usage | refused at the limit, also when requests race; an override lifts it | TS10 / TS18 | built |

### 4.3 Users and members (UM)

| Id | Requirement | Acceptance | Sprint | Status |
|---|---|---|---|---|
| UM-1 | Tenant admins invite people by email with tenant role and app roles; delivery by set-password link (default) or temporary password with expiry, optionally to another address | invited user lands in the tenant with the chosen roles | TS6 | built |
| UM-2 | Invitations can be resent, revoked and expire (default 7 days) | an expired link shows "ask your admin for a new invitation" | TS6 | built |
| UM-3 | Admins list, search and filter members; change tenant role; deactivate (keeps history, blocks access) and remove (ends membership) | a removed member's next token refresh fails and apps receive `membership.removed` | TS2 / TS8 | built |
| UM-4 | A tenant always has at least one owner; the last owner cannot leave or be demoted | refused with an explanation | TS2 | built |
| UM-5 | Users edit their name, avatar and locale; email changes need verification | apps receive `user.updated` | TS8 | partly: name and password on the sign-in server's account page; no avatar |
| UM-6 | Operators deactivate or delete a user across the installation; deletion removes the profile from every app's contract tables | each app confirms; creators of records show as "deleted user" | TS7c | built |
| UM-6a | Deleting a user erases what apps hold about them, by each app's data map, in every organisation they belonged to: rows that are theirs alone are deleted, rows others use forget them; other people's and other organisations' rows are untouched; a report per app is kept with the erasure; free text that mentions the person is not found | operators see per app `erased`, `notified`, `claimed` or held with a reason; reports and logs name the person by pseudonym only | W11 | built |

### 4.4 Apps and roles (RL)

| Id | Requirement | Acceptance | Sprint | Status |
|---|---|---|---|---|
| RL-1 | Operators register an app from its manifest (`matura app apply`), which creates its OIDC client, its permission catalogue, its starter roles, its default role and its data-mode settings | applying the same manifest twice changes nothing | TS2 / TS5 | built |
| RL-2 | Tenants enable or disable apps; a disabled app refuses the tenant's users | token request for a disabled app fails | TS2 | built |
| RL-3 | Admins grant app roles to members for the whole tenant or one workspace; a member can hold several roles | grants appear in the next token and in the app's contract tables | TS2 / TS7c | built |
| RL-4 | Nothing is granted by default: a new member gets the app roles and role collections their invitation or sign-up link names, the collections marked "everyone who joins" and their directory groups' roles, and nothing else. The manifest's default role is the role suggested where an admin picks one; it goes to everyone who joins, or every member, only when an owner or admin chooses so on enabling the app | a member invited with nothing has a token without roles and sees no app; pending invitations from before the change keep the default roles they promised | TS6 | built |
| RL-5 | Only the tenant role `owner` implies an app's role, the manifest's `owner_role`, without a grant; admins hold the roles they are given. This holds for a new tenant from the moment it exists. Each tenant made before the rule changes once (after migration 0073): its admins' implicit roles become grants first, nothing is revoked, and its owners are told and can review what the earlier rules gave | AgentCanvas owners are `admin`; an admin promoted after the change holds nothing until given it; the change run twice changes nothing | TS2 | built |
| RL-6 | Apps check permissions, not role names: the token's `perms` claim, or the SDK's `require_permission("workflow.write")`; role names are for people | example app uses permissions only | TS5 / TS7 | built |
| RL-7 | Custom roles per tenant (a new name with a subset of the app's permissions) | M2 | TS8 | after 1.0: operators edit an app's roles for every tenant |
| RL-8 | Operators create, rename, edit and delete an app's roles in Matura, picking permissions from the app's catalogue; no app release is needed | a new role is grantable at once; a permission outside the catalogue is refused | TS2 | built |
| RL-9 | Role changes reach apps without a release: `app.role.*` events update `matura_app_role`, and the next token carries the new `perms` | DevFlow honours an edited role within one token lifetime (5 min) | TS5 / TS7c | built |
| RL-10 | Re-applying a manifest never overwrites a role created or edited in Matura, and refuses to drop a permission a role still uses | tested | TS2 | built |
| RL-11 | A role that someone holds, or that is the app's default role, cannot be deleted | refused with the reason | TS2 | built |
| RL-12 | Owners and admins make role collections: roles of any enabled apps, each for the whole tenant or one workspace; at most 100 per tenant and 50 roles each | a role of an app that is not enabled, a foreign workspace or a 101st collection is refused | portals plan §2 | built |
| RL-13 | A collection is given to members, directory groups, invitations, sign-up links, or everyone who joins. Giving it makes ordinary grants, which tokens, events, the change feed and the contract tables show like any other; changing or taking it changes them for everyone who holds it | two tiles after a collection with roles in two apps is given; removing a role removes that grant for everyone | portals plan §2 | built |
| RL-14 | A grant a collection made cannot be revoked by hand (409 naming the collection); it goes when no collection of the person wants it. A change reaching more than 1,000 people, or 5,000 roles in all, is applied in the background, the collection showing `applying` | 1,500 people: 202, then every grant in place | portals plan §2 | built |
| RL-15 | A sign-up link cannot give a collection that holds an app's owner role or a role with every permission, and such a role cannot be added to a collection a working link gives | refused with the reason | portals plan §2 | built |

### 4.5 Data placement (DP)

| Id | Requirement | Acceptance | Sprint | Status |
|---|---|---|---|---|
| DP-1 | Each app declares in its manifest which modes it supports (`shared`, `schema`, `database`), which managers (`app`, `platform`) and its default | an app that only supports `shared` cannot be given a `database` placement | TS7b | built |
| DP-2 | Operators register database servers (host, port, admin credentials, region, labels, `dedicated` flag); credentials are stored encrypted and never shown again | a credential read returns only a fingerprint | TS7b | built |
| DP-3 | Plans map to a required or default mode; a tenant's placement for an app is created when the tenant enables the app | an enterprise tenant enabling DevFlow gets a `database` placement | TS7b | built |
| DP-4 | With `manager: platform` Matura creates the storage: shared database once per app and server, a schema per tenant, or a database per tenant, each with its own login role that cannot bypass row-level security | verified by connecting as each role | TS7b | built |
| DP-5 | After creating storage Matura tells the app (event `placement.provisioned`); the app runs its migrations and reports `ready`; until then the app's requests for that tenant get "tenant is being set up". Where the app keeps its data in shared tables and the manifest does not say `ready: app`, there is nothing to prepare per organisation and Matura marks the storage ready itself | tested end to end | TS7b | built |
| DP-6 | With `manager: app` the app creates storage itself and registers the placement (mode and a location label, no credentials) | the operator console shows the placement | TS7b | built |
| DP-7 | The SDK gives the app a database session already routed and scoped to the request's tenant in every mode | the same handler code passes the cross-tenant suite in all three modes | TS7b | built |
| DP-8 | Moving a tenant between modes is an operator action: copy, verify row counts and checksums, switch, keep the old copy read-only for 7 days | M5 (needs workflow engine) | TS19 | after 1.0: a placement's mode is fixed when the app is enabled |
| DP-9 | Placement credentials rotate (default every 30 days) without downtime: the password changes in place, open sessions go on and the SDKs fetch the new one when a login is refused; later, a role per request (OpenBao) | M5 | TS17 | built; a role per request is after 1.0 |

### 4.6 Passing user information to apps (SY)

| Id | Requirement | Acceptance | Sprint | Status |
|---|---|---|---|---|
| SY-1 | Every app keeps the same contract tables (contract §3), created by one SDK migration | DevFlow and AgentCanvas have identical `matura_*` tables | TS7c | built |
| SY-2 | The SDK fills the tables from the token on each request when a row is missing or older than the token's version | first request by a new member creates their rows | TS7c | built |
| SY-3 | Matura sends signed events for every change to tenants, workspaces, users, memberships, grants and placements | signature verified; replay refused after 5 min | TS7c | built |
| SY-4 | Apps can read a change feed from a cursor to catch up after downtime, and a full snapshot to bootstrap | an app offline for a day catches up in one run | TS7c | built |
| SY-5 | Applying the same change twice, or an older change after a newer one, does nothing | property test with shuffled events | TS7c | built |

### 4.7 Any language or framework (IN)

| Id | Requirement | Acceptance | Sprint | Status |
|---|---|---|---|---|
| IN-1 | An app integrates without any Matura SDK using standard OIDC, JWT, SQL, HTTPS and CloudEvents (contract §10) | a Node and a Java sample app reach level 2 with libraries only | TS7e | partly: the contract, vectors and recipes are built; the Node and Java sample apps are not |
| IN-2 | Matura publishes the contract as versioned artifacts: OpenAPI file, contract SQL for Postgres, MySQL, SQL Server and SQLite, token and event test vectors | the files exist per contract version and CI checks them against the server | TS7e | built |
| IN-3 | A conformance kit checks any running app from outside for token checks, permission checks, tenant isolation and event handling | the kit passes for DevFlow and the sample apps and fails for a deliberately leaky app | TS7e | built |
| IN-4 | Apps that cannot change their code use `matura-gateway`, which signs users in and forwards identity headers | a sample app with no auth code gets sign-in and tenants through the gateway | M3 | after 1.0: there is no `matura-gateway` |
| IN-5 | Official SDKs for Python, TypeScript and Go, then Java and .NET | each SDK passes the conformance kit | TS7, TS7e | partly: Python, TypeScript and Go are built; Java and .NET are after 1.0 |
| IN-6 | For an app that keeps all organisations in one Postgres database and declared a data map, Matura checks daily, read only, that the database keeps organisations apart (tables covered, row-level security enabled and forced, the runtime login unable to bypass it, one organisation's session seeing none of another's rows), reports what was and was not shown, and alerts when a check fails | a database with a table the map lacks, security not forced, an owner or `BYPASSRLS` runtime login, or a policy that ignores its setting fails the check; the right one passes; the report holds no row | V4, V5 | built |
| IN-7 | An app's manifest can declare how it joins Matura (`integration.profile`: gateway, oidc, directory, placement) and its webhook address (`events.webhook_url`). Matura shows the profile and what it guarantees to operators and to organisation admins, with "protected at the door only" where that is all it guarantees, and never lets it raise the isolation level; applying the manifest makes the webhook endpoint and tells its secret once | a manifest with a profile shows it on the app's pages and in the conformance report; one with an unknown profile or an `http://` address is refused (422); applying makes one endpoint, again changes nothing, a new address changes it, a removed address deletes nothing; the secret is in the first answer only | P2, P3 | built, except the profile `gateway`: a new manifest that says it is refused (422) |

### 4.8 Consoles (CO)

| Id | Requirement | Sprint | Status |
|---|---|---|---|
| CO-1 | Customer admin portal: members, invitations, roles per app, workspaces, enabled apps, data placements (read-only), audit of membership changes | TS8 | built |
| CO-2 | Operator console: tenants, users, apps and their roles (create, edit, delete; RL-8), database servers, plans and modes, placements and their state | TS10 | built |
| OP-1 | Operators list tenants with search, status filter, member counts and pages, and see installation counts (tenants and users by status, apps and how many tenants use each) | TS10 | built |
| OP-2 | Operators see a tenant's record, placements and entitlements, but not its members, workspaces, grants or invitations, unless they hold support access | TS10 | built |
| OP-3 | Support access: an operator asks for read-only access to one tenant for at most 8 hours with a reason; an owner approves or denies it (or the tenant allows access without approval, or turns requests off); owners can revoke it and the operator can end it; it expires by itself; the tenant sees every request, decision and use. No token impersonation | TS10 | built |
| CO-3 | Account page for every user: profile, tenants, sessions, sign-out everywhere | TS8 | built |
| CO-4 | Embeddable React components for apps that prefer their own pages: tenant switcher, members table, invite dialog | TS7 / TS8 | after 1.0 |
| CO-5 | Each tenant has a portal for its members at `/portal/o/<slug>`: the apps they may open, under the tenant's logo, accent colour, welcome line and support link, with no admin navigation. Members land there after sign-in; owners and admins land on the tenant's home. Before sign-in nothing about a tenant is shown, and a non-member gets the same answer as for an unknown name | portals plan §1 | built |
| CO-6 | A tenant's owners may connect a portal of their own: Matura makes it an OIDC client bound to that tenant, whose tokens exist only for the tenant's active members and work only on the read-only Portal API ([04](04-portal-api.md)); members are sent there once an owner turns that on. Operators can forbid it (setting, plan) or turn off one tenant's | portals plan §1 | built |

## 5. Main journeys

1. **Company sign-up**: visit DevFlow → "Sign up" (Keycloak page) → verify email → "Create a company" (name, slug) →
   tenant created, user is owner, DevFlow enabled with the plan's default mode → placement provisioned → DevFlow
   migrates the new tenant's storage → user lands in DevFlow as `admin`.
2. **Invite a colleague**: admin opens Members → invite `ana@acme.com` as `member` with DevFlow `operator` → Ana gets
   the email, sets a password → signs in → DevFlow receives `membership.added` before or with her first request.
3. **Switch tenant**: user in Acme and Globex picks Globex in the tenant switcher → new token for Globex → DevFlow's
   SDK routes the session to Globex's placement → only Globex data is visible.
4. **Remove a member**: admin removes Ana → refresh token family revoked → `membership.removed` → DevFlow marks her
   membership removed; her old records still show her name.
5. **Enterprise tenant with its own database**: operator puts Globex on the Enterprise plan (mode `database`) →
   Globex enables AgentCanvas → Matura creates `agentcanvas_globex` on a dedicated server and a login role → event to
   AgentCanvas → AgentCanvas runs migrations on that database → reports ready.
6. **App manages its own storage**: an app that keeps its own per-tenant databases creates one on `tenant.created`,
   then calls `PUT /v1/apps/{app}/placements/{tenant}` with `manager: app, mode: database, location: "eu-db-3"`.
7. **Delete a tenant**: owner deletes Acme → 30-day grace (apps see it as suspended; an owner can restore it) →
   `tenant.deleting` to each app → each app deletes Acme's
   data (drop schema or database, or delete rows) and confirms → Matura drops platform-managed storage, purges its
   own rows, records the confirmations.

## 6. Non-functional requirements

| Area | Requirement |
|---|---|
| Availability | apps keep serving signed-in users when Matura is down (tokens verified locally, contract tables local) |
| Latency | targets, not measured under load: SDK token check p99 under 1 ms, `maturad` reads p99 under 50 ms ([sizing](../guide/sizing.md)) |
| Isolation | database-enforced in every mode: RLS in `shared`, separate schemas and roles in `schema` (rows and objects only: notifications, advisory locks, table names and sizes are not separated there), separate databases and roles in `database` |
| Security | no custom crypto or password storage (Keycloak); OWASP ASVS level 2 for `maturad`; secrets encrypted at rest |
| Portability | everything speaks OIDC, JWT, SQL, HTTPS and CloudEvents, so apps in any language integrate (ADR 0009); an app can leave Matura by pointing at another OIDC provider and keeping its tables |
| Licence | OSI-approved components only (ADR 0002) |
| Accessibility | consoles meet WCAG 2.2 AA (doc 18) |

## 7. Out of scope

Hosting apps, taking payments and issuing invoices (Matura exports usage to a billing provider), backing up apps' own
databases, and running the database and cache servers that apps use. What is wanted later is in
[plan 22, "Not in 1.0"](../plan/22-launch-readiness-plan.md#not-in-10).
