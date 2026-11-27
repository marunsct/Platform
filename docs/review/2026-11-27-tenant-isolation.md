# Review: tenant isolation and correctness of the data services

Date 2026-11-27. Branch `launch-readiness` at `3c4fa36`, changes since `87838a5`. Independent review; nothing was
fixed or committed. Experiments ran in a detached worktree against Postgres 16.16 and Valkey 9 (single server,
primary with replica, and cluster) and were removed afterwards.

Result: **no way was found for one tenant or app to read or change another's data, or to obtain another's
credentials, through Matura's own code paths.** Five defects were found: one that deletes the wrong database, one
where a tested guarantee in the specification is false for Postgres schema mode, and three smaller ones.

| # | Severity | Finding | Proof | Block 1.0 |
|---|---|---|---|---|
| 1 | High | An app's bridge database can be another app's tenant database; deleting that tenant drops every schema tenant of the other app | confirmed | yes |
| 2 | Medium | Schema mode: `NOTIFY`, advisory locks, row counts and table sizes cross tenants, against §7.9.6 | confirmed | text yes, code no |
| 3 | Medium | Shared mode: the runtime role can create in `public` when the server's template allows it, and so run code as the owner | confirmed | no, but fix with 1 |
| 4 | Low | `GET /v1/tenants/{tid}/placements` and the tenant's audit log show members the failure text and server that `…/bindings` hides | confirmed (API), plausible (audit) | no |
| 5 | Low | Provisioning does not refuse Postgres older than 15; only the connection check says so | from reading | no |

Counts: 1 high, 2 medium, 2 low.

## Findings

### 1. A bridge database is adopted whoever owns it (High)

**What happens.** In schema mode the provisioner uses the database `<app>_bridge`. `ensureDatabase` is called with
no owner, and its check that an existing database belongs to the expected role runs only when an owner is given. An
existing database of that name is therefore taken over: `CONNECT` and `public` are revoked from `PUBLIC` in it and
tenant schemas are created inside it.

Names are built by joining slugs with `_` after turning `-` into `_`, so two different things can have one name:

- app `crm`, tenant `eu-bridge`, database mode → database `crm_t_eu_bridge`, owned by that tenant's role;
- app `crm-t-eu`, schema mode → bridge database `crm_t_eu_bridge`.

**Scenario.** Tenant `eu-bridge` uses `crm` in database mode. Later an operator registers the app `crm-t-eu`, and its
first schema tenant is provisioned: every schema tenant of `crm-t-eu` now lives inside the database of one tenant of
`crm`. When `eu-bridge` is deleted, `DROP DATABASE … WITH (FORCE)` removes all of them. Until then the tenant's role
owns that database, and Postgres lets an owner change its settings and drop it (from reading; not tried). The same
adoption happens to any database an operator
already has under the name `<app>_bridge`: it is closed to `PUBLIC` and filled with schemas.

It needs an app slug of the form `<other app>-t-<x>` and a tenant slug `<x>-bridge`, so it is unlikely by accident. A
tenant that chooses its own slug can aim for it. The other collisions of this kind (`…_shared`, tenant databases,
roles) were checked and fail closed, because there an owner is given.

**Where.** `internal/placement/postgres.go:177-182` (name, `ensureDatabase(…, "")`), `:639` (check skipped without
an owner), `:423` (drop). The commit `6268958` closed this for database mode; schema mode was left.

**Proof.** Confirmed. A test in `internal/placement` with the real provisioner: tenant `y<n>-bridge` of app `pv<n>` in
database mode, then app `pv<n>-t-y<n>` with one schema tenant. The second placement became `provisioned` with
`database_name` equal to the first tenant's database; after `deleteTenant` on the first, the second tenant's
connection failed with `database "…_bridge" does not exist`.

**Fix (small).** In `ensureDatabase`, when no owner is given, accept an existing database only if the connected admin
owns it (`datdba` is `current_user`), and report that in `Observe` too. Better, before 1.0 freezes the names: separate
the mode suffix with a character no slug can hold, as `prefix` already does with `$` for services. Add the case to
`names_test.go`.

**Block 1.0:** yes. The loss cannot be undone and the fix is a few lines; the naming is hard to change once
installations hold data.

### 2. Schema mode is not closed to `NOTIFY`, advisory locks and statistics (Medium)

**What happens.** Schema tenants of an app share the bridge database. Postgres has no privilege for `LISTEN` and
`NOTIFY`, advisory locks are per database, and `pg_class` is readable by every role. So with only its own
credentials, tenant A's role:

