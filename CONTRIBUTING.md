# Contributing

Matura is in its planning phase; discussion of the plan in `docs/plan/` is welcome through issues and pull
requests. All contributions are under Apache-2.0 and need a DCO sign-off (`git commit -s`). Big changes start as an
RFC in `docs/rfcs/`. Dependencies must follow the licence policy in `docs/adr/0002-licence-policy.md`.

## Database migrations

Migrations (`internal/store/migrations`) run when `maturad` starts, while older replicas are still serving. Each file
is one transaction, and the files run in name order. A released migration is never edited. Review each new one
against this list:

- [ ] No statement scans or rewrites a table that already holds data while holding a lock that blocks writes.
- [ ] A `CHECK` or foreign-key constraint on an existing table is added `NOT VALID`, and `VALIDATE CONSTRAINT` is in
      a later file of its own (for example `0016_directory_actor.sql` and `0016_directory_actor_validate.sql`). In the
      same file the exclusive lock would last for the whole scan. `TestMigrationsAddConstraintsWithoutScanning`
      checks this.
- [ ] An index on a large existing table does not block writes for long. `CREATE INDEX CONCURRENTLY` cannot run in a
      transaction, so it cannot go in a migration file; discuss such an index in the pull request.
- [ ] Backfills of large tables are not done in the migration; a table that is new in the same release is fine.
- [ ] Row-level security is forced on tenant-owned tables. It applies to the owner too, so a migration that reads or
      changes rows sets `matura.scope` to `operator` first.
- [ ] The previous release's `maturad` still works against the new schema (columns it does not know have defaults).
