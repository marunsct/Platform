# For app developers

Connect an app so people sign in with Matura, the app knows their organisation and permissions, and each
organisation's data stays apart.

Matura decides **who** someone is, **which organisation** they act for and **what they may do**. Your app keeps its
own data. Do not build your own sign-up, members or roles pages.

- [Run the sample](#run-the-sample)
- [Add sign-in to your app](#add-sign-in-to-your-app)
- [How to register your app](#how-to-register-your-app)
- [How to get your app's secret](#how-to-get-your-apps-secret)
- [How sign-in and permissions work](#how-sign-in-and-permissions-work)
- [How to switch organisation](#how-to-switch-organisation)
- [How to put your app on the organisation's home page](#how-to-put-your-app-on-the-organisations-home-page)
- [How to check tokens in TypeScript or Go](#how-to-check-tokens-in-typescript-or-go)
- [How to test your app](#how-to-test-your-app)
- [Storage per organisation](#storage-per-organisation): [your test machine](#how-to-prepare-your-test-machine),
  [PostgreSQL](#how-to-give-each-organisation-its-own-data-in-postgresql),
  [erasing a person](#how-to-let-matura-erase-a-persons-data-in-your-app),
  [row-level security](#how-to-print-the-row-level-security-rules-for-your-tables),
  [Valkey](#how-to-use-valkey-or-redis), [Celery](#how-to-run-background-jobs-with-celery)

The SDKs (ready-made libraries) are not published yet. Use them from your copy of the Matura code. The full design rules
are in [Designing an app for Matura](../guide/designing-apps-for-matura.md).

## Run the sample

[The quick start](getting-started.md#the-quick-start) runs a sample app, Notes, at http://localhost:6010 with people who
can sign in. Its code is in [`examples/fastapi`](../../examples/fastapi/README.md): sign-in, sign-out, switching
organisation, a page and an API route that check permissions, and the manifest that registers it. Read it, change it, and
start again with `make quickstart`.

## Add sign-in to your app

Copy the file for your stack: [FastAPI](../integrate/fastapi.md), [Next.js](../integrate/nextjs.md),
[Express](../integrate/express.md) or [Go](../integrate/go.md). It has the manifest, the settings, the code to add and the
command that proves it works, and a coding agent can follow it too. Another language:
[docs/integrate](../integrate/README.md).

The SDK's **sign-in kit** does the work. In FastAPI:

```python
from fastapi import Depends, FastAPI
from matura.signin import Session, SignIn

app = FastAPI()
signin = SignIn.from_env()      # settings: MATURA_ISSUER, MATURA_CLIENT_ID, MATURA_APP_URL, MATURA_SESSION_SECRET, …
signin.install(app)             # /auth/sign-in, /auth/callback, /auth/sign-out, /auth/switch, /auth/me, …


@app.get("/notes")
async def notes(s: Session = Depends(signin.require(permission="note.read"))):
    return {"organisation": s.principal.tenant_slug, "user": s.principal.email}
```

- Someone who is not signed in goes to Matura's sign-in page and comes back to `/notes`.
- Tokens stay in your backend. The browser gets a cookie it cannot read, and the kit renews the session.
- A form that posts to `/auth/sign-out` or `/auth/switch` signs out or switches organisation.
- For a React page, [`GET /auth/me`](../spec/03-app-integration-contract.md#132-routes-under-prefix) says who is signed in.

Prove it with the app you built. The checker plays Matura and prints the settings to start your app with:

```sh
matura-conformance signin --app http://localhost:8000 --page /notes
```

**You should see** a line for each check, and what to change where one failed
([all its options](../guide/conformance.md#the-sign-in-kit)).

## How to register your app

1. In your app's folder, write a first **manifest**. It lists where sign-in may return to, what the code checks
   (**permissions**) and which **roles** hold them.

   ```sh
   matura app init --slug notes --name Notes --redirect http://localhost:8000/auth/callback
   ```

2. Edit `matura.yaml`: put in your own permissions and roles, and under `auth` add
   `post_logout_redirect_uris: ["http://localhost:8000/"]`.

   | Setting | Meaning |
   |---|---|
   | `slug` | Your app's short name. Also its client id. |
   | `redirect_uris` | Where sign-in may send people back. |
   | `public_client` | `true`: sign-in uses PKCE and needs no secret. `false` (`--confidential`): it also needs one. |
   | `default_role` | The role Matura suggests when an admin gives someone a role; it is not granted by itself. `owner_role` is the role an organisation's owners hold without being given it. |
   | `tenancy`, `services` | Only for [storage per organisation](#storage-per-organisation). |

3. As operator, [register it](operators.md#how-to-register-an-app) by pasting the file. A script can instead run
   `matura app apply matura.yaml` ([details](../guide/designing-apps-for-matura.md#registering-the-app)).
4. As an organisation owner, open **App access** and click **Enable** on Notes.

**You should see** the app under **App access**, with its roles.

## How to get your app's secret

There are two. Keep both out of version control.

| Secret | For | Where from |
|---|---|---|
| The sign-in client's | Signing in, when `public_client` is `false`. The kit reads it as `MATURA_CLIENT_SECRET`. | Shown once, when the app is first registered |
| The app's | Your server's own calls to Matura: storage, the change feed, revocations, usage. Keep it as `MATURA_APP_SECRET`. | As operator, open **Apps** → your app, click **New secret**, label it and click **Create secret**. Copy it now: it is shown once |

## How sign-in and permissions work

1. The kit sends the browser to Keycloak with **authorisation code and PKCE**.
2. Keycloak returns a **token**. It names the user, the organisation and the permissions.
3. On every request, the token is checked: signature, issuer, audience (your client id) and expiry.
4. Your app checks a **permission**, never a role name: `signin.require(permission="note.write")`.

Also remember:

- Use the user id from the token as the key for a person, never their email.
- Never take the organisation from a request header or address. Take it from the token.
- Removed people may keep a valid token for up to 5 minutes. Poll the revocation list to stop it sooner
  ([Python SDK](../../sdk/python/README.md)).
- To keep names and members of people who are not signed in, receive webhooks and read the change feed
  ([guide](../guide/designing-apps-for-matura.md#8-keeping-the-directory-in-sync-level-2)).

## How to switch organisation

With the kit, link to its sign-in or post a form to `/auth/switch`:

| Do | Result |
|---|---|
| Open `/auth/sign-in?organisation=@choose` | Matura asks which organisation |
| Open `/auth/sign-in?organisation=acme` | Signs in to the organisation with address name `acme` |
| `POST /auth/switch` with `organisation=acme` | The same without a page, unless Matura needs one (a second factor) |

![Page asking the person to choose an organisation](images/choose-organisation.png)

To draw your own list of organisations, ask `GET /auth/organisations`. If Matura refuses, the kit says why
([list](troubleshooting.md#apps-for-developers)). Without the kit, send `matura_tenant` with the sign-in or refresh request
([contract §2.4](../spec/03-app-integration-contract.md#24-choosing-and-switching-the-tenant)).

## How to put your app on the organisation's home page

The portal shows each member a tile for every app they have a role in, on their organisation's portal
(`/portal/o/<address name>`, **Your apps**), on its home for owners and admins, and in the top bar's **Apps** menu.
An organisation's own portal reads the same list from the [Portal API](../spec/04-portal-api.md). Add a `launch` block
to the manifest so that the tile opens your app:

```json
"launch": {
  "url": "http://localhost:8000/auth/sign-in?organisation={tenant}",
  "description": "Notes for your team",
  "icon": "data:image/svg+xml;base64,PHN2ZyB4bWxucz0i…"
}
```

| Field | Rules |
|---|---|
| `url` | Required for a tile that opens. An absolute `https` address (`http` only for `localhost`, `127.0.0.1`, `[::1]` and names ending in `.localhost`), on the same origin as one of your `auth.redirect_uris`; no user name, no `#`, at most 2000 characters. It may hold `{tenant}` (the organisation's address name), `{tenant_id}` and `{workspace_id}` (its default workspace; empty when none), each replaced and encoded; no other braces, and none in the host. |
| `description` | Plain text on one line, at most 140 characters. |
| `icon` | A `data:` URI of a PNG, SVG or WebP image in base64, at most 32 KB. Nothing is fetched from elsewhere. Without one the tile shows the name's first letter. |

The tile opens Matura's launch address first, which records the organisation for the person's sign-in, then your
`url`. At that address your app starts a sign-in with `matura_tenant` set to the organisation the address names, also
when it already has a session for another organisation: an address that names another organisation means "switch"
([contract §2.4](../spec/03-app-integration-contract.md#24-choosing-and-switching-the-tenant)). Keycloak's session
makes it silent. An app with a standard OIDC login and no Matura code uses its "start sign-in" address instead, such
as `http://localhost:8000/oauth2/authorization/matura`: Matura then answers its sign-in for the organisation of the
tile, without a page.

Only people with a role in your app see its tile, and only an organisation's owners hold your manifest's
`owner_role` without being given it. `default_role` is the role Matura suggests when an admin gives a role; it is not
granted by itself. A member who opens your app some other way gets a token with no roles and no permissions: show
them a page that says so, not an error. The kit's `/auth/sign-in` starts such a sign-in, with or without
`?organisation=`. Apply the manifest again to add or change the block; Matura refuses a block that breaks a rule and says
which.

An app without `launch.url` gets no link: owners and admins see its tile greyed out with **This app has no launch
address**. `GET /v1/tenants/{tid}/launcher` returns the same list as the page.

## How to check tokens in TypeScript or Go

An app without pages, such as an API for scripts, needs no sign-in kit: it checks the token in `Authorization: Bearer`.

| Language | With |
|---|---|
| [TypeScript](../../sdk/typescript/README.md#verify-tokens-express-nextjs) | `new Verifier({ issuer, audience: "notes" })`, then `authenticate(verifier, headers)` and `requirePermission(principal, "note.read")` |
| [Go](../../sdk/go/README.md) | `matura.NewVerifier`, then the middleware `matura.Middleware(verifier)` and `matura.RequirePermission("note.read")` |
| [Python](../../sdk/python/README.md) | `Verifier`, then `MaturaFastAPI(verifier).require_permission("note.read")` |

Without a token, or with one for another app, the answer is `401`; without the permission it is `403`. An address that pages
and scripts both use can have both: ask the kit for `bearer`.

## How to test your app

Make test tokens without Keycloak:

```python
from matura import Verifier
from matura.testing import FakeIssuer

issuer = FakeIssuer(audience="notes")
verifier = Verifier(issuer.issuer, "notes", jwks=issuer.jwks)
caller = verifier.verify(issuer.token(perms=["note.read"]))
assert caller.has("note.read") and not caller.has("note.write")
```

Then:

1. Create records as one organisation and try to read them as another, through every route.
2. Run the [conformance kit](../guide/conformance.md) before each release. Give every resource of the manifest's
   `conformance.resources` a `read` endpoint with `{id}`: without it the run does not count for the
   [isolation level](../guide/isolation-levels.md#when-a-kit-run-is-incomplete) customers are shown.
3. Go through the [ship checklist](../guide/designing-apps-for-matura.md#12-checklist-before-you-ship).

SDK guides: [Python](../../sdk/python/README.md), [TypeScript](../../sdk/typescript/README.md),
[Go](../../sdk/go/README.md).

## Storage per organisation

You need this part only when Matura makes a database, a cache or a queue for each organisation; an app that keeps
its own storage, with the organisation's id on every row, does not.

### How to prepare your test machine

1. [Start Matura](getting-started.md#how-to-start-matura) with real sign-in, make an
   [operator](getting-started.md#how-to-make-yourself-the-operator) and two
   [organisations](getting-started.md#how-to-create-your-first-organisation-and-invite-someone).
2. Also start Valkey, a cache and message server:

   ```sh
   docker compose -f deploy/compose/compose.yaml --profile valkey up -d
   ```

3. As operator, [register both servers](operators.md#how-to-register-a-database-or-cache-server) (Postgres and
   Valkey). **You should see** **Usable** for each.
4. Say in your app's manifest what each organisation needs, leaving out what you do not use. Apply it and enable the app
   for both organisations:

   ```yaml
   tenancy: {modes: [shared], managers: [platform]}   # shared: one database, rows kept apart; made by Matura
   services:
     - {name: cache, kind: valkey, modes: [shared], manager: platform}
     - {name: queue, kind: valkey, modes: [shared], manager: platform}
     - {name: jobs, kind: celery, broker: queue, results: queue, database: main}
   ```

   **You should see** `main`, `cache` and `queue` listed under the app, marked `provisioned`.
5. Run your app in a container on Matura's Docker network, because `postgres` and `valkey` are names in it:
   `docker run --network matura_default …` (`docker network ls` lists it under your Compose project's name). There
   Matura has other addresses than in your browser, so set `MATURA_URL=http://maturad:6001`,
   `MATURA_ISSUER_INTERNAL=http://keycloak:6002/realms/matura` and `MATURA_PORTAL_URL=http://localhost:6001/portal/`
   as well, and keep `MATURA_ISSUER` as it was. On a real server there is one address for all.

The code below is Python, for the app you made with [fastapi.md](../integrate/fastapi.md); install the SDK with
`[fastapi,postgres,migrate,cache,celery]`. In it `notes` is the app's slug, and `MATURA_APP_SECRET` holds
[the app's own secret](#how-to-get-your-apps-secret), not the sign-in client's.

### How to give each organisation its own data in PostgreSQL

1. The manifest says `tenancy: {modes: [shared], managers: [platform]}`.
2. Save this as `migrate.py` and run it. It makes your tables for every organisation. Every table has a `tenant_id` column
   and a **row-level security** rule: the database itself hides other organisations' rows.

   ```python
   import os
   import sys

   from sqlalchemy import Connection, text

   from matura import SyncMaturaAPI
   from matura.migrate import MigrationTarget, Migrator

   TENANT = "nullif(current_setting('matura.tenant_id', true), '')::uuid"


   def upgrade(connection: Connection, target: MigrationTarget) -> None:
       for statement in (
           f"""CREATE TABLE IF NOT EXISTS note (
                   id bigserial PRIMARY KEY,
                   tenant_id uuid NOT NULL DEFAULT {TENANT},
                   title text NOT NULL)""",
           "ALTER TABLE note ENABLE ROW LEVEL SECURITY",
           "ALTER TABLE note FORCE ROW LEVEL SECURITY",
           "DROP POLICY IF EXISTS tenant_isolation ON note",
           f"CREATE POLICY tenant_isolation ON note USING (tenant_id = {TENANT})",
       ):
           connection.execute(text(statement))


   api = SyncMaturaAPI(os.environ["MATURA_URL"], "notes", "notes", os.environ["MATURA_APP_SECRET"])
   report = Migrator(api, upgrade).migrate_all()
   for result in report.results:
       print(result)
   sys.exit(0 if report.ok else 1)
   ```

   **You should see** one line per organisation with `status='migrated'` and `reported_ready=True`.
3. In a request, open a database session that is already limited to the person's organisation:

   ```python
   from matura import MaturaAPI, TenantError
   from matura.db import TenantRouter
   from matura.fastapi import tenant_problem

   api = MaturaAPI(os.environ["MATURA_URL"], "notes", "notes", os.environ["MATURA_APP_SECRET"])
   tenants = TenantRouter(api)                                 # one per process
   app.add_exception_handler(TenantError, tenant_problem)      # 503 tenant-not-ready, and the like


   @app.get("/api/notes")
   async def list_notes(s: Session = Depends(signin.require(permission="note.read", bearer=True))):
       async with tenants.tenant_session(s.principal) as db:   # commits when the block ends
           return list(await db.scalars(text("SELECT title FROM note ORDER BY id")))
   ```

4. When a new organisation enables the app, run `migrate.py` again, or react to the `placement.provisioned` webhook. Until
   then the answer is `503 tenant-not-ready`.

Check it: add a note, click **Switch organisation**, and list notes. The first note is not there.

Modes: `shared` (one database, rows kept apart), `schema` (a schema each) and `database` (a database each). Your code
stays the same ([storage modes](../guide/designing-apps-for-matura.md#73-storage-modes)). In `shared` and `schema`
mode, database notifications, advisory locks, table names and sizes **cross organisations** (never the rows). Put the
organisation id in channel names and lock keys, treat them as public, and use `database` mode if that is not enough.

Database passwords made by Matura change every 30 days. The SDK asks for the new one by itself. If your code connects
without the SDK, ask for credentials again at `expires_at` and whenever the database refuses the login.

### How to let Matura erase a person's data in your app

When a person is deleted, your app hears `membership.removed` and `user.deleted`. If your data map marks the columns
that name a person, Matura (or `matura data agent`) also erases that person's rows, one organisation at a time:

1. In the manifest's `data` block, add `person` to the tables that name a person. `"erase": "delete"` for rows that are
   the person's alone (tokens, private conversations); `"erase": "clear", "clear": ["created_by"]` for rows others use,
   which keep their content and forget the person.
2. If those columns hold your own id of a person, add `"people": {"table": "app_user", "column": "id", "matura_id":
   "matura_sub", "type": "text"}` and list `app_user` under `shared` (with `person` and the columns to clear there).
   Without `people` the columns hold Matura's user id (the token's `sub`).
3. Run `matura data grants --purpose delete --from-database` again: the delete login now also needs `UPDATE` on the
   columns to clear.
4. Apply the manifest. The preview says the change "changes what erasing a person removes", and the operator approves
   the map again.

With `delete.by: app` your own code erases; you may tell Matura what it erased:
`POST /v1/apps/{app}/users/{uid}:erased` with `{"report": {"counts": {"notes": 12}}}`. Text that mentions a person by
name is not found by the map: erase it yourself if you must. The [data map guide, section 18](../guide/data-map.md#18-erasing-a-person-inside-your-app)
has the rules and the findings.

### How to print the row-level security rules for your tables

If your tables carry the organisation's id, let the database refuse other organisations' rows. With the `data` block of
your manifest ([the data map](../guide/data-map.md)):

1. Say `"protection": "rls"` and, in `session`, the setting your app sets on each request:
   `"session": {"app.tenant_id": "{tenant_id}"}`.
2. Print the statements: `matura data rls --manifest manifest.json > rls.sql`. Matura only prints; put the file in your
   own migration. It makes a policy per table (by the organisation's column, or through the parent table), and turns on
   and forces row-level security. Running it twice does no harm.
3. At the start of every transaction your app runs `SELECT set_config('app.tenant_id', '<organisation id>', true)`. A
   transaction that does not sees no rows.
4. Check a database: `matura data rls --check --manifest manifest.json --tenant <id> --tenant <another id>`. It lists tables
   without forced security, a login that bypasses it, and whether one organisation's session sees another's rows.

To keep a column out of what an organisation can download (an encrypted key), list it in the table's `secret` in the map.

### How to use Valkey or Redis

1. Add a `valkey` service to the manifest (`cache` above).
2. Use the SDK's helper, and start **every** key and channel name with `cache.key()` or `cache.channel()`:

   ```python
   caches = TenantCaches(api, service="cache")      # from matura.cache; one per process

   async with caches.for_tenant(s.principal) as cache:
       await cache.client.set(cache.key("greeting"), "hello", ex=60)
   ```

In `shared` mode that prefix is the **only** thing keeping organisations apart. `SCAN`, `KEYS` and flush commands are
refused. More: [Valkey rules](../guide/designing-apps-for-matura.md#73-storage-modes).

### How to run background jobs with Celery

Python only.

1. The manifest needs a `valkey` service in `shared` mode (`queue`) and a `celery` service that names it (`jobs`).
2. Create the app with `MaturaCelery`, in `tasks.py`. Do not set `CELERY_BROKER_URL` or `CELERY_RESULT_BACKEND`.

   ```python
   import os

   from sqlalchemy import text

   from matura import SyncMaturaAPI
   from matura.celery import MaturaCelery
   from matura.db import SyncTenantRouter

   api = SyncMaturaAPI(os.environ["MATURA_URL"], "notes", "notes", os.environ["MATURA_APP_SECRET"])
   # check_contract=False: this sample does not keep Matura's copy tables up to date
   jobs = MaturaCelery("tasks", api=api, broker="queue", results="queue",
                       database=SyncTenantRouter(api), check_contract=False)


   @jobs.task
   def add_summary() -> None:
       with jobs.session() as db:      # the organisation the task was sent for
           count = db.execute(text("SELECT count(*) FROM note")).scalar()
           db.execute(text("INSERT INTO note (title) VALUES (:title)"), {"title": f"Summary: {count} notes"})
   ```

3. Send a task for the person's organisation with `with jobs.acting_for(s.principal): add_summary.delay()`. Never pass the
   organisation as an argument.
4. In the task, `jobs.session()` gives that organisation's database.
5. Run a worker: `celery -A tasks worker -l info`. Run one `celery beat` if you schedule tasks.

`tasks.py` sets `check_contract=False` because this sample keeps no copy of Matura's tables up to date. In a real app,
sync them and leave it on. Make tasks safe to run twice. Anyone with your app secret can send tasks for any of your
organisations, so guard it.
