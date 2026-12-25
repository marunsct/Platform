# For operators

The **operator** looks after the whole installation. Your pages are under **Installation** in the portal
(`/portal/operator`). The sidebar takes another colour there and says **Installation: operator pages, across every
organisation**, to remind you that changes affect the whole installation.

- [How to become an operator](#how-to-become-an-operator)
- [How to register a database or cache server](#how-to-register-a-database-or-cache-server)
- [How to register an app](#how-to-register-an-app)
- [How to give an app a secret or a webhook](#how-to-give-an-app-a-secret-or-a-webhook)
- [How to create a plan](#how-to-create-a-plan)
- [How to create an organisation for a customer](#how-to-create-an-organisation-for-a-customer)
- [How to suspend, delete or restore an organisation](#how-to-suspend-delete-or-restore-an-organisation)
- [How to see what a deleted organisation still waits for](#how-to-see-what-a-deleted-organisation-still-waits-for)
- [How to register the login Matura counts with](#how-to-register-the-login-matura-counts-with), and
  [when Matura deletes by itself](#when-matura-deletes-by-itself)
- [How to set up the export of an app's data](#how-to-set-up-the-export-of-an-apps-data)
- [How to check that an app's database keeps organisations apart](#how-to-check-that-an-apps-database-keeps-organisations-apart)
- [How to get support access](#how-to-get-support-access)
- [How to manage a user account](#how-to-manage-a-user-account)
- [How to see what apps erased of a deleted person](#how-to-see-what-apps-erased-of-a-deleted-person)
- [How to free an email address](#how-to-free-an-email-address)
- [How to turn on Google or GitHub sign-in](#how-to-turn-on-google-or-github-sign-in)
- [How to stop asking for a second factor](#how-to-stop-asking-for-a-second-factor)
- [How to control self sign-up](#how-to-control-self-sign-up)
- [How to control organisations' own portals](#how-to-control-organisations-own-portals)
- [How to set up the assistant](#how-to-set-up-the-assistant)
- [How to bring the sign-in server up to date](#how-to-bring-the-sign-in-server-up-to-date)
- [How to make a token for a script](#how-to-make-a-token-for-a-script)
- [How to show the audit log was not rewritten](#how-to-show-the-audit-log-was-not-rewritten)
- [How to check the installation is healthy](#how-to-check-the-installation-is-healthy)

## How to become an operator

Whoever runs the server makes you one with the command `maturad operator add`. Then sign in to the portal and set up a
second factor at once: until you do, whoever knows your password could set up their own.

- On a test machine: [the command](getting-started.md#how-to-make-yourself-the-operator).
- In production: [first operator](production.md#how-to-create-the-first-operator).

**Second factor needed** on screen? You signed in without one (for example through a company sign-in). Click
**Continue with your second factor**.

**This sign-in needs a second factor, and ... Ask your administrator to fix this.** The sign-in server cannot set up
or ask for a second factor. As its administrator, open **Authentication** → **Required actions** and enable the action
the message names (normally **Configure OTP**). If it says a factor "was not asked for", check the sign-in flows
([passkeys and flows](../guide/kubernetes.md#a-second-factor-for-operators)). Everyone who needs a second factor is
affected, not only operators.

## How to register a database or cache server

Do this if apps ask Matura to create their databases, caches or queues. You run the server; Matura only uses it.

1. Open **Services** and click **Register instance**.
2. Choose the **Kind**: Postgres, or Valkey or Redis 7+.
3. Fill in a **Name**, **Host**, **Admin user**, **Admin password** and **TLS**. The host name must work for both
   Matura and your apps.
4. Click **Register**, then **Test**.

**You should see** **Usable:** with the server's version.

On a test machine use:

| Field | Postgres | Valkey |
|---|---|---|
| Host | `postgres` | `valkey` |
| Admin user | `postgres` | `default` |
| Admin password | `postgres-dev` | `matura-valkey-development-0001` |
| TLS | `disable` | `disable` |

Valkey is not started by default. See [the developer guide](developers.md#how-to-prepare-your-test-machine).
Requirements for a real Valkey server: [Kubernetes guide](../guide/kubernetes.md#registering-an-existing-valkey).

- Use **PostgreSQL 15 or newer**. Matura creates nothing new on an older server: the app's storage shows **failed**
  with `PostgreSQL 15 or newer is required`.
- Matura uses a database, schema, role or Valkey user that already exists only if it can tell it is that app's. If not,
  the storage shows **failed** with `already exists ... Matura did not make it for this app` and nothing is touched.
  Open the organisation under **Organisations** to read the message, then follow
  [names on data servers](../guide/upgrade.md#names-on-data-servers-migration-0055).
- Matura changes the passwords it made on these servers every 30 days. If something else holds them (such as a
  connection pooler), keep it updated, or set `MATURA_POSTGRES_PASSWORD_ROTATION=off`
  ([how](production.md#how-to-change-a-setting)).
- **Drain** stops new use of a server. **Remove** works only when nothing uses it.

## How to register an app

An app is described by a **manifest**: a short JSON file listing its addresses, permissions and roles.
The developer writes it ([example](developers.md#how-to-register-your-app)).

1. Open **Apps** and click **Register app**.
2. Paste the manifest into **Manifest** and click **Preview changes**.
3. Read the list of changes. Click **Register**.

![Register an app dialog showing the pasted manifest and a table of what will be added](images/operator-register-app.png)

**You should see** the app's page with its roles. Matura also creates the app's sign-in settings. For a
"confidential" app, copy the secret shown once.

- **Change an app:** open it, click **Update from manifest**, preview, then **Apply changes**.
- **Change roles:** use **New role**, **Edit** or **Delete** on the app's page. This applies to every organisation.
- **Apps registered before this release** whose manifest does not say who confirms the app's storage: if the app
  keeps its data in shared tables, and does not confirm an organisation's storage within an hour
  (`MATURA_APP_READY_GRACE`, chart `maturad.appReadyGrace`; `off` turns it off), Matura marks it ready itself, shows
  "assumed ready: no confirmation from the app after 1h" and writes `binding.assumed-ready` to the organisation's audit
  log. An app whose manifest says `"ready": "app"` is never marked: Matura waits as long as it takes.

## How to give an app a secret or a webhook

1. Open **Apps** and click the app.
2. **Secret** (lets the app's server call Matura): click **New secret**, label it, click **Create secret**. Copy it
   now, then confirm you copied it.
3. **Webhook** (Matura tells the app about changes): click **Add webhook**, type an HTTPS address. Copy the signing key
   shown once. Click **Test** to check the address answers. If the app's manifest names the address
   (`events.webhook_url`), you do not need this step: **Update from manifest** shows "Applying makes a webhook endpoint
   at ...", and after **Apply changes** a dialog shows the signing key once. Copy it before you close the dialog; it
   cannot be shown again. Applying the same manifest again changes nothing, a new address in the manifest changes the
   same webhook, and taking the address out leaves the webhook where it is: delete it here if you want it gone.
4. **A new signing key for a webhook** (it leaked, or it is time to change it): click **Rotate secret** on the webhook
   and confirm. The new key is shown once. For a day Matura signs with both keys, so the app keeps accepting events
   while you give it the new one. To choose another overlap (`0` stops the old key at once), send
   `POST /admin/v1/apps/<app>/webhooks/<id>:rotate-secret` with `{"overlap_seconds": 86400}`. Details:
   [key rotation](../guide/key-rotation.md#webhook-and-audit-stream-secrets).

## How to create a plan

A **plan** sets limits for organisations.

1. Open **Plans** and click **New plan**.
2. Type a **Plan id** (cannot change later) and a name. Set the limits (empty means no limit; for
   **Invitations a day**, the installation's own limit) and the apps.
3. Click **Create plan**.

An organisation without a plan has no limits. To give one a plan, open the organisation and click **Change plan**. To
give a plan to every organisation people create themselves, see
[production](production.md#how-to-limit-organisations-people-create-themselves).

## How to create an organisation for a customer

1. Open **Organisations** and click **New organisation**.
2. Type the **Name**, check the **Address name** (cannot change later), choose a **Kind** and **Plan**, and type the
   **Owner's email**.
3. Click **Create organisation**.

![New organisation dialog with name, address name, kind, plan and owner's email](images/operator-new-tenant.png)

**You should see** the organisation marked **Waiting for its owner**. The owner gets an email. You do not become a
member. The invitation's link is shown once: without a mail server, send it to the owner yourself. **Resend** makes a
new link, and **Change address** invites someone else.

By default, anyone who signs in can also create organisations, up to 10 each. To allow only operators, set
`MATURA_TENANT_SIGNUP=operators` (see
[production](production.md#how-to-limit-organisations-people-create-themselves)).

## How to suspend, delete or restore an organisation

Open **Organisations** and click the organisation.

| To | Click | Then |
|---|---|---|
| Stop access for now | **Suspend** | Give a reason and click **Suspend organisation**. Nothing is deleted. |
| Allow access again | **Resume** | Click **Resume organisation**. |
| Delete | **Delete** | Set the **Days until the purge** (empty means 30), type the address name and click **Delete organisation**. |
| Undo a deletion | **Restore** | Click **Restore organisation**. Works only before the purge date. |
| Unlock a locked-out organisation | **Lift IP allow-list** | |

The page also shows the **Organisation id**, which commands (`--tenant`) and API calls (`{tid}`) take.

## How to see what a deleted organisation still waits for

Open **Deletions** (under **Customers**). It lists organisations whose time to restore has passed and whose apps have
not all said that they deleted the organisation's data. For each organisation you see every app and service, its state,
since when it has waited and who must act: usually the app, which has to call `:deleted` when its data is gone. Matura
never assumes that. The exception is a service whose data map says `delete.by: matura`: there Matura deletes the
organisation's rows itself ([below](#when-matura-deletes-by-itself)) and **Who must act** says *Matura* while it does.

If you know an app's data of the organisation is gone (the app was removed, or you deleted the rows yourself), click
**Confirm data is gone** on that service. The dialog says what this does: the service is recorded as deleted, the
organisation can no longer be restored once all its services are, and your name is recorded in the organisation's and
the installation's audit logs. Matura cannot check the claim, so confirm only what you know. The same action is
`POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}:data-deleted`.

If the app's manifest declares a data map (a `data` block) and you
[registered a check login](#how-to-register-the-login-matura-counts-with) for the service, Matura does not take the
app's word for it. When the app says it deleted the organisation's data, Matura counts the organisation's rows in the
app's own database and finishes the service only when the count is zero, the count showed (table by table, in that very
run) that the login sees the rows it counts, and you approved the map it counts by. The **Matura's count** column shows the
latest result: *Counted: nothing is left*, or *6 rows remain in 2 tables*, or that the count could not be made.

When the count disagrees, the deletion is **held**: the service stays `retiring`, and **Who must act** says who. If rows
remain, it is the app: it has to delete the rest, and Matura counts again after a minute, then at longer distances up to
an hour, so an app that finishes later leaves the hold by itself. If the database could not be reached, the login was
refused or never tested, the map does not cover every table or has not been approved, or nothing in the run showed that
the login sees the rows of some table (so that a zero there proves nothing; the report names the table), it is you: fix
the check, or confirm on purpose. A database too large to count within the time budget (`MATURA_DATA_CHECK_BUDGET`) is
counted in parts, an hour or more apart.

**A hold is not lifted by removing the check.** When an organisation's deletion began with a check login and a map in
force, removing the login (only from your own sign-in, with a reason, while organisations are being deleted) or a
manifest that drops or changes the map does not finish it: the deletion stays held, with the reason, until the check
can be made again against an approved map, or you confirm on purpose. Each such change is in the organisation's audit
log.

**Confirm data is gone** then works like this:

- No count in the last hour: Matura starts one and tells you so (*Matura is counting*). Click again when it has
  finished.
- The latest count is zero: the service is finished.
- The latest count is anything else: Matura refuses and says what it counted. You can still confirm, from your own
  sign-in (an operator token cannot), by typing the organisation's address name and giving a reason of 10 to 500
  characters. The reason and what was counted go into the
  organisation's and the installation's audit logs; the customer's report says that you confirmed the deletion while
  rows were still counted, without your reason.
- No check login registered for the service: your word, as always. The report says *not checked*. Where Matura
  deletes the service's data itself and its latest turn did not find the data gone, Matura refuses the plain word in
  the same way, and you confirm with a reason.

**Held by Matura's count**, at the top of the page, lists the deletions that are held, with the app, the service and what
was counted; the organisation's table below is where you confirm on purpose. **Count now** on a service whose app manages
its own data asks Matura to count the organisation's rows at once with the registered login (it answers *the service has
no registered check login* when there is none). The result appears in the **Matura's count** column after a minute.

Two alerts help: `MaturaAppBindingWaiting` fires when an app has waited more than an hour for something it must
confirm ([alerts](../guide/alerts.md#maturaappbindingwaiting)), and `MaturaAppDataHeld` when a held deletion has
waited more than an hour since the app's claim ([alerts](../guide/alerts.md#maturaappdataheld)).

## How to register the login Matura counts with

Matura counts an organisation's rows in an app's own database with a login you register for each service that has a
data map. It can only read the key columns of the mapped tables: no content, no secret column.

**In the portal.** Open **Apps**, the app, and **Data map and database login**. For each service there:

- **Show grants**: type the name of the database role and press **Print statements**. You get the statements of step 1
  below to copy and run yourself.
- **Register login** (or **Replace login**): host, port, database, user name, password and connection security. The
  password field does not show what you type, the page does not keep it, and it is not shown again; maturad stores it
  sealed. If the server refuses the login, the field is cleared and the reason is shown.
- **Test login**: the codes of step 3 in words (once every 30 seconds at most). **Remove login** asks first, and while
  organisations that use the app are being deleted it asks for a reason.
- **Approve this map**: shows the map's hash and what a deletion would remove; your own decision, recorded with your
  name. A deletion finishes on Matura's count only against an approved map. A changed map needs a new approval.
- **Run isolation check**: asks for the check of the next section now. It needs a registered login.

**Runs** at the bottom of the page lists the app's counts and isolation checks with their results; **Report** opens one.
The same steps in the command line follow.

1. Print the statements that make the role, and run them yourself as the owner of the app's tables (Matura never runs
   them). Give the role a password:

   ```
   matura data grants --manifest manifest.json --purpose check --role matura_check
   ```

   or `GET /admin/v1/apps/{app}/data/{service}/grants?role=matura_check`. The role must be able to reach the database
   from where maturad runs: on Compose or Kubernetes that may need one more network line.
2. Register it. The password is read from an environment variable or a file, never an argument:

   ```
   MATURA_DATA_PASSWORD=… matura data login set --app notes --host db.internal --database notes \
       --username matura_check --sslmode require
   ```

   A private address is fine; link-local and cloud metadata addresses are refused. An operator token with the scope
   `data-logins:write` may register, test and remove a check login (removing it while organisations are being deleted
   needs your own sign-in). A login that can delete (`--purpose delete`) is a person's own
   decision: sign in as an operator, a token is refused. Matura deletes with it for a service whose map says
   `delete.by: matura` ([below](#when-matura-deletes-by-itself)).
3. Test it: `matura data login test --app notes`. The answer is a list of codes: the login is not a superuser and does
   not bypass row-level security, owns no mapped table, cannot truncate, insert, create or write; the map fits the
   database; and, where the app uses row-level security, whether a row of one of its live organisations was seen
   (`not-proven` means none was seen yet: it is accepted). Matura uses the login only once this test passed, and looks
   again at what it can do before every count. Each count shows again, table by table, that the login sees the rows:
   the test alone never makes a later zero believable.
4. See what Matura sees before a deletion: `matura data run --app notes --tenant <id> --kind plan --wait` counts, and
   changes nothing. Matura also makes one such count by itself when an organisation is deleted, and again when the
   grace period ends; the **Deletions** page shows it.

Reports are in the **Deletions** page, with `matura data runs --app notes --tenant <id>` and `matura data report --run
<id>`, and under `GET /admin/v1/data-runs` (`?held=true` lists the held deletions). A report holds table names, counts,
times and codes: never a row, a column's content or a host name.

**Approving a map** is a person's decision too: `matura data approve --app notes --manifest manifest.json` (or
`POST /admin/v1/apps/{app}/data/{service}:approve` with the hash you read). A count finishes a deletion only against an
approved map (otherwise the deletion is held as *unapproved*), Matura and the agent delete only by an approved map,
and a manifest that changes the map removes the approval. The preview of a manifest update says *changes what Matura deletes or checks* when it changes a map.

### When Matura deletes by itself

For a service whose data map says `delete.by: matura`, Matura does not wait for the app: once an organisation's time to
restore has passed, it deletes the organisation's rows in the app's database itself, a little at a time (30 seconds a
turn, between its other work), and finishes the service only when a count afterwards finds nothing left. What you do:

1. **Approve the map** (above). Until you do, the deletion waits, held, with *the data map of main awaits an operator's
   approval*; after a manifest changed the map, with *changed since an operator approved it*.
2. **For an app that manages its own database**, register a login that can delete: print its statements with
   `matura data grants --manifest manifest.json --purpose delete --role matura_delete --from-database`, run them as the
   owner of the tables, then register and test it from your own sign-in (`PUT` and `POST …/test` on
   `/admin/v1/apps/{app}/data/{service}/logins/delete`). Use the database's own address, not a connection pooler. For
   shared storage that Matura manages there is nothing to register: Matura uses the owner login it already holds.

Each turn is a run of kind `delete` in the service's runs. If a turn stops (the login is missing or refused, the map does
not fit the database, a foreign key refuses a row, the app is still writing), the deletion is **held**: it is listed
under **Held by Matura's count**, **Who must act** says *operator*, the reason is one line of codes (the names of the
table and constraint are in the line operators see, not in what the organisation is shown), and Matura
tries again after a minute, then at longer distances up to an hour (after an hour or more where the app's database is
too slow for a turn). Fix the cause, or confirm on purpose as above.
Rows already deleted stay deleted. The organisation's audit log records the end as `binding.data_deleted` with what was
deleted.

## How to set up the export of an app's data

Organisations' owners can download their rows of an app's own database, a file per table
([the guide](../guide/data-map.md#17-exporting-an-organisations-data)). It needs a login of the purpose `export`: one that
may read every column of the mapped tables except the ones the map marks secret, and nothing else. It is a different
login from the check login, which reads key columns only.

1. Print its statements with the owner's address: `matura data grants --manifest manifest.json --purpose export --role
   matura_export --from-database`. Run them as the owner of the tables and set the password. Read the statements first:
   the columns the map marks `secret` must not be in them.
2. Register it from your own sign-in (a token cannot): `PUT /admin/v1/apps/{app}/data/{service}/logins/export` with
   `host`, `port`, `database`, `username`, `password`, `sslmode`; then `POST …/logins/export/test`. The test refuses a
   login that is a superuser, bypasses row-level security, owns a mapped table or can write.
3. Approve the map as it is now, on the app's page or with `matura data approve`: an export reads by no other. A manifest
   that changes the map stops exports until you approve it again (`export-unapproved`).
4. Owners can now download it on **App access**. You can too, from your own sign-in:
   `POST /admin/v1/tenants/{tid}/apps/{app}/data-export`, or by command line with the export login's address in
   `DATABASE_URL`: `matura data export --manifest manifest.json --tenant ID --out DIR`.

An answer `export-unproven` means that nothing showed that the login reads the app's rows: test the login again, and
compare the map's `session` settings with the app's policies. An organisation without rows is told so, in JSON, instead
of a zip.

Each export is in the organisation's audit log as `app.data.exported`, or as `app.data.export_refused` with the code. Remove the login (`DELETE …/logins/export`) to
switch the export off; owners then hear that exporting is not set up. An answer to a member never names a server of
yours.

## How to check that an app's database keeps organisations apart

For an app that keeps all organisations in one database, Matura can ask the database itself, with the login of the
previous section (it reads, and writes nothing). It is on by itself once the service has a data map and a registered
check login: Matura checks each service daily and again when the map changes.

1. Read the latest result: `matura data isolation --app notes` (or `GET /admin/v1/apps/notes/isolation`; the portal
   shows the readiness control `install-app-isolation`). Exit 0 means `passed`.
2. To check now: `matura data isolation --app notes --run --wait`.
3. Read the findings: each names a table and what is wrong (the data map guide's
   [section 13](../guide/data-map.md#13-isolation-checks) lists them). `findings` needs the app's maker or you to act;
   `unproven` means nothing wrong was found and not everything could be shown: most often the map has no
   `runtime_role`, or in some protected table fewer than two organisations hold rows yet (every such table must be
   shown, not one), or the app's runtime role meets a policy the check login does not; `failed` means the check could not be made (the same causes as for
   counting: the network path or the login).
4. To try it on a copy of the database first: `matura data isolation --manifest manifest.json --tenant <id> --tenant
   <id of another>` with `DATABASE_URL` set to the check login.

**How the app says it joins Matura.** An app's manifest can declare an integration profile (`oidc`,
`directory` or `placement`; [integration profiles](../guide/integration-profiles.md)). The app's page shows it under
**Integration**, with what it guarantees. For the first two the words say "Protected at the door only": Matura
guarantees who gets in, not what the app does with one organisation's records. A profile never raises the isolation
level. **Update from manifest** marks a change of it.

**What the portal tells customers.** From this check, the conformance kit and the app's declaration, Matura works out an
[isolation level](../guide/isolation-levels.md) for each app and shows it, with the date of its evidence and what it does
not cover, on the app's page here (**Separation between organisations**), to organisation admins under the app on **App
access**, and in one line on the app's tile in the organisation's portal. The five levels are *Not declared*, *Door only*,
*Verified by probes (reported)*, *Database-enforced* and *Separate storage*. Evidence older than 30 days, for another
version of the manifest or of the data map, or with a failed check does not count: the level falls back, and the page
says why; a kit run that found one organisation reaching another's records keeps the app at *Door only* until a later
run passes, and a run that never asked for another organisation's records by id does not count: the page then says, after
**To make it count**, what the app's maker must declare in the manifest
([the steps](../guide/isolation-levels.md#when-a-kit-run-is-incomplete)). To raise a level, run the kit with `--report-to` and a token of the scope `app-conformance:<app slug>` (see
[Recording the result in Matura](../guide/conformance.md#recording-the-result-in-matura)) and register and test the
check login. A kit result is your report about the copy of the app you tested, and customers are told so; the page
shows who recorded it.

What to tell a customer: *"At the time of the check, the database hid one organisation's rows from a session set to
another, in the tables the app's maker says the database protects; no table with an organisation column was left out of
what is checked; and the login the app uses cannot go round the policies."* Do not tell them more: the check does not
show that the app asks for the right organisation on each request (the conformance kit shows that), it does not look at
the tables the app protects by its own code (they are listed as exceptions), and it is a statement about one moment.
Alerts: `MaturaIsolationCheckFailing` and `MaturaIsolationCheckStale` ([alerts](../guide/alerts.md)).

## How to get support access

You cannot see an organisation's members or logs without its permission.

1. Open the organisation under **Organisations**.
2. Click **Request support access**. Type a reason, pick a duration (up to 8 hours) and click **Send request**.
3. Wait for an owner to approve. (Some organisations allow it at once, some refuse it.)
4. Click **Open organisation**. Pages are read-only.
5. Click **End now** when finished.

An owner can end it at any time. Turning support access **Off** ends it at once.

## How to manage a user account

Open **Users**, search, and click the person.

| Button | Effect |
|---|---|
| **Revoke tokens** | Stops tokens already issued. They can sign in and get new ones. |
| **Deactivate** / **Reactivate** | Blocks or unblocks the account in every organisation. |
| **Delete** | Erases the account for good, and starts the erasure of what apps hold about the person ([below](#how-to-see-what-apps-erased-of-a-deleted-person)). Not possible for the only owner of an organisation. |

To remove a person's lost second factor, delete the credential in the sign-in server (**Users** → the person →
**Credentials**).

## How to see what apps erased of a deleted person

When a person is deleted, every app whose data map marks the columns that name a person gets one erasure per
organisation the person belonged to ([data map guide §18](../guide/data-map.md#18-erasing-a-person-inside-your-app)).
Matura erases for apps whose map says `delete.by: matura` (with the delete login you registered, by the map you
approved), `matura data agent` for those that say `agent`, and apps that say `app` are told and may report.

1. List the erasures of the person, with a report per app and organisation:

   ```sh
   curl -s -H "Authorization: Bearer $MATURA_TOKEN" "$MATURA_URL/admin/v1/users/<user id>/data-erasures"
   ```

   The person is named `deleted-user-…` there, never by address or name. `result` is `erased`, `notified` (the app
   erases with its own code), `claimed` (the app said what it erased), `superseded` (the organisation is being
   deleted whole), `vouched`, or, while it waits, the result of its last turn. A run without an organisation
   (`tenant_id` null) clears only the person's row of the app's shared table of people: it is made when no
   organisation of theirs is left to erase (each is being deleted, or deleted), and is audited in the installation's
   log only. It may end `nothing_to_erase`: the app's shared database is managed by Matura and no binding of it is
   left on that server, so Matura holds neither the storage nor a login to it.
2. Erasures that did not finish are **held** and tried again after 1, 2, 4 … 60 minutes:
   `GET /admin/v1/data-runs?held=true&kind=erase`. The report's `error.code` says why: `unapproved` (approve the map),
   `no-delete-login`, `pooler`, `plan` (a finding stops it, such as `clear-not-null` or `erase-cascade`; the report
   lists the findings), `rows-remain`, `unproven`, `map-changed` (the map is not the approved one; also said of an
   agent that reported by another map), `map-invalid` (the stored map is one this release refuses, for example
   `erase: delete` on a shared table: correct the app's manifest, apply it and approve the map; until then it is tried
   only after an hour, doubling to a day). The list also shows an erasure that nobody has taken for a day: no
   `matura data agent` runs beside the app, or the provisioner is not running. You can give your word for an erasure
   (`:vouch`) once a turn of it has stopped, or after that day; before, the answer is 409.
   An `erased` report with the finding `person-unknown` means that the app's table of people held no row for the
   person: either they never used the app, or the app removed the row itself, and rows under the app's own id of them
   could then not be found. Ask the app's developer which.
3. When you know the data is gone (for example the app's database was restored without the person), end a held erasure
   with your own word and a reason, from your own sign-in (a token cannot):

   ```sh
   curl -s -X POST -H "Authorization: Bearer <your own sign-in token>" -H "Content-Type: application/json" \
     -d '{"reason": "the database was restored without this person"}' \
     "$MATURA_URL/admin/v1/data-runs/<run id>:vouch"
   ```

   It is recorded as `app.person_erasure_vouched` in the organisation's and the installation's audit logs.

Free text that mentions the person (a name typed in a comment) is not found by any map and stays.

## How to free an email address

Matura allows each email address one account. If a sign-in account is deleted in the sign-in server and made again,
Matura sees a new person and refuses it, because the old account still holds the address.

1. Sign in as an operator. If the refused account is your only operator, first make
   [another operator](#how-to-become-an-operator) with a different email address.
2. Open **Users** and search for the address. The log of `maturad` also names the old account (`holder`).
3. Click the account, then **Delete**. This erases it for good, with its memberships and roles.
4. The person signs in again. Invite them back to their organisations.

**Delete** is refused while the old account is the only owner of an organisation. Matura cannot yet move that ownership
to the new account: if the organisation has no other owner, ask for help before deleting anything.

## How to turn on Google or GitHub sign-in

Matura makes the sign-in buttons itself from two settings per provider: the **client ID** and **client secret** of an
OAuth client you create at Google or GitHub. The address to register there is
`<sign-in server>/realms/matura/broker/google/endpoint` (or `github`). It must match character for character: on a
test machine it is `http://localhost:6002/realms/matura/broker/google/endpoint`, with `localhost`, not `127.0.0.1`.

**Google**

1. Open https://console.cloud.google.com and create or choose a project.
2. **APIs & Services** → **OAuth consent screen** (or **Google Auth Platform** → **Branding**): an app name and your
   support address. **Audience**: **External**, status **Testing**, and add under **Test users** every Google address
   that will sign in (up to 100; Google refuses others until you publish the app). **Data access**: only `openid`,
   `email` and `profile`, which need no review by Google.
3. **Clients** → **Create client** → **Web application**. Under **Authorised redirect URIs** add
   `http://localhost:6002/realms/matura/broker/google/endpoint`. Leave **Authorised JavaScript origins** empty. Google
   accepts `http` for `localhost` only.
4. Add the client ID and secret to `deploy/compose/.env` as two new lines, keeping the lines already in the file
   (create it if there is none):

   ```
   MATURA_COMPOSE_GOOGLE_CLIENT_ID=…
   MATURA_COMPOSE_GOOGLE_CLIENT_SECRET=…
   ```

5. For a real server, add `https://<sign-in server>/realms/matura/broker/google/endpoint` to the same client and
   publish the app (or keep test users).

**GitHub**

1. Open https://github.com/settings/developers → **OAuth Apps** → **New OAuth App** (an OAuth App, not a GitHub App).
2. Any **Application name**. **Homepage URL**: `http://localhost:6001/portal/`. **Authorization callback URL**:
   `http://localhost:6002/realms/matura/broker/github/endpoint`. Leave **Enable Device Flow** off.
3. Click **Register application**, then **Generate a new client secret**. Add the client ID and the secret (shown
   once) to `deploy/compose/.env` as two new lines, `MATURA_COMPOSE_GITHUB_CLIENT_ID=…` and
   `MATURA_COMPOSE_GITHUB_CLIENT_SECRET=…`, keeping the lines already there.
4. A GitHub OAuth App has one callback address: make a second app for a real server, with
   `https://<sign-in server>/realms/matura/broker/github/endpoint`.

Then start the stack again: `docker compose -f deploy/compose/compose.yaml up --build -d`.

**You should see** **Continue with Google** (or GitHub) on the sign-in page within a couple of minutes, and
**Connect** next to it under **Sign-in methods** on **My account**.

People who already have an account connect Google or GitHub to it there
([how](members.md#how-to-connect-google-or-github-to-your-account)); the same redirect address serves both. Each
connection and disconnection is in the installation's audit log (`account.identity.linked`, `.unlinked`) and is
emailed to the person. On a sign-in server made by an earlier version, run
[the update](#how-to-bring-the-sign-in-server-up-to-date) once, so that it keeps the linking events too.

- On Kubernetes the settings are `MATURA_SOCIAL_GOOGLE_CLIENT_ID`, `MATURA_SOCIAL_GOOGLE_CLIENT_SECRET`, the optional
  `MATURA_SOCIAL_GOOGLE_HOSTED_DOMAIN` (one Google Workspace domain only), `MATURA_SOCIAL_GITHUB_CLIENT_ID` and
  `MATURA_SOCIAL_GITHUB_CLIENT_SECRET`, fed from a Secret
  ([Kubernetes guide](../guide/kubernetes.md#sign-in-with-google-or-github)). Set both of a pair, or neither.
- GitHub sign-up confirms each new address by email, so it needs working mail (on a test machine, the mailbox at
  http://localhost:6003). Google needs none.
- GitHub's and Google's pages change often; the field names above are what matters.
- Remove the lines and start again to turn a provider off. People's links to it are kept but cannot be used to sign
  in; **My account** marks them **turned off**, and people can still disconnect them.

## How to stop asking for a second factor

| You want | Do |
|---|---|
| Operators not asked | `MATURA_OPERATOR_SECOND_FACTOR=off` (test machine: `MATURA_COMPOSE_OPERATOR_SECOND_FACTOR=off` in `deploy/compose/.env`), then restart. An existing sign-in server also needs [the update](#how-to-bring-the-sign-in-server-up-to-date) once. |
| Members of an organisation not asked | An owner turns **Require a second factor** off in the organisation's **Settings**. |
| Yourself not asked | [Remove your factor](members.md#how-to-remove-your-second-factor) in **My account**. |
| Nobody ever asked | The three above. There is no fourth switch. |

A factor a person set up themselves is always asked for. `MATURA_OPERATOR_SECOND_FACTOR` is `required` (the default of a
new installation) or `off`; an installation upgraded from before it existed is `off` until you set it. With `off`,
your password alone opens every organisation's support access and the whole operator API: the **Installation**
dashboard says **Operators sign in without a second factor**, maturad warns when it starts, and `matura check` reports
it. More: [a second factor for operators](../guide/kubernetes.md#a-second-factor-for-operators).

## How to control self sign-up

Organisations' owners and admins can make [sign-up links](organisation-admins.md#how-to-let-people-sign-up-with-a-link).
Your settings:

| Setting | Effect |
|---|---|
| `MATURA_SELF_SIGNUP` | `on` (default): organisations may make links. `off`: they cannot, and existing links stop working. |
| `MATURA_SIGNUP_LINK_MAX_USES` | The most people one link may let in. Default 1000. |
| `MATURA_SIGNUP_MEMBERS_CREATE_TENANTS` | `on`: people who joined only by sign-up links may create organisations. Default `off`. |
| `MATURA_SIGNUP_UNVERIFIED` | Leave it off. `on` is refused at start-up: every link takes confirmed addresses only. |

A plan can leave links out: `"features": {"self_signup": false}`. People can still register and create organisations
of their own while `MATURA_TENANT_SIGNUP` is `open`; to show demos to invited people only, set it to `operators`.

## How to control organisations' own portals

Every organisation has Matura's portal for its members (`/portal/o/<address name>`). Its owners may also connect a
portal they built, which signs members in through Matura and reads their apps from the
[Portal API](../spec/04-portal-api.md) ([what it can do](../guide/portals.md#use-a-portal-of-your-own)).

| To | Do |
|---|---|
| Forbid it everywhere | `MATURA_EXTERNAL_PORTALS=off` (test machine: add the line `MATURA_COMPOSE_EXTERNAL_PORTALS=off` to `deploy/compose/.env`; chart: `maturad.externalPortals: false`), then restart. Connected portals stop working at once and members land on Matura's portal. |
| Forbid it for one plan | `"features": {"external_portal": false}` in the plan's limits. |
| Turn off one organisation's own portal | `curl -X DELETE -H "Authorization: Bearer $OPERATOR_TOKEN" $MATURA/admin/v1/tenants/<id>/portal/external`. Its sign-in stops, members land on Matura's portal again, and the organisation's audit log says an operator did it. There is no button for it yet. |

Matura makes each connected portal a sign-in client named `matura-portal-<organisation id>`. Deleting the
organisation removes it.

## How to set up the assistant

Open **Assistant** under **Platform**. Choose **Anthropic**, **OpenAI** or **Local model**, fill in the address, model
and key, write the sentence people see about where answers come from, click **Test connection**, then **Turn on**.
It starts off, and organisations' owners can turn it off for theirs. Step by step, with a local model on a test
machine and what is sent where: [the assistant guide](../guide/assistant.md).

People use it from the **Assistant** button of an organisation's pages. Owners and admins also get forms for five
common tasks, which make a card to confirm and need no model call
([how it is used](members.md#how-to-ask-the-assistant)). Your **Where answers come from** sentence is shown under its
message box, beside **What is sent?**.

## How to bring the sign-in server up to date

The sign-in server reads Matura's starting setup (the realm) only once, so an installation made by an earlier version
lacks what later versions added: Google and GitHub sign-in, the operator rule for company sign-in, Matura's sign-in
look, the agent consent page's address, the portal's account page as the home address of its sign-in client,
keeping the events of connecting and disconnecting Google or GitHub and of refused sign-ins, and sending sign-ins to
Matura's audit log, and the sign-in of the `matura` command. A script adds them:

```sh
KC_ADMIN_USER=<admin> KC_ADMIN_PASSWORD=<password> python3 keycloak/update_realm.py --url <sign-in server admin address>
```

It says what is missing and changes nothing. Run it again with `--apply` to make the changes. It leaves users, sessions
and anything changed by hand alone, and it is safe to run again. With the Helm chart you need nothing: a Job runs it after
every upgrade (`kubectl logs job/matura-realm-update`). Nor on a test machine: every `docker compose … up` runs it (the
service `keycloak-realm-update`). Details:
[Kubernetes guide](../guide/kubernetes.md#updating-an-existing-realm).

## How to make a token for a script

A script or CI job signs in with an **operator token** of its own.

1. Open **Operator tokens** and click **New token**.
2. Type a **Name** that says where it is used. Tick only the **Scopes** the job needs
   ([what each reaches](../guide/kubernetes.md#scripts-and-ci)). To let the conformance kit record its runs, choose the
   app under **Conformance runs of an app**.
3. Choose how long it works (90 days at most) and click **Create token**.
4. Copy the token into the job's secret store. It is shown once.

**You should see** it in the list, with its scopes, its end and when it was last used. To stop it at once, click
**Revoke**. Make the next one before it expires.

## How to show the audit log was not rewritten

**Verify chain** finds an event that was changed or removed in place. It cannot find a log that someone with write access
to the database rebuilt from some point on, because the hashes have no secret in them. A copy outside closes that. Keep
either of two, on a computer the database's administrators cannot change:

- **An audit sink** (a streaming destination), the stronger one: every event leaves within seconds, with its hash. Keep
  what the receiver stores.
- **Heads**: where each log stands, once an hour. On that computer, with an
  [operator token](#how-to-make-a-token-for-a-script) with the scopes `audit:read` and `tenants:read` in the file
  `/etc/matura-heads` (`MATURA_URL=…` and `MATURA_TOKEN=…`), run this from cron (a systemd timer runs the same `sh -c`):

  ```sh
  7 * * * *  . /etc/matura-heads; export MATURA_URL MATURA_TOKEN; matura audit head --all >> /var/lib/matura-heads.txt
  ```

  The token ends after 90 days at most: make the next one before.

Then check any later export, on any computer. The command asks no server:

```sh
matura audit verify audit.ndjson --heads matura-heads.txt        # or: --against older-copy.ndjson
```

**You should see** each log with **holds**, how many heads agree and up to which event. Exit status 3 means a log does not
hold, and the line below it says where. Events after the last head are proven by the next one.

- An event that shows a pseudonym (the person's account was erased) cannot be recomputed from the export. The heads
  after it say nothing about the events before it; the heads before it do. The command counts what is left unproven, and
  an older copy leaves none of those it holds.
- Neither helps against someone who controls maturad itself at the moment an event is written.

## How to check the installation is healthy

1. Open **Audit log** and click **Verify chain**.
2. Run the readiness check. It lists what is missing and how to fix it. It needs the `matura` program, signed in as
   an operator:

   ```sh
   go build -o matura ./cmd/matura          # needs Go 1.27; or: make bin  (result in bin/matura)
   export MATURA_URL=https://id.example.com
   ./matura login          # opens your browser; asks for your second factor
   ./matura check
   ```

   [Make the token](#how-to-make-a-token-for-a-script) in the portal. It
   lasts up to 90 days and can only do what its scopes say (`readiness:read` is enough for this check).
   On a [developer-mode](getting-started.md#the-quick-developer-mode) test machine, set `MATURA_DEV_USER` to any
   user id (a UUID) instead of a token.

**You should see** a score and a list of gaps. A test machine fails several checks, which is expected.

Other tasks: [readiness](../guide/readiness.md), [import users from another system](../guide/migrating.md),
[billing](../guide/billing.md), [monitoring](../guide/alerts.md).
