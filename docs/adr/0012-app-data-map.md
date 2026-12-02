# 0012 — App data map: one declaration, one engine, for deletion, checking, export and isolation

Status: accepted · 2026-12-02. The owner approved the recommendations of
[deletion and adapter](../review/2026-12-02-deletion-and-adapter.md) (D1 to D10),
[isolation audit](../review/2026-12-02-isolation-audit.md) (V-D1 to V-D10) and
[plug-and-play](../review/2026-12-02-plug-and-play.md) (D1 to D8). This record is package W2 of the first: it fixes the
details those plans left open. The choices made here that the plans did not make are listed in section 12; the owner
approved them with the plans' recommendations, and the record is accepted. What building W3 and W4 settled or changed
is in section 14.

Number: 0011 is kept for the integration profiles (plug-and-play P2), which is not written yet. 0012 was free.

W3 (the `data` block), W4 (the read-only engine and `matura data`) and W6 (claims, the hold, reports, migration 0100) are
built; sections 14 and 15 say how. Nothing that deletes is built. Paths and names were read from the code on branch `launch-readiness`.

## 1. Context

When an organisation is deleted, Matura waits for each app to say that the organisation's data is gone
(`POST /v1/apps/{app}/bindings/{service}:deleted`) and cannot check it. For shared tables, the most common case, Matura
deletes nothing even where it holds the login (`internal/placement/postgres.go`, `Drop` returns at once for `shared`).
The manifest says nothing about what data an app holds, so Matura can neither delete it, nor check that it is gone, nor
verify that organisations are kept apart, nor tell a customer what "deleted" covers.

Decided already, and not reopened here: a data map in the manifest is the common base (D2); checking comes before
deleting (D3); when rows remain after an app's claim the deletion is held and an operator may override (D4); Matura may
hold a login with `DELETE` as an option per app (D5); the default is `app` (D6); no SQL in a manifest (D7); customers
are shown what is deleted, checked and outside (D8); Matura prints row-level-security statements and never installs
them (D9, V-D5); the check login reads key columns only (V-D4).

## 2. Decision in short

1. The manifest gains a `data` block: per Postgres service, the tables that hold an organisation's rows and how each is
   tied to the organisation, as identifiers and closed lists only.
2. One package, `internal/datamap`, compiles a map against the database's catalogue into a plan and runs four
   operations: **plan** (structure and counts), **check** (read-only verdict), **delete**, and later **export** and
   **erase a person**. It writes every statement itself. It imports neither `internal/store` nor `internal/placement`.
3. Three runners use it: maturad's provisioner, `matura data agent` beside the app, and the `matura data` commands.
   With `delete.by: app` the app deletes and Matura only checks.
4. Runs and reports are rows of a new table `data_run`; registered logins are rows of `app_data_login`; an operator's
   approval of a map is a row of `app_data_map_approval`. One migration, `0100_data_lifecycle.sql`, new tables only.
5. A binding's states do not change. `retiring` gains one meaning: "claimed, being checked or held".
6. The isolation checks of the audit (V4, V5) are a fifth operation of the same engine on the same map and login.

## 3. The manifest `data` block

### 3.1 Shape

```json
"data": {
  "version": 1,
  "services": {
    "main": {
      "delete":  { "by": "app", "batch": 1000 },
      "tenant":  { "type": "text" },
      "schema":  "public",
      "session": { "matura.tenant_id": "{tenant_id}", "agentcanvas.all_tenants": "off" },
      "runtime_role": "agentcanvas_app",
      "protection": "rls",
      "tables": [ … ],
      "shared": [ … ],
      "files":  [ … ],
      "objects": [ … ],
      "keys":   [ … ]
    }
  },
  "outside": [ { "what": "Traces sent to the tracing tool a project chose", "who": "customer" } ]
}
```

`data` sits at the top of the manifest and is keyed by service name, and is not a field of `tenancy` or of a
`services` entry, because a manifest with only `tenancy` has no `services` list and still has the service `main`
(`Manifest.StorageServices`). `outside` belongs to the app, not to one database.

In Go: `Manifest.Data *datamap.Data` with `json:"data,omitempty"` in `internal/store/manifest.go`; the types live in
`internal/datamap/types.go` so that the CLI and the agent use them without the store.

### 3.2 Fields

**`data`**

| Field | Type | Rule |
|---|---|---|
| `version` | integer | Required. Only `1`. Another value is 422 |
| `services` | object | Required, 1 to 8 entries. Each key is the name of a storage service of the app of kind `postgres` (`main` when the manifest has `tenancy`); another key is 422. A `valkey` service needs no map: the driver already removes the binding's `key_prefix` |
| `outside` | array, at most 32 | `what`: plain text on one line, 1 to 200 characters. `who`: `app`, `customer` or `operator` (who can delete it). Shown as written; never interpreted |

**`data.services.<name>`** (`datamap.Map`)

| Field | Type, default | Rule |
|---|---|---|
| `delete.by` | `app` \| `matura` \| `agent`; default `app` | Who deletes the organisation's rows. See 3.6 |
| `delete.batch` | integer, default 1000 | 100 to 10000 rows per transaction |
| `tenant.type` | `uuid` \| `text`; default `uuid` | The SQL type family of every organisation column of this map. The value is always the organisation's id in canonical lower-case form (36 characters). `uuid` is bound as `uuid`; `text` as `text` (matches `text`, `varchar`, `char`) |
| `schema` | identifier, default `public` | The schema of table names written without one |
| `session` | object, at most 8 entries | Settings the engine applies to every transaction. Key: `^[a-z_][a-z0-9_]{0,30}\.[a-z_][a-z0-9_]{0,30}$`, and the part before the dot is not `pg` and does not start with `pg_`. The dot is required: only custom settings can be named, never `role`, `search_path`, `row_security` or `session_authorization`. Value: exactly `{tenant_id}`, or a literal matching `^[A-Za-z0-9_.:-]{0,64}$` |
| `runtime_role` | identifier, optional | The login the app's requests use. Only the isolation check reads it |
| `protection` | `rls` \| `app`; default `app` | What the app says keeps organisations apart in these tables: the database's row-level security, or the app's code only. The isolation check verifies `rls`; it never changes anything |
| `tables` | array, 1 to 500 | Tables that hold rows of one organisation each. See 3.3 |
| `shared` | array, at most 100 | Tables that are not deleted. See 3.4 |
| `files`, `objects`, `keys` | arrays, at most 16 each | What the app holds outside Postgres. See 3.5 |

The whole `data` block, normalised, is at most 256 KB.

### 3.3 A table entry

Every entry has `name` and `column`, and at most one of `parent` and `starts_with`. That gives three forms, and no
other exists:

| Form | Fields | The row belongs to the organisation when |
|---|---|---|
| **Direct** | `column` | `column` equals the organisation's id |
| **Through a parent** | `column`, `parent`, optional `parent_column` (default `id`), optional `link` | the row of `parent` whose `parent_column` equals `column` belongs to the organisation. Chains may be 8 links deep |
| **Prefix** | `column`, `starts_with: { "before": "org:", "separator": "." }` | with `P` = `before` + the organisation's id: `column = P`, or `column` starts with `P` + `separator` |

| Field | Type, default | Rule |
|---|---|---|
| `name` | table name | `table` or `schema.table`; see 3.7. Listed once in `tables` and `shared` together. Not a `matura_*` contract table (those are built in, 4.7) |
| `column` | identifier | Must exist. Direct: of the type family of `tenant.type`. Prefix: a text type |
| `parent` | table name | Must be an entry of `tables` of the same service; not the table itself |
| `parent_column` | identifier, default `id` | Must carry a primary key or a unique index by itself |
| `link` | `fk` \| `soft`; default `fk` | `fk`: a foreign key from `column` to `parent`(`parent_column`) must exist. `soft`: none exists (a library's own tables, such as LangGraph's checkpoints keyed by the conversation id); the two columns must be of comparable types |
| `starts_with.before` | text, default empty | `^[A-Za-z0-9_:./-]{0,32}$` |
| `starts_with.separator` | one character, required | One of `.` `:` `/` `\|` `#`. Required so that one id can never match as the start of another value; a bare "starts with" is not offered |
| `keep` | `{ "column": identifier, "in": [text…] }` | Rows the deletion leaves, such as the audit entries that prove it. 1 to 8 values of 1 to 64 characters. A row whose `column` is null is not kept |
| `protection` | `rls` \| `app` | Overrides the service's. `app` under a service that says `rls` needs `reason` |
| `reason` | text, at most 200 characters | Why a table deviates (`protection`, or `export: false`) |
| `person` | `{ "column": identifier, "erase": "delete" \| "clear", "clear": [identifier…] }` | The column that names a person, and what erasing that person does to the row. `clear` lists 1 to 16 columns to set to null and is required with `erase: clear`. Validated and stored now; used from W11 (section 4.9) |
| `export` | boolean, default `true` | `false` leaves the table out of an export |
| `secret` | array of identifiers, at most 32 | Columns never exported and never granted to the check login |

There is no order field. The engine works the order out (4.3). There is no key field either: the engine reads the
primary key from the catalogue (4.4).

### 3.4 A `shared` entry

Tables of the same schemas that do not hold one organisation's rows, or hold a row that must survive. The engine never
deletes from them. Every table must be in `tables`, in `shared`, built in, or the plan reports it (4.2).

| Field | Rule |
|---|---|
| `name` | Table name |
| `reason` | Required, 1 to 200 characters, shown to operators |
| `column` | Optional. When given, the row whose `column` equals the organisation's id is counted and reported as kept (a tombstone such as AgentCanvas's `organization` row) |
| `person` | As in 3.3, for tables of people shared between organisations. Used from W11 |

### 3.5 Files, objects and keys

Declared so that operators and customers see them. The engine in maturad reaches none of them. The agent reaches
`files` only. Everything else stays the app's work (`delete.by: app`) or is shown as outside.

