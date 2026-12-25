# Install and run in production

Two ways: Kubernetes with the Helm chart (this page), or one machine with Docker Compose
([one small server](../guide/single-server.md)). The development Compose file is **for testing only**: its passwords and
keys are public.

> **Know this first.** Matura 1.0 is not released. You build the images yourself. It has not been load tested or
> penetration tested. The release testing has not installed it on a production Kubernetes cluster.

- [What you need](#what-you-need)
- [How to prepare](#how-to-prepare)
- [How to install](#how-to-install)
- [How to create the first operator](#how-to-create-the-first-operator)
- [How to secure and check it](#how-to-secure-and-check-it)
- [How to change a setting](#how-to-change-a-setting)
- [How to limit organisations people create themselves](#how-to-limit-organisations-people-create-themselves)
- [How to back up](#how-to-back-up)
- [How to restore](#how-to-restore)
- [How to upgrade](#how-to-upgrade)
- [How to roll back](#how-to-roll-back)

## What you need

| Thing | Notes |
|---|---|
| Kubernetes | 1.30 or newer (older: set `maturad.preStopSeconds=0`) |
| `kubectl`, Helm, Docker | On your machine |
| A container registry | To hold the two images |
| PostgreSQL | 16 recommended; 15 is the minimum, also for servers you register for apps' data. Not part of the chart |
| A mail relay | For invitations and password emails |
| An ingress controller with TLS | For example Traefik. Do not use ingress-nginx: it was retired in March 2026 |
| Two host names | Such as `id.example.com` (Matura) and `login.example.com` (sign-in) |

One installation is one region. Matura does not move or copy an organisation's records between regions; for a second
region, run a second installation. An app's own data is where the app's database is
([data placement](../guide/designing-apps-for-matura.md#4-pick-your-integration-level)). `maturad.region` names the
place on the trust page and in the policy templates.

## How to prepare

1. Build and push the images, from the Matura code folder:

   ```sh
   export REGISTRY=registry.example.com/you TAG=$(git rev-parse --short HEAD)
   docker build -t "$REGISTRY/maturad:$TAG" .
   docker build -t "$REGISTRY/matura-keycloak:$TAG" -f keycloak/Dockerfile .
   docker push "$REGISTRY/maturad:$TAG" && docker push "$REGISTRY/matura-keycloak:$TAG"
   ```

2. Create two databases and their users. Use your own strong passwords.

   ```sql
   CREATE ROLE matura_owner LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '...';
   CREATE ROLE matura_app   LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '...';
   CREATE DATABASE matura OWNER matura_owner;
   CREATE ROLE keycloak LOGIN PASSWORD '...';
   CREATE DATABASE keycloak OWNER keycloak;
   ```

3. Create the four Kubernetes secrets, all of them required. Set `APP_PW`, `OWNER_PW`, `KC_DB_PW` and `KC_ADMIN_PW` first, and change `db` to your
   database's address.

   ```sh
   kubectl create secret generic matura-db \
     --from-literal=url="postgres://matura_app:$APP_PW@db:5432/matura?sslmode=require" \
     --from-literal=migrateUrl="postgres://matura_owner:$OWNER_PW@db:5432/matura?sslmode=require"
   kubectl create secret generic matura-secrets \
     --from-literal=kek="$(openssl rand -base64 32)" \
     --from-literal=internalToken="$(openssl rand -hex 32)" \
     --from-literal=keycloakClientSecret="$(openssl rand -hex 32)"
   kubectl create secret generic keycloak-db \
     --from-literal=url=jdbc:postgresql://db:5432/keycloak --from-literal=username=keycloak \
     --from-literal=password="$KC_DB_PW"
   kubectl create secret generic keycloak-admin \
     --from-literal=username=admin --from-literal=password="$KC_ADMIN_PW"
   ```

4. **Save a copy of `kek` somewhere safe, away from your backups.** It is the key that unlocks stored secrets.
   Without it they cannot be read, even from a backup.

   ```sh
   kubectl get secret matura-secrets -o jsonpath='{.data.kek}' | base64 -d
   ```

5. Create a TLS secret named `matura-tls` covering both host names, in the way your cluster does it.

To keep the key in a key service instead, see [key rotation](../guide/key-rotation.md). If your database certificates
come from your own certificate authority, see [private certificate authority](../guide/kubernetes.md#install).

## How to install

1. Save this as `my-values.yaml` and change the names. Keep the file: you need it for every upgrade.

   ```yaml
   publicURL: https://id.example.com
   image: { repository: registry.example.com/you/maturad, tag: "1a2b3c4" }   # the TAG of step 1, in quotes
   database: { existingSecret: matura-db }
   secrets: { existingSecret: matura-secrets }
   keycloak:
     hostname: https://login.example.com
     image: { repository: registry.example.com/you/matura-keycloak, tag: "1a2b3c4" }
     database: { existingSecret: keycloak-db }
     adminSecret: keycloak-admin
   ingress:
     enabled: true
     className: traefik
     maturad: { host: id.example.com }
     keycloak: { host: login.example.com }
     tls:
       - secretName: matura-tls
         hosts: [id.example.com, login.example.com]
   smtp: { addr: "smtp.example.com:587", from: no-reply@example.com, existingSecret: matura-smtp }
   trustedProxies: ["10.244.0.0/16"]   # the addresses your ingress controller connects from
   ```

   Create the secret with your mail server's login. Matura and the sign-in server both use it:

   ```sh
   kubectl create secret generic matura-smtp \
     --from-literal=user=no-reply@example.com --from-literal=password="$SMTP_PW"
   ```

   | Your mail server | Set |
   |---|---|
   | Asks for no login | Leave out `existingSecret` |
   | Uses port 465 (TLS from the start) | `security: tls`, with the port 465 address in `addr` |
   | Has no TLS | Use a relay that does: outside `env: development`, `security: none` works only for a server on a loopback address |

   The password must not contain `"`, `\` or `${`. Without a mail server, new people cannot finish registering
   ([outgoing email](../guide/kubernetes.md#outgoing-email)).

2. Install, using the release name `matura`:

   ```sh
   helm install matura deploy/helm/matura -f my-values.yaml
   ```

3. Wait until it is running:

   ```sh
   kubectl rollout status deploy/matura
   kubectl rollout status deploy/matura-keycloak
   curl -s -o /dev/null -w '%{http_code}\n' https://id.example.com/healthz/ready
   ```

**You should see** `204`.

4. Check that the **internal API** (used only by Keycloak, on its own port 6007) is not public:

   ```sh
   curl -s -o /dev/null -w '%{http_code}\n' -X POST https://id.example.com/internal/v1/mfa-policy
   ```

   **You should see** `404`. Never publish port 6007 through an ingress or a public load balancer
   ([details](../guide/kubernetes.md#the-internal-api)).

5. Check that the sign-in server's administrator realm is not public, and that signing in is:

   ```sh
   curl -s -o /dev/null -w '%{http_code}\n' https://login.example.com/realms/master
   curl -s -o /dev/null -w '%{http_code}\n' https://login.example.com/realms/matura/.well-known/openid-configuration
   ```

   **You should see** `404`, then `200`
   ([what is published](../guide/kubernetes.md#what-the-ingress-publishes-of-keycloak)).

| Problem | Fix |
|---|---|
| The install stops at the migration | `kubectl logs job/matura-migrate --all-containers`. Check the database address, users and passwords. |
| The chart refuses a setting by name | It is misspelt or in the wrong place: compare with the chart's `values.yaml`. Quote `"off"`. |
| The chart refuses the addresses | Both must be `https` and not `localhost`. |
| Pods do not start | `kubectl logs deploy/matura` |

With another release name, the names differ ([names](../guide/kubernetes.md#the-names-on-this-page)).
More settings, your own Keycloak and fine-grained permissions: [Kubernetes guide](../guide/kubernetes.md).

## How to create the first operator

1. Run, with your own address:

   ```sh
   kubectl exec deploy/matura -- /maturad operator add you@example.com --name "Your Name"
   ```

   It makes your account, gives it the operator role and prints a password for the first sign-in. With `--mail` it sends
   you a link to set the password instead ([outgoing email](../guide/kubernetes.md#outgoing-email) must work).
2. **At once**, sign in at `https://id.example.com/portal/`, choose your own password and set up the second factor.
3. Replace Keycloak's starting administrator `admin` with a personal one, and delete `admin`
   ([how to reach it](../guide/kubernetes.md#reaching-keycloaks-administration)).

For more operators, run it again. `--existing` gives the role to a person who has an account;
`/maturad operator remove <email>` takes it away and keeps the account. Every use is in the installation's audit log.
Whoever may run commands in maturad's pod can make operators: keep that right (`pods/exec`) to those who run the
installation.

**You should see** the **Installation** dashboard.

## How to secure and check it

1. Allow `/admin/v1` and `/portal/operator` only from your operators' network addresses, using your gateway's
   allow-list. For Traefik, use the
   [example](../guide/kubernetes.md#keeping-the-operator-api-to-your-own-network) (tested with
   Traefik 3.8.0 on a local cluster). Check from another network that `https://id.example.com/admin/v1/stats` answers 403
   from the gateway.
2. Run [`matura check`](operators.md#how-to-check-the-installation-is-healthy) and work through the gaps.
3. Set up [backups](#how-to-back-up) and [monitoring](../guide/alerts.md).

## How to change a setting

1. Edit `my-values.yaml`. Settings without their own entry go under `maturad.extraEnv`, for example:

   ```yaml
   maturad:
     extraEnv:
       - { name: MATURA_TENANT_SIGNUP, value: operators }
   ```

2. Run `helm upgrade matura deploy/helm/matura -f my-values.yaml`.

Keycloak reads its starting setup only once. If you later change `publicURL`, secrets for Keycloak or mail settings,
change them in Keycloak too. For mail, [run one command](../guide/kubernetes.md#mail-settings-of-an-existing-realm).

## How to limit organisations people create themselves

Do this before you open a public installation. By default anyone with an account can create organisations (up to 10
each), and an organisation without a plan has no limits: no cap on members, workspaces, apps or agents.

1. Choose one:

   - **Only operators create organisations.** Set `MATURA_TENANT_SIGNUP` to `operators`. Skip the next two steps.
   - **People create their own, with limits.** Continue.

2. [Create a plan](operators.md#how-to-create-a-plan) for them, for example with the id `free`. Set its limits and apps.
3. Add to `my-values.yaml`, then run `helm upgrade matura deploy/helm/matura -f my-values.yaml`:

   ```yaml
   maturad:
     extraEnv:
       - { name: MATURA_DEFAULT_PLAN, value: free }
       - { name: MATURA_MAX_TENANTS_PER_USER, value: "3" }
   ```

   | Setting | Meaning |
   |---|---|
   | `MATURA_DEFAULT_PLAN` | The plan of an organisation that someone who is not an operator creates. The plan must exist first, or maturad does not start. Organisations that already exist keep their plan, or none. |
   | `MATURA_MAX_TENANTS_PER_USER` | How many organisations one account may own, `10` unless set; `0` for any number. Every organisation the account is an active owner of counts, including one waiting to be deleted for good. Operators have no limit. |

4. If only invited people should have accounts, also turn off **User registration** in the Keycloak realm (Realm
   settings, **Login**).

**You should see** a new organisation of a person's own show the plan on its page, and the request over the limit
refused with a message that names the limit.

## How to back up

Back up three databases (`matura`, `keycloak` and, if used, `openfga`), your values file and the `kek`. Also back up,
yourself, your apps' data and every database or Valkey server you registered: Matura does not.

You need `pg_dump` and `psql` (version 16 or newer, and not older than your server) and a database user that can read
every row. The tables' owner **cannot**. Create one:

```sql
CREATE ROLE matura_backup LOGIN BYPASSRLS CREATEDB PASSWORD '...';
GRANT pg_read_all_data TO matura_backup;
```

Then, from a machine that reaches the database, with the password in `PGPASSWORD`:

```sh
export MATURA_BACKUP_URL=postgres://matura_backup@db:5432      # no database name
scripts/backup.sh backup /backups/$(date +%F)
scripts/backup.sh restore-test /backups/$(date +%F)
```

**You should see** `restored, row counts match` for each database. Run the backup daily, the test weekly, and copy the
files to separate storage.

> **Tested in part.** `scripts/backup.sh` passed its automated test on throwaway databases. The chart's backup jobs
> have not run on a cluster. Try a backup, a restore test and a full restore on a copy of your data before you rely
> on them.

- The databases are dumped one after another (`matura`, `keycloak`, then `openfga`), so they are not of one instant.
- The dumps hold password hashes and second-factor secrets. Encrypt them (`MATURA_BACKUP_RECIPIENT`) and, to detect
  changes, sign them (`MATURA_BACKUP_SIGNING_KEY`). Keep the key that decrypts apart from the backups: without it
  they cannot be restored ([encryption](../guide/backup.md#encryption-and-signatures)).
- `backup` removes no older backups. For directories named by date, `scripts/backup.sh prune /backups 35` does.
- To record the restore test in Matura, add `--report https://id.example.com` with `MATURA_TOKEN` set to an
  [operator token](../guide/kubernetes.md#scripts-and-ci) with the scope `evidence:write`.
- On Kubernetes the chart can run the backup and the restore test as CronJobs (`backup.enabled`; off by default,
  [how](../guide/backup.md#the-charts-jobs)).

**On a test machine** (Compose), the database port is not open, so run the script in a container of its own beside the
stack ([commands](../guide/backup.md#compose-and-vm-installs)), never inside the database container: with encryption it
would restart the database.

## How to restore

Everything written after the backup is lost. Practise this before you need it: **steps 4 and 5 have not yet been run on
a cluster.**

1. Stop Matura and Keycloak (turn autoscaling off first). If the chart runs OpenFGA, add `deploy/matura-openfga`.

   ```sh
   kubectl scale deploy/matura deploy/matura-keycloak --replicas=0
   ```

2. As a database administrator, recreate the empty databases:

   ```sql
   DROP DATABASE IF EXISTS matura;   CREATE DATABASE matura OWNER matura_owner;
   DROP DATABASE IF EXISTS keycloak; CREATE DATABASE keycloak OWNER keycloak;
   ```

3. Check the files, then restore each one **as its owner**:

   ```sh
   scripts/backup.sh verify /backups/2026-11-27
   MATURA_BACKUP_URL=postgres://matura_owner@db:5432 scripts/backup.sh restore /backups/2026-11-27 matura matura
   MATURA_BACKUP_URL=postgres://keycloak@db:5432     scripts/backup.sh restore /backups/2026-11-27 keycloak keycloak
   ```

   For OpenFGA, do the same with its database and owner.

4. Start everything **except** Matura, and compare the restored databases with Keycloak. Without this, a permission given
   after the `matura` dump and before the `openfga` dump can stay in force.

   ```sh
   helm upgrade matura deploy/helm/matura -f my-values.yaml --set restore.reconcile.enabled=true
   kubectl get pods                       # matura-restore stays in Init until Keycloak answers
   kubectl logs -f job/matura-restore
   ```

   This gives Matura its database rights back, repairs what is safe to repair and lists the rest. Save the report, even
   of a Job that failed, and deal with what it leaves to you
   ([what each finding means](../guide/backup.md#reconcile-after-a-restore)).

5. Start Matura with the **same `kek`**: `helm upgrade matura deploy/helm/matura -f my-values.yaml`. Check
   `kubectl get deploy`: if one still shows no pods, scale it up with `kubectl scale ... --replicas=2`.
6. Check: `/healthz/ready` answers 204, people can sign in, and **Verify chain** passes on the audit logs.

If Matura changed an app's database password after the backup was taken (it does every 30 days), that app may be
refused until the next change. Test your apps.

## How to upgrade

1. Read the [changelog](../../CHANGELOG.md) from your version to the new one. Some upgrades need an outage and manual
   Keycloak steps: see [upgrading](../guide/upgrade.md). Check that PostgreSQL is 15 or newer, and that your apps cope
   with database passwords changing every 30 days (the SDKs do).
2. [Back up](#how-to-back-up) and run the restore test. Keep a copy of `kek` and `my-values.yaml`.
3. Note the current revision: `helm history matura`.
4. Build and push the new images, update the tags in `my-values.yaml`, then:

   ```sh
   helm upgrade matura deploy/helm/matura -f my-values.yaml
   kubectl rollout status deploy/matura
   kubectl rollout status deploy/matura-keycloak
   ```

5. Check `/healthz/ready`, sign in, run `matura check`.

**Coming from an earlier 1.0 build without port 6007?** A single upgrade refuses some sign-ins. Upgrade twice, the first
time with `--set internalAPI.onPublicPort=true`, and do not stop after it
([steps](../guide/upgrade.md#the-internal-api-moves-to-its-own-port)).

A database migration runs first. If it fails, the old version keeps running: read
`kubectl logs job/matura-migrate --all-containers`. The upgrade also stops there when the new version's migrations would
stop the running one: [plan an outage](../guide/upgrade.md#which-versions-can-serve-a-database). When the changelog says
that Keycloak's minor version changes, add `--set keycloak.updateStrategy=Recreate`.

On a test machine: update the code, then `docker compose -f deploy/compose/compose.yaml up --build -d`. It keeps
your [sign-in choice](getting-started.md#how-to-start-matura); if you made it with `export` only, set it again.

## How to roll back

Database changes only go forward. To return to an older version safely, restore the backup from before the upgrade
and start the old versions. `helm rollback` alone is right only when the newer release's changelog says so.
Restore as [above](#how-to-restore), the permission step included. More: [roll back](../guide/upgrade.md#roll-back);
what a particular upgrade changes when you go back is in its section of the [upgrade guide](../guide/upgrade.md), the
latest being [migrations 0115 and 0116](../guide/upgrade.md#mail-by-address-usage-billed-once-migrations-0115-and-0116).

Logs, alerts and capacity: [monitoring](../guide/alerts.md), [sizing](../guide/sizing.md).
Something wrong? [Common problems](troubleshooting.md#production).
