# App data map

For developers who declare what their app holds, and for operators who check that a deleted organisation's rows are
gone. The exact rules of the manifest block are in
[ADR 0012 §3](../adr/0012-app-data-map.md#3-the-manifest-data-block); this guide is how to use what is built.

**What is built.** The manifest's `data` block (validated and stored by maturad, shown in the apply preview); the
read-only commands `matura data lint`, `plan`, `count`, `check`, `grants` and `delete --dry-run`; and, with a read-only
**check login** registered for the service, Matura counting by itself after an app's `:deleted` and holding the
deletion while rows remain (sections 9 to 12); the **isolation check**, which asks the database whether it keeps
organisations apart (section 13); the **deleting engine** with `matura data delete --confirm-org`, run by an
operator by hand (section 14); and **`matura data agent`**, the program that deletes by itself beside an app
(`delete.by: agent`; [its own chapter](data-agent.md)); and **maturad deleting by itself** (`delete.by: matura`, with a
registered delete login or, for shared storage Matura manages, the owner login it already holds; section 15);
**`matura data rls`**, which prints the row-level security statements for your own migration (section 16); and the
**export** of one organisation's rows, `matura data export` and the download an organisation's owner makes (section
17). An app with no map, or no registered login, is finished by its `:deleted` alone, as before.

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
| `delete.by` | `app` | Who deletes: `app` (your code, confirmed with `:deleted`), `matura` (maturad itself, section 15) or `agent` ([the agent](data-agent.md): the files roots and rows are deleted by `matura data agent` beside the app) |
| `delete.batch` | `1000` | Rows per transaction when Matura deletes, 100 to 10000 |
| `tenant.type` | `uuid` | How your organisation columns store the id: `uuid`, or `text` (`text`, `varchar`, `char`) holding the lower-case id |
| `schema` | `public` | Schema of the table names written without one |
| `session` | none | Settings set in every transaction, for your row-level security policies: `"matura.tenant_id": "{tenant_id}"`. Custom settings only (a dot in the name); the value is `{tenant_id}` or a short literal |
| `runtime_role` | none | The login your app's requests use: the isolation check (section 13) looks at what that login is |
| `protection` | `app` | What keeps organisations apart in these tables: `rls` (the database's row-level security) or `app` (your code only) |
| `app_export` | none | The address (https) of your app's own export, only with `delete.by: app`: Matura sends people there instead of exporting the tables itself (section 17) |
| `tables` | required | 1 to 500 tables that hold one organisation's rows each (section 3) |
| `shared` | none | Tables that are not one organisation's, each with a `reason`; with `column`, the organisation's row there is counted as kept (a tombstone); with `person`, the columns an erasure clears in a person's own row (section 18) |
| `people` | Matura's user id, `uuid` | How your person columns name a person (section 18): Matura's user id itself (`{"type": "uuid"}` or `"text"`), or your own id of a person in a table of people (`{"table": "app_user", "column": "id", "matura_id": "matura_sub", "type": "text"}`) |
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
reason), `export: false`, `secret` (columns never exported nor read by Matura's logins), `person` (what erasing one
person does to the organisation's rows that name them: section 18).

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
  --dry-run` is the same count in the order of a deletion, with the refusals of a deletion (section 14).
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
| `foreign-key-from-outside`, `cycle` | noted | A deletion refuses the map (section 14); checking is not affected |
| `cascade` | noted | A foreign key that cascades, or sets null or a default, from rows the map does not tie to the organisation. A deletion first checks that no such row points at the organisation's rows; where row-level security hides that table from the login, it refuses the map. From a table with a `keep` rule it refuses the map whatever the link: the kept rows would be deleted or changed |
| `keep-blocks-parent` | noted | A table with a `keep` rule has a foreign key without an action on delete to a table whose rows a deletion removes. A deletion refuses the map: the kept rows would stop it. Drop the key, or keep nothing in that table |
| `parts-differ` | noted | A table that inherits from a mapped one (or a partition the map names by itself) has another rule in the map than that table, is `shared`, or lies in a schema the map does not name: deleting from the one reaches the rows of the other. A deletion refuses the map: give both the same rule |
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
not hold more than it needs; `plan`: the map does not fit the database (the findings of section 7 are listed).
The write and ownership codes look at the mapped tables, the tables the map lists as `shared` and Matura's contract
tables. The test also says whether row-level security applies to the login, and whether the test **saw a row** among at most 20 live organisations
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
that changes the map removes the approval and must be approved again; the agent and Matura delete by an approved map
only (section 15).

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

## 14. Deleting with `matura data delete`

The engine that deletes an organisation's rows by the map. maturad runs it by itself for `delete.by: matura`
(section 15); an operator can run it by hand, for an organisation that is being deleted.

```sh
matura data grants --manifest manifest.json --purpose delete --role matura_delete --from-database   # as the owner
export DATABASE_URL='postgres://matura_delete:…@db.internal:5432/app?sslmode=require'
matura data delete --manifest manifest.json --tenant 6b1f… --dry-run
matura data delete --manifest manifest.json --tenant 6b1f… --confirm-org 6b1f… --progress run.json
```

**The delete login.** `grants --purpose delete --from-database` adds to the check login's columns the key columns a
deletion picks its batches by, `DELETE` on every mapped table, and `DELETE` on Matura's contract tables
(`matura_role_grant`, `matura_membership`, `matura_user`, `matura_workspace`) when they are there. A table without a key
needs `SELECT` on the whole table (a deletion goes by `ctid`; in a partitioned table, or one that others inherit from, by
the partition and the `ctid`). The login cannot insert, truncate or drop
anything; it can update, and read, only the columns a `person.clear` list names (section 18.4). Keep row-level security on: the map's `session` settings are set in every transaction of a deletion, so the
database itself refuses another organisation's rows, even if the map names a wrong column.

**`--confirm-org`** repeats the organisation's id: your statement that it is being deleted. Without it, or with another
id, nothing connects and nothing is deleted. This command does not ask maturad whether the organisation is being
deleted, nor whether the map is approved: check both on the operator pages first.

**What a deletion does**, in this order; any refusal comes before the first row is deleted:

1. Takes a lock for the organisation in that database (`busy` if another deletion holds it).
2. Compiles the map against the database as this login sees it. A finding that stops deleting refuses the run:
   `missing-table`, `missing-column`, `wrong-type`, `missing-foreign-key`, `parent-not-unique`, `unmapped-table`,
   `foreign-key-from-outside`, `cycle`, a `cascade` the login cannot see, a `cascade` from Matura's own tables to
   `matura_user`, a `cascade` that would delete or change rows a `keep` rule leaves, `keep-blocks-parent`, `parts-differ`, a key that cascades, or sets null or a default, into one partition of a table, `no-privilege` (no `DELETE`, no `SELECT` on a key column, or row-level security on
   `matura_membership` that applies to the login: it could then not tell which people another organisation shares).
3. Runs the cascade guards: a row the map does not tie to the organisation that points, by a key that cascades, at one
   of its rows refuses the run (`cross-reference`).
4. Counts every table (the dry run's answer).
5. Deletes table by table, children before parents, never relying on `ON DELETE CASCADE`. Each batch (`--batch`,
   default the map's `delete.batch`) is one transaction: a lock time-out of 10 s, a statement time-out of 30 s, the
   `session` settings, one `DELETE` whose condition names the organisation both in the part that picks the batch and in
   its outer `WHERE`, and a commit. `--pause` (50 ms) between batches. A table is done when a batch deletes nothing.
   `keep` rows and `shared` tables are never deleted. Matura's contract tables go last: role grants, memberships with
   the people no other organisation has, workspaces; the `matura_tenant` row stays.
6. Counts again. Only zero everywhere apart from kept rows, by a login shown to see the rows, is `deleted` (exit 0).

| Result | Meaning |
|---|---|
| `deleted` | Every mapped and contract table counts zero beyond its kept rows |
| `rows_remain` | Rows are counted after the deletion (the app may still be writing): the tables are named. Run it again |
| `unproven` | Zero, but nothing showed that the login sees the rows (as for `check`): give `--prove-with` another live organisation |
| `running` | `--budget` ended between two batches. Run it again |
| `failed` | Refused (`confirmation`, `login`, `plan`, `busy`, `cross-reference`), or stopped: `lock-timeout` (a batch ran into a lock five times, 1 s apart), `count-guard` (a batch would delete more than was counted to delete plus the larger of a batch and 1 %: it is rolled back), `interrupted`, `sqlstate` with the constraint's name, `unreachable` |

**Stopping and going on.** What was deleted stays deleted; a deletion cannot be undone. Ctrl-C stops between two
batches. Running the same command again counts again and deletes what is left: it needs nothing from the run before.
`--progress FILE` writes the report after every batch, so that a stopped run leaves a record of what it deleted. The
report holds table names, counts, times and codes, and never a row's value, the database's address or Postgres's error
text.

**What a map cannot protect against.** A map that names the wrong column of the right type deletes the rows that column
ties to the organisation. Row-level security with the `session` settings, the dry run's counts and the isolation check
are the answers; read the dry run before you delete. Rows the app writes after a table's turn are not deleted by that
run (the count after shows them); rows of a `link: soft` table written after their parent was deleted can no longer be
tied to the organisation.

## 15. Matura deletes: `delete.by: matura`

With `delete.by: matura` you do not delete an organisation's rows yourself and you do not call `:deleted`: once the
organisation's grace period is over (it is `deleting`) and its binding `retiring`, maturad's provisioner runs the engine
of section 14 by itself, in turns, and finishes the binding only after a count of zero. It works for Postgres services
the app manages (`manager: app`) and for shared storage Matura manages (`shared` + `platform`).

**What the operator sets up, once per app and service:**

1. **Approve the map** (section 12). Without an approval, or after a manifest changed the map, nothing is deleted and the
   binding waits with "the data map of main awaits an operator's approval" (or "changed since an operator approved
   it").
2. **The login.** For `shared` + `platform` there is nothing to do: Matura uses the owner login it holds for the app's
   shared database. For `manager: app`, make a delete login with `matura data grants --manifest manifest.json --purpose delete
   --role NAME --from-database` (section 14), then register and test it, from your own sign-in (a token cannot):
   `PUT /admin/v1/apps/{app}/data/{service}/logins/delete` with `{"host", "port", "database", "username", "password",
   "sslmode"}`, then `POST …/logins/delete/test`. The test refuses a superuser, a login that bypasses row-level
   security, owns a mapped table, or can truncate, insert or create; Matura uses only a login whose test passed, and
   looks at its powers again before every turn. Register the database's **direct** address, not a connection pooler:
   a deletion holds a lock for the organisation on its own session, and a turn that finds a pooler in between is
   refused before it deletes ("answers through a connection pooler").
   Where the map has a `person.clear` list, this login can also read and overwrite those columns; if that is more than
   you want maturad to hold, say `delete.by: agent` (section 18.4).

**What happens.** At most one turn a provisioner round: the turn connects (one connection of its own, closed afterwards),
compiles the map, refuses if the plan is not the approved map, counts, deletes for at most 30 seconds, counts again. A
deletion that is not done goes on at the next round, also after a restart of maturad: the engine needs nothing but the
database's state. A turn that goes on counts a table an earlier turn already counted only up to 1,000 batches, the most
one turn deletes of a table, so the time a turn takes does not grow with the organisation. Until the last turn the
rows its report gives for a larger table are worked out from the earlier count; the first count, the last turn's count
and the count after it are exact. Tables with a `keep` rule are counted in full in every turn. The binding says `waiting_for: matura` while it deletes. Each turn is a run of kind `delete` (runner
`matura`) with its report; the turns of one deletion add up. The deletion that ends with a zero count, proven as for a
check (section 10: this deletion's own counts, or another live organisation's rows, show that the login sees each
table), is `final`; the organisation's audit log gets `binding.data_deleted` with the totals, the rows deleted, the map's
hash and version and `runner: matura`; an app-managed binding is `deleted` at once, a shared one after the placement
step (which drops nothing in shared mode).

**When it stops.** Anything other than `deleted` or "budget ended" holds the binding, as a check's hold does: its error
begins `data held (check): ` with a line of codes (for example "the database refused a statement of the deletion
(SQLSTATE 23503); see the report; where: public.note (constraint note_notebook_id_fkey)"; the part after `where:` is
for operators, and is not in what the organisation or the app is told), the next turn comes after 1, 2, 4 … 60 minutes,
the app gets `matura.binding.data_held` once, and the deletion is on the operator's list of held deletions (**Deletions**,
**Held by Matura's count**; `GET /admin/v1/data-runs?held=true`) and on `MaturaAppDataHeld`. Fix the cause (approve,
register or fix the login, stop the app writing for the organisation) and the next turn goes on; or give your word on
purpose as for any binding (`…:data-deleted`). While Matura's latest turn did not end `deleted`, the word needs
`override_hold` and a reason, as it does while a count disagrees, and both are recorded.

**A database too slow for a turn.** The first turn counts every table in full, and so does the last one after it
deleted; one statement may take as
long as `MATURA_DATA_CHECK_BUDGET` (default one minute), and the whole turn 30 seconds more than twice that. Where
counting takes longer, a turn deletes nothing and the line says so ("takes longer than a turn of the deletion
allows"); Matura then tries again only after an hour, doubling to a day. Give the tables an index on the
organisation's column, raise `MATURA_DATA_CHECK_BUDGET`, or delete with `matura data delete` (section 14) and give
your word. The provisioner's other work (a suspension, a password) waits behind one turn at most.

**Changing `delete.by`.** Who deletes is fixed when an organisation's deletion begins. A manifest that changes
`delete.by` afterwards applies to deletions that begin later: one that began as Matura's is held ("said that Matura
deletes when this deletion began") until the map says `matura` again or an operator gives their word, and one that
began as the app's stays the app's.

**The app's `:deleted`** for such a service is recorded as a claim and changes nothing. An app that still writes for a
deleted organisation makes a deletion end with rows left or stop at the count guard; that the app stops writing once it
received `tenant.deleting` is its part.

**During an upgrade.** A maturad older than this release never runs these turns: it waits for the app's `:deleted` as
before. Finish the upgrade of every replica before you rely on Matura deleting.

## 16. Row-level security: `matura data rls`

If your tables carry the organisation's id, the database can refuse another organisation's rows even when a query
forgets its filter. `matura data rls` prints the statements for that, from the map. It never runs them: the schema is
yours, so the statements go into your own migration.

```sh
matura data rls --manifest manifest.json > rls.sql
```

For each table the map says the database protects (`protection: rls`, on the service or on the table) it prints:

1. a policy `matura_tenant_isolation` that lets a session see, and write, only the rows of the organisation named by the
   setting in `session` whose value is `{tenant_id}`. A table with the organisation's column compares it; a table
   reached through a parent follows the chain up to it (`EXISTS (SELECT 1 FROM parent …)`); a table with a prefix
   (`starts_with`) compares the prefix. A session that never set the setting, or set it empty, sees nothing;
2. `ENABLE ROW LEVEL SECURITY` and `FORCE ROW LEVEL SECURITY`, so that the policies bind the table's owner too.

Tables whose `protection` is `app` get nothing; they are listed in a comment. Every name is quoted. You can run the
statements again: an existing policy of that name is dropped and made again, and `ENABLE` and `FORCE` repeat without
harm. Your app must start every transaction with `SELECT set_config('<setting>', '<organisation id>', true)`: an app
that does not will see no rows. Matura's own tables (`matura_*`) are not in the map and not in the statements.

Two things the statements cannot do for you. The login your app's requests use must not be a superuser, must not have
`BYPASSRLS` and should not own the tables (`ALTER ROLE … NOBYPASSRLS`); and background work that has to see every
organisation needs a second login of its own, which is your design (the policies above bind both).

**Checking a database: `matura data rls --check`** is `matura data isolation` (section 13) under the name people look
for. With the check login and the organisations to try, it reports a table without enabled or forced row-level
security (`rls-off`, `rls-not-forced`), a table with no policy (`no-policy`), a login that bypasses the policies
(`runtime-superuser`, `runtime-bypassrls`, `runtime-owner`; name it in `runtime_role`), and, with two organisations
that hold rows, whether a session set to one sees only its rows. It reads only. Exit 0 only for `passed`.

## 17. Exporting an organisation's data

Matura's own export of an organisation (technical specification §14.1) lists *where* an app keeps data. The map lets
Matura also export the data itself: the organisation's rows of every mapped table, one file per table.

**What is in it.** A zip with one file per table of `tables` (named `schema.table.ndjson`: one JSON object per line,
the table's columns in their order) and `manifest.json`: for each file the table, the columns, the rows, the bytes
and a SHA-256, and the tables left out with the reason. Rows are read with the same condition as a count, in one
read-only transaction, so the files agree with each other. Rows of other organisations are never read.

**What is left out.**
- A table with `export: false` (give a `reason`; the manifest repeats it).
- A column named in the table's `secret` list: it is not in the statement, so it cannot leave, whoever the login is.
  The manifest names the column it left out, never a value. Mark a column secret when the database holds it but the
  organisation should not receive it (an encrypted key, a token's hash). A column holding JSON is exported whole: a
  secret inside it is not found by a map. A secret column cannot be the one that holds the organisation's id, the keep
  column, or a parent's linking column (the map is refused with 422).
- Files, objects and keys outside Postgres (`files`, `objects`, `keys`), and Matura's contract tables, which the tenant
  export covers.
- With `delete.by: app` and `app_export: "https://…"` in the map, Matura does not export: it sends the person to the
  app's own export (the answer is a link). Use this when the app's export is richer than the tables, as
  AgentCanvas's is.

**The size cap** is the tenant export's: 64 MiB of rows. An export that would pass it stops and says so; nothing is
kept. Export a larger one with the command line and `--max-bytes`.

**The export login.** The check login reads key columns only, so an export needs a login of its own, the third purpose,
`export`: it may read every column of the mapped tables except the secret ones, and nothing else. It cannot write.

```sh
matura data grants --manifest manifest.json --purpose export --role matura_export --from-database
```

(`--from-database` is needed: the columns come from the database.) Run the statements as the owner. Then register and
test it from your own sign-in (a token cannot): `PUT /admin/v1/apps/{app}/data/{service}/logins/export` with the same
body as the other logins, then `POST …/logins/export/test`. The test refuses a superuser, a login that bypasses
row-level security, owns a mapped table, or can write. Where the app has row-level security, the policies apply to the
export login like to any other: the `session` block lets it see the one organisation it exports.

**The approved map.** maturad exports only by the map an operator approved (section 12), as it deletes: the map alone
says which rows are an organisation's. After a manifest changed the map, exporting waits until a person approves it
again. A map that links to the app's own export (`app_export`) needs no approval for that: Matura reads nothing.

**No rows, or not seen?** A table without a row of the organisation proves nothing where row-level security applies to
the login: its policies may hide the rows. Matura then looks for one row of another live organisation in that table.
When that shows no such table to be readable, nothing is exported. The same holds when the whole export has no row and
no other organisation's row was seen either, and when it has none and the organisation has storage of its own, which
the registered login may not reach. Tables that stay unproven beside others that are proven are named in the manifest
(`unproven_tables`).

**By command line** (an operator, with the export login's address):

```sh
export DATABASE_URL='postgres://matura_export:…@db.internal:5432/app?sslmode=require'
matura data export --manifest manifest.json --tenant <id> --out ./export-acme
```

It refuses a folder that already holds files, writes the files with mode 0600, and takes away what it wrote if it fails
or passes the cap. `--json` prints the manifest. `--sample-org ID` (repeatable) names another organisation that has rows,
for the proof above; an export in which nothing was shown to be readable prints `NOT PROVEN` with the tables, keeps
nothing and exits with 3. The command reads the manifest you give it and does not know which map an operator approved:
compare the hash it prints with the approved one before you hand the files on.

**By the API.** An owner of the organisation (and an operator with access) asks, and receives the zip; nothing is
stored on the server:

```
POST /v1/tenants/{tid}/apps/{app}/data-export            {"service": "main"}   (the body is optional)
POST /admin/v1/tenants/{tid}/apps/{app}/data-export      (an operator's own sign-in; never a token)
```

Answers: 200 with the zip, or JSON with a `link`, or JSON with `"empty": true` and the manifest when the organisation has
no row in the exported tables (the header `Matura-Export-Unproven-Tables` counts the unproven ones); 409
`export-unapproved` when no operator approved the map as it is now, `export-unavailable` when no tested export login is
registered; 413 `export-too-large`; 429 `export-busy` (two exports run at a time); 502 `export-unproven` or
`export-failed`. The answers name no server of the installation. Each export is written to the organisation's audit log
(`app.data.exported`, with the tables, rows and bytes, never a row), and each one that was refused for the map or
failed as `app.data.export_refused` with the code.

## 18. Erasing a person inside your app

When a person is erased in Matura (they delete their account, an operator erases them, or a directory deletes them),
Matura erases what your app holds about them by the same map, one organisation at a time, and keeps a report per app
with the erasure. Your app hears `membership.removed` and `user.deleted` as before.

### 18.1 Marking person columns

```json
"people": {"table": "app_user", "column": "id", "matura_id": "matura_sub", "type": "text"},
"tables": [
  {"name": "personal_token", "column": "org_id", "person": {"column": "user_id", "erase": "delete"}},
  {"name": "conversation", "column": "project_id", "parent": "project", "person": {"column": "user_id", "erase": "delete"}},
  {"name": "project", "column": "org_id", "person": {"column": "created_by", "erase": "clear", "clear": ["created_by"]}},
  {"name": "comment", "column": "project_id", "parent": "project", "person": {"column": "author", "erase": "clear", "clear": ["author_name"]}}
],
"shared": [
  {"name": "app_user", "reason": "people", "person": {"column": "id", "erase": "clear", "clear": ["email", "display_name"]}}
]
```

| Mark | What erasing person P does in organisation O |
|---|---|
| `"erase": "delete"` | Deletes O's rows of the table whose `person.column` names P (what `keep` keeps stays). Use it only for rows that are P's alone: tokens, sign-in state, memberships, private conversations |
| `"erase": "clear", "clear": [...]` | Sets the listed columns to null in O's rows that name P, and keeps the rows. Use it for rows other people use: a project P made forgets who made it, a comment keeps its text and loses the author's name |
| `person` on a `shared` entry | Only `clear`: P's own row of a table of people is never deleted (other organisations' rows point at it), its personal columns are cleared |

`people` says what the person columns hold. Without it they hold Matura's user id (the token's `sub`) as `uuid`.
With a table of people they hold your own id, found through `table.matura_id`; that table must be a `shared` entry,
and both its columns need a unique index of their own.

Refused when the map is applied (422): `erase: delete` on a `shared` entry; a `clear` list that names the entry's
organisation column, its `keep` column, a column a child table links to, a `files` column, or the people table's
`column` or `matura_id`; `people` without any mark. A change of a mark, a `clear` list or `people` shows in the
manifest preview as "changes what erasing a person removes" (`effect: erasure`) and, like any change of the map,
needs the map approved again.

### 18.2 What is erased, and what is not

- **Only P, only O.** Every statement names O's condition (the same as a deletion's) and P. P's rows in another
  organisation are erased by that organisation's own run; other people's rows are never touched.
- **Every organisation P ever belonged to**, including one P had left, gets a run, for each service whose map marks a
  person. Organisations being deleted (or deleted) get none: their deletion removes their own rows.
- **P's row of a shared table of people is cleared even when no organisation of P is left.** An organisation's
  deletion never touches `shared` tables, so when no organisation's run reaches your database (every organisation
  through which P used your app is being deleted or deleted, or its binding is retiring), Matura makes one run of the
  **shared rows only**: it clears P's row of every `shared` entry with a `person` mark, names no organisation, and
  touches no row of `tables`. It is keyed by P's Matura id as every erasure is (directly, or through
  `people.table`'s unique `matura_id`), runs by the approved map with the registered login (or the owner login), and
  takes a lock of P rather than of an organisation. The same happens when an organisation's run ends `superseded`
  because the organisation started being deleted before the run's turn. A map without a `person` mark on a `shared`
  entry gets no such run.
- **Rows the map does not mark stay.** A foreign key from a mapped table to your table of people (or to
  `matura_user`) whose column is not marked is reported in every erase report as `person-unmarked`.
- **Free text cannot be found by any map.** A name typed into a comment, an address pasted into a document, a mention
  inside a JSON value or a model's memory stays. Say so to your customers, and erase such text with your own code if
  you need to.
- Matura's own contract tables (`matura_user`, `matura_membership`, `matura_role_grant`) are the change feed's: the
  SDKs apply `user.deleted`, `membership.removed` and `grant.revoked`.

### 18.3 Who erases

The same as who deletes (`delete.by`):

| `delete.by` | The erasure |
|---|---|
| `matura` | maturad's provisioner, with the delete login (or the owner login for shared + platform storage), by the approved map only, one turn a round. A turn that does not end `erased` is **held**: it is tried again after 1, 2, 4 … 60 minutes and shows in the operator's list of held runs |
| `agent` | [`matura data agent`](data-agent.md) lists the runs that are due at every pass (`GET /v1/apps/{app}/data/erasures`), runs them with the map maturad holds and its own login, and sends the engine's report (`POST /v1/apps/{app}/data/erasures/{run}:report`). maturad takes `erased` as the agent's word only by the map as it is now and as approved; a report by another map is recorded as a held turn (`map-changed`, `unapproved`). A run no agent has taken for a day shows in the operator's held list |
| `app` | Your own code, on `user.deleted` and `membership.removed`. The run is recorded as `notified`. You may send what you erased: `POST /v1/apps/{app}/users/{uid}:erased` with `{"report": {"counts": {"notes": 12}}}` (the same rules as `:deleted`'s report); the run becomes `claimed` |

The engine's guarantees are a deletion's: one direct connection (no pooler), the organisation's lock, batches,
time limits, a count before and after, the count guard, never partial success, a dry run, codes and no values in
errors. A zero under row-level security counts only once the login is shown to see the table's rows.

### 18.4 The delete login

Erasing by clearing needs `UPDATE` on the cleared columns, and `SELECT` on them (the engine looks whether a value is
still there; it never reads one). Postgres has no narrower privilege for that test, so the delete login could read
those columns if its password leaked. If that is more than you want maturad to hold, say `delete.by: agent`: the
login then stays beside your app and maturad never holds it. `matura data grants --purpose delete` prints both, and `SELECT` on the person columns
and the people table's two columns:

```sql
GRANT SELECT ("display_name", "email", "id", "matura_sub") ON TABLE "public"."app_user" TO "matura_delete";
GRANT UPDATE ("display_name", "email") ON TABLE "public"."app_user" TO "matura_delete";
```

Nothing else is updatable. What a run needs that the login lacks is a plan finding (`no-privilege`, `erasing: fails`),
found before any statement writes.

### 18.5 Findings that stop an erasure

| Code | Means |
|---|---|
| `missing-column`, `wrong-type` | A person, clear or people column is missing, or of another type family than the id it is compared with |
| `people-not-unique` | The people table's `column` or `matura_id` has no unique index of its own |
| `clear-not-null` | A column to clear is `NOT NULL` |
| `clear-key` | A column to clear is part of a key, or other rows point at it |
| `erase-cascade` | A foreign key with `ON DELETE CASCADE`, `SET NULL` or `SET DEFAULT` points at a table erased by deleting: it would change rows the map does not tie to the person |
| `erase-blocked` | A foreign key without an action on delete points at a table erased by deleting, from rows the erasure does not delete first (no person mark, `erase: clear`, or a `keep` rule): they would stop it |
| `parts-differ`, `cascade` | A table that inherits from a marked one has another rule in the map; or a foreign key that cascades, or sets null or a default, points at one partition of a marked table |
| `no-privilege` | The login lacks `DELETE`, `UPDATE` or `SELECT` the erasure needs; or row-level security applies to it on a shared table of people, where nothing could prove a zero |
| `person-unmarked` (noted) | A mapped table refers to a person without a mark: those rows stay |
| `person-unknown` (noted, in a report) | Your table of people (`people.table`) holds no row with the person's Matura id, and nothing was counted. Either they never used your app, or your code removed the row: rows that name them by your own id could then not be found |

With a table of people, **do not delete the person's row there when you hear `user.deleted`**: the erasure finds the
person's rows through it. Mark the table `shared` with `erase: clear`, and let the erasure clear it last.

A stored map that this release refuses (an older release accepted `erase: delete` on a `shared` entry) erases
nothing: the run is held with `error.code: map-invalid` until the manifest is corrected, applied and approved again.

### 18.6 Reading the reports

Operators: `GET /admin/v1/users/{uid}/data-erasures` (the runs of one erased person, with their reports),
`GET /admin/v1/data-runs?kind=erase` and `?held=true`. A report names the person by pseudonym
(`deleted-user-…`), never by id, address or name; per table it says `erase` (`delete` or `clear`), `counted`, `deleted`
or `cleared`, and `remaining`. A held run ends with an operator's own word, from their own sign-in and with a reason:
`POST /admin/v1/data-runs/{id}:vouch` (`{"reason": "…"}`), audited as `app.person_erasure_vouched` in both logs.

A run of the shared rows only has no organisation (`tenant_id` null in the run and empty in its report): its audit
entries (`app.person_erasure_requested`, `app.person_erased`, `app.person_erasure_held`, with `"scope": "shared"`) are in
the installation's log only, and organisations do not see it. With `delete.by: agent` the agent's listing marks it
`"shared": true` with the nil organisation id; an agent older than this release does not run it, and it shows in the
held list after a day. It ends `nothing_to_erase` (final, audited `app.person_erasure_nothing_to_erase`) when your
app's shared database is managed by Matura (`manager: platform`) and no binding of the service on that server is left:
Matura holds no storage of the app there and no login to it. With your own database (`manager: app`) the registered
delete login is used whatever the bindings' state; without one the run is held (`no-delete-login`).

