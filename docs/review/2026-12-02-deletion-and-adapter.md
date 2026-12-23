# Deleting an organisation's data in apps: facts, design and plan

*2026-12-02 · research, review and plan · branch `launch-readiness` · nothing was built, run or changed for this
document. It follows [plug-and-play](2026-12-02-plug-and-play.md), whose recommendations D1 to D8 are approved.*

The owner's question: "When I delete an organisation, does the app delete that organisation's data? If not, let's
create a set of code needed for apps that have their own DB and attach it to the app, an adapter that bridges the gap,
or find a better way to handle this."

## 1. Short answers

| Question | Answer |
|---|---|
| Does AgentCanvas delete an organisation's data when the organisation is deleted in Matura? | **No.** It closes the organisation (nobody can open it) and keeps every row, file and conversation. Matura then waits for ever: the organisation stays `deleting`, its keys are not destroyed, and Matura's own records about its people are not removed. |
| Does AgentCanvas have the code to delete an organisation? | **Yes, a complete one** (`services/offboarding.py`), with export and erasure of one person beside it. It is only reachable from AgentCanvas's own "delete organisation" button, which is switched off when Matura runs sign-in. Nothing connects Matura's event to it. |
| Who deletes app data in general? | Depends on the storage. Where Matura made a schema, a database or a cache user for the organisation, Matura drops it, but only after the app says "done". In shared tables, whoever manages them, **only the app** deletes rows. |
| What should we build? | A **data map** in the manifest (which tables hold an organisation's rows, and by which column), one engine in Matura that can count, delete and export by that map, and three ways to run it: by Matura itself, by a small Matura program beside the app, or by the app's own code with Matura checking the result. Details in section 4. |
| What does AgentCanvas change? | Recommended: about 50 lines that connect Matura's event to the deletion code it already has (package W0), plus the data map in its manifest so that Matura can check the result. A route with no code change exists (section 6.2) and deletes less well. |

## 2. What happens today when an organisation is deleted

### 2.1 The steps in Matura

| Step | What happens | Where |
|---|---|---|
| 1 | An owner or operator deletes the organisation. It becomes `pending_deletion` with `purge_after = now + grace`. The grace period is `MATURA_TENANT_DELETE_GRACE`, 30 days by default; an operator may pass `?grace_days=0…365`. Apps are told it is **suspended** (with `purge_after`), not that it is being deleted, and it can be restored. | `internal/store/lifecycle.go:72-87`; `internal/config/config.go:347`; `internal/api/handlers.go:296-308`; spec §5.3 |
| 2 | Every minute the purger looks for organisations whose grace period is over. Each becomes `deleting`: the event `tenant.deleting` goes to every app, pending invitations are revoked, support access ends, the assistant's data for it is purged, and **every binding becomes `retiring`** (`binding.retiring`, and `placement.retiring` for `main`). | `lifecycle.go:134-191`; `internal/store/bindings.go:222-253`; `internal/lifecycle/purger.go:126-140` |
| 3 | Matura waits for each app to say, per service, that the data is gone: `POST /v1/apps/{app}/placements/{tid}:deleted` or `…/bindings/{service}:deleted`. The contract says the app confirms by this call, not by answering the webhook. | `bindings.go:204-220`; contract §6 (lines 420-421), §7 (line 455) |
| 4 | For storage the app manages, that call alone marks the binding `deleted`. For storage Matura made, the call sets `data_deleted_at`, and only then does the provisioner pick the binding up and drop the storage. | `bindings.go:213-218`; `internal/store/placements.go:491`; `internal/placement/provisioner.go:347-356` |
| 5 | When no binding of the organisation is left in another state than `deleted`, the purger marks it `deleted` (`tenant.deleted`) and, in the same transaction, deletes Matura's own rows that identify its people (19 tables, plus memberships set `removed` and grants `revoked`), **destroys its keys** and disables its audit destinations. | `lifecycle.go:193-303`; `internal/store/tenantkeys.go:810-828`; spec §5.3, §9.2 |
| If an app never confirms | Nothing in step 5 happens. After 7 days the alert `MaturaTenantDeletionStuck` fires. An operator can vouch with `POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}:data-deleted`: this is the operator's word, recorded in the audit log, and checks nothing. No portal page offers it (I found no use of the call in `web/src`). | `lifecycle.go:389-446`; `internal/store/health.go:108-109`; `docs/guide/alerts.md:419-430` |

What stays in Matura after step 5, by design: the organisation's row (names are never used again), the bindings, the
audit log (its own retention), usage counters, accounts that may belong to other organisations, and backups (spec
§5.3, lines 516-517).

### 2.2 Who deletes the data, per kind of storage

| Storage | Who deletes | When | If nobody does |
|---|---|---|---|
| Postgres, shared tables, kept by the app (`shared` + `app`; AgentCanvas) | The app only | When it handles `tenant.deleting` | Rows stay for ever. The organisation stays `deleting` until an operator vouches |
| Postgres, shared tables, in a database Matura made (`shared` + `platform`) | The app only. Matura's `Drop` returns at once for shared mode ("the app already deleted the tenant's rows") | Same | Same. Note that Matura holds the owner login of this database and still deletes nothing |
| Postgres, a schema per organisation (`schema` + `platform`) | Matura: `DROP SCHEMA … CASCADE`, `DROP OWNED BY`, `DROP ROLE` | After the app's `:deleted` or an operator's vouch | The schema and its data stay; the organisation's login keeps working during `deleting` (spec §7.3, line 969) |
| Postgres, a database per organisation (`database` + `platform`, shared or dedicated server) | Matura: `DROP DATABASE … WITH (FORCE)` and the role. A database that other bindings also record is kept and only what the role owns is removed | Same | Same |
| Postgres, schema or database made by the app itself (`manager: app`) | The app | | Stays |
| Valkey, shared user (`shared`) | Matura unlinks every key under the organisation's prefix; the app's user stays | After `:deleted` or a vouch | Keys stay until they expire by themselves |
| Valkey, a user per organisation (`tenant`) | Matura deletes the user, then unlinks the prefix | Same | Same |
| Files, object storage, search indexes, queues, logs, other systems | Nobody in Matura. No driver exists (`rabbitmq` and `s3` are named as later kinds, spec §7.9.1) | | Stays |
| Backups of the app's database | Nobody. They expire by the operator's retention | | The data can be restored from them until then |

Sources: `internal/placement/postgres.go:552-613`, `internal/placement/valkey.go:618-656`, spec §7.3 step 5, §7.9.4
(`Drop`), §7.9.6.

Two things follow. First, in every case Matura **waits for a claim it cannot check**. Second, in the most common
case, shared tables, Matura does nothing at all even where it holds the login.

### 2.3 AgentCanvas

AgentCanvas keeps every organisation in one Postgres database of its own (manifest `matura/manifest.json`:
`modes: ["shared"]`, `managers: ["app"]`). An organisation there has the id of the Matura tenant, as text.

**What it does on Matura's events** (`apps/api/agentcanvas/services/matura.py`):

| Event | What AgentCanvas does | Lines |
|---|---|---|
| `tenant.suspended` (also sent when the deletion is requested), `tenant.deleting`, `tenant.deleted` | Sets a flag `matura_suspended` in the organisation's settings. Sign-in, tokens, deployment keys, share links and new runs are then refused. **No data is deleted.** | `_on_tenant`, 203-210; `OPEN_STATUSES`, 49 |
| `tenant_app.disabled` | Records that the app is off and deletes the organisation's memberships. The comment says "its data stays". | `_on_tenant_app`, 246-263 |
| Any | It never calls `:deleted`. The copy of the SDK it carries has only `changes` and `snapshot` (`vendor/matura/feed.py:33,39`). | |

So after the grace period: AgentCanvas's binding stays `retiring`, the organisation stays `deleting`, its tenant keys
are not destroyed, and Matura's step 5 never runs, until an operator vouches. If the operator vouches, Matura records
"data deleted" while all of it is still in AgentCanvas.

**The deletion code AgentCanvas already has.** `services/offboarding.py` (`OffboardingJob`, lines 177-379) deletes an
organisation completely: it stops running work, deletes conversations with their saved state in batches of 200,
long-term memories, each project with everything under it and its folder on disk, members' tokens and sign-ins,
policies, SCIM groups and the data key, pseudonymises people who belong to no other organisation, removes the audit
log except the two entries that prove the deletion, and leaves the organisation's row as a tombstone. It holds a lease
so that one replica works at a time, and every step can be repeated. It starts only when `organization.suspended_at`
and `delete_after` are set (lines 229-238), which only AgentCanvas's own `DELETE /v1/org` does, and that call answers
409 in Matura mode ("organisations are removed in Matura", `api/v1/org.py:422-423`). Beside it: an export of the
whole organisation as a zip (`services/org_export.py`) and export and erasure of one person
(`services/data_subjects.py`), also reachable only from AgentCanvas's own pages.

**What AgentCanvas holds of an organisation:**

| Kind | What | How the organisation is recognised |
|---|---|---|
| Its own tables | 61 tables listed in `db/rls.py:42-104` (`TENANT_TABLES`). 16 carry `org_id` directly: `project`, `org_policy`, `org_data_key`, `audit_log`, `audit_outbox`, `audit_anchor`, `personal_token`, `spend_cap_alert`, `scim_group`, `org_notifier`, `approval_notice`, `digest_notice`, `oauth_connection`, `oauth_flow`, `oauth_client`, `org_export`. The other 45 have no organisation column: they reach it through a parent (`workflow.project_id` → `project`, `thread.workflow_id` → `workflow`, `run.thread_id` → `thread`, and so on) | `org_id`, or a chain of parents up to `project.org_id` |
| Tables shared between organisations | `organization` (the row itself), `membership` (`org_id`, `user_id`), `app_user` (people), `rate_window` | `db/rls.py:106-111` |
| Files people attached | `stored_file.data`, bytes in the database | through `project_id` |
| Knowledge and search vectors | `knowledge_chunk`, `run_search` (pgvector, in the same database) | through parents |
| Conversations' saved state | LangGraph's checkpoint tables in the same database, made by the library, not in AgentCanvas's models (`adapters/langchain/persistence.py:179-197`) | by conversation id only; `thread` is the only index of what belongs to whom |
| Long-term memory | LangGraph's store tables, same database | a namespace that starts `org:<id>` (`offboarding.py:319`) |
| Project folders | One git repository per project under `workspaces_dir` on the API's volume (`settings.py:84`) | the folder's name is the project id |
| Matura's contract tables | `matura_tenant`, `matura_membership`, `matura_user` (names and email addresses), `matura_role_grant`, `matura_workspace` | `tenant_id` |
| Valkey or Redis | None (`infra/docker-compose.yml:5`) | |
| In memory | Running work; a cache of projects per API process | |
| Sent elsewhere, when a customer set it up | Traces to a tracing tool (`trace_export.py`), datasets to LangSmith (`langsmith_sync.py`), audit entries to a SIEM (`audit_sink.py`), workflows to a GitHub repository (`gitsync.py`), notices to Slack, email or a webhook (`notifier.py`), prompts to model providers | AgentCanvas cannot delete these |
| Backups | A `pg_dump` and a tar of the project folders (`infra/scripts/backup.sh`) | until they expire |

Two details matter for the design. The checkpoint and memory tables and the project folders have **no foreign key**
to the organisation, so they must be deleted *before* the rows that say whose they are. And the contract tables keep
the deleted organisation's people (`matura_user` with email addresses) after `tenant.deleted`: the only `DELETE` in
the carried SDK copy removes old inbox rows (`vendor/matura/contract.py:333`), and Matura sends no membership events
when it finishes a deletion (`lifecycle.go:273-275`).

## 3. The gap, in one paragraph

Matura's deletion depends on each app doing two Matura-specific things in code: delete on an event, and call back.
An app that does neither blocks the deletion for ever, and the only way out is an operator's unchecked word. This is
the opposite of the approved direction, in which the manifest says how an app integrates and Matura adapts. The
manifest today says nothing about what data an app holds, so Matura can neither delete it, nor check that it is gone,
nor tell a customer what "deleted" covers.

## 4. Design

### 4.1 The options

| | Option | What it is | Strong points | Weak points |
|---|---|---|---|---|
| (a) | **Data map in the manifest, run by Matura** | The manifest lists the tables that hold an organisation's rows and the column that names it. An operator registers a database login for the app. Matura counts, deletes and exports by the map | No app code. Matura can count before and after, so "deleted" is checked and not claimed. The same map serves export, erasure of a person, and isolation checks | Matura holds a login with `DELETE` on another product's database and needs a network path to it. A wrong map deletes the wrong rows or leaves rows. Reaches only Postgres: no files on the app's disk, no memory in the app's processes, no other systems |
| (b) | **Adapter beside the app** (a program or container the developer adds) | The same map, run by a small Matura program in the app's own environment, with the app's database address from its settings and the app's volumes mounted. It follows the change feed and confirms `:deleted` with a report | No app code. The login never leaves the app's side; no path from the control plane into app databases. Can delete folders. One binary for every language | One more container per app. Matura cannot itself re-check afterwards unless it also has a read-only login |
| (b') | An adapter *library* per language | Code linked into the app | | Needs one per language and framework, and is still app code. The SDKs already are this: `contract.on("matura.tenant.deleting", …)` plus `placement_deleted` (`sdk/python/src/matura/feed.py:188`). Rejected as the main answer |
| (c) | **The app deletes, by a generic call** | Today's contract: the event, the app's own deletion, `:deleted`. Could be made friendlier: Matura calls one address the manifest names and reads the answer | The app knows best: it stops running work, clears caches, deletes folders and saved state in the right order. AgentCanvas already has this code | App code. Matura still only has the app's word, unless it can count rows itself |
| (d) | **Crypto-shredding** | The app encrypts fields with a data key that Matura seals under the organisation's key (`POST /v1/apps/{app}/tenants/{tid}/data-keys`; `FieldCipher` in the Go, Python and TypeScript SDKs). Destroying the key makes the fields unreadable | One act, instant, covers replicas | The **most** app code of all: every read and write of every protected field. Encrypted columns cannot be searched or indexed; vectors cannot be encrypted and still be searched. Rows, names of things and sizes remain. With the installation's key, backups stay readable until they expire; only bring-your-own-key closes that, and it is a preview (spec §9.2, decision D5). And today the key is destroyed only *after* every app confirmed, so shredding does not unblock a stuck deletion |

Outside precedent for (a): privacy tools such as the open-source Fides describe each table and its links in a data
file and run access and erasure requests from that description, visiting tables in order and retrying
([dataset annotations](https://www.ethyca.com/docs/integrations/reference/dataset-annotation-reference),
[execution](https://www.ethyca.com/privacy-requests/concepts/execution)). They work per person; nothing I found does it
per organisation inside an identity platform. AgentCanvas itself already keeps such a description for another
purpose: `TENANT_TABLES` in `db/rls.py` is exactly "table, column, parent", with a test that fails when a new table
is missing from it.

### 4.2 Recommendation: one data map, one engine, three ways to run it

Add a `data` block to the manifest. Build one engine in Matura that reads it. Let each service of an app say **who
deletes**, in the manifest, as P0 did for "who confirms ready":

| `delete.by` | Who deletes the organisation's rows | Who confirms | Fits |
|---|---|---|---|
| `matura` | maturad's provisioner, with a login it holds: the owner login it already has for `shared` + `platform`, or a login the operator registers for storage the app keeps | Matura, after counting that nothing is left | Apps whose data is only in Postgres. Closes the gap in `shared` + `platform` with no new credentials at all |
| `agent` | `matura data agent`, the same engine as a small program beside the app | The agent, with the engine's report | Apps with folders on disk; apps whose operator will not give Matura a login |
| `app` (the default; today's behaviour) | The app's own code | The app (`:deleted`). When a map and a read-only login are present, Matura **checks** the claim by counting and shows the result | Apps with their own deletion, such as AgentCanvas |

Why this and not one of the options alone:

1. **The map is the part worth owning.** Deleting is one use of it. Counting (proof), export, erasing a person,
   checking isolation and writing row-level-security policies all need the same list of "which tables, which column".
   Declared once, in the file the owner already chose as the place for integration.
2. **Checking is worth more than deleting.** The owner's real exposure is not a missing `DELETE`; it is that Matura
   records "data deleted" on somebody's word. A read-only count turns every route, including the operator's vouch,
   into a checked statement. It is also safe to build first, because it cannot destroy anything.
3. **No single runner fits every app.** Matura cannot reach a folder on an app's disk; an agent cannot stop work
   running inside the app; an app's own code cannot be checked without the map. The engine is written once and the
   three runners are thin.
4. **It keeps D3.** Matura still never marks data deleted because time passed. It marks it deleted because it
   deleted and counted, or because the app said so (and, where it can, Matura counted).

Crypto-shredding (d) stays what it is: an extra layer for an app's most sensitive fields, described in the guide. It
is not the answer to this question.

### 4.3 The data map

A sketch; the exact schema is the first work package's output (an ADR).

```json
"data": {
  "main": {
    "delete": { "by": "app" },
    "tenant_value": "id",
    "session": { "matura.tenant_id": "{tenant_id}", "agentcanvas.all_tenants": "off" },
    "tables": [
      { "name": "project",       "column": "org_id" },
      { "name": "workflow",      "column": "project_id",  "parent": "project" },
      { "name": "thread",        "column": "workflow_id", "parent": "workflow" },
      { "name": "checkpoints",   "column": "thread_id",   "parent": "thread", "export": false },
      { "name": "store",         "column": "prefix",      "starts_with": "org:{tenant_id}" },
      { "name": "audit_log",     "column": "org_id",      "keep": { "column": "action", "in": ["delete_organization", "purge_organization"] } },
      { "name": "personal_token","column": "org_id",      "person": { "column": "user_id", "erase": "delete" } }
    ],
    "shared": [
      { "name": "organization", "column": "id", "on_delete": "keep", "reason": "tombstone that proves the deletion" },
      { "name": "app_user", "reason": "people, shared between organisations",
        "person": { "column": "id", "erase": { "clear": ["email", "display_name", "preferences"] } } }
    ],
    "files": [ { "root": "workspaces", "folder_per": "project", "name": "{id}" } ],
    "outside": [ "Traces sent to the tracing tool a project chose", "Workflows pushed to a GitHub repository" ]
  }
}
```

Rules that keep it safe:

| Rule | Why |
|---|---|
| **No SQL in the manifest.** Only table, column, parent, a prefix, a short "keep" list. The engine writes every statement, quotes every name, and passes the organisation's id as a parameter | A manifest cannot make Matura run an arbitrary statement, and no statement can lack the organisation's condition |
| Every table of the database is in `tables`, in `shared` with a reason, or the check reports it | The map cannot silently miss a table added later. This is AgentCanvas's own rule for its policies, made general |
| Children are deleted before parents, table by table, in batches, each batch its own transaction. The engine does **not** rely on `ON DELETE CASCADE` | Tables with no foreign key (saved state, memory) lose their only index once the parent is gone. Batches keep locks short and give a count per table |
| `session` settings are applied to every transaction | Where the app has row-level security, the database itself then refuses to touch another organisation's rows, even if the map is wrong. (Cascades are not covered by row security, another reason not to rely on them) |
| A change to `data` in a manifest update is shown in the preview as "changes what deletion removes" and resets the map's approval | A manifest update must not quietly widen what gets deleted |
| The contract tables (`matura_*`) are built into the engine, not listed by the app | Matura knows their shape; today they keep a deleted organisation's people |
| `outside` is free text shown to operators and customers | What nobody can delete automatically is said, not hidden |

### 4.4 The engine and its guarantees

| Need | How |
|---|---|
| Least privilege | Two logins at most, each a role made for Matura in the app's database: **check** (`SELECT` on the mapped tables only) and **delete** (`SELECT`, `DELETE`, and `UPDATE` only where the map clears columns). No DDL, no `TRUNCATE`, not the owner, no `BYPASSRLS`. Sealed like a service instance's password (spec §7.9.4), never returned. `matura data grants` prints the `GRANT` statements from the map |
| Order and foreign keys | A plan is built from the parent links: leaves first. A cycle, a missing table or column, or a foreign key the map does not explain fails the plan before anything runs |
| Large deletes | Batches by primary key (default 1,000 rows), `lock_timeout` 10 s and the provisioner's statement and job time limits (spec §7.3), a pause between batches, progress saved after each |
| Idempotency and retries | Deleting is repeatable by nature. A run that stops is taken up again and continues; failures back off as the provisioner's do and show in the binding's `error` |
| Dry run | The same plan with `count(*)` in place of `DELETE`. Offered to operators at any time, and shown on the deletion page during the grace period ("AgentCanvas holds 1,240 rows in 38 tables for this organisation") |
| When deletion may run | Only while the organisation is `deleting` and the binding `retiring`. Never during the grace period, never for an active organisation. An operator's dry run is always allowed |
| Evidence | Before: counts per table. After: counts per table, which must be zero apart from `keep`. Both go into a report kept with the binding and into the audit log (`binding.data_deleted` with the counts, the map's version, who ran it: `matura`, `agent`, `app`, or `operator` for a vouch). The organisation's own audit log gets the counts, not the server's name |
| Failure | Rows left after a run: the binding stays `retiring` with the tables and counts named, the stuck-deletion alert covers it, and the operator page shows it. Matura never marks `deleted` on a partial result |
| Late rows | An optional second count a day later catches an app that wrote after the deletion; a finding, not a second deletion |

**What stays outside any map**, and so stays the app's or the operator's work: files not reachable by the runner
(maturad reaches none; the agent reaches mounted folders only), object storage and search engines without a driver,
queues, caches the app made outside its binding, work running in the app's memory, logs, anything already sent to
another company, read replicas and other copies the operator did not name, and backups.

### 4.5 What Matura can say afterwards

| Statement | Can Matura stand behind it? |
|---|---|
| "The organisation's rows in the tables the app declared were counted as zero at this time, in the database we were pointed at." | Yes, with `matura` or `agent`, or `app` plus a check login |
| "Every table in that database is covered by the declaration or listed as shared with a reason." | Yes, at the time of the check |
| "Storage Matura made for the organisation (schema, database, cache user and keys) was dropped." | Yes, as today |
| "The organisation's keys were destroyed, so fields encrypted under them cannot be read on the live system." | Yes, as today |
| "The app deleted its folders, saved state and caches." | Only the app's or the agent's report |
| "Nothing remains in backups." | No. Until the backups expire. The owner sets that period and should state it |
| "Nothing remains in systems the customer connected (tracing, GitHub, Slack, model providers)." | No. Those are the customer's own accounts |

Suggested wording for customers: "When you delete an organisation, after the grace period each app deletes its
records and Matura checks the app's database tables and keeps a report of the result. Copies in backups expire after
N days. Data that you chose to send to your own tools (listed per app) is not deleted by us."

### 4.6 The same mechanism for the other lifecycle tasks

| Task | With the map | Limits |
|---|---|---|
| Export of an organisation's app data | The engine reads each mapped table with the same condition and writes one file per table. Offered beside Matura's own export (spec §14.1), which today lists only *where* data is. Columns marked `secret` are left out | Files and what the app keeps outside Postgres need the agent or the app. AgentCanvas's own export is richer; with `by: app` Matura should link to it instead |
| Erasing one person inside apps | Today Matura sends `membership.removed` and `user.deleted` and apps do what they do; nothing is confirmed. AgentCanvas clears the name and email but its real erasure (`data_subjects.erase_member`: tokens, chats, memories) is not triggered. With `person` marks in the map the engine deletes or clears the person's rows and reports counts | Free text that mentions a person cannot be found by a map. Later stage (W8) |
| Suspension | Nothing new needed: Matura refuses tokens, own-namespace logins are closed (spec §7.3), and the gateway (P6) will refuse at the door. For shared tables an optional policy clause can hide a suspended organisation's rows at the database (part of W9) | Work already running in the app |
| Checking isolation | The check login and the map answer: does every mapped table have row-level security enabled and forced; does the app's role bypass it; is every table covered; does any child row point at a parent of another organisation (the parent chain makes this one query per table) | The other review, `docs/review/2026-12-02-isolation-audit.md`, was not yet written when I finished; it should decide what is checked. This plan only offers the map and the login as the means |
| Installing row-level security | `matura data rls` prints the policy statements for the developer's own migration, from the map. This is also the `matura lint-db` command and the helper that contract §4 rule 4 lists as planned | Printing, not installing: schema changes belong to the app's migrations. Installing with an owner login would be a separate decision (D9) |

## 5. Staged plan

Sizes: S up to 2 days, M up to 2 weeks, L more. Builder: Sonnet 5.5 unless stated. "Opus" means Opus 5.5.

| # | Package | Size | Model | Depends on | What changes | Tests | Risks |
|---|---|---|---|---|---|---|---|
| **W0** | **AgentCanvas deletes on Matura's event** (in the AgentCanvas repository) | S | Sonnet | | `_on_tenant`: when the stored status is `deleting` or `deleted`, set `suspended_at` and `delete_after = now` so that `OffboardingJob` takes it. After the purge, call `…/placements/{tid}:deleted` (add the call to the carried SDK copy, or update the copy). At start-up and hourly, do the same for organisations the feed lists as `retiring`. Also delete the organisation's `matura_*` rows | Unit tests beside `test_offboarding.py`; a restored organisation is untouched; a repeat is harmless; the conformance kit | The trigger must be the stored status `deleting`, never `suspended`: a `pending_deletion` organisation arrives as suspended and can be restored |
| **W1** | **Operator page for deletions that wait** (this is P1 of the earlier plan, deletion half) | S | Sonnet | | Portal: organisations in `deleting`, which app and service each waits for, how long; the vouch action behind a typed confirmation | API and portal tests | None of note |
| **W2** | **Design: ADR 0012 "App data map and lifecycle"** | S | Fable 5.2 (design), reviewed by the owner | | Exact manifest schema, the engine's statements, roles and grants, report format, the agent's protocol, what `:deleted` accepts. Spec §7.2, §7.3, §7.9; contract §6, §7, §10 drafted | | Getting the schema wrong is costly later; keep it small |
| **W3** | **`data` block in the manifest** | M | Sonnet | W2 | `internal/store/manifest.go` (types, validation, 422 cases), manifest preview marks a `data` change; app page shows "what this app holds and who deletes it"; OpenAPI; SDK manifest types; `designing-apps-for-matura.md`; changelog. No SQL migration (the manifest is JSON) | Validation table tests; a stored manifest without `data`; preview | Naming. Keep `tenancy` and `services` meaning what they mean |
| **W4** | **The engine, read-only half: plan, check, count, coverage** (`internal/datamap`), and `matura data plan|check|count|grants` in `cmd/matura` | M | **Opus** | W3 | New package; the CLI reads a manifest and a database address given by the caller | Against real Postgres in `internal/testdb`: parent chains, tables with no foreign key, prefix matches, `keep`, an unmapped table, a missing column, a cycle, odd names that need quoting, two organisations with interleaved rows | Identifier quoting and plan order are where a later `DELETE` goes wrong, so the strongest model writes them once, read-only first |
| **W5** | **The engine, deleting half**, and `matura data delete --dry-run` | M | **Opus**, then a separate review (Fable) before merge | W4 | Batches, time limits, session settings, resume, report | Deletes exactly organisation A's rows and none of B's, proven by full-table checksums of B before and after; killed half-way and resumed; a wrong map under row-level security is refused by the database; lock time-out; 1 million rows | The one package whose mistake destroys another customer's data. Worth Opus and an independent review |
| **W6** | **Check the app's claim; reports** (`delete.by: app` with a map) | M | Sonnet (migration and provisioner hook reviewed by Opus) | W4 | Migration `0100_data_lifecycle.sql`: `app_data_login` (sealed check or delete login per app and service) and `data_run` (kind, state, counts, map version, runner, error), both new tables, operator scope, tenant members read their own reports without server names. `:deleted` accepts an optional report. After a claim or a vouch, the provisioner counts; a non-zero result is shown and alerts, and (decision D4) holds the binding in `retiring`. Operator API and page to register and test a login. Deletion page shows the dry-run counts during the grace period | Store and API tests; a claim with rows left; no login registered (today's behaviour, labelled "not checked") | Network reach from maturad to an app's database; the registered address goes through the rules for private addresses (spec §9.5) |
| **W7** | **Matura deletes** (`delete.by: matura`) | M | **Opus** for the provisioner change; Sonnet for API, docs | W5, W6 | `internal/placement`: a retiring binding of such a service is taken without waiting for `data_deleted_at`; `Postgres.Drop` in shared mode runs the engine (with the owner login for `platform`, the registered delete login for `app`); the binding becomes `deleted` only after a zero count. Spec §7.3 step 5, §7.9.4 `Drop`, §7.9.6 rewritten | `internal/placement/lifecycle_test.go` extended; fairness of the loop with a long deletion; restart in the middle | The provisioner is one loop with fairness rules (spec §7.3 "Order of work"); a long deletion must take turns. Old replicas during a rolling upgrade keep waiting for `:deleted`, which is safe |
| **W8** | **`matura data agent`** (`delete.by: agent`) | M | Sonnet | W5 | The CLI's agent mode: follows the change feed with the app's credentials (Go SDK), runs the engine with the database address from its environment, deletes declared folders, confirms with the report. Compose example, Helm values, guide | End to end against a sample app with a folder per project | A second writer beside the app's database; its role and grants must be clear in the guide |
| W9 | Conformance kit: deletion | S | Sonnet | W0 | The kit creates records as A, sends a signed `tenant.deleting`, and expects A's records gone and `:deleted` called (or, with a map, a zero count) | The kit's own suite | Apps without a list endpoint in `conformance` cannot be checked |
| W10 | Export by the map | M | Sonnet | W4, W6 | A per-app data export beside the tenant export; `secret` column marks | Round trip; size cap as in spec §14.1 | Size; secrets must never leave |
| W11 | Erasing a person by the map | M | Opus for the design note, Sonnet to build | W5, W6 | `person` marks; runs after `store.DeleteUser`; report per app | Erasure tests beside `TestUserDataRights` | A person who is a member of several organisations; shared `app_user` rows |
| W12 | Isolation checks and `matura data rls` | M | Sonnet, after the isolation review | W4 | As the isolation audit decides | | Do not duplicate that review |
| W13 | Guide: field encryption as an extra layer | S | Sonnet | | `designing-apps-for-matura.md`: when to use `FieldCipher`, what it does not cover | | |

**Order.** W0 and W1 now: together they make deletion truthful for the one app that exists, and need nothing else.
Then W2, W3, W4, W6 (declare and check: nothing destructive). Then W5, W7, W8 (delete). W9 to W13 as capacity allows.

**Migrations.** One new file, `0100_data_lifecycle.sql`, with new tables only; it is listed in `additiveMigrations`
in `internal/store/schemacompat_test.go` (an older maturad never names the tables). No change to `binding`'s states
and no change to the `job` table, whose `kind` has a check constraint.

**Documents to change with the code.** Spec §5.3 (deletion), §7.2, §7.3 step 5, §7.9.2, §7.9.4, §7.9.6, §14;
contract §4 (rule 4's planned tools), §6 (line 420: confirmation), §7 (line 455), §10 (level table), §10.4;
functional specification's deletion flow (line 164); `designing-apps-for-matura.md` (lines 487, 625, 770);
`alerts.md` (`MaturaTenantDeletionStuck`); `backup.md`; `api/openapi.yaml`; the three SDKs' manifest types and the
optional report on `:deleted`; contract test vectors; the security white paper and questionnaire templates, which
today say "removes or crypto-shreds the data" without the limits of section 4.5.

## 6. Adoption

### 6.1 AgentCanvas, recommended

| Step | Change | Where |
|---|---|---|
| W0 | About 50 lines and tests: connect `tenant.deleting` to `OffboardingJob`, confirm `:deleted`, catch up on `retiring` | Code, `services/matura.py`, `services/offboarding.py`, the carried SDK copy |
| After W3 | The `data` block, written from `TENANT_TABLES` (it can be generated by a 20-line script and checked by the existing test), plus the LangGraph tables and the `outside` list. `delete.by: app` | Manifest only |
| After W6 | A role `matura_check` with `SELECT` on the mapped tables; the operator registers it. maturad must be able to reach AgentCanvas's Postgres: today only AgentCanvas's API joins Matura's network (`infra/compose.matura.yml`), so the `postgres` service there needs the same `networks` line | A role, one Compose line, no code |

This keeps AgentCanvas's own deletion, which does what no map can (stops running work, clears its caches, removes
folders and saved state in order), and adds Matura's count as proof.

### 6.2 AgentCanvas with no code change at all

Possible after W8: `delete.by: agent`, the agent as one more container in AgentCanvas's Compose file with the
database address and the `workspaces` volume. It would delete the rows, the saved state, the memories and the
project folders. It would not stop work that is running (little risk: the organisation has been closed for the
whole grace period) and would not clear the API's in-memory project cache (cleared at the next restart). It needs
the LangGraph tables' names and key format confirmed first (section 8). I recommend 6.1: the code exists, is tested,
and is better than a generic delete.

### 6.3 The running stack (`demo`, `test`)

Nothing here touches `demo` or `test`. Deploying W0 to W6 changes nothing for an organisation that is not being
deleted. Before the first check the owner takes backups of both stacks in the usual way.

A safe first live check, after W0 and W1 are deployed:

1. As an operator, create a throwaway organisation with an obviously disposable name, enable AgentCanvas for it,
   sign in, create one project, run one workflow, attach one file.
2. Note AgentCanvas's row counts for `demo` and `test` (after W4: `matura data count`; before that, a count per
   `org_id` on `project`).
3. Delete the throwaway organisation as an operator with `?grace_days=0`. Within about two minutes: Matura shows
   it `deleting`, AgentCanvas's binding `retiring`.
4. Expect: AgentCanvas's log shows `offboarding.purged` with counts; the binding becomes `deleted`; the
   organisation becomes `deleted`; the audit log has `tenant.data_purged` and `tenant_key.destroyed`.
5. Check: the project's folder is gone; the counts for `demo` and `test` are exactly as in step 2; both still open.
6. After W6: the report shows zero rows for the throwaway organisation.

Until W0 is deployed, do not delete any organisation that uses AgentCanvas: it will stay `deleting`. I did not look
at the database, so I do not know whether one is already in that state; the operator page of W1 will show it.

## 7. Decisions for the owner

| # | Decision | Recommendation | Reason |
|---|---|---|---|
| D1 | Accept about 50 lines of code in AgentCanvas now (W0), or wait for a route with no app code (W8)? | Accept W0 | The deletion code exists and is better than a generic one. Waiting leaves every deletion stuck or vouched on trust for weeks |
| D2 | Put a data map in the manifest as the common base for deletion, checking, export, erasure and isolation? | Yes | One declaration, five uses, and it is the approved direction: the manifest says how the app integrates |
| D3 | Build order: check first, delete second? | Yes: W4 and W6 before W5 and W7 | The read-only half cannot destroy anything and already removes the unchecked vouch |
| D4 | When the app says "deleted" and Matura counts rows left: hold the deletion, or record a finding and finish? | Hold, with the operator able to override by the vouch | Otherwise the check changes nothing. The override keeps a way out |
| D5 | May Matura hold a login with `DELETE` in an app's database (`by: matura` for storage the app keeps)? | Yes, as an option per app, never required; start with `shared` + `platform`, where Matura holds the login already | Simplest for an operator who runs both; apps run by others use the agent |
| D6 | Default of `delete.by` when the manifest says nothing | `app` (today's behaviour) | A manifest update must never start deleting by itself |
| D7 | May a manifest carry SQL for cases the map cannot express? | No | The guarantee that every statement names the organisation rests on Matura writing the statements. Such cases use `by: app` or the agent's folder rules |
| D8 | Show customers, per app, what is deleted, what is checked and what is outside (section 4.5) in the portal and the trust documents? | Yes | It is the honest answer, and the templates today promise more than is checked |
| D9 | Should Matura ever install row-level-security policies in an app's database itself? | Not now: print them (`matura data rls`) for the app's own migration. Decide after the isolation review | Schema changes by a second party make migrations hard to reason about |
| D10 | The organisation's own keys are destroyed only after every app confirmed. Destroy them earlier, at `deleting`? | No change | An app may need to read its data to delete it (for example to find folders). Keep the order |

## 8. What I verified and what I could not

**Verified by reading** (files and lines given in the text): Matura's deletion steps, the bindings' states, both
`Drop` implementations, the purge of Matura's own rows, key destruction, the vouch call, the alert, and the spec and
contract sections named. In AgentCanvas: the event handlers, the carried SDK copy, the deletion job, the delete
endpoint's refusal in Matura mode, the table list and its test, the models' organisation columns, the storage of
files, checkpoints and memory, the Compose overlay and the backup script's header.

**Not verified:**

- Nothing was run. No database, container or page was looked at; the state of `demo`, `test` and any organisation
  already `deleting` is unknown to me.
- The names and columns of LangGraph's checkpoint and store tables, and how the store writes a namespace into its
  key (the `starts_with` rule in the sketch assumes the namespace `org:<id>` is the start of a text column). W2
  must confirm this from the library's migrations before the AgentCanvas map is written.
- Whether every AgentCanvas memory namespace starts with `org:<id>` (the deletion job assumes so, line 319).
- The third-party destinations: I read only the first lines of each service file.
- Whether AgentCanvas stops running work when Matura suspends an organisation; `_on_tenant` only sets the flag.
- Postgres's exact behaviour of cascades under row-level security in current versions; the design avoids depending
  on it. The Fides pages were read as search summaries only.
- `docs/review/2026-12-02-isolation-audit.md` did not exist when I finished, so section 4.6 and W12 are offers to
  it, not coordinated with it.
- Sizes are estimates from reading, not from a spike.
