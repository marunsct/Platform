# App data map

For developers who declare what their app holds, and for operators who check that a deleted organisation's rows are
gone. The design and its exact rules are [ADR 0012](../adr/0012-app-data-map.md); this guide is how to use what is
built.

**What is built.** The manifest's `data` block (validated and stored by maturad, shown in the apply preview); the
read-only commands `matura data lint`, `plan`, `count`, `check`, `grants` and `delete --dry-run`; and, with a read-only
**check login** registered for the service, Matura counting by itself after an app's `:deleted` and holding the
deletion while rows remain (sections 9 to 12); and the **isolation check**, which asks the database whether it keeps
organisations apart (section 13). **Not yet built:** Matura or an agent deleting rows, and exports. An app with no map, or no registered login, is finished by its `:deleted` alone, as before.

## 1. Why

In the `shared` mode all organisations' rows are in the same tables, and only the app knows which rows are whose. When
an organisation is deleted, Matura waits for the app to say the rows are gone (`:deleted`) and has no way to check it.
The data map says, once, which tables hold an organisation's rows and how each row is tied to it. With it Matura can
count an organisation's rows at any time, with a login that can read nothing but key columns.

## 2. The block

`data` sits at the top of the manifest. `services` is keyed by the name of a Postgres service of the app that lists
the mode `shared` (`main` for an app with a `tenancy` section). A map for a `schema` or `database` mode service is
refused: there Matura drops the organisation's own namespace whole.