- receives tenant B's `NOTIFY` payloads on any channel it listens to;
- is refused `pg_try_advisory_lock(k)` while B holds `k`, and waits on `pg_advisory_lock(k)`;
- reads the row estimate and size of each of B's tables (`reltuples`, `pg_relation_size(oid)`), besides their names.

**Scenario.** No attacker is needed. An app that wakes a listener with `NOTIFY note_changed, '<payload>'` runs the same
code for every tenant, so the listener holding tenant A's connection gets B's payloads and pushes them to A's users. An
app that guards a job with `pg_try_advisory_lock(42)` skips tenant B's job whenever tenant A's is running.

**Where.** `docs/spec/02-technical-specification.md:1179` promises, as "guaranteed, and tested", that in own-namespace
rungs "a tenant's credentials cannot read, write, list, subscribe or publish to … another's"; line 1182 admits only
"other schemas' and roles' names". The guide does not mention either. The shared pool's reset (spec line 809) does
not help: these cross connections, not reuse of one. Mode set up in `internal/placement/postgres.go:176-214`.

**Proof.** Confirmed. Two schema tenants provisioned by the real provisioner; with their runtime credentials A read
`t_sb_….customers rows=1234 bytes=49152`, received B's `NOTIFY` payload, and was refused advisory lock 42 while B
held it. The same holds trivially in shared mode, where the role is one.

**Fix.** Postgres cannot prevent it. Small: correct §7.9.6 and the guide (schema and shared mode: put the tenant in
the channel name and the lock key and treat neither as private; use database mode where that is not enough).
Optional, medium: SDK helpers that build tenant-qualified channel names and lock keys, and a conformance check.

**Block 1.0:** the text must be corrected before 1.0, since it states a tested guarantee that is false. No code
change is required.

### 3. Shared mode leaves `public` open to the runtime role where the template allows it (Medium)

**What happens.** For schema mode the provisioner runs `REVOKE ALL ON SCHEMA public FROM PUBLIC`. For shared mode it
only grants `USAGE` and changes the owner. Where the server's `template1` lets `PUBLIC` create in `public` (the
default up to Postgres 14, kept by databases that were upgraded with that grant in place, or granted by a DBA), the
runtime role `<app>_app` can create tables and functions in the shared database. The drift pass looks at `public`
only in schema mode, so it never reports this.

