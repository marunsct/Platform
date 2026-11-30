# Backing up Matura

Matura keeps its state in three PostgreSQL databases: the control plane (`matura`), Keycloak (`keycloak`) and, when
fine-grained permissions are on, OpenFGA (`openfga`: the permission tuples apps wrote exist nowhere else). Apps keep
their own data; back those up as well, and note that an app restored to an older point catches up from Matura's
change feed on its next sync (contract §6).

That includes the databases and schemas Matura created for tenants on registered database servers
(technical specification §7) and the users and data on registered Valkey instances (with their ACL file):
`scripts/backup.sh` neither dumps nor lists them. Back those servers up yourself.

## Compose and VM installs

`scripts/backup.sh` uses `pg_dump`, `pg_restore` and `psql` (PostgreSQL client 16 or newer, and not older than the
server).

The Compose stack publishes no PostgreSQL port, so run the script inside its database container:

```sh
C="docker compose -f deploy/compose/compose.yaml"
$C cp scripts/backup.sh postgres:/tmp/backup.sh
$C exec -T -e MATURA_BACKUP_URL=postgres://postgres:postgres-dev@localhost:5432 postgres \
  bash /tmp/backup.sh backup /tmp/matura-backup
$C cp postgres:/tmp/matura-backup ./matura-backup
```

`restore-test` and `restore` run the same way, inside the container; for a restore, use each database owner's URL
(passwords in `deploy/compose/init-db.sql`).

The backup role must be able to read every row. The tables' owner **cannot**: row-level security binds it too, and
`pg_dump` stops with `query would be affected by row-level security policy`. Use a superuser, or a role of its own:

```sql
CREATE ROLE matura_backup LOGIN BYPASSRLS CREATEDB PASSWORD '...';   -- CREATEDB is for restore-test
GRANT pg_read_all_data TO matura_backup;
```

```sh
export MATURA_BACKUP_URL=postgres://matura_backup@db:5432   # no database name
scripts/backup.sh backup /backups/$(date +%F)               # dumps, row counts, SHA-256 sums, manifest
scripts/backup.sh verify /backups/2026-10-17                # checksums only
scripts/backup.sh restore-test /backups/2026-10-17          # restores into throwaway databases and compares row counts
```

All three databases are backed up by default; on a server with no `openfga` database the script says so and takes the
other two. `MATURA_BACKUP_DATABASES` names them if yours are called otherwise or live on different servers (run it
once per server); every database named there must exist. If OpenFGA is elsewhere, back it up there.

Run `backup` daily and `restore-test` weekly from cron or a systemd timer, and copy the directory to object storage
with object lock. Add `--report <maturad URL>` (with `MATURA_TOKEN` set to an operator's access token) and the
result, passed or failed, is recorded as evidence in the installation audit log, where the readiness control
`install-restore-test` reads it ([readiness](readiness.md)):

```sh
MATURA_TOKEN=... scripts/backup.sh restore-test /backups/2026-10-17 --report https://matura.example.com
```

`--report` also needs `curl` on the machine that runs the script. A restore that passes `restore-test` is a backup you can rely on; one that has never been restored is not.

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
   owner owns the restored tables:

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
5. Start maturad with the **same key-encryption key** as when the backup was made (or with that key configured as a
   [previous key](key-rotation.md#switching-to-another-key-or-provider)), then Keycloak and OpenFGA.
6. Verify: `GET /healthz/ready` answers 204, `GET /admin/v1/audit:verify?full=true` and each tenant's
   `GET /v1/tenants/{tid}/audit:verify?full=true` answer `"ok": true`, a webhook test delivery succeeds (it opens a
   stored secret) and people can sign in. Without `full=true` the answer is the result stored before the backup. A
   chain too long to check in about 20 s answers 202 with `"complete": false`: no break up to `verified_seq`.

**Passwords on your data servers.** The restored database holds the passwords of platform-managed roles as they were
at the backup. If Matura replaced one since (rotation, every 30 days by default), the server has a newer one, and the
app is refused until the next change. Compare the backup's date with the `placement.password.rotated` events and test
your apps. This case has not been exercised.

Restore the three from the same backup: permissions are derived from the control
plane, and maturad writes its own facts to OpenFGA again, but tuples apps wrote after the backup are lost.

The KEK (`MATURA_KEK`) is not in the dumps and must be backed up separately: without it, stored app secrets, webhook
signing keys and database-server credentials cannot be read.

For point-in-time recovery, use pgBackRest with WAL archiving on the database server; `scripts/backup.sh` gives
daily logical copies, which are also the simplest way to move an installation.

## How long a restore takes

Measured once, on 2026-11-26, and **only as proof that the procedure works**: PostgreSQL 16.16 in a container on a
developer machine, a `matura` database of 11 MB with 24 audit events, an almost empty `keycloak` and a one-row
`openfga`.

| Step | Time |
|---|---|
| `backup` of the three databases | 1.2 to 1.5 s |
| `restore-test` | 2.1 s |
| Steps 2 to 5 above, from dropping the databases until maturad was ready | 2.2 s |

Afterwards the audit chains verified with the same head hash, and stored secrets and tenant keys opened. Keycloak and
OpenFGA were not started, and sign-in was not checked. **These times say nothing about your installation.** Time your
own restore with your own data (`time scripts/backup.sh restore-test <dir>`, then a full drill), and repeat it as the
data grows. A disaster-recovery exercise on a real cluster is still to be done (item V6 of the
[launch plan](../plan/22-launch-readiness-plan.md)). The recovery point of daily dumps is up to a day; for less, use
point-in-time recovery.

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
- `scripts/backup.sh` does not delete old backups. For dated directories as above, for example daily:
  `find /backups -mindepth 1 -maxdepth 1 -type d -mtime +35 -exec rm -rf {} +`, and an object-storage lifecycle rule.
- With CloudNativePG and the Barman Cloud plugin, set `retentionPolicy` (for example `35d`) on the `ObjectStore`.
- Keeping the KEK apart from the backups protects a stolen backup, but does not shorten the window. Retiring an old
  KEK does only once it is destroyed everywhere and no backup you keep needs it.
- Restoring an older backup brings back tenants deleted since it was taken. Delete them again before reopening the
  installation.

## Kubernetes

Use CloudNativePG `ScheduledBackup` with the Barman Cloud plugin for all three databases (`matura`,
`keycloak` and `openfga`; one `Cluster` holding them is backed up as a whole), which gives point-in-time
recovery to object storage, and run `scripts/backup.sh restore-test` against a recovered cluster from a weekly job.
This Kubernetes route has not been tested with Matura.
