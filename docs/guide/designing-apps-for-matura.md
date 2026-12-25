# Designing an app for Matura

*Version 1 · 2026-10-17. For developers building a new app on Matura, or moving an existing one (DevFlow,
AgentCanvas or any other) onto it. It explains the design rules behind the
[app integration contract](../spec/03-app-integration-contract.md); the contract is the reference, this guide is the
"how and why".*

## 1. The one-paragraph version

Matura owns **who** someone is, **which tenant** they act for, and **what they may do**. Your app owns **what it
does** and **its data**. So the app never stores passwords, never has its own sign-up, members or roles pages, and
never decides roles: it reads the caller from a signed token, checks a permission, and keeps a read-only copy of
tenants, users and memberships in the shared `matura_*` tables so its own rows can point at them. Every row your
app owns carries `tenant_id`, and the database (row-level security, a schema or a whole database per tenant) keeps
tenants apart even when your code has a bug.

## 2. What lives where

| Concern | Matura | Your app |
|---|---|---|
| Sign-up, sign-in, password reset, MFA, SSO, social login | ✓ (Keycloak) | redirects to it (OIDC) |
| Tenants, workspaces, members, invitations | ✓ | reads them (`matura_*` tables) |
| Role definitions and who holds which role | ✓ (portal and API) | declares the **permissions** its code checks |
| Permission check on each request | | ✓ reads `perms` from the token |
| Business data (runs, documents, canvases …) | | ✓ with `tenant_id` on every row |
| Where each tenant's data is stored | decides mode per plan; can create schemas and databases | runs its migrations there |
| Audit of identity, membership and role changes | ✓ | records its own business actions, and writes those an admin should see to the organisation's log ([agents guide §6](agents.md#6-human-oversight-and-your-apps-own-actions)) |
| App settings per user | | ✓ in its own table keyed by `user_id` |

If you are about to build a screen for inviting people, changing someone's role or creating an organisation: stop,
link to the Matura portal instead (§9).

## 3. Shape of a Matura-ready app

```
 browser ──OIDC──► Matura sign-in (Keycloak)
    │  access token (tid, wid, roles, perms, ver)
    ▼
 ┌──────────────────────── your app ──────────────────────────┐
 │ 1. verify token (JWKS, issuer, audience = your client id)  │
 │ 2. Principal { user, tenant, workspace, perms }            │
 │ 3. require_permission("doc.edit")                          │
 │ 4. tenant session: connect to the tenant's placement, set  │
 │    matura.tenant_id for the transaction                    │
 │ 5. business logic on your tables (tenant_id on every row)  │
 │                                                            │
 │ POST /matura/events  ◄── signed webhooks (changes)         │
 │ feed reader at start-up and hourly ◄── change feed         │
 │            both write matura_* tables by version           │
 └────────────────────────────────────────────────────────────┘
```

Two rules make it fast and robust (doc 17): **the request path never calls Matura** (the token and the local tables
are enough), and **the app keeps working when Matura is down** (tokens stay valid until they expire; events queue
and the feed catches up).

### Registering the app

Start with a manifest that works, then change its permissions and roles to yours:

```sh
matura app init --name "Notes" --redirect https://notes.example.com/auth/callback   # --confidential: a server-side app
```

It writes `matura.yaml`, and `matura.schema.json` beside it, by which an editor with a YAML language server completes and
checks the manifest. It asks nothing, needs no Matura, and replaces no file without `--force`. Storage
(`tenancy`, `services`, `data`) and `events` are added when you need them. `matura app schema --out matura.schema.json`
renews the schema after an upgrade.