**Scenario.** The runtime role is the one row-level security binds. Whoever can run SQL as it (an injection in one
tenant's request) creates `public.upper(varchar)`. The owner role, which the policies on the contract tables do not
bind and which can alter the app's tables, calls `upper()` on a `varchar` in a migration and runs the planted body.
That is every tenant's rows.

**Where.** `internal/placement/postgres.go:166-171` (shared), compare `:199` (schema) and `:348-363` (drift).

**Proof.** Confirmed with `GRANT CREATE ON SCHEMA public TO PUBLIC` in `template1` of a private Postgres 16 (restored
afterwards): the shared runtime role created a table and the function, the owner's `SELECT upper('x'::varchar)`
answered `hijacked`, the schema-mode role was still refused, and a drift round found nothing. On a fresh Postgres 15
or newer the existing test `TestProvisionedRolesAreConfined` shows the role is refused.

**Fix (small).** In shared mode revoke `CREATE` (or all) on `public` from `PUBLIC` before granting `USAGE` to the
runtime role; check it in `Observe` for shared mode with the same repair; fix finding 5.

**Block 1.0:** no on a supported, freshly installed server; do it with finding 1, it is one statement.

### 4. Members see what the bindings list hides (Low)

**What happens.** `listTenantBindings` removes `error`, `drift` and `instance_id` for anyone but an operator, with the
comment that these name servers and their users. `listPlacements` returns the same row of the service `main`
unfiltered, with `error` and `db_server_id`. `DriftChecked` writes `binding.drift.found` and `.repaired` with the
finding text, role, database and instance id into the tenant's own audit log for a schema, database or tenant-mode
binding.

**Scenario.** Any member of a tenant whose placement failed reads, for example, `connect to database server as admin
(postgres): failed to connect to user=… host=pg-7.internal`.

**Where.** `internal/api/placements.go:17-33` against `:52-56`; `internal/store/drift.go:97-111`.

**Proof.** API confirmed with a test in `internal/api`: with the `main` binding failed, a member's `GET …/bindings`
showed no error and `GET …/placements` showed the full text. The audit entries are from reading.

**Fix (small).** Apply the same filter in `listPlacements`; in the tenant's audit log record that drift was found or
repaired, and keep the text for the installation's log.

**Block 1.0:** no.

### 5. An unsupported Postgres version is reported, not refused (Low)

`minPostgres` (15) is used only by `CheckDBServer`, the operator's connection test (`internal/store/operator.go:470-
481`). `Postgres.Ensure` has no version check, so a registered Postgres 13 or 14 is provisioned on, and there
finding 3 applies by default. From reading. Fix (small): refuse in `Ensure` or in `PlacementServer`. Not a blocker.

## Checked and found sound

- **Valkey ACL.** On Valkey 9 every command of the granted categories was listed with `COMMAND INFO`: the only ones
  that name no key are `MULTI`, `DISCARD`, `UNWATCH`, `XGROUP HELP` and `XINFO HELP`. `SORT … BY/GET`, `LCS` and
  `OBJECT` across prefixes were refused. User names, key prefixes (`:` against `$` between the modes, hash tags on a
  cluster), the prefix guard and glob escaping in `Drop`, suspend (off, kill, verify), resume, rotation and the drift
  probe were read and hold. The existing `internal/placement` suite passed against single, replicated and cluster
  servers (157 s).
- **Postgres driver.** Role attributes, the owner check for shared and database mode, name lengths (no role or schema
  name can be cut: slugs are at most 40 characters), long database names, suspend order (`NOLOGIN`, then end
  sessions), rotation under row locks, drift repairs. Deleted tenants' slugs are never reused and apps cannot be
  deleted, so names are not recycled.
- **Store and API.** The credentials calls: the app is the caller's own, a named tenant must be a tenant, suspended,
  retiring and access-pending bindings are refused, and a credentials call waits for a rotation in progress. The app
  binding is confined to shared mode. A dedicated plan must use database or tenant mode, a dedicated instance holds
  one tenant, and the flag cannot change under bindings. From reading, the row locks taken by rotation, retiring and
  assignment cannot deadlock (their sets share at most one row). `matura.binding.*` events reach only the app concerned.
- **SDK routing (Python, Go, TypeScript).** Credentials are cached by tenant id and checked against the placement's
  tenant; only shared mode shares a pool; every transaction sets the tenant, and `search_path` in schema mode, locally;
  shared connections are reset or discarded; an invalidation cannot be overwritten by an older answer; a refused
  password is asked for again for the same login only. All fail closed when used outside the helpers.
- **Cache helpers.** A key prefix that does not end with the tenant's id is refused in all three SDKs.
- **`matura.celery`.** Headers are stamped from the current context and never from the caller; a task's context is
  set at its start and cleared after what Celery publishes on its behalf; cross-tenant headers are refused;
  admission drops suspended, deleted and unknown tenants. Nothing worse than the accepted limits was found.
- **TenantSync (Python and Go read in full).** An event is written only to the storage of the tenant it names; a
  snapshot or own storage holding another tenant's rows is refused; a storage's place in the feed moves only when
  every change up to it is there; tenants that could not be located hold shared storage back; a re-enabled app and a
  new member's profile are copied. No path was found that skips a change for good.
- **Contract tables and row-level security.** The policies were read against the two-role model. The runtime role sees
  and writes one tenant, plus version-0 user rows. Not re-tested live beyond the existing suites.
- **Migration helper.** One run per shared database, per-schema lock, contract tables with policies in one
  transaction.

Design notes that are not defects: a tenant stays `deleting` until the app confirms every binding, also Valkey ones;
shared-mode hooks run as the owner without a tenant set, so a hook that writes the app's forced-policy tables must set
it; storage left by an attempt that never reached `provisioned` is not dropped (documented).

## Not looked at

- `scripts/e2e-routing.sh` was not run: no real control plane was started. SDK findings are from reading, with the
  SDKs' own tests trusted.
- The conformance kit (`internal/conformance/linked.go`) beyond its outline: whether a leaky app can pass level 3.
- TypeScript `tenant-sync.ts` and `tenant-keys.ts` in full (cursor handling was compared with Python and Go).
- Redis 7, Valkey 8, Postgres 18, and a managed server whose admin is not a superuser.
- MySQL, SQL Server and SQLite contract files; the portal pages; `matura bind`.
- Load and race tests: concurrency was reasoned about, not stressed. Leader hand-over while a step is in flight was
  not exercised.
- Customer-managed tenant keys and the rolling-upgrade views over `binding` (other reviewers).
