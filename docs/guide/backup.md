# Backing up Matura

Matura keeps its state in two PostgreSQL databases: the control plane (`matura`) and Keycloak (`keycloak`). Apps keep
their own data; back those up as well, and note that an app restored to an older point catches up from Matura's
change feed on its next sync (contract §6).

## Compose and VM installs

`scripts/backup.sh` uses `pg_dump` and `pg_restore` (PostgreSQL client 16 or newer):

```sh
export MATURA_BACKUP_URL=postgres://postgres@db:5432        # superuser or owner, no database name
scripts/backup.sh backup /backups/$(date +%F)               # dumps, row counts, SHA-256 sums, manifest
scripts/backup.sh verify /backups/2026-10-17                # checksums only
scripts/backup.sh restore-test /backups/2026-10-17          # restores into throwaway databases and compares row counts
```

Run `backup` daily and `restore-test` weekly from cron or a systemd timer, and copy the directory to object storage
with object lock. Add `--report <maturad URL>` (with `MATURA_TOKEN` set to an operator's access token) and the
result, passed or failed, is recorded as evidence in the installation audit log, where the readiness control
`install-restore-test` reads it ([readiness](readiness.md)):

```sh
MATURA_TOKEN=... scripts/backup.sh restore-test /backups/2026-10-17 --report https://matura.example.com
```
 A restore that passes `restore-test` is a backup you can rely on; one that has never been restored is not.

To restore for real: stop maturad and Keycloak, recreate the empty databases with their owners
(`deploy/compose/init-db.sql`), then `scripts/backup.sh restore <dir> matura matura` and the same for `keycloak`.
Dumps leave out privileges; maturad grants its runtime role the table privileges again when it starts.

The KEK (`MATURA_KEK`) is not in the dumps and must be backed up separately: without it, stored app secrets, webhook
signing keys and database-server credentials cannot be read.

For point-in-time recovery, use pgBackRest with WAL archiving on the database server; `scripts/backup.sh` gives
daily logical copies, which are also the simplest way to move an installation.

## Deleted tenants and backups

When a deleted tenant is finished, maturad destroys its keys in the live database. **Backups taken before then still
hold them.** With the installation's key, anyone who restores such a backup and has the KEK can read that tenant's
sealed data again.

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

Use CloudNativePG `ScheduledBackup` with the Barman Cloud plugin for both databases, which gives point-in-time
recovery to object storage, and run `scripts/backup.sh restore-test` against a recovered cluster from a weekly job.
