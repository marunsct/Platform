# @matura/sdk

The Matura SDK for TypeScript and Node.js 20+. It verifies Matura access tokens, checks permissions, receives signed
webhooks, and keeps the `matura_*` contract tables current (contract: `docs/spec/03-app-integration-contract.md`).
It has no runtime dependencies: it uses `node:crypto` and the global `fetch`.

The package is not published yet. Build it in your copy of the Matura repository, then install it from there:

```sh
cd /path/to/matura/sdk/typescript && npm ci          # builds dist/
cd /path/to/your/app && npm install /path/to/matura/sdk/typescript
```

Once published it will be `npm install @matura/sdk`.

Both module systems work: `import` gets the ES modules, `require()` the CommonJS build (`dist/cjs`), on every Node.js
from 20, and so do the entries `@matura/sdk/signin` and `@matura/sdk/portal`. Use one of the two in a process: they are two
copies of the SDK, so `instanceof` and `currentPrincipal()` do not reach across them.

## Verify tokens (Express, Next.js)

```ts
import express from "express";
import { Verifier, currentPrincipal, maturaMiddleware } from "@matura/sdk";

const verifier = new Verifier({ issuer: "https://id.example.com/realms/matura", audience: "notes" });
const app = express();

app.post("/notes", maturaMiddleware(verifier, { permissions: ["note.write"], tenant: true }), async (req, res) => {
  const p = currentPrincipal()!;           // also req.principal, and anywhere below this handler
  res.json({ tenant: p.tenantId, user: p.userId });
});
```

`maturaMiddleware` (Express and Connect) answers a missing or bad token 401 and a missing permission 403, as
problem+json, answers 503 with `Retry-After` while no signing key can be loaded, and hands other errors to `next`. It
runs the rest of the request in an `AsyncLocalStorage` context, so `currentPrincipal()` is the request's principal in
everything it calls; put body parsers that read the request stream before it. `onPrincipal` runs after the token is
verified, for example `contract.applyPrincipal`.

A Next.js route handler (`app/notes/route.ts`, Node.js runtime), or any handler of fetch's `Request` and `Response`:

```ts
import { withPrincipal } from "@matura/sdk";

export const POST = withPrincipal(verifier, async (request, principal) => Response.json(await add(principal)),
  { permissions: ["note.write"] });
```

Without either: `await authenticate(verifier, req.headers)`, `requirePermission(p, "note.write")`,
`errorAnswer(err)` for the answer to a refusal, and `runWithPrincipal(p, fn)` to set the context yourself.

Keys come from `${issuer}/protocol/openid-connect/certs` and are cached for 5 minutes; a token signed with a new key
fetches them again. RS256/384/512, PS256 and ES256/384 are accepted; `none` and `HS*` never are. A fetch times out after 10 seconds, the
endpoint is asked at most every 10 seconds, and while it is down the known keys keep working. Only access tokens pass:
ID, refresh and logout tokens are refused ([contract §2.1](../../docs/spec/03-app-integration-contract.md)). Check permissions
(`p.has("note.write")`, `*` grants all), not role names.

A token with over 40 permissions carries `perms_ref` instead of `perms`. Give the verifier a source for them, or a
permission check answers 500 for such a token (`PermissionsNotExpanded`). `rolePermissions` reads `matura_app_role` and
keeps it for 60 seconds; while it cannot be read the answer is 503:

```ts
new Verifier({ …, rolePermissions: rolePermissions(transaction) }); // or your own (roles) => permissions
```

