# App integration contract — how user information reaches an app

*Contract `matura.contract.v1`, as built in 1.0; what is marked **planned** is not. Every app on Matura follows it.
Decisions: [ADR 0006](../adr/0006-data-placement-modes.md), [ADR 0007](../adr/0007-app-contract-tables.md).*

## 1. Overview

User information reaches an app through three channels, and lands in the same tables in every app:

```
              ┌─────────── Matura ────────────┐
              │  Keycloak        maturad      │
              │  (tokens)     (outbox, feed)  │
              └───┬──────────────┬───────┬────┘
   1. token on    │   2. signed  │       │ 3. change feed
   every request  │   events     │       │    (pull from cursor)
                  ▼              ▼       ▼
              ┌────────────── the app ──────────────┐
              │ Matura SDK                           │
              │  verify → Principal → upsert ──┐     │
              │  event receiver ───────────────┼──► matura_* contract tables
              │  feed reader (start-up, hourly)┘     │      ▲
              │                                      │      │ foreign keys
              │  app code ──► its own tables (tenant_id, workspace_id, created_by)
              └──────────────────────────────────────┘
```

| Channel | Carries | When | Why |
|---|---|---|---|
| Access token | the caller: user, tenant, workspace, roles, versions | every request | authorisation without calling Matura |
| Events (webhook, later NATS) | every change to tenants, workspaces, users, memberships, grants, placements | within seconds of the change | the app learns about people who are not signed in, and about removals |
| Change feed | the same changes, from a cursor; or a full snapshot, a page at a time | start-up, hourly, after errors | brings what an event missed (what a snapshot cannot carry as rows is repaired after it, §7) |

All three write through one SDK function, `apply(change)`, which keeps a row only if its `version` is newer than
the stored one. Order and duplicates therefore do not matter.

## 2. The access token

Issued by Keycloak with the Matura mapper (TS5). JWT, ES256 or RS256, 5-minute lifetime, under 2 KB.

| Claim | Type | Meaning |
|---|---|---|
| `typ` | string | `Bearer`: this is an access token (§2.1) |
| `iss` | string | `https://<matura-host>/realms/matura` |
| `aud` | string, or string[] | the app's client id, e.g. `devflow`. An array that contains it when the manifest sets `auth.delegation`: the agents that may exchange the token are named beside it ([agents guide §3](../guide/agents.md#3-acting-for-a-person-delegation-rfc-8693)). Check that your client id is in it |
| `sub` | uuid | Matura user id (same as the Keycloak user id) |
| `email`, `email_verified`, `name`, `locale` | | profile basics |
| `tid` | uuid | tenant the token is for (absent only before the user has any tenant) |
| `tenant` | string | tenant slug, for URLs and logs |
| `wid` | uuid | current workspace, when the app is workspace-scoped |
| `troles` | string[] | tenant role, e.g. `["admin"]` |
| `roles` | string[] | this app's roles in this tenant and workspace, e.g. `["operator"]` |
| `perms` | string[] | the permissions those roles give in this app, expanded by Matura, e.g. `["run.read","run.start"]`; `["*"]` for full access |
| `perms_ref` | string | instead of `perms` when they would exceed 40 entries: read them from `matura_app_role` for `roles` |
| *(your name)* | string[] | only if the manifest sets `auth.claims.roles` or `auth.claims.permissions`: the same roles, or the same permissions, under that name. The permissions list is then always whole (no `perms_ref`), and the manifest is refused if its names would not keep the token near 2 KB. The name may not be one of this table's claims or a registered, OpenID or Keycloak claim |
| `ver` | object | `{"u": 12, "m": 40, "t": 7}`: versions of the user, membership and tenant rows that produced the token |
| `pmode` | string | placement mode for this app and tenant: `shared`, `schema` or `database` (routing hint; the SDK still checks its placement cache) |
| `acr`, `amr` | | `acr` `"2"`: the session includes a second factor; `"1"` or `"0"`: it does not. To require one, send `acr_values=2` in the authorisation request and check the claim (§2.3). Matura's realm issues no `amr` |
| `sid` | string | session id, for back-channel logout: with `auth.backchannel_logout_uri` in the manifest Keycloak POSTs a logout token (`typ` `Logout`, `events` with `http://schemas.openid.net/event/backchannel-logout`, no `nonce`, `sid` and/or `sub`) to that address when the session ends; end the sessions with that `sid`. It is not an access token and §2.1 refuses it |
| `kind` | string | what `sub` is: `human`, `service` (a tenant service account) or `agent` (an AI agent); absent in tokens from before TS15, which count as `human` (or `service` when they have `client_id` and no `email`) |
| `act` | object | delegated tokens only: `{"sub": <agent id>, "kind": "agent", "client_id": "agent-…"}`, the agent acting for `sub` (RFC 8693 §4.1); `perms` are then only those both the person and the agent have. `kind` `client`: an outside program the person connected ([MCP clients](../guide/mcp-clients.md)), whose `client_id` is an `https://` address; `roles` and `troles` are then empty and `perms` what the person allowed it |
| `azp`, `client_id` | | the client the token was issued to: for an agent's own token `sub` is the agent; for a delegated token `azp` is the agent's client |

An agent's tokens (TS15, technical specification §20) have the app's client id in `aud` like any other. An app
treats them like a person's: check `perms`. It should record `kind` and, for a delegated token, `act.sub` with `sub`
in its own audit trail, so "the agent did this for Ana" stays visible. Agents appear in `matura_user` with their
`kind`, and in `matura_membership` and `matura_role_grant` like people.

Roles are defined and edited in Matura (ADR 0008), so the app does not know which permissions a role gives:
Matura expands them into `perms`. An app checks `perms` and never needs role names, which is what makes a check
possible in any language with only a JWT library (ADR 0009).

**Who holds which role.** Access to an app is only through roles. The manifest's `owner_role` is the role a tenant's
**owners** hold without a grant; nobody else holds a role they were not given, tenant admins included. The
manifest's `default_role` is the role Matura suggests where an admin picks one; it is **not** granted by itself, to
new members or anyone. Every other role in `roles` comes from a grant (`matura_role_grant`), whether an admin made it
by hand or a role collection, an invitation, a sign-up link or a directory group did; the token and the tables cannot
tell these apart. So a member of a tenant that enabled the app may get a token with empty `roles` and `perms`: the
app answers such a person as having no access (and says whom to ask), and must not assume every member can at least
read.

Example:

```json
{
  "typ": "Bearer", "iss": "https://id.example.com/realms/matura", "aud": "devflow",
  "sub": "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d11", "email": "ana@acme.com", "email_verified": true,
  "name": "Ana Silva", "tid": "0192b7a4-6000-7000-8000-00000000acme", "tenant": "acme",
  "wid": "0192b7a4-6001-7000-8000-0000000000w1", "troles": ["member"], "roles": ["operator"], "perms": ["run.read", "run.start"],
  "ver": {"u": 12, "m": 40, "t": 7}, "pmode": "shared", "acr": "1", "sid": "f3a…", "exp": 1792140300
}
```

### 2.1 Which tokens an app accepts

An app accepts **access tokens only**. The realm signs ID tokens and logout tokens with the same keys, and an ID token
names the app's client id as its audience, so signature, issuer, audience and expiry do not tell them apart. After
those checks, refuse a token (401) when any of these holds:

1. the JWT header has a `typ` other than `JWT`, `at+jwt` or `application/at+jwt` (case ignored); a logout token's is
   `logout+jwt`;
2. the payload has a `typ` claim other than `Bearer`; Keycloak sets `ID`, `Refresh`, `Offline` or `Logout` on its
   other tokens, and `DPoP` on a token that is only valid with a proof;
3. the payload has no `typ` claim and has `nonce`, `at_hash` or `c_hash` (ID tokens) or `events` (logout tokens).

