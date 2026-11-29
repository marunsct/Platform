# For operators

The **operator** looks after the whole installation. Your pages are under **Installation** in the portal
(`/portal/operator`). A coloured bar at the top reminds you that changes affect the whole installation.

- [How to become an operator](#how-to-become-an-operator)
- [How to register a database or cache server](#how-to-register-a-database-or-cache-server)
- [How to register an app](#how-to-register-an-app)
- [How to give an app a secret or a webhook](#how-to-give-an-app-a-secret-or-a-webhook)
- [How to create a plan](#how-to-create-a-plan)
- [How to create an organisation for a customer](#how-to-create-an-organisation-for-a-customer)
- [How to suspend, delete or restore an organisation](#how-to-suspend-delete-or-restore-an-organisation)
- [How to get support access](#how-to-get-support-access)
- [How to manage a user account](#how-to-manage-a-user-account)
- [How to free an email address](#how-to-free-an-email-address)
- [How to check the installation is healthy](#how-to-check-the-installation-is-healthy)

## How to become an operator

In the sign-in server, give your user the realm role `matura-operator`. Then sign in to the portal and set up a second
factor at once: until you do, whoever knows your password could set up their own.

- On a test machine: [click-by-click steps](getting-started.md#how-to-make-yourself-the-operator).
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
  Open the organisation under **Tenants** to read the message, then follow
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

## How to give an app a secret or a webhook

1. Open **Apps** and click the app.
2. **Secret** (lets the app's server call Matura): click **New secret**, label it, click **Create secret**. Copy it
   now, then confirm you copied it.
3. **Webhook** (Matura tells the app about changes): click **Add webhook**, type an HTTPS address. Copy the signing key
   shown once. Click **Test** to check the address answers.

## How to create a plan

A **plan** sets limits for organisations.

1. Open **Plans** and click **New plan**.
2. Type a **Plan id** (cannot change later) and a name. Set the limits (empty means no limit) and the apps.
3. Click **Create plan**.

An organisation without a plan has no limits. To give one a plan, open the organisation and click **Change plan**.

## How to create an organisation for a customer

1. Open **Tenants** and click **New tenant**.
2. Type the **Name**, check the **Address name** (cannot change later), choose a **Kind** and **Plan**, and type the
   **Owner's email**.
3. Click **Create tenant**.

![New tenant dialog with name, address name, kind, plan and owner's email](images/operator-new-tenant.png)

**You should see** the organisation marked **Waiting for its owner**. The owner gets an email. You do not become a
member. Use **Resend** or **Change address** if the email does not arrive.

By default, anyone who signs in can also create organisations. To allow only operators, set
`MATURA_TENANT_SIGNUP=operators` (see [production](production.md#how-to-change-a-setting)).

## How to suspend, delete or restore an organisation

Open **Tenants** and click the organisation.

| To | Click | Then |
|---|---|---|
| Stop access for now | **Suspend** | Give a reason. Nothing is deleted. |
| Allow access again | **Resume** | Confirm. |
| Delete | **Delete** | Set days until final removal (empty means 30), type the address name. |
| Undo a deletion | **Restore** | Works only before the removal date. |
| Unlock a locked-out organisation | **Lift IP allow-list** | |

## How to get support access

You cannot see an organisation's members or logs without its permission.

1. Open the organisation under **Tenants**.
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
| **Delete** | Erases the account for good. Not possible for the only owner of an organisation. |

To remove a person's lost second factor, delete the credential in the sign-in server (**Users** → the person →
**Credentials**).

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

## How to check the installation is healthy

1. Open **Audit log** and click **Verify chain**.
2. Run the readiness check. It lists what is missing and how to fix it. It needs the `matura` program and an
   operator **token** (a short-lived pass):

   ```sh
   go build -o matura ./cmd/matura          # needs Go 1.27; or: make bin  (result in bin/matura)
   export MATURA_URL=https://id.example.com
   export MATURA_TOKEN=<operator token>
   ./matura check
   ```

   How to get a token for scripts: [Scripts and CI](../guide/kubernetes.md#scripts-and-ci).
   On a [developer-mode](getting-started.md#the-quick-developer-mode) test machine, set `MATURA_DEV_USER` to any
   user id (a UUID) instead of a token.

**You should see** a score and a list of gaps. A test machine fails several checks, which is expected.

Other tasks: [readiness](../guide/readiness.md), [import users from another system](../guide/migrating.md),
[billing](../guide/billing.md), [monitoring](../guide/alerts.md).
