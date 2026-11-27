# Install and run in production

Production means Kubernetes with the Helm chart. The Docker Compose setup is **for testing only**: its passwords and
keys are public.

> **Know this first.** Matura 1.0 is not released. You build the images yourself. It has not been load tested or
> penetration tested. The release testing has not installed it on a production Kubernetes cluster.

- [What you need](#what-you-need)
- [How to prepare](#how-to-prepare)
- [How to install](#how-to-install)
- [How to create the first operator](#how-to-create-the-first-operator)
- [How to secure and check it](#how-to-secure-and-check-it)
- [How to change a setting](#how-to-change-a-setting)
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

## How to prepare

1. Build and push the images, from the Matura code folder:

   ```sh
   docker build -t "$REGISTRY/maturad:dev" .
   docker build -t "$REGISTRY/matura-keycloak:dev" -f keycloak/Dockerfile .
   docker push "$REGISTRY/maturad:dev" && docker push "$REGISTRY/matura-keycloak:dev"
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
   image: { repository: registry.example.com/maturad, tag: dev }
   database: { existingSecret: matura-db }
   secrets: { existingSecret: matura-secrets }
   keycloak:
     hostname: https://login.example.com
     image: { repository: registry.example.com/matura-keycloak, tag: dev }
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
   | Uses port 465 (TLS from the start) | `security: tls`, and `maturadAddr` with its port 587 address |
   | Has no TLS | `security: none`, without a login |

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
| The install stops at the migration | `kubectl logs job/matura-migrate`. Check the database address, users and passwords. |
| The chart refuses the addresses | Both must be `https` and not `localhost`. |
| Pods do not start | `kubectl logs deploy/matura` |

With another release name, the names differ ([names](../guide/kubernetes.md#the-names-on-this-page)).
More settings, your own Keycloak and fine-grained permissions: [Kubernetes guide](../guide/kubernetes.md).

## How to create the first operator

The ingress does not publish Keycloak's administration pages or its administrator realm (`master`), only what signing
in needs. So run its command-line tool inside the cluster
([details](../guide/kubernetes.md#reaching-keycloaks-administration)).

1. Open a shell in Keycloak:

   ```sh
   kubectl exec -it deploy/matura-keycloak -- bash
   ```

2. Inside it, sign in with the `keycloak-admin` name and password, create your user and give it the operator role:

   ```sh
   cd /opt/keycloak/bin
   C="--config /tmp/kcadm.config"
   ./kcadm.sh config credentials --server http://localhost:6002 --realm master --user admin $C
   ./kcadm.sh create users -r matura -s username=you@example.com -s email=you@example.com \
     -s firstName=Your -s lastName=Name -s enabled=true -s emailVerified=true $C
   ./kcadm.sh set-password -r matura --username you@example.com --new-password 'a-long-password-here' $C
   ./kcadm.sh add-roles -r matura --uusername you@example.com --rolename matura-operator $C
   exit
   ```

3. **At once**, sign in at `https://id.example.com/portal/` and set up the second factor.
4. Replace the starting administrator `admin` with a personal one, and delete `admin`.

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
files to separate storage. The script deletes nothing: remove old backups yourself.

**On a test machine** (Compose), the database port is not open, so run the script inside the database container:

```sh
C="docker compose -f deploy/compose/compose.yaml"
$C cp scripts/backup.sh postgres:/tmp/backup.sh
$C exec -T -e MATURA_BACKUP_URL=postgres://postgres:postgres-dev@localhost:5432 postgres \
  bash /tmp/backup.sh backup /tmp/matura-backup
$C cp postgres:/tmp/matura-backup ./matura-backup
```

On Kubernetes with CloudNativePG, you can use its scheduled backups instead; that route is untested with Matura
([backup guide](../guide/backup.md)).

## How to restore

Everything written after the backup is lost. Practise this before you need it.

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

4. Run this on the `matura` database, as `matura_owner`. Neither the restore nor the migration brings this
   restriction back, and without it every database user may run the function:

   ```sql
   REVOKE ALL ON FUNCTION matura_audit_purge(uuid) FROM PUBLIC;
   ```

5. Start again with the **same `kek`**: `helm upgrade matura deploy/helm/matura -f my-values.yaml` (this also runs the
   migration, which gives Matura its database rights back). Check `kubectl get deploy`: if one still shows no pods,
   scale it up again with `kubectl scale ... --replicas=2`.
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

**Coming from an earlier 1.0 build without port 6007?** A single upgrade refuses some sign-ins while old and new pods
run side by side. Upgrade twice instead:

```sh
helm upgrade matura deploy/helm/matura -f my-values.yaml --set internalAPI.onPublicPort=true
kubectl rollout status deploy/matura
kubectl rollout status deploy/matura-keycloak
helm upgrade matura deploy/helm/matura -f my-values.yaml
```

Do not stop after the first: until the second, the internal API is reachable through the ingress. With your own
Keycloak there are extra steps between the two, and coming from a pre-1.0 build needs an outage instead:
[the internal API moves](../guide/upgrade.md#the-internal-api-moves-to-its-own-port).

A database migration runs first. If it fails, the old version keeps running: read `kubectl logs job/matura-migrate`.

On a test machine: update the code, then `docker compose -f deploy/compose/compose.yaml up --build -d`. It keeps
your [sign-in choice](getting-started.md#how-to-start-matura); if you made it with `export` only, set it again.

## How to roll back

Database changes only go forward. To return to an older version safely, restore the backup from before the upgrade
and start the old versions. `helm rollback` alone is right only when the newer release's changelog says so.
More: [roll back](../guide/upgrade.md#roll-back).

Logs, alerts and capacity: [monitoring](../guide/alerts.md), [sizing](../guide/sizing.md).
Something wrong? [Common problems](troubleshooting.md#production).