A token without a `typ` claim and without those claims is accepted: Matura's own tokens always carry `Bearer`
(people, service accounts, agents' own tokens and delegated tokens alike), but test issuers may omit it. Do not sign
users in to your API with an ID token; send the access token. `azp` is not checked: an agent's token and a delegated
token have the agent's client there.

Keys: cache the realm's JWKS (the SDKs: 5 minutes). Refetch for an unknown `kid`, but ask the endpoint at most once
every 10 seconds, whether the last attempt worked or not, give each fetch a timeout (10 seconds), and keep the last
good keys while the endpoint is unreachable.

### 2.2 Token lifetime and revocation

- **Lifetime ceiling: 5 minutes.** Matura's realm issues access tokens that live at most 300 seconds. Do not raise
  it, in the realm or on a client: it is how long a token stays usable in a process that missed a revocation. The
  SDKs check `exp` (30 seconds of leeway) and do not enforce the ceiling themselves.
- **Revocation is per process and fail-open.** Each process of an app holds its own set of recent revocations (§6) and
  accepts a token no revocation in that set covers. A process that never heard of a revocation, because a webhook
  went to another replica, delivery or a load failed, or it has just started, accepts the token until it expires: at
  most 5 minutes plus leeway after it was issued. Verification does not call Matura and keeps working when Matura is
  down.
- **What a revocation covers:** tokens issued up to 5 seconds after its `not_before`, as Keycloak's clock may be ahead of
  the database's. A verifier with a revocation set refuses a token without `iat`. Keep a revocation as long as the list's
  `window_seconds` says, 15 minutes at least.
- **To hear of revocations in every process:** load the set at start and poll it
  (`GET /v1/apps/{app}/revocations`, every 5 seconds by default: `Poll` in Go, `poll` in TypeScript and Python).
  Webhooks and the change feed also carry them, but each delivery reaches only the process that receives or reads it.
  An app that runs one process may rely on those alone.
- An action that must not run on a revoked token even for those minutes needs its own check against Matura; the token
  alone cannot give it.

### 2.3 Step-up authentication

For a sensitive action, check that the token has `acr` `"2"` (the SDKs' `mfa`). When it does not, send the user to the
authorisation endpoint again with `acr_values=2`, adding
`claims={"id_token":{"acr":{"essential":true,"values":["2"]}}}` if a weaker answer should be an error. A signed-in
user is asked only for their second factor and enrols one first if they have none. Check the claim of the new token:
anyone can remove a parameter from a request. A password grant whose one-time code was checked has `acr` `"2"` too;
a token exchange has `"1"` whatever the exchanged token said. A sign-in through a company's own identity provider has `acr` `"1"`,
whatever that provider asked for, until a step-up. `acr` says that the session used a second factor, not how recently;
use `max_age` for a fresh sign-in.

An organisation whose security policy requires a second factor gives no token to a sign-in without one, unless it was
through that organisation's own identity provider: the token request answers `access_denied` with
`error_description` `mfa_required` (after a switch, a join, or the policy being turned on). Redirect with
`acr_values=2&matura_tenant=<slug>`.

### 2.4 Choosing and switching the tenant

A token is for one tenant, `tid`. The app takes the tenant from the verified token, never from a header, body or URL:
an address that names another tenant than the token means "switch", not "trust". Details: technical specification §6.

| The app wants | It sends |
|---|---|
| Nothing at all: the portal's tile settles it | Nothing: a person who opened the app from an organisation's tile signs in to that organisation, without a page (the launch address, below) |
| A choice after sign-in | Nothing: a person in several organisations who has not chosen in this sign-in session, and did not come from a tile, is shown Matura's page |
| A "Switch organisation" button | An authorisation request with `matura_tenant=@choose` |
| A given organisation (a link by address name, home-realm discovery) | An authorisation request with `matura_tenant=<slug or id>`; no page while the session lasts |
| Its own switcher, without a redirect | A refresh with the form parameter `matura_tenant=<slug or id>` (a code exchange takes it too) |
| The one used last, never a page (it draws its own chooser) | `matura_tenant=@last` in the authorisation request |
| No page at all | `prompt=none`; with `@choose` and a page to show, the answer is `interaction_required` |

**The launch address.** The tile of a tenant's portal opens Matura's `/v1/launch` with a ticket first. Matura records
the tenant for the person's sign-in session and the app (12 hours; a later launch replaces it) and sends the browser on
to the manifest's `launch.url`, with `{tenant}`, `{tenant_id}` and `{workspace_id}` filled in. At the app's next
authorisation request that names no organisation, Matura's chooser uses the recorded tenant without a page, also with
`prompt=none`; `matura_tenant=<slug>` or `@last` in the request still wins, and `@choose` still shows the page. The
record is never read when a token is refreshed: a running app is never moved to another organisation without a new
sign-in. What `launch.url` should be:

| `launch.url` | What happens |
|---|---|
| The app's "start sign-in" address, such as `https://x.example/oauth2/authorization/matura` (OpenID Connect's [initiating login from a third party](https://openid.net/specs/openid-connect-core-1_0.html#ThirdPartyInitiatedLogin)) | **Recommended for a standard OIDC app** (`integration.profile: oidc`). Every launch is a new authorisation request, signed in or not, so the app always opens in the launched organisation. Applying a manifest warns when an `oidc` app's address is a bare home page |
| A plain page, such as `https://x.example/` | Works when the app is not signed in. An app already signed in to another organisation stays there until it signs in again |
| An address with `{tenant}` or `{tenant_id}` | The app reads the organisation the address names (an address name, `[a-z0-9-]{1,63}`, or a UUID; nothing else) and, unless its current token is already for that tenant, starts a sign-in with `matura_tenant=<it>`, also when it holds a session for another tenant: the address means "switch". Once the token is for that tenant it drops the parameter from the address. After one refused attempt it stops and shows the refusal, so that a refusal cannot send the browser round in a circle |

A link to the app's plain address, or to `launch.url`, moves nothing: only a tile clicked by the signed-in person
records a tenant, and only for their own sign-in session. Opening the app by a bookmark shows the page, or the
session's earlier choice, as before.

**Several tabs.** The organisation named at sign-in belongs to the sign-in session and client, so another tab can
change it. An app without Matura code is open in one organisation per browser at a time: after a launch for another
organisation and a new sign-in, every tab of the app is in that organisation, and a form left open for the first is
sent in the second's session. An app that can be open in several tabs sends `matura_tenant` with every refresh and
compares `tid` afterwards.

**Refusals** are `error=access_denied` with the code as `error_description`; after a refused switch by refresh, the
old tokens keep working.

| Code | What the app does |
|---|---|
| `mfa_required` | Redirect with `acr_values=2&matura_tenant=<slug>` |
| `session_expired` | The session has ended: sign in again with `matura_tenant=<slug>` |
| `not_a_member`, `tenant_suspended`, `tenant_pending_deletion`, `app_not_enabled` | Let the person choose another (`matura_tenant=@choose`) |

A person with no organisation gets a token without `tid`; send them to Matura's `/portal/`, where they create one or
wait for an invitation.

**Listing the user's organisations.** From its backend, an app may call `GET /v1/me/tenants` on Matura with the
**user's access token it received** (`Authorization: Bearer …`), not with its client secret. It is the only Matura
route that takes an app's token; every other one answers 401, so such a token can change nothing. The answer is about
the token's app: `{"items": [{id, slug, name, status, tenant_role, last_used, app_enabled, selectable, reason,
requires_mfa}]}` and no other field of an organisation, the one used last first when it can be chosen, then the other selectable ones, then the rest.
`reason` is `suspended`, `pending_deletion`, `app_not_enabled` or `inactive`. `?q=` filters by name or slug. An
agent's token lists its own organisation only. The list informs a chooser; every token is still checked. The SDKs call
it `MyTenants` (Go), `my_tenants` (Python) and `myTenants` (TypeScript).

## 3. Contract tables

The tables are `matura.contract.v1`. Each SDK creates them (Python `Contract.create` / `create_sync`, which the
migration helper calls; Go `maturapg.Contract.Create`; TypeScript `ddl`), and the same SQL ships as files in `docs/contract/sql/`
for other migration tools; an Alembic operation and Prisma and Goose files are **planned**. Only the SDK writes to
them; the app reads and references them.

Where they live:

| Mode | Contract tables are in | Holding |
|---|---|---|
| `shared` | the app's shared database, schema `public` (or the app's schema) | rows of every tenant; RLS on each table |
| `schema` | each tenant's schema | that tenant's rows only, plus the users who are its members |
| `database` | each tenant's database | that tenant's rows only, plus the users who are its members |

Identical DDL in every mode; only the RLS policies are skipped where the schema or database already isolates.

```sql
-- matura.contract.v1  (PostgreSQL 14+)

CREATE TABLE matura_tenant (
    id           uuid PRIMARY KEY,                 -- token claim tid
    slug         text NOT NULL UNIQUE,
    name         text NOT NULL,
    kind         text NOT NULL CHECK (kind IN ('company','shared','personal')),
    status       text NOT NULL CHECK (status IN ('provisioning','active','suspended','deleting','deleted')),
    plan         text,
    data_mode    text NOT NULL CHECK (data_mode IN ('shared','schema','database')),  -- this app's placement mode
    version      bigint NOT NULL,
    updated_at   timestamptz NOT NULL,
    placement_version bigint NOT NULL DEFAULT 0   -- version of the placement change data_mode came from; 0 = none yet
);

CREATE TABLE matura_workspace (
    id           uuid PRIMARY KEY,                 -- token claim wid
    tenant_id    uuid NOT NULL REFERENCES matura_tenant(id),
    name         text NOT NULL,
    status       text NOT NULL CHECK (status IN ('active','archived','deleted')),
    is_default   boolean NOT NULL DEFAULT false,
    version      bigint NOT NULL,
    updated_at   timestamptz NOT NULL,
    UNIQUE (tenant_id, id)                         -- target for composite foreign keys
);

CREATE TABLE matura_user (
    id             uuid PRIMARY KEY,               -- token claim sub
    email          text,                           -- NULL after deletion
    email_verified boolean NOT NULL DEFAULT false,
    display_name   text,
    avatar_url     text,
    locale         text,
    kind           text NOT NULL DEFAULT 'human' CHECK (kind IN ('human','service','agent')),
    status         text NOT NULL CHECK (status IN ('active','deactivated','deleted')),
    version        bigint NOT NULL,
    updated_at     timestamptz NOT NULL
);

CREATE TABLE matura_membership (
    tenant_id    uuid NOT NULL REFERENCES matura_tenant(id),
    user_id      uuid NOT NULL REFERENCES matura_user(id),
    tenant_role  text NOT NULL CHECK (tenant_role IN ('owner','admin','billing','member')),
    status       text NOT NULL CHECK (status IN ('active','deactivated','removed')),
    joined_at    timestamptz NOT NULL,
    version      bigint NOT NULL,
    updated_at   timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, user_id)
);

