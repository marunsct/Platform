# Review: data lifecycle, isolation check and isolation levels (uncommitted work since 4e3d714)

2026-12-02. Reviewer: Fable 5.2 (review only, no code changed). Scope: P0 automatic readiness, W3 `data` block, W4
engine (`internal/datamap`), W6 migration 0100 with logins, claims, hold and vouch, V4/V5 isolation check and schedule,
V6 isolation levels, V1-V3 kit evidence.

**How this was checked.** By reading the code. Nothing was run (no Go, no Docker, no database), so "confirmed" means
"confirmed by reading the code path end to end", and "plausible" means the path exists but depends on something I
could not see or run.

**Not reviewed or only skimmed:** the portal pages (`web/portal`), the three SDK diffs, `cmd/matura/data*.go`, the
metrics and alert rules, the Helm chart, the body of the kit's probes (`internal/conformance/probes.go` past line 140,
`checker.go`, `linked.go`), and the OpenAPI schemas (I only checked that every new route and the `data-held` problem
type are present in `api/openapi.yaml`; they are).

## Summary

| Severity | Count |
|---|---|
| Critical | 0 |
| High | 5 |
| Medium | 8 |
| Low | 10 |

No path was found where an organisation's id or any value is put into SQL text, and none where a count returns
another organisation's row content. The serious findings are about **honesty of verdicts**: `verified` and two of the
isolation levels can be reached without the evidence their wording claims, and the hold can be lifted without the
recorded override.

---

## High

### H1. "Verified by probes" rests on a self-declared record that any `evidence:write` token can post for any app
**Confirmed.** `internal/api/readiness.go:213-229`, `internal/conformance/evidence/evidence.go:70-122`,
`internal/store/isolationlevel.go:151-179` and `351-393`.

`POST /admin/v1/evidence` accepts `app-conformance` details whose `app`, `time`, `registered_hash` and check ids are
all the caller's own words. `Parse` checks shape and that the counts add up, nothing else. `latestKitRuns` then takes
the newest record whose `details.app` equals the slug.