Access to an app is only through roles. Your manifest's `owner_role` is the role an organisation's **owners** hold
without a grant; `default_role` is only the role Matura suggests when an admin gives one, never granted by itself. A
member who was given nothing gets a valid token with empty `roles` and `perms`: answer them with a "no access" page,
not an error ([contract §2](../../docs/spec/03-app-integration-contract.md#2-the-access-token)).

## Sign people in: `@matura/sdk/signin`

The sign-in kit for a web app with a backend: it signs people in through Matura, keeps their session and refreshes it.
The browser holds a cookie it cannot read, never a token. What it does is
[contract §13](../../docs/spec/03-app-integration-contract.md#13-the-sign-in-kit), the same in every Matura SDK. It has no
dependencies and uses no `node:` module.

Settings come from the environment, or as options of `createSignIn({ issuer, clientId, … })`:

```sh
MATURA_ISSUER=https://id.example.com/realms/matura
MATURA_CLIENT_ID=notes
MATURA_CLIENT_SECRET=…                          # the sign-in client's; empty for a public client
MATURA_APP_URL=https://notes.example.com        # http only on localhost
MATURA_SESSION_SECRET=$(openssl rand -base64 32) # keep it; "new,old" to replace it
MATURA_URL=https://matura.example.com           # optional: the person's organisations, the portal's address
```

`MATURA_ISSUER_INTERNAL` is the realm's address as the backend reaches it, and `MATURA_PORTAL_URL` the portal's for the
browser, where those differ. The kit throws at start when a setting is missing or unsafe. In the manifest,
`auth.redirect_uris` has `https://notes.example.com/auth/callback`, `auth.post_logout_redirect_uris` has
`https://notes.example.com/`, and `launch.url` is best `https://notes.example.com/auth/sign-in`.

### Express

```ts
import express from "express";
import { createSignIn } from "@matura/sdk/signin";

const signIn = createSignIn.fromEnv();          // one per process
const app = express();
app.use(signIn.express());                      // /auth/sign-in, /auth/callback, /auth/sign-out, /auth/switch, /auth/me, …

app.get("/notes", signIn.requireUser(), (req, res) => {
  const { principal } = req.matura!;            // the Session: principal, accessToken, expiresAt, organisations()
  res.send(`Notes of ${principal.tenantSlug}, for ${principal.email}`);
});
app.post("/notes", signIn.requireUser({ permission: "note.write" }), addNote);
app.delete("/notes", signIn.requireUser({ permission: "note.write", stepUp: true }), deleteAll); // a second factor
app.get("/api/notes", signIn.requireUser({ bearer: true }), list);  // also Authorization: Bearer, for agents and scripts
```

Without a session a page goes to sign-in and comes back; any other request gets 401 with
`{"error": "signed_out", "sign_in_url": …}`. A missing permission is 403. A request that changes something must come from
the app's own pages (`Origin`), or it is refused. With `MATURA_URL` and `MATURA_APP_SECRET` set, a route with `bearer` takes
[API keys](../../docs/guide/api-keys.md) too; `principal.apiKey` then says which. Without the kit: `apiKeys(client, app).verify(value)`.
Both functions also fit Connect and `node:http`: they take
`(req, res, next)`.

### Next.js (App Router)

```ts
// lib/sign-in.ts
import { headers } from "next/headers";
import { redirect } from "next/navigation";
import { NextResponse } from "next/server";
import { createSignIn } from "@matura/sdk/signin";

export const signIn = createSignIn.fromEnv({ next: { headers, redirect, NextResponse } });

// proxy.ts (Next.js 16); middleware.ts with `export default` before that
import { signIn } from "./lib/sign-in";

export const proxy = signIn.nextMiddleware({
  protect: ["/notes/:path*", { path: "/admin/:path*", permission: "note.admin", stepUp: true }],
});
export const config = { matcher: ["/((?!_next/static|_next/image|favicon.ico).*)"] };

// app/notes/page.tsx
export default async function Page() {
  const session = await signIn.requireSession({ permission: "note.read" });
  return <p>Notes of {session.principal.tenantSlug}</p>;
}
```

- The middleware answers `/auth/*` itself, refreshes the session and hands it to the page, because a server component
  cannot set a cookie. Let its matcher include `/auth/:path*` and every page that reads a session.
- **Call `requireSession` in every protected page**, also when `protect` names it: a matcher can miss a path. It
  redirects to sign-in, and throws `SignInRefused` (`code` `forbidden`) without the permission. `signIn.session()` is the
  session or null, for pages that are open to everybody.
- A route handler: `export const POST = signIn.withSession(async (request, session) => …, { permission: "note.write" })`.
  It applies the cross-site rule; `requireSession` cannot see the method and does not.
- For an app without the middleware, `app/auth/[...matura]/route.ts` with
  `export const { GET, POST } = signIn.nextHandlers();` answers `/auth/*`. Pages do not refresh a session then: after
  5 minutes a person passes through sign-in again, without a page while their Matura session lasts.

### Any other framework

The core takes fetch's `Request` and gives a `Response`:

```ts
const own = await signIn.handle(request);                       // undefined: not one of the kit's routes
const got = await signIn.authenticate(request, { permission: "note.read" });
if (got instanceof Response) return got;                        // the redirect or refusal
got.session;                                                    // and put got.setCookies on your answer, with no-store
const page = signIn.withSession((request, session) => new Response(session.principal.email)); // does both
```

### Pages and scripts

Sign out and switch with forms of your own pages:

```html
<form method="post" action="/auth/sign-out"><button>Sign out</button></form>
<form method="post" action="/auth/switch"><input type="hidden" name="organisation" value="@choose"><button>Switch organisation</button></form>
```

A script asks `GET /auth/me` who is signed in (`?permission=note.write` adds `allowed`) and `GET /auth/organisations` for a
chooser, and posts the fields `organisation` and `return_to` to `/auth/switch` as a form. Signing out ends the person's Matura
session; `signOut: "app"` leaves the portal and other apps signed in. `errorPage: (code, page) => Response` replaces the
kit's page for refusals, and `revocations` and `rolePermissions` are those of the `Verifier`.

### One process, or a store

A refresh token works once, so one process must refresh a session. With the cookie alone run **one process, or sticky
sessions**; that holds for the instances of a Next.js middleware too. Otherwise give the kit a `store`, which also ends
sessions at once when Matura says so (register `https://notes.example.com/auth/backchannel-logout` as
`auth.backchannel_logout_uri`) and has no limit on the size of a token. `memoryStore()` is for tests and one process. Over
PostgreSQL:

```ts
// CREATE TABLE signin_session (id text PRIMARY KEY, sid text NOT NULL, contents text NOT NULL, until timestamptz NOT NULL)
const store: SessionStore = {
  get: async (id) => (await pool.query("SELECT contents FROM signin_session WHERE id = $1 AND until > now()", [id])).rows[0]?.contents,
  set: (id, sid, contents, ttl) => pool.query(
    `INSERT INTO signin_session (id, sid, contents, until) VALUES ($1, $2, $3, now() + $4 * interval '1 second')
     ON CONFLICT (id) DO UPDATE SET sid = excluded.sid, contents = excluded.contents, until = excluded.until`,
    [id, sid, contents, ttl]),
  delete: (id) => pool.query("DELETE FROM signin_session WHERE id = $1", [id]),
  deleteBySid: (sid) => pool.query("DELETE FROM signin_session WHERE sid = $1", [sid]),
  lock: async (id) => {
    const c = await lockPool.connect(); // a pool of its own: whoever holds a lock still needs a connection for the rest
    try {
      await c.query("SELECT pg_advisory_lock(hashtextextended($1, 0))", [id]);
    } catch (err) {
      c.release(true);
      throw err;
    }
    return () => c.release(true); // closing the connection ends the lock, as does a process that stops
  },
};
```

Delete rows whose `until` has passed from time to time; put an index on `sid`. The contents are sealed with the session
secret. A token of many roles can take three cookies, 11 kB: a proxy in front must accept a `Cookie` header of that
size, and Node.js itself takes 16 kB of headers (`--max-http-header-size`).

Prove the sign-in of your running app with
[`matura-conformance signin`](../../docs/guide/conformance.md#the-sign-in-kit).

## Revoked tokens

To refuse revoked tokens before they expire, give the verifier a set and keep it current in every process (the set is
per process and fail-open: contract §2.2):

```ts
import { MaturaAPI, Revocations } from "@matura/sdk";

const revocations = new Revocations();           // new Verifier({ …, revocations })
const api = new MaturaAPI({ baseUrl: MATURA_URL, clientId: "notes", clientSecret: SECRET });
const stop = new AbortController();
void revocations.poll(api, "notes", { signal: stop.signal, onError: console.warn }); // now, then every 5 s
```

A revocation covers tokens issued up to 5 seconds after it, and with a set a token without `iat` is refused. The set keeps
revocations for 15 minutes, or longer when the loaded list says so.

## The user's organisations

An app that draws its own switcher lists them from its backend with the user's access token (contract §2.4):

```ts
const orgs = await api.myTenants(userToken); // orgs[i].slug, .name, .selectable, .reason
```

It answers for the token's app and user only; the app's secret is not sent.

## Calls to maturad: errors and retries

An error answer throws `MaturaAPIError`: `status`, `problem` (the problem document's `type` without its
`urn:matura:problem:` prefix: `"tenant-suspended"`, `"tenant-not-ready"`, `"rate-limited"`, …; `problemName` also
reads the earlier form, `https://matura.dev/problems/<name>`), `detail`, `retryAfterSeconds` and `body`. A
connection that fails throws what `fetch` throws.

Calls that are safe to repeat are made up to 3 more times after 429, 502, 503, 504 and failed connections (not after a
timeout), waiting as `Retry-After` says or a short, growing time; a call gives up rather than wait over 30 seconds in
all. That covers every GET and PUT, the POSTs that only read or repeat harmlessly (credentials, data keys, permission
checks and relation writes, usage and quotas), and the other POSTs, which carry an `Idempotency-Key` made for each
call. `new MaturaAPI({ …, maxRetries: 0 })` makes each request once, as does `withoutRetry(() => api.placement(…))`;
the tenant routers do so, as they serve held credentials instead. Requests are sent with
`User-Agent: matura-sdk-typescript/<version>`.

## Plan entitlements, usage and quotas

```ts
import { EntitlementCache } from "@matura/sdk";

const features = new EntitlementCache({ api, app: "notes" });          // one per process
if (await features.has(tenantId, "export")) { /* … */ }
const quota = await api.consumeQuota("notes", tenantId, { id: runId, meter: "runs", quantity: 1 }); // before the work
if (!quota.allowed) { /* quota.used, quota.limit */ }
await api.recordUsage("notes", tenantId, [{ id: runId, meter: "tokens", quantity: 812 }]);          // after it
```

Use ids that name the work (a run or job id): usage with an id seen before counts nothing. `EntitlementCache` keeps a
tenant's entitlements for 30 s (`ttlMs`). Older ones are returned at once and refreshed in the background, so only a
tenant it does not hold waits for maturad; while maturad cannot be reached `get` returns the older entry
(`lastError` says why) and asks again after 5 s at the earliest. It holds at most 10,000 tenants (`maxTenants`). Call
`forget(tenantId)` on `matura.tenant.updated`.

## The app's own actions in the audit log

```ts
import { auditQueue } from "@matura/sdk";

const audit = auditQueue(api, "notes");                              // one per process
audit.add(tenantId, { name: "note.exported", summary: "Exported 3 notes", for: principal.userId });
await audit.close();                                                 // when the app stops
```

The queue sends batches beside your requests and tries again while maturad is away; `dropped` counts what was refused or
had no room. For an agent's action give `agent: principal.actor?.sub` too, or `agent: principal.userId`
alone when `principal.kind` is not `human`. `await api.recordAudit("notes", tenantId,
events)` writes at once. Name people with `for`, never in the summary or data. More:
[agents guide §6](../../docs/guide/agents.md#6-human-oversight-and-your-apps-own-actions).

**A person approves what an agent wants to do**: `await api.requestApproval(app, tenant, { id, person, agent, permission, summary })`, then act only when
`await api.approved(app, tenant, id)` is true. More in the same section of the guide.

## Encrypted fields (crypto-shredding)

```ts
import { FieldCipher } from "@matura/sdk";

const cipher = new FieldCipher({ api, app: "notes" });                  // one per process
const sealed = await cipher.encrypt(tenantId, email, `users.email:${userId}`);       // a text value "mfe1:…"
const opened = (await cipher.decrypt(tenantId, sealed, `users.email:${userId}`)).toString();
```

Values are encrypted here (AES-256-GCM) under a data key sealed with the tenant's key, and every Matura SDK reads
them. The last argument binds a value to its place: decrypting needs the same. Once a tenant is deleted its values
cannot be opened again (`TenantKeyDestroyed`); `TenantKeyUnavailable` means the tenant's own key refused (try
later), and `FieldError` a value that was changed or belongs elsewhere. Plaintext data keys are kept in memory only: a
tenant's key for new values for an hour (`maxAgeMs`), keys that opened values for 5 minutes, at most 10,000
(`maxKeys`). Call `cipher.forget(tenantId)` on `matura.tenant.deleted`.

## Create the contract tables

Shared mode needs **two database roles**: the owner of the tables (migrations, webhooks, `Sync`) and a runtime role that owns
nothing and has no `BYPASSRLS`. With one role for both, row-level security binds nobody and every query sees every
tenant's rows.

```ts
import { Contract, checkRuntimeRole, ddl } from "@matura/sdk";

const contract = new Contract("postgresql"); // or "sqlite"
for (const sql of ddl("postgresql", { rls: true })) await ownerPool.query(sql); // rls: shared mode only
await checkRuntimeRole(appPool); // at start-up: RuntimeRoleError if the policies do not bind this role
```

The SQL is the same as `docs/contract/sql/` (MySQL and SQL Server files live there too). The SDK talks to the
database through an executor: `{ query(sql, params) => Promise<{ rowCount, rows? }> }` with `$1, $2…` placeholders
for PostgreSQL and `?` for SQLite. A node-postgres `PoolClient` fits as is. You own the transaction.

In shared mode, connect the webhook handler and `Sync` as the role that owns the tables: they write every tenant's
rows, and the contract tables' policies do not bind the owner. Requests use the runtime role, which sees one tenant per
transaction; `applyPrincipal` works there, inside the principal's own tenant transaction (`tenantClient`).

## Receive webhooks

```ts
import { webhookHandler } from "@matura/sdk";

const handle = webhookHandler({
  secret: process.env.MATURA_WEBHOOK_SECRET!,
  contract,
  transaction: async (fn) => {
    const c = await pool.connect();
    try {
      await c.query("BEGIN");
      const out = await fn(c);
      await c.query("COMMIT");
      return out;
    } catch (err) {
      await c.query("ROLLBACK");
      throw err;
    } finally {
      c.release();
    }
  },
});

// the raw body is needed to check the signature
app.post("/matura/events", express.raw({ type: "*/*" }), async (req, res) => {
  const { status, body } = await handle(req.body, req.headers);
  res.status(status).type("json").send(body);
});

contract.on("matura.placement.provisioned", async (db, event) => { /* run migrations for the tenant */ });
```

The handler checks `Matura-Signature` (5 minutes tolerance), skips event ids
already in `matura_inbox`, applies the change with the version rule and runs your hooks in the same transaction. It
answers 204, 401 (bad signature) or 400 (not a Matura event); database errors are thrown so Matura retries. An empty secret throws when the handler is made.

## Apply the change feed

```ts
import { MaturaAPI, Sync } from "@matura/sdk";

const api = new MaturaAPI({ baseUrl: "https://id.example.com", clientId: "notes", clientSecret: process.env.MATURA_APP_SECRET! });
const sync = new Sync({ api, app: "notes", contract, transaction });
await sync.catchUp(); // at start-up and hourly; takes a snapshot first, and again if the cursor expired (HTTP 410)
```

`MATURA_APP_SECRET` is [the app's own secret](../../docs/user-guide/developers.md#how-to-get-your-apps-secret), for its
calls to Matura; `MATURA_CLIENT_SECRET` is the sign-in client's, which `@matura/sdk/signin` reads.

An event of a tenant that cannot be applied (its hook fails) holds back that tenant only; the next run starts with it. An
event that lacks a needed field is skipped. `catchUp` logs both; `catchUpReport` returns them (`applied`, `skipped`,
`blocked`). What concerns every tenant is thrown. `transaction` must be a real transaction: events use savepoints in it.

`contract.apply` records each event id in `matura_inbox`. `Sync.catchUp` and `TenantSync.catchUp` delete ids older
than 7 days, at most once an hour per object, in transactions of their own (at most 100,000 ids a time). An app that
runs neither calls `contract.pruneInbox(db)` itself (10,000 ids a call; it resolves to how many).

## Contract tables in every tenant's storage

`Sync` and `webhookHandler({contract})` write one database. With tenants in `schema` or `database` mode the `matura_*`
tables are in each tenant's storage; `TenantSync` keeps them all (technical specification §7.8):

```ts
const sync = new TenantSync({ api, app: "notes", contract: new Contract("postgresql"), Client: pg.Client,
  onEvent: (e) => tenants.handleEvent(e) });                       // one per process
const receive = webhookHandler({ secret, tenants: sync });          // POST /matura/events
const report = await sync.catchUp();                                // at start-up and at least hourly
```

It writes as the owner of each storage, after your migrations created the tables. Each storage keeps its own place in
the feed: one that is unreachable, suspended, not migrated or whose hook fails is in `report.waiting` or
`report.failed`, holds nobody back, and gets the same changes later; new and moved storage gets a full copy. The handler
answers 204 although a storage could not be written, so **run `catchUp` periodically** or that event is lost.
A run that ends early, in a long first copy too, is continued by the next. `timeoutMs` (30 s) bounds each step (a page of
a tenant's copy, a storage's part of a feed page), not a whole copy. A catch-up stays connected to up to `connections`
(32) storages while it runs. Webhooks go by placements asked for at most a minute ago; the tenant's own events end that.
`report.retiring` lists tenants being deleted. `appManaged` gives the URL of storage the app created itself.

`placement`, `credentials`, `binding` and `bindingCredentials` answer with the typed `Placement`, `Credentials`,
`Binding` and `BindingCredentials` (the field names are the API's). `snapshotUsers(app, tenantId, userIds)` answers with
the user rows of those who are members of the tenant.

## Data placement

An app with more than one service (technical specification §7.9) uses `bindings`, `binding`, `registerBinding`,
`bindingReady`, `bindingDeleted` and `bindingCredentials(app, tenantId, service, purpose)`; the placement calls are
those of the service `main`. `appBindingCredentials` returns the login the app's shared tenants use, which no tenant
narrows.

```ts
const placement = await api.placement("notes", tenantId);              // mode, manager, state
const creds = await api.credentials("notes", tenantId, "migrate");     // platform-managed storage; keep in memory
await api.registerPlacement("notes", tenantId, { locationLabel: "eu-1", databaseName: "notes_acme" }); // own storage
await api.placementReady("notes", tenantId);                           // after migrating
await api.placementDeleted("notes", tenantId);                         // after deleting a retiring tenant's data
```

## Database transactions per tenant

With platform-managed placements (technical specification §7), `TenantClients` gives a `pg` transaction routed to the
tenant's storage and scoped to it, in shared, schema and database mode. The SDK does not depend on `pg`: pass `pg.Pool`.

```ts
import pg from "pg";
import { TenantClients, tenantProblem } from "@matura/sdk";

const tenants = new TenantClients({ api, app: "notes", Pool: pg.Pool }); // one per process

app.get("/notes", async (req, res, next) => {
  try {
    res.json(await tenants.tenantClient(req.principal, async (db) =>
      (await db.query("SELECT id, title FROM note")).rows));   // this tenant's rows only
  } catch (err) {
    const p = tenantProblem(err);                              // 503 tenant-not-ready, 403 tenant-suspended
    if (p) res.status(p.status).set(p.headers).send(p.body);
    else next(err);
  }
});
await tenants.tenantClient(job.tenantId, run, { signal: AbortSignal.timeout(30_000) }); // a background job
```

- The transaction commits when the function resolves and rolls back when it rejects; `db` refuses queries afterwards.
  It starts with `matura.tenant_id`, `matura.workspace_id`, `matura.user_id`, `application_name` (`<app>:<tenant>`)
  and, in schema mode, `search_path` (the tenant's schema, then `public`, for extensions). Await every query inside the function.
- An aborted `signal` closes the connection. If the commit was already under way, whether it happened is unknown.
- Shared mode relies on your row-level security policies; write them with
  `nullif(current_setting('matura.tenant_id', true), '')::uuid`. A shared connection is reset (settings, temporary
  tables, cursors, listens, advisory locks) before it is used again.
- Schema tenants share a database (as shared tenants do): `NOTIFY` and advisory locks cross tenants, and table names
  and sizes can be read. Put the tenant in channel names and lock keys, and use database mode where a tenant needs
  that separation ([guide](../../docs/guide/designing-apps-for-matura.md#73-storage-modes)).
- Credentials are kept in memory and used for `maxAgeMs` (60 s) at most without maturad confirming them; a tenant in
  steady use never waits for that, since they are renewed beside the requests from 45 s on. A refusal (suspended, not
  ready) is remembered for 5 s. Pass every event you receive to `tenants.handleEvent` and a change takes effect at once
  in that process. While maturad cannot be reached, a tenant already served is served until its credentials expire, at
  most an hour.
- Matura replaces database passwords in place (`expires_at`). A refused login is not passed on: the password is asked
  for again and the connection retried before your code runs, so a rotation fails no request.
- `maxPools` (200, one in use is never closed), `idleMs` (60 s, and 10 minutes for the shared tenants' pool), `max` (5 per
  schema or database tenant) and `sharedMax` (10) bound the pools. Set `replicas` to the number of processes of your app:
  when a tenant's plan has a `connection_limit`, each pool then keeps to its part of it. A transaction that gets no
  connection within `acquireTimeoutMs` (5 s), or whose database takes no more, fails with `TenantNotReady` (503).
  [Sizing](../../docs/guide/sizing.md#connections-of-your-apps).
- After the first transaction of a shared tenant, each pool's role is checked once as `checkRuntimeRole` does, and
  `onWarning` gets the `RuntimeRoleError`; nothing is refused. `allowOwnerRole: true` leaves the check out, for an app that
  filters every query by tenant itself.
- `poolConfig` passes settings to `pg` (your CA as `ssl`, `statement_timeout`). The server's `sslmode` is
  followed; `prefer` and `allow` are treated as `require`. App-managed storage is not routed (`RoutingError`).

## A cache per tenant (Valkey or Redis 7+)

For a service of kind `valkey` in the manifest, `TenantKeys` gives each tenant's names and login; bring your own
client library.

```ts
const keys = new TenantKeys({ api, app: "notes", service: "cache" }); // one per process
const space = await keys.forTenant(principal);
// log the client in with space.login (or its credentials callback: keys.credentials(space.tenantId))
await redis.set(space.key("greeting"), "hello", { EX: 60 });
await redis.publish(space.channel("events"), "changed");
```

Start **every** key and channel with `key()` and `channel()`. In the `shared` mode all shared tenants log in as one
user and this prefix is the only thing that keeps them apart; in the `tenant` mode the server refuses anything outside
it. When the server answers `WRONGPASS`, call `keys.expire(tenant, password)` and connect again. Pass your events to
`keys.handleEvent`.

## Resource permissions (OpenFGA)

With an authorization model in the manifest (contract §11); maturad answers 501 when it runs without OpenFGA.

```ts
await api.writeRelations("notes", tenantId, { writes: [{ user: `user:${p.userId}`, relation: "owner", object: `document:${id}` }] });
const ok = await api.check("notes", tenantId, `user:${p.userId}`, "editor", `document:${id}`);
const results = await api.batchCheck("notes", tenantId, checks, { fresh: true });  // up to 50, in order
const docs = await api.listObjects("notes", tenantId, `user:${p.userId}`, "viewer", "document");
```

## A portal of your own: `@matura/sdk/portal`

A second entry of this package, with no dependency (not even on Node.js), for a portal an organisation builds itself:
it signs the organisation's members in through Matura and lists the apps each may open from the
[Portal API](../../docs/spec/04-portal-api.md). Guide, with a whole server example and the Content Security Policy:
[organisation portals](../../docs/guide/portals.md); a portal without a build step: [sdk/portal-starter](../portal-starter/README.md).

In the browser (a portal registered as signing in from **the browser**: a public client, PKCE, tokens in memory):

```ts
import { createPortal, PortalError } from "@matura/sdk/portal";

const portal = createPortal({
  matura: "https://matura.example.com",
  issuer: "https://id.example.com/realms/matura",
  clientId: "matura-portal-<organisation id>",
  organisation: "acme",
  postLogoutRedirectUri: "https://apps.acme.example/", // optional; redirectUri defaults to the page without its query
});
if (!(await portal.handleCallback()) && !portal.signedIn()) await portal.signIn();
const { organisation, me, links } = await portal.organisation(); // name, logo, accent, welcome, support_url
const apps = await portal.apps();                              // [{app, name, description, icon, url, roles, state}]
// portal.user(), portal.signOut(); after PortalError "mfa_required": portal.signIn({ acrValues: "2" })
```

On a server (a portal registered as signing in from **its server**: a confidential client):

| Function | Does |
|---|---|
| `authorizationUrl(client, { redirectUri, acrValues?, prompt? })` | the sign-in address with PKCE, `state` and `nonce`; keep `state`, `nonce` and `codeVerifier` for the callback |
| `exchangeCode(client, { callbackUrl, redirectUri, state, nonce, codeVerifier })` | checks the callback and exchanges the code; the ID token is verified (signature, issuer, audience, expiry, nonce) |
| `refresh(client, tokens)` | new tokens; a refresh token works once |
| `verifyIdToken(client, idToken, { nonce? })` | checks an ID token completely |
| `fetchOrganisation(api, accessToken)`, `fetchApps(api, accessToken)` | `GET /v1/portal/{org}` and `/v1/portal/{org}/apps` |

`client` is `{ issuer, clientId, clientSecret }` and `api` is `{ matura, organisation }`; both take
`allowInsecureHttp: true` for `http` on a private network. Failures are `PortalError` with a stable `code`: the
identity provider's (`not_a_member`, `mfa_required`, `session_expired`, `portal_disconnected`, …), the API's
(`unauthenticated`, `not-found`, …) or the library's (`sign_in_required`, `state_mismatch`, `invalid_id_token`,
`invalid_response`, `network`). A client secret is refused where there is a `document`. The portal's access token
works on those two routes only, and only for its own organisation.

## Testing with FakeIssuer

```ts
import { FakeIssuer, Verifier, signedEvent } from "@matura/sdk";

const issuer = new FakeIssuer({ audience: "notes" });
const verifier = new Verifier({ issuer: issuer.issuer, audience: "notes", jwks: issuer.jwks });
const token = issuer.token({ tenantId: "0192…", perms: ["note.read"] });

const { body, headers } = signedEvent("whsec_test", { id: "evt_1", type: "matura.tenant.created", data: { /* … */ } });
```

## Developing

```sh
npm install
npm run build      # tsc → dist/ (ES modules) and dist/cjs/ (CommonJS), with declarations
npm test           # compiles src and test to build-test/, runs node:test (includes docs/contract/test-vectors.json)
npm run typecheck
```

The tests use `node:sqlite` (Node 22.5+), which prints an experimental warning; set `MATURA_TEST_DATABASE_URL` (a
PostgreSQL superuser) to also run the tenant routing tests, and `MATURA_CONFORMANCE` (the path of a built
`matura-conformance`; default `bin/matura-conformance` of the repository) to run its sign-in checks.

## Limits to know about

- When no signing keys can be loaded, verification fails with `KeysUnavailable`: answer 503, not 401.
- The webhook receiver refuses bodies over 1 MiB (`maxBytes`). Set your framework's own body limit too.
- Snapshots are read a page at a time (`snapshotPages`, `index`, 1,000 rows a page); after the whole snapshot the bootstrap
  repairs what it cannot carry as rows: deleted roles and their grants, tenants that turned the app off or were deleted
  or purged, with the app's hooks (`Contract.applyLeft`, `Contract.reconcile`; contract §7). Hooks must be idempotent.