CREATE TABLE matura_role_grant (
    id           uuid PRIMARY KEY,
    tenant_id    uuid NOT NULL REFERENCES matura_tenant(id),
    workspace_id uuid,                             -- NULL = whole tenant
    subject_type text NOT NULL CHECK (subject_type IN ('user','group','service_account')),
    subject_id   uuid NOT NULL,
    role         text NOT NULL,                    -- one of this app's roles (matura_app_role.name)
    status       text NOT NULL CHECK (status IN ('active','revoked')),
    version      bigint NOT NULL,
    updated_at   timestamptz NOT NULL,
    FOREIGN KEY (tenant_id, workspace_id) REFERENCES matura_workspace(tenant_id, id)
);
CREATE INDEX matura_role_grant_subject ON matura_role_grant (tenant_id, subject_id) WHERE status = 'active';

CREATE TABLE matura_app_role (                     -- this app's roles as defined in Matura (not tenant-owned)
    name         text PRIMARY KEY,
    description  text,
    permissions  text[] NOT NULL,                  -- from the app's permission catalogue, or '{*}'
    is_default   boolean NOT NULL DEFAULT false,
    status       text NOT NULL CHECK (status IN ('active','deleted')),
    version      bigint NOT NULL,
    updated_at   timestamptz NOT NULL
);

-- bookkeeping
CREATE TABLE matura_sync_cursor (
    stream       text PRIMARY KEY,                 -- 'changes': this database's or schema's place in the feed;
                                                    -- 'copy:<tenant>': where that tenant's full copy was made (§7);
                                                    -- 'blocked:<tenant>': where a tenant waits whose event failed
    cursor       text NOT NULL,
    synced_at    timestamptz NOT NULL
);
CREATE TABLE matura_inbox (                        -- processed event ids, for idempotency; pruned after 7 days
    event_id     text PRIMARY KEY,
    received_at  timestamptz NOT NULL
);
CREATE INDEX matura_inbox_received ON matura_inbox (received_at);
CREATE TABLE matura_contract (                     -- which contract version this database has
    version      text PRIMARY KEY,
    applied_at   timestamptz NOT NULL
);
```

Row-level security on contract tables in `shared` mode (the SDK migration adds it;
`docs/contract/sql/postgres-shared-rls.sql` is the file):

```sql
ALTER TABLE matura_workspace ENABLE ROW LEVEL SECURITY; ALTER TABLE matura_workspace NO FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON matura_workspace
  USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid);
-- the same for matura_membership and matura_role_grant;
-- matura_tenant: USING (id = nullif(current_setting('matura.tenant_id', true), '')::uuid)
-- matura_user:   USING (EXISTS (SELECT 1 FROM matura_membership m
--                               WHERE m.user_id = matura_user.id
--                                 AND m.tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid))
--                and, for a user a token brings before any membership is stored:
CREATE POLICY token_user ON matura_user FOR INSERT
  WITH CHECK (version = 0 AND nullif(current_setting('matura.tenant_id', true), '') IS NOT NULL);