Failure scenario: a token with `evidence:write` (the scope given to `scripts/backup.sh --report` and to an app
vendor's CI) posts `{app: "other-app", time: now, registered_hash: <the hash from GET …/isolation or computed from
the public manifest>, checks: [{id: "isolation/x/list-other", status: "pass"}], passed: 1}`. Every organisation's
launcher tile and App access page for that app now says "Tested from outside on <today>: in 1 kind of record, one
organisation could not list another's records…". No probe ran. The same token can replay an old pass with a new time,
or overwrite a competitor's failing record with a pass.

The guide says the result is "the operator's statement"; the customer line states it as a fact that Matura tested.

Fix (smallest first): (1) a scope of its own, `evidence:app-conformance`, optionally bound to one app slug at token
creation, so that the backup token cannot set a security claim; (2) record the token id beside the evidence and show
"recorded by <token name>" to operators; (3) change the customer line to "The operator recorded a test from outside
on <date>"; (4) later, have maturad issue a nonce per run that the kit must echo, so that a record cannot be replayed.

### H2. "Database-enforced" is held when no table, or one table of many, is protected by the database
**Confirmed.** `internal/datamap/isolation.go:306-325`, `291-299`, `742-748`, `818-825`;
`internal/store/isolationlevel.go:411-453`; `internal/store/isolation.go:394-395`.

Two paths:

1. A service says `protection: rls` and every table (or all but one) says `protection: app` with a reason
   (`validate.go:317-320` allows it). `isoTables` then finds no RLS table, `finish(…, hasRLS=false)` skips every RLS
   code and the run is `passed` "on structure". `databaseMark` looks only at the service's `Protection`, so the level
   is "The database itself refuses another organisation's rows". The guide (`isolation-levels.md`, "A service whose
   whole map says the app protects it keeps the app below this level") is true only for the service-level field.
2. With RLS tables, `Proven` becomes true when **one** table is `FunctionShown`. Every other table gets
   `rls-untested`, severity `noted`, and the run is still `passed`. A 60-table app with one seeded table passes.

Fix: in `finish`, a run passes only when every table with effective protection `rls` is `FunctionShown` (others make
it `unproven`); in `databaseMark`, require `rls_tables > 0` and `app_tables == 0` from the latest report, or name the
level "Database-enforced for N of M tables" and fall back when N < M. Add both cases to `TestIsolationLevelRule`.

### H3. The isolation check shows what the check login sees, not what the app's runtime role sees
**Confirmed** (the code never reads `pg_policy.polroles`, `polcmd`, `polpermissive` or `polqual`; `sql.go:27-35`
reads only the number of policies).

Failure scenario: `CREATE POLICY p_check ON t TO matura_check USING (org_id = current_setting('app.tenant_id')::uuid)`
and `CREATE POLICY p_app ON t TO app_runtime USING (true)`. RLS is enabled and forced, two policies exist, the runtime
role is no superuser, has no `BYPASSRLS`, owns nothing. The function check, run as `matura_check`, sees only its own
rows; `rls-open` is clean. Result `passed`, level "Database-enforced", while the app's login reads every organisation.
The same happens by mistake when a team writes a strict policy for the new check role and leaves an old permissive one.

Also unverifiable and unstated: `runtime_role` is the manifest's word. Nothing shows that the app connects as it.

Fix: read `polroles`, `polpermissive` and `polcmd` for every RLS table; `fail` when the set of policies that apply to
`runtime_role` (by membership, and `PUBLIC`) differs from the set that applies to the check login, or when any policy
applying to the runtime role is not also applied to the check login. Change the line to "…for the database login the
app says it uses".

### H4. The hold can be lifted without the override, and `verified` is judged against a map nobody approved
**Confirmed.** `internal/store/bindings.go:306-313` (`checksService` decides at the moment of the call),
`internal/store/datarun.go:244-251`, `347-355`, `878-941`; `internal/store/datalifecycle.go:236-256`;
`internal/api/operatortokens.go:69`, `75-76`.

A binding is held only while the manifest has a map for the service **and** a check login exists. Ways round the hold,
none of which writes `held: true`, a reason, or what was still counted:

- **Remove the check login** (`service-instances:write`, tokens allowed), then the app's next `:deleted` finishes the
  binding unchecked, or the operator's `:data-deleted` (same scope) finishes it with a vouch run saying
  `checked: false`. The customer report says "not checked" instead of "an operator confirmed while N rows were counted".
- **Apply a manifest without the `data` block**, or with the service's map removed (`apps:write`, typically the
  vendor's CI). Same effect at the app's next `:deleted`.
- **Reshape the map** so that the full tables are no longer counted: move them to `shared` with a reason, or add
  `keep: {column: status, in: [every value]}` so that `remaining = counted - kept = 0`. A check needs no approval
  (approval gates only `matura` and `agent` deletes), so the next check is `verified` and marked `final`.

Second effect of the first two: a claimed binding whose login or map went away is selected by nothing in
`NextDataJob`. It stays `retiring` with the old "data held" text until the app calls again or an operator vouches.
The comment on `RemoveDataLogin` ("finished … at its next turn") is not what the code does.

Fix: (1) while a binding is `retiring` with `data_deleted_at` set and a held error, refuse to remove the check login
or to apply a manifest that removes or changes that service's map, unless the caller is a person and gives a reason
that is written to both logs with `held: true`; (2) a check gives `verified` only for a map hash a person approved,
otherwise a new result `unapproved` that holds (or, at the least, the report and the customer line say "against the
app's own map, not reviewed"); (3) let `NextDataJob` pick claimed bindings without a login and finish them as
"not checked" with a run, so that nothing stays held by a check that no longer exists.

### H5. `verified` can be given with no evidence that the login could see the organisation's rows
**Confirmed.** `internal/datamap/count.go:126-135`, `168-196`; `internal/placement/data.go:149`;
`internal/store/datarun.go:562-567`.

- **The proof is per login, not per table.** One row counted in any RLS table proves the login for the whole map.
  Table B with a policy `TO app_runtime` only (default deny for the check login), or a policy that needs a second
  setting, counts 0 for ever and the check is `verified`.
- **The proof never expires.** `Proven` is `proven_hash == plan.Hash`. A later migration of the app that changes a
  policy (not the map) leaves the login blind and still "proven". Every deletion after that is `verified` at zero.
- **Where RLS does not apply to the login, nothing is proven at all.** A login registered against a replica that lags,
  a staging copy or an empty database with the same schema; a map that names a column of the right type that never
  holds the organisation's id; a `text` column that stores the id in upper case or without hyphens (`tenant.String()`
  is lower case, the comparison is exact): each counts 0 and is `verified`.

Fix: a check that counts zero is `verified` only if the "before" count of the **same binding** (the `plan` run taken
at `pending_deletion`, same map hash, same login id) counted at least one row in every table that it now reports as
zero, or the organisation is known to have held none. Otherwise `unproven`. Cheaper interim: at check time run `Prove`
again against live organisations (it is already written) and require it for every RLS table, not any; and require
that `matura_tenant` in the app's database knows at least one live organisation before a non-RLS zero is believed.

---

## Medium

### M1. A failed cross-organisation probe does not cap the level
**Confirmed.** `internal/store/isolationlevel.go:203-223`. Order is Separate, Database, Probes. A latest kit run with
a failed `isolation/…/list-other` (a leak was observed) leaves "Separate storage" or "Database-enforced" on the tile,
with a note below that the test "is not counted". The guide promises it "never shows the higher level with a
footnote". Fix: `MarkFailed` on probes with a failed `isolation/` or `probe/` check caps the level at Door only and
changes the line to say a test found a problem on <date>.

### M2. A login that failed its test, or was never tested, is used anyway
**Confirmed.** `internal/store/datarun.go:432-446` and `352-353`, `internal/store/isolation.go:119` select the check
login with no condition on `status`. The test's codes (`superuser`, `bypassrls`, `owns-table`, `can-write`,
`can-truncate`) set `failing` and nothing else. ADR guard 10 ("the test refuses roles that can") and the changelog
("which Matura tests: not a superuser…") say more than the code does. Scenario: an operator registers the app's owner
login "for now"; maturad holds and uses an owner credential daily, and a superuser's zero needs no proof. Fix: jobs
take a login only with `status = 'ok'`; `untested` and `failing` give a failed run with code `login-not-tested` /
`login-refused-by-test`.

### M3. Organisation admins are always told that Matura does not count
**Confirmed by reading; not run.** `internal/store/datalifecycle.go:585`, `605-606`. `TenantAppData` runs in the
tenant's scope and reads `app_data_login`, whose only policy is `operator_only` (migration 0100, line 78). The query
returns no row, so `checked` is always false. The only test (`internal/api/data_test.go:246`) asserts `false` after
the login was deleted, so it cannot fail. Also, when fixed: the filter is `status <> 'failing'`, which counts an
untested login as "checked", while the field's comment says "registered and proven". Fix: read the fact in an operator
scope after the caller is authorised (as `PublicLevels` does), with `status = 'ok'`, and test with a login present.

### M4. The new default changes existing apps on upgrade, without a manifest change
**Plausible.** `internal/store/manifest.go:327-332` (`AutoReady` is true for an empty setting),
`internal/store/bindings.go:478-483`, `523-551`. A stored manifest with Postgres, only `shared`, manager `app` and no
`ready` field was app-confirmed yesterday. After the upgrade its `requested` bindings are marked `ready` within
seconds, new ones are born `ready`, and the event is `ready`, never `requested`. An app that seeds an organisation
when it sees `requested` (or on its own schedule before `:ready`) now has users let in before the seed, and may never
see the event it waits for. The changelog says so, but the operator gets no list of the apps affected. Fix: on
upgrade treat an empty stored setting as `app`, and write `auto` only when a manifest is applied after the upgrade;
or keep the default and add a readiness control that lists the apps whose behaviour changed.

Related, operational: an app that integrates nothing (which `auto` now allows) never calls `:deleted`, so every
organisation that used it stays `deleting` until an operator vouches per binding. Say so where `ready: auto` is
documented.

### M5. The auto-ready repair loop can starve
**Confirmed.** `internal/store/bindings.go:516-523`. The SQL selects `requested` + `app` + `shared` bindings whose
`ready` is not `app`, ordered by `updated_at`, `LIMIT 100`. It does not test what `AutoReady` tests in Go (the
service's only mode is `shared`; one manager; for `main` declared under `services` it reads `tenancy.ready`, which is
empty). Bindings of app-confirmed services that fail the Go test are selected every round and never leave. With 100
such bindings older than the real candidates, no auto-ready binding from before the upgrade is ever repaired, and
each round runs 100 transactions for nothing. Fix: move the full condition into the SQL (`jsonb_array_length(modes) =
1`, managers), or page by `(updated_at, id)` past rows that were looked at.

### M6. A fixed one-minute budget: large databases can never be verified, and are scanned again every hour
**Confirmed (budget), plausible (size at which it bites).** `internal/placement/data.go:29`, `113`, `171`, `192`;
`internal/datamap/sql.go:316-351`; `internal/store/isolation.go:56-58`.

- A check is one transaction over every table with 60 s in total (isolation: 120 s). The ADR's own timing is about
  0.9 s for a 10-million-row child table. Sixty such tables never finish. The binding is then held as `check failed
  (sqlstate)`, retried hourly for ever, each retry a minute of sequential scans on the production database. Nothing
  resumes where the last run stopped.
- The isolation quality counts (`isoNullStmt`, `isoUnknownStmt` with a `::text` join, `isoOrphanSoftStmt`,
  `isoCrossStmt`) are full `count(*)` with no `LIMIT`, unlike the function counts. A failed isolation run is retried
  after one hour (not the period), so a database too large for two minutes gets two minutes of full scans every hour.
- All counts of a run share one `REPEATABLE READ` transaction, so `ACCESS SHARE` on every mapped table is held until
  the end. An app migration's `ALTER TABLE` waits behind it, and the app's own queries wait behind the `ALTER`: up to
  one or two minutes of stall, daily. `lock_timeout` bounds only Matura's own wait.

Fix: one short transaction per table for the quality counts and for `check` (a consistent snapshot across tables buys
nothing for a zero test); cap the quality counts with `LIMIT cap+1` as the function counts are; make the budgets
settings and back off repeated time-outs (1 h, 2 h, … 24 h); record a resumable position.

### M7. `service-instances:write` is now three powers in one token scope
**Confirmed.** `internal/api/operatortokens.go:69`, `75-77`; `internal/api/bindingdeleted.go:28-36`;
`internal/store/datalifecycle.go:111-150`.

- **Override of a hold by a token.** `:data-deleted` with `override_hold` is reachable by a token. Approval and the
  delete login are person-only; the one decision that ends a deletion against Matura's own count is not.
- **Remove the check** (see H4).
- **A connection test to any private or loopback address.** `PUT …/logins/check` then `POST …/test` makes the API
  process open TCP to a chosen `host:port` and answers `unreachable`, `login-refused` or `connected`, with timing.
  That is a scanner for the internal network (Matura's own database and Keycloak's included) for anyone holding the
  token. Metadata and link-local are refused, at registration and again at dial time on the resolved addresses, which
  is right. Tenant admins cannot reach any of it.

Fix: `override_hold` needs `personalOperator`; removing a check login while a binding of the service is held needs it
too; rate-limit the test (one per login per minute) and consider an allow-list of networks
(`MATURA_DATA_LOGIN_NETWORKS`) for installations that want one.

### M8. An app can reset the hold's back-off at will
**Confirmed.** `internal/store/datarun.go:270-275`. Every `:deleted` sets `attempts = 0, next_attempt_at = now()`
before the "repeat within a minute" test, which only skips the claim row. An app that retries `:deleted` in a loop (a
plain retry-on-not-deleted SDK loop does this) gets one check per provisioner round: continuous minute-long scans of
its database, and the other data jobs wait behind it. Fix: do not touch `attempts` or `next_attempt_at` when the
binding is already claimed, or allow one reset per back-off interval.

---

## Low

- **L1. The proof is written to whichever login is registered when the run ends** (`datarun.go:562-566`, by app,
  service and purpose, not by `j.Login.ID`). A login replaced during a run inherits the old login's proof. Fix:
  `WHERE id = $loginID`. Confirmed.
- **L2. The vouch weighs the latest check without looking at its map hash or login** (`datarun.go:894-908`). A
  `verified` check from before a manifest change within the hour finishes the binding. Fix: require `map_hash` equal
  to the current one, else queue a new check. Confirmed.
- **L3. Printed grants can name the wrong object.** `Plan.Grants` adds policy tables as
  `joinTable(pc.schema, pc.table)` from the catalogue and `write` splits at the first dot (`grants.go:89`, `178`).
  A schema or table of another schema whose name holds a dot yields `GRANT SELECT … ON "a"."b.c"`. The same key
  collision exists in `catalog.relations`. Keep schema and table as a pair. Confirmed by reading; exotic.
- **L4. Identifiers may hold Unicode format characters** (`ident.go:28`: only `Cc` is refused). Right-to-left
  override, zero-width and line-separator characters pass, so a map shown for approval, or the `--` comments of
  printed grants, can read differently from what they are. No injection: everything is quoted and must exist in the
  catalogue. Refuse categories `Cf`, `Zl`, `Zp`. Confirmed.
- **L5. Session settings may name an extension's namespace** (`validate.go:156-161` refuses only `pg` and `pg_*`):
  `pgaudit.log`, `auto_explain.*`, `citus.*`, `timescaledb.*`. Most need a superuser and then fail the transaction,
  which holds the binding as "check failed". Keep a deny list or require the namespace not to be an installed
  extension's. Plausible.
- **L6. The password's fingerprint is written to the installation's audit log and its sinks**
  (`datalifecycle.go:208`, `226-227`; `secrets/ring.go:271-274`: 48 bits of SHA-256 over a salt and the password).
  For the generated secrets elsewhere that is harmless; here the password is chosen by a person, and the fingerprint
  lets a reader of the log test guesses offline if the salt is not secret (not verified). Use an HMAC under a key
  that never leaves the key manager, or omit it from audit entries.
- **L7. The level drops on a transient failure and can flap.** The latest run governs: one `failed` isolation run
  (database restarting) removes "Database-enforced" from every tile until the retry an hour later. With
  `MATURA_ISOLATION_CHECK_EVERY=720h` the jitter (up to 792 h) exceeds the 30-day freshness. Treat `failed` as "could
  not check" for up to 24 h while the last finished verdict stands, and cap the period at 648 h. Confirmed.
- **L8. Statements to the app's database outside `sql.go` and outside a bounded transaction**
  (`placement/data.go:339-351`): autocommit, no `statement_timeout`, and `t::regclass` for a missing table is
  reported as `unreachable`. The "before" count can also be taken twice when leadership changes between the lock and
  the insert (`datarun.go:372-395`: the binding row is locked but not changed, so the second taker's `NOT EXISTS` is
  not re-evaluated). Both harmless; tidy.
- **L9. Small mismatches.** `evidence.Parse` accepts a time up to 10 minutes ahead, `evidence.Current` only one
  minute, so such a record is "out of date" at first. The guide's "Getting a higher level" says "approve the map" for
  Database-enforced; the code does not need it. `RemoveDataLogin`'s comment (H4). Skipped `probe/…` checks do not
  lower the level (only `isolation/…` ids are looked at, `isolationlevel.go:367-378`); the guide says "no skipped …
  `isolation/` check", which is accurate but easy to misread.
- **L10. The launcher now reads the installation's audit chain on every load.** `PublicLevels` runs per app several
  queries and a `DISTINCT ON` over all `evidence.app-conformance` events with a JSON path filter and no index
  (`isolationlevel.go:156-158`, `529-561`; called from `portalapi.go:227`). Cache per app for a minute, or add an
  expression index. Plausible at scale.

---

## What a malicious or careless app author can still do (by design, say it plainly)

- Declare only its safe resources in `conformance.resources`: "in 1 kind of record" is then true and the tile says
  "Verified by probes". The "Not covered" list says "routes the app did not declare". Consider comparing the number
  of kinds with the number of mapped tables and showing both.
- Leave a table out of every schema the map names: coverage (`unmapped-table`) looks only at the map's own schemas
  (`plan.go:415-431`). A second schema with tenant data is invisible to both the check and the isolation run.

## API and compatibility

- Migration 0100 is additive (three tables, no change to existing ones), listed in `additiveMigrations`, RLS enabled
  and forced on all three, `data_run` split into a read policy for the organisation and an operator policy for
  writes: an organisation cannot write or delete runs, and cannot see runs of other organisations or isolation runs
  (`tenant_id` null). Confirmed by reading.
- Older maturad beside the new schema: it finishes `:deleted` unchecked and, when it leads the provisioner, runs no
  data job, so claims wait. Documented in the migration and the ADR. After a **rollback**, bindings already claimed
  (`retiring`, `data_deleted_at` set) finish only when the app calls `:deleted` again or an operator vouches; I did
  not find this in `docs/guide/upgrade.md`.
- `:deleted` with no body or without `report` behaves as before; `report` is validated strictly. Old apps are not
  affected. SDK changes not reviewed.
- Every new `/admin/v1` route is in `operatorTokenRoutes` or `operatorTokenNever`; approval and the delete login also
  check `personalOperator` in the handler.
- `app_data_login` is in `sealedColumns` with its own associated data, so a rewrap covers it; the password is never
  selected by `dataLoginCols`, never returned, and connection errors go to `operator_detail` only. pgx's parse error
  is replaced because it can quote the URL. Confirmed.

## Tests: gaps and tests that cannot fail

| Behaviour | State |
|---|---|
| `checked` for an organisation with a login present (M3) | The one assertion runs after the login is deleted: cannot fail |
| A policy scoped `TO` another role (H3, H5) | None |
| A service `rls` whose tables are all `app`, at the level (H2) | Engine test exists (`TestIsolationWithNoTableProtectedByTheDatabase`); no level test |
| Evidence posted for another app by a token; replay with a new time (H1) | Only "another app's record does not change this app" |
| Removing the login or the map while a binding is held (H4) | None |
| Map changed to `shared` / `keep` after a hold (H4) | None |
| A job with a `failing` or `untested` login (M2) | None |
| Repeated `:deleted` and the back-off (M8) | Only "no second claim row" |
| More than 100 non-auto `requested` bindings ahead of auto ones (M5) | None |
| Dial-time refusal of a host name that resolves to a refused address | Only literal addresses at registration |
| Two provisioners taking the same claimed binding | Isolation has `TestIsolationNeverOverlapsAndQueuesOnce`; checks have none |
| Stale proof after a policy change (H5) | None |
| `internal/datamap` Postgres tests | Skip without `MATURA_TEST_DATABASE_URL`: make sure CI sets it, or the engine's safety tests do not run |

## Good, briefly

- One file holds all engine SQL, one function quotes, every value is bound, the extended protocol is required, LIKE
  is escaped with a character no id or prefix can hold, and a test enforces the first rule.
- Reports and errors carry names, counts and SQLSTATEs only; Postgres's message text never reaches an organisation.
- `unproven` exists and a zero under RLS is not believed by default; the quality counts skip tables the login cannot
  see instead of reporting zero.
- Comments in printed grants are stripped of control characters; role names for grants are a strict pattern.
- Fail-closed choices: an unreachable database holds; an approval is bound to the hash and dropped on change; the
  vouch records the run, the totals and the reason in both logs.
- Addresses are checked at registration and again on every resolved address at dial time, and the checked addresses
  are the ones dialled.
- The level is computed, not stored, and the newest evidence governs.

---

## Resolution (2026-12-02, builder Opus 5.5)

All high and medium findings are fixed; the low ones are fixed except L8's second half and L10, which are explained
below. The decisions are in [ADR 0012 §18](../adr/0012-app-data-map.md#18-build-notes-the-reviews-fixes-2026-12-02).
Every fix has a test that runs against a real Postgres (throwaway containers); the tests marked *adversarial* are the
variants this review lists.

| Finding | Outcome | Where | Tests |
|---|---|---|---|
| H1 | **Fixed.** New token scope `app-conformance:<app slug>`; `evidence:write` records no kit run. Matura checks the app exists, `registered_hash` equals its own hash of the stored manifest (409; the fallback to `manifest_hash` is gone) and the run is at most 6 h old; it writes its own hash and who recorded it (`matura` in the record) and the level uses Matura's time and hash only. Customer words: "Verified by probes (reported)", "The operator of this service reported … Matura did not run this test itself." Residual trust stated in `isolation-levels.md` ("Who vouches for a kit run"): a holder of the app's token can still post a result no run produced; a per-app key would move that trust, not remove it, so it was not built | `api/readiness.go`, `api/operatortokens.go`, `store/operatortokens.go`, `store/isolationlevel.go` (`RecordKitEvidence`, `probesMark`, `levelWords`) | `TestAppConformanceEvidenceNeedsTheAppsScope` (adversarial: backup token, token of another app, kit token posting a restore test), `TestAppConformanceEvidence` (another app, another manifest, no registered hash, a 7-hour-old run), `TestIsolationLevelFromEvidence`, `TestIsolationLevelRule` (the poster's time, the poster's hash, a record without Matura's check) |
| H2 | **Fixed.** An isolation run passes only when every `rls` table is shown (`shown_tables == rls_tables`); `rls-untested` is `unproven`. The level needs at least one table the database protects per service; with some tables left to the app the line says "in *n* of the *m* tables" | `datamap/isolation.go` (`finish`), `store/isolationlevel.go` (`databaseMark`), `store/isolation.go` | `TestIsolationNeedsEveryProtectedTableShown` (adversarial: one table of five not shown), `TestMapNamesATableThatIsNotThere`, `TestIsolationLevelRule` ("an rls service whose every table the app protects"), `TestIsolationLevelWords` |
| H3 | **Fixed.** The check reads `pg_policy.polroles`, `polpermissive` and `polcmd` and compares, per protected table, the reading policies that apply to `runtime_role` with the check login's: a permissive policy for the runtime role only fails (`rls-role-policies`); a restrictive one for the check login only, or a condition that reads the role, is `rls-role-unproven`. The line says "the database login the app says it uses" | `datamap/isolation.go` (`rolePolicies`), `datamap/sql.go` | `TestIsolationComparesTheRuntimeRolesPolicies` (adversarial: `TO app_runtime USING (true)`; a strict policy for the check login and an old open one for the app; restrictive for the check login; `current_user` in a condition; PUBLIC still passes) |
| H4 | **Fixed.** Migration 0101 records on the binding, when it retires, the map hash and check login in force. While set, a claim is always checked; removing the login needs a person and a reason (also during the grace period) and is written to every affected organisation's log; a claimed binding whose login or map went away is taken by `NextDataJob` and held with a plain reason; the vouch needs an override. A check finishes a deletion only against a map a person approved (`unapproved` otherwise), so reshaping the map (`keep` every value, tables to `shared`) holds until a person approves. An apply that changes or removes a map during deletions writes `binding.data_map_changed` to those organisations' logs. **Decision for the owner:** "in force" means map **and** login when the binding retires; an app with a map and no login still finishes on its word | `store/migrations/0101_data_hold.sql`, `store/bindings.go`, `store/datarun.go`, `store/datalifecycle.go`, `store/apps.go`, `api/data.go` | `TestRemovingTheLoginDoesNotLiftTheHold`, `TestClaimedBindingWhoseLoginGoesIsHeldAgain`, `TestDroppingTheMapDoesNotLiftTheHold`, `TestReshapedMapNeedsApproval` (adversarial: `keep` of every value and the child table moved to `shared`), `TestDeletedWithAReportAndTheHold` (a token cannot remove the login) |
| H5 | **Fixed.** No more login-level proof: each check shows, per table under row-level security, that the login sees its rows (`proof`: `rows`, `before` with the same login id, map hash and policy fingerprint, or `other` from up to ten live organisations, else `none` and `unproven`), and every check needs to have seen a live organisation's row (`saw_live`), which catches an empty or lagging copy with no live rows, another organisation's database, and a column that never holds the id. The proof is made again in every run | `datamap/count.go`, `datamap/report.go`, `store/datarun.go` (`fillCheckEvidence`), `placement/data.go` | `TestEachTableIsShownInTheRun` (adversarial: a table whose policy is `TO` another role only, with the login's test proven on another table), `TestUnprovenUnderForcedRLS` (a policy changed since the before-count; an organisation the database does not hold; a superuser with no live rows), `TestCountAgentCanvasLike`, `TestLoginTestProvesWithRowLevelSecurity` |
| M1 | **Fixed.** A failed `isolation/` or `probe/` check in the latest run for the current manifest caps the level at Door only with its own line; a failure of another check only removes the probes mark | `store/isolationlevel.go` | `TestIsolationLevelRule` (leak; leak beside a passing database check; leak beside separate storage; a leak for another manifest does not cap), `TestIsolationLevelFromEvidence` |
| M2 | **Fixed.** Jobs use a login only with `status = 'ok'` (`login-not-tested`, `login-refused-by-test`), and check its powers again before each job; isolation checks are scheduled only for tested logins | `store/datarun.go` (`fillDataJob`), `store/isolation.go` (`dueIsolation`), `placement/data.go` | `TestJobsUseOnlyTestedLogins` (adversarial: untested, refused for `UPDATE`, given `BYPASSRLS` after a passing test, no isolation check with an untested login) |
| M3 | **Fixed.** The login's state is read in an operator scope after the organisation's own read; `checked` needs `status = 'ok'`. The test now asserts with a login present (false while failing, true once ok) | `store/datalifecycle.go` (`TenantAppData`), `api/data_test.go` | `TestDataLoginsApprovalsAndRunsOverHTTP` |
| M4 | **Fixed.** Verified with the code: a stored manifest is the normalised one, with `tenancy` always filled, so "never declared tenancy" cannot be told after storing. Applying a manifest now writes `ready: auto` out; an empty stored `ready` means `app`. Existing apps keep their flow until their manifest is applied again, and that apply's preview shows the change. Documented in `upgrade.md`, with the note on apps that never call `:deleted` | `store/manifest.go`, `store/bindings.go` | `TestStoredManifestKeepsTheAppConfirmedFlow`, `TestManifestReadySetting` |
| M5 | **Fixed.** The repair selects only `ready = 'auto'`, which `Normalize` writes only where it is allowed, ordered by `(updated_at, id)`: every row it finds is one it marks | `store/bindings.go` | `TestAutoReadyRepairIsNotStarved` (adversarial: 120 older bindings of an app with two modes and no `ready`) |
| M6 | **Fixed.** Configurable budgets (`MATURA_DATA_CHECK_BUDGET`, `MATURA_ISOLATION_CHECK_BUDGET`); statement time-outs cut to what is left; one table per transaction for counts and one statement per transaction for the isolation check (no lock held for the run); quality counts capped at 1000; a run that ends the budget is `unproven` (`budget`, "too large for the budget"), with the next check 1 h to 24 h later taking over the tables already found empty | `datamap/count.go`, `datamap/isolation.go`, `datamap/sql.go`, `store/datarun.go`, `placement/data.go`, `config/config.go`, chart | `TestCheckBudgetAndResume`, `TestIsolationBudget`, `TestCheckOutOfBudgetWaitsLonger`, `TestCheckBudgets`, `TestLockTimeout` |
| M7 | **Fixed.** `override_hold` needs an operator's own sign-in; the check login's routes need the new scope `data-logins:write`; removing a login deletions depend on needs a person and a reason; the test runs at most once per 30 s per login. The test still answers `unreachable` or `login-refused` (operators need them); with the narrow scope and the spacing it is no quick scanner. An allow-list of networks is recommended, not built | `api/bindingdeleted.go`, `api/data.go`, `api/operatortokens.go` | `TestDeletedWithAReportAndTheHold` (a token's override is 403), `TestDataLoginsApprovalsAndRunsOverHTTP` (`service-instances:write` refused, a second test 429) |
| M8 | **Fixed.** Only the first claim makes the check due and resets `attempts` | `store/datarun.go` (`claimBinding`) | `TestRepeatedClaimsKeepTheBackoff` |
| L1 | **Fixed.** The proof is written `WHERE id = <the login that ran>` | `store/datarun.go` | covered by the placement tests |
| L2 | **Fixed.** The vouch weighs only a check with the current map hash; otherwise it queues one | `store/datarun.go` | `TestDeletedWithAReportAndTheHold` |
| L3 | **Fixed.** A relation whose schema or name holds a dot is keyed by its quoted name, so it never shares a key or is taken for a map's table; a policy column of such a table is a note in the printed grants, not a wrong `GRANT` | `datamap/catalog.go`, `datamap/grants.go` | existing grants and catalogue tests |
| L4 | **Fixed.** Identifiers refuse Unicode `Cf`, `Zl`, `Zp` | `datamap/ident.go` | existing identifier tests |
| L5 | **Fixed.** Session settings of well-known extension and module namespaces are refused | `datamap/validate.go` | existing validation tests |
| L6 | **Fixed.** The fingerprint is no longer written to audit entries (the API still shows it to operators) | `store/datalifecycle.go` | |
| L7 | **Fixed.** A failed isolation run leaves the verdict before it for 24 h; `MATURA_ISOLATION_CHECK_EVERY` is at most 648 h | `store/isolationlevel.go`, `store/isolation.go`, `config/config.go` | `TestIsolationLevelRule` (within a day, two days on), `TestIsolationCheckEvery` |
| L8 | **Partly fixed.** The login's powers are read in a read-only transaction with a statement time-out, and `to_regclass` (a missing table is no longer `unreachable`). **Not a bug, left:** a second before-count on a change of leader writes a second `plan` run, read-only and harmless | `placement/data.go` | `TestLoginTest` |
| L9 | **Fixed.** The level uses Matura's time (the 10-minute and 1-minute skews no longer meet); the guide no longer says Database-enforced needs an approved map, and says plainly that skipped `probe/` checks do not lower the level | `store/isolationlevel.go`, `docs/guide/isolation-levels.md` | |
| L10 | **Deferred.** The launcher still reads the kit's latest record per app from the audit chain. Recommendation: a cache of `latestKitRuns` per app for a minute in the API, or an expression index on `(data #>> '{details,app}')` for `evidence.app-conformance`, built `CONCURRENTLY` by an operator on a large chain (a migration would lock `audit_event`) | | |

**The two "by design" points** (an app maker who declares few kinds of record, a table in a schema the map does not
name) are now said plainly in `isolation-levels.md`. **Test gaps not tied to a finding** (dial-time refusal of a host
name, two provisioners taking one claimed binding) were not added.
