# Contract tables in any database

The `matura_*` tables (contract §3) for apps that do not use a Matura SDK, or use a database the SDKs do not cover.
Run the file for your database once with your migration tool; every file is safe to run again. That also adds what is new in
it, such as the index `matura_inbox_received`, except in MySQL: there add
`ALTER TABLE matura_inbox ADD KEY matura_inbox_received (received_at)` to a table that exists.

| File | Database | Notes |
|---|---|---|
| `postgres.sql` | PostgreSQL 13+ | the reference; `uuid`, `timestamptz`, `text[]` permissions |
| `postgres-shared-rls.sql` | PostgreSQL, shared mode | row-level security on the contract tables: the runtime role sets `matura.tenant_id` per transaction, the owner applies changes |
| `mysql.sql` | MySQL 8.0.16+, MariaDB 10.5+ | ids as `char(36)`, `json` permissions, UTC `datetime(6)`; checked on MariaDB 10.11 |
| `sqlserver.sql` | SQL Server 2016+, Azure SQL | `uniqueidentifier`, `nvarchar(max)` JSON permissions, `datetime2`; syntax-checked only |
| `sqlite.sql` | SQLite 3.24+ | tests, desktop and local editions; ids and times as text, permissions as a JSON array |

`matura_sync_cursor.cursor` is named `cursor_value` in MySQL and SQL Server, where `cursor` is a reserved word.

Only PostgreSQL gets row-level security from the contract. On the others, filter every query by `tenant_id`, or put
each tenant in its own schema or database (data placement modes, ADR 0006).

## Applying a change: the version rule

Every event, change-feed entry and snapshot row carries a `version`. Keep a row only when the incoming version is
newer than the stored one; then order and duplicates do not matter. In one transaction per event:

In PostgreSQL shared mode, apply events, the feed and snapshots as the role that owns the tables: the row-level
security policies do not bind it. The runtime role sees one tenant per transaction and can write only a token's rows
there, the `matura_user` one with `ON CONFLICT DO NOTHING` and no conflict target (contract §3).

1. Record the event id: insert into `matura_inbox`; if it is already there, stop (it was applied).
2. Insert stubs for rows the change refers to that you have not seen yet (a membership's tenant and user, a grant's
   tenant and workspace) with version 0 and the id as name; the next change for them fills them in.
3. Upsert the row with the version rule, as below.

`docs/contract/test-vectors.json` (`apply`) is a sequence of events with the expected final rows; run it against your
implementation.

PostgreSQL and SQLite:

```sql
INSERT INTO matura_tenant AS t (id, slug, name, kind, status, plan, data_mode, version, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (id) DO UPDATE SET slug = excluded.slug, name = excluded.name, kind = excluded.kind,
    status = excluded.status, plan = excluded.plan,
    data_mode = CASE WHEN t.placement_version > 0 THEN t.data_mode ELSE excluded.data_mode END,
    version = excluded.version, updated_at = excluded.updated_at
WHERE t.version < excluded.version;
```

MySQL and MariaDB (assign `version` last: MySQL applies the assignments in order):

```sql
INSERT INTO matura_tenant (id, slug, name, kind, status, plan, data_mode, version, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE
    slug = IF(VALUES(version) > version, VALUES(slug), slug),
    name = IF(VALUES(version) > version, VALUES(name), name),
    kind = IF(VALUES(version) > version, VALUES(kind), kind),
    status = IF(VALUES(version) > version, VALUES(status), status),
    plan = IF(VALUES(version) > version, VALUES(plan), plan),
    data_mode = IF(VALUES(version) > version AND placement_version = 0, VALUES(data_mode), data_mode),
    updated_at = IF(VALUES(version) > version, VALUES(updated_at), updated_at),
    version = GREATEST(version, VALUES(version));
```

SQL Server:

```sql
MERGE matura_tenant WITH (HOLDLOCK) AS t
USING (VALUES (@id, @slug, @name, @kind, @status, @plan, @data_mode, @version, @updated_at))
    AS s (id, slug, name, kind, status, [plan], data_mode, version, updated_at) ON t.id = s.id
WHEN MATCHED AND t.version < s.version THEN UPDATE SET slug = s.slug, name = s.name, kind = s.kind,
    status = s.status, [plan] = s.[plan],
    data_mode = CASE WHEN t.placement_version > 0 THEN t.data_mode ELSE s.data_mode END,
    version = s.version, updated_at = s.updated_at
WHEN NOT MATCHED THEN INSERT (id, slug, name, kind, status, [plan], data_mode, version, updated_at)
    VALUES (s.id, s.slug, s.name, s.kind, s.status, s.[plan], s.data_mode, s.version, s.updated_at);
```

Two changes are not plain upserts:

- **Role renamed** (`matura.app.role.updated` with `previous_name`): update `matura_role_grant.role` from the old name
  to the new one in grants older than the change (a late rename must leave alone the grants of a newer role that took
  the old name), mark the old `matura_app_role` row deleted at this version, and upsert the new one:
  `UPDATE matura_role_grant SET role = $new WHERE role = $old AND version < $version`.
  Matura then sends each of the role's grants as `matura.grant.updated` with a newer version, an ordinary upsert.
- **Placement** (`matura.placement.*`): the placement's `mode` is this app's `data_mode` for the tenant. It has its
  own version, kept in `matura_tenant.placement_version` (0 until the first placement change): insert the tenant stub,
  then set `data_mode` only when the placement's version is newer. Once a placement is known, tenant changes leave
  `data_mode` alone (their `data_mode_default` is the tenant's default, not this app's placement), as above.

```sql
UPDATE matura_tenant SET data_mode = $1, placement_version = $2 WHERE id = $3 AND placement_version < $2;
```

`placement_version` was added after the first release of these files. `postgres.sql` and `sqlserver.sql` add it to an
existing `matura_tenant`; on MySQL and SQLite run
`ALTER TABLE matura_tenant ADD COLUMN placement_version bigint NOT NULL DEFAULT 0` once if your table predates it.