```

Two roles use these tables:

- The **owner** of the tables applies events, the change feed and snapshots (§5–§7). It writes rows of every tenant,
  and a user before any membership, so the policies do not bind it (`NO FORCE`; your own tables keep `FORCE`, §4).
  With platform-managed storage, connect the webhook receiver and the sync job with the credentials of
  `{"purpose": "migrate"}`, and use them for nothing else at run time.
- The **runtime** role owns nothing, is no member of the owner and has no `BYPASSRLS`. In a transaction it sees the
  rows of the tenant it set, and none without one. It writes the rows a token creates (§5) inside that tenant's
  transaction; for `matura_user` the insert must say `ON CONFLICT DO NOTHING` without a conflict target, because
  naming one makes PostgreSQL require that the new row be visible.

Deleted users keep their `id` row with `email`, `display_name` and `avatar_url` set to NULL and `status = 'deleted'`,
so the app's foreign keys stay valid and the UI shows "deleted user".

## 4. Rules for the app's own tables

1. Every tenant-owned table has `tenant_id uuid NOT NULL REFERENCES matura_tenant(id)`, and
   `workspace_id uuid NOT NULL` with `FOREIGN KEY (tenant_id, workspace_id) REFERENCES matura_workspace(tenant_id, id)`
   when the app is workspace-scoped. Keep them in `schema` and `database` modes too, so data can move between modes.
2. Child rows reference parents with composite keys `(tenant_id, parent_id)`, so a child can never point into another
   tenant.
3. Columns naming a person reference `matura_user(id)`: `created_by`, `updated_by`, `assigned_to`.
4. In `shared` mode each table gets `ENABLE` and `FORCE ROW LEVEL SECURITY` and the policy
   `USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid)`, written in your own migrations.
   `matura data rls --manifest FILE` prints the `ENABLE`, `FORCE` and policy statements for the tables of your data map
   (by the organisation's column, or through the parent chain), for your own migration; Matura never runs them.
   `matura data rls --check` (the isolation check, read only) fails when a table lacks them or your login bypasses
   them. An Alembic helper `op.matura_tenant_table("runs")` that adds columns, keys, index and policy is **planned**.
5. Indexes lead with `tenant_id` (and `workspace_id`).
6. Never add columns to `matura_*` tables; app-specific user data goes in the app's own table keyed by `user_id`
   (e.g. `devflow_user_settings(tenant_id, user_id, …)`).
7. The app connects as a role without `BYPASSRLS` that owns nothing; migrations run as the owner role.

## 5. Applying changes

Every change, from any channel, is the same envelope:

```json
{
  "specversion": "1.0", "id": "evt_0192b7…", "source": "matura://installation/main",
  "type": "matura.membership.updated", "time": "2026-10-16T09:12:03Z",
  "subject": "tenants/0192…acme/members/0192…ana",
  "tenantid": "0192…acme", "datacontenttype": "application/json",
  "data": { "object": "membership", "version": 41,
            "membership": { "tenant_id": "…", "user_id": "…", "tenant_role": "admin", "status": "active",
                            "joined_at": "…", "updated_at": "…" } }
}
```

The SDK's `apply`:

```sql
INSERT INTO matura_membership AS m (…, version, updated_at) VALUES (…)
ON CONFLICT (tenant_id, user_id) DO UPDATE SET … = EXCLUDED.…
WHERE m.version < EXCLUDED.version;
```

A placement (`matura.placement.*`) sets `matura_tenant.data_mode` to its `mode` under the same rule, compared with
`placement_version` rather than `version`, because a placement and its tenant change independently. Once a placement
has been applied, tenant changes keep `data_mode` (their `data_mode_default` is only the tenant's default). The SQL is
in `docs/contract/sql/README.md`.

A role renamed in Matura (`matura.app.role.updated` with `previous_name`) also renames `matura_role_grant.role`, but
only in grants whose `version` is lower than the change's: a rename that arrives late must not move the grants of a
newer role that has taken the old name (`docs/contract/sql/README.md`). The rename also gives every grant of the role,
revoked ones included, a new version and sends it as `matura.grant.updated` (the grant, with `previous_role`). So a grant event that predates the rename
and arrives after it loses to the newer version, two renames applied out of order end at the latest name, and a
snapshot repairs a row that kept an old name. An app applies `matura.grant.updated` like any other grant change (the
row's `status` says whether it is active); it is not a new grant.

From the token, the SDK (`apply_principal`, Go `maturapg.Contract.ApplyPrincipal`, TypeScript `applyPrincipal`) inserts the user, tenant
and membership rows only where they are missing, with version 0, when the app calls it. Token claims carry fewer fields
than events; a token-created row is completed by the next event or feed read. Skipping the call while the token's `ver`
is no newer than one already seen, so that most requests do no database write, is **planned**; until then an app that
cares remembers that itself.

## 6. Events

Delivered as signed webhooks (TS7c) and, from M5, NATS subjects `matura.<tenant>.<type>`.

| Type | Sent when |
|---|---|
| `matura.tenant.created`, `.updated`, `.suspended`, `.reactivated`, `.deleting`, `.deleted` | tenant lifecycle; a tenant waiting out its deletion grace period arrives as `suspended` with `purge_after` set (it can still be restored: keep its data until `.deleting`) |
| `matura.workspace.created`, `.updated`, `.archived`, `.deleted` | workspaces |
| `matura.user.created`, `.updated`, `.deactivated`, `.deleted` | profile changes (sent to every app that a tenant the user is a member of uses; `.deleted` also to the apps of tenants the user has left, so that they erase the person). After the `matura.membership.added` of a person who comes back, `.updated` brings their profile as it is, with the version it has |
| `matura.membership.added`, `.updated`, `.removed` | members |
| `matura.tenant_app.enabled`, `.disabled` | the tenant turned this app on or off |
| `matura.grant.added`, `.revoked`, `.updated` | app role grants (only this app's); `.updated` follows a role rename (§5) |
| `matura.placement.requested`, `.provisioned`, `.ready`, `.retiring`, `.deleted` | data placements ([technical specification §7](02-technical-specification.md#7-data-placement)) |
| `matura.binding.requested`, `.provisioned`, `.ready`, `.retiring`, `.deleted` | one tenant's binding of one of the app's services, named in `service` (doc 02 §7.9); for the service `main` sent beside the placement event. They change no contract table |
| `matura.app.manifest.updated` | the app's manifest (permission catalogue, settings) changed |
| `matura.app.role.created`, `.updated`, `.deleted` | a role was created or edited in Matura; the app updates `matura_app_role`, and new tokens carry the new `perms` |
| `matura.approval.decided` | a person approved or refused what this app asked them (technical specification §20.6): `approval` with `id`, `request_id` (the app's own id), `state`, `person_id`, `agent_id`, `decided_at`. Nothing to store; an approval counts only after `POST …/approvals/{request_id}:use` answered 200 |
| `matura.revocation.created` | tokens were revoked before they expire (technical specification §21): refuse tokens whose `sub` or `act.sub` is `user_id`, whose `tid` is `tenant_id` and `sid` is `session_id` when those are set, and whose `iat` is at most 5 seconds after `not_before` (§2.2). Nothing to store in the contract tables; the SDKs keep these in memory. `GET /v1/apps/{app}/revocations` lists the recent ones at start-up |

Webhook headers: `Matura-Signature: t=<unix>,v1=<hex HMAC-SHA256 of "t.body">`, `Matura-Event-Id`. After an operator
rotates the endpoint's secret the header carries one `v1` for each secret Matura signs with, the new secret's first and
the replaced one's until it expires (`t=…,v1=<new>,v1=<old>`); the receiver accepts the event when any `v1` matches a
secret it holds. The receiver rejects signatures older than 5 minutes, records `id` in `matura_inbox`, applies, answers 2xx. Matura retries with
exponential backoff for 24 hours (the operator can change it), or for one hour when the receiver answers 400, 404, 410
or 422, then skips the event; the change feed covers the gap. Events go in order, so a refused event holds back every
later one until it is accepted or skipped: **an app that enforces removals or suspensions from what it receives must also
read the change feed** (`GET /v1/apps/{app}/changes`, every few minutes) and poll the revocations (§2.2), and not rely on
the webhook alone. Answer 2xx to an event type you do not know. An endpoint is marked failing after five minutes without a delivery.
An endpoint that has missed events the feed no longer keeps (30 days), or that has taken nothing for that long, is
marked failed: nothing more is sent until an operator resumes or restarts it. A restart skips what was missed, so the
app takes a snapshot, as it does when its feed cursor has expired, and repairs what it cannot carry as rows (§7).

Apps confirm work that Matura waits for (placement ready, tenant data deleted) by calling the API, not by the
webhook response.

**Registering the endpoint (optional).** An app can name its webhook address in its manifest, `events.webhook_url`
(`https`, no credentials). Applying the manifest makes the endpoint and tells its signing secret once, in the apply
answer (`webhook.secret`); applying again changes nothing, a new address changes the same endpoint, and taking the
address out deletes nothing. The secret is replaced with `POST /admin/v1/apps/{app}/webhooks/{id}:rotate-secret`
(technical specification §7.2 and §8).

**What the app holds (optional).** An app whose Postgres service is in the `shared` mode may declare in its manifest a
`data` block: the tables that hold an organisation's rows and how each row is tied to the organisation (technical
specification §7.2, [ADR 0012](../adr/0012-app-data-map.md)). In this version the confirmation of a deletion is still
the app's `:deleted` call alone unless an operator registered a read-only check login for the service. With one,
Matura counts the organisation's rows after `:deleted` and finishes the binding only at zero: it stays `retiring`
(`waiting` says why) while rows remain or the database cannot be checked, the app is told once with
`matura.binding.data_held` (data: the binding, `run_id`, `result`, `totals`), and the check is repeated, so an app that
finishes later leaves the hold by itself. `:deleted` may carry `{"report": {"counts": {"conversations": 12}}}` (at most
200 entries, keys of `a-z0-9_.-`, whole numbers): the app's own words, shown as such; the report may also carry `map_hash`
(`sha256:` and 64 hexadecimal characters) and `runner` (`app` or `agent`), which `matura data agent` sends.
`GET /v1/apps/{app}/bindings?state=retiring`, without `tenant`, lists the app's retiring bindings of every tenant (at most
1,000), for an app or an agent that starts after events were missed ([deleting with the agent](../guide/data-agent.md)). An app with no map, or no login,
is unaffected ([data map guide](../guide/data-map.md)). A map whose `delete.by` is `matura` hands the deletion to
Matura: once the tenant is `deleting` and the binding `retiring`, maturad deletes the tenant's rows itself by the map an
operator approved (with a delete login the operator registered for storage the app manages, or the owner login it holds
for shared storage it manages) and finishes the binding only after a count of zero; the app does not call `:deleted`
for such a service (a call is recorded and changes nothing) and stops writing for the tenant once it receives
`tenant.deleting`. While Matura deletes, the binding's `waiting_for` is `matura`; when a turn fails it is held as above
(`matura.binding.data_held`, `waiting_for: operator`) and tried again. An app that declares `runtime_role` and `protection: rls`
may also be checked, read-only and daily, for whether its database keeps organisations apart: row-level security
enabled and forced on the tables the map lists, the runtime login not a superuser, not `BYPASSRLS` and not an owner, and
sessions set to one organisation seeing none of another's rows. What that shows and does not show is in the guide's
[section 13](../guide/data-map.md#13-isolation-checks); the app is not told and nothing in the contract changes.

**Erasing a person (optional).** When a person is erased, every app still receives `matura.membership.removed` for each
of their memberships and `matura.user.deleted` (the user with email and name cleared): it erases what it holds about
them, or forgets them, as before. A map may also mark the columns that name a person (`person` on a table:
`erase: delete` or `erase: clear` with the columns to null; `people` says whether they hold the token's `sub` or the
app's own id through a table of people; [data map guide §18](../guide/data-map.md#18-erasing-a-person-inside-your-app)).
Then, per organisation the person belonged to: with `delete.by: matura` maturad erases those rows itself; with
`delete.by: agent` `matura data agent` erases them (`GET /v1/apps/{app}/data/erasures` lists the runs that are due, each
with `run_id`, `tenant_id`, `shared`, `service` and `person_id`, the person's `sub`; a run with `shared: true` and the
nil `tenant_id` clears only the person's row of the shared tables of people, with `Plan.ErasePersonShared`, because no
organisation of theirs is left to erase, and its report carries no `tenant_id`; `POST /v1/apps/{app}/data/erasures/{run}:report`
with `{"report": <the engine's report>}` ends or holds one); with `delete.by: app` the app's own code acts on the events,
and may say what it erased with `POST /v1/apps/{app}/users/{uid}:erased` and `{"report": {"counts": {…}}}` (the rules of
`:deleted`'s report; 404 when Matura has no erase run of that person for the app). Only rows of that organisation that
name that person are deleted or cleared; a shared row of people is cleared, never deleted, also when every
organisation of the person is being deleted. Free text that mentions a
person is not found by any map. Nothing in the contract tables changes beyond what the events already do.

## 7. Change feed

`GET /v1/apps/{app}/changes?cursor=<opaque>&limit=500` with a client-credentials token. Returns changes in commit
order across all tenants that use the app, and `next_cursor`. `GET /v1/apps/{app}/snapshot?tenant=<id>` returns the
current state for bootstrap. Each item carries `sequence`, its position in the feed, and cursors are such positions.
A page may be short, or empty, before the feed's end, because it looks at a bounded part of the feed (50,000 events of
all apps): ask again with `next_cursor` while `has_more` is true.

**A snapshot comes a page at a time.** `GET /v1/apps/{app}/snapshot` without `tenant` is the index: the app's roles
(every live role, on every page), the ids of the tenants that have the app enabled (`tenants`) and the tenants that had
it and turned it off, or are being or were deleted (`tenants_left`: each tenant's row with `app_status` and
`app_version`, as they are now). With `tenant` it is that tenant and its workspaces, memberships, users, grants and
placement, in that order (`users` leaves out people who left; their memberships, `removed`, are there); a tenant that turned the app off answers its row only, with `app_status: "disabled"`, and one
that never had the app answers 404. `limit` (at most 5,000) rows come per page and `next_page` continues it, passed
back as `page`; apply each page as it comes, in a transaction of its own, and continue the feed from the `cursor` of
the index's first page. Without `limit` the whole snapshot comes in one answer, or `422 too-many-rows` when it holds
more than 5,000 rows: a snapshot is never cut. With `tenant` and `users` (1 to 100 user ids separated by commas) it
answers the rows of those of them who are the tenant's members, and no other rows. Each page also carries `as_of_version`, the newest version handed out
when it began.

**What a snapshot cannot carry as rows, and how it is repaired.** Applying a snapshot adds and updates rows. When
changes were missed for good (an expired cursor, a restarted webhook endpoint), three things happened that no row
shows: a role was deleted (Matura removes the role and its grants outright), a tenant turned the app off, and a tenant
was deleted or purged. After the whole snapshot is applied the SDKs' `Sync` and `TenantSync` (Go `maturapg`, Python,
TypeScript) repair them, and an app without an SDK does the same:

- each `tenants_left` entry for a tenant the app holds gets the events it missed, built from the entry with its
  versions: `matura.tenant.deleting` or `.deleted` (the row's version, when newer than the app's) and
  `matura.tenant_app.disabled` (`app_version`), applied with the version rule and the app's hooks. Their ids are made
  from those versions (`matura-snapshot:<what>:<tenant>:<version>`), so a repeated bootstrap runs no hook twice;
- every role in `matura_app_role` with a version up to the index's `as_of_version` that the index does not name is
  marked `deleted`, and the active grants of a deleted role (with a version up to it) are revoked;
- every tenant in `matura_tenant`, not deleted, with a version up to `as_of_version`, that the index names neither in
  `tenants` nor in `tenants_left` was purged: it is marked `deleted` and the hooks of `matura.tenant.deleted` run.