| Block | Fields | Who can act |
|---|---|---|
| `files` | `root`: a logical name `^[a-z][a-z0-9-]{0,30}$`, never a path. `layout`: `folder-per-row` \| `file-per-row` \| `folder-per-tenant`. For the `…-per-row` layouts: `table` (an entry of `tables`) and `column` (the name of the folder or file is that column's value). `folder-per-tenant`: the name is the organisation's id | `matura data agent`, which is told where each root is on its own disk (`--root workspaces=/data/workspaces`). A value is used only if it matches `^[A-Za-z0-9_-]{1,128}$`; another value is reported as failed and skipped, so no value can leave the root. The agent removes the folders of a table's rows **before** it deletes those rows |
| `objects` | `store`: logical name as `root`. `prefix`: literal characters `^[A-Za-z0-9_./:-]*$` with exactly one `{tenant_id}`, at most 200 characters | Nobody in Matura in version 1. Shown as "the app deletes" or "outside" |
| `keys` | `store`, `prefix`, as `objects` | The same. A platform-managed `valkey` service is not listed here: its binding's `key_prefix` is removed by the driver as today |

### 3.6 `delete.by`, and how the block relates to `tenancy`, `services`, `ready`, `conformance` and the profiles

| `delete.by` | Who deletes | Who confirms | Allowed when |
|---|---|---|---|
| `app` (default) | The app's own code | The app, by `:deleted`. With a check login registered, Matura then counts (section 5) | Always |
| `matura` | maturad's provisioner | Matura, after a zero count | The service lists the mode `shared`. Whether a login exists is not a manifest matter: with `manager: platform` Matura uses the owner login it already holds; with `manager: app` an operator must have registered a delete login. Without one the binding waits in `retiring` with the reason |
| `agent` | `matura data agent` beside the app | The agent, by `:deleted` with its report. With a check login, Matura counts as well | The service lists the mode `shared` |

| Other part of the manifest | Relation |
|---|---|
| `tenancy`, `services` | Unchanged in meaning. A map describes the **shared** layout of a Postgres service: tables that hold several organisations. A map for a service that does not list the mode `shared` is 422 in version 1: in the modes `schema` and `database` the organisation's tables carry no organisation column, and Matura drops the whole namespace as today. For a binding in those modes the map is ignored |
| `ready: auto \| app` (plug-and-play P0) | Independent. `ready` says who confirms that storage is prepared; `delete.by` says who deletes and who confirms deletion. `ready: auto` never confirms a deletion (D3). The usual pair for an app that keeps its own database is `ready: auto` with `delete.by: app` |
| `conformance` | Independent blocks; maturad still does not read `conformance`. The kit's probe "with the database check" (isolation audit 5.2) runs the engine's isolation check with the two organisations the kit made. No field of one block names the other |
| `integration` profile (ADR 0011, to come) | A map is allowed with every profile. It is what lets an app of the `gateway` or `oidc` profile, which has no Matura code, have its data deleted (`agent` or `matura`) and its separation checked |
| A manifest without `data` | Everything behaves as today. Nothing is deleted or checked, and the portal says "not declared" |

### 3.7 Identifiers: validation and quoting

Every table, schema, column and role name in a map is an **identifier**. The rule, in `internal/datamap/ident.go`:

- 1 to 63 bytes of UTF-8 (Postgres cuts longer names off silently; the map refuses them).
- No double quote, no dot, no NUL, no control character, no leading or trailing space. Everything else is allowed,
  including upper case, spaces inside, and reserved words: names that need quoting are valid names.
- A table name is one identifier, or two joined by one dot (`schema.table`). Because an identifier holds no dot, the
  split is unambiguous.
- Schemas `pg_catalog`, `information_schema` and any name starting `pg_` are refused.
- Names are compared **exactly**, byte for byte. Nothing is folded to lower case: the engine always quotes, so
  `Project` and `project` are different tables, as they are to Postgres when quoted. A developer who writes `Project`
  for a table created as `project` gets "table not found" from the plan.

Quoting: one function, `datamap.quote`, which is `pgx.Identifier{…}.Sanitize()`, called in one file,
`internal/datamap/sql.go`, the only file of the package allowed to build SQL text. A test greps the package to keep it
so. Identifiers are also checked against the catalogue before use (4.2): a name that is not an existing table or column
never reaches a statement.

Values are never part of SQL text. The organisation's id, prefix patterns, `keep` lists, batch sizes and session
values are bound parameters.

### 3.8 Normalisation, hash and change control

`Normalize` (called from `Manifest.Normalize`, after `normalizeStorage`): fills the defaults above; writes every table
name as `schema.table`; sorts `tables` and `shared` by name (their order carries no meaning); drops empty arrays; and
refuses anything this section does not allow, with an `InvalidError` whose message names the service and the table.
Unknown fields inside `data` are refused (the rest of the manifest stays tolerant): a misspelt `keep` must not be
ignored silently.

The **map hash** of a service is `sha256:` plus the SHA-256 of the normalised `datamap.Map` as Go's `json.Marshal`
writes it. Reports, approvals and evidence name the map by this hash.

A manifest update that changes a service's hash:

- shows in the preview (`internal/store/manifestdiff.go`) as "changes what Matura deletes or checks", with tables added
  and removed and a change of `delete.by` named;
- removes that service's approval (4.8);
- writes `app.data_map.changed` to the installation's audit log;
- queues an isolation check (section 8).

### 3.9 Worked example: AgentCanvas (draft)

Written from `AgentCanvas/matura/manifest.json`, `apps/api/agentcanvas/db/rls.py` (`TENANT_TABLES`, 61 tables,
`EXEMPT`, 4 tables), `db/models.py`, `services/offboarding.py` and the LangGraph packages installed in a development
environment of the repository (`langgraph/checkpoint/postgres/base.py`, `langgraph/store/postgres/base.py`).

```json
"data": {
  "version": 1,
  "services": { "main": {
    "delete": { "by": "app" },
    "tenant": { "type": "text" },
    "session": { "matura.tenant_id": "{tenant_id}", "agentcanvas.all_tenants": "off" },
    "runtime_role": "agentcanvas_app",
    "protection": "rls",
    "tables": [
      { "name": "project",              "column": "org_id" },
      { "name": "org_policy",           "column": "org_id" },
      { "name": "org_data_key",         "column": "org_id", "export": false, "reason": "key material" },
      { "name": "audit_log",            "column": "org_id",
        "keep": { "column": "action", "in": ["delete_organization", "purge_organization"] } },
      { "name": "audit_outbox",         "column": "org_id", "export": false, "reason": "delivery queue" },
      { "name": "audit_anchor",         "column": "org_id" },
      { "name": "personal_token",       "column": "org_id", "export": false, "reason": "credentials",
        "person": { "column": "user_id", "erase": "delete" } },
      { "name": "spend_cap_alert",      "column": "org_id" },
      { "name": "scim_group",           "column": "org_id" },
      { "name": "org_notifier",         "column": "org_id" },
      { "name": "approval_notice",      "column": "org_id" },
      { "name": "digest_notice",        "column": "org_id" },
      { "name": "oauth_connection",     "column": "org_id", "export": false, "reason": "credentials" },
      { "name": "oauth_flow",           "column": "org_id", "export": false, "reason": "sign-ins in progress",
        "person": { "column": "user_id", "erase": "delete" } },
      { "name": "oauth_client",         "column": "org_id", "export": false, "reason": "credentials" },
      { "name": "org_export",           "column": "org_id", "export": false, "reason": "an export of this same data" },
      { "name": "membership",           "column": "org_id", "protection": "app",
        "reason": "sign-in reads all of a person's memberships",
        "person": { "column": "user_id", "erase": "delete" } },

      { "name": "answer_cache",         "column": "project_id",  "parent": "project", "export": false, "reason": "cache" },
      { "name": "model_spend",          "column": "project_id",  "parent": "project" },
      { "name": "project_member",       "column": "project_id",  "parent": "project",
        "person": { "column": "user_id", "erase": "delete" } },
      { "name": "workflow",             "column": "project_id",  "parent": "project" },
      { "name": "secret",               "column": "project_id",  "parent": "project", "export": false, "reason": "credentials" },
      { "name": "connection",           "column": "project_id",  "parent": "project" },
      { "name": "knowledge_base",       "column": "project_id",  "parent": "project" },
      { "name": "event_log",            "column": "project_id",  "parent": "project" },
      { "name": "event_dedup",          "column": "project_id",  "parent": "project", "export": false, "reason": "delivery bookkeeping" },
      { "name": "stored_file",          "column": "project_id",  "parent": "project" },
      { "name": "run_digest",           "column": "project_id",  "parent": "project" },

      { "name": "workflow_version",     "column": "workflow_id", "parent": "workflow" },
      { "name": "test_case",            "column": "workflow_id", "parent": "workflow" },
      { "name": "deployment",           "column": "workflow_id", "parent": "workflow" },
      { "name": "thread",               "column": "workflow_id", "parent": "workflow" },
      { "name": "dataset",              "column": "workflow_id", "parent": "workflow" },
      { "name": "evaluator",            "column": "workflow_id", "parent": "workflow" },
      { "name": "experiment",           "column": "workflow_id", "parent": "workflow" },
      { "name": "release_gate",         "column": "workflow_id", "parent": "workflow" },
      { "name": "run_score",            "column": "workflow_id", "parent": "workflow" },
      { "name": "eval_alert",           "column": "workflow_id", "parent": "workflow" },
      { "name": "cost_alert",           "column": "workflow_id", "parent": "workflow" },
      { "name": "annotation_queue",     "column": "workflow_id", "parent": "workflow" },
      { "name": "trigger",              "column": "workflow_id", "parent": "workflow" },
      { "name": "copilot_conversation", "column": "workflow_id", "parent": "workflow",
        "person": { "column": "user_id", "erase": "delete" } },
      { "name": "git_link",             "column": "workflow_id", "parent": "workflow" },
      { "name": "run_search",           "column": "workflow_id", "parent": "workflow" },
      { "name": "spend_archive",        "column": "workflow_id", "parent": "workflow" },
      { "name": "presence",             "column": "workflow_id", "parent": "workflow",
        "person": { "column": "user_id", "erase": "delete" } },

      { "name": "dataset_version",      "column": "dataset_id",    "parent": "dataset" },
      { "name": "experiment_result",    "column": "experiment_id", "parent": "experiment" },
      { "name": "knowledge_document",   "column": "kb_id",         "parent": "knowledge_base" },
      { "name": "knowledge_chunk",      "column": "kb_id",         "parent": "knowledge_base" },
      { "name": "deployment_share",     "column": "deployment_id", "parent": "deployment" },
      { "name": "deployment_key",       "column": "deployment_id", "parent": "deployment", "export": false, "reason": "credentials" },
      { "name": "share_thread",         "column": "deployment_id", "parent": "deployment" },
      { "name": "online_evaluator",     "column": "deployment_id", "parent": "deployment" },
      { "name": "run",                  "column": "thread_id",     "parent": "thread" },
      { "name": "interrupt_task",       "column": "thread_id",     "parent": "thread" },
      { "name": "a2a_reply",            "column": "thread_id",     "parent": "thread" },
      { "name": "run_callback",         "column": "run_id",        "parent": "run" },
      { "name": "annotation_item",      "column": "queue_id",      "parent": "annotation_queue" },
      { "name": "annotation",           "column": "item_id",       "parent": "annotation_item" },
      { "name": "scim_group_member",    "column": "group_id",      "parent": "scim_group",
        "person": { "column": "user_id", "erase": "delete" } },
      { "name": "org_export_part",      "column": "export_id",     "parent": "org_export", "export": false, "reason": "an export of this same data" },

      { "name": "checkpoints",          "column": "thread_id", "parent": "thread", "link": "soft",
        "protection": "app", "reason": "LangGraph's own table; reached only through a conversation the caller owns", "export": false },
      { "name": "checkpoint_blobs",     "column": "thread_id", "parent": "thread", "link": "soft",
        "protection": "app", "reason": "as checkpoints", "export": false },
      { "name": "checkpoint_writes",    "column": "thread_id", "parent": "thread", "link": "soft",
        "protection": "app", "reason": "as checkpoints", "export": false },
      { "name": "store",                "column": "prefix", "starts_with": { "before": "org:", "separator": "." },
        "protection": "app", "reason": "LangGraph's own table; the server sets the namespace's first label" },
      { "name": "store_vectors",        "column": "prefix", "starts_with": { "before": "org:", "separator": "." },
        "protection": "app", "reason": "as store", "export": false }
    ],
    "shared": [
      { "name": "organization", "column": "id", "reason": "the organisation's row stays as a tombstone that proves the deletion" },
      { "name": "app_user", "reason": "people, shared between organisations" },
      { "name": "rate_window", "reason": "request counters keyed by deployment or webhook; they expire" },
      { "name": "alembic_version", "reason": "schema version" },
      { "name": "checkpoint_migrations", "reason": "LangGraph schema version" },
      { "name": "store_migrations", "reason": "LangGraph schema version" },
      { "name": "vector_migrations", "reason": "LangGraph schema version" }
    ],
    "files": [ { "root": "workspaces", "layout": "folder-per-row", "table": "project", "column": "id" } ]
  } },
  "outside": [
    { "what": "Traces sent to the tracing tool a project chose", "who": "customer" },
    { "what": "Datasets synchronised to LangSmith", "who": "customer" },
    { "what": "Audit entries sent to a SIEM", "who": "customer" },
    { "what": "Workflows pushed to a GitHub repository", "who": "customer" },
    { "what": "Notices sent to Slack, email or a webhook", "who": "customer" },
    { "what": "Prompts sent to model providers", "who": "customer" },
    { "what": "Runs in the memory of the API processes; they end when the organisation is closed", "who": "app" },
    { "what": "Database dumps and archives of the project folders, until they expire", "who": "operator" }
  ]
}
```

That is the 61 tables of `TENANT_TABLES`, `membership` (in `EXEMPT` there because it has no policy, but its rows are
one organisation's), and five LangGraph tables: 67 entries, and seven `shared` ones.

**To confirm before this map is applied** (W3's adoption step; none blocks building):

| # | Assumption | Read from | How to confirm |
|---|---|---|---|
| 1 | LangGraph's tables are `checkpoints`, `checkpoint_blobs`, `checkpoint_writes`, `checkpoint_migrations`, `store`, `store_vectors`, `store_migrations`, `vector_migrations`, in `public`, and `thread_id` is `text` | The library's migrations in a development environment of the repository; the version on the running stack may differ (`langgraph-checkpoint-postgres>=3.1`) | `matura data plan` against the running database: an unknown or missing table is reported |
| 2 | A checkpoint's `thread_id` is always exactly `thread.id` | The comment on `Thread.id`, and `adelete_thread` deleting by equality | The isolation check's count of rows with no parent (4.2, `orphan-rows`) must be zero on a database that has run sub-graphs and resumed runs |
| 3 | A memory's `store.prefix` is the namespace's labels joined by `.`, and every namespace starts with the label `org:<id>` | `_namespace_to_text`; `org_prefix` in `adapters/langchain/nodes.py`; the offboarding job assumes the same | The isolation check's count of `store` rows that match no organisation. Memories written before organisations existed (`memory_adopt`) would show here |
| 4 | `vector_migrations` and `alembic_version` exist under these names | Not read | The plan's coverage finding names any table missing from the map, and any map entry missing from the database |
| 5 | The organisation's id is stored as the lower-case canonical text of Matura's tenant id | The deletion review 2.3 | One count for a known organisation |
| 6 | The kept audit actions are exactly `delete_organization` and `purge_organization` | `purge_organization` read in `offboarding.py`; the other from the review (`KEPT_ACTIONS`) | Read the constant |
| 7 | `audit_log.org_id` and `audit_outbox.org_id` are nullable; rows with null belong to no organisation | `db/models.py` | The isolation check reports them (`null-tenant`); the owner decides whether they are expected |
| 8 | The `person` marks. `app_user.id` is AgentCanvas's own id, not Matura's `sub`; columns such as `created_by` and `decided_by` are not marked | `db/models.py` | W11's design note; nothing uses the marks before it |
| 9 | Which columns are secrets. The draft leaves whole tables out of exports instead of naming columns | Not read column by column | With W10 |

## 4. The engine

### 4.1 Package and interface

`internal/datamap`. No import of `internal/store`, `internal/placement` or `internal/api`. It is given a `*pgx.Conn`
that the caller opened and never opens one itself, so it knows no host, no password and no key.

```go
func Compile(ctx context.Context, c *pgx.Conn, m Map, who Login) (*Plan, error)        // catalogue only
func (p *Plan) Count(ctx context.Context, c *pgx.Conn, tenant uuid.UUID) (Report, error)
func (p *Plan) Check(ctx context.Context, c *pgx.Conn, tenant uuid.UUID) (Report, error)
func (p *Plan) Delete(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, o Options) (Report, error)
func (p *Plan) Isolation(ctx context.Context, c *pgx.Conn, sample []uuid.UUID) (Report, error)
func Grants(m Map, purpose, role string) string
```

`Login` is `check`, `delete` or `owner`; it decides which statements the plan may hold. `Options` carries the batch
size, the time limits and `Budget`, the wall time after which `Delete` returns between two batches with the report so
far and `Report.Result == "running"`.

Every connection uses pgx's extended protocol, which sends one statement per message; the simple protocol is never
used, so no string can carry a second statement.

### 4.2 Plan: compiling against the catalogue

`Compile` reads `pg_class`, `pg_namespace`, `pg_attribute`, `pg_constraint`, `pg_index`, `pg_depend`, `pg_policy` and
`pg_roles` (all readable by any login) and produces the ordered plan, or findings.

| Code | Found when | Plan for counting | Plan for deleting |
|---|---|---|---|
| `missing-table`, `missing-column` | A name of the map does not exist | fails | fails |
| `wrong-type` | An organisation column is not of the family of `tenant.type`; a `starts_with` column is not text; a soft link's columns are not comparable | fails | fails |
| `missing-foreign-key` | `link: fk` and no foreign key from `column` to the parent's column | fails | fails |
| `parent-not-unique` | `parent_column` has no primary key or unique index of its own | fails | fails |
| `unmapped-table` | An ordinary or partitioned table of a schema the map names is in neither list. Tables an extension owns, partitions (their parent counts), views and temporary tables are not looked at | result `incomplete` | fails |
| `foreign-key-from-outside` | A table that is not in `tables` has a foreign key to one that is | noted | fails: deleting would be refused by the database, or would cascade into a table the map does not name |
| `cycle` | The order (4.3) has a cycle | noted | fails, naming the tables. Such an app uses `delete.by: app` |
| `no-index` | The `column` of an entry starts no index | warning | warning: each batch reads the whole table |
| `no-primary-key` | A table of `tables` has neither a primary key nor a unique index on columns that are not null | noted | the table is batched by `ctid`, and the delete login needs `SELECT` on the whole table (4.6) |

A plan is compiled at the start of every run and never stored: the catalogue is the truth of that moment.

**Coverage** is the rule that keeps a map honest over time: a table added by a later release of the app makes every
check `incomplete` until the map names it. This is AgentCanvas's own rule for its policies
(`tests/test_matura_rls.py`), made general.

### 4.3 Order

The engine does **not** rely on `ON DELETE CASCADE`.

1. Edges: for every declared parent link, child before parent; and for every foreign key in the catalogue between two
   tables of `tables`, whatever its columns and whether the map declares it, the referencing table before the
   referenced one. The second rule is why a composite key such as `store_vectors (prefix, key) → store` needs no
   field of its own.
2. A foreign key from a table to itself is no edge if its action is `CASCADE` or `SET NULL`; otherwise it is a cycle.
3. The order is a topological sort of those edges, ties broken by table name, so that it is the same on every run.
4. Tables with soft links therefore go before their parents, which are the only index of what belongs to whom.
5. Files (3.5) of a table's rows are removed immediately before that table's turn.
6. The built-in contract tables go last (4.7).

Rows that a cascade removes anyway are not counted as deleted by the statement that caused it; the table they were in
shows fewer rows at its own turn. The count guard (4.5) allows fewer, never more.

### 4.4 The statements

All of them, with `T` the quoted table, `pred(T)` the organisation's condition and `$n` bound parameters:

```
pred(T), direct:   T.c = $1
pred(T), prefix:   (T.c = $2 OR T.c LIKE $3 ESCAPE '\')     -- $2 = before+id, $3 = escaped(before+id+separator) + '%'
pred(T), parent:   EXISTS (SELECT 1 FROM P p WHERE p.k = T.c AND pred(P))
keep(T):           AND (T.k IS NULL OR NOT (T.k = ANY ($4::text[])))

session:   SELECT set_config($1, $2, true)                              -- once per setting, in every transaction
count:     SELECT count(*) FROM T WHERE pred(T)                         -- and the same with NOT keep / keep
delete:    DELETE FROM T WHERE (pk…) IN (SELECT pk… FROM T WHERE pred(T) keep(T) LIMIT $5) AND pred(T) keep(T)
lock:      SELECT pg_try_advisory_lock($1, $2) / pg_advisory_unlock($1, $2)
limits:    SET LOCAL lock_timeout = <integer>; SET LOCAL statement_timeout = <integer>; …   -- numbers the engine formats
```

Later packages add `SELECT <columns> FROM T WHERE pred(T) ORDER BY pk` (export) and
`UPDATE T SET c = NULL … WHERE pred(T) AND T.person = $6` (erasing a person). No other form exists: no DDL, no
`TRUNCATE`, no `COPY`, no function call beyond the three above.

Two properties are tested as invariants of `sql.go`:

- **The organisation's condition is in the outer `WHERE` of every `DELETE` and `UPDATE`**, not only in the subselect
  that picks the batch. Whatever the batch subselect returns, a row that does not satisfy the condition at the moment
  it is deleted is not deleted.
- **Every chain ends in a parameter.** `pred` recurses until a direct or prefix form; a statement without `$1` (or
  `$2`/`$3`) cannot be built, because `Compile` refuses a table whose chain does not end in one.

### 4.5 The operations

**Plan / count** (`kind: plan`). One `REPEATABLE READ READ ONLY` transaction: session settings, then one count per
table. Offered to operators at any time. maturad also runs it by itself when an organisation becomes
`pending_deletion` and again when its binding becomes `retiring`, wherever a login exists: those counts are the
"before" of the report, and the number the deletion page shows during the grace period.

**Check** (`kind: check`). The same counting, and a verdict:

| Result | When | Effect on a retiring binding |
|---|---|---|
| `verified` | No finding that fails counting; every table of `tables` counts zero apart from `keep`; and the login is proven able to see rows (below) | `deleted` |
| `rows_remain` | Some table counts more than its kept rows | held |
| `incomplete` | `unmapped-table`: the tables named are empty but the map does not cover the database | held |
| `unproven` | Zero everywhere, but the login is subject to row-level security and has never been seen to read a row | held |
| `failed` | The database could not be reached, the login was refused, or a plan finding fails counting | held, retried |

*Why `unproven` exists.* A login without `BYPASSRLS` on tables with forced policies sees zero rows whenever its session
settings do not satisfy the policy. Zero would then prove nothing. So a login is **proven** when a run with the same
login and the same map hash has counted at least one row: the registration test (5.2) looks for one among the app's
live organisations, and the "before" count of the organisation being deleted is another. An organisation that never
held a row passes on the strength of the registration test.

**Delete** (`kind: delete`).

1. Refused unless the caller states that the organisation is `deleting` and the binding `retiring` (maturad knows; the
   agent and the CLI ask maturad, 7.2). Never during the grace period, never for a live organisation.
2. Takes the advisory lock `(hashtext('matura.data'), hashtext(<tenant id>))` on its connection and holds it for the
   run. A second engine on the same organisation in the same database (maturad, an agent, an operator's CLI) fails at
   once with `busy`. Advisory locks need no privilege.
3. Compiles the plan; any finding that fails deleting ends the run before a row is touched.
4. Counts every table (`counted`): the dry run. A delete run always holds its own. This answers "dry run first?":
   yes, by construction, for `matura` and `agent`; the human gate is the approval of the map (4.8), not a second
   button.
5. Table by table in order, batch by batch. Each batch is one transaction: `SET LOCAL lock_timeout = 10s`,
   `statement_timeout = 30s`, `idle_in_transaction_session_timeout = 60s`; the session settings; one `DELETE`; commit.
   Then a pause of 50 ms. A table is done when a batch deletes no row.
6. **Count guard.** For each table, `deleted` may not exceed `counted + max(batch, counted / 100)`. The allowance is
   for rows the app wrote between the count and the delete. Beyond it the run stops with `count-guard`: either the
   app is still writing for a closed organisation or something is wrong, and both need a person.
7. Counts every table again (`remaining`). Zero apart from `keep` everywhere: result `deleted`. Otherwise
   `rows_remain`.

| Property | How |
|---|---|
| Idempotent | A row is deleted only if it is there. A second run finds zero and reports `deleted` with `deleted: 0` |
| Resumable | Nothing but the database's own state is needed. A run that stopped is run again: it counts, and continues with the tables that still hold rows. The report of the interrupted run stays as `failed` or `running`; the totals of a binding are the sum over its delete runs |
| Fair | `Options.Budget` (30 s in the provisioner) ends a turn between batches; the next round continues |
| A lock or statement time-out | The batch is tried again up to 5 times, 1 s apart, then the run ends `failed` with `lock-timeout` and is retried with the provisioner's back-off |
| Partial failure | What was deleted stays deleted; a deletion cannot be undone and the engine does not pretend to. The run is `failed` with the table, the SQLSTATE and the constraint's name. The binding stays `retiring`. Matura never marks `deleted` on a partial result |
| Error texts | Only the SQLSTATE, the table and the constraint are kept. Postgres's message and detail (`Key (email)=(…) is still referenced`) can hold row values and are dropped |
| Limits | At most 500 tables, chains 8 deep, batches of at most 10000 rows, one connection, no parallel statements |

### 4.6 Logins and grants

| Login | Used for | Privileges |
|---|---|---|
| `check` | plan, check, isolation | `CONNECT`; `USAGE` on the schemas; `SELECT` on the **key columns only** of mapped tables: organisation column, link columns, the parent's column, primary-key columns, the `keep` column. No content column, never a `secret` column. `count(*)` needs `SELECT` on any one column |
| `delete` | the above and delete | The same column-level `SELECT`, and `DELETE` on the tables of `tables`. From W11, `UPDATE` on the columns `person.clear` names. A table without a primary key needs table-level `SELECT` (for `ctid`); `matura data grants` says so beside the line |
| `owner` | `delete.by: matura` on `shared` + `platform` | The owner login Matura already holds for the app's shared database (`binding.owner_role_secret`). No new credential |

Both registered roles are `NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT`, own nothing, and
have `CONNECTION LIMIT 2`. The registration test refuses a login that is a superuser, has `BYPASSRLS`, owns a mapped
table, or can `TRUNCATE`, `INSERT` or create in the schema: Matura will not hold more than it needs.

`matura data grants --purpose check|delete --role NAME` prints the `CREATE ROLE` and `GRANT` statements from the map
(golden-file tested), for the operator or the app's developer to run. Matura never runs them. The policies of an app
with row-level security apply to these roles like to any other; the `session` block is what lets them see the one
organisation they ask about, and nothing else.

### 4.7 The contract tables

`matura_tenant`, `matura_workspace`, `matura_user`, `matura_membership`, `matura_role_grant` are built into the engine
(`internal/datamap/contract.go`); a map may not list them. If they exist in the database:

- **check** counts `matura_workspace`, `matura_membership` and `matura_role_grant` for the organisation, and the
  `matura_user` rows that belong to no other organisation. Rows left are `rows_remain` like any table's.
- **delete** removes, last: role grants; then memberships and, in the same statement, the users who have no
  membership in another organisation (`WITH gone AS (DELETE FROM matura_membership WHERE tenant_id = $1 RETURNING
  user_id) DELETE FROM matura_user …`, so that the foreign key holds and the condition still names the
  organisation); then workspaces. The `matura_tenant` row stays, so that a late or replayed event cannot create the
  organisation again. It is reported as kept.

Other `matura_*` tables (`matura_app_role`, `matura_sync_cursor`, `matura_inbox`, `matura_contract`) hold no
organisation's data and count as shared.

### 4.8 Approval of a map

`delete.by: matura` and `agent` run only for a map hash that an operator approved. The approval is a person's:
`POST /admin/v1/apps/{slug}/data/{service}:approve` with the hash they saw, from their own sign-in, never a token. The
page shows the tables, who deletes, and the latest plan's counts for a live organisation.

Without approval a retiring binding of such a service waits, with the reason in `binding.error` ("the data map of
main awaits an operator's approval"), and the stuck-deletion alert covers it. Checking (`delete.by: app`) needs no
approval: it cannot destroy anything.

### 4.9 Export and erasing a person (later; fixed here only as far as the map needs)

**Export (W10).** `kind: export`. One file per table of `tables` with `export` not false, as JSON lines, columns in
catalogue order without the `secret` ones, rows ordered by primary key, read in one `REPEATABLE READ READ ONLY`
transaction; a `manifest.json` beside them with the report. Needs a login with `SELECT` on the exported columns, which
is more than the check login has: a third purpose, `export`, decided in W10. With `delete.by: app` the portal links to
the app's own export where it has one.

**Erasing a person (W11).** `kind: erase`. For each table with `person`: `erase: delete` deletes the organisation's
rows whose `person.column` equals the person's id in the app; `erase: clear` sets the listed columns to null. The
missing piece is how Matura's user id becomes the app's person id (in AgentCanvas `app_user.id` is its own). W11's
design note adds a `people` entry to the map for that; until then `person` marks are stored and shown, and do nothing.

## 5. Claims, the hold, and the binding's states

### 5.1 State machine

The states of a binding do not change (`requested → provisioned → ready → retiring → deleted`, and `failed`). No column
is added to `binding`. `data_deleted_at`, which today is set only for platform-managed storage, becomes "when the
deletion was claimed or done" for every binding.

| Binding (retiring) | Today | With this record |
|---|---|---|
| `manager: app`, no map or no check login | `:deleted` → `deleted` | The same. The report page says "not checked: no login registered" |
| `manager: app`, `by: app`, map and check login | `:deleted` → `deleted` | `:deleted` records the claim (`data_run` of kind `claim`), sets `data_deleted_at` and `next_attempt_at = now()`, and leaves the binding `retiring`. The provisioner runs a check. `verified` → `deleted`. Anything else → **held** |
| `by: agent` | | The agent deletes and calls `:deleted` with its report: from there as the row above (checked if a login exists, otherwise the agent's report stands) |
| `by: matura`, `manager: app`, delete login, map approved | | The provisioner takes the binding without waiting for `data_deleted_at`, runs delete turns until `deleted`, sets `data_deleted_at`, marks the binding `deleted` |
| `by: matura`, `shared` + `platform`, map approved | Waits for `:deleted`, then `Drop` does nothing | The same engine with the owner login, then `PlacementDropped` |
| `schema` or `database` + `platform` | Waits for `:deleted`, then drops the namespace | Unchanged |

An app that calls `:deleted` although the manifest says `matura` or `agent` is not refused: its call is recorded as a
claim and the engine still runs.

`:deleted` accepts an optional body, `{"report": {"counts": {"conversations": 12, "projects": 3}}}`: at most 200
entries, keys `^[a-z0-9_.-]{1,64}$`, values non-negative integers; anything else is 422. It is the app's own words and
is shown as such. The agent sends the engine's report (section 6) in the same field.

### 5.2 The hold (decision D4)

A binding is **held** when a claim or a vouch is followed by a check whose result is not `verified`.

- It stays `retiring`. `binding.error` holds one line for operators ("rows remain in 3 tables after the app's claim;
  see the report"). The event `matura.binding.data_held` goes to the app (new; the binding's `version` rises, its
  state does not). The tenant's audit log gets `binding.data_held` with totals.
- The check is repeated with back-off, from 1 minute to at most 1 hour, for as long as the binding is retiring. An app
  that claimed early and finishes later leaves the hold by itself.
- `failed` (unreachable) holds too. Reason: an operator who registered a login asked for checking; finishing unchecked
  because a network path was down would be the silent trust this design removes.
- The alert `MaturaTenantDeletionStuck` covers a held binding after 7 days as today; a new metric and alert,
  `MaturaAppDataHeld`, fires after 1 hour, because a held deletion has a known cause.

**The operator's vouch** (`POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}:data-deleted`) is the override,
and stays the way out for an app that is gone.

| Situation | The vouch |
|---|---|
| No check login for the service | As today: the operator's word, audited. The report says `vouched`, "not checked" |
| A check login exists and no check finished in the last hour | 202 with the queued run; nothing changes. The operator calls again when it has finished |
| The latest check is `verified` | The binding is finished as after a claim |
| The latest check is anything else | 409 `data-held` with the totals, unless the body is `{"override_hold": true, "reason": "<10 to 500 characters>"}`. With it, the binding is finished; `binding.data_deleted_confirmed` records `held: true`, the run's id, the tables and rows that remained, and the reason, in the tenant's and the installation's logs |

The report of an overridden deletion says so to the customer: "an operator confirmed the deletion while N rows were
still counted", without the reason's text.

### 5.3 The provisioner

`internal/placement` stays the only place in maturad that connects to databases outside Matura's own.

- `Provisioner.Round` gains one turn per loop, after `nextPlacement`: `nextData`. It takes the next due data job
  (`Store.NextDataJob`): a claimed binding to check, a `matura` binding to delete, a queued operator run, a due
  isolation check. One job per loop iteration, each bounded by `Options.Budget` (30 s), so roles and passwords keep
  their turns (spec §7.3 "Order of work").
- `NextPlacementJob` is not changed for `manager: app`. For `shared` + `platform` with `by: matura` its condition
  `state = 'retiring' AND data_deleted_at IS NOT NULL` gains "or the service's map says `matura` and is approved",
  read from the manifest in the same query's row.
- A new file, `internal/placement/data.go`, opens the connection (a registered login through `Store.DataLogin`, or the
  owner login through the existing `Postgres.connect` path), calls `internal/datamap`, and records the outcome through
  the store. `Postgres.Drop` itself stays as it is.
- Older replicas during a rolling upgrade: one that handles `:deleted` marks an app-managed binding `deleted` at once,
  unchecked, as today; one that leads the provisioner never runs data jobs. Both are safe; the first is visible as a
  deletion without a report.
- `ensureBindings`' upsert that re-requests a deleted binding does not reset `data_deleted_at` today. W6 adds it to
  the `SET` list, since the column now gates the check.

### 5.4 Safety against deleting another organisation's rows

| # | Guard | Where |
|---|---|---|
| 1 | The organisation's id is a bound parameter in every statement; no value is ever part of SQL text | `sql.go`, 4.4 |
| 2 | The condition is in the outer `WHERE` of every `DELETE` | 4.4 |
| 3 | A table whose chain does not end in an organisation column or a prefix cannot be compiled; a missing column or a wrong type fails the plan before any statement | 4.2 |
| 4 | A prefix needs a separator, so one id is never the start of another value | 3.3 |
| 5 | Identifiers are checked against the catalogue and quoted by one function | 3.7 |
| 6 | Where the app has row-level security, the `session` settings make the database itself refuse other organisations' rows, even with a wrong map. Cascades are not covered by policies, which is one reason the engine does not use them | 3.2 |
| 7 | The count guard stops a run that deletes more than it counted | 4.5 |
| 8 | Deleting runs only for an organisation that is `deleting`, with a binding that is `retiring` | 4.5 |
| 9 | `matura` and `agent` need a map hash approved by a person; a manifest update that changes the map removes the approval | 4.8 |
| 10 | The registered roles cannot `TRUNCATE`, alter or create, and the test refuses roles that can | 4.6 |
| 11 | One engine per organisation and database at a time | 4.5 |

What none of these stops: a map that names the **wrong column of the right type** (for example a `created_by`
organisation in place of the owning one) deletes rows that the declared column ties to the organisation. Guards 6 and
9, the dry-run counts on the approval page, and the isolation check's cross-parent finding are the answers; the ADR
does not claim more.

## 6. Reports, events and audit entries

### 6.1 The report

One JSON document per run, stored in `data_run.report`, returned by the API, printed by the CLI with `--json`, and
sent by the agent with `:deleted`.

```json
{
  "format": "matura.data.report/v1",
  "kind": "check",
  "result": "rows_remain",
  "app": "agentcanvas", "service": "main",
  "tenant_id": "6b1f…",
  "map": { "hash": "sha256:9c1e…", "version": 1, "tables": 67, "by": "app" },
  "runner": { "by": "matura", "engine": "1.4.0", "login": "check", "rls_subject": true, "proven": true },
  "started_at": "2026-12-20T10:00:00Z", "finished_at": "2026-12-20T10:00:02Z", "duration_ms": 1840,
  "totals": { "tables": 67, "counted": 1240, "deleted": 0, "kept": 2, "remaining": 31 },
  "tables": [
    { "table": "public.checkpoints", "order": 1, "counted": 31, "deleted": 0, "kept": 0, "remaining": 31,
      "batches": 0, "ms": 12 }
  ],
  "contract": [ { "table": "matura_membership", "counted": 0, "deleted": 0, "remaining": 0 } ],
  "files": [ { "root": "workspaces", "found": 3, "deleted": 3, "failed": 0 } ],
  "findings": [ { "code": "unmapped-table", "table": "public.new_feature" } ],
  "error": null
}
```

| Field | Values |
|---|---|
| `kind` | `plan`, `check`, `delete`, `claim`, `vouch`, `isolation`, `export`, `erase` |
| `result` | `counted` (plan), `verified`, `rows_remain`, `incomplete`, `unproven`, `deleted`, `claimed`, `vouched`, `passed` and `findings` (isolation), `running`, `failed` |
| `runner.by` | `matura`, `agent`, `app`, `operator` (a vouch), `cli` |
| `error` | `{ "code": "lock-timeout" \| "count-guard" \| "busy" \| "unreachable" \| "login-refused" \| "sqlstate", "sqlstate": "23503", "table": "…", "constraint": "…" }` |

A report holds table names from the manifest, counts, times, codes and ids of organisations and runs. It holds **no**
row value, no column content, no email address, no host name and no database error text. Who started a run is in the
row (`data_run.actor`, as `job.actor`: kind and id), not in the report. Tables with zero everywhere may be left out of
`tables` when the report would pass 256 KB; `totals` always covers all.

### 6.2 Events to apps

| Type | When | Data |
|---|---|---|
| `matura.binding.data_held` | A check after a claim was not `verified` | the binding, `run_id`, `result`, `totals` |
| `matura.binding.deleted` (exists) | As today, now after the check | unchanged |

No `placement.data_held` alias: the placement names are kept for what existed (ADR 0010, decision 8), not extended.

### 6.3 Audit entries

Written with `audit` (tenant's log) and `auditOperator` (installation's log), like `binding.data_deleted_confirmed`.
The tenant's entries never carry `operator_detail`.

| Action | Log | Data |
|---|---|---|
| `app.data_map.changed` | installation | app, service, old and new hash, `by`, tables added and removed (names) |
| `app.data_map.approved` | installation | app, service, hash |
| `app.data_login.registered`, `.updated`, `.removed`, `.tested` | installation | app, service, purpose, the secret's fingerprint, the test's result. Never the host in a tenant's log; never the password anywhere |
| `binding.data_claimed` | tenant | app, service, runner (`app` or `agent`), the claim's counts |
| `binding.data_checked` | tenant | app, service, `run_id`, result, totals, map hash |
| `binding.data_held` | tenant and installation | the same, with the number of tables holding rows |
| `binding.data_deleted` | tenant | app, service, `run_id`, runner (`matura` or `agent`), totals, map hash |
| `binding.data_deleted_confirmed` (exists) | tenant and installation | gains `held`, `run_id`, `remaining`, `reason` |
| `app.isolation_checked` | installation | app, service, `run_id`, result, counts per finding code |
| `evidence.app-conformance` | installation | section 8 |

## 7. Data model, API and commands

### 7.1 Migration `0100_data_lifecycle.sql`

New tables only. Listed in `additiveMigrations` (`internal/store/schemacompat_test.go`): an older maturad never names
them. No change to `binding`, none to `job` (whose `kind` has a check constraint).

```sql
CREATE TABLE app_data_login (
    id            uuid PRIMARY KEY,
    app_id        uuid NOT NULL REFERENCES app(id) ON DELETE CASCADE,
    service       text NOT NULL,
    purpose       text NOT NULL CHECK (purpose IN ('check', 'delete')),
    host          text NOT NULL,
    port          integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    database_name text NOT NULL,
    username      text NOT NULL,
    secret        bytea NOT NULL,          -- sealed, associated data "app_data_login:<id>"
    secret_fingerprint text NOT NULL,
    sslmode       text NOT NULL,
    status        text NOT NULL DEFAULT 'untested' CHECK (status IN ('untested', 'ok', 'failing')),
    tested_at     timestamptz,
    test_result   jsonb,                   -- codes only
    proven_at     timestamptz,             -- when a run with this login last counted a row (4.5)
    proven_hash   text,
    created_by    uuid NOT NULL,           -- no reference: erasing the person leaves the record
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (app_id, service, purpose)
);

CREATE TABLE app_data_map_approval (
    app_id      uuid NOT NULL REFERENCES app(id) ON DELETE CASCADE,
    service     text NOT NULL,
    map_hash    text NOT NULL,
    approved_by uuid NOT NULL,
    approved_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, service)
);

CREATE TABLE data_run (
    id             uuid PRIMARY KEY,
    tenant_id      uuid REFERENCES tenant(id),   -- NULL: an isolation check of the app
    app_id         uuid NOT NULL REFERENCES app(id),
    service        text NOT NULL,
    binding_id     uuid,                          -- no reference: the views of older replicas
    kind           text NOT NULL CHECK (kind IN ('plan','check','delete','claim','vouch','isolation','export','erase')),
    state          text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','running','succeeded','failed')),
    result         text,
    runner         text NOT NULL CHECK (runner IN ('matura','agent','app','operator','cli')),
    actor          jsonb NOT NULL,                -- as job.actor
    map_hash       text,
    engine_version text,
    tables         integer NOT NULL DEFAULT 0,
    counted        bigint NOT NULL DEFAULT 0,
    deleted        bigint NOT NULL DEFAULT 0,
    kept           bigint NOT NULL DEFAULT 0,
    remaining      bigint NOT NULL DEFAULT 0,
    report         jsonb,                         -- 6.1; safe for the organisation to read
    operator_detail jsonb,                        -- what names the installation's servers
    final          boolean NOT NULL DEFAULT false, -- the run that ended a binding's deletion
    attempts       integer NOT NULL DEFAULT 0,
    created_at     timestamptz NOT NULL DEFAULT now(),
    started_at     timestamptz,
    heartbeat_at   timestamptz,
    finished_at    timestamptz,
    expires_at     timestamptz,
    CHECK ((state IN ('succeeded','failed')) = (finished_at IS NOT NULL))
);
CREATE INDEX data_run_binding ON data_run (binding_id, created_at DESC, id DESC);
CREATE INDEX data_run_tenant  ON data_run (tenant_id, created_at DESC, id DESC);
CREATE INDEX data_run_app     ON data_run (app_id, kind, created_at DESC);
CREATE INDEX data_run_waiting ON data_run (created_at) WHERE state IN ('queued', 'running');
CREATE INDEX data_run_expires ON data_run (expires_at) WHERE expires_at IS NOT NULL;
```

| Table | Row-level security (enabled and forced, like its neighbours) |
|---|---|
| `app_data_login`, `app_data_map_approval` | `operator_only`, as `job` and `operator_token`: `USING (matura_is_operator()) WITH CHECK (matura_is_operator())` |
| `data_run` | `tenant_isolation`: `USING (tenant_id = matura_current_tenant() OR matura_is_operator()) WITH CHECK (matura_is_operator())`. An organisation reads its own runs and writes none; a run with no organisation is the operators'. `operator_detail` is taken off at the API, as `Binding.HideInstallation` does |

**Secrets.** `app_data_login.secret` is sealed with the installation's key manager (`secrets.KeyManager`, the `s.keys`
the API passes to `CreateServiceInstance`) exactly as `service_instance.admin_secret` is, with the associated data
`app_data_login:<id>`. It is never returned; the API shows the fingerprint. `internal/store/keyrotation.go` gains
`byColumn("app_data_login", "id", "secret", "app_data_login:", "")` so that `POST /admin/v1/keys:rewrap` covers it.

**Addresses.** A registered login's host is an operator's entry, like a service instance's, and is usually on a private
network beside the app. It is therefore **not** put through the rules for tenant-supplied addresses (spec §9.5), which
would refuse it; link-local and metadata addresses are refused always. Only the provisioner's leader and the test call
connect to it.

**Retention.** A `final` run, and the latest `claim`, `vouch` and `check` of a binding, never expire: they are the
evidence of a deletion and are kept with the binding, which is kept for ever. Other runs with an organisation expire 90
days after they finished; isolation runs after 400 days. The purger's hourly retention step deletes expired rows.
Nothing in a run identifies a person (`actor` holds a kind and an id, as `job.actor`).

### 7.2 API

Scopes follow `internal/api/operatortokens.go`. Two new scopes: `data:read` and `data:write`. Every new route under
`/admin/v1` is in `operatorTokenRoutes` or `operatorTokenNever`, as the existing test demands.

| Route | Scope or reason | Does |
|---|---|---|
| `GET /admin/v1/apps/{slug}/data` | `data:read` | Per service: the normalised map, its hash, `by`, the approval, the logins (purpose, host, database, user name, fingerprint, status, `proven_at`; no secret), the latest isolation run |
| `GET /admin/v1/apps/{slug}/data/{service}/grants` | `data:read` | `?purpose=check\|delete&role=NAME`: the statements of 4.6 as `text/plain` |
| `POST /admin/v1/apps/{slug}/data/{service}` | never: "approving what a deletion removes is an operator's own decision" | `{service}:approve`, body `{"map_hash": "sha256:…"}`; 409 when it is not the current hash |
| `PUT /admin/v1/apps/{slug}/data/{service}/logins/check` | `service-instances:write` | `{"host","port","database","username","password","sslmode"}` → 200 with the login, untested |
| `DELETE /admin/v1/apps/{slug}/data/{service}/logins/check` | `service-instances:write` | |
| `POST /admin/v1/apps/{slug}/data/{service}/logins/check/test` | `service-instances:write` | Connects, checks the role (4.6), compiles the plan, looks for a visible row among at most 20 live organisations of the app. Answers the findings as codes |
| `PUT`, `DELETE`, `POST …/test` on `…/logins/delete` | never: "a login that can delete in an app's database is an operator's own decision" | As `check` |
| `POST /admin/v1/apps/{slug}/data/{service}/isolation-runs` | `data:write` | Queues an isolation check; 202 with the run |
| `GET /admin/v1/apps/{slug}/isolation` | `data:read` | The level of section 8 with its evidence and dates |
| `POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}/data-runs` | `data:write` | `{"kind": "plan" \| "check"}` → 202 with the run. `delete` is not offered: only the provisioner starts it, and only for a deleting organisation |
| `GET /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}/data-runs` | `data:read` | Runs, newest first, paged as other lists |
| `GET /admin/v1/data-runs` | `data:read` | `?held=true`, `?state=`, `?kind=`, `?app=`: the operator page of deletions that wait |
| `GET /admin/v1/data-runs/{id}` | `data:read` | One run with its report and `operator_detail` |
| `POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}` (exists) | `service-instances:write` (as today) | `{service}:data-deleted` with the optional body of 5.2 |
| `GET /v1/tenants/{tid}/apps/{app}/data` | the organisation's admins, as `GET /v1/tenants/{tid}/bindings` | What section 9 shows: lines per service, who deletes, the latest counts, the latest report's totals. No host, no error text |
| `GET /v1/tenants/{tid}/apps/{app}/data/runs/{id}` | the same | A report without `operator_detail` |
| `GET /v1/apps/{app}/data` | the app's credentials | The stored map, its hash and whether it is approved: what the agent runs |
| `GET /v1/apps/{app}/bindings?state=retiring` | the app's credentials | The existing list with a state filter, for the agent's catch-up |
| `POST /v1/apps/{app}/bindings/{service}` and `/v1/apps/{app}/placements/{tid}` (exist) | the app's credentials | `:deleted` with the optional `report` of 5.1 |

A run as the API returns it: the columns of `data_run` (without `operator_detail` outside `/admin`), with `report`
inline. Lists leave `report` out.

`api/openapi.yaml`, the three SDKs' manifest types and their `placement_deleted`/`binding_deleted` helpers (the
optional report) change with W3 and W6.

### 7.3 `matura data`

A new command in `cmd/matura` (`data.go`), listed in `usage`. The database address is never an argument (arguments
show in process lists): `--database-url-env NAME` (default `DATABASE_URL`) or `--database-url-file PATH`.

| Command | Needs | Does |
|---|---|---|
| `matura data lint --manifest FILE` | nothing | Validates the block offline; prints the normalised map and its hash |
| `matura data plan --manifest FILE [--service main]` | a database | Compiles: order, findings, coverage. Exit 1 on a finding that fails counting |
| `matura data count --manifest FILE --tenant ID` | a database | The dry run: counts per table |
| `matura data check --manifest FILE --tenant ID` | a database | The verdict of 4.5. Exit 0 only for `verified` |
| `matura data check --manifest FILE --isolation [--tenant ID …]` | a database | Section 8 |
| `matura data grants --manifest FILE --purpose check\|delete --role NAME` | nothing | Prints the statements of 4.6 |
| `matura data delete --manifest FILE --tenant ID --dry-run` | a database | As `count`, with the order the deletion would take |
| `matura data delete --manifest FILE --tenant ID --confirm ID` | a database, `MATURA_URL`, an operator token with `data:write` | Asks maturad that the organisation is `deleting`, the binding `retiring` and the local map's hash the approved one; refuses otherwise. `--confirm` repeats the id. Records the report in maturad (`runner: cli`) |
| `matura data runs --tenant ID --app SLUG` | `MATURA_URL`, `data:read` | Lists reports |
| `matura data rls --manifest FILE` (V7) | nothing | Prints policy statements for the app's own migration |
| `matura data agent` | below | `delete.by: agent` |

`--json` on every command prints the report of 6.1.

**`matura data agent`.** One process beside the app, one per app. Settings: `MATURA_URL`, `MATURA_APP` and the app's
secret as the Go SDK reads them; `DATABASE_URL` (a delete login, 4.6, which never leaves the app's side);
`--service main`; `--root NAME=PATH` for each `files` root; `--once` for a single pass.

1. Every 30 seconds, and at start: `GET /v1/apps/{app}/bindings?state=retiring`.
2. For each such binding of its service whose organisation is `deleting`: `GET /v1/apps/{app}/data`. If the service's
   `delete.by` is not `agent`, or the map is not approved, it does nothing and logs why.
3. Runs the engine with the map **maturad returned** (not a local file): plan, files, delete, count.
4. On `deleted`: `POST …/bindings/{service}:deleted` with the report. On anything else it reports nothing and tries
   again at the next pass; maturad sees a retiring binding and, after 7 days, the alert.

It does not use the change feed in version 1: polling a short list is enough for a deletion that has waited through a
grace period, and it keeps the agent free of a cursor to store. It serves no port.

## 8. Isolation checks on the same map (V3, V4, V5)

`kind: isolation`, operation `Plan.Isolation`, the check login, read-only. One run per app and service, not per
organisation; `sample` is up to 20 live organisations of the app (all of them when fewer).

| Check | Finding code | Needs |
|---|---|---|
| Every table is mapped or excused | `unmapped-table` | catalogue |
| The organisation column is `NOT NULL`; no row has a null one | `nullable-tenant`, `null-tenant` (with a count) | catalogue; one count per direct table |
| No child points at a parent of another organisation: a table with a direct column **and** a foreign key to another mapped table whose organisation differs | `cross-tenant-parent` (count) | one count per such pair |
| No row of a soft-linked table lacks its parent; no row of a prefix table matches no organisation of the form | `orphan-rows` (count) | one count per table |
| For tables with `protection: rls`: row-level security enabled, forced, and at least one policy | `rls-off`, `rls-not-forced`, `no-policy` | `pg_class`, `pg_policy` |
| `runtime_role` exists and is not a superuser, has no `BYPASSRLS`, owns no mapped table, is a member of no role that does | `runtime-superuser`, `runtime-bypassrls`, `runtime-owner` | `pg_roles`, `pg_auth_members` |
| Function check, per sampled organisation, in a read-only transaction with the `session` settings for it: the count of rows of each `rls` table whose organisation is **not** that one is zero; and with the `{tenant_id}` settings left unset, every count is zero | `rls-leak`, `rls-open` | counts |

`SET LOCAL` and `set_config(…, true)` end with the transaction, so the check never changes a session for anybody else.
The function check tests the policies as the **check** login meets them; that the app sets the organisation on each
request is what the kit shows, not this check.

**Where results live.** A database result is a `data_run` of kind `isolation`: no table of its own. A kit result (V3)
is recorded through the **existing** evidence call, `POST /admin/v1/evidence` (scope `evidence:write`), with a new kind
`app-conformance` in `readiness.EvidenceKinds` and details `{app, manifest_hash, kit_version, build, checks, failed}`:
it lands in the installation's audit chain as `evidence.app-conformance`, tamper-evident like restore tests. So V3
needs **no migration**; the isolation audit's `0101_app_evidence.sql` is not created.

**Level shown** (isolation audit 5.4), computed in `internal/store` from the profile, the latest isolation run and the
latest `app-conformance` evidence: evidence counts when it is at most 30 days old and names the app's current manifest
hash (kit) or map hash (database). `Database-enforced` needs an isolation run with result `passed` whose service says
`protection: rls`; tables with `protection: app` are listed as the declared exceptions (V-D8).

**V5.** The provisioner's `nextData` queues an isolation run per app and service with a check login once a day and
after a change of the map's hash. No new `job` kind. Metric `matura_app_isolation_check_failed`, alert
`MaturaAppIsolationCheckFailed`, readiness control `app-isolation`.

## 9. What stays outside, and what the portal shows

Outside every runner, and said so: files the runner cannot reach (maturad reaches none; the agent only its roots),
`objects` and `keys` the app made itself, queues and search engines without a driver, work in the app's memory, logs,
read replicas and other copies nobody named, anything sent to another company, and backups.

The organisation's app page (`GET /v1/tenants/{tid}/apps/{app}/data`) shows these lines, built from the map, the
profile and the reports. Words in *italics* are filled in.

| Line | Shown when |
|---|---|
| "*App* keeps this organisation's records in *n* tables of its own database. *It deletes them itself / Matura deletes them / Matura's agent beside the app deletes them* when the organisation is deleted, after the grace period." | A map exists |
| "Matura counts the rows afterwards and keeps a report. Last counted: *n* rows on *date*." | A check login is registered and proven |
| "Matura cannot check this app's database: the deletion is the app maker's statement." | A map exists, no check login |
| "This app has not declared what it holds. Matura cannot delete or check its data." | No map |
| "Also deleted by the app: *files / stored objects / cache keys*." or "Deleted by Matura's agent: project folders." | `files`, `objects`, `keys` |
| "Kept: *table*: *reason*." | `shared` entries with a `column`, and `keep` |
| "Not deleted by us: *what* (*yours to delete in your own tools / the operator's backups, kept N days*)." | `outside`; N from the installation's stated backup retention |
| "Separation between organisations: *level*, *evidence*, checked on *date*. Not covered: *exceptions*." | Section 8 |

After a deletion the operator's page, and the report an operator can hand to the former customer, say one of:
"Deleted and counted: 0 rows left in *n* tables on *date*" · "Deleted by the app; not checked" · "An operator confirmed
the deletion while *m* rows were still counted" · "An operator confirmed the deletion; not checked".

Per integration profile (plug-and-play 5.4): `gateway` and `oidc` apps usually have no Matura code, so `agent` or
`matura` is their route and the first line reads accordingly; `directory` apps add the contract tables' line
("Matura's own tables in the app's database: removed"); `placement` apps in `schema` or `database` mode show today's
line ("this organisation's own storage is dropped") and no map lines.

## 10. Build order

Every package updates `CHANGELOG.md` and the documents the deletion review lists for it.
"Postgres tests" run against `internal/testdb`.

### W3 — the `data` block (no engine, nothing connects anywhere)

| File | Work |
|---|---|
| `internal/datamap/types.go`, `ident.go`, `validate.go`, `hash.go` (new) | Types of section 3; `Normalize`; identifier rule; hash |
| `internal/store/manifest.go` (changed) | `Data *datamap.Data`; call `Normalize` after `normalizeStorage`; check service names and the `shared` mode against `StorageServices` |
| `internal/store/manifestdiff.go` (changed) | The preview line of 3.8 |
| `internal/store/apps.go` (changed) | On apply: `app.data_map.changed`. (The approval's removal comes with W6, which makes the table) |
| `api/openapi.yaml`, `sdk/{go,python,typescript}` manifest types, `docs/guide/designing-apps-for-matura.md`, spec §7.2 and §7.9.2, contract §6 (changed) | The block, documented |
| `web/portal/src/operator/AppManifest.tsx` (changed) | "What this app holds and who deletes it", read-only |
| `e2e/fixtures/agentcanvas-manifest.json` (changed) | The draft of 3.9 |

Tests: a table of 422 cases, one per rule of 3.2 to 3.7 (each identifier refusal; a dot inside a name; a 64-byte name;
both `parent` and `starts_with`; a parent that is not listed; a table listed twice; a `matura_*` table; a session key
without a dot, and `pg_x.y`; a separator missing; an unknown field); names that need quoting are **accepted** (`Order`,
`user`, `my table`, `tête`); normalisation is stable (apply twice, same hash); table order does not change the hash; a
stored manifest without `data`; the preview line; the 3.9 draft passes.

### W4 — the read-only engine and the CLI (Opus 5.5)

| File | Work |
|---|---|
| `internal/datamap/catalog.go`, `plan.go`, `sql.go`, `count.go`, `report.go`, `grants.go`, `contract.go` (new) | Sections 4.1 to 4.7 without delete |
| `cmd/matura/data.go`, `main.go` (new, changed) | `lint`, `plan`, `count`, `check`, `grants`, `delete --dry-run` |
| `docs/guide/data-map.md` (new) | For developers and operators |

Postgres tests: parent chains 1, 4 and 8 deep, and 9 refused; a soft link; a prefix table where organisation `…a1`'s
prefix is the start of another value (`org:<id>x`, `org:<id>` alone, `org:<id>.a`); `keep`, with a null in the keep
column; an unmapped table; a partition and an extension's table not reported; each finding of 4.2; two organisations
with interleaved rows counted apart; **names that need quoting** in every position (schema `My Schema`, table `Order`,
columns `user` and `Org Id`, a table named `a"b` refused at lint); a table name that is a SQL fragment
(`x; DROP TABLE y`) accepted by lint as a name, reported `missing-table`, and no statement sent; the tenant id given
as a string with a quote never reaches SQL text (the API of the package takes `uuid.UUID`); the check login with
column-level grants only can run every counting statement, and cannot read a content column; under forced row-level
security the count with wrong session settings is zero and the verdict is `unproven`, not `verified`; golden files for
`grants` and for every statement form; a grep test that only `sql.go` contains SQL keywords; a count on a table of 10
million rows with and without an index, with the time recorded (the `no-index` warning must appear).

To settle by a first test before the rest is written: that `count(*)` works with column-level `SELECT` only, and that a
policy's sub-select on a parent works for a role that holds `SELECT` on the parent's key column only. Both are
assumed in 4.6.

### W6 — claims, reports, the migration (can follow W4 directly)

| File | Work |
|---|---|
| `internal/store/migrations/0100_data_lifecycle.sql` (new); `schemacompat_test.go` (changed) | Section 7.1 |
| `internal/store/datalifecycle.go` (new) | Logins (seal, open, test result), approvals, runs, `NextDataJob`, the level of section 8 |
| `internal/store/bindings.go` (changed) | `BindingDataDeleted`: the claim path of 5.1, the optional report; `ensureBindings` resets `data_deleted_at` |
| `internal/store/lifecycle.go` (changed) | `ConfirmBindingDataDeleted`: the table of 5.2; `PurgeDueTenants` and the deletion request queue the "before" plan |
| `internal/store/keyrotation.go`, `retention.go`, `health.go`, `apps.go` (changed) | Rewrap; expiry; the held count; approval removed on a hash change |
| `internal/placement/data.go` (new), `provisioner.go` (changed) | `nextData`: check after a claim, queued runs, the hold's back-off |
| `internal/api/data.go` (new), `server.go`, `operatortokens.go`, `bindingdeleted.go`, `bindings.go`, `placements.go` (changed) | Section 7.2 |
| `internal/metrics`, `deploy/helm/matura/templates/prometheusrule.yaml`, `docs/guide/alerts.md` (changed) | `MaturaAppDataHeld` |
| `web/portal/src/operator/` (new page `DataDeletions.tsx`; `Apps.tsx`, `TenantDetail.tsx` changed), `web/portal/src/pages/Apps.tsx` (changed) | Logins, approval, held deletions with the vouch behind a typed confirmation, the lines of section 9 |
| SDKs (changed) | The optional report on `:deleted` |

Tests: store and API tests for every row of 5.1 and 5.2 (a claim with rows left is held and emits
`binding.data_held`; the app finishes later and the hold ends by itself; a vouch without override is 409; with
override it is recorded with the totals; a vouch with no recent check is 202); no login registered behaves exactly as
today; an unreachable database holds and retries; the tenant reads its own run without `operator_detail` and cannot
read another's (beside `isolation_test.go`); tokens: every new route is in one of the two lists, the delete-login and
approve routes refuse a token; rewrap covers the new secret; a report with a string value in `counts` is 422; an old
replica's direct `deleted` leaves no broken state; fairness (`fairness_test.go`): a check on a slow database does not
delay a role change.

### W5 — the deleting half (Opus 5.5, then an independent review by Fable 5.2 before merge)

| File | Work |
|---|---|
| `internal/datamap/delete.go` (new); `sql.go`, `plan.go`, `contract.go` (changed) | Section 4.5 delete, the order of 4.3 with cycles, the contract tables' statements |
| `cmd/matura/data.go` (changed) | `delete --confirm` |

Postgres tests, the adversarial ones first:

1. **Another organisation's rows.** Organisations A and B with interleaved rows in every table form. Delete A. Before
   and after, a checksum of every table restricted to B (`md5` of the ordered rows) is equal, and A counts zero.
2. **A map that would delete another organisation's rows**, in each way a map can be wrong: a child whose declared
   parent column points at a table shared between organisations (refused by `parent-not-unique` or deletes only what
   the chain ties to A, checked by 1); a prefix without separator (refused at lint); under forced row-level security
   with correct `session`, a map that names a wrong column deletes nothing of B's, and the test shows the same map
   without the policies would have: the reason guard 6 exists; a `shared` table is never deleted from, whatever the
   map says about it.
3. **The outer condition.** A hook between the batch subselect and the delete (a second connection that updates a
   picked row to organisation B, with the lock released in between) cannot make the engine delete it.
4. **Names that need quoting**, as W4, now deleted from.
5. **Concurrent writes.** A writer inserts rows for A during the run: fewer than the allowance, the run ends
   `rows_remain` or `deleted` at the final count and never errors; more than the allowance, it stops with
   `count-guard`. A writer holding row locks causes `lock-timeout`, the retries, then `failed`, and the next run
   finishes.
6. **A table of 10 million rows** (built with `generate_series`, marked slow, run nightly and before a release):
   batches stay under the statement time-out, memory stays flat, the run survives being cancelled at a random batch
   and resumed, and the total equals the count. The same without an index on the organisation column, to know the
   cost and confirm the warning.
7. Killed mid-run (context cancelled, connection closed) at every table boundary: the next run finishes; nothing of B
   changes.
8. Two engines at once: the second answers `busy`.
9. A foreign key from an unmapped table: refused before any row is deleted. A cycle: refused. A self-reference with
   `CASCADE`: deleted, counted.
10. `keep`: exactly the kept rows remain. The contract tables: a person in A and B keeps their `matura_user` row; a
    person only in A loses it.
11. The delete login can do nothing else: `TRUNCATE`, `UPDATE`, `INSERT`, `DROP` all fail for it, and the engine never
    tries them (statement log of the test database).
12. Error texts: a failed batch on a table with an email column leaves no value in the report.

### W7 — the provisioner deletes (`delete.by: matura`; Opus 5.5 for `internal/placement`)

| File | Work |
|---|---|
| `internal/placement/data.go`, `provisioner.go` (changed) | Delete turns with the budget; the owner login for `shared` + `platform` |
| `internal/store/placements.go` (changed) | `NextPlacementJob`'s condition (5.3); `PlacementDropped` after a zero count |
| `internal/store/datalifecycle.go` (changed) | Delete jobs; approval required |
| Spec §7.3 step 5, §7.9.4, §7.9.6; `docs/guide/upgrade.md` (changed) | |

Start with `shared` + `platform`, where no new credential exists (D5); `manager: app` with a registered delete login
in the same package, behind the approval.

Tests (`internal/placement/lifecycle_test.go`, `fairness_test.go`): a retiring binding is deleted without `:deleted`;
not before approval; not for an organisation that is only `pending_deletion`; a restart in the middle; a long
deletion takes turns with role changes; the binding becomes `deleted` only after a zero count; an old replica leading
the provisioner waits for `:deleted` and harms nothing; the shared database and the other organisations' rows are
untouched (checksums, as W5.1).

### W8 — `matura data agent`

| File | Work |
|---|---|
| `cmd/matura/dataagent.go` (new) | Section 7.3 |
| `internal/datamap/files.go` (new) | The `files` layouts; the name rule; removal inside the root only (`os.Root`) |
| `internal/api/bindings.go` (changed) | `?state=` on the app's list; `GET /v1/apps/{app}/data` if W6 did not add it |
| `deploy/` Compose example and Helm values, `docs/guide/data-map.md` (changed) | |

Tests: end to end against `e2e/fixtures/notes_app.py` extended with a folder per note book; a column value of `..`,
`a/b`, an absolute path and a symbolic link out of the root are each skipped and reported, and nothing outside the
root is touched; folders go before their rows; an unapproved map does nothing; the agent's report arrives and a check
login then verifies it; two agents: the second is `busy`.

### V3 — recording kit evidence

| File | Work |
|---|---|
| `internal/readiness` (changed) | Kind `app-conformance` in `EvidenceKinds`, with the detail fields of section 8 validated |
| `cmd/matura-conformance/main.go`, `internal/conformance` (changed) | `--report-to` with an operator token of scope `evidence:write` |
| `internal/store/datalifecycle.go` or `readiness.go` (changed) | Latest evidence per app; audit action as it falls out of `RecordEvidence` |

Tests: a report is recorded and listed; a wrong manifest hash is shown as out of date; a token without the scope is
refused. No migration.

### V4 — the isolation check (on W4; Sonnet 5.5)

| File | Work |
|---|---|
| `internal/datamap/isolation.go` (new) | Section 8 |
| `cmd/matura/data.go` (changed) | `check --isolation` |
| `internal/placement/data.go`, `internal/store/datalifecycle.go`, `internal/api/data.go` (changed, after W6) | Runs of kind `isolation`; the level |

Postgres tests, one per finding code: a table without a policy; a policy not forced; a bypassing runtime role; an
owner runtime role; a role that inherits ownership; a null organisation; a child under another organisation's parent;
an orphan checkpoint; a policy that exists and is wrong (`USING (true)`), which only the function check catches; with
no organisation set, a policy that shows everything; and that the check leaves no setting behind on the connection.

**Order.** W3 → W4 → W6 and V4 (in parallel) → V3 → W5 → W7 → W8. Nothing before W5 can change a row in an app's
database.

## 11. Alternatives

- **SQL snippets in the manifest** for hard cases. Rejected by D7: the guarantee that every statement names the
  organisation rests on Matura writing all of them.
- **Relying on `ON DELETE CASCADE`** from the organisation's root rows. Shorter maps, but tables with no foreign key
  lose their only index, cascades are not covered by row-level security, and there would be no count per table.
- **A check login with `BYPASSRLS`.** It would make a zero count a proof without the `unproven` result. Rejected: a
  login that reads every organisation's rows in every app would be the largest isolation risk in the installation
  (V-D4). The proven-login rule costs one more result value instead.
- **Batching by `ctid` everywhere.** Needs no primary key, but needs table-level `SELECT`, against V-D4. Kept only for
  tables without a key.
- **Storing the plan.** A stored plan can be stale; compiling at each run costs a few catalogue queries.
- **A new table for kit evidence.** The evidence call and the audit chain already exist and are tamper-evident.
- **Columns on `binding` for the hold.** Additive too, but `placement` is a view of `binding` for older replicas, and
  the latest `data_run` already says everything.
- **A field per table for the order.** One more thing to get wrong; the catalogue knows the foreign keys.

## 12. Open questions for the owner

Each is decided above as recommended; the owner confirms or changes.

| # | Question | Recommendation | Why |
|---|---|---|---|
| Q1 | When a check login exists and the database cannot be reached, or the login is `unproven`: hold, or finish unchecked? | Hold, with the vouch as override | Registering a login is asking for the check. Finishing silently is the trust this removes |
| Q2 | Must a person approve a map before `matura` or `agent` deletes by it, and again after every change of the map? | Yes; tokens cannot approve | A manifest update must not widen a deletion unseen |
| Q3 | May tokens register a **delete** login? | No; a person only. Check logins: tokens with `service-instances:write` | The one credential that can destroy another product's data |
| Q4 | One database per app and service in version 1 (`UNIQUE (app_id, service, purpose)`)? | Yes | The shared mode is one database. An app spread over several needs a way to tell which binding is where, which `location_label` (free text) is not |
| Q5 | Are registered logins exempt from the private-address rules of spec §9.5 (differs from the deletion review's W6)? | Yes, as service instances are; link-local addresses refused | App databases live on private networks; the rules are for addresses tenants supply |
| Q6 | The contract tables: delete memberships, grants, workspaces and users with no other organisation, keep the `matura_tenant` row? | Yes. W5's builder confirms against contract §5 that a kept row is what stops a replayed event | Email addresses must go; a tombstone must stay |
| Q7 | Kit evidence through the existing evidence call, no `0101` migration? | Yes | Less schema, and tamper-evident already |
| Q8 | Final reports kept for ever with the binding? | Yes | They are the proof a former customer may ask for, and hold no personal data |
| Q9 | Run the "before" count automatically when a deletion is requested and when the grace period ends? | Yes | It is the number on the deletion page, the proof that the login sees rows, and costs one indexed count per table |
| Q10 | A map only for services with the `shared` mode in version 1? | Yes | In the other modes Matura drops the namespace; a map there serves only export, which can lift the rule later |
| Q11 | AgentCanvas: the nine points of 3.9 | Confirm 1 to 7 with `matura data plan` and one isolation run against a restored copy before the map is applied; 8 and 9 with W10 and W11 | The LangGraph tables are another party's schema and may change with its version |
| Q12 | How Matura's user id becomes an app's person id for erasure | Leave to W11's design note (a `people` entry in the map) | Nothing before W11 depends on it, and guessing it now would fix the wrong shape |
| Q13 | The status of this record and its line in `docs/adr/README.md` | Accept with Q1 to Q10; the index line is added with W3's commit | This package wrote one file only |

## 13. Consequences

+ One declaration serves deletion, proof, export, erasure and isolation checks; an app with no Matura code can be
  deleted from and checked.
+ "Data deleted" becomes a counted statement wherever a login exists, and a labelled one ("not checked") where none
  does. The operator's vouch can no longer hide rows that were counted.
+ Nothing destructive exists before W5, and from W5 on every destructive statement carries the organisation's
  condition twice, runs only for a deleting organisation, and only by a map a person approved.
+ No change to `binding`'s states or columns, to `job`, or to any existing API answer.
− Matura may hold logins into other products' databases: one more kind of credential under the key, and a network path
  from the provisioner to app databases.
− A map is a second description of the app's schema and can drift from it. Coverage makes drift visible (`incomplete`)
  at the price of held deletions until the map is updated.
− A deletion that is held stays `deleting`, with its keys not destroyed, until the app finishes or an operator
  overrides. That is the intended price of D4.
− The engine reaches Postgres only. Files need the agent; everything else stays the app's or is said to be outside.
− Counting under row-level security needs the proven-login rule, which is subtle and must be explained in the guide.

## 14. Build notes (W3 and W4, 2026-12-02)

What building the `data` block and the read-only engine settled, changed or added. Where this section and an earlier
one differ, this section holds.

### 14.1 Column-level grants and forced row-level security: tested first

Section 10 asked for two assumptions of 4.6 to be tested before the engine was written. Tested on Postgres 16.16 with a
login that is `NOSUPERUSER NOBYPASSRLS NOINHERIT`, holds column-level `SELECT` only, and meets `FORCE ROW LEVEL
SECURITY` policies (the experiment, then `internal/datamap/pg_test.go`):

| Question | Result |
|---|---|
| `count(*)` with `SELECT` on some columns only | Works. With `SELECT` on no column of the table it is refused (42501) |
| A content column, `SELECT *`, `count(content)` | Refused (42501), as intended |
| A policy that reads a column of its **own** table the login may not read (`USING (org_id = … AND content IS NOT NULL)`) | Works: Postgres does not check the login's privileges on the columns a policy reads in the table it protects |
| A policy whose sub-select reads the parent's key columns (`EXISTS (SELECT 1 FROM project p WHERE p.id = workflow.project_id)`), the login holding `SELECT (id, org_id)` on `project` | Works, and the parent's own policy applies inside the sub-select. Columns the parent's policy reads in the parent are not checked either |
| A policy whose sub-select reads a column of **another table** the login may not read (`… AND p.state = 'live'`) | **Refused (42501).** Postgres checks the counting login's privileges on what a policy's sub-select reads in other tables |
| Forced RLS, session settings unset or wrong | Every count is 0. Zero proves nothing: hence `unproven` (4.5), confirmed |
| Forced RLS, settings for A, a `WHERE` naming B | 0: the database refuses B's rows whatever the statement asks |

**The design holds, with one adaptation.** The check login needs, beyond the key columns of 4.6, `SELECT` on every
column of another table that a policy of a mapped table reads. `Compile` finds them in `pg_depend` (a policy records
each column it reads) and reports `no-privilege` for each one the login lacks, before any count runs, so that a check
never fails half-way with permission denied. `matura data grants --from-database` adds them, each with a comment naming
the policy. Such a column can be a content column of another table (`state` above), which V-D4 did not foresee; the
operator sees it named in the grants. An app that does not want to grant it can have its policy call a
`SECURITY DEFINER` function instead. A policy that calls a function of the app's own that is not `SECURITY DEFINER` is
reported `policy-function` (noted): what the function reads cannot be seen from the catalogue.

### 14.2 Decisions and changes

| # | Point | Decision |
|---|---|---|
| 1 | Package | `internal/datamap`, as 4.1. Files as section 10, except that the contract tables' logic is in `plan.go` and `sql.go` (no `contract.go`) |
| 2 | Signatures | `Compile(ctx, conn, Map, Login) (*Plan, error)`; `Plan.Count`, `Plan.Check` take `Options` (runner, `Proven`, time limits; W5 adds batch, pause and budget); `Plan.Prove(ctx, conn, sample, Options)` is the registration test's search for a visible row; `Grants(Map, purpose, role) (string, error)` offline and `Plan.Grants(purpose, role)` from the catalogue (primary keys, contract tables, policy columns) |
| 3 | Unknown fields | A stored manifest is read tolerantly (a newer binary may have stored a field this one does not know); `Normalize`, which every input goes through, refuses unknown fields inside `data` with 422. The rest of the manifest is as before (the API's decoder already refuses unknown fields there) |
| 4 | `LIKE` escape | `ESCAPE '!'`, not `'\'`: the statement then means the same whatever `standard_conforming_strings` says. `!`, `%` and `_` are escaped; neither a prefix nor an id can hold `!` |
| 5 | Limits | `SELECT set_config('statement_timeout', $2, true)` and the same for `lock_timeout` and `idle_in_transaction_session_timeout`, as for the session settings: no number is formatted into SQL text, and nothing outlives the transaction |
| 6 | Proof | Only a row counted in a table where row-level security applies to the login proves it; a row of a table without policies (a tombstone, a contract table) says nothing about whether the settings satisfy the policies. Kept rows count: AgentCanvas's kept audit entries prove its check login after a deletion. The report says `runner.proven` (this run, or the caller's record) and `runner.saw_rows` (this run: what W6 records as `proven_at`) |
| 7 | Findings | Each finding carries its effect on counting and on deleting (`fails`, `incomplete`, `noted`, `warning`), as the table of 4.2. Three codes are added: `no-privilege` (fails counting), `policy-function` (noted), `wide-grant` (noted: a check login that can read every column of a mapped table) |
| 8 | Type families | `text` is Postgres's string category (`text`, `varchar`, `char`, `citext`, `name`); `uuid`; `integer` (`int2`, `int4`, `int8`); any other type is its own family. A domain counts as its base type. A soft link needs both columns in one family |
| 9 | `secret` | May not name a column the engine reads (the entry's column, its `keep` column, a column a child links to): 422 |
| 10 | Normal form | A table's `protection` equal to the service's is dropped, `export: true` is dropped, and `keep.in`, `secret` and `person.clear` are sorted, so that equivalent maps have one hash |
| 11 | `matura_user` | Counted as the people with a membership of the organisation and none of another. After the memberships are deleted a remaining `matura_user` row can no longer be tied to the organisation; V4's orphan count is the place to report such rows |
| 12 | Report | Gains `shared` (the rows of `shared` entries with a `column`, counted and kept) and `runner.saw_rows`. `totals.kept` includes them and the `matura_tenant` row |
| 13 | Comments in printed grants | Names read from the catalogue go into `--` comments with every control character replaced by `?`, so that a policy named with a line break cannot add a statement to what an operator runs |
| 14 | The preview | A manifest update that changes a service's map hash adds one change `data.services.<name>` with `effect: deletion`, the old and new hash, `delete_by`, and the tables added and removed; the apply writes `app.data_map.changed` to the installation's log. Approvals do not exist yet (W6) |
| 15 | Connections | The engine refuses a connection whose default mode is the simple protocol; `matura data` always connects with the extended protocol, whatever the URL asks for, and never prints the URL |
| 16 | `delete` | `matura data delete` accepts `--dry-run` only and says so |

### 14.3 Timing

`TestLargeTable` (1 million rows, a tenth of them the organisation's, and a child table of 1 million rows through a
parent link; Postgres 16 in a container with 2 GB of memory, warm cache): the organisation's 100 000 rows count in
17 ms (parent table) and 52 ms (child, through the parent) without an index on the organisation column, 15 and 52 ms
with one. With `MATURA_DATAMAP_ROWS=10000000`: 1 000 000 rows each, 193 and 888 ms without the index, 288 and 818 ms
with it. At a tenth of the table the planner reads the whole table either way; an index pays for organisations that
hold a small share. A 1 ms statement time-out ends the run `failed` with SQLSTATE 57014 and the table, and the same
connection counts again afterwards. The `no-index` warning appears exactly when the organisation column leads no index.

### 14.4 Not built in W3, and what later packages take over

- W3's portal line ("What this app holds and who deletes it", `AppManifest.tsx`) and the e2e fixture's draft map are
  not built: another builder held the portal. The SDKs have no manifest types, so none changed.
- **W5** adds `internal/datamap/delete.go` with `Plan.Delete`: the plan's `Tables` are already in deletion order with
  their `Key` (or none: `ctid`), `Plan.begin` opens a transaction with the limits and session settings (pass
  `pgx.ReadWrite`), `CanDelete` and each finding's `deleting` effect say what stops a deletion, and `sql.go` gains the
  `DELETE` and advisory-lock statements with the condition in the outer `WHERE` (4.4).
- **W6** needs: `Compile` then `Check` with `Options{Runner: "matura", Proven: <proven_hash = plan.Hash>}`; record
  `proven_at`/`proven_hash` when `runner.saw_rows` is true; `Prove` for the registration test over at most 20 live
  organisations; the report as `data_run.report`; `Plan.Grants` for `GET …/grants`; `RunError` codes for
  `binding.error`. The engine takes a `*pgx.Conn` and opens nothing.
- **V4** builds on the same catalogue read (`catalog.go`): row-level security enabled and forced and the number of
  policies per table, `NOT NULL` per column, the login's attributes, and the policies' columns are already read;
  `runtime_role` is validated but not read yet.

## 15. Build notes (W6, 2026-12-02)

What building the read-only half of claims, checks, reports and the hold (migration `0100_data_lifecycle.sql`) settled,
changed or left out. Where this section and an earlier one differ, this section holds.

| # | Point | Decision |
|---|---|---|
| 1 | `data_run` policies | Two policies instead of the one of 7.1: `tenant_read` (`FOR SELECT`, the organisation's own rows) and `operator_only` (everything else). With the one `FOR ALL` policy an organisation could have deleted the runs it reads; now it reads its own and writes none. The shared-table test lists `app_data_login` and `app_data_map_approval` as operator-only (`TestDataRowSecurity`) |
| 2 | The hold lives in `binding.error` | No column was added. A held binding's error begins `data held (rows): ` (the app must act: `waiting_for: app`) or `data held (check): ` (an operator must). The prefix is how `Binding.fillWaiting` knows; the organisation never sees `error`, but sees `waiting`, which repeats the counts without a server's name. `binding.updated_at` is not touched by repeated holds, so `matura_app_binding_oldest_waiting_seconds` and `waiting_since` keep measuring the whole wait and `MaturaAppBindingWaiting` still covers a held deletion |
| 3 | Back-off | The existing `next_attempt_at` and `attempts` of an app-managed binding, which nothing used: 1, 2, 4 … 60 minutes between checks. A job that is taken sets `next_attempt_at` five minutes ahead, so a crash is retried; a run that has not reported for 15 minutes is closed as failed (`interrupted`) by the next job |
| 4 | Only `manager: app` | A claim is checked only for bindings the app manages. `shared` + `platform` with `by: app` and a map is W7's (it needs the owner login). A platform-managed binding's `:deleted` and the operator's word are unchanged |
| 5 | The "before" count | Not queued when the deletion is asked for (a tenant-scoped transaction cannot write `data_run`), but taken by the provisioner: once per organisation that is `pending_deletion` or `deleting`, for each binding with a map and a check login, and again only if the organisation row changed since (`tenant.updated_at`). It runs after queued runs and due checks |
| 6 | Who decides a binding | A finished `check` decides a binding only when the app claimed it (`data_deleted_at` is set). An operator's queued `check` of a binding the app has not claimed is a record, and is the "recent check" the operator's word is weighed against |
| 7 | The operator's word | As 5.2, with: a fresh verified check is marked `final` and no `vouch` run is written; an override writes a final `vouch` run (`held: true`, the check's id, what remained) and records `reason` in both audit logs; without a login, a `vouch` run saying `checked: false` is written for a service that has a map, and none for a service without. Old signature kept: `ConfirmBindingDataDeleted` is the word without an override |
| 8 | `:deleted` | `report` is `{"counts": {name: whole number}}`, at most 200 entries, keys `^[a-z0-9_.-]{1,64}$`; any other shape, a string value included, is 422. Kept in the claim run as `app_report`. The old store methods keep their signatures; `BindingDataDeletedWith` and `PlacementDeletedWith` take the report. SDKs (Go, Python, TypeScript) gained an optional report |
| 9 | Registration test | Codes: `unreachable`, `login-refused`, `superuser`, `bypassrls`, `owns-table` (member of an owner of a mapped table), `can-truncate`, `can-insert`, `can-create`, `plan`, `not-proven`; beyond the ADR a check login that can `UPDATE` or `DELETE` is refused too (`can-write`). `not-proven` (row-level security applies and no sampled organisation holds a row) is accepted, and checks then say `unproven`. A run that counts a row records `proven_at` and `proven_hash` itself |
| 10 | Addresses | `store.CheckDataAddress` refuses link-local, metadata (169.254.0.0/16, `fe80::/10`, `fd00:ec2::/32`, `100.100.100.0/24`, `metadata.google.internal`), multicast and unspecified addresses when a login is registered, and the provisioner's dialer checks every resolved address again. Private and loopback addresses are allowed |
| 11 | Routes | As 7.2, except: `isolation-runs` and `GET …/isolation` (V4) are not built; `GET /v1/apps/{app}/bindings?state=retiring` (W8) is not built; `GET /v1/apps/{app}/data` is built (W8 can use it). The scopes `data:read` and `data:write` are new; check-login routes use `service-instances:write`; approval and the delete-login routes are in `operatorTokenNever` and also refuse a caller who is not a person |
| 12 | Problem type and event | New problem type `data-held` (409, with `run_id`, `result`, `totals`, `tables_with_rows`). The event `matura.binding.data_held` is sent for the service `main` as `binding.data_held` only: no `placement.data_held` alias (6.2) |
| 13 | Metrics | `matura_app_data_held` and `matura_app_data_held_oldest_seconds` (since the claim), alert `MaturaAppDataHeld` (threshold `appDataHeldSeconds`, 3600). `MaturaAppBindingWaiting` is not duplicated or changed |
| 14 | Timing | A count is bounded by `Provisioner.DataTimeout` (one minute): a silent database costs one turn of the loop. The connection is made with the extended protocol and a 10 s dial time-out |
| 15 | Portal | The Deletions page shows the count beside each binding and asks for a reason and the organisation's name to confirm over a hold; App access shows the lines of section 9; the manifest preview says what the app holds and that a changed map needs approving again. **Not built:** an operator page to register logins, approve a map and list held deletions (`DataDeletions.tsx`); the CLI and the API do all three |
| 16 | `matura data` | `login set|test|remove`, `approve`, `run` (`--wait`), `runs` (`--held`) and `report`, which ask maturad with `MATURA_URL` and `MATURA_TOKEN`; the password comes from `--password-env` or `--password-file`, never an argument. They are not the `delete --confirm` and `agent` commands of 7.3, which belong to W5 and W8 |
| 17 | Retention | `PruneDataRuns` (the purger's hourly retention step) deletes runs 90 days after they end, except a final run and the latest claim, vouch and check of each binding |

## 16. Build notes (V4 and V5, 2026-12-02)

What building the isolation check and its schedule settled, changed or left out. Where this section and an earlier one
differ, this section holds.

| # | Point | Decision |
|---|---|---|
| 1 | Engine | `Plan.Isolation(ctx, conn, sample, Options)` in `internal/datamap/isolation.go`; its statements are in `sql.go` (golden `testdata/isolation-statements.golden`). The report gains `isolation` (`IsolationReport`): a result per finding code (`pass`, `fail`, `unproven`, `noted`, `skipped`), each table's protection and function state, the findings, the tables whose rows the login cannot see, `function_shown`. A report has no `tenant_id` |
| 2 | Results | `passed`, `findings`, `unproven`, `failed`. `passed` needs no `fails` finding **and**, when the map names tables protected by the database, at least one table where two sampled organisations held rows and one session saw only its own. A map that protects nothing by the database passes on structure and says so |
| 3 | Severities | Each finding is `fails`, `unproven` or `noted`. Fails: `map-mismatch` (any plan finding that stops counting), `unmapped-table`, `unmapped-tenant-table`, `rls-off`, `rls-not-forced`, `no-policy`, `runtime-superuser`, `runtime-bypassrls`, `runtime-owner`, `runtime-role-missing`, `rls-leak`, `rls-open`, `cross-tenant-parent`. Unproven: `runtime-role-unnamed`, `count-failed`. Noted (the owner decides, as 3.9 says of audit rows): `nullable-tenant`, `null-tenant`, `unknown-tenant`, `orphan-rows`, `rls-null-visible`, `rls-untested`, `rows-not-counted`, `check-skipped` |
| 4 | What the check login cannot see | A table that row-level security hides from the check login gets no null, unknown, orphan or cross-parent count (a zero there would prove nothing): it is listed in `not_counted`. `unknown-tenant` needs Matura's `matura_tenant` in the app's database. The cross-parent count needs `SELECT` on the foreign-key column: `Plan.Grants` (`--from-database`) adds it, else `check-skipped` |
| 5 | `unmapped-tenant-table` | An unmapped table with a column named like the map's organisation columns, or `tenant_id`, `org_id`, `organization_id`, `organisation_id`, `tenant`, `matura_tenant_id`. Other unmapped tables are `unmapped-table` |
| 6 | Function check | Up to ten sampled organisations; per protected table one count of the organisation's rows and one of other organisations' rows, each capped at 1000 (`LIMIT` inside the count), in a `REPEATABLE READ READ ONLY` transaction with the map's `session`; then one count with the `{tenant_id}` settings left out. A statement that fails ends only its table (`count-failed`) |
| 7 | Scheduling | No new `job` kind and no migration: `Store.NextIsolationJob` (called by the provisioner, at most once a round, after the counts) takes an operator's queued run, else the first service with map and check login, no run queued or running, and due: no run yet, a different map hash, or its period times a fixed 0.9 to 1.1 share of `fnv(app id, service)` since the last; a failed one after an hour. The app's row is locked while a run is inserted, so replicas never overlap. `MATURA_ISOLATION_CHECK_EVERY` (`off`, 1h to 720h, default 24h; `off` leaves queued runs) |
| 8 | Names | Alerts `MaturaIsolationCheckFailing` (critical, `matura_app_isolation_failing`) and `MaturaIsolationCheckStale` (warning, `matura_app_isolation_oldest_pass_seconds`, threshold `isolationCheckStaleSeconds`, 259200), not `MaturaAppIsolationCheckFailed`. The readiness control is `install-app-isolation` (public), with the other installation controls' `install-` prefix. Metrics `matura_app_isolation_*` |
| 9 | Routes | `POST /admin/v1/apps/{slug}/data/{service}/isolation-runs` (`data:write`) and `GET /admin/v1/apps/{slug}/isolation` (`data:read`) as 7.2; the CLI is `matura data isolation` (database or `--app`), not `check --isolation`. The latest run is not embedded in `GET …/data`. `GET …/isolation` carries `database_enforced` (the database half of the level: latest passed, current map, at most 30 days, `protection: rls`); the level itself and its portal wording are V6 |
| 10 | Audit and retention | `app.isolation_checked` in the installation's log for every finished run (app, service, run, result, map hash, findings per code, the codes that failed). Runs are kept 400 days; the latest of each service is never pruned |

## 17. Build notes (V6 and the operator page, 2026-12-02)

What building the isolation level, its display and the operator's page for the data lifecycle settled, changed or left
out. Where this section and an earlier one differ, this section holds. The rule in plain words is
[docs/guide/isolation-levels.md](../guide/isolation-levels.md).

| # | Point | Decision |
|---|---|---|
| 1 | Where the level is computed | `internal/store/isolationlevel.go`, `computeLevel`, a pure function of the app's stored manifest, the isolation services (§16), the latest kit evidence and, for an organisation's view, the organisation's bindings. Nothing is stored: a level cannot be older than its evidence. `GET /admin/v1/apps/{slug}/isolation` carries `level` (operators: marks with dates, kit version, build and reasons); `GET /v1/tenants/{tid}/apps/{app}/data` carries `isolation` (organisation admins: level, line, date, what did not count, what is not covered; no build, version or hash); `GET /v1/portal/{org}/apps` carries `isolation` as `{level, label, short}` for the tile. The organisation's reads call `Store.PublicLevels`, which reads the installation's evidence in an operator scope after the caller has been authorised, and leave the field out if that read fails |
| 2 | Kit evidence | The latest `evidence.app-conformance` record of the app in the installation's chain (`DISTINCT ON` the app named in the details, newest `seq`). The latest governs: a newer failing run lowers the level though an older one passed. Age is the time the kit says it ran (`details.time`, not later than ten minutes ahead), so an old result posted today is old. Passing needs: no failed check, at least one `isolation/<kind>/list-other` pass, and no `isolation/` check that is not a pass |
| 3 | The two manifest hashes | The kit hashes the file it is given (`manifest_hash`). Matura stores a normalised form (defaults filled, unknown fields dropped, `json.Marshal` of the store's `Manifest`), so for most files the two differ. **Decision: record both and compare the registered one.** `Details.RegisteredHash` (`registered_hash`, optional, same `sha256:` form) is the kit's hash of the file after it was read and normalised as maturad does (`conformance.registeredHash`, which imports `internal/store`; empty when maturad would refuse the file). Matura's own hash is `store.ManifestHash`: the canonical JSON (keys sorted, numbers as written) of the stored `Manifest`, shown as `level.manifest_hash`; a test shows that the stored form hashes the same as the kit's registered hash of the file it was applied from. A record names the current manifest when `registered_hash` equals it; a record without `registered_hash` (an older kit) is compared by `manifest_hash`, which matches only a file already in the stored form. The comparison is conservative: a miss lowers the level, never raises it. The old `manifest_hash` stays so that nothing recorded is reinterpreted |
| 4 | Not declared and Door only | The isolation audit tells them apart by a declared integration profile (plug-and-play P2). **The profile field does not exist** (nothing in the manifest, ADR 0009 or the contract names one), and it was not invented. Until it does: *Not declared* is an app with no data map, no `conformance` section and no kit run recorded; *Door only* is an app that declares a map or a `conformance` section, or has a kit run on record, and no evidence that counts. When P2 exists, "Door only" should require the profile and the page should name it |
| 5 | Database-enforced | Every database service of the app whose modes include `shared` (from `Manifest.Services`, `main` included) must have a map, and every service of the map must be `protection: rls`, with a latest isolation run that is `passed`, for the current map hash, finished at most 30 days ago (§16 point 9's `database_enforced`). The date shown is the oldest of the services' runs. One failure names the plainest reason (`app_protected` before `failed`, before `none`, before `other_version`, before `out_of_date`). Tables with `protection: app` and the map's `outside` entries are listed as not covered |
| 6 | Separate storage | For an organisation: each database service has a binding with `manager: platform`, `mode: schema` or `database`, state `ready`. For the operator's view of an app: every database service is `manager: platform` and offers no `shared` mode. It outranks Database-enforced in the display; the other two marks are still reported |
| 7 | Wording | The sentences are those of the isolation audit §5.4, except: the probes line names only what the kit tests (list, and read, change or delete "where the app offers that"; not search or export, whose probes are optional), and "Checked daily" is "Checked regularly" because the period is the operator's (`MATURA_ISOLATION_CHECK_EVERY`). The lines are in `levelWords`; a customer-facing promise: the owner reviews them. "Door only" repeats the audit's advice not to put several organisations' confidential data in the app |
| 8 | Portal | The operator's page of an app gains three sections in a chunk of its own (`operator/AppDataLifecycle.tsx`, loaded when the page opens): **Separation between organisations**; **Data map and database login** (approve; register, test, replace and remove the **check** login; print grants; run the isolation check); **Runs** (with a report dialog). The login's password goes through a plain request, not a mutation, so that the query library keeps nothing of it, is cleared on close and on a refusal, and is `type="password"`, `autocomplete="new-password"`. **Deletions** gains a lazy list of held deletions (`GET /admin/v1/data-runs?held=true`) and a **Count now** action for app-managed bindings (`POST …/data-runs {kind: "check"}`); the override dialog is unchanged. The portal never registers a login that can delete (§15 point 11): none is built. The **plan** run is queued by the same call; the portal offers the **check**, which is what a deletion weighs |
| 9 | Not built | A level in the operator's list of apps; the level in `GET /v1/tenants/{tid}/apps` (one read per app on a list that is read often); a second approving person; the canary organisations of V9 |

## 18. Build notes (the review's fixes, 2026-12-02)

What fixing the findings of the [review of the data lifecycle](../review/2026-12-02-data-lifecycle-review.md) settled,
changed or left out. Where this section and an earlier one differ, this section holds. The review file says, per
finding, what was done.

| # | Point | Decision |
|---|---|---|
| 1 | Who records a kit run (H1) | A new token scope family `app-conformance:<app slug>`, one per app; `POST /admin/v1/evidence` of kind `app-conformance` takes a token only with the scope of the app the details name, and `evidence:write` no longer records that kind (it keeps restore tests and the other kinds). An operator's own sign-in may record one. The route's gate lets a token with any `app-conformance:` scope reach it (`operatorTokenAlso`); the handler narrows it to the app. A per-app signing key or a nonce per run was not built: whoever holds the token can post a result no run produced, so a key would move the trust, not remove it (stated in `isolation-levels.md`) |
| 2 | What Matura checks when it records one (H1) | `Store.RecordKitEvidence`: the app exists (422), `registered_hash` equals `ManifestHash` of the manifest Matura holds at that moment (409, also when it is missing: the older-kit fallback to `manifest_hash` is gone), and `details.time` is at most 6 hours old (`KitRunMaxAge`). The record carries `matura: {manifest_hash, recorded_by}`; `recorded_by` is `operator token "<name>"` or `an operator's own sign-in`. The level dates the run by the audit entry's time, Matura's own, and compares `matura.manifest_hash`; a record without `matura` (from an earlier build of this release) is `unchecked` and counts for nothing |
| 3 | The customer's words for a kit run (H1) | The label is "Verified by probes (reported)", the short form "Verified by probes (reported), *date*", the line "The operator of this service reported a test from outside with Matura's test kit on *date*: … Matura did not run this test itself." With the database mark: "The operator also reported a test from outside on *date*." The level key `verified_by_probes` is unchanged |
| 4 | A reported leak (M1) | A failed `isolation/` or `probe/` check in the latest run, recorded for the current manifest and within 30 days, is the mark status `leak` and caps the level at Door only, whatever else holds (Separate storage too), with its own line and short form ("Door only: a test found a problem on *date*"). A failure of another check (`auth/…`) stays `failed`, which only removes the probes mark. A leak recorded for another manifest does not cap |
| 5 | Every protected table, or none (H2) | An isolation run passes only when every table whose effective protection is `rls` is `FunctionShown` (`IsolationReport.ShownTables == RLSTables`; `Proven` now means all of them). `rls-untested` is severity `unproven`, so one table not shown makes the run `unproven`. A table of the map that did not compile is `map-mismatch` (fails) as before. The level's database mark needs, per service, at least one table the database protects (`dbTables > 0`, read from the map, as the run is for the current map): a service marked `rls` whose tables all say `app` is `app_protected`. With tables left to the app the line says "in *n* of the *m* tables of its data map" (`LevelMark.DatabaseTables`, `MapTables`) and the tables stay under *Not covered*; the owner's earlier decision V-D8 (declared exceptions) is kept, said in numbers |
| 6 | The runtime role's policies (H3) | `sqlRuntimePolicies` reads, for every protected table, the policies whose `polcmd` is `r` or `*`, whether each is permissive, and whether it applies to the runtime role and to the check login (`polroles` holds `0`, PUBLIC, or a role whose privileges the role has: `pg_has_role(…, 'USAGE')`, as Postgres decides). A permissive policy for the runtime role and not the check login fails (`rls-role-policies`); a restrictive one for the check login and not the runtime role, or a condition that reads the role (`current_user`, `session_user`, `current_role`, `pg_has_role`, `has_*_privilege`, `current_setting('role')`), is `rls-role-unproven`. When the runtime role sees no more than the check login (its permissive policies a subset, its restrictive ones a superset) the check login's view transfers. Write-only policies are not compared. That the app connects as `runtime_role` stays the map's word; the line says "the database login the app says it uses" |
| 7 | Proof per table, per run (H5) | `Options.Proven` no longer comes from `app_data_login.proven_hash` (kept only to show when a run last saw rows; written by the login's id, L1). `Plan.Check` judges each table where row-level security applies to the login: `proof` is `rows` (counted now), `before` (the binding's before-count, a `plan` by `matura` with the same map hash and `runner.login_id`, saw rows and the table's policy fingerprint is unchanged), `other` (one of up to ten other live organisations of the app shows a row, `LIMIT 1`, in this run) or `none`. Any `none` is `unproven` with `runner.unproven_tables`. Every check also needs `runner.saw_live`: a row of a live organisation seen in this run or the before-count, so that an empty copy, a database of other organisations or a wrong column of the right type does not give `verified`. The policy fingerprint is an md5 over `pg_policy` (name, command, permissive, roles and the stored expression trees, which need no lock on the table). `matura data check --prove-with` passes its organisations as the sample; `--proven` is the operator's own word for every table |
| 8 | Approval and what was in force (H4) | Migration `0101_data_hold.sql`: `binding.data_map_hash`, `binding.data_check_login`, set when an app-managed binding retires if both a map and a check login exist (section 5.1's "no column on binding" no longer holds). While set: `:deleted` is always a claim; `NextDataJob` takes the claimed binding even with the login or map gone (the run fails `no-login` or `no-map`, held, with a plain line); the vouch is `409 data-held` with `result: no-check` unless overridden; removing the check login needs a person and a reason (also while the organisation is `pending_deletion`, so that the grace period is no way round). A check of a binding gives `verified` only for a map a person approved (else `unapproved`, set by `FinishDataRun`): the keep-every-row or move-to-shared reshaping of a map drops the approval and so cannot finish a deletion silently; the approval is the person's recorded decision. A map changed or removed by an apply during a deletion writes `binding.data_map_changed` to each affected organisation's log; the apply is not refused (vendor CI would block on every deletion), because nothing finishes without the approval. Decision taken here: "in force" needs map **and** login when the binding retires; an app with a map and no login still finishes on its word, as section 5.1 said. The owner may make a map alone enough |
| 9 | Logins (M2) | A job uses a check login only with `status = 'ok'`: `untested` gives `login-not-tested`, `failing` `login-refused-by-test`; before each job the provisioner checks the role's powers again (superuser, `BYPASSRLS`, owner, write) and refuses the same way. `dueIsolation` takes only services whose login passed its test |
| 10 | What organisations read (M3) | `TenantAppData` reads the logins in an operator's scope after the organisation's own read has shown it uses the app (the policy of `app_data_login` is `operator_only`); `checked` means a login with `status = 'ok'` |
| 11 | `ready` on upgrade (M4) | Stored manifests from before `ready` have none. `Normalize` now writes `auto` out where it is the default; `AutoReady` is `ready == auto` only, so a stored manifest keeps the app-confirmed flow until it is applied again, and that apply's preview shows the change. `autoReadyBindings` selects `= 'auto'` only (M5: every row it finds is one `markAutoReady` marks, so nothing starves the repair), ordered by `(updated_at, id)`. The integration run of 2026-12-02 showed that this left the owner's `agentcanvas` bindings `requested` for good after the upgrade; row 11a repairs it |
| 11a | Legacy grace repair (D1) | `MATURA_APP_READY_GRACE` (default 1h; `off`/`0`; 10s to 720h; chart `maturad.appReadyGrace`; `Store.SetReadyGrace`). `legacyReadyBindings` selects `requested`, `postgres`, `shared`, not dedicated, `manager = app` bindings older than the grace whose stored manifest (`legacyReadyManifest`: `tenancy` for `main`, else the listed service) has no `ready`, the only mode `shared` and the only manager `app`; `markLegacyReady` locks the row and checks the same SQL again, then marks it `ready` with the label "assumed ready: no confirmation from the app after <grace>", `binding.ready`/`placement.ready` events and the audit entry `binding.assumed-ready` (`placement.assumed-ready` for `main`) with `rule: legacy-ready-grace`. An explicit `ready: app` never matches; a manifest with two modes or managers never matches (nothing found that is not marked, so no starvation, M5: the query has a limit of 100 and is ordered by `(updated_at, id)`). Deleting is not touched. The `waiting` text of such a binding says when it will be assumed ready |
| 12 | Time budget (M6) | `Options.Budget`: no statement starts after it and each statement's time-out is cut to what is left (at least a second). Counts are one table per transaction (`Plan.one`); the isolation check's `isoSession.count` is one statement per transaction; its quality counts stop at 1000 (`capped`). A check that runs out is `unproven` with `error.code: budget`, tables `not_counted`; the next check of the binding is due after 1, 2, 4 … 24 hours (`budgetBackoff`) and takes over (`Options.Resume`, `carried`) the tables the latest budget run with the same login and map found empty within a day. An isolation check that runs out is `unproven` with the finding `budget` and waits for its period. `MATURA_DATA_CHECK_BUDGET` (default 1 m) and `MATURA_ISOLATION_CHECK_BUDGET` (default 2 m), 10 s to 30 m; the context gets 15 s more for the last statement |
| 13 | Scopes (M7) | `data-logins:write` reaches the check login's routes (`service-instances:write` no longer does); `override_hold` needs `personalOperator`; removing a login deletions depend on needs a person; the connection test runs at most once per 30 seconds per login (429). An allow-list of networks for logins was not built: recommended as `MATURA_DATA_LOGIN_NETWORKS` if an installation asks |
| 14 | Back-off (M8) | Only the first claim makes the check due and resets `attempts`; a repeated `:deleted` changes neither |
| 15 | Low findings | L1 proof by the login's id; L2 the vouch weighs only a check with the current map hash; L3 a relation whose schema or name holds a dot is keyed by its quoted name (never taken for a map's table) and a policy column of such a table becomes a note in the printed grants; L4 identifiers refuse Unicode `Cf`, `Zl`, `Zp`; L5 session settings of well-known extension namespaces are refused; L6 the password's fingerprint is no longer written to audit entries (the API still shows it to operators); L7 a failed isolation run leaves the verdict before it for 24 hours (`IsolationService.LastVerdict`) and `MATURA_ISOLATION_CHECK_EVERY` is at most 648 h; L8 the login's powers are read in a read-only transaction with a statement time-out and `to_regclass`; L9 the level dates a run by Matura's time, the guide's "approve the map" for Database-enforced is corrected, and skipped `probe/` checks are said plainly. Not done: L8's duplicate before-count on a change of leader (harmless: two plan runs) and L10 (the launcher's read of the audit chain; a cache per app for a minute, or an expression index built `CONCURRENTLY` outside a migration, is recommended) |
