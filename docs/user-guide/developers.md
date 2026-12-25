# For app developers

Connect an app so people sign in with Matura, the app knows their organisation and permissions, and each
organisation's data stays apart.

Matura decides **who** someone is, **which organisation** they act for and **what they may do**. Your app keeps its
own data. Do not build your own sign-up, members or roles pages.

The samples are small, for learning. The full design rules are in
[Designing an app for Matura](../guide/designing-apps-for-matura.md).

- [Run the sample](#run-the-sample)
- [How to prepare your test machine](#how-to-prepare-your-test-machine)
- [How to register your app](#how-to-register-your-app)
- [How to get your app's secret](#how-to-get-your-apps-secret)
- [How to build and run the sample](#how-to-build-and-run-the-sample)
- [How sign-in and permissions work](#how-sign-in-and-permissions-work)
- [How to switch organisation](#how-to-switch-organisation)
- [How to put your app on the organisation's home page](#how-to-put-your-app-on-the-organisations-home-page)
- [How to give each organisation its own data in PostgreSQL](#how-to-give-each-organisation-its-own-data-in-postgresql)
- [How to let Matura erase a person's data in your app](#how-to-let-matura-erase-a-persons-data-in-your-app)
- [How to print the row-level security rules for your tables](#how-to-print-the-row-level-security-rules-for-your-tables)
- [How to use Valkey or Redis](#how-to-use-valkey-or-redis)
- [How to run background jobs with Celery](#how-to-run-background-jobs-with-celery)
- [How to check tokens in TypeScript or Go](#how-to-check-tokens-in-typescript-or-go)
- [How to test your app](#how-to-test-your-app)

The SDKs (ready-made libraries) are not published yet. Use them from your copy of the Matura code.

## Run the sample

[The quick start](getting-started.md#the-quick-start) runs a sample app, Notes, at http://localhost:6010 with people who
can sign in. Its code is in [`examples/fastapi`](../../examples/fastapi/README.md): one file of Python with sign-in,
sign-out, switching organisation, a page and an API route that check permissions, and the manifest that registers it.
Read it, change it, and start again with `make quickstart`.

The rest of this page builds an app that also keeps each organisation's data in PostgreSQL.

## How to prepare your test machine

1. [Start Matura](getting-started.md#how-to-start-matura) with real sign-in, make an
   [operator](getting-started.md#how-to-make-yourself-the-operator) and an
   [organisation](getting-started.md#how-to-create-your-first-organisation-and-invite-someone).
2. Also start Valkey, a cache and message server:

   ```sh
   docker compose -f deploy/compose/compose.yaml --profile valkey up -d
   ```

3. As operator, [register both servers](operators.md#how-to-register-a-database-or-cache-server) (Postgres and
   Valkey). **You should see** **Usable** for each.

## How to register your app

1. Save this as `notes.json`. It lists where sign-in may return to, what the code checks (**permissions**), which
   **roles** hold them, and which services each organisation needs.

   ```json
   {
     "slug": "notes",
     "name": "Notes",
     "auth": {"redirect_uris": ["http://localhost:8000/callback"], "public_client": true},
     "permissions": [{"name": "note.read"}, {"name": "note.write"}],
     "roles": [
       {"name": "editor", "permissions": ["note.read", "note.write"]},
       {"name": "reader", "permissions": ["note.read"]}
     ],
     "default_role": "reader",
     "owner_role": "editor",
     "tenancy": {"modes": ["shared"], "managers": ["platform"]},
     "services": [
       {"name": "cache", "kind": "valkey", "modes": ["shared"], "manager": "platform"},
       {"name": "queue", "kind": "valkey", "modes": ["shared"], "manager": "platform"},
       {"name": "jobs", "kind": "celery", "broker": "queue", "results": "queue", "database": "main"}
     ]
   }
   ```

   | Setting | Meaning |
   |---|---|
   | `slug` | Your app's short name. Also its client id. |
   | `redirect_uris` | Where sign-in may send people back. |
   | `public_client` | `true`: sign-in uses PKCE and needs no secret. |
   | `default_role` | The role Matura suggests when an admin gives someone a role; it is not granted by itself. `owner_role` is the role an organisation's owners hold without being given it. |
   | `tenancy` | `shared` mode, storage managed by Matura (`platform`). |
   | `services` | A cache, a queue and Celery. Leave out what you do not need. |

2. As operator, [register it](operators.md#how-to-register-an-app) by pasting the file. A script can instead run
   `matura app apply notes.json` ([details](../guide/designing-apps-for-matura.md#registering-the-app)).
3. As an organisation owner, open **App access** and click **Enable** on Notes. Do this for a second organisation too,
   so you can see that their data stays apart.

**You should see** `main`, `cache` and `queue` listed under the app, marked `provisioned`.

## How to get your app's secret

Your app's server uses a secret to ask Matura for database and cache logins.

1. As operator, open **Apps** → **Notes**. Click **New secret**, label it and click **Create secret**.
2. Copy it now. It is shown once.
3. Create a folder `notes-app` and put a file `app.env` in it:

   ```sh
   MATURA_URL=http://maturad:6001
   MATURA_ISSUER=http://localhost:6002/realms/matura
   MATURA_BACKCHANNEL=http://keycloak:6002/realms/matura
   MATURA_CLIENT_ID=notes
   MATURA_CLIENT_SECRET=paste-the-secret-here
   ```

Keep this file out of version control.

The **issuer** is the address that signs tokens, as your browser sees it. Your app runs in a container, so it reaches
Keycloak and Matura by their Docker names. On a real server there is only one address: leave
`MATURA_BACKCHANNEL` out.

## How to build and run the sample

1. From the Matura code folder, build an image that holds the Python SDK:

   ```sh
   docker build -t matura-python -f - sdk/python <<'EOF'
   FROM python:3.12-slim
   COPY . /sdk
   RUN pip install --no-cache-dir "/sdk[fastapi,postgres,migrate,cache,celery]" uvicorn authlib
   EOF
   ```

2. In `notes-app`, save these four files.

   `app.py` (sign-in, permissions and the database):

   ```python
   import os
   import secrets

   from authlib.integrations.httpx_client import AsyncOAuth2Client, OAuthError
   from fastapi import Depends, FastAPI, HTTPException, Request
   from fastapi.responses import RedirectResponse
   from sqlalchemy import text
   from sqlalchemy.ext.asyncio import AsyncSession

   from matura import MaturaAPI, Principal, Verifier
   from matura.db import TenantRouter
   from matura.fastapi import MaturaFastAPI

   APP_URL = "http://localhost:8000"
   ISSUER = os.environ["MATURA_ISSUER"]          # what the browser sees
   OIDC = f"{ISSUER}/protocol/openid-connect"
   # where this container reaches Keycloak; on a real server both are the same address
   BACKCHANNEL = os.environ.get("MATURA_BACKCHANNEL", ISSUER) + "/protocol/openid-connect"

   api = MaturaAPI(os.environ["MATURA_URL"], "notes", os.environ["MATURA_CLIENT_ID"],
                   os.environ["MATURA_CLIENT_SECRET"])
   tenants = TenantRouter(api)
   matura = MaturaFastAPI(Verifier(ISSUER, "notes", jwks_url=f"{BACKCHANNEL}/certs"), tenants=tenants)
   app = FastAPI()
   matura.install(app)
   flows: dict[str, str] = {}                    # in memory: for this sample only


   def client() -> AsyncOAuth2Client:
       return AsyncOAuth2Client(client_id="notes", token_endpoint_auth_method="none", scope="openid",
                                redirect_uri=f"{APP_URL}/callback", code_challenge_method="S256")


   # --- sign-in and switching organisation ---------------------------------------------------------
   @app.get("/login")
   async def login(org: str | None = None):
       """org: an organisation's address name, "@choose" to be asked, or nothing."""
       verifier = secrets.token_urlsafe(48)
       extra = {"matura_tenant": org} if org else {}
       url, state = client().create_authorization_url(f"{OIDC}/auth", code_verifier=verifier, **extra)
       flows[state] = verifier
       response = RedirectResponse(url)
       response.set_cookie("state", state, httponly=True, samesite="lax")
       return response


   @app.get("/callback")
   async def callback(request: Request, state: str, code: str = "", error_description: str = ""):
       if state != request.cookies.get("state"):       # the same browser that started the sign-in
           raise HTTPException(400, "start again at /login")
       verifier = flows.pop(state, None)
       if verifier is None or not code:
           raise HTTPException(400, error_description or "start again at /login")
       try:
           async with client() as c:
               tokens = await c.fetch_token(f"{BACKCHANNEL}/token", code=code, code_verifier=verifier)
       except OAuthError as e:
           raise HTTPException(403, e.description) from None
       # A real app keeps tokens in a server session. The sample shows the token so you can try it.
       return {"access_token": tokens["access_token"], "refresh_token": tokens["refresh_token"]}


   # --- permissions --------------------------------------------------------------------------------
   @app.get("/me")
   async def me(p: Principal = Depends(matura.principal)):
       return {"user": p.email, "organisation": p.tenant_slug, "permissions": p.permissions}


   # --- one database per organisation, chosen for you ----------------------------------------------
   @app.get("/notes")
   async def list_notes(p: Principal = matura.require_permission("note.read"),
                        db: AsyncSession = Depends(matura.tenant_session)):
       rows = await db.execute(text("SELECT title FROM note ORDER BY id"))
       return [r.title for r in rows]


   @app.post("/notes", status_code=201)
   async def add_note(title: str, p: Principal = matura.require_permission("note.write"),
                      db: AsyncSession = Depends(matura.tenant_session)):
       await db.execute(text("INSERT INTO note (title) VALUES (:title)"), {"title": title})
       return {"title": title}
   ```

   Add this to the **end** of `app.py` (cache and background jobs):

   ```python
   # --- a cache per organisation --------------------------------------------------------------------
   from matura.cache import TenantCaches

   caches = TenantCaches(api, service="cache")


   @app.post("/visits")
   async def visits(p: Principal = Depends(matura.principal)):
       async with caches.for_tenant(p) as cache:
           # start every key with cache.key(): it keeps organisations apart
           return {"visits": await cache.client.incr(cache.key("visits"))}


   # --- background jobs -----------------------------------------------------------------------------
   from tasks import add_summary, jobs


   @app.post("/summary", status_code=202)
   def summary(p: Principal = matura.require_permission("note.write")):
       with jobs.acting_for(p):        # the task runs for this person's organisation
           add_summary.delay()
       return {"queued": True}
   ```

   `migrate.py` (creates your tables for every organisation):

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


   api = SyncMaturaAPI(os.environ["MATURA_URL"], "notes", os.environ["MATURA_CLIENT_ID"],
                       os.environ["MATURA_CLIENT_SECRET"])
   report = Migrator(api, upgrade).migrate_all()
   for result in report.results:
       print(result)
   sys.exit(0 if report.ok else 1)
   ```

   `tasks.py` (the background job):

   ```python
   import os

   from sqlalchemy import text

   from matura import SyncMaturaAPI
   from matura.celery import MaturaCelery
   from matura.db import SyncTenantRouter

   api = SyncMaturaAPI(os.environ["MATURA_URL"], "notes", os.environ["MATURA_CLIENT_ID"],
                       os.environ["MATURA_CLIENT_SECRET"])
   # check_contract=False: this sample does not keep Matura's copy tables up to date
   jobs = MaturaCelery("tasks", api=api, broker="queue", results="queue",
                       database=SyncTenantRouter(api), check_contract=False)


   @jobs.task
   def add_summary() -> None:
       with jobs.session() as db:      # the organisation the task was sent for
           count = db.execute(text("SELECT count(*) FROM note")).scalar()
           db.execute(text("INSERT INTO note (title) VALUES (:title)"), {"title": f"Summary: {count} notes"})
   ```

   And a `Dockerfile`:

   ```dockerfile
   FROM matura-python
   COPY *.py /app/
   WORKDIR /app
   ```

3. In `notes-app`, build, create the tables, then start the web app and the worker:

   ```sh
   docker build -t notes-app .
   docker run --rm --network matura_default --env-file app.env notes-app python migrate.py
   docker run -d --name notes-web --network matura_default --env-file app.env \
     -p 127.0.0.1:8000:8000 notes-app uvicorn app:app --host 0.0.0.0 --port 8000
   docker run -d --name notes-worker --network matura_default --env-file app.env \
     notes-app celery -A tasks worker -l info
   ```

   **You should see** one line per organisation with `status='migrated'` and `reported_ready=True`.

4. Open http://localhost:8000/login and sign in. In more than one organisation, you are asked which.

   **You should see** a page of text holding `access_token` and `refresh_token`. Real apps never show these.

5. Copy the access token (without quotes) and try the app. The token lasts 5 minutes.

   ```sh
   TOKEN=paste-the-access-token
   AUTH="Authorization: Bearer $TOKEN"
   curl -H "$AUTH" http://localhost:8000/me
   curl -X POST -H "$AUTH" "http://localhost:8000/notes?title=Hello"
   curl -H "$AUTH" http://localhost:8000/notes
   curl -X POST -H "$AUTH" http://localhost:8000/visits
   curl -X POST -H "$AUTH" http://localhost:8000/summary
   curl -H "$AUTH" http://localhost:8000/notes
   ```

   **You should see** your organisation and permissions; your note; a visit count; and, a few seconds after
   `/summary`, a note starting **Summary:** (run the last command again if it is not there yet).

To remove the sample: `docker rm -f notes-web notes-worker`.

| Problem | Fix |
|---|---|
| `network matura_default not found` | The network is named after your Compose project. List it with `docker network ls`. |
| Other ports than 6001 and 6002 | Change them in `app.env`. |
| `503 tenant-not-ready` | Run `migrate.py` again. It is also needed after a new organisation enables the app. |
| The app's storage shows **failed** | The operator checks the [server](operators.md#how-to-register-a-database-or-cache-server): too old, or the name is already taken. |
| `403` "you need the permission note.write" | Give the person the `editor` role under **App access**, then sign in again. |

## How sign-in and permissions work

1. Your app sends the browser to Keycloak with **authorisation code and PKCE** (any OpenID Connect library does it).
2. Keycloak returns a **token**. It names the user, the organisation and the permissions.
3. On every request, your app checks the token: signature, issuer, audience (your client id) and expiry. The SDK
   does this: `Verifier`.
4. Your app checks a **permission**, never a role name: `matura.require_permission("note.write")`.

Also remember:

- Use the user id from the token as the key for a person, never their email.
- Never take the organisation from a request header or address. Take it from the token.
- Removed people may keep a valid token for up to 5 minutes. Poll the revocation list to stop it sooner
  ([Python SDK](../../sdk/python/README.md)).
- To keep names and members of people who are not signed in, receive webhooks and read the change feed
  ([guide](../guide/designing-apps-for-matura.md#8-keeping-the-directory-in-sync-level-2)). The sample skips this.

## How to switch organisation

Add `matura_tenant` to the sign-in request. The sample's `/login` does it.

| Open | Result |
|---|---|
| `http://localhost:8000/login?org=@choose` | Matura asks which organisation |
| `http://localhost:8000/login?org=acme` | Signs in to the organisation with address name `acme` |

![Page asking the person to choose an organisation](images/choose-organisation.png)

Without a page change, ask for a new token with the refresh token:

```sh
curl -s http://localhost:6002/realms/matura/protocol/openid-connect/token \
  -d grant_type=refresh_token -d client_id=notes \
  -d refresh_token="$REFRESH_TOKEN" -d matura_tenant=acme
```

**You should see** a new access token for that organisation. If Matura refuses, `error_description` says why
([list](troubleshooting.md#apps-for-developers)).

To draw your own list of organisations, call `api.my_tenants(access_token)` from your server.

## How to put your app on the organisation's home page

The portal shows each member a tile for every app they have a role in, on their organisation's portal
(`/portal/o/<address name>`, **Your apps**), on its home for owners and admins, and in the top bar's **Apps** menu.
An organisation's own portal reads the same list from the [Portal API](../spec/04-portal-api.md). Add a `launch` block
to the manifest so that the tile opens your app:

```json
"launch": {
  "url": "http://localhost:8000/login?org={tenant}",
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
them a page that says so, not an error. The sample's `/login?org=`
does this ([above](#how-to-switch-organisation)). Apply the manifest again to add or change the block; Matura refuses
a block that breaks a rule and says which.

An app without `launch.url` gets no link: owners and admins see its tile greyed out with **This app has no launch
address**. `GET /v1/tenants/{tid}/launcher` returns the same list as the page.

## How to give each organisation its own data in PostgreSQL

The sample already does this. The parts are:

1. The manifest says `"tenancy": {"modes": ["shared"], "managers": ["platform"]}`.
2. `migrate.py` runs for every organisation. Every table has a `tenant_id` column and a **row-level security** rule:
   the database itself hides other organisations' rows.
3. A request uses `Depends(matura.tenant_session)`. This is a database session already limited to the caller's
   organisation.
4. A new organisation enables the app: run `migrate.py` again, or react to the `placement.provisioned` webhook.

Check it: add a note, [switch organisation](#how-to-switch-organisation), and list notes. The first note is not there.

Modes: `shared` (one database, rows kept apart), `schema` (a schema each) and `database` (a database each). Your code
stays the same ([storage modes](../guide/designing-apps-for-matura.md#73-storage-modes)). In `shared` and `schema`
mode, database notifications, advisory locks, table names and sizes **cross organisations** (never the rows). Put the
organisation id in channel names and lock keys, treat them as public, and use `database` mode if that is not enough.

Database passwords made by Matura change every 30 days. The SDK asks for the new one by itself. If your code connects
without the SDK, ask for credentials again at `expires_at` and whenever the database refuses the login.

## How to let Matura erase a person's data in your app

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

## How to print the row-level security rules for your tables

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

## How to use Valkey or Redis

1. Add a `valkey` service to the manifest (the sample's `cache`).
2. Use the SDK's helper, and start **every** key and channel name with `cache.key()` or `cache.channel()`:

   ```python
   async with caches.for_tenant(principal) as cache:
       await cache.client.set(cache.key("greeting"), "hello", ex=60)
   ```

In `shared` mode that prefix is the **only** thing keeping organisations apart. `SCAN`, `KEYS` and flush commands are
refused. More: [Valkey rules](../guide/designing-apps-for-matura.md#73-storage-modes).

## How to run background jobs with Celery

Python only.

1. The manifest needs a `valkey` service in `shared` mode (`queue`) and a `celery` service that names it (`jobs`).
2. Create the app with `MaturaCelery` (`tasks.py`). Do not set `CELERY_BROKER_URL` or `CELERY_RESULT_BACKEND`.
3. Send a task for the current organisation with `with jobs.acting_for(p):`. Never pass the organisation as an argument.
4. In the task, `jobs.session()` gives that organisation's database.
5. Run a worker, as above. Run one `celery beat` if you schedule tasks.

`tasks.py` sets `check_contract=False` because this sample keeps no copy of Matura's tables up to date. In a real app,
sync them and leave it on. Make tasks safe to run twice. Anyone with your app secret can send tasks for any of your
organisations, so guard it.

## How to check tokens in TypeScript or Go

Both samples accept a token on port 8000 (stop `notes-web` first) and need the permission `note.read`.

**TypeScript** (Node.js 20 or newer):

1. In the Matura code folder: `cd sdk/typescript && npm ci`
2. In a new folder: `npm init -y && npm install /path/to/matura/sdk/typescript`
3. Save `server.mjs`:

   ```js
   import { createServer } from "node:http";
   import { Verifier, authenticate, requirePermission, InvalidToken, Forbidden } from "@matura/sdk";

   const verifier = new Verifier({ issuer: process.env.MATURA_ISSUER, audience: "notes" });

   createServer(async (req, res) => {
     try {
       const p = requirePermission(await authenticate(verifier, req.headers), "note.read");
       res.end(JSON.stringify({ organisation: p.tenantSlug, user: p.email }));
     } catch (err) {
       if (!(err instanceof InvalidToken || err instanceof Forbidden)) throw err;
       res.writeHead(err.status).end(JSON.stringify({ detail: err.message }));
     }
   }).listen(8000);
   ```

4. Run `MATURA_ISSUER=http://localhost:6002/realms/matura node server.mjs`, then
   `curl -H "$AUTH" http://localhost:8000/`.

**Go** (1.26 or later):

1. In a new folder, save `main.go`:

   ```go
   package main

   import (
   	"encoding/json"
   	"log"
   	"net/http"
   	"os"

   	matura "github.com/marunsct/Platform/sdk/go"
   )

   func main() {
   	verifier, err := matura.NewVerifier(matura.VerifierOptions{
   		Issuer:   os.Getenv("MATURA_ISSUER"),
   		Audience: "notes",
   		JWKSURL:  os.Getenv("MATURA_JWKS_URL"), // empty: found from the issuer
   	})
   	if err != nil {
   		log.Fatal(err)
   	}
   	read := func(w http.ResponseWriter, r *http.Request) {
   		p, _ := matura.PrincipalFrom(r.Context())
   		_ = json.NewEncoder(w).Encode(map[string]string{"organisation": p.TenantSlug, "user": p.Email})
   	}
   	auth := matura.Middleware(verifier)
   	http.Handle("GET /", auth(matura.RequirePermission("note.read")(http.HandlerFunc(read))))
   	log.Fatal(http.ListenAndServe(":8000", nil))
   }
   ```

2. Run these, with the path to your copy of Matura:

   ```sh
   go mod init notes-go
   go mod edit -replace github.com/marunsct/Platform/sdk/go=/path/to/matura/sdk/go
   go mod tidy
   MATURA_ISSUER=http://localhost:6002/realms/matura go run .
   ```

**You should see** `{"organisation":"...","user":"..."}` from `curl`, and `401` without a token.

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