| Field | Default | Meaning |
|---|---|---|
| `version` | required | `1` |
| `delete.by` | `app` | Who deletes: `app` (your code, confirmed with `:deleted`), `matura` or `agent` (used from a later release) |
| `delete.batch` | `1000` | Rows per transaction when Matura deletes, 100 to 10000 |
| `tenant.type` | `uuid` | How your organisation columns store the id: `uuid`, or `text` (`text`, `varchar`, `char`) holding the lower-case id |
| `schema` | `public` | Schema of the table names written without one |
| `session` | none | Settings set in every transaction, for your row-level security policies: `"matura.tenant_id": "{tenant_id}"`. Custom settings only (a dot in the name); the value is `{tenant_id}` or a short literal |
| `runtime_role` | none | The login your app's requests use: the isolation check (section 13) looks at what that login is |
| `protection` | `app` | What keeps organisations apart in these tables: `rls` (the database's row-level security) or `app` (your code only) |
| `tables` | required | 1 to 500 tables that hold one organisation's rows each (section 3) |
| `shared` | none | Tables that are not one organisation's, each with a `reason`; with `column`, the organisation's row there is counted as kept (a tombstone) |
| `files`, `objects`, `keys` | none | What you keep outside Postgres, shown to operators and customers |
| `outside` | none | At the top of `data`: what nobody in Matura can delete (`what`, and `who`: `app`, `customer` or `operator`) |

Matura's own contract tables (`matura_*`) are built in: do not list them.

## 3. A table entry

| Form | Write | A row is the organisation's when |
|---|---|---|
| Direct | `{"name": "project", "column": "org_id"}` | `org_id` is the organisation's id |
| Through a parent | `{"name": "workflow", "column": "project_id", "parent": "project"}` | the `project` row whose `id` (or `parent_column`) is `project_id` is the organisation's. A foreign key must exist; write `"link": "soft"` when there is none on purpose. Up to 8 links |
| Prefix | `{"name": "store", "column": "prefix", "starts_with": {"before": "org:", "separator": "."}}` | `prefix` is `org:<id>`, or starts with `org:<id>.`. The separator (`.` `:` `/` `\|` `#`) is required, so that one id never matches the start of another value |

Optional: `keep` (`{"column": "action", "in": ["delete_organization"]}`: rows a deletion leaves, such as the audit
entry that proves it), `protection` and `reason` (a table that differs from the service; `app` under `rls` needs a
reason), `export: false`, `secret` (columns never exported nor read by Matura's logins), `person` (for erasing one
person, later).

Names are identifiers: 1 to 63 bytes, no double quote, no dot inside a name, no control character. Upper case, spaces
and reserved words are fine; names are compared exactly and always quoted, so `Project` is not `project`.

## 4. Checking the block: `matura data lint`

```sh
matura data lint --manifest manifest.json     # or YAML; --json prints the normalised block
```

It validates the whole manifest as maturad does when it is applied, and prints each map's hash (`sha256:…`), which
names the map in reports. Exit 1 when maturad would refuse the manifest.

## 5. The login for checking

Create a login that can read the key columns of the mapped tables and nothing else:

```sh
matura data grants --manifest manifest.json --purpose check --role matura_check
```

prints `CREATE ROLE` and `GRANT SELECT (columns) ON TABLE …` statements. Run them yourself as the owner of the tables,
and set the password. Matura never runs them. With `--from-database` (and the owner's address in `DATABASE_URL`) the
command also reads the database and adds:

- the key columns of Matura's contract tables, when they are there;
- **columns of other tables that your row-level security policies read.** Postgres checks the counting login's
  privileges on what a policy's sub-select reads in another table (a policy of `workflow` that reads `project.state`
  needs `SELECT (state)` on `project`). Each such column is named in a comment. If you do not want to grant one, have
  the policy call a `SECURITY DEFINER` function instead.

The login is `NOSUPERUSER NOBYPASSRLS NOINHERIT` with at most 2 connections. Your policies apply to it as to any
login; the map's `session` settings let it see the one organisation it counts.

## 6. Running a check

The database address is never an argument: it comes from an environment variable (`--database-url-env`, default
`DATABASE_URL`) or a file (`--database-url-file`).

```sh
export DATABASE_URL='postgres://matura_check:…@db.internal:5432/app?sslmode=require'
matura data plan  --manifest manifest.json
matura data count --manifest manifest.json --tenant 6b1f…
matura data check --manifest manifest.json --tenant 6b1f… --prove-with <a live organisation's id>
```

- `plan` reads only the catalogue: the order a deletion would take (children before parents), each table's form, key,
  row-level security and index, and the findings below. Exit 1 when a finding stops counting.
- `count` counts the organisation's rows per table, in one read-only transaction, and changes nothing. `delete
  --dry-run` is the same count.
- `check` counts and gives a verdict. Exit 0 only for `verified`.
- `--json` prints the report: table names, counts, times and codes. It holds no row value, no column content and no
  text of Postgres's errors.

| Verdict | Meaning |
|---|---|
| `verified` | Every mapped table counts zero (apart from kept rows), the map covers the database, and the login is proven able to see rows |
| `rows_remain` | Some table still holds the organisation's rows |
| `incomplete` | Zero, but a table of the schema is in neither `tables` nor `shared` |
| `unproven` | Zero, but row-level security applies to the login and it has not been seen to read a row: wrong `session` settings would also give zero |
| `failed` | The database could not be reached, a statement timed out, or a finding stops counting |

**Why `unproven` exists.** Under forced row-level security a login whose settings do not satisfy the policies sees no
rows, and a count of zero then proves nothing. A login is proven when it has counted at least one row, in a table where
row-level security applies to it, with the same map: give `--prove-with` the id of a live organisation that has rows
(or `--proven` if you have already seen that). Kept rows count too: an organisation whose kept audit entries are still
there proves the login by itself. A login with no row-level security on the mapped tables needs no proof.

Each statement has a time limit (`--statement-timeout`, default 30 s) and a lock time-out of 10 s; a count blocked by a
lock fails with `lock-timeout` rather than waiting. Without an index that starts with the organisation column each
count reads the whole table (`no-index`).

## 7. Findings

| Code | Counting | Fix |
|---|---|---|
| `missing-table`, `missing-column` | fails | The map names something that does not exist (names are exact: check case) |
| `wrong-type` | fails | An organisation column is not of `tenant.type`; a prefix column is not text; a soft link's two columns differ in type |
| `missing-foreign-key` | fails | Add the foreign key, or write `"link": "soft"` |
| `parent-not-unique` | fails | `parent_column` needs a primary key or unique index of its own |
| `no-privilege` | fails | The login lacks `SELECT` on a column a count reads, or a policy reads: run the grants again with `--from-database` |
| `unmapped-table` | incomplete | Add the table to `tables` or `shared` |
| `foreign-key-from-outside`, `cycle` | noted | A later deletion by Matura would refuse the map; checking is not affected |
| `no-primary-key`, `policy-function`, `wide-grant` | noted | See the detail; `wide-grant` means the login can read more than it needs |
| `no-index` | warning | Counting this table reads all of it |

## 8. Changing a map

Applying a manifest whose map differs shows, in the preview (`matura app apply --dry-run`), a change
`data.services.<name>` marked `effect: deletion`, with the old and new hash and the tables added and removed. The apply
records `app.data_map.changed` in the installation's audit log.

## 9. Registering the login with maturad

In the portal: **Installation, Apps**, the app's page, **Data map and database login**: **Register login** (the password
goes in one field that is not shown again, kept only sealed by maturad, and is not stored by the page), **Test login**,
**Show grants** (prints the statements for a role name), **Remove login**, and **Run isolation check**. The commands below
do the same.

An operator registers the login, per app and service, so that maturad can count (the statements of section 5 make the
role first). The password is read from an environment variable or a file, never an argument:

```sh
MATURA_DATA_PASSWORD=… matura data login set  --app notes --host db.internal --database notes --username matura_check
matura data login test --app notes          # exit 0: the login can be used
matura data login remove --app notes        # refused while organisations' deletions depend on it (below)
```

The same calls are `PUT`, `POST …/test` and `DELETE /admin/v1/apps/{app}/data/{service}/logins/check`. A token with the
scope `data-logins:write` may register, test and remove a check login; a login that can delete (`--purpose delete`) is a
person's own decision. The test connects to the registered address, so one login is tested at most once every 30
seconds (429 otherwise). While organisations that use the app are pending deletion or being deleted with this check in
force, removing the login would let their deletions finish unchecked: only an operator's own sign-in removes it then,
with a reason of 10 to 500 characters (`DELETE …?reason=…` or `{"reason": "…"}`; 409 `data-held` otherwise), and the
reason goes to the installation's log and to each organisation's (`binding.data_check_removed`, `held: true`). The address may be private (it is an operator's entry, as a database server's is); link-local and cloud
metadata addresses are refused, again for each address the host name resolves to when maturad connects. The password is
sealed under the installation's key, shown only by its fingerprint, and covered by key rotation.

**The test** says, by codes and never by what the server wrote: `unreachable`, `login-refused`; `superuser`,
`bypassrls`, `owns-table`, `can-truncate`, `can-insert`, `can-create` (and for a check login `can-write`): Matura will
not hold more than it needs; `plan`: the map does not fit the database (the findings of section 7 are listed); and
whether row-level security applies to the login, and whether the test **saw a row** among at most 20 live organisations
of the app (`not-proven` means none was seen yet; the login is accepted). That the login works is all the test shows: a
check shows again, in each run and table by table, that the login sees the rows it counts (section 10).

**Only a tested login is used.** A job (a check, a before count, an isolation check) uses a login whose last test
passed; one never tested holds the deletion as "the check login has not been tested", one the test refused as "the
check login failed its test". Before each job Matura also looks again at what the login can do: a role given superuser,
`BYPASSRLS`, a table or a write privilege since its test is refused the same way.

## 10. What happens when an app says it deleted

1. The app calls `:deleted`. With a map and a check login, Matura records the claim (the app's optional `report` of its
   own counts is kept as the app's words) and leaves the binding `retiring`. When the organisation's deletion began,
   Matura noted the map's hash and the check login then in force: from then on the claim is checked even if the login
   or the map is removed later (below). An app that calls `:deleted` again does not make the check come sooner.
2. The provisioner counts the organisation's rows with the login, as `matura data check` does, each table in a short
   read-only transaction of its own (no lock on the app's tables is held for the whole run), within a time budget
   (`MATURA_DATA_CHECK_BUDGET`, one minute by default).
3. **`verified`** needs all of: nothing left beyond what `keep` and `shared` keep; the map covers the database; the
   login reads the app's live data (in this run it saw a row of a live organisation, or the count before the deletion
   did); for **every** table where row-level security applies to the login, this run showed that the login sees that
   table's rows (the organisation's own rows counted now, or by the count before the deletion with the same login, map
   and policies, or another live organisation's row in this run); and **a person approved the map as it is now**
   (section 12). A zero in a table where nothing showed the login sees rows proves nothing: the report lists the table
   (`unproven_tables`, and per table `proof`). `verified` finishes the binding (`matura.binding.deleted`).
4. Anything else holds it: `rows_remain` (the app must delete the rest), `incomplete`, `unproven`, `unapproved` (nothing
   left, against a map nobody approved), or `failed` (the database could not be reached, the login was refused, or the
   login or map in force was removed). The binding stays `retiring` with a reason (`waiting`), the app gets one
   `matura.binding.data_held`, the check is repeated after a minute, then 2, 4 … at most 60 minutes, and an app that
   finishes later leaves the hold by itself. A check that ran out of its time budget is `unproven` ("too large to count
   within the check's time budget"); the next one is an hour later, then 2, 4 … at most 24 hours, and it takes over the
   tables the earlier one found empty, so a large database is finished in parts. A deletion that is held does not finish
   the organisation.
5. Matura also counts once when an organisation is deleted (a "before" count, a plan: it shows on the **Deletions**
   page, and is what shows later that the login saw the organisation's rows), and when an operator asks
   (`matura data run`).

**What a hold survives.** While an organisation's deletion was begun with a check in force, its app's word does not
finish it by other means: removing the check login needs a person and a reason (section 9) and leaves the deletion held
("the check login registered when the deletion began was removed"); a manifest that drops the map holds it ("the data
map was removed"); a manifest that changes the map (a table moved to `shared`, a `keep` rule that keeps every row) drops
the approval, so the next zero is `unapproved` until a person approves the new map. Every such change is written to the
organisation's audit log (`binding.data_check_removed`, `binding.data_map_changed`). The way out stays the operator's
word with an override and a reason.

**The operator's word** (**Confirm data is gone**, `:data-deleted`) is the way out for an app that is gone. With a check
login it is weighed against the latest check made with the map as it is now: none in the last hour starts one (ask again
when it has finished); a verified one finishes the binding; anything else is refused with what was counted, unless the
operator overrides the hold on purpose with a reason, which is recorded in both audit logs with the run's id and what
remained. Overriding is a person's decision: an operator token is refused (403 `operator-person-only`). The customer's
report says that an operator confirmed the deletion while rows were still counted, without the reason.

## 11. Reports

Every run is kept with its report (the format `matura.data.report/v1`: table names, counts, times and codes; never a row
value, a column's content, a host name or a database's own error text):

```sh
matura data run     --app notes --tenant 6b1f… --kind check --wait   # queue a plan or a check, and print it
matura data runs    --app notes --tenant 6b1f…                       # a binding's runs
matura data runs    --held                                           # every held deletion
matura data report  --run <id>                                       # one report (exit 1 unless a check verified)
```

An organisation's owners and admins read its own reports, without what names the installation's servers
(`GET /v1/tenants/{tid}/apps/{app}/data/runs/{id}`), and see on **App access** what the app holds, who deletes it,
whether Matura counts, what is kept and what stays outside. Runs expire after 90 days; a run that ended a deletion and
the latest claim, vouch and check of each binding are kept with the binding.

## 12. Approving a map

In the portal: **Installation, Apps**, the app's page, **Data map and database login**, **Approve this map**. The dialog
shows the hash; confirm it and your name goes to the installation's audit log.

`matura data approve --app notes --manifest manifest.json` (or `POST /admin/v1/apps/{app}/data/{service}:approve` with
the hash) records that a person read the map. It is a person's decision: a token is refused. A check finishes a deletion
only against an approved map (section 10): what was counted, kept and left out is what a person agreed to. A manifest
that changes the map removes the approval and must be approved again; once Matura or an agent can delete, only an
approved map will be used for that too.

## 13. Isolation checks

The isolation check asks an app's database whether it keeps organisations apart. It uses the same map and the same
read-only check login as everything above, reads, and writes nothing.

```sh
matura data isolation --manifest manifest.json --tenant <id of an organisation> --tenant <id of another>   # your database
matura data isolation --app notes                 # what maturad last found, per service
matura data isolation --app notes --run --wait    # ask maturad for a new check and wait for it
```

The first form reads the database itself (`DATABASE_URL`, as in section 6), with the organisations you name. The others
ask maturad (`MATURA_URL`, `MATURA_TOKEN` with the scopes `data:read` and `data:write`). Exit 0 only when the result is
`passed`.

**What it looks at.**

| It looks at | Finding | It is a problem when |
|---|---|---|
| Every table of the map's schemas | `unmapped-table`, `unmapped-tenant-table` | The database has a table the map neither lists nor excuses. The second code says the table has a column called like an organisation's (`org_id`, `tenant_id`, or the one your map uses): it may hold organisations' rows that nothing protects |
| The map against the database | `map-mismatch` | The map names a table or column the database does not have, or a column of the wrong type |
| Each table the map says the database protects (`protection: rls`) | `rls-off`, `rls-not-forced`, `no-policy` | Row-level security is not enabled, is enabled but not forced (the table's owner then sees every row), or has no policy |
| The login your app runs as (`runtime_role`) | `runtime-superuser`, `runtime-bypassrls`, `runtime-owner`, `runtime-role-missing` | It is a superuser, has `BYPASSRLS`, owns a table or belongs to a role that does, or does not exist. Any of these goes round every policy |
| What sessions see (the function check) | `rls-leak`, `rls-open` | With the settings of one organisation a session sees rows of another; or with none set it sees rows at all |
| Organisation ids in tables the login can see whole | `null-tenant`, `unknown-tenant`, `cross-tenant-parent`, `orphan-rows` | Rows with no organisation, with an organisation the app's `matura_tenant` table does not know, a child that points at a row of another organisation, a row with no parent. The first two and the last are reported for you to judge (an audit log may hold rows with none on purpose); the third is a problem |
| The policies the app's login meets | `rls-role-policies`, `rls-role-unproven` | A policy that lets rows be read applies to `runtime_role` and not to the check login (what the check saw is not what the app sees: fails); a restrictive policy holds the check login and not the runtime role, or a policy's condition looks at the role itself (unproven) |
| What the check could not do | `rls-untested`, `count-failed`, `budget`, `rows-not-counted`, `check-skipped`, `runtime-role-unnamed` | Said plainly, with the table. A table that row-level security hides from the check login cannot have its null or orphaned rows counted, and is listed. A protected table where hiding could not be shown (`rls-untested`) makes the result unproven |

**The function check.** For up to ten of the app's organisations the check opens a read-only transaction, sets the
`session` settings of the map for that organisation, and counts, in each table the map says the database protects, the
rows that are the organisation's and the rows that are not (up to 1000, never a list). It also counts what a session
sees when the organisation's setting is left out. A table is shown to be protected only when one organisation's session
saw its own rows and none of another's while another organisation held rows there. The settings last for the
transaction and are gone with it: nothing is left on the connection and no other session is touched.

**Results.**

| Result | Meaning |
|---|---|
| `passed` | No finding says the separation is missing or could not be shown, and the function check showed hiding on **every** table the map says the database protects |
| `findings` | At least one finding marked `fails`: the separation is missing or broken in the place the finding names |
| `unproven` | Nothing wrong was found and not everything could be shown: in some protected table fewer than two of the sampled organisations hold rows, the login bypasses row-level security, the map has no `runtime_role`, the runtime role's policies cannot be compared, a count could not be made, or the time budget ended (`budget`, too large for the budget). It becomes `passed` when the missing thing is there; it is not a pass |
| `failed` | The database could not be reached, the login was refused, or a statement ran out of time |

The report keeps a result for every code (`pass`, `fail`, `unproven`, `noted`, `skipped`), the protection of each table
and the findings, with table names and counts. It holds no row, no column content, no organisation's id and no text from
Postgres's own error messages. What the map lists as `protection: app` is not looked into here: those tables are the
**declared exceptions** and are shown with their reasons.

**What a pass proves, and what it does not.** In plain words, for an operator or a customer:

- A pass says: *at the time of the check, the database, as the check login meets it, hid one organisation's rows from a
  session set to another, in the tables the app's maker said the database protects; none of those tables was open to a
  session that names no organisation; the login the app says it uses cannot go round the policies and meets no policy
  that lets it read more than the check login could; and no table with an organisation column was left out of the map.*
- A pass does **not** say that the app sets the right organisation on every request. A policy that is right protects
  nothing if the app sets the wrong organisation, or switches the policies off for some work. The conformance kit shows
  that from outside, for the endpoints the manifest names. The two are separate marks, and an app can hold one or both.
- It does not look at tables the map marks as protected by the app's own code, at data outside Postgres, at views, or
  at what the policies' functions read when a `SECURITY DEFINER` function hides it. It sees the database as one
  login does; it compares that login's reading policies with the runtime role's, and a condition that looks at the role
  makes it unproven, but what a `SECURITY DEFINER` function decides by role is not seen. That the app connects as
  `runtime_role` is the map's statement.
- It counts rows to compare them with organisations; it never reads their contents.

**When it runs.** Matura checks every app service that has a map and a registered check login once a day
(`MATURA_ISOLATION_CHECK_EVERY`, chart `maturad.isolationCheckEvery`: `off`, or 1 to 648 hours, so that with the spread
the next check comes within the 30 days a pass counts for; the time of each service is spread by up to 10 per cent either
way), again at once when the service's map changes, and when an operator asks. Only a service whose check login passed
its test is checked. One service has one check at a time, each statement has a 30 second time limit (cut to what is left
of the budget) and a lock time-out of 10 seconds, each count is a transaction of its own (no lock is held for the whole
check), the counts that look for null, unknown or orphaned ids stop at 1000 rows, and a whole check has a time budget
(`MATURA_ISOLATION_CHECK_BUDGET`, two minutes by default, chart `maturad.isolationCheckBudget`). A check that runs out of
it is `unproven` (`budget`) and waits for its next period; a check that could not be made at all is tried again within
the hour, and the verdict before it stands for a day. Each finished check is in the installation's audit log (`app.isolation_checked`:
the app, the service, the result and how many findings each code has).

**What an operator sees.** The metrics `matura_app_isolation_*` ([alerts](alerts.md)); the alerts
[MaturaIsolationCheckFailing](alerts.md#maturaisolationcheckfailing) (a check found a problem) and
[MaturaIsolationCheckStale](alerts.md#maturaisolationcheckstale) (none has passed for three days);
and the readiness control `install-app-isolation`, which is also on the trust page. `GET /admin/v1/apps/{slug}/isolation`
returns the latest result per service, whether it used the map as it is now, whether it is at most 30 days old, and
`database_enforced`, the database half of the level shown to customers; and `level`, the whole [isolation level](isolation-levels.md)
with the kit's evidence beside it. The portal shows it all on the app's page (**Separation between organisations**), with
buttons for the steps of sections 9, 12 and 13.

**Grants.** For the link check between two tables that each have an organisation column, the check login needs `SELECT` on
the foreign-key column too: `matura data grants --from-database` adds it, and a link it cannot read is reported as
`check-skipped`, not as clean.