An installation operator registers your app from its manifest, and applies it again whenever it changes: in the portal
(**Installation → Apps**, [portal](portal.md#the-operator-area)), or from a script or pipeline with `matura app apply`:

```sh
go build -o matura ./cmd/matura                       # needs Go 1.27
export MATURA_URL=https://matura.example.com
./matura login                                        # in a pipeline: MATURA_TOKEN (kubernetes.md, "Scripts and CI")
./matura app apply --dry-run matura.yaml              # what would change; stores nothing
./matura app apply matura.yaml                        # register or update
```

```text
notes: updated
  changed  name: "Notes" -> "Notes 2"
  added    roles.editor: {"name":"editor","permissions":["note.write"]}
  role editor added: note.write
```

The file is YAML or JSON (`-` reads standard input) holding what `PUT /admin/v1/apps/{slug}` takes, with its `slug`
([its schema](../contract/manifest.schema.json)); an unknown setting is refused. Several files may be
given: all are read before the first is sent. Applying the same manifest again changes nothing and says `no changes`.
A role edited in Matura is reported as kept, not overwritten. `--json` prints Matura's answers as a JSON array. Exit
status: 0 applied or nothing to change, 1 Matura refused a manifest or its client (the others are still applied),
2 anything else (usage, an unreadable file, Matura or Keycloak unreachable, not signed in as an operator). On a
development installation (`MATURA_AUTH=dev`) set `MATURA_DEV_USER` to any UUID instead of a token.

**The app's sign-in client.** Applying a manifest creates it in Keycloak under `client_id` (default: the slug) and
keeps it in step: authorization code with PKCE (`S256`), your `auth.redirect_uris` and
`auth.post_logout_redirect_uris`, `auth.web_origins` (unset: the origins of the redirect URIs for a public client,
none otherwise), no realm roles in its tokens, and Matura's token mapper; your app is the audience of its tokens
([technical specification §6.2](../spec/02-technical-specification.md#62-the-apps-keycloak-client-rl-1)). A `*` may
only end a redirect URI's path. Two more settings save code in the app: `auth.claims` (roles and permissions also under
a claim name your login library already reads, always inline) and `auth.backchannel_logout_uri` (Keycloak tells your
app when a session ends); see [integration profiles](integration-profiles.md#claims-under-your-own-names-and-sign-out-from-keycloak). For a confidential client (`public_client: false`) the secret is printed **once**, by
the apply that makes the client: put it in your secret store at once. In a pipeline, give `--secrets-file PATH`: new secrets
are written there (`{"<slug>": {"client_secret", "webhook_secret"}}`, readable by you only) and not printed. Without
it, an apply that would make a secret where the output is not a terminal, or is `--json`, applies nothing and exits 2
(`--show-secrets` prints them all the same). Other settings you
make on the client in Keycloak stay.

**The webhook endpoint.** Name where your events go in the manifest, `"events": {"webhook_url": "https://…"}`
([integration profiles](integration-profiles.md#the-webhook-address)), and the apply makes the endpoint and prints its
signing secret **once**, as for a confidential client: store it with `MATURA_WEBHOOK_SECRET`. Applying again changes
nothing and a new address changes the same endpoint; taking the line out deletes nothing.

A client that already exists, made by hand, is **left as it is** and reported: it needs the `matura-token-mapper`, an
audience mapper for itself and your redirect URIs, as before. To hand such a client to Matura, delete it and apply
again (users sign in again, a confidential client gets a new secret). An installation whose maturad has no Keycloak
admin access says so; create the client yourself.

## 4. Pick your integration level

You can adopt Matura in steps; each level works in any language (ADR 0009).

| Level | You get | You build |
|---|---|---|
| 0 Gateway (planned, not built) | sign-in and tenant headers with no code change | trust only the gateway; read `X-Matura-*` headers |
| 1 Sign-in | users, tenants, roles and permissions on every request | the [sign-in kit](../integrate/README.md) mounted in your app (or an OIDC login and a JWT check), `perms` checks |
| 2 Directory | names, emails and members of people who are not signed in; removals | contract tables, one webhook endpoint, a feed reader |
| 3 Data placement | tenants on shared, schema or database storage, created by Matura or by you | ask for the placement, route connections yourself (§7.3), migrate on `placement.provisioned` |

You can say which level your app is at with `integration.profile` in the manifest (`oidc`, `directory` or
`placement`): Matura shows it to operators and to the organisations that use the app, with what it guarantees and, for the
first two, that the app is "protected at the door only" unless the isolation level shows more
([integration profiles](integration-profiles.md)).

One installation is one region. Matura does not move or copy an organisation's records between regions; for a second
region, run a second installation. An app's own data is where the app's database is. The
`region` of a database server that an operator registers is a label: Matura does not choose or refuse a server by it.

Most apps want level 2: any screen that lists people ("assigned to", "created by", a members picker) needs it.

### What each SDK has

[Python](../../sdk/python/README.md) (3.11 or later), [TypeScript](../../sdk/typescript/README.md) (Node.js 20 or
later, `import` and `require()`) and [Go](../../sdk/go/README.md) (1.26 or later). The Go SDK's PostgreSQL parts are
the optional package `maturapg`, which is the only one that builds pgx.

| Feature | Python | TypeScript | Go |
|---|---|---|---|
| Sign people in: the kit of [contract §13](../spec/03-app-integration-contract.md#13-the-sign-in-kit) (session, refresh, switching, sign-out, second factor) | `matura.signin`, for FastAPI | `@matura/sdk/signin`, for Express, Next.js and any server with fetch's `Request` | `maturasignin`, for `net/http` |
| File to copy or give to a coding agent | [fastapi.md](../integrate/fastapi.md) | [nextjs.md](../integrate/nextjs.md), [express.md](../integrate/express.md) | [go.md](../integrate/go.md) |
| React components: user menu, organisation switcher, `useUser()` | with [`@matura/react`](https://github.com/marunsct/Platform/tree/main/sdk/react) | with `@matura/react` | with `@matura/react` |
| Verify tokens, check permissions, revoked tokens | yes | yes | yes |
| Require a role or tenant role | no | no | yes |
| Web framework | FastAPI dependencies | Express and Connect middleware, Next.js route handler | `net/http` middleware |
| The request's principal | dependency | `currentPrincipal()` (`AsyncLocalStorage`) | request context |
| Webhook receiver | FastAPI routers | `webhookHandler` | `WebhookHandler` |
| Contract tables, change feed, one or every tenant's storage | SQLAlchemy: PostgreSQL, SQLite | your driver: PostgreSQL, SQLite | `maturapg`: PostgreSQL |
| Pruning of `matura_inbox` during catch-up | yes | yes | yes |
| Transactions routed and scoped to a tenant | `matura.db` (SQLAlchemy) | `TenantClients` (`pg`) | `maturapg.TenantPool` |
| Names and logins for a tenant's cache (Valkey) | `TenantCaches` (redis-py) | `TenantKeys` (your client) | `TenantKeys` (your client) |
| Celery for many tenants | yes | no | no |
| Migrations in every tenant's storage | `matura-migrate` | no | no |
| Data placement, bindings, resource permissions, the user's organisations | yes | yes | yes |
| Entitlements, usage, quotas, with a cache | yes | yes | yes |
| Field encryption under tenant keys (same values in all three) | yes | yes | yes |
| API errors typed by problem, retries that honour `Retry-After` | yes | yes | yes |
| Synchronous API client | `SyncMaturaAPI` (not the permission calls) | no | calls block |
| Sign-in in the browser, for [organisation portals](portals.md) | no | `@matura/sdk/portal` | no |
| Test helpers | `matura.testing` | `FakeIssuer` | `maturatest` |

## 5. Identity: design rules

1. **Use Matura's user id everywhere.** `sub` in the token is `matura_user.id`. Never key anything on email; emails
   change and get reused.
2. **No local passwords, no local sign-up.** Sign-in is an OIDC redirect with PKCE (browser) or the client-credentials
   grant (services). Remove old login code once migrated; keep it behind a flag for one release at most.
3. **Short-lived tokens, no sessions of your own that outlive them.** Access tokens live 5 minutes; refresh through
   the OIDC client library. If you keep a server-side session, store the refresh token, not user data. **A browser
   app asks for no `offline_access` scope**: with it the sign-in server keeps no browser session, so switching tenant
   or opening the portal asks for the password again, and the ordinary refresh token renews silently without it.
   **Closing access is yours too** for whatever runs without a user's token (your own API keys, share links,
   webhooks, schedules): refuse it while the tenant is not `active` or has your app disabled (`tenant` and
   `tenant_app` events). And create nothing from a token older than a change you have applied (compare its `ver` with
   your copy), or a removed member's still-valid token brings their membership back.
4. **Machine callers are users too.** Background workers and other services use their own client credentials; the
   token's `azp` names them and `perms` limits them. Never reuse a human's token in a job.
5. **Tenant switching is a new token.** To change tenant, refresh with the form parameter `matura_tenant=<slug>`
   (no redirect; a refusal says why), or redirect to sign-in with it; never accept a tenant id from a request header
   or body as the source of truth. If your app can be open in several tabs, send `matura_tenant` with every refresh
   and compare `tid` afterwards. Everything an app sends and every refusal: [contract
   §2.4](../spec/03-app-integration-contract.md); the recipes: [§9.1](#91-choosing-and-switching-organisation).
6. **A person in several organisations is asked.** When your authorisation request names none, the sign-in shows a
   page to choose one, once per sign-in session. `matura_tenant=@choose` shows it again (a "Switch organisation"
   button); `matura_tenant=@last` never shows it and gives the organisation used last.
7. **Handle a refused token.** A code exchange or refresh may answer `access_denied`; `error_description` says why.
   On `mfa_required` redirect with `acr_values=2&matura_tenant=<slug>` (the organisation requires a second factor);
   on `session_expired` sign in again with `matura_tenant`; on `not_a_member`, `tenant_suspended`,
   `tenant_pending_deletion` or `app_not_enabled`, let the person choose another organisation
   (`matura_tenant=@choose`).

## 6. Authorisation: design rules

1. **Declare permissions, not roles.** Your manifest lists the actions your code checks, named `resource.action`:

   ```yaml
   slug: docs
   name: Docs
   auth: { redirect_uris: ["https://docs.example.com/callback"], public_client: true }
   permissions:
     - { name: doc.read,    description: Open documents }
     - { name: doc.edit,    description: Edit documents }
     - { name: doc.share,   description: Share outside the workspace }
     - { name: billing.view, description: See invoices }
   roles:                     # starter roles only; operators edit them in Matura
     - { name: editor, permissions: [doc.read, doc.edit] }
     - { name: viewer, permissions: [doc.read] }
   default_role: viewer       # offered for everyone when an app is enabled; never granted by itself
   owner_role: editor         # held by the organisation's owners without a grant
   tenancy: { modes: [shared], managers: [platform] }
   ```

   **Who holds which role.** Access to your app is only through roles. `owner_role` is the role an organisation's
   **owners** hold without a grant; nobody else holds a role they were not given (admins included: theirs are grants
   like anyone's). `default_role` is the role Matura suggests where an admin picks one, and the role offered for
   everyone when an organisation enables the app; it is given only if they choose so, and never when it holds every
   permission (`"*"`, or the owner role), so make it a small one. Everyone else's roles come from grants, made by hand, by a role collection, an
   invitation, a sign-up link or a directory group; the token and the contract tables cannot tell these apart.

2. **Check `perms` in code, never role names.** Roles are renamed and edited in Matura; permissions are stable
   because your code defines them. `"*"` means everything.

   ```python
   @app.post("/docs/{id}/share")
   def share(id: UUID, p: Principal = matura.require_permission("doc.share")): ...   # matura = MaturaFastAPI(verifier)
   ```

3. **Check on the server, hide in the UI.** The UI may hide a button when `perms` lacks it; the API must still refuse.
4. **Keep permissions coarse enough to understand.** 10–40 per app is typical. Above 40 a token carries `perms_ref`
   and the SDK reads the role table instead: give the verifier the source (`RolePermissions` in the SDK's README), or
   permission checks answer 500 for such a token.
5. **Simple record rules stay in your code.** "Only the author may delete a draft" is a check on your own data
   (`created_by = p.user_id`). Sharing per record (folders, documents, projects shared with people and groups) goes
   to Matura's resource permissions (§6.1).
6. **Never widen a permission by renaming it.** Add a new permission, ship code that checks it, then remove the old
   one; the manifest refuses removals that a role still uses.
7. **Handle a token with no roles.** A member of an organisation that enabled your app may hold no role in it:
   `roles` and `perms` are empty. Do not assume every member can at least read. Answer such a person with a page that
   says they have no access and whom to ask (an admin of their organisation), not with an error or an empty app.

### 6.1 Resource permissions (OpenFGA)

When "may Ana edit this document?" depends on the document — who owns it, which folder it is in, who it was shared
with — declare an authorization model in the manifest and let Matura answer. Matura runs
[OpenFGA](https://openfga.dev) (optional in an installation; without it these calls answer 501) and keeps
Matura's own facts there for you: who belongs to the tenant with which tenant role, which workspace belongs to the
tenant, and who holds which of your app roles.

```yaml
authorization:
  model: |
    model
      schema 1.1

    type user

    type folder
      relations
        define tenant: [tenant]
        define owner: [user]
        define viewer: [user, role#assignee] or owner or member from tenant

    type document
      relations
        define parent: [folder]
        define owner: [user]
        define editor: [user, group#member, role#assignee] or owner
        define viewer: [user, user:*] or editor or viewer from parent
```

Your model can use Matura's types without defining them: `user`, `group#member`, `tenant` (relations `owner`,
`admin`, `billing`, `member`), `workspace` (`tenant`, `member`, `admin`) and `role#assignee` — `role:editor` is
everyone granted your `editor` role in the tenant, `role:editor@<workspace id>` those granted it in one
workspace. (You may restate `type user` or `type tenant` so the model also runs in the OpenFGA playground, but not add
relations to them.)

Rules:

1. **Write tuples when your data changes.** Creating a document in a folder writes `folder:f1 parent document:d1`
   and `user:<creator> owner document:d1`; sharing writes `user:<id> viewer document:d1`; deleting the document
   deletes its tuples. Writes and deletes can be repeated safely, so put them next to your own transaction and retry
   on failure (or write them from an outbox of your own).
2. **Always pass the tenant.** Every call names the tenant from the token's `tid`. Ids only need to be unique
   inside a tenant: Matura prefixes every object with the tenant, so two tenants' `document:1` are different objects
   and no call can reach another tenant's tuples.
3. **Check on the server, before the data leaves.** `check` for one record, `batch_check` for a page of rows,
   `list_objects` for "everything Ana can see" (capped at 1000; for big lists filter in SQL by what the user can
   reach instead). Pass `fresh` right after writing a tuple you are about to rely on.
4. **Keep `perms` for actions, tuples for records.** The token says whether Ana may share documents at all
   (`doc.share`); OpenFGA says whether she may share *this* one. Check both.
5. **Don't mirror memberships yourself.** Matura writes `tenant`, `workspace` and `role` tuples from its own
   records within seconds of a change and removes them when someone leaves; apps cannot write those types.

```python
api = MaturaAPI(base_url, "notes", client_id, client_secret)
await api.write_relations(p.tenant_id, writes=[(f"user:{p.user_id}", "owner", f"document:{doc.id}"),
                                               (f"folder:{folder.id}", "parent", f"document:{doc.id}")])
if not await api.check(p.tenant_id, f"user:{p.user_id}", "editor", f"document:{doc_id}"):
    raise HTTPException(403)
```

The same calls exist in the TypeScript (`api.check`, `api.batchCheck`) and Go (`client.Check`,
`client.BatchCheck`) SDKs, and as plain HTTPS (`POST /v1/apps/{app}/tenants/{tid}:check`, contract §11).

## 7. Data: design rules

### 7.1 Every tenant-owned table

```sql
CREATE TABLE docs (
    tenant_id    uuid NOT NULL REFERENCES matura_tenant(id),
    workspace_id uuid NOT NULL,
    id           uuid NOT NULL DEFAULT gen_random_uuid(),
    title        text NOT NULL,
    created_by   uuid NOT NULL REFERENCES matura_user(id),
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, workspace_id) REFERENCES matura_workspace(tenant_id, id)
);
CREATE INDEX docs_ws ON docs (tenant_id, workspace_id, created_at DESC);

ALTER TABLE docs ENABLE ROW LEVEL SECURITY;
ALTER TABLE docs FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON docs
  USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid);

CREATE TABLE doc_comments (
    tenant_id  uuid NOT NULL,
    doc_id     uuid NOT NULL,
    id         uuid NOT NULL DEFAULT gen_random_uuid(),
    body       text NOT NULL,
    author_id  uuid NOT NULL REFERENCES matura_user(id),
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, doc_id) REFERENCES docs(tenant_id, id)  -- a comment cannot point into another tenant
);
```

Rules behind it:

1. `tenant_id` on every tenant-owned row, in **every** mode, so a tenant can later move between modes.
2. Composite keys `(tenant_id, id)` and composite foreign keys, so children cannot cross tenants.
3. People columns reference `matura_user(id)`.
4. Indexes lead with `tenant_id`.
5. Row-level security in shared mode, set per transaction with `set_config('matura.tenant_id', …, true)`.
   `nullif(current_setting(…, true), '')` is NULL when nothing is set (a connection that had a setting before reads
   it back as an empty string), so a forgotten tenant returns **no rows**, not all.
6. The app connects as a role **without** `BYPASSRLS` that owns no tables; migrations run as the owner role.
   One role for both means no isolation: the SDKs check the role on first use and log an error (`CheckRuntimeRole`).
7. Tables that are not tenant-owned (feature catalogues, country lists) have no `tenant_id` and no policy; keep them
   few and obviously global.

### 7.2 Don't

- Don't add columns to `matura_*` tables. Put app-specific user data in your own table:
  `docs_user_settings(tenant_id, user_id, theme, …)`.
- Don't write to `matura_*` tables yourself; only the SDK's apply (or your level-2 receiver) does, by version.
- Don't join across tenants in application queries. Cross-tenant reports belong to operator tooling with an
  explicit operator scope.
- Don't cache anything per user without the tenant in the key: `cache_key = f"{tenant_id}:{user_id}:…"`.
- Don't put tenant data in global object-storage paths: use `s3://bucket/<tenant_id>/…` and check the prefix.

### 7.3 Storage modes

Write the app once; the mode changes only where the connection goes.

| Mode | Use for | Your app does |
|---|---|---|
| `shared` | most tenants, free and standard plans | one connection pool; `set_config` each transaction; policies on every tenant-owned table |
| `schema` | larger tenants wanting their own tables and login without many databases (not private notifications or locks, below) | connects with the tenant's credentials, whose role starts in its schema |
| `database` | enterprise tenants; with a dedicated plan, a server of their own | one small pool per tenant database, closing idle ones |

**What `schema` mode does not separate.** Each tenant's rows are closed to the others, but the tenants share one
database, and Postgres cannot divide these (in `shared` mode the same holds):

| Crosses tenants | Do |
|---|---|
| `LISTEN` / `NOTIFY`: every tenant's connection receives what is sent on a channel it listens to | put the tenant in the channel name (`changed_<tenant id without hyphens>`) and in the payload, check it on receipt, and send ids, not content |
| advisory locks: one tenant's lock blocks another's with the same key | put the tenant in the key: `pg_try_advisory_xact_lock(hashtextextended(:tenant_id \|\| ':nightly', 0))`; do not read anything into who holds it |
| table and column names, row estimates and table sizes: readable by every tenant's role | put nothing confidential in names; do not offer tenants SQL |

Treat channels and lock keys as public. Where a tenant must not be able to observe another this way, use `database`
mode (the operator sets it on the tenant's plan, `data_mode_required: database`). Database and role names, and which
advisory lock keys are held, can still be listed by any role on the same server: a plan with `dedicated: true` gives
the tenant a server of its own (technical specification §7.9.6).

The SDK does this routing for platform-managed storage. In Python:

```python
tenants = TenantRouter(MaturaAPI(...))                  # matura.db, one per process
matura = MaturaFastAPI(verifier, tenants=tenants)
matura.install(app)

@app.get("/docs")
async def docs(db: AsyncSession = Depends(matura.tenant_session)):
    return (await db.execute(select(Doc))).scalars().all()
```

In Go:

```go
tenants := maturapg.NewTenantPool(matura.NewClient(url, "docs", secret), "docs", nil)
err := tenants.WithPrincipalTenant(r.Context(), func(tx pgx.Tx) error { … })
if matura.WriteTenantError(w, err) { return }
```

In TypeScript, with `pg`:

```ts
const tenants = new TenantClients({ api, app: "docs", Pool: pg.Pool });
const docs = await tenants.tenantClient(principal, async (db) => (await db.query("SELECT * FROM docs")).rows);
// catch: tenantProblem(err) gives the answer for a tenant that cannot be served
```

The session is a transaction for the caller's tenant: shared mode sets the tenant for your policies, schema mode the
`search_path` (the tenant's schema, then `public` for your extensions), database mode connects to the tenant's database. A tenant whose placement is not ready gets
`503 tenant-not-ready`, a suspended one `403 tenant-suspended`; pass your events to `tenants.handle_event` so both
take effect at once (without that, within a minute; `tenants.HandleEvent` in Go, `tenants.handleEvent` in
TypeScript). Options and limits: the SDK's README and technical
specification §7.5. App-managed storage you connect to yourself.

Who creates the storage is the **manager**: `platform` (Matura creates the database or schema and a role for it,
and hands your app the credentials) or `app` (you create it and register it with Matura). Prefer `platform` unless
you already run per-tenant databases. A tenant's mode is fixed when it enables the app: changing its plan moves no
data.

**Who says the storage is ready.** If you keep the data yourself in shared tables (`managers: [app]`, mode `shared`, a
Postgres service), there is nothing to prepare per organisation, and Matura marks the storage `ready` when an
organisation enables your app: the tile in the launcher does not wait and you need not call `:ready`. This is the
default for that combination, also with no `tenancy` section (applying the manifest writes `"ready": "auto"` into the
form Matura keeps; for a manifest applied before this setting existed Matura waits for your `:ready` for
`MATURA_APP_READY_GRACE` (default one hour) and then marks the storage ready, labelled "assumed ready"; apply the
manifest again to end that wait); write `"ready": "auto"` to say it, or `"ready": "app"`
if you do prepare something per organisation (a schema, seed data) and want the tile and `tenant-not-ready` to wait for
your `:ready`; Matura never assumes `app` storage ready, however long it waits. `auto` is refused for any other mode or manager and for non-Postgres services. Deleting is different:
Matura never assumes your data is gone, so keep calling `:deleted` when an organisation is deleted. An app that
integrates nothing and never calls `:deleted` leaves every deleted organisation's binding `retiring` until an operator
confirms, binding by binding, that the data is gone.

**Without an SDK's routing** (another language, or storage you manage), your app:

1. Reads the placement (`GET /v1/apps/{app}/placements/{tid}`) and serves the tenant only when it is `ready`;
   otherwise answer `503` with `Retry-After`. Cache it and refresh on `placement.*` events.
2. For `platform` storage, asks for credentials (`POST …/placements/{tid}/credentials`), keeps them in memory, asks
   again at `expires_at` and, since Matura replaces passwords in place, whenever the database refuses a login
   (`28P01`, `28000`; then retry the connection), and connects to the `host`, `database` and `user`
   returned. If you set `search_path` yourself in schema mode, use the returned one, followed by `public` for your
   extensions.
3. In every mode sets `matura.tenant_id` in each transaction (Go: `maturapg.WithTenant`). In shared mode this and your
   policies are the whole boundary between tenants, and every tenant's credentials are the same two roles.
4. Refuses a suspended tenant (`matura_tenant.status`). The credentials call answers `409 tenant-suspended`, and
   `409 conflict` for a moment after a resume. For a schema or database tenant Matura also disables its role and ends
   its sessions, within seconds, so drop that tenant's pool and ask again after it resumes; in shared mode nothing but
   your check stops it.

**What the operator can set.** A plan can require a mode; ask for a server of the tenant's own (`dedicated`, with
database mode: the placement waits until the operator assigns the server); and limit a tenant's role
(`limits.postgres`: connections, enforced by the server; statement and idle-in-transaction timeouts, which are
defaults your sessions can change: the Python migration helper does for its own, and another migration tool should
set `statement_timeout = 0`). Limits do not apply to shared
mode. To use Postgres extensions such as `pg_trgm` or `vector`, list them in `tenancy.extensions`; the operator must
allow each, and they are created when a tenant's storage is, so list them before tenants enable the app (technical
specification §7.7).

**More than one Postgres store.** Besides `tenancy` (the store named `main`), a manifest may list `services`, each of
kind `postgres` with its own `modes`, `default`, `manager` and `extensions`; each tenant then gets a binding per
service, with storage and logins of its own, announced by `matura.binding.*` events that name the service. The
contract tables, `pmode` and the placement API stay about `main`. A tenant is ready for your app when all its bindings
are, and deleting a tenant waits until you confirmed each (technical specification §7.9). For those services call
`/v1/apps/{app}/bindings` (SDK: `bindings`, `binding_credentials`, `binding_ready`, `binding_deleted`) and connect and
migrate with your own code: the SDK routers and the migration helper cover `main` only. The credentials use the Service
Binding key names, with a ready `uri`. Upgrade every `maturad` replica before you apply a manifest with `services`.

**A cache or queue on Valkey.** A service of kind `valkey` (Valkey, or Redis 7 or newer) gives each tenant a part of an
instance the operator registered:

```yaml
services:
  - name: cache
    kind: valkey
    modes: [shared, tenant]
    default: shared
    manager: platform
```

Use the SDK's helper, and **start every key and channel with it**:

```python
caches = TenantCaches(api, service="cache")      # pip install matura[cache]; one per process

async with caches.for_tenant(principal) as cache:
    await cache.client.set(cache.key("greeting"), "hello", ex=60)
    await cache.client.publish(cache.channel("events"), "changed")
```

Go (`matura.NewTenantKeys(client, "notes", "cache", nil)`) and TypeScript (`new TenantKeys({api, app: "notes"})`) give
the same names and the login for your own client library. Without an SDK, ask for credentials
(`binding_credentials(tenant, "cache")`), connect with `uri`, and start every name with the `key_prefix` of that
answer. Give the helpers your Matura events (`handle_event`), so that a suspension takes effect at once; otherwise it
takes up to a minute in `shared` mode. What the two modes give you:

| | `shared` | `tenant` |
|---|---|---|
| Login | one for all your shared tenants | one per tenant |
| Who keeps tenants apart | **your code, by using the prefix**. A hand-built key reaches another tenant's data; Valkey will not stop it | Valkey: the tenant's login cannot read, write, list, subscribe or publish to, flush or script across anything outside its prefix |
| Connections | one pool | one per tenant |
| While a tenant is suspended | Matura refuses its credentials call. Connections and the login keep working: refuse the tenant yourself (`matura_tenant.status`) | its login is turned off and its connections closed, within seconds |

In both modes your login reaches no other app, no other service of yours and, in `shared` mode, none of your tenants
that have logins of their own. Call `…/credentials` without a tenant for work that belongs to none; it exists once a
tenant is in `shared` mode.

What your logins cannot do, in either mode:

- `SCAN` and `KEYS`, also within your own prefix: keep a set of the keys you need to list. A library that scans (for
  "delete by pattern") does not work.
- `FLUSHDB`, `FLUSHALL`, `INFO`, `CONFIG`, `DBSIZE`, `RANDOMKEY`, `PUBSUB`, `FUNCTION`, `MONITOR`, client-side caching
  (`CLIENT TRACKING`) and keyspace notifications.
- `PSUBSCRIBE` other than your own whole pattern, letter for letter: `<key_prefix>*` for a tenant login; for the shared
  login the app binding's `key_prefix` followed by `*`, which receives the messages of all your shared tenants: in
  `shared` mode subscribe to channels by name.
- `SORT` with `BY` or `GET`.

Lua scripts run, and each command in them is checked like your own; name every key and channel with the prefix. On a
cluster the prefix is a hash tag, so one tenant's keys share a slot; use a cluster client. Ask for credentials again at
`expires_at` and whenever Valkey answers `WRONGPASS`: passwords are replaced in place and open connections go on.
When a tenant is deleted, call `…:deleted` when your app is done with it; Matura then removes its keys. A shared
instance divides nothing: another tenant's heavy use or long script slows you, and a full instance evicts or refuses
writes for everyone.

**Background jobs with Celery (Python).** Name the services in the manifest; a `celery` service gets no binding of its
own:

```yaml
services:
  - name: queue
    kind: valkey
    modes: [shared, tenant]       # shared is required: Celery logs in with the app's shared login
    manager: platform
  - name: jobs
    kind: celery
    broker: queue
    results: queue
    database: main
```

```python
from matura.celery import MaturaCelery                   # pip install matura[celery]

api = SyncMaturaAPI(url, "notes", client_id, client_secret)
jobs = MaturaCelery("notes", api=api, broker="queue", results="queue", database=SyncTenantRouter(api))

@jobs.task
def digest() -> None:
    with jobs.session() as db:                           # the tenant's data, as in a request
        ...

with jobs.acting_for(principal):                         # in a request handler
    digest.delay()

jobs.conf.beat_schedule = {"digest": {"task": "matura.for_each_tenant", "schedule": 3600.0,
                                      "args": ["notes.tasks.digest"]}}
```

Run `celery -A notes.tasks worker` and one `celery beat` as usual. Do not set `CELERY_BROKER_URL` or
`CELERY_RESULT_BACKEND`; the address and login come from the binding.

- A task runs for the tenant it was published for, and what it publishes does too. Publishing without a tenant is
  refused; declare work that belongs to none with `@jobs.task(tenantless=True)`. Never pass the tenant as an argument.
- The worker drops (does not run) tasks of suspended and deleted tenants, within a minute of the change, and waits for a
  tenant that is not ready. With `database=` it also reads `matura_tenant`, so keep the contract tables, or pass
  `check_contract=False`.
- Tasks can run twice (a lost worker, a task longer than the visibility timeout with `acks_late`): make them safe to
  repeat. A retry because the tenant could not be checked counts against the task's retries.
- Keep one chord, chain or group to one tenant.
- Return a task's result to a user only after checking that the task is their tenant's: ids are not scoped.
- Test with `with jobs.eager(fake_principal):`, which needs neither a broker nor Matura.
- For tenants on dedicated plans, `dedicated_queues=True` publishes their tasks to `t.<tenant-id>`: run a worker with
  `-Q t.<tenant-id>` for each, or their tasks wait.

**Who could forge a task.** The tenant travels in unsigned message headers. Another app cannot reach your broker, and
neither can a tenant that has a Valkey login of its own. Anyone with your app's client secret or shared Valkey login
can publish or replay a task for any of your tenants, see task arguments, revoke tasks and stop workers; the worker only
refuses tenants that do not exist, do not use your app or are suspended or deleted. So give the broker a service of its
own (not your cache), give the client secret only to processes that need it, and check permissions where you publish:
a task carries a user id but no permissions. A cluster instance cannot be a broker, and the queues of all tenants,
including those with logins of their own, are in your app's key space.

**Operators: registering a Valkey instance.** Run the server with:

- an ACL file (`aclfile /path/users.acl`): Matura saves its users there, and refuses a server without one, since they
  would be gone after a restart. `ACL SAVE` rewrites the file, so load your own edits (`ACL LOAD`) before Matura's next
  change;
- a default user that has a password or is `off`. Matura refuses a server anybody can reach without logging in. Give
  apps' networks no other credentials than theirs;
- an administrator for Matura, which can do anything it likes with ACLs, so guard it like any administrator:
  `ACL SETUSER matura-admin on >… ~* -@all +acl +client|kill +client|list +select +scan +unlink +info +config|get
  +command|info +cluster|nodes +ping`. On a cluster or with replicas the same user, password and ACL file setting on
  **every** server: users are not replicated, Matura makes them on each, and it must reach each at the address the
  primary or the cluster announces (with `verify-full`, the certificate must name that address);
- eviction and memory settings you choose: they apply to all tenants together.

Register it (`POST /admin/v1/service-instances` with `kind: valkey`; `sslmode` defaults to `verify-full`, with
`maturad`'s system certificate roots) and run `…/{id}/test`. A plan can require `tenant` mode
(`limits.services.valkey.mode`) and an instance of the tenant's own (`.dedicated`; assign it with
`PUT /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}/instance`). Managed services that refuse `ACL SETUSER`,
`ACL SAVE` or `CONFIG GET` cannot be used; none was tested. Limits to know:

- A replica that is disconnected while Matura changes a user gets the change at the next hourly drift check. If it is
  promoted before that, a suspended tenant's login may work on it for up to that hour.
- While a server of the instance is unreachable, new bindings, rotations and drops on it wait; remove a node that is
  gone for good (`CLUSTER FORGET`).
- Deleting a tenant scans the whole keyspace of each primary for its prefix.
- Back up the data yourself, and the ACL file with it.

### 7.4 Migrations

- Run migrations per placement, as the role that owns the tables. In Python, run
  `python -m matura.migrate --all-tenants --alembic alembic.ini` at each release (it creates the contract tables,
  upgrades every tenant's storage and reports new placements ready; one failing tenant does not stop the others), and
  pass `placement.provisioned` events to `Migrator.handle_event` for new tenants. The SDK's README shows the
  `env.py` this needs. In other languages, do the same with your tool: for each tenant, credentials with
  `{"purpose": "migrate"}`, migrate, `:ready`.
- In shared mode the owning role is subject to `FORCE ROW LEVEL SECURITY` too: a data migration must set
  `matura.tenant_id` tenant by tenant, or it changes no rows without saying so.
- Use **expand and contract**: tenants upgrade one after another, so old and new code run against both shapes for a
  while. Add a column nullable, backfill, then make it required in a later release.
- Report readiness: call `POST /v1/apps/{app}/placements/{tid}:ready` after migrating a new placement, and serve the
  tenant only after that.
- A suspended tenant gets no credentials (`409 tenant-suspended`): skip it and migrate it when it resumes. In shared
  mode the tenants share one database, so migrating through any active one covers it.

### 7.5 Declaring what you hold: the data map

In the `shared` mode Matura cannot see which of your rows belong to an organisation, so it cannot check that a deleted
organisation's rows are gone. Declare them in the manifest's `data` block, keyed by the Postgres service (`main` for
most apps): each table that holds an organisation's rows, and how a row is tied to the organisation.

```json
"data": {
  "version": 1,
  "services": { "main": {
    "tenant": { "type": "text" },
    "session": { "matura.tenant_id": "{tenant_id}" },
    "protection": "rls",
    "tables": [
      { "name": "project",  "column": "org_id" },
      { "name": "workflow", "column": "project_id", "parent": "project" },
      { "name": "checkpoints", "column": "thread_id", "parent": "thread", "link": "soft",
        "protection": "app", "reason": "a library's own table" },
      { "name": "store", "column": "prefix", "starts_with": { "before": "org:", "separator": "." } },
      { "name": "audit_log", "column": "org_id", "keep": { "column": "action", "in": ["delete_organization"] } }
    ],
    "shared": [ { "name": "app_user", "reason": "people, shared between organisations" } ]
  } },
  "outside": [ { "what": "Traces sent to the tracing tool a project chose", "who": "customer" } ]
}
```

- A table is tied **directly** (`column` holds the organisation's id), **through a parent** (`column` names a row of
  `parent`, by `parent_column`, default `id`, with a foreign key, or `"link": "soft"` when there is none), or by a
  **prefix** (`column` is `before` + id, or starts with `before` + id + `separator`). Chains of parents may be 8 links
  deep and must end in a direct or prefix table.
- Every other table of the schema goes in `shared` with a reason. A table in neither list makes every check
  `incomplete` until the map names it: add new tables to the map in the release that creates them.
- `session` holds the settings your row-level security policies read; Matura sets them in every transaction, so that
  the database itself shows only the one organisation.
- Names are compared exactly and always quoted: `Project` and `project` are different tables. No SQL is allowed
  anywhere in the block.
- `delete.by` says who deletes: `app` (the default: your code, confirmed with `:deleted`), `agent` (`matura data agent`
  beside your app), or `matura`: maturad deletes the organisation's rows itself, by your map once an operator approved
  it, with a delete login the operator registered (storage you manage) or the owner login it holds (shared storage it
  manages). With `matura` you do not call `:deleted` (a call is recorded and changes nothing); stop writing for an
  organisation once you receive `tenant.deleting`, or the deletion stops with rows left
  ([data map guide](data-map.md), section 15).
- **Matura may count after you say you deleted.** If an operator registers a read-only check login for your database,
  your `:deleted` call no longer finishes the deletion by itself: Matura counts the organisation's rows with your map
  and finishes only at zero. Until then the binding stays `retiring`, you get one `matura.binding.data_held` event
  (data: the binding, `run_id`, `result`, `totals`), and Matura counts again after a minute, then at up to an hour's
  distance, so if you finish later you need do nothing more. `:deleted` may carry `{"report": {"counts": {"projects":
  3}}}`, your own account of what you deleted (at most 200 entries; keys `a-z0-9_.-`; whole numbers): it is shown as
  yours, not as Matura's count. Keep any row that must stay (a record that proves the deletion) under `keep`, or its
  table under `shared`, so that it does not count as left.
- **Erasing one person uses the same map.** Mark the columns that name a person (`"person": {"column": "user_id",
  "erase": "delete"}` for rows that are the person's alone, `"erase": "clear", "clear": [...]` for rows others use)
  and, if they hold your own id of a person, say where Matura's id is (`people`). When a person is deleted, the same
  runner as for deletions erases their rows, one organisation at a time; without marks you erase them yourself on
  `user.deleted`, as before. Text that mentions a person by name is not found by any map
  ([data map guide](data-map.md), section 18).

Check the block with `matura data lint --manifest manifest.json`, and against a copy of your database with
`matura data plan` and `matura data check`. The [data map guide](data-map.md) has every field, the checks, and the
login to create for them; [ADR 0012 §3](../adr/0012-app-data-map.md#3-the-manifest-data-block) has the exact rules.

### 7.6 Encrypting sensitive fields: an extra layer, not the separation

The SDKs can encrypt single fields under a key of the organisation (`FieldCipher` in the Go, Python and TypeScript SDKs; in
another language call `POST /v1/apps/{app}/tenants/{tid}/data-keys` and `…/data-keys:unwrap` yourself, the `fields` section of
`docs/contract/test-vectors.json` has sample values). The app asks Matura for a data key of the organisation, encrypts
the value locally (AES-256-GCM), and stores the value with the data key sealed under the organisation's key inside it.
The tenant's id and an `aad` you choose (table, column, row id) are part of what is checked on decryption, so a value
only opens for the organisation and place it was made for. See [technical specification §9.2](../spec/02-technical-specification.md).

**When to use it.** For a few fields whose loss would hurt most, where you want them unreadable to people and tools that
see the database but not your app: a database administrator, a dump or a replica that leaves the building, a support
export, or a restore of an old backup on another server. Typical fields: API keys and tokens a customer gave you, national
ids, health notes, bank details, free text you promise to keep private. It also gives you **crypto-shredding**: when an
organisation is deleted, Matura destroys its keys, and the encrypted fields of that organisation can no longer be opened,
including in your own copies. With the organisation's own key (BYOK, in preview) the organisation can cut off access
itself.

**What it costs.** The field can no longer be searched, sorted, indexed, compared or summed in SQL; you decrypt in code,
one call per value, and the first value of an organisation needs a call to Matura (the cipher keeps keys in memory for a
short time, five minutes to an hour). If Matura cannot be reached or the organisation's key is not available, the field
cannot be read: plan for that screen to say so, not to fail. Choose the `aad` once and never change it: a changed `aad`
makes old values unreadable.

**What it does not cover.**

- **It is not tenant separation.** Put `tenant_id` on every table, force row-level security and filter in code, as in
  §7.1. Encryption comes on top of that, never instead of it: a field is only sealed per organisation, the row, the
  other columns and the table are not, and a bug that names the wrong organisation in both the query and the call still
  opens the value.
- **It does not protect against your own app.** The running app holds credentials that open any organisation's key.
  Someone who controls the app, its memory, its logs or its environment can read every field. So can Matura's
  installation operator, unless the organisation uses its own key.
- **Plaintext elsewhere is still plaintext.** Check logs, error reports, caches, search indexes, analytics, exports,
  queued messages and files for copies of the value, and never put one in a column the data map uses to find an
  organisation's rows, or in a key, a url or a table name.
- **It does not delete anything.** Rows stay until your deletion removes them; the data map and `:deleted` work as before,
  and the encrypted column is still a column the map must name. Shredding makes a deleted organisation's fields
  unreadable, but a backup taken before the deletion still holds the organisation's key, sealed by the installation, until
  the backup expires ([backup guide](backup.md#deleted-tenants-and-backups)); only the organisation's own key, which it
  destroys, gives full shredding.
- **It is not a reason to skip the isolation checks.** The conformance kit and the data map's database check test what the
  app's API and database do with the organisation's rows; they cannot see inside an encrypted field, and a passing run says
  nothing about how well you chose the fields.

## 8. Keeping the directory in sync (level 2)

1. Create the contract tables with the shipped SQL (`matura.contract.v1`) before your own migrations.
2. Expose one endpoint, for example `POST /matura/events`. Verify `Matura-Signature`, refuse anything older than
   5 minutes, skip ids already in `matura_inbox`, apply by version, answer 2xx quickly. Do slow work later.
   In shared mode, apply events and the feed as the role that owns the contract tables (platform-managed: credentials
   with `{"purpose": "migrate"}`); the runtime role sees and writes one tenant's rows per transaction.
3. Read the change feed at start-up and every hour from the stored cursor. If the cursor is too old (`410`), take a
   snapshot.
   **In `schema` or `database` mode** the contract tables are in each tenant's storage. Use `TenantSync` instead of
   steps 2 and 3 on one database: it writes every change to its tenant's storage, copies new and moved storage, and
   catches up a tenant whose storage was unavailable without holding up the others (technical specification §7.8).

   ```python
   sync = TenantSync(MaturaAPI(...), contract)                      # matura.tenantsync; one per process
   app.include_router(tenant_webhook_router(WEBHOOK_SECRET, sync))  # POST /matura/events
   report = await sync.catch_up()                                   # at start-up and at least hourly
   for tenant in report.retiring:                                   # delete its data, then placement_deleted
       ...
   ```

   Its webhook receiver acknowledges an event even when a tenant's storage cannot be written, so the periodic
   `catch_up` is not optional. Log or alert on `report.failed`. In Go it is `maturapg.TenantSync` with
   `maturapg.NewTenantWebhookHandler`; in TypeScript `new TenantSync({..., Client: pg.Client})` with
   `webhookHandler({secret, tenants})`.
4. React to events that matter to your logic:

| Event | Typical reaction |
|---|---|
| `membership.removed`, `user.deactivated` | unassign open tasks, stop scheduled jobs owned by the user |
| `user.deleted` | the row stays with name and email cleared, your foreign keys still work; erase what your own tables hold about the person, unless your data map marks it and Matura or its agent erases it ([data map guide](data-map.md), section 18) |
| `tenant.suspended` | stop background work for the tenant and close its database pool; sign-in is refused, but tokens already issued last up to 5 minutes |
| `tenant.deleting` | delete the tenant's data and objects, then call `POST …/placements/{tid}:deleted` (with a data map and a check login, Matura then counts; `binding.data_held` means rows remain: finish deleting) |
| `placement.provisioned` | run migrations on the new storage, then `:ready` |
| `app.role.updated` | nothing: new tokens carry the new `perms`; refresh `matura_app_role` for `perms_ref` |

Apply is idempotent and order-independent because of the version rule, so retries and duplicates are safe.

**Revoked tokens** (a member removed, a sign-out) are refused only by processes that have heard of the revocation;
the rest accept the token until it expires, at most 5 minutes after it was issued. A webhook reaches one replica, so
start the SDK's revocation poll in every process (contract §2.2): `go revs.Poll(ctx, client, "notes", 0, onError)` in
Go, `revs.poll(api, "notes", { signal })` in TypeScript, `asyncio.create_task(revs.poll(api))` in Python (`revs.poll_in_thread(api)` without an event loop).

## 9. User interface

1. **Sign-in button, not a sign-in form.** Redirect to Matura: with the sign-in kit, a link to `/auth/sign-in`.
2. **Tenant switcher.** The least work is a "Switch organisation" button that redirects with
   `matura_tenant=@choose`: with the kit, a form that posts `organisation=@choose` to `/auth/switch`. To draw your own,
   see §9.1; in React, [`@matura/react`](https://github.com/marunsct/Platform/tree/main/sdk/react) has one.
3. **People pickers read `matura_user` joined with `matura_membership`** for the current tenant; never call Matura
   on each keystroke.
4. **Link to the portal** for members, invitations, roles, SSO and security settings
   (`https://<matura>/portal/t/<slug>/members`; the tenant's id works in place of its slug). The kit's `/auth/me` gives the portal's address as `portal_url`.
5. **Explain refusals.** A 403 says which permission is missing, so a tenant admin knows which role to grant.
6. **Show "deleted user"** when `matura_user.status = 'deleted'`.
7. **Make your launch address open the organisation of the tile.** The tile in an organisation's portal records
   that organisation for the person's sign-in and then opens your manifest's `launch.url`. Without Matura code,
   make `launch.url` your app's "start sign-in" address (such as `/oauth2/authorization/matura`): every launch is then
   a new sign-in, which Matura answers for the organisation of the tile, also when the app is open in another one.
   With the kit, make it `<app>/auth/sign-in?organisation={tenant}`. With code of your own, put the organisation in the
   address (`{tenant}`) and start a sign-in with `matura_tenant` set to
   it even when the browser already has a session of your app for another one: an address that names another
   organisation than the token means "switch" ([contract §2.4](../spec/03-app-integration-contract.md#24-choosing-and-switching-the-tenant)).
   Accept only an address name or an id, drop the parameter from the address once the token is for that
   organisation, and stop after one refused attempt rather than loop. An app without Matura code is open in one
   organisation per browser at a time.

### 9.1 Choosing and switching organisation

**The sign-in kit does all of this**: `/auth/sign-in?organisation=…`, `/auth/switch` and `/auth/organisations`
([contract §13.2](../spec/03-app-integration-contract.md#132-routes-under-prefix)). Without it, these work with any OpenID Connect library that lets you add a parameter to the authorisation request and to the token
request. The test app [`e2e/fixtures/notes_web.py`](../../e2e/fixtures/notes_web.py) does all of them
with [Authlib](https://docs.authlib.org) on the server and, at `/spa`, with
[oidc-client-ts](https://github.com/authts/oidc-client-ts) in the browser
([`notes_spa.js`](../../e2e/fixtures/notes_spa.js)); [`e2e/tests/notes-app.spec.ts`](../../e2e/tests/notes-app.spec.ts)
runs both in a browser against Keycloak and maturad.

1. **Switch button.** A link to your sign-in route that adds `matura_tenant=@choose` to the authorisation request.
2. **A link that opens an organisation.** Put the slug in your address (`/t/<slug>/…`). If there is no session, or
   the token's `tenant` claim differs, redirect to sign-in with `matura_tenant=<slug>`. While the person is signed
   in, they see no page.
3. **Your own switcher.** List the organisations from your backend with the user's access token, then refresh:

   ```python
   orgs = await api.my_tenants(access_token)   # Go: client.MyTenants; TypeScript: api.myTenants
   ```

   ```http
   POST <issuer>/protocol/openid-connect/token
   Content-Type: application/x-www-form-urlencoded

   grant_type=refresh_token&client_id=<app>&refresh_token=…&matura_tenant=<slug>
   ```

   Offer the entries with `selectable`; show `reason` for the others. On `mfa_required` or `session_expired`,
   redirect (contract §2.4); on another `access_denied`, keep the tokens you have and say why.
4. **Several tabs.** Send `matura_tenant` with every refresh and check `tid` in what comes back.

**Server, Python with Authlib.** Matura's parameters are extra keyword arguments:

```python
from authlib.integrations.httpx_client import AsyncOAuth2Client, OAuthError

def oidc():
    return AsyncOAuth2Client(client_id="notes", token_endpoint_auth_method="none", scope="openid",
                             redirect_uri=f"{APP_URL}/callback", code_challenge_method="S256")

# sign in: slug, "@choose" or leave matura_tenant out
verifier = secrets.token_urlsafe(48)           # keep it with the state, in the person's session
url, state = oidc().create_authorization_url(f"{OIDC}/auth", code_verifier=verifier, matura_tenant="@choose")

# in the callback, after checking the state
async with oidc() as client:
    tokens = await client.fetch_token(f"{OIDC}/token", code=code, code_verifier=verifier)

# your own switcher
try:
    async with oidc() as client:
        tokens = await client.refresh_token(f"{OIDC}/token", refresh_token=tokens["refresh_token"],
                                            matura_tenant=slug)
except OAuthError as e:
    if e.description == "mfa_required":
        ...  # sign in again with matura_tenant=slug and acr_values="2"
```

**Browser, TypeScript with oidc-client-ts:**

```ts
const users = new UserManager({ authority: ISSUER, client_id: "notes", redirect_uri: `${location.origin}/callback` });

// a Switch button
await users.signinRedirect({ extraQueryParams: { matura_tenant: "@choose" } });

// your own switcher: a refresh, without leaving the page
try {
  const user = await users.signinSilent({ extraTokenParams: { matura_tenant: slug } });
} catch (e) {
  if ((e as ErrorResponse).error_description === "mfa_required") {
    await users.signinRedirect({ acr_values: "2", extraQueryParams: { matura_tenant: slug } });
  }
}
```

A page cannot read Matura's list of organisations (no CORS): ask your own backend, which calls `my_tenants` with the
token the page sends it.

## 10. Background jobs, APIs and agents

- Jobs carry `tenant_id` in their payload and open a tenant session before touching data; a job without a tenant is
  an operator job and must say so.
- Public APIs of your app accept Matura tokens (users or service accounts) and Matura's [API keys](api-keys.md); don't
  issue your own. Owners and admins create service accounts in the portal (**Agents**).
- AI agents acting for a user get their own identity and scoped, revocable tokens (TS15); design tool calls so the
  agent's token, not the user's, reaches your API. `"auth": {"delegation": "organisation_agents"}` in the manifest lets
  the organisation's agents exchange a person's token for one of their own; `aud` is then an array
  ([agents guide §3](agents.md#3-acting-for-a-person-delegation-rfc-8693)).

## 11. Testing your app

| Test | How |
|---|---|
| Unit tests with tokens | the SDK's fake issuer mints tokens for any tenant, roles and perms |
| Cross-tenant | create records as tenant A, read and write them as tenant B through every route: expect 404 |
| RLS fails closed | open a transaction without `matura.tenant_id`: every tenant table returns no rows |
| Sync | feed shuffled and duplicated events: the contract tables end in the same state |
| Sign-in | `./matura-conformance signin --app <url> --page <a protected page>` ([guide](conformance.md#the-sign-in-kit)) |
| Conformance | `./matura-conformance --app <url> --manifest matura.yaml` before each release |
| Modes | run the cross-tenant suite once per storage mode your app supports |

## 12. Checklist before you ship

- [ ] Manifest lists every permission the code checks; starter roles, a suggested `default_role` and an `owner_role`
      are set.
- [ ] A member with no role in the app (empty `roles` and `perms`) gets a clear "no access" page.
- [ ] The launch address opens the tile's organisation: it starts a sign-in, or honours `matura_tenant` and switches
      instead of reusing another's session.
- [ ] Every route checks a permission on the server, or is explicitly public.
- [ ] Records shared per person or group have an authorization model; tuples are written with the data and checked
      before records are returned.
- [ ] Token verification checks signature, issuer, audience, expiry and that the token is an access token, not an ID
      token (contract §2.1); JWKS cached.
- [ ] Each process polls the revocation list, or the app runs one process fed by webhooks (contract §2.2).
- [ ] No local passwords, sign-up, members or roles pages remain (or they are behind a flag for one release).
- [ ] Every tenant-owned table has `tenant_id`, composite keys, a leading index and, in shared mode, forced RLS.
- [ ] App connects as a non-owner role without `BYPASSRLS`.
- [ ] Contract tables are created first; webhook endpoint verifies signatures and records event ids.
- [ ] The manifest says `integration.profile`, and `events.webhook_url` when Matura should deliver events to you.
- [ ] Feed reader runs at start-up and hourly; cursor stored.
- [ ] Caches, object-storage paths, queues and logs include the tenant.
- [ ] Tenant deletion removes the app's data and confirms with `:deleted`.
- [ ] In shared mode, the manifest's `data` block names every table, and `matura data plan` reports no finding that
      fails ([data map](data-map.md)).
- [ ] Cross-tenant suite and conformance kit pass, and `matura-conformance signin` when your app signs people in.

## 13. Moving an existing app

1. Write the manifest (permissions from the checks your code already does; starter roles matching today's roles).
2. Add the contract tables and the webhook endpoint; import existing users into Matura
   ([`matura import`](migrating.md)). People get Matura ids: map your old ids to them yourself (accounts the import
   creates carry the old one as the attribute `matura_import_id`; existing accounts are matched by email).
3. Add `tenant_id` to your tables; for an app without tenants, put all existing data into one tenant first.
4. Switch sign-in to Matura behind a flag; keep the old login for one release.
5. Replace role checks with permission checks; remove members and roles screens; link to the portal.
6. Turn on RLS and run the cross-tenant suite and the conformance kit.

AgentCanvas (TS9a) is the worked example of these steps; DevFlow has not been started.
