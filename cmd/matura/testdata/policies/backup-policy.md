# Backup policy — [organisation]

> **TEMPLATE.** Generated from a Matura template on 2026-10-17. Review, adapt and approve it before use; it is
> not a statement that any control is effective or that any framework's requirements are met.

| | |
|---|---|
| Owner | [policy_owner] |
| Approved by | [approver] |
| Effective from | [effective_date] |
| Review | [review_cycle] |
| Applies to | Acme Cloud at https://id.acme.example |

## 1. What is backed up

- Three databases: Matura's own (`matura`), Keycloak's (`keycloak`) and, where fine-grained permissions are used,
  OpenFGA's (`openfga`). `scripts/backup.sh` dumps those it finds.
- The key-encryption key, kept apart from the database backups; without it, stored secrets cannot be read. It is the
  value of `MATURA_KEK` or, where a key service holds it, the key in that service, which is protected there against
  deletion.
- Each application's own data, under that application's backup procedure. This includes databases Matura created for
  applications on other database servers: `scripts/backup.sh` does not dump them.

## 2. How often and where

- Backups run [backup_frequency] and are kept for [backup_retention].
- Copies are stored in [backup_location]. Encryption and protection against change: [backup_protection].
- What an organisation or a person had deleted stays in earlier backups until those expire.
- Recovery objectives: data loss of at most [rpo], service back within [rto].

## 3. Restore tests

- A restore test (`scripts/backup.sh restore-test <dir> --report <maturad URL>`) restores the backup it is given into
  throwaway databases, compares row counts and records the result as evidence in the installation's audit log. It does
  not start the services on the restored data. The newest backup is the one tested.
- Restore tests run at least [restore_test_frequency]. On 2026-10-17 the installation's record said:
  restore test passed on 2026-10-09 (2 recorded in the last 90 days).
- A failed restore test is handled as a severity 2 incident.

## 4. Access

Only [backup_admins] can read or delete backups. Deleting a backup before its retention ends needs approval from
[policy_owner].
