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
- [How to get support access](#how-to-get-support-access)
- [How to manage a user account](#how-to-manage-a-user-account)
- [How to free an email address](#how-to-free-an-email-address)
- [How to turn on Google or GitHub sign-in](#how-to-turn-on-google-or-github-sign-in)
- [How to stop asking for a second factor](#how-to-stop-asking-for-a-second-factor)
- [How to control self sign-up](#how-to-control-self-sign-up)
- [How to control organisations' own portals](#how-to-control-organisations-own-portals)
- [How to set up the assistant](#how-to-set-up-the-assistant)
- [How to bring the sign-in server up to date](#how-to-bring-the-sign-in-server-up-to-date)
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
4. **A new signing key for a webhook** (it leaked, or it is time to change it): there is no button yet; send
   `POST /admin/v1/apps/<app>/webhooks/<id>:rotate-secret` with `{"overlap_seconds": 86400}`. The new key is shown once.
   For that day Matura signs with both keys, so the app keeps accepting events while you give it the new one; with
   `0` the old key stops at once. Details: [key rotation](../guide/key-rotation.md#webhook-and-audit-stream-secrets).

## How to create a plan

A **plan** sets limits for organisations.

1. Open **Plans** and click **New plan**.
2. Type a **Plan id** (cannot change later) and a name. Set the limits (empty means no limit) and the apps.
3. Click **Create plan**.

An organisation without a plan has no limits. To give one a plan, open the organisation and click **Change plan**. To
give a plan to every organisation people create themselves, see
[production](production.md#how-to-limit-organisations-people-create-themselves).

## How to create an organisation for a customer

1. Open **Tenants** and click **New tenant**.
2. Type the **Name**, check the **Address name** (cannot change later), choose a **Kind** and **Plan**, and type the
   **Owner's email**.
3. Click **Create tenant**.

![New tenant dialog with name, address name, kind, plan and owner's email](images/operator-new-tenant.png)

**You should see** the organisation marked **Waiting for its owner**. The owner gets an email. You do not become a
member. Use **Resend** or **Change address** if the email does not arrive.

By default, anyone who signs in can also create organisations, up to 10 each. To allow only operators, set
`MATURA_TENANT_SIGNUP=operators` (see
[production](production.md#how-to-limit-organisations-people-create-themselves)).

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
Matura's audit log. A script adds them:

```sh
KC_ADMIN_USER=<admin> KC_ADMIN_PASSWORD=<password> python3 keycloak/update_realm.py --url <sign-in server admin address>
```

It says what is missing and changes nothing. Run it again with `--apply` to make the changes. It leaves users, sessions
and anything changed by hand alone, and it is safe to run again. On a test machine you need nothing: every
`docker compose … up` runs it (the service `keycloak-realm-update`). Details:
[Kubernetes guide](../guide/kubernetes.md#updating-an-existing-realm).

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

   How to get a token for scripts: [Scripts and CI](../guide/kubernetes.md#scripts-and-ci). An operator token there
   lasts up to 90 days and can only do what its scopes say (`readiness:read` is enough for this check).
   On a [developer-mode](getting-started.md#the-quick-developer-mode) test machine, set `MATURA_DEV_USER` to any
   user id (a UUID) instead of a token.

**You should see** a score and a list of gaps. A test machine fails several checks, which is expected.

Other tasks: [readiness](../guide/readiness.md), [import users from another system](../guide/migrating.md),
[billing](../guide/billing.md), [monitoring](../guide/alerts.md).
