# Try Matura on your computer

One command starts Matura with sample people, an organisation and a sample app. The first build takes some minutes.

> **For testing only.** Every password and key in this setup is public. Never use it for real people or data.

You need Git, Docker with Docker Compose, and a web browser. The commands are for a macOS or Linux terminal.

- [The quick start](#the-quick-start)
- [How to start Matura](#how-to-start-matura)
- [How to make yourself the operator](#how-to-make-yourself-the-operator)
- [How to create your first organisation and invite someone](#how-to-create-your-first-organisation-and-invite-someone)
- [How to stop, restart or delete it](#how-to-stop-restart-or-delete-it)
- [Send real email](#send-real-email)
- [More settings in the settings file](#more-settings-in-the-settings-file)
- [The quick developer mode](#the-quick-developer-mode)

## The quick start

```sh
git clone https://github.com/marunsct/Platform matura && cd matura
make quickstart
```

It ends with this table. Open a private browser window for each person, so that you can be several at once.

| Open | Sign in as | Password |
|---|---|---|
| http://localhost:6001/portal/ the portal, as operator | `olga@quickstart.test` | `quickstart-olga-1` |
| http://localhost:6001/portal/ the portal, as owner of Acme | `ana@quickstart.test` | `quickstart-ana-1` |
| http://localhost:6010 the sample app Notes, as a member | `ben@quickstart.test` | `quickstart-ben-1` |
| http://localhost:6003 every email Matura sends | | |

These passwords are public. The quick start listens on this computer only. Never put it on a network.

Try this:

1. As Ben, open Notes and click **Sign in**. **You should see** **Notes of Acme** and a line that Ben may read only.
2. As Ana, open **Members** in the portal, then invite someone under **Invitations**. The email is at
   http://localhost:6003.
3. As Ana, open **App access** and give Ben the role `admin` in Notes. As Ben, sign out of Notes and in again: he can
   write.
4. As Olga, look at the **Installation**: its organisations, users and apps. Here operators sign in without a second
   factor.

`make quickstart` starts it again later, with what you changed. `make quickstart-down` stops it and deletes its data.
Without `make`:
`docker compose -p matura-quickstart -f deploy/compose/compose.yaml -f deploy/compose/quickstart.yaml up --build -d --wait`.

**Ports already in use?** The quick start is a stack of its own, with its own data, beside one you started as below. Both
use the same ports, so give it others:
`MATURA_COMPOSE_PORT=7001 MATURA_COMPOSE_KEYCLOAK_PORT=7002 MATURA_COMPOSE_MAILPIT_PORT=7003 MATURA_COMPOSE_OPENFGA_PORT=7004 make quickstart`.
Port 6010 must be free.

## How to start Matura

This starts an empty Matura, for people and apps of your own.

1. Get the code, if you do not have it, and go into its folder.

   ```sh
   git clone https://github.com/marunsct/Platform matura && cd matura
   ```

2. Turn on real sign-in. This adds a line to a small settings file, `deploy/compose/.env`, which Docker Compose
   reads every time; its other lines are kept.

   ```sh
   grep -q '^MATURA_COMPOSE_AUTH=' deploy/compose/.env 2>/dev/null || printf '\nMATURA_COMPOSE_AUTH=oidc\n' >> deploy/compose/.env
   ```

   If the file has a `MATURA_COMPOSE_AUTH=` line already, change it to `MATURA_COMPOSE_AUTH=oidc` instead.

3. Start everything.

   ```sh
   docker compose -f deploy/compose/compose.yaml up --build -d
   ```

4. Wait until Matura is ready. This command prints `204` when it is.

   ```sh
   curl -s -o /dev/null -w '%{http_code}\n' http://localhost:6001/healthz/ready
   ```

5. Open http://localhost:6001/portal/ in your browser.

**You should see** a page headed **Sign in to your account**.

![Sign-in page with fields for email and password, a Forgot Password link, a passkey button and a Register link](images/sign-in.png)

> The settings file keeps real sign-in for later starts, also from a new terminal. A `MATURA_COMPOSE_AUTH` set in
> your terminal with `export` wins over the file.

## How to make yourself the operator

The **operator** runs the installation: registers apps, sets up plans and looks after organisations.

In the quick start that is Olga. Otherwise one command makes the account and prints its first password:

```sh
docker compose -f deploy/compose/compose.yaml exec maturad /maturad operator add olu@operator.example --name "Olu Ade"
```

Open a private browser window, go to http://localhost:6001/portal/ and sign in. You choose your own password. Operators
need a second factor (unless you [turned that off](#more-settings-in-the-settings-file)): scan the picture with an
authenticator app on your phone, type the six-digit code, and save the recovery codes somewhere safe.

![Second-factor setup page with a barcode to scan and a link for people who cannot scan](images/second-factor-setup.png)

**You should see** the **Installation** dashboard, with counts of organisations, users and apps.
(The API and the commands call an organisation a "tenant".)

Next, as operator, you can [register an app](operators.md#how-to-register-an-app).

## How to create your first organisation and invite someone

Use a second browser (or a new private window) so you can be a different person.

1. Open http://localhost:6001/portal/ and click **Register**.
2. Type an email such as `ana@acme.example` and a name. Submit.
3. Open the test mailbox at http://localhost:6003. Open the **Verify email** message and open its link in the
   same browser. The link works for 5 minutes.
4. Choose a password: at least 12 characters, and not your email address.

   **You should see** **You are not in any organisation yet**.

5. Click **Create an organisation**, type a name such as `Acme` and click **Create**.

   **You should see** the Acme overview, with **you: owner** under the name.

6. Click **Invitations**, then **Invite people**. Type `mia@acme.example` and click **Send invitation**.
7. The invitation is in the test mailbox. Open its link in a third private window and follow
   [How to accept an invitation](members.md#how-to-accept-an-invitation).

**You should see** Mia listed under **Members** in Acme.

## How to stop, restart or delete it

| To | Run |
|---|---|
| Stop it and keep your data | `docker compose -f deploy/compose/compose.yaml down` |
| Start it again | `docker compose -f deploy/compose/compose.yaml up -d` |
| Delete it with all its data | `docker compose -f deploy/compose/compose.yaml down -v` |

The test mailbox forgets its emails when it stops. If you also started Valkey ([developers](developers.md#how-to-prepare-your-test-machine)), add
`--profile valkey` before `down` or `up`.

**Ports already in use?** Set other ports before you start, then use them in every address:
`export MATURA_COMPOSE_PORT=7001 MATURA_COMPOSE_KEYCLOAK_PORT=7002 MATURA_COMPOSE_MAILPIT_PORT=7003 MATURA_COMPOSE_OPENFGA_PORT=7004`.

## Send real email

By default every email goes to the test mailbox (http://localhost:6003), and nothing reaches a real inbox. To deliver
invitations, sign-up checks and password resets, give Matura the details of a mail server that you may send through:
your company's, or an email service. It must accept connections on port 587 with STARTTLS.

1. Open the file `deploy/compose/.env` in a text editor and add these lines with your own values:

   ```
   MATURA_COMPOSE_SMTP_HOST=smtp.example.com
   MATURA_COMPOSE_SMTP_PORT=587
   MATURA_COMPOSE_SMTP_FROM=no-reply@example.com
   MATURA_COMPOSE_SMTP_USER=no-reply@example.com
   MATURA_COMPOSE_SMTP_PASSWORD='the password or key from your mail service'
   ```

   - Keep the single quotes around the password. It must not contain `'`, `"`, `\` or `${`.
   - `FROM` must be an address your mail server lets you send as.
   - The file holds a password: do not share it. Git ignores it.
   - **Gmail:** use `smtp.gmail.com`, your address as `FROM` and `USER`, and an *app password* (made in your Google
     account, which needs 2-Step Verification). Your normal password does not work.

2. Apply it:

   ```sh
   docker compose -f deploy/compose/compose.yaml up --build -d
   ```

3. In the portal, open **Invitations** and invite an address of your own (or resend an earlier invitation).

**You should see** the email in that inbox within a minute; look in the spam folder too. If it does not arrive, run
`docker compose -f deploy/compose/compose.yaml logs maturad keycloak` and look for lines about mail.

Links in the emails point to `localhost`, so they open only on the computer that runs Matura. For people elsewhere,
Matura needs an address they can reach ([production](production.md)).

To go back to the test mailbox, delete the five lines and run the command again.

## More settings in the settings file

`deploy/compose/.env` takes these too. Add a line (or change the line if the file has it already; keep the others),
then run `docker compose -f deploy/compose/compose.yaml up --build -d`. Empty or missing means the default.

| Line | Effect |
|---|---|
| `MATURA_COMPOSE_OPERATOR_SECOND_FACTOR=off` | Operators sign in without a second factor. Empty: they need one (a new stack). |
| `MATURA_COMPOSE_GOOGLE_CLIENT_ID=…` and `MATURA_COMPOSE_GOOGLE_CLIENT_SECRET=…` | **Continue with Google** on the sign-in page ([make the client](operators.md#how-to-turn-on-google-or-github-sign-in)). |
| `MATURA_COMPOSE_GITHUB_CLIENT_ID=…` and `MATURA_COMPOSE_GITHUB_CLIENT_SECRET=…` | **Continue with GitHub**, the same way. |
| `MATURA_COMPOSE_LANGUAGES=en,ja` | The sign-in pages and people's own pages in Japanese too ([what is translated](../guide/portal.md#languages)). Empty: English only. |
| `MATURA_COMPOSE_ASSISTANT=off` | Removes the in-product assistant. Empty: operators turn it on under **Installation** → **Assistant** ([how](../guide/assistant.md)); it starts off. |
| `MATURA_COMPOSE_EXTERNAL_PORTALS=off` | Organisations cannot connect a portal of their own, and connected ones stop working ([organisations' own portals](operators.md#how-to-control-organisations-own-portals)). Empty: they may. |

The client secrets are secrets: Git ignores the file, but do not share it. Each start also brings the sign-in server's
setup up to date (the service `keycloak-realm-update`), so a stack made by an earlier version gets Google and GitHub
sign-in and the new sign-in pages without losing its users.

## The quick developer mode

If you never chose real sign-in, Matura trusts whatever you say about who you are. There are no passwords. This is
handy for testing the API, and dangerous anywhere else.

Matura remembers real sign-in. If you once started it that way and later start it without the choice (for example
after `export` in a terminal you have since closed), it does not start:

```
service "sign-in-mode-check" didn't complete successfully: exit 1
```

Run `docker compose -f deploy/compose/compose.yaml logs sign-in-mode-check` to see the choices. To keep real sign-in,
run the command from [step 2](#how-to-start-matura) and start again. To switch to developer mode on purpose, change
that line of the same file to `MATURA_COMPOSE_AUTH=dev`, or `export` it. `down -v` forgets the choice with the data, but not the
settings file.

1. Start with `docker compose -f deploy/compose/compose.yaml up --build -d` and open http://localhost:6001/portal/.
2. On **Sign in as a test user**, keep the **User id** shown (write it down to be the same person next time),
   type an email and name, tick **Installation operator** if wanted, and click **Continue**.

![Developer-mode sign-in page asking for a user id, email, name and whether to act as operator](images/development-sign-in.png)

**Limits of this mode:**

- An invitation link is accepted without signing in: the page says it is in development mode and offers **Accept as
  this test user** with the invited address. Keep the **User id** shown, or type the one you already use for that
  address.
- The people you invent here do not exist in the sign-in server, so no app can sign them in. To try an app, use
  [the quick start](#the-quick-start).

When you switch from this mode to real sign-in, delete the data first (`down -v`), so you start clean.

The [project README](../../README.md#try-it-on-your-machine) shows the same steps with `curl`.
