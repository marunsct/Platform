# Upgrading and rolling back

For operators. What changed in a release, and what you must do for it, is in the [changelog](../../CHANGELOG.md).

## How far this has been tested

Dates are those of the runs. "main" is the last state of `main` before 1.0 (migrations up to 0015).

| Step | State |
|---|---|
| `maturad migrate`, main to 0053, on data made through main's API (three apps, two tenants, placements in every mode, webhooks, SCIM tokens, invitations and more): secrets opened, audit chains verified | Executed on 2026-11-27 against PostgreSQL 16, `MATURA_ENV=development` |
| Starting main's build on a database upgraded to 0053: it starts, reads, creates a tenant and a shared-mode placement | Executed on 2026-11-27, PostgreSQL 16.16, one tenant |
| Rolling back by restoring the backup | Executed on 2026-11-26 up to 0029; backup, restore-test, full restore and migrate at 0053 on 2026-11-27 |
| How long main to 0053 takes on 7 GB (5 million audit events, 2 million idempotency keys, 500,000 sent emails, 3 million change-feed rows, 90,000 placements) | 36 s, of which 28 s in 0026 and 4 s in 0027; under 2 s for 0046 and each constraint validation. One machine, 2026-11-27: measure on a copy of yours |
| `helm install` with the migration hook, a rolling `helm upgrade` under load between builds of 1.0, a failing migration Job (the old pods keep serving) | Executed on 2026-11-27 on a kind cluster (Kubernetes 1.35), without an ingress |
| A fresh `helm install` behind Traefik 3.8.0 over HTTPS: operator sign-in with a second factor, sessions, app registration, a temporary-password invitation, agent creation; `/internal` 404 on the public address; the [operator allow-list](kubernetes.md#keeping-the-operator-api-to-your-own-network) refused a client outside it | Executed on 2026-11-27 on a kind cluster (Kubernetes 1.35) |
| `helm rollback` apart from the one below | **Untested** |
| Keycloak 26.4.7 to 26.8.2 on a realm main imported, with the [realm steps](kubernetes.md#upgrading-keycloak-from-264-to-268) | Executed on 2026-11-27 |
| [Moving the internal API](#the-internal-api-moves-to-its-own-port) under sign-in load, two replicas each: the two-step path refused none of 180 password grants; one plain `helm upgrade` 22 of 121, `helm rollback` to the old chart 27 of 89 | Executed on 2026-11-27 on a kind cluster (Kubernetes 1.35), without an ingress |
| The OpenFGA database upgrade; the migration Job stopping an upgrade that would break the version serving; `keycloak.updateStrategy=Recreate` | **Untested** |
| The Job that updates the realm after an install and an upgrade | Run on a small cluster in every CI run |
| Migrations 0061 to 0064, 0068, 0072 to 0075 and 0090 to 0099 on a large database, building 0061's indexes beforehand, and a rolling upgrade to 0093 to 0099 beside an earlier build | **Untested** and not timed |
| Migrations 0100 to 0121 | Applied to new databases by every test run. On a large database: **untested** and not timed |
| The one-time change to access only through roles, and rolling back from it | Run in the store's tests, on databases the previous build made; **untested** on a large one |
| The Compose stack in development mode from commit 1321867 (migrations to 0092) to 0099, back (with `matura-events` first removed from the realm's event listeners) and up again, on one organisation: access, tokens and records changed only as the sections below say | Executed on 2026-12-01, PostgreSQL 16 |
| `deploy/test-backup.sh`: backup, restore test and restore, with OpenFGA, plain and encrypted and signed, in throwaway containers | Executed on 2026-12-01, PostgreSQL 16, and in CI |
| A full restore of an installation, and the chart's backup and restore Jobs on a cluster | **Untested** |

No version has been released yet, so no upgrade between two released versions has been done.

## How migrations work

- The chart runs `maturad migrate` in a Job before `helm install` and `helm upgrade`. It connects as the owner role
  (`MATURA_MIGRATE_DATABASE_URL`). If the Job fails, the upgrade stops and the old pods keep running. It also stops
  there, with nothing changed, when a migration would break the version that is serving
  ([below](#which-versions-can-serve-a-database)).
- Each migration file is one transaction. A failed file leaves the files before it applied. Fix the cause and run the
  upgrade again.
- `maturad` refuses to start while one of its migrations is missing. A database that is ahead of it is accepted, so
  old replicas keep running during a rolling upgrade, **unless** one of the newer migrations says that older versions
  cannot work beside it ([below](#which-versions-can-serve-a-database)).
- Migrations only go forward. There are no down migrations.
- The old pods serve while a migration runs, so no migration waits more than 10 s for a lock
  (`MATURA_MIGRATE_LOCK_TIMEOUT`; chart `database.migrate.lockTimeout`; `0` waits for ever). It then pauses and tries
  the file again, six times in all, and fails naming the sessions that held the lock. Keep the tries within
  `database.migrate.activeDeadlineSeconds`.
- Compose and single-machine installs that give the serving process `MATURA_MIGRATE_DATABASE_URL` migrate at start-up.

## Which versions can serve a database

A migration that an older `maturad` cannot work beside is marked in the file. Applying it records its name in the table
`schema_compat`. From the release with migration 0097 on:

- A `maturad` that does not have every migration recorded there **refuses to start**, and `maturad migrate` of that
  version changes nothing.
- A replica that is already serving asks every 30 seconds. When it finds one it does not know, it fails readiness
  (`/healthz/ready` answers 503), stops its background work and logs it once, until it is replaced. The metric
  `matura_schema_compatible` is then 0 and the alert `MaturaSchemaIncompatible` fires. In an upgrade to such a release
  the old pods therefore stop taking requests within 30 seconds of the migration, whether the new ones are ready or not:
  **plan an outage**.
- Versions from before 0097 do not look, whatever is recorded.

Ask before you upgrade, with the **new** version's image and the owner's URL. It changes nothing:

```sh
MATURA_MIGRATE_DATABASE_URL=postgres://matura_owner@db:5432/matura maturad migrate --check
```

| Exit status | Meaning |
|---|---|
| 0 | Nothing pending breaks the version that is serving: a rolling upgrade may keep it up. Also a new, empty database |
| 2 | A pending migration breaks older versions: stop every `maturad`, back up, then upgrade as below |
| 1 | It could not tell: no connection, or the database is already too new for this version |

The chart's migration Job asks this itself and ends the upgrade at status 2. To go ahead, turn autoscaling off, stop
maturad (`kubectl scale deploy/<release>-matura --replicas=0`), back up, and add
`--set database.migrate.allowBreaking=true` to that one `helm upgrade`.

It lists the pending files and marks the breaking ones. A migration that is not marked may still ask something of you:
read the changelog too.

## Before every upgrade

1. Read the changelog from your version to the new one.
2. Take a backup and restore-test it ([backups](backup.md)). A rollback may need it.

   ```sh
   export MATURA_BACKUP_URL=postgres://matura_backup@db:5432
   scripts/backup.sh backup /backups/pre-upgrade
   scripts/backup.sh restore-test /backups/pre-upgrade
   ```

3. Keep a copy of the key-encryption key and of your values file. The dumps contain neither.
4. Note the revision to return to: `helm history <release>`.
5. Wait until no database dump (the backup of step 2 included), long export or long transaction is running: a
   migration that cannot get its locks fails the upgrade.

## Upgrade

```sh
helm lint deploy/helm/matura -f my-values.yaml      # refuses setting names the chart does not know
helm upgrade <release> deploy/helm/matura -f my-values.yaml
kubectl rollout status deploy/<release>-matura
kubectl rollout status deploy/<release>-matura-keycloak
kubectl logs job/<release>-matura-realm-update       # what the realm lacked and has now
```

Pass your whole values file. `--reuse-values` leaves out values that a newer chart added, and rendering can fail.

**A release that changes Keycloak's minor version** (its changelog says so): add
`--set keycloak.updateStrategy=Recreate` to that upgrade. Two versions of Keycloak must not share a database; nobody can
sign in until the new pods are ready.

If the migration Job fails: `kubectl logs job/<release>-matura-migrate --all-containers`. The names on this page are those of a release
whose name does not contain `matura`; otherwise leave `-matura` out (release `matura`: `deploy/matura`,
`deploy/matura-keycloak`, `job/matura-migrate`).

**The realm.** After the new pods start, the chart runs `keycloak/update_realm.py --apply` in the Job
`<release>-matura-realm-update`: wherever this page says to run that script, chart users have nothing to do but read its
log. If the Job fails, `helm` reports a failed release while the new pods serve: most often because Keycloak's first
administrator was replaced ([what to set](kubernetes.md#updating-an-existing-realm)).

The Job does not start asking operators for a second factor. To require one in an existing realm, as a new realm does,
follow [An existing realm](kubernetes.md#an-existing-realm) after the upgrade: it names who would be asked
before anything changes, and scripts that use an operator's password grant must send a one-time code from then on.

**App clients.** From this release, applying a manifest creates the app's Keycloak client if there is none and keeps
the ones it created ([technical specification §6.2](../spec/02-technical-specification.md#62-the-apps-keycloak-client-rl-1)).
Clients you made by hand are not touched. It needs the `matura-admin` roles and realm settings the realm file already
has; a realm imported earlier without `view-clients` and `manage-clients`, or without the token mapper among
`allowedProtocolMapperTypesForClientAdministrators`, reports the client as `failed`
([kubernetes.md](kubernetes.md#upgrading-keycloak-from-264-to-268)).

**Operator access** changes in two ways with migration 0052:

- A client's **service account** that holds the operator role is refused at once (403 `operator-service-account`).
  Move such jobs to an account of their own first, or set `MATURA_OPERATOR_SERVICE_ACCOUNTS=on` before upgrading
  ([kubernetes.md](kubernetes.md#scripts-and-ci)).
- maturad can require **proof of a second factor** from operators. An installation anybody had signed in to keeps it
  **off**; turn it on with `MATURA_OPERATOR_SECOND_FACTOR=required` once Keycloak runs this release's image and the
  realm's flows are current, as step 5 of [An existing realm](kubernetes.md#an-existing-realm) says. New installations
  require it.

## Changes that ask something of you

For an upgrade from an earlier build of 1.0 as much as from `main`. Check the first four before you run the upgrade.

| Change | What to do |
|---|---|
| With `ingress.enabled` outside `env=development`, the chart refuses to render without `trustedProxies` | [Set it](kubernetes.md#client-addresses-behind-the-ingress) to your ingress controller's addresses, or `ingress.directClientAddresses=true` only if client addresses reach the pods unchanged |
| The chart refuses setting names it does not know, and values of the wrong kind (`off` without quotes) | Run `helm lint` with your values file first, and correct what it names: until now such a setting did nothing |
| With `openfga.enabled` outside `env=development`, the chart refuses to render without `openfga.presharedKeySecret` | Make the Secret and [set it](kubernetes.md#fine-grained-permissions-openfga-optional) |
| maturad runs as a ServiceAccount of its own, no longer the namespace's default one | Move any cloud or OpenBao role binding to it ([cloud identities](kubernetes.md#cloud-identities-for-key-services)), or set `serviceAccount.create=false` and `serviceAccount.name` |
| Metrics (port 6006) are on the Service `<release>-matura-metrics`, not on the public one | Point scrape settings of your own there. The chart's ServiceMonitor follows by itself |
| Outside development maturad refuses to start when it cannot wrap and unwrap a value with the current key | Check that the identity or token may encrypt **and** decrypt, and that the key service is reachable ([key rotation](key-rotation.md#how-maturad-logs-in-to-a-key-service)) |
| The disruption budget of maturad is `maxUnavailable: 1` | Nothing. A values file that sets `podDisruptionBudget.minAvailable` keeps it, and with one replica that blocks node drains |
| Tenant owners and admins can no longer act on operator accounts | Upgrade the Keycloak image too (after maturad): the check at single sign-on is in the extension ([SSO](sso.md#1-prove-you-own-your-email-domain)) |
| A removed member does not rejoin through SSO while the tenant has a live SCIM token | Tell tenants: the directory, an owner or an admin adds the person again ([SCIM](scim.md#6-what-happens-to-people)) |
| An existing realm records no sign-in events | Run [the command](kubernetes.md#sign-in-events-in-an-existing-realm) once. It replaces the realm's list of event listeners |
| `audit:verify` answers what the background check stored | Scripts that need a check made now add `?full=true` |
| The audit chain controls of `matura check` and the trust page fail until the background check has reached the end of each chain | Wait, longer with long chains; `/healthz/ready` is not affected |
| The SDKs answer 503, not 401, while no signing key can be loaded, and refuse webhook bodies over 1 MiB | An app that verifies tokens itself outside the SDK's middleware should answer 503 too |
| The conformance kit is stricter | Run it before you update the kit in a pipeline that blocks releases ([what it checks](conformance.md#what-it-checks)) |
| `matura import --timeout` limits each batch, its wait included (default 30 minutes), not the run | Limit the whole run from outside if a job relied on it. See [long imports](migrating.md#long-imports) |
| An existing realm lacks the flows of Google and GitHub sign-in, Matura's operator condition, the sign-in theme and the agent consent page's redirect URI | The chart runs `keycloak/update_realm.py --apply`; without it, run it once after the upgrade ([migrations 0059 and 0060](#sign-in-features-the-redesigned-portal-and-the-assistant-migrations-0059-and-0060)) |
| The chart's `keycloak.socialProviders.*` feed maturad, which makes the providers, instead of the realm import | Nothing beyond the realm update; providers made by the old import are adopted |
| Only owners turn an organisation's second-factor rule off | Tell tenants' admins |
| Migration 0061 builds three indexes on `audit_event`; nothing that is audited can change until it commits | On a large audit log, [create them beforehand](#before-the-upgrade-the-audit-indexes-of-0061) |
| Every transaction has `statement_timeout` 30 s and `lock_timeout` 5 s, replacing limits set on the server, role or URL | Nothing, unless you need longer: `MATURA_DB_STATEMENT_TIMEOUT`, `MATURA_DB_LOCK_TIMEOUT` ([sizing](sizing.md#database-time-limits)) |
| Tenants deleted before the upgrade lose their domains, SCIM directory, invitations and the rest within the first hour, and their identity providers in Keycloak | Take the backup first if you may need any of it |
| Usage events older than 400 days are deleted hourly | Export them first, or set `MATURA_USAGE_RETENTION` longer |
| Long calls may take 10 minutes | Raise your proxy's or load balancer's timeout for them ([sizing](sizing.md)) |
| maturad looks up verified domains' TXT records every 30 days | Let it reach DNS. A record that is gone does not unverify the domain |
| Access to apps is only through roles: admins no longer hold apps' owner roles implicitly, and new members get no default roles. Nothing is revoked at the upgrade | Tell organisations' owners to [review](#portals-role-collections-and-linking-migrations-0072-to-0075-0091-and-0092) what the earlier rules gave (they are mailed too); `matura check` reports organisations whose one-time change has not run |
| Apps that assumed every member holds at least their default role | Make them handle a token with empty `roles` and `perms` ([design rules](designing-apps-for-matura.md#6-authorisation-design-rules)). Organisations can give everyone who joins a role collection instead |
| An existing realm does not keep the events of connecting and disconnecting Google or GitHub, and `matura-console` has no home address | The chart runs `keycloak/update_realm.py --apply`; without it, run it once after the upgrade ([below](#portals-role-collections-and-linking-migrations-0072-to-0075-0091-and-0092)) |
| An existing realm has no client `matura-cli`, which `matura login` needs | The chart runs `keycloak/update_realm.py --apply`; without it, run it once ([how](kubernetes.md#updating-an-existing-realm)). Give an app of yours with that client id another one |
| `matura app apply` prints new secrets in a terminal only | Add `--secrets-file` to pipelines that register apps ([how](designing-apps-for-matura.md#registering-the-app)) |
| maturad requires TLS for mail outside development (`MATURA_SMTP_SECURITY`, default `starttls`; chart `smtp.security`) | Check that your mail server offers STARTTLS, or set `tls` for port 465, before upgrading. `none` needs a server on a loopback address |
| An account may own 10 organisations, and `MATURA_DEFAULT_PLAN` must name a plan that exists | Raise `MATURA_MAX_TENANTS_PER_USER`, or set `0`, if accounts of yours own more and must create others. Create the plan before setting the variable ([how](../user-guide/production.md#how-to-limit-organisations-people-create-themselves)) |
| Names of organisations and workspaces have at most 120 characters and no control characters | Shorten longer ones in scripts and import files |
| A webhook delivery carries two `v1` signatures while an endpoint's secret is being rotated | A receiver of your own must accept any one of them, before anybody rotates a secret ([contract](../spec/03-app-integration-contract.md)) |
| The Go SDK's PostgreSQL parts are in `maturapg`, and all SDKs repeat safe calls themselves | Change imports before you take the new Go module; review retries of your own |
| The backup script and its order of dumps changed | Update jobs that run it, give `--report` an operator token with the scope `evidence:write`, run it outside the database container, and try a restore on a copy of your data ([backups](backup.md)) |
| Organisations' owners may connect a portal of their own (`MATURA_EXTERNAL_PORTALS`, on by default) | Set it `off` (chart `maturad.externalPortals: false`) before upgrading if you do not want that |

## Mail settings and the public Keycloak paths

**Mail (Helm chart).** Keycloak now gets `smtp.existingSecret` and a TLS setting (`smtp.security`, default `starttls`),
but only when it imports a realm. An existing realm keeps what it was imported with, often `mailpit:1025`, which does
not exist in a cluster: after the upgrade,
[move it to your server](kubernetes.md#mail-settings-of-an-existing-realm). Before the upgrade:

- With `smtp.security: tls` (a server on port 465), maturad speaks TLS from the first byte to `smtp.addr` as well.
  `smtp.maturadAddr` is optional; one set beside `tls` is taken as the server's STARTTLS address (usually port 587).
- maturad requires what `smtp.security` says ([below](#operator-tokens-webhooks-sign-in-events-mail-and-backups-migrations-0093-to-0096)).
- With `smtp.existingSecret` and no TLS outside development, the chart refuses `smtp.security: none`.
- If the SMTP user or password holds `"`, `\`, `${`, a line break or another control character, the Keycloak image
  refuses to start while `keycloak.importRealm` is on: set it to `false` (your realm exists), and enter the login in
  the admin console.

**Public Keycloak paths (Helm chart).** The ingress published all of `/realms`; now only the sign-in realm (the
issuer's) and `/resources` ([what is published](kubernetes.md#what-the-ingress-publishes-of-keycloak)). After the
upgrade the realm `master`, and any second realm of your own, answers 404 from outside:

- Administer through the pod or a forwarded port
  ([how](kubernetes.md#reaching-keycloaks-administration)). Scripts that signed in to `master` through the public host
  need that address instead.
- A route of your own to the admin console that relied on the chart for `/realms/master` must now publish it too,
  restricted the same way.
- Other realms that people sign in to: add them to `ingress.keycloak.extraPaths` before you upgrade.

## The internal API moves to its own port

For an upgrade of a release made by a chart without port 6007 (a build of 1.0 from before this change). An upgrade from
a pre-1.0 build [stops Keycloak](#from-a-pre-10-build-to-10), so none of this applies to it.

In a plain `helm upgrade` an old Keycloak pod that calls a new maturad finds no `/internal/v1` on the public port, and
**sign-ins and token requests are refused** until every Keycloak pod is replaced. To avoid that, upgrade twice:

1. Upgrade with `--set internalAPI.onPublicPort=true` and wait for both rollouts. New maturad pods serve the internal
   API on both ports; new Keycloak pods call port 6007, and start only once a new maturad answers there.
2. Upgrade again without it (`false`, the default). Only maturad restarts, and no Keycloak calls the public port.

```sh
helm upgrade <release> deploy/helm/matura -f my-values.yaml --set internalAPI.onPublicPort=true
kubectl rollout status deploy/<release>-matura
kubectl rollout status deploy/<release>-matura-keycloak
helm upgrade <release> deploy/helm/matura -f my-values.yaml
```

Until step 2 the internal API is reachable through the ingress, as before the upgrade: do not leave it there.

**Your own Keycloak** (drop-in mode): do step 1, then change its `MATURA_URL` to
[a route to port 6007](kubernetes.md#drop-in-mode-your-own-keycloak), name it in `internalAPI.allowFrom`, restart it,
check a sign-in, and only then do step 2.

`helm rollback` to a revision of the old chart removes the internal Service while new Keycloak pods still call it, so
sign-ins that reach them are refused until they are replaced. Rolling back from step 2 to step 1 refuses nothing.

## Check the result

```sh
curl -s -o /dev/null -w '%{http_code}\n' "$MATURA/healthz/ready"                      # 204
curl -s -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/audit:verify?full=true"   # "ok": true
MATURA_URL="$MATURA" MATURA_TOKEN="$OPERATOR_TOKEN" matura check
```

`audit:verify` covers one chain: add `&tenant=<id>` for a tenant's. A check made now runs for about 20 s at most; a
longer chain answers 202 with `"complete": false`, which means no break was found up to `verified_seq`, not that the
chain is broken. Just after the upgrade, `matura check` fails the audit chain controls as "not yet verified" until the
background check has been through them.

Then sign in to the portal, have an app request a token, and send a test event to each webhook endpoint
(`POST /admin/v1/apps/{app}/webhooks/{id}/test`). Watch the [alerts](alerts.md).

Upgrade maturad before a Keycloak extension that is newer than it, never the other way round: maturad refuses fields
it does not know, so a newer extension gets no tokens from an older maturad (from the release that added `acr_level`
to `token-context`: until every maturad pod runs it, new Keycloak pods are refused). An older extension works with a
newer maturad.

## Migrations 0016 to 0058

What an upgrade from `main` runs, in order. Numbers 0024, 0025, 0030, 0040, 0041, 0043 to 0045, 0049 and 0054 are unused. The runs in the table above were made up
to 0053, before 0055 to 0058 existed.

| Migrations | What you may notice, or have to do |
|---|---|
| 0016 (two files), 0034, 0047, 0051 | Check existing rows against a new constraint. Writes carry on; 0016 reads the whole audit log |
| 0017 to 0021, 0023, 0028, 0029, 0032, 0035, 0038, 0039, 0053 | New tables and columns. Nothing to do |
| 0022 | A tenant that has agents keeps its audit log for at least six months, whatever its retention setting says |
| 0026 | Drops every stored idempotent response: a retry of an earlier request answers 409. Adds row-level security to `idempotency_key` and `webhook_endpoint`. The slowest on a large installation |
| 0027 | Erases the bodies of emails already sent or failed |
| 0031 | Tighter row-level security on `membership` and `tenant`. Nothing to do |
| 0033 | Webhook endpoints that cannot catch up become `failed` after the upgrade: resume or restart them |
| 0036, 0037 | Shortly after the upgrade maturad changes tenants' own database roles (schema and database mode): logins of tenants that are suspended or waiting for deletion are disabled, and a plan's `limits.postgres` is applied |
| 0042 | Passwords of platform-managed database roles are replaced on a schedule, every 30 days by default. Upgrade the apps' SDKs first, or set `MATURA_POSTGRES_PASSWORD_ROTATION=off` ([details](kubernetes.md#before-you-install)) |
| 0046 to 0048 | [Linked services](#linked-services-migrations-0046-to-0048): tables renamed, views left, an hourly drift check |
| 0050 | [Valkey bindings](#valkey-bindings-migrations-0050-and-0051) |
| 0052 | [Operator access](#upgrade): an installation anybody had signed in to does not ask operators for a second factor until you say so |
| 0055 | [Names on data servers](#names-on-data-servers-migration-0055) |
| 0056 | [Password changes and the role check](#password-changes-and-the-role-check-migration-0056) |
| 0057 | New columns for the result of the background audit check. Nothing to do |
| 0058 | Builds five indexes on `binding` (writes to the table wait for them) and adds a column to `fga_state`. Not timed on a large installation |

## Linked services: migrations 0046 to 0048

For an upgrade from a build that already has migration 0042. `db_server` becomes `service_instance` and `placement`
becomes `binding`, keeping every row, id and sealed secret; views with the old names stay for older replicas. No
re-sealing and no action is needed. The control-plane database must be PostgreSQL 15 or newer.

- `maturad migrate` locks the two tables while `0046` runs: it renames them, writes one column of every placement row
  and builds two indexes on them. Requests that read placements (token issue among them) wait for it: under 2 s with
  90,000 placements on one test machine ([above](#how-far-this-has-been-tested)). Should it end in a deadlock with a
  running replica, run it again.
- `0048` adds two columns and an index to `binding` for the hourly drift check. An hour after the upgrade the new
  replicas start checking every platform-managed database, schema and role, close what is open to `PUBLIC`, and set a
  tenant role's login back to what the tenant's status says. If you changed these by hand on purpose, expect them to be
  reverted; `placement.drift.*` and `binding.drift.*` in the audit log say what was done. Registered servers older
  than PostgreSQL 15 now fail the connection test.
- A rolling upgrade works: replicas of the earlier build read and write through the views, statements they had prepared
  included. Their placement and database-server tests pass against the new schema.
- Apply manifests that list `services`, and plans with `limits.services`, only once every replica runs the new
  build: an older one drops `services` from a manifest it applies, retires only the service `main` of a tenant it
  purges (the newer loop retires the rest), and ignores the new plan keys.
- While an older replica holds the provisioner's lock, bindings of other services wait. Do not remove an earlier
  key-encryption key while replicas of both builds run: an older one counts and rewraps `main`'s secrets only.
- Roles maturad did not grant (a reporting role with `SELECT` on `placement`) get the same grant on the view; grants
  on single columns are not copied.

Tested by `TestUpgradeToBindingsKeepsData` on a database with placements in every mode, with a few rows.

## Valkey bindings: migrations 0050 and 0051

`0050` adds two empty columns to `binding` and lets its mode be `tenant`; `0051` checks the existing rows. No action is
needed. Apply manifests with `valkey` services, register Valkey instances and set `limits.services.valkey` only once
every replica runs the new build: an older one refuses such a manifest and has no driver for the bindings, which wait.

## Names on data servers: migration 0055

`0055` adds an index to `binding` (about a second per million rows, writes to the table wait for it). No action is
needed for storage that exists: it keeps its names and keeps working. From this release the provisioner takes over a
database, schema or role that is already on a server only when it can tell that it is the app's ([technical
specification §7.1](../spec/02-technical-specification.md#71-modes-and-managers)). What an operator can see:

| A placement or the drift check says | Meaning | What to do |
|---|---|---|
| `database "x_bridge" holds the storage of a database-mode binding of app "y"` (placement `failed`) | a tenant of another app has a database of the name this app's schema tenants would share | assign the placement another database server (`PUT /admin/v1/tenants/{tid}/apps/{app}/db-server`), which each further schema tenant of the app on that server needs too; or drain the server for this app |
| `database "x_bridge" already exists … Matura did not make it for this app`, or the same of a role or Valkey user | something else uses the name: your own database or login, or another installation's | rename or remove one of the two. Only if it really is this app's (for example left by a failed attempt of an earlier release), run the `COMMENT ON …` statement the error gives; retries follow by themselves |
| drift: `database "x" holds the storage of more than one binding` and, on schema tenants, `database "x", the app's bridge database, belongs to role …` | an earlier release put an app's schemas into another app's tenant database. That tenant's role owns the database and could drop or change it | move the schemas to a database of their own at a time you choose. Deleting the tenant is safe: its own objects and role are removed, the database and the other schemas stay (`binding.database.kept`) |
| drift: `database "x", the app's bridge database, belongs to role …, not to the admin` and nothing else | the server's registered admin user was changed after the bridge database was made | `ALTER DATABASE x OWNER TO <admin>` |

To find affected installations before they report it, in the control-plane database as a role that sees every row:

```sql
SELECT set_config('matura.scope', 'operator', false);
SELECT s.host, s.port, b.database_name, count(DISTINCT (b.app_id, b.service, b.mode)) AS holders
  FROM binding b JOIN service_instance s ON s.id = b.instance_id
 WHERE b.state <> 'deleted' AND b.database_name IS NOT NULL
 GROUP BY 1, 2, 3 HAVING count(DISTINCT (b.app_id, b.service, b.mode)) > 1;
```

## Shared databases whose `public` was open

Where a data server's template let `PUBLIC` create in schema `public` (the default up to PostgreSQL 14, and kept by
databases upgraded with that grant), an app's shared runtime role could create objects there. The next provisioning, or
the drift check within an hour of the upgrade, revokes it (`binding.drift.repaired` in the installation's audit log). It
reports what was already created (`binding.drift.found`: "the runtime role … owns … objects") until you have looked at
it and dropped it. Treat a function or operator you cannot account for as planted: it may have run as the owner role,
which row-level security does not bind. If your app relied on this, create its tables in its migrations, which run as
the owner.

## What organisations see of your servers

`GET /v1/tenants/{tid}/placements`, the answer to enabling an app and the tenant export no longer give an
organisation's own people the failure text or the server (`error`, `db_server_id`; bindings also `drift`), and new
entries in a tenant's audit log about drift, server assignment and placements name no server. A script that read these
with a tenant owner's token needs an operator's. Entries written by earlier builds stay as they are: the audit log is
a hash chain and is not rewritten.

## Registered servers older than PostgreSQL 15

Nothing new is provisioned on them: a placement that lands there is `failed` with `PostgreSQL 15 or newer is required`.
Tenants already provisioned there go on being served, rotated, suspended and deleted. A new shared tenant of an app
whose shared database is on such a server fails too. Upgrade the server (its address staying the same, retries follow
by themselves), or set it to `draining` and assign the failed placement another; an app's further shared tenants then
get a shared database on the new one.

## Password changes and the role check: migration 0056

`0056` writes every platform-managed binding once and adds an index and triggers on `binding`, `tenant` and `plan`;
writes to `binding` wait while it runs (a few seconds at 100,000 bindings). The triggers flag the logins the
provisioner has to look at, instead of it reading every binding every two seconds; replicas of the earlier build keep
working. A change of a plan's `limits.postgres` now writes the bindings of all its tenants in the same transaction.

Migration 0042 gave every existing platform-managed password the same age, so all would have fallen due in the same
second 30 days later. `0056` makes each older by its own part of 30 days: after the upgrade they are changed evenly
over the following 30 days (a fraction soon after it), with shared mode's pairs moving as one. `expires_at` follows, so
SDKs ask again accordingly; passwords held outside the SDKs (a pooler's user list) must be refreshed from then on, not
only after 30 days. With a longer `MATURA_POSTGRES_PASSWORD_ROTATION` the first changes come that much earlier; with a
shorter one the older ones are due at once and are worked off beside provisioning.

## Sign-in features, the redesigned portal and the assistant: migrations 0059 and 0060

This round adds turning the second factor off, Google and GitHub sign-in, the app launcher, sign-up links, the
redesigned portal and the in-product assistant.

1. Back up as before. Nothing here deletes or rewrites data.
2. Upgrade maturad and **Matura's Keycloak image** (it carries the new sign-in steps, Matura's condition for operators
   and the sign-in theme `matura`). The migrations run at start, or in the chart's Job:
   - `0059` adds the table `signup_link` and two columns to `membership` (`source`, read as `other` for every existing
     member, and `signup_link_id`). Both columns have a constant default or none, so the table is not rewritten.
   - `0060` adds the assistant's tables (the model configuration, conversations, messages, actions, usage), a nullable
     `via` column on `audit_event` and a nullable `assistant` column on `tenant`. Audit chains written before it verify
     unchanged.

   Either order of maturad and Keycloak works: a new maturad with an old Keycloak leaves social sign-in off
   (`realm-outdated`); an old maturad with a new Keycloak counts as "second factor required" for operators.
3. Bring the realm up to date ([the realm update](kubernetes.md#updating-an-existing-realm)):

   ```sh
   python3 keycloak/update_realm.py --url <keycloak admin URL>            # lists what is missing
   python3 keycloak/update_realm.py --url <keycloak admin URL> --apply    # makes it
   ```

   It adds the flow `matura social first login` (Google and GitHub sign-in), swaps the operator condition in
   `matura sso operator` for Matura's own (so that `MATURA_OPERATOR_SECOND_FACTOR=off` also holds for operators who
   sign in through an organisation's identity provider), sets the sign-in theme `matura` unless one was chosen by hand,
   and adds `<publicURL>/agents/consent` to the redirect URIs of `matura-console`, which fixes "Invalid parameter:
   redirect_uri" when signing in on the agent consent page. The Compose stack runs it at every `up` (service
   `keycloak-realm-update`); the chart after every upgrade.
4. If you want Google or GitHub sign-in, set
   [the social settings](kubernetes.md#sign-in-with-google-or-github) and restart maturad; it makes the providers.
   With the chart, `keycloak.socialProviders.*` now feeds maturad instead of the realm import. A realm that has
   `google` or `github` providers from that import keeps them working until step 3; afterwards maturad adopts them and
   binds the new flow, and people's links are kept.
5. Check: `GET /admin/v1/stats` shows `social` as `on` for each provider you set, and a sign-in with each works.

**What starts off.** The assistant starts turned off: no model is called until an operator configures one on
Installation › Assistant ([assistant guide](assistant.md)); `MATURA_ASSISTANT=off` (chart `assistant.enabled: false`)
removes it altogether. Organisations have no sign-up link until an owner or admin makes one; `MATURA_SELF_SIGNUP=off`
forbids them. Nothing about operators' second factor changes unless you set `MATURA_OPERATOR_SECOND_FACTOR`.

**Changed behaviour.** Only owners may turn an organisation's **Require a second factor** off (admins may still turn
it on). Someone with recovery codes left and no factor is no longer made to set an authenticator up again. People
whose only memberships came from sign-up links cannot create organisations (`MATURA_SIGNUP_MEMBERS_CREATE_TENANTS=on`
allows it). `GET /v1/tenants/{tid}/domains` also answers `sso: {connected, sso_only}`.

**Building from source.** maturad has a new Go dependency, Anthropic's Go SDK
(`github.com/anthropics/anthropic-sdk-go/v2`), for the Anthropic provider: a build without internet access needs it
in the module cache or a proxy.

**Rolling back** to the build before this round: the previous maturad ignores the new tables and columns and keeps
working on them, so a restore is not needed for the schema. Two things first:

- Providers bound to `matura social first login` need the new Keycloak image. Before going back to the old image,
  unset the social settings and restart maturad so that it disables them; otherwise social sign-in fails at its first
  step.
- Sign-up links stop working with the old maturad (it has no route for them) and work again after upgrading; people
  who joined stay members. The assistant disappears; its tables are left as they are.

## Database limits, lifecycle, SSO and SCIM: migrations 0061 to 0064, 0068 and 0090

This round adds the database time limits, the cleanup of deleted tenants, usage and installation audit retention,
changing an SSO connection, SCIM fixes, retried erasure in Keycloak, and the assistant's record of what was typed. The
numbers 0065 to 0067 and 0069 to 0089 are kept for work already planned.

| Migration | What it does | Lock it takes |
|---|---|---|
| 0061 | Three indexes on `audit_event` for searches by actor and by time | Writes to `audit_event`, so every audited change, wait for the whole build. Reads the whole log |
| 0062 | `tenant_sso.remove_idp_at` and an index on `usage_event (occurred_at)` | Usage reports wait for the index build |
| 0063 | The function that applies `MATURA_INSTALLATION_AUDIT_RETENTION`; the owner's delete policy on `audit_event` covers the installation chain | Short |
| 0064 | `tenant_sso.jit`, the SAML certificate columns and two small indexes | Short |
| 0068 | The table `directory_deletion` (accounts still to be deleted in Keycloak) | None on existing tables |
| 0090 | `assistant_message.origin` and `choices_sealed` | Short |

Everything else is nullable or has a constant default, so no table is rewritten, and an earlier build of 1.0 keeps
working beside the new schema during a rolling upgrade.

### Before the upgrade: the audit indexes of 0061

Building 0061's indexes reads all of `audit_event`, and until the migration commits nothing that is audited can
change: requests that write wait, and fail at their deadline. On a large log, create the indexes beforehand, without
blocking writes, as the owner role (`MATURA_MIGRATE_DATABASE_URL`) and outside a transaction, one statement at a time:

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_event_actor ON audit_event (tenant_id, actor_id, id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_event_on_behalf_of ON audit_event (tenant_id, actor_on_behalf_of, id)
    WHERE actor_on_behalf_of IS NOT NULL;
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_event_time ON audit_event (tenant_id, time);
```

The names and columns must be these: 0061 then finds the indexes and does nothing. A concurrent build that fails or is
cancelled leaves an invalid index, which 0061 would also take as present. Check before upgrading that this lists
none of the three, and drop any it lists with `DROP INDEX CONCURRENTLY <name>` before building it again:

```sql
SELECT indexrelid::regclass FROM pg_index WHERE NOT indisvalid;
```

0062's index on `usage_event` cannot be built beforehand: run the upgrade when apps report little usage. How long
either takes on a large installation has not been measured.

### After the upgrade

- **Deleted tenants.** Within the first hour the purger finishes tenants deleted before this version: their domains,
  SCIM directory, invitations, access reviews, support access, agent consents, security policy, billing customer and
  exports are deleted, memberships become `removed`, grants `revoked`, and their identity providers are removed from
  Keycloak ([backups](backup.md) still hold them). The log says `data of tenants deleted before this version purged`.
- **Retention.** Usage events older than `MATURA_USAGE_RETENTION` (default `400d`) are deleted hourly, except those
  the billing provider has not had yet. The installation's own audit events are kept for ever unless
  `MATURA_INSTALLATION_AUDIT_RETENTION` is set (at least `400d`).
- **Database limits.** Watch for 503 `timeout` answers and `request timed out` in the log. Find the session that holds
  the lock before raising a limit ([sizing](sizing.md#database-time-limits)).
- **SSO and domains.** Owners of SAML connections are mailed 30 days before the IdP's signing certificate expires,
  once the certificate has been read: at the next `PUT …/sso` or `POST …/sso:refresh`, which owners and admins can
  run now. Verified domains are looked up again over the following 30 days.
- **The assistant.** A user message stored before 0090 has no origin and does not count as typed, so in an existing
  conversation a sensitive proposal after reading organisation text may be refused until the person names the target
  again.

**Rolling back** to an earlier build of 1.0: it ignores the new columns and the table and keeps working, so the schema
needs no restore. What it lacks: it does not retry deletions in Keycloak (queued rows wait), applies no retention,
re-checks no domain and does not remove deleted tenants' identity providers; its requests have no database limits.
Data the new build deleted (deleted tenants' rows, old usage) comes back only from the backup.

## Portals, role collections and linking: migrations 0072 to 0075, 0091 and 0092

This round adds a portal per organisation for its members (and an organisation's own portal, on the
[Portal API](../spec/04-portal-api.md)), role collections, access to apps only through roles, connecting Google and
GitHub on **My account**, and the assistant's task forms.

### The migrations

They are numbered below 0090, which an earlier build of 1.0 may already have applied: the numbers were kept for this
work. `maturad migrate` applies every file that `schema_migrations` does not list, in name order, so a database at
0090 applies 0072 to 0075 and then 0091 and 0092; a new one applies them in plain order.

| Migration | What it does | Lock it takes |
|---|---|---|
| 0072 | The table `tenant_portal`: each organisation's branding and its own portal (addresses, origins, the Keycloak client maturad made), with row-level security. No row means Matura's portal without branding | Short. Creating its key to `tenant` makes writes to `tenant` wait until the file commits |
| 0073 | The tables of role collections (`role_collection`, `_item`, `_assignment`, `_grant`) with row-level security; `invitation.collections` and `signup_link.collections` (`jsonb`, default `[]`); `tenant.access_v2_at` (null until the organisation's one-time change) | Short, but in one transaction: requests that read or write `invitation`, `signup_link` or `tenant` (almost every request) wait until it commits, since it adds columns to them, and writes to the tables the new keys point at (`app_user`, `app_role`, `workspace`, `membership`, `role_grant`) wait too. The new columns have constant defaults or none, so nothing is rewritten |
| 0074 | The table `user_identity` (the Google and GitHub links maturad last saw), a person's own under row-level security | Short |
| 0075 | `tenant.access_reviewed_at`, nullable | Short: requests that read or write `tenant` wait for the moment it takes |
| 0091 | The assistant's turn protocol: a message role `widget`, the origin `quoted`, a column `steps`; the checks it replaces are added `NOT VALID` | `assistant_message` is locked while it runs: the assistant waits, nothing else. The new column's own rule may read the table once; it is not rewritten |
| 0092 | Validates 0091's two checks in a file of its own | Reads `assistant_message`; writes go on |

Nothing existing is changed or rewritten, and the previous build never names the new tables and columns, so it keeps
working beside this schema during a rolling upgrade. Do not upgrade during a long transaction: a migration gives up
on a lock after `MATURA_MIGRATE_LOCK_TIMEOUT` and tries again, as [above](#how-migrations-work).

### Access to apps only through roles

From this build:

1. Only an organisation's **owners** hold an app's `owner_role` without a grant. Admins no longer do.
2. **Nothing is granted by default.** A manifest's `default_role` is only the role suggested where an admin picks one.
   A person who joins gets what their invitation, sign-up link, role collections (including those marked "everyone
   who joins") and directory groups name, and otherwise nothing.
3. Everything else is a grant, made by hand or by a role collection. Collections make ordinary grants, so tokens,
   events, the change feed and the SDKs do not change.

**The one-time change per organisation.** It is for organisations that exist already. An organisation created by this
build follows the three rules from the moment it exists, with no change, audit record, mail or review. (One that a
replica of the previous build creates during a rolling upgrade is changed like the others.) After the migrations, the
replica that holds the leader lock of the role collections worker changes the organisations, up to 50 every five
seconds, oldest first, each in one transaction under the organisation's lock. Until an organisation's change has run, its admins still hold the owner roles
implicitly, so at no moment has anyone lost access. The change:

- gives every admin, as an ordinary grant, the owner role of each enabled app they do not hold yet (apps hear of it
  as `grant.added`);
- writes into each pending invitation the default role of every enabled app it does not name (and, for an admin's
  invitation, each app's owner role): what it promised when it was sent;
- for an organisation with single sign-on or a working SCIM token, makes a collection **New members (as before …)**,
  named with the date of the change, holding each enabled app's default role, given to everyone who joins, since its people arrive with nobody
  choosing roles;
- leaves sign-up links as they are: a link made with `grant_defaults` keeps giving default roles; new links have it
  off;
- **revokes nothing**: every existing grant stays, including those the earlier default rule made;
- sets `tenant.access_v2_at`, writes `tenant.access.changed` to the organisation's audit log with the numbers, and,
  when anything changed for it, mails its owners **How access to apps works in … has changed** with the three rules
  and a link to the review (through the mail outbox: it needs working mail).

An organisation being deleted is only marked. Running the change again does nothing. maturad logs
`access only through roles: changing organisations` with the number pending, then
`access only through roles: organisations changed`.

**What owners review.** The organisation's **Overview** shows **How access to apps works has changed** to owners and
admins while something is left to review. It leads to **Review access**
(`/portal/t/<organisation id>/apps?review=defaults`): the grants the earlier rule probably made (an app's default role,
for the whole organisation, made within five seconds of the person joining, before the change, and not by a collection
or a directory group; the screen says it is a guess) and the admins' new grants. **Revoke selected** revokes; **Keep
all** keeps them and clears the notice (`tenant.access.reviewed`). Steps for owners:
[review access after the upgrade](../user-guide/organisation-admins.md#how-to-review-access-after-the-upgrade).

**`matura check`** reports organisations whose change has not run yet (`access_changes_pending` in its JSON):
"Access only through roles: N organisations have not had the one-time change yet". It should be gone within seconds
of the upgrade; if it stays, check that maturad runs and read its log.

**Apps.** Tokens of admins now carry exactly their grants; after the change those include the owner roles they held
before. A member who joins later and is given nothing gets a token with no roles and no permissions: apps that assumed
every member could at least read must handle that ([design rules](designing-apps-for-matura.md#6-authorisation-design-rules)).

### The realm, and the rest

1. Upgrade maturad and **Matura's Keycloak image** together, maturad first as always.
2. Bring the realm up to date once ([the realm update](kubernetes.md#updating-an-existing-realm)):

   ```sh
   python3 keycloak/update_realm.py --url <keycloak admin URL>            # lists what is missing
   python3 keycloak/update_realm.py --url <keycloak admin URL> --apply    # makes it
   ```

   It now also adds `FEDERATED_IDENTITY_LINK`, `REMOVE_FEDERATED_IDENTITY` and their `_ERROR` forms to the event types
   the realm keeps (when it keeps a list), and gives `matura-console` the account page `<publicURL>/portal/account` as
   its home address unless one was set by hand. Compose runs it at every `up` (service `keycloak-realm-update`), the chart after
   every upgrade.
3. **Connecting Google or GitHub** needs nothing more: people use **My account** › **Sign-in methods**, through
   Keycloak's `idp_link` action and the providers you already configured. maturad's service account needs no new role.
4. **Organisations' own portals** are allowed by default (`MATURA_EXTERNAL_PORTALS=on`; chart
   `maturad.externalPortals`; a plan's `features.external_portal`). maturad makes a Keycloak client
   `matura-portal-<organisation id>` for each one an owner connects, with the rights it already has for apps' clients.
   Set `off` before upgrading if you do not want them.
5. Members now land on their organisation's portal (`/portal/o/<address name>`) instead of its Overview; `/o/<address
   name>` redirects there. Nothing needs configuring: it is part of the portal maturad serves.

### Rolling back

To the previous build of 1.0: it keeps working on the new schema, so no restore is needed for it. What changes:

- **Admins hold every app's owner role implicitly again**, whatever an owner revoked on the review screen, and every
  new member gets each enabled app's default role again. The grants the change and the collections made stay as
  ordinary grants.
- Role collections do nothing: nothing reconciles them, the collections an invitation or a sign-up link names are not
  given, and a grant a collection made can be revoked by hand.
- The members' portal, `/o/…`, the Portal API and its CORS answers are gone; members land on the Overview again.
  Organisations' own portals cannot list apps. Branding and portal settings stay in `tenant_portal`.
- **Sign-in methods** disappears from **My account**. Links stay in Keycloak and can still be managed on Keycloak's
  own account page; changes made meanwhile are recorded when the new build next reads them.
- The assistant's task forms are gone; conversations stay.

Upgrading again does not repeat the one-time change (`access_v2_at` is set): grants the previous build made in the
meantime are not listed on the review screen. An organisation the previous build created in the meantime has not had
the change, so it gets it then.

## Operator tokens, webhooks, sign-in events, mail and backups: migrations 0093 to 0096

This round adds operator tokens, destinations for the installation's own audit log, rotation of webhook signing
secrets, sign-ins in the audit log, limits on self-service organisations, more metrics and alerts, and rewrites the
backup script.

| Migration | What it does | Lock it takes |
|---|---|---|
| 0093 (two files) | The table `operator_token`; the audit log accepts the actor kind `operator-token` | A short exclusive lock on `audit_event` to replace the check; the second file then reads the whole log while writes go on |
| 0094 | `audit_sink.tenant_id` may be empty (the installation's destinations) | Short |
| 0095 | `webhook_endpoint.previous_secret` and `previous_secret_expires_at` | Short |
| 0096 | Triggers that hold new and changed names of organisations and workspaces to 120 characters | Short; nothing is read or rewritten |

An earlier build of 1.0 keeps working beside the new schema during a rolling upgrade, except that it is refused when it
writes a name longer than 120 characters.

1. Before the upgrade, check the mail server. maturad now applies `MATURA_SMTP_SECURITY` (chart `smtp.security`):
   outside development the default `starttls` sends nothing to a server that offers no STARTTLS, `tls` speaks TLS from
   the first byte, and `none` needs a server on a loopback address. The certificate and name are checked whenever TLS
   is used.
2. Upgrade maturad, then Matura's Keycloak image (it carries the event listener `matura-events`).
3. Bring the realm up to date, once. It adds the listener and the event `CODE_TO_TOKEN_ERROR`:

   ```sh
   python3 keycloak/update_realm.py --url <keycloak admin URL> --apply
   ```

   A realm that keeps no events needs [this command](kubernetes.md#sign-in-events-in-an-existing-realm) instead.
4. If you alert on maturad, review the [new alerts and thresholds](alerts.md).
5. If you take backups with `scripts/backup.sh`, read [backups](backup.md) again, and run `backup`, `restore-test`
   and a restore on a copy of your data. With the Compose stack, run it from a container of its own, not inside the
   database container.

**Rolling back** to an earlier build of 1.0 needs no restore. What changes: operator tokens are refused (give jobs
another sign-in first); the installation's audit destinations receive nothing; a webhook endpoint whose secret is being
rotated is signed with the new secret only, so its receiver must have it already; sign-ins are not recorded; and the
120-character rule stays in the database. Before you go back to the earlier Keycloak image, take `matura-events` out of
the realm's event listeners.

## Schema compatibility, reconcile and token lifetimes: migration 0097

| Migration | What it does | Lock it takes |
|---|---|---|
| 0097 | The table `schema_compat` ([above](#which-versions-can-serve-a-database)) | None on existing tables |

It breaks no earlier build of 1.0. What changes for you:

- **Access tokens that live longer than 10 minutes are refused** (401, naming the setting). The shipped realm issues
  5-minute tokens. Before upgrading, look at the realm's access token lifespan and at clients that override it
  (Keycloak: Realm settings, Tokens; a client's Advanced tab). Shorten them, or set `MATURA_MAX_TOKEN_LIFETIME`
  (chart `maturad.maxTokenLifetime`, at most 24h). Above 10 minutes an app must load or poll the revocation list:
  one fed by webhooks alone forgets a revocation after 15 minutes. A token without an `iat` claim is refused too (Keycloak always sets it).
- **A token issued within 5 seconds after a revocation is refused**, as one issued before it, to allow for Keycloak's
  clock being ahead of the database's. A person who signs in again in those seconds is asked once more.
- A start with `MATURA_MIGRATE_DATABASE_URL` set now checks the schema after migrating, as a start without it does.
- **New command** `maturad reconcile`, for [after a restore](backup.md#reconcile-after-a-restore).
- The internal token can be changed [without an outage](key-rotation.md#the-internal-token)
  (`MATURA_INTERNAL_TOKEN_PREVIOUS`). The Secret the chart makes gains an empty key `internalTokenPrevious`.
- The chart's pods get an annotation `checksum/refs`, so this upgrade restarts them once.
- Matura's Keycloak image counts sign-ins in its metrics. Upgrade it before you turn on
  `keycloak.metrics.serviceMonitor.enabled` ([alerts](alerts.md#keycloak)).
- Two new readiness controls, `install-token-lifetime` and `install-trusted-proxies`.

**Rolling back** to an earlier build of 1.0 needs no restore.

## Storage ready without the app: no migration

No SQL migration. A manifest that Matura stored before this release says nothing about `ready`. Matura cannot tell
whether such an app performs the handshake (registers, migrates, then calls `:ready`) or keeps nothing per organisation
and never calls it, so it first leaves the flow the app was registered with and waits for the app's own `:ready`.
**What happens to existing apps at the upgrade:** for an app whose stored manifest has Postgres in mode `shared` as its
only mode, `app` as its only manager and no `ready`, a binding that has waited in `requested` for the app for longer than
`MATURA_APP_READY_GRACE` (default `1h`) is marked `ready` by Matura, on the leading replica within seconds, with the
label "assumed ready: no confirmation from the app after 1h", the same events as any move to `ready`, and an audit entry
`binding.assumed-ready` (`placement.assumed-ready` for `main`) that names the rule `legacy-ready-grace`. A binding that
has waited longer than the period before the upgrade (as the bindings of an app that never confirmed have) is marked
at the first round after it. An app that registers and confirms within the period is not affected, and its later
`:ready` changes nothing. Until then the binding's `waiting` text says when Matura will assume it ready. An app that
says `"ready": "app"` is **never** marked: Matura waits for it as long as it takes. Deleting is not changed: Matura
never confirms an app's data deletion. To turn the assumption off, set `MATURA_APP_READY_GRACE=off` (or `0`; chart
`maturad.appReadyGrace: "off"`); a value from `10s` to `720h` sets the period. An app that does a real handshake and
could take longer than the period to register should say `"ready": "app"` before the upgrade (apply its manifest).

Applying a manifest (also the same file again) writes the default out, and ends the wait for it altogether:
`"ready": "auto"` for Postgres the app keeps in shared tables (only mode `shared`, only manager `app`), `app` elsewhere.
The apply's preview (`matura app apply --dry-run`, or the portal's **Update from manifest**) shows it as a change of
`tenancy.ready` (or `services[…].ready`). From that apply on, new bindings of such storage are born `ready`, and within
seconds (the reconcile pass runs every 5 seconds on the leading replica) the app's bindings still `requested` become
`ready`, without the grace period; organisations whose tile said "setting up" for that reason can open the app.

Before applying, check each app: one that seeds an organisation when it sees `requested`, or waits for its own `:ready`
before letting members in, writes `"ready": "app"` in its manifest. To list the apps whose next apply would change, read
`GET /admin/v1/apps/{slug}` and look for a Postgres service with mode `shared`, manager `app` and no `ready`. During a
rolling upgrade an older replica may still make a binding `requested`; the new one corrects it once the manifest says
`auto`. Check `GET /v1/tenants/{tid}/bindings`: `state` is `ready` and `location_label` "kept by the app". An app that
integrates nothing never calls `:deleted` either: each deleted organisation's binding stays `retiring` until an operator
confirms that the data is gone. Rolling back leaves such
bindings `ready`, which an older maturad accepts. The new alert `MaturaAppBindingWaiting` fires when an app-managed
binding has waited more than an hour for its app ([alerts](alerts.md#maturaappbindingwaiting)).

## Lists in pages, problem types, jobs and erasure: migrations 0098 and 0099

| Migration | What it does | Lock it takes |
|---|---|---|
| 0098 | The table `job`: imports and rewraps run in the background | None on existing tables |
| 0099 | `audit_redaction.value_hashes`; an index on `scim_user (user_id)`; deletes the SCIM records of people erased before it, keeping hashes of their userName, externalId, addresses and names | Builds the index, which holds writes to `scim_user` until it commits; on a very large directory create it beforehand with `CREATE INDEX CONCURRENTLY scim_user_user ON scim_user (user_id)` |

Neither breaks an earlier build of 1.0, which keeps working beside them during a rolling upgrade. **Update the SDKs of
your apps first, then maturad**: two of the changes below are read differently by SDKs from before them.

- **Lists of `/v1` come a page at a time.** `GET /v1/tenants`, `…/members`, `…/grants`, `…/invitations`,
  `…/workspaces`, `…/agents`, `…/signup-links`, `…/support-access`, `…/access-reviews`,
  `…/role-collections/{id}/assignments` and now `…/exports` answer 100 items unless asked for more (`limit`, at most
  1,000) and `next_cursor` when they left items out; pass it back as `cursor` for the next page. `…/exports` stopped
  at the 50 newest without a sign before. A script that reads one of them must follow `next_cursor`.
- **Snapshots in pages.** An app's `GET /v1/apps/{app}/snapshot` without `limit` answers 422 `too-many-rows` above
  5,000 rows instead of one very large answer. The SDKs of this release read snapshots in pages; an app on an earlier
  SDK fails its catch-up once a tenant or the index grows past 5,000 rows. Update the SDKs before that.
- **Problem types are URNs.** Every error's `type` is now `urn:matura:problem:<name>` (it was
  `https://matura.dev/problems/<name>`, on a domain Matura does not hold); the names are unchanged and listed in the
  `ProblemType` schema of `api/openapi.yaml`. The SDKs of this release, and the portal, read both forms. An app on an
  earlier SDK still sees the status code, but its error's `problem` becomes the whole URN, so a test such as
  `problem == "tenant-suspended"` no longer matches, and the SDKs' tenant routers then treat a suspended
  organisation like an unreachable one. Code of your own that takes the last `/` segment of `type` must take the text
  after the last `:` as well. The problem documents your app's own SDK middleware writes for a refused tenant use the
  URN too.
- **`If-Match` on workspaces, members and app roles.** `PATCH` of `…/workspaces/{wid}`, `…/members/{uid}` and
  `/admin/v1/apps/{slug}/roles/{name}` now honours `If-Match` (412 `version-mismatch` when the version changed) and
  answers an `ETag`. Before, the header was ignored there: a client that sends a stale version now gets 412.
- **`PATCH /v1/tenants/{tid}` changes `status` or `assistant` alone.** Sent together with other fields they answer
  422 `invalid`; before, the request could commit the fields and then fail on the status. Send them as separate
  requests (or use `:suspend` and `:resume`).
- **Keycloak's refusals reach operators only.** A 502 `keycloak-error` shows a tenant's admins that the identity
  service refused, without its message; operators and maturad's log still have the message.
- **Imports and rewraps as jobs.** `POST /admin/v1/users:import` and `POST /admin/v1/keys:rewrap` sent with
  `Prefer: respond-async` answer 202 with a job, which one replica runs (`GET /admin/v1/jobs/{id}`; kept a day after
  it ends). Without the header both answer as before. `matura import` of this release asks for jobs and follows them,
  and still works against an earlier maturad; `--timeout` now bounds each batch, its wait included (default 30
  minutes). A new background loop `jobs` reports in the [metrics](alerts.md).
- **Erasure removes what directories provisioned.** Erasing a person now deletes their SCIM records (userName,
  externalId, addresses, names, enterprise attributes) and group memberships in every organisation, and the audit log
  shows their pseudonym for those values too. 0099 does the same for people erased before it. The directory may
  provision the person again afterwards, as a new account once the old one is deleted in Keycloak. A person an
  earlier replica erases during the rolling upgrade keeps their records; once every replica runs this build, run
  these statements once (as the database owner):

  ```sql
  BEGIN;
  SELECT set_config('matura.scope', 'operator', true);
  DELETE FROM scim_managed_grant m USING app_user u WHERE u.id = m.user_id AND u.status = 'deleted';
  DELETE FROM scim_user s USING app_user u WHERE u.id = s.user_id AND u.status = 'deleted';
  COMMIT;
  ```

**Rolling back** to an earlier build of 1.0 needs no restore. It answers imports and rewraps in the request and never
runs a job still queued (start it again without `Prefer`); it answers the earlier problem types, which the SDKs of this
release still read; and its audit log shows erased people's userName and externalId again, as before (their records
stay deleted).

## The data lifecycle: migration 0100

| Migration | What it does | Lock it takes |
|---|---|---|
| 0100 | Three new tables: `app_data_login` (the read-only logins operators register for apps' own databases, passwords sealed under the installation's key), `app_data_map_approval` and `data_run` (plans, checks, claims and operators' vouches with their reports). Row-level security is on and forced: the first two are operators' only, and an organisation reads its own runs and writes none | None on existing tables |

An earlier build of 1.0 never names these tables and keeps working beside them. During a rolling upgrade, one replica
that is not new yet finishes an app-managed binding the moment the app calls `:deleted`, unchecked, as before; the new
one holds it while the count disagrees. Nothing changes for an app with no data map or no registered check login.

- **Nothing to do** unless you want Matura to count. To start: the app declares a `data` block
  ([data map guide](data-map.md)); you create a read-only role for it with `matura data grants` and register and test
  it ([operators' guide](../user-guide/operators.md#how-to-register-the-login-matura-counts-with)). maturad must be
  able to reach the app's database: on Compose or Kubernetes the database container or service may need to join
  maturad's network, or a network policy to allow it. Only the provisioner's leading replica and the connection test
  connect, and only with a registered login; link-local and cloud metadata addresses are refused.
- **Key rotation covers the passwords.** `POST /admin/v1/keys:rewrap` rewraps `app_data_login.secret` with the
  other sealed secrets, so a previous key can be removed.
- **New operator token scopes**, `data:read`, `data:write` and `data-logins:write` (registering, testing and removing a
  check login). Approving a map, overriding a hold, a login that can delete, and removing the check login while
  organisations' deletions depend on it are a person's: tokens are refused.
- **A new metric and alert**: `matura_app_data_held` and `matura_app_data_held_oldest_seconds`, and
  `MaturaAppDataHeld` (threshold `appDataHeldSeconds`, 3600; [alerts](alerts.md#maturaappdataheld)).
- **Data kept**: runs are deleted 90 days after they end, except the evidence of a deletion (a run that ended it, and the
  latest claim, vouch and check of each binding), which stays with the binding. A report holds table names, counts,
  times and codes, no row and no host.

**Rolling back** to an earlier build of 1.0 needs no restore: it ignores the tables, a held binding stays `retiring`
(its `error` begins `data held`), and the app's next `:deleted` call, or an operator's `:data-deleted`, finishes it
without a count. Bindings the app already claimed (`retiring`, with `data_deleted_at` set) are not picked up by the
older build: they finish only when the app calls `:deleted` again or an operator confirms. List them before rolling
back (`GET /admin/v1/data-runs?held=true`, and the **Deletions** page).

## What was in force when a deletion began, and the review's fixes: migration 0101

| Migration | What it does | Lock it takes |
|---|---|---|
| 0101 | Two nullable columns on `binding`: `data_map_hash` and `data_check_login`, what was in force when an app-managed binding retired | A brief `ACCESS EXCLUSIVE` lock on `binding` to add the columns (no rewrite) |

An earlier build of 1.0 never names the columns and keeps working beside them; during a rolling upgrade it finishes an
app's claim unchecked, as before. A deletion that began before the upgrade has nothing recorded and is weighed as before
(checked while a map and a check login exist).

What changes for you (ADR 0012 §18, the review of 2 December 2026):

- **A count finishes a deletion only against a map you approved.** Approve each app's map once (**Approve this map**,
  or `matura data approve`); until then a deletion whose count found nothing left is held as `unapproved`.
- **Only a tested check login is used.** Test each registered login once after the upgrade (**Test login**, or
  `matura data login test`); an untested one holds deletions ("has not been tested") and gets no isolation check.
- **Each count shows, table by table, that the login sees the rows.** A table under row-level security where no row of
  this organisation (now, or in the count before the deletion) and no row of another live organisation is seen gives
  `unproven`. Expect holds for tables that no organisation uses yet; the report names them.
- **Kit runs** need a token of the scope `app-conformance:<app slug>`; tokens with `evidence:write` record restore
  tests only. Make one token per app for the conformance kit's CI. A run is recorded only for the manifest Matura holds
  and within 6 hours of the run, and customers see "Verified by probes (reported)". Runs recorded by an earlier build
  of this release count for nothing until the kit runs again.
- **The isolation check** passes only when every table the map says the database protects is shown, and compares the
  runtime role's reading policies with the check login's. A service that passed before may now be `unproven`: give the
  protected tables rows of two organisations, or name policies for `PUBLIC` or a shared role.
- **New settings** `MATURA_DATA_CHECK_BUDGET` (10s to 30m, default 1m; chart `maturad.dataCheckBudget`) and
  `MATURA_ISOLATION_CHECK_BUDGET` (10s to 30m, default 2m; chart `maturad.isolationCheckBudget`).
  `MATURA_ISOLATION_CHECK_EVERY` now accepts at most `648h`: a larger value stops maturad from starting.
- **The check login's routes** need `data-logins:write` (no longer `service-instances:write`); its test runs at most
  once every 30 seconds per login.

**Rolling back** to the build before needs no restore: it ignores the two columns.

## Launch with the organisation chosen: migration 0102

| Migration | What it does | Lock it takes |
|---|---|---|
| 0102 | Three new tables, maturad's own under row-level security: `launch_choice` (the organisation a person launched an app in, per sign-in session and app, kept 12 hours), `launch_ticket` (launch tickets already used) and `launch_key` (the keys tickets are signed with, sealed under the installation's key) | None on existing tables |

The portal's app tiles now open maturad's `/v1/launch` first, which records the organisation for the person's sign-in
and sends the browser on to the app's launch address. Keycloak's organisation chooser then opens the app in that
organisation without its page, also for an app that sends no `matura_tenant`
([contract §2.4](../spec/03-app-integration-contract.md#24-choosing-and-switching-the-tenant)).

1. Upgrade maturad, then **Matura's Keycloak image** (its chooser sends the sign-in session and reads the recorded
   organisation). The order does not matter: maturad with the old image, or the new image with an older maturad,
   behaves as before (the chooser asks as it did).
2. Nothing to configure: the first replica that lists apps makes the signing key, and keys are replaced every 30 days.
   The keys are sealed like the other secrets and rewrapped with them when the key-encryption key changes.
3. For standard OIDC apps (`integration.profile: oidc`), point `launch.url` at the app's "start sign-in" address
   (such as `/oauth2/authorization/matura`) so that an app already signed in to another organisation switches;
   applying a manifest warns when it is a bare home page.

**Rolling back** to the build before needs no restore: it ignores the three tables, and its tiles open the apps'
own addresses again.

## Matura deletes by the data map: migration 0103

A service whose data map says `delete.by: matura` is no longer waited for: once an organisation is `deleting`, the
provisioner deletes its rows in the app's database itself, by the approved map, in turns of 30 seconds, and finishes the
binding only after a count of zero ([data map guide](data-map.md), section 15). Nothing changes for a map that says
`app` or `agent`, or for an app with no map.

| Migration | What it does | Cost |
|---|---|---|
| 0103 | Two nullable columns on `binding`: `data_delete_by` (who deletes, as the map said when the organisation's deletion began) and `data_held_at` (since when a deletion by Matura is held). Bindings that are `retiring` get `data_delete_by` from the manifest as it is at the upgrade | One update of the retiring bindings |

An earlier build never names the columns and keeps working beside them. From here on a manifest that changes
`delete.by` applies to organisations whose deletion begins afterwards, not to deletions under way.

- **Before you upgrade, look for such maps.** A manifest that already says `matura` (it was stored and did nothing
  until now) starts deleting at the first round after the upgrade, for every organisation that is already `deleting`,
  as soon as its map is approved and, for storage the app manages, a delete login is registered and tested. Until then
  those bindings are held with a line that says what is missing. `GET /admin/v1/apps/{app}/data` shows `delete_by` per
  service.
- **During a rolling upgrade**, an older replica that leads the provisioner never deletes: it waits for the app's
  `:deleted`, as before. An older replica that answers the app takes its `:deleted` as before (an app-managed binding is
  then finished on the app's word, without a delete run). A shared binding is dropped by a new replica only after
  Matura's deletion or an operator's word.
- **The held list** (`GET /admin/v1/data-runs?held=true`, **Deletions**) now also shows deletion turns that stopped, and
  `matura_app_data_held` counts held shared bindings too.
- **An operator's word** for a service Matura deletes itself now needs the override and a reason while Matura's
  latest turn did not end `deleted`.
- **Rolling back** needs nothing: an earlier build ignores the delete runs and the two columns. A binding Matura was deleting stays
  `retiring` until the app's `:deleted` or an operator's word; rows Matura deleted stay deleted.

## The export login: migration 0104

| Migration | What it does | Lock it takes |
|---|---|---|
| 0104 | The list of purposes a registered data login may have grows by `export` (a constraint is dropped and made again on `app_data_login`, a small table) | A brief lock on `app_data_login` |

Matura can now export an organisation's rows of an app's own database (`matura data export`, and
`POST /v1/tenants/{tid}/apps/{app}/data-export`). Nothing changes until an operator registers an export login for a
service ([guide](data-map.md#17-exporting-an-organisations-data)). A maturad from before the migration never writes
the new purpose and works beside it. **Rolling back** to the build before needs no restore, but delete the export logins
first: the older build does not know the purpose and would show them as a login it cannot use.

## The isolation check (no migration)

Maturad of this release checks every app service that has a data map **and** a registered check login: once a day, at
once when the map changes, and when you ask (`matura data isolation --app NAME --run`). The check reads the app's
database with the login you already registered and writes nothing; the first one for each service runs within seconds
of the leading replica starting. An installation with no registered check login sees nothing new. Beside the older
build of 1.0 nothing breaks: it never queues or runs these checks, and their `data_run` rows (kind `isolation`) are ignored.

- **Nothing to do** to opt in beyond what the data map guide already asks. For a useful answer the map should name the
  app's `runtime_role` and, where the database protects tables, `protection: rls`; run `matura data grants --from-database`
  again and give the check login what it prints (it now also reads the foreign-key columns of tables that carry their
  own organisation column).
- **A new readiness control**, `install-app-isolation` (not applicable until a service has map and login), also on the
  trust page. After the upgrade it fails until each checked service has a passing check; a service that cannot show the
  separation (`unproven`) fails it too. Expect to look at it in the first days.
- **Two alerts** and seven metrics ([alerts](alerts.md#maturaisolationcheckfailing)). If you set a longer period than
  a day, raise `isolationCheckStaleSeconds` to three times it.
- **New setting** `MATURA_ISOLATION_CHECK_EVERY` (`off`, or 1h to 648h; default 24h; chart `maturad.isolationCheckEvery`).
  `off` turns off only the scheduled checks.
- **Data kept**: isolation runs are kept 400 days, and the latest of each service for good; a report holds table names,
  counts and codes, no row and no organisation's id. The audit log gets one `app.isolation_checked` entry per check.

## Erasing a person inside apps: migration 0105

| Migration | What it does | Lock it takes |
|---|---|---|
| 0105 | Two nullable columns on `data_run` (`subject_id`, the erased person; `next_attempt_at`, when an erase run's next turn is due) and two partial indexes | A brief lock on `data_run` while the indexes are built (the table holds runs, not app data) |

After the upgrade, erasing a person (`DELETE /v1/me`, an operator's **Delete**, a directory's delete) also erases
their rows in apps whose data map marks person columns (`person`), one organisation at a time
([data map guide §18](data-map.md#18-erasing-a-person-inside-your-app)). Maps without `person` marks change nothing.

- **Before you upgrade**, look at the maps of your apps (`GET /admin/v1/apps/{app}/data`): a `person` mark that was
  stored and did nothing now deletes or clears rows when a person is erased, for `delete.by: matura` (with the delete
  login, which now also needs `UPDATE` on the columns to clear: run `matura data grants --purpose delete
  --from-database` again) and `agent` (upgrade the agent too). A map that marks `erase: delete` on a `shared` table is
  refused when it is next applied: shared rows are only cleared. While such a map is still the stored one, an
  erasure by it changes nothing and is held with `error.code: map-invalid` (tried again after an hour, doubling to a
  day): correct the manifest, apply it and approve the map.
- **During a rolling upgrade** an older maturad never takes an erase run, and the agent of this release goes on when
  an older maturad answers 404 to its listing. An older leader's sweep of stale runs can close an erase run that was
  interrupted in the middle of a turn as failed. Nothing is lost: the first maturad of this release that leads the
  provisioner queues such a run again (it shows as held until its next turn), and an erase run is never pruned.
  `GET /admin/v1/data-runs?kind=erase&state=failed` is empty once the upgrade is complete.
- **Rolling back** needs no restore: the older build never names the columns, and queued erase runs wait until the
  newer build is back.

## Limits on invitations, and mail that is sent once: migration 0106

| Migration | What it does | Lock it takes |
|---|---|---|
| 0106 | Two columns on `tenant` (`invitations_sent`, `invitations_day`), three nullable columns on `email_outbox` (`handed_over_at`, `invitation_id`, `invitation_send`) and an index on the messages not sent yet | A brief lock on both tables; no table is rewritten |

- **Before you upgrade**, decide whether the default limits fit: 200 invitations a day per organisation, 50 without a
  verified email domain, 500 open at once. Raise them with
  [settings or a plan](kubernetes.md#outgoing-email) if organisations of yours invite more people in a day.
- Where very many messages wait in `email_outbox`, create the index beforehand:
  `CREATE INDEX CONCURRENTLY email_outbox_tenant_due ON email_outbox (tenant_id, id) WHERE state = 'pending';`
- **During a rolling upgrade** an older maturad ignores the columns: it counts no invitations, and while it leads the
  mailer it sends as it did before.
- **Rolling back** needs no restore.

## The conformance kit's evidence: migration 0107

| Migration | What it does | Lock it takes |
|---|---|---|
| 0107 | A partial index on `audit_event` that holds the conformance kit's results only, for the isolation levels | Writes to `audit_event`, so every audited change, wait for the whole build. Reads the whole log |

On a large log, create the index beforehand as for [0061](#before-the-upgrade-the-audit-indexes-of-0061), as the owner role
and outside a transaction, and look for invalid indexes with the query given there:

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_event_evidence ON audit_event ((data #>> '{details,app}'), seq DESC)
    WHERE tenant_id IS NULL AND action = 'evidence.app-conformance';
```

How long either takes on a large installation has not been measured. An older maturad works beside the index, and rolling
back needs no restore.

**Apps shown as "Verified by probes (reported)" fall back until the kit has run again.** A kit run now counts only when it
was made with kit 1.3.0 or later and asked for another organisation's records of every kind by id. Each such app is shown
as *Door only* after the upgrade (or keeps *Database-enforced* or *Separate storage* where that holds), to its customers
too. To keep the gap short, before you upgrade add a `read` endpoint to every entry of the app's `conformance.resources`;
after it, run the new kit with `--report-to`. The app's page says what is missing
([the steps](isolation-levels.md#when-a-kit-run-is-incomplete)). Upgrade maturad before the kit: an older maturad refuses
the new kit's record.

## Lookup indexes and audit retention: migrations 0108 and 0109

| Migration | What it does | Lock it takes |
|---|---|---|
| 0108 | Twelve indexes: a person's events and grants in every organisation, the grants of a role, accounts by address, access reviews, assistant use, SCIM lists, and small partial ones for background rounds and metrics | Writes to each of the tables wait from its index's build until the migration commits: `audit_event` (so every audited change), `role_grant`, `role_collection_grant`, `app_user` and the rest. Reads all of them |
| 0109 | The two functions that delete audit events past their retention find them from the oldest one onwards | None |

An earlier build of 1.0 keeps working beside both, and rolling back needs no restore.

On a large installation, create the indexes on the largest tables beforehand, as for
[0061](#before-the-upgrade-the-audit-indexes-of-0061): as the owner role, outside a transaction, one at a time, and look
for invalid ones afterwards.

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_event_actor_all ON audit_event (actor_id, id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS role_grant_subject_all ON role_grant (subject_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS role_grant_role ON role_grant (app_id, role);
CREATE INDEX CONCURRENTLY IF NOT EXISTS role_collection_grant_grant ON role_collection_grant (grant_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS app_user_email_lower ON app_user (lower(email));
```

The others can be created the same way, with the statements in `0108_lookup_indexes.sql`. The build has not been timed on
a large installation.

`matura_database_up` now says only whether the database answers. If you use alert rules of your own, add one on
`matura_metrics_query_ok` == 0, as the chart's `MaturaQueueMetricsMissing` does.

## The Keycloak image checks its settings (no migration)

Matura's Keycloak image of this release refuses to start where it would have started before. The chart outside
`env=development` meets every rule unless its `publicURL` has a path; look at your own manifests, and at a chart with
`env=development`:

| Rule | What to do |
|---|---|
| `start` and `start-dev` need `MATURA_INTERNAL_TOKEN` of at least 32 characters | Set the token maturad has |
| With `--import-realm`, `MATURA_PUBLIC_URL` is `https://` and a host, with a port if need be. Slashes at the end are dropped; a path, a query or `http://` is refused | Correct it. `http://` is allowed in a development installation |
| With `--import-realm`, mail to a server that is not on a loopback address needs `MATURA_KEYCLOAK_SMTP_STARTTLS` or `MATURA_KEYCLOAK_SMTP_SSL`. STARTTLS is the default now | Set one of them. Mail without TLS is allowed in a development installation |

A development installation is one that runs `start-dev`, has `MATURA_ENV=development` in Keycloak's environment, or
whose `KC_HOSTNAME` starts with `http://`. The chart passes its `env` to Keycloak.

Upgrade maturad first, then the Keycloak image. In the other order nothing is lost: the new listener sends an older
maturad one sign-in event at a time.

Keycloak imports a realm once, so an existing realm changes in two steps (the chart takes the first):

1. **`admin-cli`.** Run `keycloak/update_realm.py --apply` ([how](kubernetes.md#updating-an-existing-realm)); it switches
   off the password grant of that client in Matura's realm. A script of yours that signs in to this realm with
   `admin-cli` needs [a client of its own](kubernetes.md#scripts-and-ci) first. The master realm, and so Keycloak's own
   administration, is not touched.
2. **Mail.** Look at Realm settings → Email in the admin console: a realm imported without the chart has STARTTLS off
   unless you set it. Turn it on there, or run [the command](kubernetes.md#mail-settings-of-an-existing-realm).

**Rolling back** needs no restore.

## Consent per app, a complete clean-up and webhook health: migration 0110

| Migration | What it does | Lock it takes |
|---|---|---|
| 0110 | A nullable column on `agent_consent` (`app_permissions`) and an index on deleted agents whose client is still in Keycloak | A brief lock on both tables; no table is rewritten |

- **Consents given before** keep applying as they were given: one list, the same in every app. Nobody has to approve an
  agent again; people who want to allow something in one app only open the consent screen once more.
- **During a rolling upgrade** an older maturad reads a consent given app by app as one that allows nothing, so the
  agent's tokens for that person carry no permissions there until the upgrade is complete. After **rolling back** the
  same holds until the person approves the agent again.
- **Organisations deleted earlier are cleaned up** by the purger within an hour: their agents become deleted and the
  agents' clients are removed from Keycloak, 100 a minute; their sign-up links and audit destinations are deleted. This
  cannot be undone by rolling back.
- **Webhook endpoints show as failing after five minutes** without a delivery, not after a day: expect
  `MaturaWebhooksFailing` and the readiness control `install-webhooks` to report broken receivers sooner. An event that
  a receiver answers with 400, 404, 410 or 422 is skipped after one hour; it stays in the change feed.
  `MATURA_WEBHOOK_GIVE_UP` (default `24h`) sets the time for every other failure.
- **The test call of a webhook** now reaches public addresses only. For receivers at private addresses add them to
  `MATURA_OUTBOUND_ALLOW` if you use the test; deliveries do not need it.
- Where very many agents were deleted, create the index beforehand: `CREATE INDEX CONCURRENTLY agent_client_left ON
  agent (tenant_id) WHERE status = 'deleted' AND client_uuid <> '';`

## The provisioner's work: migration 0111

| Migration | What it does | Lock it takes |
|---|---|---|
| 0111 | Three partial indexes on `binding`: storage that waits for its app, storage to make, storage to drop | Writes to `binding` wait until the migration commits; it reads the table three times |

An earlier build of 1.0 keeps working beside it, and rolling back needs no restore. With very many bindings, create the
indexes beforehand, as for [0061](#before-the-upgrade-the-audit-indexes-of-0061):

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS binding_requested_app ON binding (updated_at, id)
    WHERE state = 'requested' AND manager = 'app';
CREATE INDEX CONCURRENTLY IF NOT EXISTS binding_provision_due ON binding (next_attempt_at, id)
    WHERE manager = 'platform' AND state IN ('requested', 'failed');
CREATE INDEX CONCURRENTLY IF NOT EXISTS binding_retiring_due ON binding (next_attempt_at, id)
    WHERE manager = 'platform' AND state = 'retiring' AND data_deleted_at IS NOT NULL;
```

- **The provisioner may hold two connections to a registered server at once** where it held one: organisations' logins
  are changed beside its other work.
- **`matura data agent` refuses a database login that is a superuser or has `BYPASSRLS`.** Check the role in its
  `DATABASE_URL` before you update it ([the login](data-agent.md#3-the-login-the-agent-needs)).

## Access reviews in steps: migration 0112

| Migration | What it does | Lock it takes |
|---|---|---|
| 0112 | The states an access review may have grow by `completing` (a constraint is dropped and made again on `access_review`), and an index for reviews in that state, empty at first | A brief lock on `access_review`, a small table |
| 0112 (`_validate`) | Checks the constraint against the reviews there are | None that stops reads or writes |

- **Scripts that complete access reviews**: a review with more than 500 grants now answers 202 with
  `status: completing` instead of 200, and is `completed` some minutes later. A review with more than 1,000 items is
  answered with `items` empty and `items_truncated: true`; read `GET …/access-reviews/{id}/items` in pages.
- **During a rolling upgrade** an older maturad never writes the new state and refuses to decide, complete or cancel a
  review in it. If the older one still leads the background work, the review waits for the new one.
- **Before rolling back**, let reviews that are being applied finish:
  `SET matura.scope = 'operator'; SELECT count(*) FROM access_review WHERE status = 'completing';` must be 0. An older
  maturad leaves such a review as it is, partly applied, until you upgrade again. Nothing else needs a restore.

## Stopping the assistant's answers: migration 0113

| Migration | What it does | Lock it takes |
|---|---|---|
| 0113 | A column on `assistant_turn_lease` (`stop_requested`, false) | A brief lock on `assistant_turn_lease`, one row per running answer; no table is rewritten |

An earlier build of 1.0 keeps working beside it; an answer that it writes runs to its end when it is stopped. Rolling
back needs no restore.

## Invitations by address, and whole-installation reads: migration 0114

| Migration | What it does | Lock it takes |
|---|---|---|
| 0114 (`_lookup`) | A nullable column on `invitation` (`email_lower`, the address in lower case) and a trigger that keeps it | A brief lock on `invitation`; no table is rewritten |
| 0114 (`_lookup_fill`) | Fills the column for the invitations there are | None on the table. A change to an existing invitation (accepting, resending, withdrawing) waits until it commits: 7 s for 300,000 invitations on a test machine |
| 0114 (`_lookup_index`) | Two indexes on `invitation`: by address and by who accepted | Writes to `invitation` wait while they are built: 0.4 s for 300,000 |
| 0114 (`_permission_sweep`) | Two nullable columns on `fga_state` (`sweep_due`, `swept_at`) | A brief lock on `fga_state`, one row |

An earlier build of 1.0 keeps working beside them: the trigger fills the column for it, and it ignores the rest. Rolling
back needs no restore.

On an installation with very many invitations, do the work beforehand, as the owner role. Run the statements of
`0114_invitation_lookup.sql`; then fill the column in steps, repeating the `UPDATE` until it changes no row:

```sql
SET matura.scope = 'operator';  -- the table's policies apply to the owner too
UPDATE invitation SET email_lower = lower(email)
    WHERE id IN (SELECT id FROM invitation WHERE email_lower IS NULL LIMIT 10000);
```

and build the indexes, outside a transaction and one at a time, as for
[0061](#before-the-upgrade-the-audit-indexes-of-0061) (look for invalid ones afterwards):

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS invitation_email_lower ON invitation (email_lower);
CREATE INDEX CONCURRENTLY IF NOT EXISTS invitation_accepted_by ON invitation (accepted_by) WHERE accepted_by IS NOT NULL;
```

The migration then finds everything there and does nothing.

## Mail by address, usage billed once: migrations 0115 and 0116

| Migration | What it does | Lock it takes |
|---|---|---|
| 0115 (`_lookup`, `_fill`, `_index`) | `email_outbox.to_lower`, a trigger that keeps it, and an index | Mail waits while the column is filled (2 s for 300,000 messages on a test machine) and the index built (0.2 s) |
| 0116 | Nullable columns on `usage_event` and `billing_export` | Brief; no table is rewritten |

An earlier build of 1.0 keeps working beside them, and rolling back needs no restore. With very much mail, do 0115
beforehand as for [0114](#invitations-by-address-and-whole-installation-reads-migration-0114).

- **A new billing provider is not sent the usage reported before its first round**, also when you first switch billing
  on: [rewind the export](billing.md#bill-usage-from-before) for that.
- **Do not change the provider or rewind while an earlier version runs**: it does not mark what it sends.
- **With Stripe and event ids over 50 characters**, stop the earlier replicas before the new ones start, for less than a
  day: such ids get another form, and versions taking turns could bill an unfinished batch twice.

## Outside MCP clients (migration 0120)

One new table, `outside_consent`, and a column with a constant default on `security_policy` (`outside_clients`, `off`). It
breaks nothing, and an older maturad works on the new schema. Nothing is let in after the upgrade: an operator names hosts,
and each organisation's owner turns it on ([guide](mcp-clients.md)).

Matura's Keycloak image is now built with Keycloak's feature `cimd`. In a realm that names no hosts it changes nothing, its
metadata included. If you set `KC_FEATURES` or `--features` yourself, add `cimd` to use outside clients.

## API keys: migration 0117

One new table, `api_key`, and two columns with constant defaults on `security_policy` (`api_keys`, `api_key_max_days`).
The lock is brief. An earlier build of 1.0 keeps working beside them, and rolling back needs no restore; while it serves,
API keys are not verified (apps answer 503).

**[API keys](api-keys.md) are allowed in every organisation after the upgrade**, for 365 days at most. An owner or admin
who wants none turns them off under **Settings → Security policy**. Apps take keys only once they are set up for it.

## Approvals: migration 0118

One new table of maturad's own, `approval`, with its index. Nothing existing is changed or locked for long, an earlier
build of 1.0 keeps working beside it, and rolling back needs no restore: what waits for an answer then runs out unanswered.

## What an agent did: migration 0119

A nullable column on `agent` (`last_token_at`), one with a constant default on `agent_oversight` (`at_matura`) and an
index there. The locks are brief: both tables are small. An earlier build of 1.0 keeps working beside them, and rolling back
needs no restore. "Last token" is empty until an agent gets its next token. Expect one more audit event,
`agent.token_refused`.

## Roles from groups at sign-in: migration 0121

One new, empty table, `sso_group_member`. Nothing existing is changed or locked for long, and an earlier build of 1.0 keeps
working beside it: while it serves, roles from sign-in groups are neither given nor taken away. Rolling back needs no
restore; the roles given so far stay until someone takes them away. Connections take no groups until an owner names the
claim, and need the new Keycloak image for it: with an earlier one, sign-ins work and no groups arrive. The realm needs no
update.

## From a pre-1.0 build to 1.0

This upgrade needs a short outage. Do **not** do it as a rolling upgrade: secrets that 1.0 writes cannot be opened by a
pre-1.0 `maturad`, and Keycloak 26.8 cannot run beside 26.4.

1. Prepare what the new chart requires (each is in the changelog):
   - `publicURL` and `keycloak.hostname` as https URLs that are not localhost;
   - `kek`, `internalToken` and `keycloakClientSecret` in your Secret or values;
   - `ingress.tls` for both hosts when the ingress is on;
   - `networkPolicy.metricsFrom` if Prometheus is not in the `monitoring` namespace;
   - the new ports (maturad 6001, Keycloak 6002, OpenFGA 6004, metrics 6006) in anything outside the chart that
     points at the old ones;
   - a runtime database role that is not a superuser, has no `BYPASSRLS` and does not own the tables;
   - a control-plane database on PostgreSQL 15 or newer;
   - Kubernetes 1.30 or newer, or `maturad.preStopSeconds=0` with a longer `maturad.shutdownDelay`;
   - operator jobs moved off client service accounts, or `MATURA_OPERATOR_SERVICE_ACCOUNTS=on`
     ([above](#upgrade));
   - apps on SDKs that ask again for a refused password (rotation starts by default), or
     `MATURA_POSTGRES_PASSWORD_ROTATION=off`;
   - with your own Keycloak, a [route to the internal API](kubernetes.md#drop-in-mode-your-own-keycloak) for its
     `MATURA_URL` (port 6007, no longer the public URL).
2. Back up all three databases.
3. Stop maturad and Keycloak: `kubectl scale deploy/<release>-matura deploy/<release>-matura-keycloak --replicas=0`.
   Delete a `HorizontalPodAutoscaler` first if autoscaling is on.
4. `helm upgrade` as above. Check the replica counts afterwards.
5. Apply the by-hand realm changes: [rotate the old `matura-admin` secret](kubernetes.md#rotate-the-old-matura-admin-secret),
   the [Keycloak 26.8 steps](kubernetes.md#upgrading-keycloak-from-264-to-268), delete the demo client and unused
   providers ([Kubernetes guide](kubernetes.md#install)), and update the `matura-console` redirect URIs if your
   addresses or ports changed, and register the
   [organisation chooser](kubernetes.md#adding-the-organisation-chooser-to-an-existing-realm).
6. Check the result.

Expected after this upgrade: a retry that reuses an `Idempotency-Key` from before the upgrade on a request that had
answered answers 409 (`idempotency-not-replayable`), because migration 0026 drops every stored response.

## Roll back

Decide by what you are returning to.

### To a release that can use the newer schema

Allowed when no migration applied since that release is marked as breaking older versions. A version with migration
0097 or later enforces this itself: after the rollback it refuses to start (`this version of maturad is too old for
the database`) when `schema_compat` names a file it does not have. A version from before 0097 does not look: go back to
it only when the sections on this page for the migrations since say that it keeps working.

```sh
helm rollback <release> <revision>
```

`helm rollback` runs no migration Job, so nothing asks, and leaves the schema as it is. It also restores what the chart itself made for
that revision, **including a Secret built from `secrets.*` values**. If you changed a key or secret after that
revision, the rollback brings the old value back: see [key rotation](key-rotation.md) first.

### To a pre-1.0 build: restore the backup

A pre-1.0 `maturad` starts on a 1.0 database and answers simple requests, which looks like success. It cannot open
secrets that 1.0 wrote: in the rehearsal of 2026-11-26 (schema at 0029) the webhook relay logged `relay round failed` with
`not a secret sealed by this version of maturad` and delivered nothing, and a webhook test answered 500. Restore
instead. Everything written since the backup is lost.

1. Stop maturad, Keycloak and OpenFGA.
2. Recreate the databases and restore each from the pre-upgrade backup ([backups](backup.md#restore), the full
   permission sync of step 5 included when the old version uses OpenFGA). A pre-1.0
   `maturad migrate` leaves the audit log's purge function open to every database role after a restore: run
   `REVOKE ALL ON FUNCTION matura_audit_purge(uuid) FROM PUBLIC;` on the `matura` database as its owner.
3. Start the old versions of all three. Their database schemas must match what they run.
4. Verify as above. Tell app owners: their apps may hold changes that Matura no longer has. They should rebuild their
   contract tables from a snapshot.

A Keycloak that has upgraded its database cannot be downgraded without restoring that database.
