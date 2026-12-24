# Backing up Matura

Matura keeps its state in three PostgreSQL databases: the control plane (`matura`), Keycloak (`keycloak`) and, when
fine-grained permissions are on, OpenFGA (`openfga`: the permission tuples apps wrote exist nowhere else). Apps keep
their own data; back those up as well, and note that an app restored to an older point catches up from Matura's
change feed on its next sync (contract §6).

That includes the databases and schemas Matura created for tenants on registered database servers
(technical specification §7) and the users and data on registered Valkey instances (with their ACL file):
`scripts/backup.sh` neither dumps nor lists them. Back those servers up yourself.

## Compose and VM installs

`scripts/backup.sh` uses `bash` 4 or newer, `pg_dump`, `pg_restore` and `psql` (PostgreSQL client 16 or newer, and not
older than the server); [encryption](#encryption-and-signatures) also needs `gpg` or `age`, and signatures `openssl`.

The Compose stack publishes no PostgreSQL port: run the script in a container on its network (`matura_default`), from the
repository's folder:

```sh
backup() {
  docker run --rm --network matura_default --user "$(id -u):$(id -g)" \
    -v "$PWD/scripts:/scripts:ro" -v "$PWD/matura-backup:/backup" \
    -e MATURA_BACKUP_URL="${URL:-postgres://postgres:postgres-dev@postgres:5432}" \
    postgres:16 bash /scripts/backup.sh "$@"
}
mkdir -p matura-backup
backup backup /backup/$(date +%F)
backup restore-test /backup/$(date +%F)
```

The backups appear in `./matura-backup`. For a restore, set `URL` to the database owner's URL (host `postgres`,
passwords in `deploy/compose/init-db.sql`). For [encryption](#encryption-and-signatures), mount the key files with
another `-v` and name them with `-e`.

Do not run the script inside the database container (`docker compose exec postgres`), or any whose first process is
Postgres: it adopts the helpers GPG leaves behind and restarts when one fails. The script refuses to use GPG there.

The backup role must be able to read every row. The tables' owner **cannot**: row-level security binds it too, and
`pg_dump` stops with `query would be affected by row-level security policy`. Use a superuser, or a role of its own:

```sql
CREATE ROLE matura_backup LOGIN BYPASSRLS CREATEDB PASSWORD '...';   -- CREATEDB is for restore-test
GRANT pg_read_all_data TO matura_backup;
```

```sh
export MATURA_BACKUP_URL=postgres://matura_backup@db:5432   # no database name
scripts/backup.sh backup /backups/$(date +%F)               # dumps, row counts, manifest, SHA-256 sums
scripts/backup.sh verify /backups/2026-10-17                # checksums only
scripts/backup.sh restore-test /backups/2026-10-17          # restores into throwaway databases and compares row counts
```

All three databases are backed up by default; on a server with no `openfga` database the script says so and takes the
other two. `MATURA_BACKUP_DATABASES` names them if yours are called otherwise or live on different servers (run it
once per server); every database named there must exist. If OpenFGA is elsewhere, back it up there.

Run `backup` daily and `restore-test` weekly from cron or a systemd timer, and copy the directory to object storage
with object lock. Add `--report <maturad URL>` (with `MATURA_TOKEN` set to an operator token with the scope
`evidence:write`, [scripts and CI](kubernetes.md#scripts-and-ci), or an operator's access token) and the
result, passed or failed, is recorded as evidence in the installation audit log, where the readiness control
`install-restore-test` reads it ([readiness](readiness.md)):

```sh
MATURA_TOKEN=... scripts/backup.sh restore-test /backups/2026-10-17 --report https://matura.example.com
```

`--report` uses `curl`, or without it Perl's `HTTP::Tiny` (what the official Debian PostgreSQL images have; it reaches
`http://` addresses there). Set `MATURA_BACKUP_MAX_AGE_HOURS` (for example 48) so that `restore-test` also fails when
the backup it is given is older: otherwise a weekly test of an old backup keeps passing after backups stopped. A
restore that passes `restore-test` is a backup you can rely on; one that has never been restored is not.

`scripts/backup.sh latest <root>` prints the newest complete backup under a directory, and
`scripts/backup.sh prune <root> <days>` removes the older ones and what a killed backup left
([retention](#deleted-tenants-and-backups)).

## What a backup holds, and how consistent it is

A backup directory holds one custom-format dump and one file of row counts per database, `manifest.json`,
`SHA256SUMS` over all of these (written last: a directory without it is not a complete backup) and, when signed,
`SHA256SUMS.sig`. The files are readable by their owner only. A backup that fails removes what it wrote.
Running `backup` again into the same directory replaces them.

- **Within a database**, the dump and its row counts come from one snapshot, so writes made while the backup runs do
  not make `restore-test` fail. The session holding the snapshot stays in a transaction for as long as the dump runs:
  connect to PostgreSQL directly, not through a transaction-mode pooler.
- **Across databases there is no single instant.** They are dumped one after another: `matura`, `keycloak`, then
  `openfga`. `manifest.json` records for each dump when its snapshot was taken and the server's write-ahead log
  position then (`dumps[].started_at`, `lsn`). Keep this order in `MATURA_BACKUP_DATABASES`.
  - maturad makes a Keycloak account before it writes the rows that name it, so with `matura` first, every account its
    rows name is in the later `keycloak` dump. Keycloak may hold accounts the `matura` dump does not know yet.
  - An account deleted (a person erased) between the two dumps is the exception: the restored `matura` still has the
    person, who has no account.
  - Permission tuples in the `openfga` dump may be newer than the `matura` dump, including grants the restored
    `matura` does not record: [force a full sync](#reconcile-after-a-restore) after a restore. Tuples apps wrote themselves are as new
    as the `openfga` dump.
- Only point-in-time recovery of **one cluster that holds all three databases** restores them to one instant.
- [`maturad reconcile`](#reconcile-after-a-restore) compares the restored databases and reports these cases.

## Encryption and signatures

The dumps hold Keycloak's password hashes, TOTP secrets and identity-provider client secrets, and every secret
Matura stores (sealed under the KEK). Encrypt them, above all before they leave the machine.

`MATURA_BACKUP_RECIPIENT` makes `backup` pipe each dump through `age` or `gpg`; the plain dump is never written to
disk. It is an age recipient (`age1…` or `ssh-…`), a GPG key id or address in your keyring, or a file holding an
armored GPG public key or age recipients. `restore-test` and `restore` need `MATURA_BACKUP_IDENTITY`: the age identity
file, or a file with the GPG secret key, without a passphrase (with a key in your own keyring it may stay empty). The
row counts and the manifest stay readable: table names, numbers of rows, database names and the recipient.

Encryption does not show who wrote a backup, and `SHA256SUMS` alone detects only damage: whoever can change the files
can recompute it. Sign it with a key of its own (RSA or EC, PEM):

```sh
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out backup-sign.pem
openssl pkey -in backup-sign.pem -pubout -out backup-verify.pem

gpg --quick-generate-key matura-backup@example.com future-default default never   # leave the passphrase empty
gpg --armor --export matura-backup@example.com > backup.pub
gpg --armor --export-secret-keys matura-backup@example.com > backup.sec           # keep apart from the backups

MATURA_BACKUP_RECIPIENT=backup.pub MATURA_BACKUP_SIGNING_KEY=backup-sign.pem scripts/backup.sh backup /backups/$(date +%F)
MATURA_BACKUP_VERIFY_KEY=backup-verify.pem scripts/backup.sh verify /backups/2026-10-17
MATURA_BACKUP_VERIFY_KEY=backup-verify.pem MATURA_BACKUP_IDENTITY=backup.sec \
  scripts/backup.sh restore-test /backups/2026-10-17
```

With `MATURA_BACKUP_VERIFY_KEY`, `verify`, `restore-test` and `restore` refuse a backup that is unsigned, signed with
another key or changed since. Without it they check the sums only. Keep the identity and the verify key somewhere that
survives the loss of the machine: **a backup whose identity is lost cannot be restored.**

## Restore

1. Stop maturad, Keycloak and OpenFGA.
2. Recreate the empty databases with their owners. The roles are in `deploy/compose/init-db.sql`; on a new server
   create them with your own passwords.

   ```sql
   DROP DATABASE IF EXISTS matura;   CREATE DATABASE matura OWNER matura_owner;
   DROP DATABASE IF EXISTS keycloak; CREATE DATABASE keycloak OWNER keycloak;
   DROP DATABASE IF EXISTS openfga;  CREATE DATABASE openfga OWNER openfga;
   ```

3. Check the files (`scripts/backup.sh verify <dir>`), then restore each database connected as its owner, so the
   owner owns the restored tables. `restore` checks them again and refuses a backup that fails; set
   `MATURA_BACKUP_VERIFY_KEY` for a signed one and `MATURA_BACKUP_IDENTITY` for an encrypted one:

```sh
MATURA_BACKUP_URL=postgres://matura_owner@db:5432 scripts/backup.sh restore <dir> matura matura
MATURA_BACKUP_URL=postgres://keycloak@db:5432     scripts/backup.sh restore <dir> keycloak keycloak
MATURA_BACKUP_URL=postgres://openfga@db:5432      scripts/backup.sh restore <dir> openfga openfga
```

4. Run `maturad migrate` with the owner's URL (or let maturad migrate at start-up, when it has that URL). Dumps leave
   out privileges. This grants the runtime role its privileges again, and takes back from `PUBLIC` the right to run
   the audit log's purge function (`matura_audit_purge`), which a restored database gives every role. A database
   restored earlier, without the manual `REVOKE` this guide used to ask for, is put right by the same command.
   Privileges you gave other roles yourself (a reporting role, for example) are not restored.
5. Start Keycloak (and OpenFGA) with maturad still stopped, and [reconcile](#reconcile-after-a-restore). The chart does
   steps 4 and 5 ([below](#reconcile-after-a-restore)).

   ```sh
   maturad reconcile --after-restore            # what differs
   maturad reconcile --after-restore --repair   # repair what can be repaired without losing anything
   ```

6. Start maturad with the **same key-encryption key** as when the backup was made (or with that key configured as a
   [previous key](key-rotation.md#switching-to-another-key-or-provider)).
7. Verify: `GET /healthz/ready` answers 204, `GET /admin/v1/audit:verify?full=true` and each tenant's
   `GET /v1/tenants/{tid}/audit:verify?full=true` answer `"ok": true`, a webhook test delivery succeeds (it opens a
   stored secret) and people can sign in. Without `full=true` the answer is the result stored before the backup. A
   chain too long to check in about 20 s answers 202 with `"complete": false`: no break up to `verified_seq`.

### Reconcile after a restore

`maturad reconcile` compares what the `matura` database records with what Keycloak and your data servers hold. Run it
with maturad's own settings (database, KEK, Keycloak), after `maturad migrate`. With the Compose stack:

```sh
docker compose -f deploy/compose/compose.yaml run --rm --no-deps maturad reconcile --after-restore
```

With the chart, an upgrade with `restore.reconcile.enabled` migrates, starts Keycloak and OpenFGA but no maturad, and
runs the command in a Job with maturad's settings:

```sh
helm upgrade matura deploy/helm/matura -f my-values.yaml --set restore.reconcile.enabled=true
kubectl get pods                       # matura-restore waits in Init until Keycloak answers
kubectl logs -f job/matura-restore     # the report: save it, the next upgrade removes the Job
helm upgrade matura deploy/helm/matura -f my-values.yaml      # starts maturad
```

A Job that failed has the report too: read what it left to you, then go on. To run it again, delete the Job and repeat
the first command. While maturad runs, `kubectl exec deploy/<release>-matura -- /maturad reconcile` compares (leave out
`--after-restore`). **None of this has been tried on a cluster, nor the command on a restored installation**: its checks
are tested against a test database, a stand-in for Keycloak and a PostgreSQL server.

| Finding | Meaning | With `--repair` |
|---|---|---|
| `user_without_account` | a person without a Keycloak account: they cannot sign in and their address is taken | nothing: erase them, or restore the account |
| `erased_user_with_account` | an erased person whose account the restore brought back | the account's deletion is queued |
| `imported_account_without_user` | an imported account Matura has no user for | nothing |
| `client_missing` | an agent, app or portal whose client Keycloak lacks | nothing: the detail says what to do |
| `client_id_changed` | Keycloak's internal id of a client differs | Keycloak's id is recorded |
| `client_not_marked` | the client with that id is not marked as the one Matura made | nothing |
| `client_still_enabled` | a deactivated or deleted agent's client can get tokens | the client is disabled |
| `client_disabled` | an active agent's client is disabled | nothing |
| `client_unrecorded` | a client Matura made and does not record. Agents' and portals' only with `--after-restore` | agents' and portals' clients are disabled; apps' are left |
| `password_refused` | a data server refuses the password Matura records for a platform-managed login | a new password is stored for the provisioner to set once maturad serves |
| `permissions_not_resynced` | OpenFGA may hold what the restored database does not (only with `--after-restore`) | the next sync writes everything again and removes what Matura does not hold |

`--repair` also asks for that full permission sync without `--after-restore`. `NOT CHECKED` lines name what could not
be compared, such as a server that does not answer; PostgreSQL servers must let the machine running the command log in
as the apps' roles. Single sign-on identity providers, Keycloak realm settings, the objects on data servers (the drift
check looks at those) and apps' own permission tuples are not compared. The exit status is 0 when everything was
compared and nothing is left, 2 when differences or unchecked things remain, and 1 when the command could not run.
`--json` prints the report for a script. Each repair is recorded in the audit log (`reconcile.*`).

**Passwords on your data servers.** The restored database holds the passwords of platform-managed roles as they were
at the backup. If Matura replaced one since (rotation, every 30 days by default), the server has a newer one:
`password_refused`.

Restore the three from the same backup: permissions follow from the control plane, but tuples apps wrote after it are lost.

The KEK (`MATURA_KEK`) is not in the dumps and must be backed up separately: without it, stored app secrets, webhook
signing keys and database-server credentials cannot be read.

For point-in-time recovery, use pgBackRest with WAL archiving on the database server; `scripts/backup.sh` gives
daily logical copies, which are also the simplest way to move an installation.

## How long a restore takes

Measured once, on 2026-11-26, **only as proof that the procedure works** (PostgreSQL 16.16 on a developer machine, a
`matura` database of 11 MB): `backup` 1.5 s, `restore-test` 2.1 s, steps 2 to 4 and 6 above 2.2 s. **This says nothing about
your installation.** Time your own restore with your own data (`time scripts/backup.sh restore-test <dir>`, then a full
drill), and repeat it as the data grows. A disaster-recovery exercise on a real cluster is still to be done. Daily
dumps lose up to a day of changes; for less, use point-in-time recovery (up to the lag of the WAL archive).

## Deleted tenants and backups

When a deleted tenant is finished, maturad destroys its keys in the live database and deletes what identifies its
people or claims a shared name: its domains, SCIM directory, invitations, access reviews, support access, agent
consents, security policy, billing customer and exports; memberships become removed, grants revoked, and its
identity provider is removed from Keycloak. The tenant row, its audit log (until its retention), its usage (until
`MATURA_USAGE_RETENTION`) and accounts that people use elsewhere stay ([technical
specification §5.3](../spec/02-technical-specification.md#53-operator-console-tenant-lifecycle-entitlements-and-support-access-ts10)).
**Backups taken before then still hold all of it, keys included.** With the installation's key, anyone who restores
such a backup and has the KEK can read that tenant's sealed data again.

Only **bring-your-own-key** gives full crypto-shredding: a tenant that seals its keys under its own key, and then
destroys that key, makes the sealed data unreadable in backups too. This holds for backups taken while its key was in
use, so it should set the key before storing data. Deleting the tenant, or only revoking maturad's access to the key,
does not do it. In both cases the rest of the tenant's data (members, invitations, the audit log) stays readable in
backups until they expire (technical specification §9.2).

So set a retention period, state it in your data processing terms, and enforce it:

- A deleted tenant can be recovered from backups for the **deletion grace period** (`MATURA_TENANT_DELETE_GRACE`,
  30 days by default) **plus the backup retention**. With 35 days of retention that is 65 days after the request.
- Apply the same limit to every copy: the dump directories, the object-storage copy, write-ahead log archives and
  snapshots. An object lock must not be longer than the retention.
- `backup` deletes no old backups. For directories named by date (`2026-10-17`, or `2026-10-17T011500Z`), run
  `scripts/backup.sh prune /backups 35` daily (the chart's job does: `backup.retentionDays`), and set an
  object-storage lifecycle rule. It goes by the name, leaves other directories alone and never removes the newest
  complete backup, so if backups stop, that one outlives the retention.
- With CloudNativePG and the Barman Cloud plugin, set `retentionPolicy` (for example `35d`) on the `ObjectStore`.
- Keeping the KEK apart from the backups protects a stolen backup, but does not shorten the window. Retiring an old
  KEK does only once it is destroyed everywhere and no backup you keep needs it.
- Restoring an older backup brings back tenants deleted since it was taken. Delete them again before reopening the
  installation.

## Kubernetes

Two routes. Point-in-time recovery from the database service or operator gives the smaller recovery point; the chart's
jobs give logical copies and a recorded restore test. Both can run.

### The chart's jobs

**Checked by rendering the chart only: these jobs have not yet been run on a cluster.** Run both by hand once
(`kubectl create job --from=cronjob/matura-backup first-backup`, then the same with `matura-restore-test`) and read
their logs. With another release name the objects are `<release>-matura-backup` and `-restore-test`.

`backup.enabled: true` adds a CronJob that runs `scripts/backup.sh backup` into a new dated directory of a volume,
pruning it before and after, and a weekly one that runs `restore-test` on the newest backup and reports it to maturad.

1. Make the backup role on the database server ([above](#compose-and-vm-installs): `BYPASSRLS`, `pg_read_all_data`,
   `CREATEDB`) and the Secrets. The token is an [operator token](kubernetes.md#scripts-and-ci) with the scope
   `evidence:write`; it lives at most 90 days, so replace it in time.

   ```sh
   kubectl create secret generic matura-backup-db \
     --from-literal=url=postgres://matura_backup@db:5432 --from-literal=password="$BACKUP_PASSWORD"
   kubectl create secret generic matura-backup-recipient --from-file=recipient=backup.pub
   kubectl create secret generic matura-backup-identity  --from-file=identity=backup.sec
   kubectl create secret generic matura-backup-signing   --from-file=key=backup-sign.pem
   kubectl create secret generic matura-backup-verify    --from-file=key.pub=backup-verify.pem
   kubectl create secret generic matura-backup-token     --from-literal=token="$EVIDENCE_TOKEN"
   ```

2. Values:

   ```yaml
   backup:
     enabled: true
     database: { existingSecret: matura-backup-db }
     encryption: { recipientSecret: matura-backup-recipient, identitySecret: matura-backup-identity }
     signing: { keySecret: matura-backup-signing, verifyKeySecret: matura-backup-verify }
     restoreTest: { tokenSecret: matura-backup-token }
   ```

- **Encryption.** Outside `env: development` the chart refuses unencrypted backups unless
  `backup.encryption.allowUnencrypted` is true. The restore test needs the identity in the cluster, where whoever may
  read that Secret may read the backups. To keep it outside, set `backup.restoreTest.enabled: false`, leave
  `identitySecret` empty and run `restore-test` where the identity is.
- **Image.** The default is the official PostgreSQL 16 image: match `backup.image.tag` to your server. It encrypts
  with GPG and reports with Perl. For age, build your own and set `backup.image` to it, with
  `backup.podSecurityContext` for user 70:

  ```dockerfile
  FROM postgres:16-alpine
  RUN apk add --no-cache age curl openssl
  ```

- **Restore test's server.** It creates and drops `restore_test_*` databases on the server it connects to (those a
  killed test left go a day later), which takes the disk space and
  load of a second copy. `backup.restoreTest.databaseSecret` points it at another server.
  That server needs the same database roles (`matura_owner` and the others, [restore](#restore)): row-level security
  policies name them, and the restore of `matura` fails without them.
- **Off the cluster.** The volume is not an off-site copy. `backup.copy` runs an image of yours (rclone, a cloud's CLI)
  after each successful backup with the volume read-only at `/backups`; its credentials go in `backup.copy.env` or
  `envFrom`. The chart has no object-storage setting of its own. Pruning removes files from the volume only: give the
  copy a lifecycle rule.
- **The volume** is `ReadWriteOnce` and is kept when the release is uninstalled. Size it for `retentionDays` + 2
  backups: a full volume fails every backup, and frees itself only as old ones
  expire. The two schedules should not overlap: on different nodes one job would wait for the volume.
- **Network.** With `networkPolicy.ingressFrom`, the chart also lets the backup pods reach maturad for the report. If
  your cluster restricts egress with policies of its own, allow these pods the database (and the copy's destination).
- **Alerts.** Watch for failed Jobs (for example kube-state-metrics' `kube_job_failed`), and the readiness control
  `install-restore-test`.
- **Restore.** Run the [restore](#restore) from a pod of the backup image that mounts the claim, the identity and the
  script (the ConfigMap `matura-backup`), or from a machine you copy the directory to.
- One release backs up one database server. If Keycloak's or OpenFGA's database is elsewhere, name this server's in
  `backup.databases` and back the others up with their own job.

### Point-in-time recovery

CloudNativePG `ScheduledBackup` with the Barman Cloud plugin covers all three databases (`matura`, `keycloak` and
`openfga`; one `Cluster` holding them is backed up as a whole) and recovers to a point in time from object storage.
Run `scripts/backup.sh restore-test` against a recovered cluster now and then. After a recovery, do steps 5 to 7 of
the [restore](#restore). **This route has not been tested with Matura.**