For a tenant whose status is `deleting` the app deletes its data and confirms it (`…/placements/{tid}:deleted`), as it
would on the event: Matura waits for that (except for a service whose data map says `delete.by: matura`, which Matura
deletes itself). A row the repair touches keeps its version, so any later change of it
still applies.

**An event that cannot be applied** holds back its own tenant only. The SDKs' `Sync` applies each event in a savepoint: one
that lacks a needed field is skipped and reported; when a tenant's event fails (a hook, say), that tenant's later events
wait and the others go on, and the next catch-up starts with those. A failing event of no tenant stops the feed.

The SDKs' `Sync` and plain webhook receivers write to the one database they are given: enough when every tenant is in
`shared` mode. In `schema` and `database` modes the contract tables live in each tenant's storage (§3), and the SDKs'
`TenantSync` (with its webhook receiver) takes each change to the right one (technical specification §7.8). An app
without an SDK does the same by these rules:

1. A tenant's changes go to its storage only; app roles and the manifest to every storage; a user's changes to the
   storages that have the user, and the profile is read from the snapshot (`users`) when a membership brings a new one.
2. Each storage keeps its own cursor and moves it only past changes committed there. Read the feed from the lowest.
3. A new or moved storage, an expired cursor and a tenant that enables the app again need the tenant's snapshot.
4. Answer a webhook 2xx once the signature and tenant check out, even if the tenant's storage is unavailable, and run
   the catch-up of rule 2 at start-up and at least hourly: it is what delivers that event later.

## 8. What the SDK gives the app (optional)

The SDKs are shortcuts over §2–§7; §10 shows the same steps without one. In Python with FastAPI:

```python
from fastapi import Depends, FastAPI
from sqlalchemy import select
from sqlalchemy.ext.asyncio import AsyncSession

from matura import Contract, MaturaAPI, Principal, SyncMaturaAPI, Verifier
from matura.db import TenantRouter
from matura.fastapi import MaturaFastAPI, tenant_webhook_router
from matura.migrate import Migrator, alembic_upgrade
from matura.tenantsync import TenantSync

tenants = TenantRouter(MaturaAPI(MATURA_URL, "devflow", CLIENT_ID, MATURA_APP_SECRET))   # one per process
matura = MaturaFastAPI(Verifier(MATURA_ISSUER, "devflow"), tenants=tenants)
app = FastAPI()
matura.install(app)                      # answers tenant-not-ready and tenant-suspended as problem+json

@app.get("/runs")
async def list_runs(p: Principal = matura.require_permission("run.read"),
                    db: AsyncSession = Depends(matura.tenant_session)):   # routed and scoped to p.tenant_id
    return (await db.execute(select(Run))).scalars().all()               # RLS limits rows in shared mode

migrator = Migrator(SyncMaturaAPI(MATURA_URL, "devflow", CLIENT_ID, MATURA_APP_SECRET), alembic_upgrade("alembic.ini"))

def committed(event):
    tenants.handle_event(event)          # a suspension or placement change takes effect at once
    migrator.handle_event(event)         # placement.provisioned: migrate the new tenant and report it ready

# POST /matura/events: each event goes to its tenant's storage, in every mode (§7); catch_up at start-up and hourly
sync = TenantSync(MaturaAPI(MATURA_URL, "devflow", CLIENT_ID, MATURA_APP_SECRET), Contract("postgresql"))
app.include_router(tenant_webhook_router(WEBHOOK_SECRET, sync, after_response=committed))
```

Go (`maturapg.TenantPool`) and TypeScript (`TenantClients`) route the same way; Go also has `Middleware`,
`WebhookHandler` and `maturapg.Sync`, TypeScript `maturaMiddleware`, `withPrincipal`, `webhookHandler` and `Sync`
(technical specification §7.5, the SDKs' READMEs; [what each SDK has](../guide/designing-apps-for-matura.md#what-each-sdk-has)).

`Principal` (Python names): `user_id`, `tenant_id`, `tenant_slug`, `workspace_id`, `tenant_roles`, `roles`,
`permissions`, `mfa`, `session_id`, `is_service`, `kind` (`human`, `service`, `agent`), `actor` (the agent of a
delegated token, or none). Helpers for apps that expose an MCP server or an API agents call: protected-resource metadata
(RFC 9728) and the `WWW-Authenticate` challenge pointing to it. Checks: a permission and a tenant in all three SDKs,
role and tenant role in Go; requiring a second factor is the app's check of `mfa`, and further `require_*` helpers are
**planned**. The verifier accepts access tokens only (§2.1). `Revocations` (load at start; poll it, or have the webhook
handler and `Sync` feed it) makes the verifier refuse revoked tokens before they expire (§2.2, §6). A
`Matura.from_env()` that configures all of this from environment variables is **planned**.

**API keys** ([guide](../guide/api-keys.md)). A bearer value that starts with `mk_` is not a token: the app asks
`POST /v1/apps/{app}/api-keys:verify` (`{"key": …}`, the app's client id and secret), which answers `{"active": false}` or
`{"active": true, "ttl": <seconds>, "principal": {…}}`. `principal` has the claims of §2 that say who and where (`sub`,
`kind`, `tid`, `tenant`, `wid`, `email`, `name`), `perms` cut to what the holder may do now, empty `roles` and `troles`,
and `api_key` (`id`, `name`, `expires_at`). An answer is kept for `ttl` at most, and nothing older is used when maturad is
away. A key is never a second factor.

## 9. Adopting the contract in an existing app

| App | Today | With the contract |
|---|---|---|
| DevFlow | `users` table, own HS256 tokens, roles `admin`/`operator`, no tenants | `matura_*` tables; DevFlow's tables gain `tenant_id`; roles `admin`, `operator`, `viewer` in its manifest; old login kept behind a flag for one release |
| AgentCanvas | `organization`, `app_user`, `membership`, own OIDC verifier | `organization` becomes a view over `matura_tenant` (or its id maps 1:1); `app_user` → `matura_user`; membership roles move to grants; its `org_id` columns become `tenant_id`; its own verifier replaced by the SDK |

## 10. Any language or framework

Everything above is plain OIDC, JWT, SQL, HTTPS and CloudEvents (ADR 0009). An app picks the level it needs; each
level works without a Matura SDK.

**Profiles.** The manifest can say which level an app is at, with `integration.profile` ([ADR 0011](../adr/0011-integration-profiles.md),
[integration profiles](../guide/integration-profiles.md)): `gateway` (level 0; planned, not built: refused for now), `oidc` (1), `directory` (2) or
`placement` (3). Each profile includes the ones before it. It is the app's statement and Matura never turns it into a
promise it cannot test: the portal shows it beside the app's [isolation level](../guide/isolation-levels.md), and for
`gateway`, `oidc` and `directory` it says "protected at the door only" (who gets in, with which permissions) unless the
level shows more. What Matura guarantees and what the app must do for each profile:

| Profile | The app must | Matura guarantees |
|---|---|---|
| `gateway` (**planned, not built**) | be reachable only through the gateway | nothing yet |
| `oidc` | have a generic OIDC login and check the token | the token names one organisation and the person's permissions there |
| `directory` | also keep the contract tables | people and removals arrive within seconds; the feed repairs gaps |
| `placement` | also route to per-organisation storage | storage that only that organisation's credentials reach |

None of the profiles says that the app keeps organisations' records apart inside its own tables: that is the app's
work, and the conformance kit and the data map are the evidence for it. The manifest can also name the app's webhook
address, `events.webhook_url`: applying the manifest makes the endpoint and tells its signing secret once (§6).

| Level | What the app does | What it needs |
|---|---|---|
| **0 Gateway** (`gateway`; **planned**) | nothing in code: `matura-gateway` (an identity-aware reverse proxy) signs users in and forwards `X-Matura-User`, `X-Matura-Tenant`, `X-Matura-Roles`, `X-Matura-Perms` and the token | the gateway in front of the app; the app trusts only the gateway |
| **1 Sign-in** (`oidc`) | sign users in with OIDC; verify the access token (and that it is one, §2.1); read `sub`, `tid`, `wid`, `perms`; refuse requests without the needed permission | any OIDC client and JWT library |
| **2 Directory** (`directory`) | run the contract SQL file; receive signed events at one URL; read the change feed at start-up and hourly; upsert by `version` | its migration tool, an HTTP endpoint, an HTTP client |
| **3 Data placement** (`placement`) | ask for its placement and credentials per tenant; route connections; refuse tenants that are not ready or are suspended; run migrations on `placement.provisioned`; confirm ready (not needed where the manifest says `ready: auto`, which is the default for Postgres the app keeps in shared tables) and deleted | the placement API; in shared mode, one `set_config` per transaction |

**More than one service.** An app whose manifest lists `services` does the same per binding with
`/v1/apps/{app}/bindings` (technical specification §7.9): ask for each service's binding and credentials, migrate it,
confirm `:ready` (unless the service's `ready` is `auto`: Matura then marks it ready itself) and, for a tenant being deleted, `:deleted` for every service (not for one whose data map says `delete.by: matura`).
Matura confirms a deletion only for a service it deletes itself, by its own count; an operator can confirm, once they know the data is gone. `matura.binding.*` events name the
service. The SDKs have clients for these calls; their routers and the migration helper cover the service `main`.

**Caches and queued work.** A `valkey` binding names a `key_prefix`; the app starts every key and channel of that
tenant with it (§7.9.7 of the technical specification). In `shared` mode nothing else keeps its tenants apart. Work the
app queues carries its tenant with the message, set by the code that queues it, never read from the task's arguments;
the worker runs it only for a tenant whose binding of the broker service gets credentials, and drops it for one that is
suspended, deleted or not using the app. With Celery the tenant is the message header `matura_tenant`, which the Python
SDK writes and checks (`matura.celery`, technical specification §7.9.8); apps in other languages do the same with the
header or field their queue has.

**Level 3 with an SDK.** The SDKs route platform-managed placements in all three modes and refuse tenants that are not
ready or are suspended (§8, technical specification §7.5), and the Python SDK's `python -m matura.migrate` migrates
every tenant's storage and reports it ready (§7.6); apps in other languages do those steps with their own migration
tool. Storage the app manages it routes itself, and it confirms deletion (`:deleted`) itself, unless its data map says
`delete.by: matura`. The
credentials call (`POST /v1/apps/{app}/placements/{tid}/credentials`) answers `409` with the problem type
`urn:matura:problem:tenant-suspended` for a suspended tenant, or one waiting for deletion, and
`urn:matura:problem:conflict` for a placement that is not ready for it (§12). In `shared` mode, and for storage the app manages, nothing but this refusal (which the SDKs notice within
a minute, or at once when given the event) and the app's own check of `matura_tenant.status` keeps a suspended tenant
out of its data.

### 10.1 The same check in four stacks (level 1)

```js
// Node / Express with jose
const { payload } = await jwtVerify(token, jwks, { issuer: ISSUER, audience: "devflow" });
if (payload.typ !== "Bearer") return res.sendStatus(401);       // an ID token has the same audience (§2.1)
if (!payload.perms.includes("run.start") && !payload.perms.includes("*")) return res.sendStatus(403);
req.tenantId = payload.tid;
```

```java
// Java / Spring Security resource server: issuer-uri set in application.yml
@PreAuthorize("@perms.has(authentication, 'run.start')")
@PostMapping("/runs") Run start(@AuthenticationPrincipal Jwt jwt) { return runs.start(jwt.getClaimAsString("tid")); }
```

```csharp
// ASP.NET Core: AddJwtBearer(o => { o.Authority = Issuer; o.Audience = "devflow"; })
options.AddPolicy("run.start", p => p.RequireAssertion(c =>
    c.User.FindAll("perms").Any(x => x.Value is "run.start" or "*")));
```

```go
// Go net/http with github.com/MicahParks/keyfunc and golang-jwt
tok, err := jwt.ParseWithClaims(raw, &c, jwks.Keyfunc, jwt.WithIssuer(issuer), jwt.WithAudience("devflow"))
if err != nil || !(slices.Contains(c.Perms, "run.start") || slices.Contains(c.Perms, "*")) { w.WriteHeader(403); return }
```

The Node recipe shows the token-type check; the others need the same one (`typ` claim equal to `Bearer`).

### 10.2 Verifying an event (level 2), any language

1. Read `Matura-Signature: t=<unix>,v1=<hex>[,v1=<hex>…]` and the raw request body.
2. Refuse if `t` is more than 300 seconds from now.
3. Compute `hex(HMAC-SHA256(secret, t + "." + body))` and compare it in constant time with each `v1`: accept when any
   one matches. There are two while the endpoint's secret is being rotated; hold the new secret (or both) by the end
   of the overlap.
4. Skip if `Matura-Event-Id` is already in `matura_inbox`; otherwise apply the change with the version rule (§5) and
   record the id, in one transaction.

`docs/contract/test-vectors.json` (TS7e) holds signed sample events and sample tokens, so each implementation can be
tested without a running Matura. `invalid_events` are to be refused before anything is written, and
`revocation` and `perms_ref` say what a verifier makes of revocations and of tokens without `perms`. The `fields`, `quota` and `problems` sections give values of field encryption under
tenant keys (technical specification §9.2), the entitlement, usage and quota calls, and error answers, for a client
that makes those calls too.

### 10.3 What ships for each language

| Stack | Provided |
|---|---|
| Python, TypeScript, Go | official SDKs. Ready integrations: FastAPI and Celery (Python); Express, Next.js and any handler of fetch's `Request` (TypeScript); `net/http` (Go). In another framework of these languages (Django, Flask, Fastify) call the verifier yourself |
| Signing people in: the sign-in kit (§13) | in the three SDKs: `matura.signin` (FastAPI), `@matura/sdk/signin` (Express, Next.js, fetch), `maturasignin` (net/http). Its behaviour, its test vectors (`docs/contract/signin-vectors.json`) and its checker (`matura-conformance signin`) are here, so any other language can have the same |
| Java (Spring), .NET (ASP.NET Core) | **planned**: SDKs; until then the recipes above plus generated API clients |
| Anything else (PHP, Ruby, Rust, Elixir, low-code) | recipes, OpenAPI-generated clients, contract SQL, test vectors; later the gateway (**planned**) |
| Databases other than Postgres | contract tables for MySQL/MariaDB, SQL Server and SQLite (TS7e); no RLS there, so the app filters by `tenant_id` or uses schema or database mode |

### 10.4 Proving it: the conformance kit

`matura-conformance --app http://localhost:8000 --manifest matura.yaml` runs against any running app. It issues
tokens from a built-in test issuer for two tenants, sends signed events, and checks that the app:

- refuses requests without a token, with an expired or not yet valid token, with a token for another audience or
  issuer, with an ID token, with one signed by an unknown key or changed after signing, and with an unsigned one or one
  signed HS256 with the issuer's public key (§2.1);
- refuses a token that names no tenant;
- refuses to create, list or read when that endpoint's permission is missing from `perms`;
- never returns tenant A's records to tenant B (it creates records as A through the app's own API, listed in the
  manifest's `conformance` section, then lists them and, with the `read` endpoint the manifest gives, reads them by id
  as B) and, for the `update` and `delete` endpoints the manifest lists, lets B neither change nor delete them, while A
  still can. An endpoint the manifest does not give is reported as not tested, and without `read` for every resource the
  run does not count for the isolation level;
- accepts signed events, takes a repeated one without error, and refuses unsigned, altered or stale ones and ones dated
  in the future. With `enforces_membership` in the manifest, it also removes a member by a signed event, expects their
  still valid token to be refused, and expects the same after an older event of that membership arrives late. Checking
  the version order of other objects, and that the app catches up from the change feed, is **planned**;
- with a throw-away Valkey (`--valkey`) and `cache` or `tasks` in the manifest (level 3): answers the app's bindings
  calls as Matura does and watches what the app sends the server. Every key and channel of a tenant's requests and tasks
  is under its `key_prefix` (or Celery's own in the broker); a tenant does not read what another cached under the same
  name or what another's tasks made; task messages in Celery's format name their tenant; and copies of a message with no
  tenant, an unknown one or a suspended one are not run;
- gives nothing of A's to B when B tries the ways a person would: A's organisation named in headers (`X-Org-Id`,
  `X-Tenant-Id`, `X-Matura-Tenant` and others) and query parameters (`tenant`, `org_id` and others) on list, read, update
  and delete; A's organisation named in the body of B's create; a parent record of A's (resources with a `parent` in the
  manifest: B creates, lists and reaches children under it); `search` and `export` endpoints the manifest lists; one
  person who is a member of both organisations, asking as A, as B and as A again; an expired token on every verb; and
  what B is told in refusals (no marker, name or id of A's in an error body or header). It warns, without failing, when
  ids are small numbers in sequence;
- with `enforces_suspension`, `enforces_revocation` and `revocation_bound_seconds` in the manifest: refuses the still
  valid token of an organisation after the signed `matura.tenant.suspended` event, and of a person after the signed
  `matura.revocation.created` event within the stated bound, while another organisation and another person are served
  as before; with `enforces_membership` also a person removed from B only is refused in B and still served in A;
- can post its result to maturad (`--report-to`) as evidence of kind `app-conformance`: the check ids and whether each
  passed, the manifest's hash (of the file, and of the file as Matura reads it: `registered_hash`) and the kit's version,
  never what the app answered. Matura records it only with a token of the scope `app-conformance:<app slug>` (or an
  operator's own sign-in), only when `registered_hash` is the manifest Matura holds, and only within 6 hours of the run.
  It counts for 30 days from when Matura recorded it, as the operator's report about the instance tested: it is what
  the app's [isolation level](../guide/isolation-levels.md) shown to customers rests on, shown as "(reported)";
- prints the manifest's declared integration profile at the top of its report (and as `profile` in `--json`), with a
  sentence on what a pass means for it. It tests nothing differently for a profile: the kit tests what the app does
  through its API, not whether a gateway stands in front of it;
- answers `tenant-not-ready` before its placement is ready (level 3; **planned**: the kit does not check it yet).

## 11. Resource permissions (optional, TS11)

`perms` in the token says what a user may do in the tenant; it cannot say which records. For record-level sharing
an app declares an OpenFGA authorization model in its manifest and asks Matura. Mechanics and isolation are in the
[technical specification §18](02-technical-specification.md); the guide's §6.1 shows how to design for it.

```json
"authorization": { "model": "model\n  schema 1.1\ntype folder\n  relations\n    define tenant: [tenant]\n    define viewer: [user] or member from tenant\n..." }
```

The model may be the DSL (a string) or OpenFGA's JSON form; it defines the app's own types and may use Matura's:

| Type | Relations | Kept by Matura from |
|---|---|---|
| `user` | | |
| `group` | `member` | the tenant's directory groups (SCIM), named by their id |
| `tenant` | `owner`, `admin` (includes owner), `billing`, `member` (includes admin and billing) | memberships and tenant roles |
| `workspace` | `tenant`, `member` and `admin` (from the tenant) | workspaces |
| `role` | `assignee` | app role grants: `role:<name>` tenant-wide, `role:<name>@<workspace id>` in one workspace |

The app's backend calls, with HTTP Basic (client id and secret), always naming one tenant that enabled the app:

| Call | Body | Answer |
|---|---|---|
| `POST /v1/apps/{app}/tenants/{tid}/relations` | `{"writes": [{"user", "relation", "object"}], "deletes": [...]}` (≤ 100) | `{"written", "deleted"}` |
| `POST /v1/apps/{app}/tenants/{tid}:check` | `{"user": "user:<sub>", "relation": "editor", "object": "document:d1"}` | `{"allowed": true}` |
| `POST /v1/apps/{app}/tenants/{tid}:batch-check` | `{"checks": [...]}` (≤ 50) | `{"results": [{"allowed": …, "error"?: …}]}` |
| `POST /v1/apps/{app}/tenants/{tid}:list-objects` | `{"user", "relation", "type": "document"}` | `{"objects": ["document:d1"]}` |
| `POST /v1/apps/{app}/tenants/{tid}:list-users` | `{"object", "relation", "user_type"?}` | `{"users": ["user:<sub>"]}` (or `type:*`) |

Users and objects are named as the app sees them (`user:<sub>`, `document:<id>`, `role:editor#assignee`,
`group:<id>#member`, `user:*`); Matura scopes every name to the tenant in the path, so the same ids in two tenants
never meet. Apps write tuples only on their own types. Each call accepts `"contextual_tuples"` (not stored) and
`"consistency": "higher"` (read a tuple written just before). An installation without OpenFGA answers `501`
(`permissions-not-configured`); an app without a model `409` (`no-authorization-model`); OpenFGA unreachable `503`
with `Retry-After`. SDK helpers: Python `MaturaAPI.check`, `batch_check`, `list_objects`, `write_relations`;
TypeScript `MaturaAPI.check`, `batchCheck`, `listObjects`, `writeRelations`; Go `Client.Check`, `BatchCheck`,
`ListObjects`, `WriteRelations`.

## 12. Compatibility

What an app, a script or an SDK may rely on, and how the API changes. Until 1.0 this contract is a proposal and
anything may still change, each change named in the CHANGELOG and in [upgrading](../guide/upgrade.md); from 1.0 the
rules below hold.

**Frozen at 1.0.** Every operation of `api/openapi.yaml` marked `x-stability: stable`: its path and method, its
parameters and request fields, the fields and meaning of its answers, its status codes and its problem types. Also the
contract tables (§3), the events and their payloads (§6), the change feed (§7) and the token claims (§2). An operation
marked `x-stability: preview` is new and may still change in a minor release; the CHANGELOG names every such change.

**Problem types.** Every error is `application/problem+json` (RFC 9457) whose `type` is `urn:matura:problem:<name>`,
for example `urn:matura:problem:tenant-suspended`. The names are listed in the `ProblemType` schema of
`api/openapi.yaml`, and a test keeps that list equal to what maturad answers. Compare the name, never `detail` or
`title`, which are for people and may be reworded. The SDKs give it as `problem` (Go `APIError.Problem`, Python
`MaturaAPIError.problem`, TypeScript `MaturaAPIError.problem`). Releases before this form answered
`https://matura.dev/problems/<name>`; the SDKs read both, and code of its own should take the name after the last `:`
or `/`.

**Changes that are not breaking**, made in any release without notice: new operations; new optional request fields
and query parameters; new fields in answers and event payloads; new values of enums that only answers carry (a state,
a status, a kind); new problem types; new event types; new headers. A client ignores the fields, events and headers it
does not know, treats an unknown problem type by its status code, and an unknown enum value as "other".

**Breaking changes** (removing or renaming anything frozen, changing a field's type or meaning, a new required field)
come only in a new major version of the API under its own prefix (`/v2`), served beside the old one. Before an
operation or field is removed it is deprecated: marked `deprecated: true` in `api/openapi.yaml`, named in the
CHANGELOG, and answered with a `Deprecation` header (RFC 9745) and, once the date is set, a `Sunset` header (RFC 8594)
at least six months ahead.

## 13. The sign-in kit

What a web app's backend does to sign people in, the same in every language. The backend holds the tokens; the browser
holds a cookie it cannot read. Numbers, names and codes here are normative (`matura.signin.v1`). The exact values are in
`docs/contract/signin-vectors.json`, which every implementation's tests read; `matura-conformance signin`
([guide](../guide/conformance.md#the-sign-in-kit)) proves a running app.

### 13.1 Settings

| Option | Environment | Meaning |
|---|---|---|
| `issuer` | `MATURA_ISSUER` | the realm's address, as in tokens; a trailing `/` is dropped |
| `internal_issuer` | `MATURA_ISSUER_INTERNAL` | optional: where the backend reaches that realm |
| `client_id` | `MATURA_CLIENT_ID`, else `MATURA_AUDIENCE` | the app's client |
| `client_secret` | `MATURA_CLIENT_SECRET` | the sign-in client's; empty for a public client. The app's own secret, for its calls to maturad, is another: name it `MATURA_APP_SECRET` |
| `app_url` | `MATURA_APP_URL` | the app's own origin, as the browser sees it; `:443` on https and `:80` on http are dropped, as browsers do in `Origin` |
| `session_secret` | `MATURA_SESSION_SECRET` | base64 or base64url of 32 bytes or more; several separated by commas: the first seals, all open |
| `matura_url` | `MATURA_URL` | optional: where the backend reaches maturad, for the list of organisations |
| `portal_url` | `MATURA_PORTAL_URL` | the portal's address for the browser; default `<matura_url>/portal/`. Set it when `matura_url` is an internal address |
| `prefix`, `after_sign_in`, `after_sign_out` | | `/auth`, `/`, `/` |
| `sign_out` | | `everywhere` (default) or `app` (§13.6) |
| `store`, `error_page` | | optional: a session store (§13.3); a function from error code to a response, whose status 200 becomes the code's |
| `revocations`, `role_permissions` | | optional: handed to the SDK's verifier (§2.2, `perms_ref`) |
| `api_keys` | `MATURA_APP_SECRET`, with `MATURA_APP` (else the client id) and `MATURA_URL` | optional: verifies API keys (§8) on routes with `bearer` |

The kit refuses to start without `issuer`, `client_id`, `app_url` or `session_secret`, with a secret that is shorter or not
base64, with an `app_url` that is more than an origin, and when `issuer` or `app_url` is `http://` on a host other than
`localhost`, `*.localhost`, `127.0.0.1` and `[::1]`.

It reads discovery at first use, not at start, and keeps it once it has succeeded; its `issuer` must equal the setting. With
`internal_issuer`, discovery is read there; an address found that starts with either of the two and a `/` gets
the internal one for the backend's calls (token, keys, revocation, logout) and the public one for the browser. Calls to the
realm take 10 seconds at most and send `client_id` and, if there is one, `client_secret` as form fields.

In the manifest: `auth.redirect_uris` has `<app_url>/auth/callback`, `auth.post_logout_redirect_uris` has
`<app_url><after_sign_out>`, `auth.backchannel_logout_uri` is `<app_url>/auth/backchannel-logout` with a store, and
`launch.url` is best `<app_url>/auth/sign-in` (§2.4).

### 13.2 Routes, under `prefix`

| Route | Does |
|---|---|
| `GET /sign-in` | Starts an authorisation request (§13.5). Query: `return_to`, `organisation` (→ `matura_tenant`), `step_up=1` (→ `acr_values=2`) |
| `GET /callback` | Finishes it: starts the session, 303 to `return_to` |
| `POST /sign-out` | §13.6 |
| `POST /switch` | Fields `organisation`, `return_to`, as `application/x-www-form-urlencoded` only. A value with `@`: 303 to `/sign-in` with it. Otherwise a refresh with `matura_tenant` (§13.4), then 303 to `return_to` |
| `GET /me` | `{"user": {"id", "email", "name"}, "organisation": {"id", "slug"}, "organisation_roles": […], "roles": […], "permissions": […], "step_up": bool, "portal_url": …}`, never a token. `name` is `""` when not known. `portal_url` is null when not known. A token with `perms_ref` gives `"permissions_ref": true` in place of `permissions`. With `permission=<name>`, up to 20 times, also `"allowed": {"<name>": bool}`; more: 400 `too_many_permissions` |
| `GET /organisations` | `{"organisations": [{"id", "slug", "name", "selectable", "reason", "requires_mfa", "current"}]}` from `GET /v1/me/tenants`; 404 without `matura_url` |
| `POST /backchannel-logout` | With a store: verifies `logout_token` (§2, `sid`; without one it is refused) and deletes the sessions of that `sid`: 200; a refused token 400 `invalid_token`; keys not available 503 `unavailable` with `Retry-After: 5`. Without a store: 404. The cross-site rule does not apply: Keycloak calls it |

`organisation` matches `[a-z0-9-]{1,63}` (an address name or id), or is `@choose` or `@last`; anything else is answered as
`not_a_member`. `return_to` is accepted when it is a path of this app: 1 to 2,000 characters, all printable ASCII without
space, the first `/`, the second neither `/` nor `\`. Otherwise it is `after_sign_in`. Every address the kit takes from a
request and redirects to passes this rule, that of a protected page included.

**Requests that change something** (`POST /sign-out`, `POST /switch`, and on protected routes every method but `GET`, `HEAD`
and `OPTIONS`) are refused with 403 `cross_site` before anything else unless `Origin` equals `app_url`'s origin, or `Origin`
is absent or `null` and `Sec-Fetch-Site` is `same-origin`. A link to `/sign-in?organisation=…` may come from anywhere, as a
portal tile does: it can bring a person into another organisation they belong to, so show the current one on the page.

**Pages and JSON.** A *navigation* is a `GET` whose `Accept` names `text/html` and whose `Sec-Fetch-Mode`, if sent, is
`navigate`. `/sign-in`, `/callback`, navigations, and posts to `/switch` and `/sign-out` with those two headers get
redirects and pages; other requests get JSON: a refusal is `{"error": "<code>"}` with the same status, plus `sign_in_url`
where signing in helps; a finished `/switch` is 200 `{"organisation": {"id", "slug"}}`; a finished `/sign-out`, or `/switch`
with `@`, is 200 `{"redirect": "<address to open>"}`. Redirects are 303, inside the app as a path.

**Error page.** Codes, statuses and texts are in the vectors (`errors`), and so is the whole page with its headers
(`error_page`): a heading, the text, those of the links "Choose another organisation" (`/sign-in?organisation=@choose`),
"Sign in again" and "Open the portal" that may help, and "Back to the app" (`/`). It has no script, loads nothing, shows
nothing that came with the request, and may be framed by nobody. Every refusal, page or JSON, has the header
`Matura-Error: <code>`. Answers under `prefix`, and every answer on which the kit sets a cookie, are `Cache-Control: no-store`.

### 13.3 The session

Contents, as compact JSON: `v` 1, `id` (16 random bytes), `iat` start, `end` start + 12 hours, `at` access token, `exp` its
expiry, `rt` refresh token, `rexp` its expiry (now + `refresh_expires_in`; 0 when that is absent or 0), `sid` (the token's,
or empty). Times are Unix seconds; random values are base64url without padding, as is all base64 below. A session is over
at `end`, whatever the cookie's age, and when both tokens have expired. Every sign-in makes a new `id` and deletes the
stored session the browser had.

- **Cookies.** On https `__Host-matura`, `__Host-matura_signin` (pending sign-ins) and `__Host-matura_retry`, with `Secure`;
  on http `matura_<port>`, `matura_signin_<port>` and `matura_retry_<port>`, because apps on one localhost share cookies. All
  `HttpOnly; SameSite=Lax; Path=/`; the session's `Max-Age` runs to `end`.
- **Sealing.** `v1.<key id>.<base64url(nonce ‖ ciphertext ‖ tag)>`: AES-256-GCM, a random 12-byte nonce, the cookie's name
  without part number as associated data. Key: HKDF-SHA-256 of the secret, no salt, info `matura-session-v1` (pending
  sign-ins: `matura-signin-v1`), 32 bytes. Key id: the first 8 hex digits of the key's SHA-256. JSON is written without
  escapes it does not need.
- **Size.** Over 3,800 characters the value is cut into `<name>.0`, `.1`, `.2`; an answer that sets the session clears the
  names it does not use and the request had. Over three parts: `session_too_large`, and no session. Session cookies of more
  than 12,000 characters together are not read. (A proxy in front must accept a `Cookie` header of that size.)
- **Rotating the secret.** Any listed secret opens; every answer that changes the session seals with the first.
- **What does not open** (unknown key, changed, cut, over) is signed out and cleared, with the same answer as no cookie.
- **Store.** The cookie is `v1.s.<id>.<32 random bytes>` and stays the same until the next sign-in; the store holds the
  contents plus `h`, the hex SHA-256 of the last part as text, compared in constant time, sealed as above with associated
  data `matura-store:<id>`. Interface: `get(id)`, `set(id, sid, contents, ttl)`, `delete(id)`, `delete_by_sid(sid)`,
  `lock(id)`, a short exclusive lock. The kit has one in memory, for tests and a single process.

Without a store nothing can end a copied cookie before its access token does, at most 5 minutes after the sign-out.

### 13.4 Protecting routes, and refreshing

`require(permission?, step_up?, bearer?)`, in this order:

1. With `bearer`, and an `Authorization: Bearer` header: the SDK's verifier decides (401 `invalid_token`), the cookie is not
   looked at, no redirect is given and the cross-site rule does not apply. A token without `tid`: 403 `no_organisation`.
   With `api_keys`, a value that starts with `mk_` is verified as an API key instead (maturad away: 503); the handler does
   not get the key itself.
2. The cross-site rule.
3. The session. None: a navigation goes to `/sign-in?return_to=<path and query>`; else 401 `signed_out`.
4. A refresh when it is due (below); then the SDK's verifier reads the access token, on every request, which also applies
   revocations. A token it refuses is refreshed once; refused again: signed out. Keys or permissions not available: 503.
5. A missing permission: 403 `forbidden`, in JSON with `permission`. `perms_ref` without `role_permissions`: 500
   `permissions_not_expanded`, here and for `allowed`.
6. `step_up` and the token has no second factor (the SDKs' `mfa`): a navigation goes to
   `/sign-in?step_up=1&organisation=<tid>&return_to=…`; else 401 `step_up_required`.
   An API key: 403 `key_not_allowed`.

The handler gets the principal, the access token and its expiry. `/me` and `/organisations` do steps 3 and 4.

**Refresh** when the access token has less than 30 seconds left, with `matura_tenant=<its tid>`. The new token must verify,
for the same `sub` and the organisation asked for (its `tid` or `tenant`), else the session ends. A refresh token is used
once, so one session is never refreshed twice at a time:

- in a process a lock per session `id` covers refresh, switch and sign-out. Without a store, each result is kept for 15
  seconds under the SHA-256 of the refresh token it used (at most 1,000), and a request with the old cookie gets the new
  session from there, following the kept results to the newest; after a sign-out it finds "signed out". If that session is
  for another organisation than the request's cookie, the outcome is `spent`: nothing runs in an organisation its sender did not see;
- with a store, `lock(id)`, then read the record again before refreshing, and before writing: one deleted meanwhile (a
  back-channel logout) stays deleted, and the request is signed out;
- several processes without a store need sticky sessions.

| Outcome (`token_errors` in the vectors) | Refresh | `/switch` |
|---|---|---|
| `spent` (`invalid_grant`) without a store | another request may have been first, so the cookies stay: a navigation gets one 303 to the same address and the retry cookie (5 seconds); with that cookie already there it is signed out and cleared. Else 401 `signed_out` | `/sign-in?organisation=<asked>` |
| `spent` with a store | signed out | the same |
| `session_expired` | signed out; a navigation goes to `/sign-in?organisation=<tid>&return_to=…` | the same, `<asked>` |
| `mfa_required` | as step 6 | as step 6, with `organisation=<asked>` |
| `not_a_member`, `app_not_enabled`, `tenant_suspended`, `tenant_pending_deletion`, `access_denied` | that error; the session stays | that error; the session stays in the old organisation |
| `unavailable` | the old access token serves while it has not expired and the verifier accepts it; else 503 with `Retry-After: 5`; the session stays | 503; the session stays |

### 13.5 Starting and finishing a sign-in

- `/sign-in` makes a state (32 random bytes) and a PKCE verifier (48), and seals them with what was asked into the pending
  cookie (10 minutes): `{"v": 1, "p": [{"s": state, "c": verifier, "r": return_to, "o": organisation, "u": step_up, "n":
  attempt, "t": time}]}`, the newest last. It drops those older than 600 seconds, then the oldest beyond three, then the
  oldest until the sealed value has 3,800 characters or fewer.
- The request has `response_type=code`, `client_id`, `redirect_uri`, `scope=openid`, `state`, `code_challenge`,
  `code_challenge_method=S256` and what applies of `matura_tenant` and `acr_values=2`.
- `/callback`: `state` must be a pending one (constant time), which is removed whatever follows; else `state`. An `iss` in the
  answer must equal `issuer`, and must be there when discovery says `authorization_response_iss_parameter_supported`
  (RFC 9207); else `state`. Then `error`, else the code is exchanged. `mfa_required` and `session_expired` start one more
  request at once (`n` 1, the same `return_to`, the organisation asked for unless `@choose`, `step_up` added for the first).
- The answer must have a refresh token and an access token that verifies for `client_id`, else `sign_in_failed`; a token
  without `tid` is `no_organisation`; one without a second factor after `step_up` is `step_up_failed`, so that nothing goes
  round in circles. The ID token is not used. A refused sign-in leaves an earlier session as it was.

### 13.6 Signing out

`everywhere`: `POST` to the realm's `end_session_endpoint` with the client's fields and `refresh_token`, which ends the
person's Keycloak session, then clear the cookies and go to `after_sign_out`. If that is not answered 2xx, clear them and
send the browser to the same address with `client_id` and `post_logout_redirect_uri=<app_url><after_sign_out>`. `app`:
`POST` the refresh token to `revocation_endpoint` and clear the cookies; the portal and other apps stay signed in. Without
a session: clear and go to `after_sign_out`. A sign-out never refreshes; it ends the newest session known for the cookie;
when that one's refresh token is known to be `spent`, `everywhere` sends the browser as above.

Never logged: tokens, codes, states, cookies. A session shown as text names the person and organisation only.
