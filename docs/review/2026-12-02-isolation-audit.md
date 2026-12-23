# Data isolation between organisations: audit of AgentCanvas, and how Matura can verify and show it

*2026-12-02 · research, review and plan · branch `launch-readiness` (Matura), `claude/release-fixes` (AgentCanvas) ·
nothing was built, run or changed for this document. It follows [plug-and-play](2026-12-02-plug-and-play.md) and
shares the data map of [deletion and adapter](2026-12-02-deletion-and-adapter.md).*

The owner's question: "I believe there are no tenant settings configured in AgentCanvas. Does that mean the data is
not isolated if the DB is hosted in the app? Can you find a way or verify the data isolation scenario?"

## 1. Short answers

| Question | Answer |
|---|---|
| Is AgentCanvas's data isolated between organisations? | **Yes, by AgentCanvas's own code, in three layers**, and better than the earlier plan assumed. (1) The organisation comes only from the signed token. (2) Every id a request names is checked against that organisation. (3) On Postgres in Matura mode, row-level security in the database hides other organisations' rows from a signed-in request even when a query forgets its filter. I found **no way for a member of organisation B to read or change organisation A's records**. I found low-severity gaps (section 3). |
| What does `tenancy: shared / app` in the manifest mean? | Only "all organisations are in one database, and the app looks after it". It is not a switch that turns isolation on or off. Matura made no storage and holds no login for it, so Matura **knows nothing** about how the app separates data. |
| Does Matura guarantee the separation? | **No.** Matura guarantees who gets a token and that the token names one organisation. Inside a shared database, only the app's code and the app's database policies keep organisations apart. |
| Can Matura verify it without app code changes? | **Yes, in two ways**, both driven by the manifest: from outside through the app's API (the conformance kit, extended with cross-organisation probes), and from inside the database (a read-only check by the data map: every table covered, row-level security on and forced, the app's login unable to bypass it). |
| Can Matura *enforce* it for an app with no organisation-aware code? | **No.** The database must be told the organisation of each transaction, and only the app knows it. A proxy cannot learn it. The honest options for such an app are one instance per organisation, or the label "door only". |
| What is shown to customers? | An **isolation level per app** with its evidence and date: Not declared, Door only, Verified by probes, Database-enforced, Separate storage. Today the portal could only say "Door only" for AgentCanvas, although the truth is better: nothing records the evidence. |

## 2. How AgentCanvas separates organisations today

Paths are under `AgentCanvas/apps/api/agentcanvas/` unless they start with another folder.

### 2.1 The mechanism

| Step | What happens | Where |
|---|---|---|
| Matura issues the token | The Keycloak mapper asks maturad for every access token and fails closed when maturad does not answer. maturad names an organisation only if the person is an active member, the organisation is not suspended or deleted, and it enabled the app. The organisation asked for (`matura_tenant`) is honoured only for a member | `Platform/keycloak/extensions/.../MaturaTokenMapper.java:86-121`; `Platform/internal/store/tokens.go:148-190, 285-312` |
| The app verifies the token | Signature against the realm's keys, issuer, audience `agentcanvas`, expiry | `security/auth.py:139-153` |
| The organisation of the request | `tid` of the token, nothing else. An `X-Org-Id` header that differs from `tid` is refused (403). The address parameter `?matura_tenant=` is read only by the web app, which starts a new sign-in; the API never reads it | `services/matura.py:330-340`; `api/deps.py:149-156` |
| No permission, no access | A token whose permissions give no AgentCanvas role is refused | `services/matura.py:343-347` |
| A removed member's token | Refused at once when the mirrored membership or grant is newer than the token | `services/matura.py:364-389` |
| Every id in the path or query | `org_scope` looks up the owning organisation of each of 15 kinds of id and answers 404 for another organisation's, like a missing one | `api/deps.py:205-259`; `db/repositories.py:469-507` |
| The database session | `set_config('matura.tenant_id', <tid>, true)` and `agentcanvas.all_tenants = off` at the start of every transaction of the request, and of sessions the request opens | `db/rls.py:140-166`; `api/deps.py:137, 153` |
| The policies | 61 tables have row-level security enabled **and forced** (it binds the tables' owner too). Tables with `org_id` compare it; the others follow their parent up to the project. With no organisation set, a connection sees nothing | `db/rls.py:42-120`; `migrations/versions/20261017_a3c7e9b1d5f2_matura_workspaces_rls.py:67-70` |
| The database login | Migrations run as the owner; the API connects as `agentcanvas_app`: no superuser, no `BYPASSRLS` | `db/app_role.py:38`; `infra/compose.matura.yml:14-36` |

### 2.2 The data, store by store

| Store | Organisation key | Database protection | Note |
|---|---|---|---|
| 61 tables of the app (projects, workflows, runs, secrets, knowledge and its vectors, files, audit log, exports, tokens…) | `org_id`, or the parent chain to `project.org_id` | Row-level security, forced | A test fails when a new table has neither a policy nor a written reason (`tests/test_matura_rls.py:73`) |
| `organization`, `app_user`, `membership`, `rate_window` | the organisation list, people, who belongs where | **None, by design** (`db/rls.py:106-111`) | Sign-in must read all of a person's memberships. Separation is the app's filters only |
| `matura_*` contract tables | `tenant_id` | **None.** The SDK ships policies for them (`vendor/matura/contract.py:59`), the migration does not install them | Names, emails and memberships of every organisation. Read only with a tenant filter (`services/matura.py:117, 127, 277`) |
| Saved run state and long-term memory (LangGraph's own tables, its own connection pool) | No organisation column. State by `thread_id`; memory by a name that starts `org:<id>` | **None** | Reached only through a thread the caller's organisation owns, or with the prefix set by the server (`adapters/langchain/persistence.py:196`; `api/v1/memory.py:36-58`) |
| Project workspaces on disk | One folder per project id | File system only | Workspace code runs in a separate sandbox service that gets one project's files and no credentials (`infra/compose.local.yml:44`, inherited by the Matura stack) |
| Uploaded files, exports | In the database | Row-level security | |
| Valkey / Redis, queues, a search engine | **Not used** | | Checked by search of the tracked code |
| Memory of the API process (running runs, presence, chats) | Keyed by ids that were checked first | None | One exception: finding F2 |

### 2.3 Each boundary, and how sure it is

PROVEN = a test or a complete code path I read. PLAUSIBLE = read, no test seen (some by two helper reviews whose
key claims I re-read). RISK = a gap or something nobody can see from the code.

| # | Boundary | State | Evidence |
|---|---|---|---|
| 1 | A token names an organisation only for an active member of it, with the app enabled | PROVEN (code) | `Platform/internal/store/tokens.go:148-190, 285-312` |
| 2 | The API takes the organisation from the token; a header cannot choose another | PROVEN (code) | `api/deps.py:149-153`; `services/matura.py:339` |
| 3 | Organisation B gets 403 or 404 on every route that takes an id of A's | PROVEN (test) | `tests/test_cross_org_every_route.py` crawls every route; `tests/test_org_scope.py:197` fails for a new, unchecked path parameter |
| 4 | The database refuses another organisation's rows (read, update, delete, insert under a foreign parent), and shows nothing without an organisation | PROVEN (test, Postgres only) | `tests/test_matura_rls.py:121-178` |
| 5 | A list query with its filter removed still returns only the caller's organisation, including knowledge search | PROVEN (test, Postgres only) | `tests/test_matura_rls.py:181-232` |
| 6 | Every table has a policy or a stated reason | PROVEN (test) | `tests/test_matura_rls.py:73` |
| 7 | The API's login cannot bypass the policies **on the owner's stack** | PLAUSIBLE | The Compose file says so. But the stack runs with `AGENTCANVAS_ENV: dev`, where a bypassing login only logs a warning (`api/main.py:167-172`). Not checked on the running stack |
| 8 | Ids sent in a request **body** (dataset, evaluator, deployment, run ids…) are checked against their parent | PLAUSIBLE | About 25 checks listed by the helper review, for example `api/v1/experiments.py:181-190`, `services/triggers.py:210-213` |
| 9 | Public routes (published workflows by key, share links, webhooks, approval links, export links, SCIM) stay inside the resource their credential belongs to | PLAUSIBLE | For example `services/deployments.py:274-276`, `services/share.py:301-326`, `services/triggers.py:271-286` |
| 10 | Background work (schedules, digests, retention, notifications, trace export) does not mix organisations | PLAUSIBLE, **no database backstop** | Each derives the organisation by joins from the row it works on; see F3 |
| 11 | Saved run state and memory | PLAUSIBLE, **application only** | Section 2.2 |
| 12 | People and organisation tables | PLAUSIBLE, **application only** | `/me` and member lists filter by the caller's memberships (`api/v1/auth.py:78`; `db/repositories.py:214`) |
| 13 | Workspace code of one organisation cannot read another's files or the database password | PLAUSIBLE | Depends on `AGENTCANVAS_SCRIPT_EXECUTION=remote` (all three tracked Compose files set it). In the `inprocess` and `subprocess` modes there is **no** isolation |
| 14 | The tests of rows 4 and 5 ran | RISK (unknown here) | They are skipped without `TEST_DATABASE_URL`. The QA note of 2026-11-28 reports the suite passing on Postgres; I ran nothing |
| 15 | A deleted organisation's data is removed | **No** | See the deletion review |

## 3. Findings

None lets one organisation read another's records. Severity is for a service that holds several customers'
confidential data.

| # | Severity | Finding | Reproduction in words | Minimal fix (owner's decision, AgentCanvas's branch) |
|---|---|---|---|---|
| F1 | Low | **ID tokens are not refused.** `security/auth.py:139-153` checks signature, issuer, audience and expiry but not the `typ` claim (contract §2.1). The vendored `tokens.py` does not check it either, and is not the code path used. (The plug-and-play review, section 4 row 3, said it was checked; it is not.) | Send the conformance kit's ID token (same claims, `typ: ID`): the API answers 200, the kit expects 401. With real Matura the effect is small: the mapper adds `tid` only to access tokens (`MaturaTokenMapper.java:43`), so a real ID token is refused with 403 "choose an organisation" | In Matura mode, refuse a `typ` other than `Bearer`, and tokens with `nonce` or `at_hash` and no `typ`. S |
| F2 | Low | **Thread ids are one namespace for all organisations**, and the code says so (`api/v1/runs.py:349`). Under row-level security the route's own check sees nothing, and the runner's process-wide map answers 409 **with the run id of the other organisation's active run** (`runtime/runner.py:533-534`) | A builder of B starts a run with `thread_id` set to a guessed id that A is using. B learns that the id exists, may receive A's run id (which opens nothing: every run route is checked), and can occupy ids so that A's later runs with them are refused | Leave `run_id` out of the refusal unless the thread is the caller's; later, key threads by organisation. S, then M |
| F3 | Medium (design limit, not a leak) | **The database protection covers signed-in requests only.** The API's login starts every connection with `agentcanvas.all_tenants = on` (`db/app_role.py:50`; `db/rls.py:123-128`). Published-workflow calls, share links, webhooks, every background job, and runs handed over to another replica work with the policies switched off. The switch is an ordinary setting, so one SQL injection anywhere could turn it on | No leak found. But a forgotten filter on those paths would not be caught by the database, and "database-enforced" must not be claimed for them | Narrow public routes to the deployment's organisation once the key is checked (`rls.scope`). Later: a second login for background work, and policies that test the login instead of a setting. S, then M |
| F4 | Low | **Tables with no database protection**: `organization`, `app_user`, `membership`, the `matura_*` tables, and LangGraph's state and memory tables | None found | Install the SDK's policies on `matura_*`; consider a policy on `membership`. S |
| F5 | Low (trial stack) | The Matura trial stack runs as `env: dev` with the default signing key and sandbox token of the local file (`infra/compose.local.yml:39-46`). In `dev` a login that bypasses the policies starts with a warning only | A changed database address pointing at the owner login would silently switch the database protection off | Before real customers: `compose.prod.yml` (`env: prod` refuses to start), own secrets. Configuration only |
| F6 | Info | A workflow missing from a process-wide map falls back to the **default project's** secrets and files instead of failing (`services/projects.py:118-120`). No request path that reaches it was found | None found | Fail closed. S |
| F7 | Info | Unauthenticated by design: agent cards and the MCP server card of a deployment (name, input fields, to anyone with the deployment id; `api/v1/protocols.py:636-642, 911-959`); `/metrics` on the API port carries deployment ids of every organisation (`api/main.py:461`, blocked by nginx) | | Document; keep `/metrics` off public networks |
| F8 | Low (not in Matura mode) | With AgentCanvas's own sign-in (`oidc`), inviting an email, or SCIM `POST /Users`, reveals that a person of another organisation has an account, and their global user id (`db/repositories.py:219-248`; `services/scim.py:298-319`) | In Matura mode both routes are refused (`api/deps.py:368`; `api/scim.py:56`) | None needed for Matura |
| F9 | Info | **The manifest's `conformance` block proves little**: one resource (`projects`), `create` and `list` only. No read, update or delete; no workflow, run, secret or knowledge base; no `enforces_membership`, although the app does refuse removed members | | Manifest only; section 6 |
| F10 | Low (known) | The app does not poll Matura's revocation list: a revoked token works until it expires, at most 5 minutes (QA note of 2026-11-28) | | Poll `/revocations`, or accept |

**What "tenant settings" could mean, and whether one is missing.**

| Candidate | State |
|---|---|
| `tenancy` in the manifest | Present. Says where data lives, not how it is separated |
| `AGENTCANVAS_AUTH_MODE=matura`, issuer, audience | Set in the Compose file for the Matura stack. Without `matura` mode the row-level security narrowing is never applied |
| A separate, ordinary database login for the API (`APP_DB_USER`) | Set in the Compose file. This is the setting that makes the database protection real |
| `AGENTCANVAS_ENV=prod` | **Not set** on the trial stack (F5) |
| Per-organisation settings in AgentCanvas (`organization.settings`: private projects, IP allow-list, second factor) | Optional, per organisation; none is needed for separation between organisations |
| Anything in Matura that records how the app separates data | **Missing.** This is the real gap, and what sections 5 and 6 add |

## 4. What Matura guarantees for an app that keeps its own shared database

Checked in code this time (the earlier review had not read the token mapper).

| Matura guarantees | Who enforces it | Matura does not guarantee |
|---|---|---|
| A token is issued only to an active member of the organisation it names, when that organisation enabled the app and is not suspended; no token at all when maturad cannot be asked | Keycloak mapper and maturad (section 2.1, first row) | That the app reads `tid` at all |
| The token is for this app only (`aud`), lives 5 minutes, and is signed by the realm | Keycloak; **the app must verify it** | That the app verifies it correctly (F1 is an example) |
| The organisation is chosen by the person among their memberships; an address or header cannot choose another | maturad at token issue; the app must not read the organisation from anywhere else | That the app ignores headers and parameters naming an organisation |
| The permissions in the token are what the person's roles give in that organisation | maturad | That the app applies them |
| Removal and suspension stop new tokens within one token lifetime | maturad | What the app does with tokens, keys and sessions it issued itself |
| One app's platform-made credentials cannot reach another app's data | Postgres, tested | Anything inside a database Matura did not make |

**What stops app code from reading organisation B's rows while serving organisation A? Nothing but the app's own
code and the app's own database policies.** Matura holds no login to that database, sees no query and no response.

In words for customers: "Matura decides who may open each app, in which organisation, and with which permissions.
Inside an app that keeps all organisations in one database, keeping them apart is the app's work. For each app we
show how it is done and what we checked ourselves, with the date."

## 5. Ways to verify and strengthen isolation without app code

### 5.1 The options

| | Option | What it proves | What it cannot | Cost and risk |
|---|---|---|---|---|
| (a) | **Conformance kit, extended** (`internal/conformance`). Today: for each declared resource, A creates, B must not list, read, update or delete it; bad tokens are refused. Add the probes of section 5.2 | That the declared endpoints of a **running build** keep A and B apart, as an attacker with a valid token for B would test it. Works for any language | Endpoints the manifest does not list; background work; anything not visible through the API. A pass is about the instance tested, at that time | M. No risk to live data: the kit mints its own tokens from its own issuer, so it can only work against an instance started for it (the live app trusts only the real realm) |
| (b) | **Data map + read-only database check** (the `data` block of the deletion review; its W12 is this) | Structure: every table is mapped or excused; the organisation column exists and is not null; no row has a null or unknown organisation; no child points at a parent of another organisation. Protection: row-level security is enabled and forced on every mapped table, a policy exists, the app's login is not superuser, not `BYPASSRLS`, not the owner. Function: with organisation A set, a count of rows that are not A's is zero; with none set, zero rows | That the app **sets** the organisation on each request (only the kit shows that). Paths where the app switches the policies off (F3). Data outside Postgres | M on top of the deletion review's W4. Needs a login into the app's database: read-only, and limited to key columns (decision V-D4). Safe to run against live data: it only counts |
| (c) | **Gateway** (`matura-gateway`, plug-and-play P6) | The door: the token is valid, names one organisation, and the path and method are allowed for the permission. It can remove client-sent tenant headers and refuse an address that names another organisation than the token | What the app returns. A gateway cannot tell A's record from B's | Already planned (L). For isolation it adds two small rules; nothing for AgentCanvas, which verifies tokens itself |
| (d) | **Static scan of the app's source** for queries without an organisation filter | With rules per framework: hints | Proof. Queries are built dynamically, filters live in helpers and policies; false alarms and misses are both common. AgentCanvas's own tests (route crawl, policy-per-table) do this job better, at run time | High effort per language, low trust. **Not recommended.** The database check of (b) is the language-neutral form of the same idea, and is the `matura lint-db` that contract §4 rule 4 lists as planned |
| (e) | **Enforce at the database for an app with no organisation-aware code** | | See section 5.3 | Not feasible; do not build |
| (f) | **Periodic check** | Runs (b) on a timer, writes the result to the audit log, a metric, an alert and a readiness control | Same limits as (b) | S once (b) exists |

### 5.2 New probes for the kit

Each runs for **every resource the manifest declares**. Each new probe gets a deliberately leaky sample app in
`e2e/fixtures` that must fail it; a probe that cannot be made to fail proves nothing.

| Probe | Sent | Expected |
|---|---|---|
| Nested resources | A resource may name a parent (`workflows` inside `projects`): the kit creates the chain | Needed before most of AgentCanvas can be declared |
| Swapped headers and parameters | B's token with A's organisation id or slug in `X-Org-Id`, `X-Tenant-Id`, `X-Matura-Tenant` (and underscore forms), and in `?tenant=`, `?tenant_id=`, `?org_id=`, `?matura_tenant=`; on list, read, update, delete | 403 or 404, or B's own data. Never A's marker |
| Organisation in the body | B creates a record with A's organisation id in likely body fields | Refused, or the record is B's: A's list does not contain it |
| Parent of another organisation | B creates a child under A's parent id | 403 or 404; A's parent has no new child |
| Member of both | One person in A and B. Token for A, then for B, then for A | Each answer holds only that token's organisation; catches caches keyed by person |
| Removed member, expired token | Exists today (`enforces_membership`) | 401 or 403 |
| Suspended organisation; revoked token | Signed `tenant.suspended`; signed `revocation.created`; then a still-valid token (new flags `enforces_suspension`, `enforces_revocation`) | 401 or 403 when the app declares it |
| Export and search | New endpoint kinds `search` and `export` per resource | B's answer never contains A's marker |
| Error texts | Every answer to B, including 4xx bodies and headers | Never A's marker, name or ids beyond the one B sent |
| Guessable ids | Ids of created records | A warning when they are small numbers in sequence |
| With the database check (b) | After the run, by the data map | Every row made during the run belongs to the kit's organisation A or B; none has a null organisation |

The kit should be able to hand its report to maturad (`--report-to`, an operator token), with the manifest's hash,
the kit's version and the app version or image digest the operator names. Matura then records "passed on this date,
against a test instance of this build". It stays the operator's statement that the live build is the same one.

### 5.3 Why Matura cannot switch on database protection for an app that has no code for it

Row-level security needs the database to know the organisation of **each transaction**.

| Idea | Why it does or does not work |
|---|---|
| The app sets it (`set_config` per transaction) | Works. This is app code or an SDK helper; AgentCanvas has it |
| A proxy or pooler between app and database sets it | The database protocol carries no request identity, and the app's pool mixes all organisations on the same connections. The proxy cannot know whose transaction it is unless the app tells it (an application name or a comment on each statement), which is again organisation-aware app code. PgBouncer can run one fixed statement per database, not per request. *Not verified against vendor pages:* I know of no pooler that does this for an unaware app; products that seem to (PostgREST-style APIs) are themselves the app layer and read the token |
| One database login per organisation, policies on the login name | Works at the database, but the app must pick the login per request: that is routing, the `placement` profile (Level 3), and is code |
| Matura installs the policies with an owner login | Possible only for an app that already sets the organisation. For an unaware app the policies would hide every row and break it. For an aware app, schema changes belong in its own migrations. Recommend: **print** the statements (`matura data rls`), never install (same as the deletion review's D9) |
| One instance of the app per organisation, each with its own database | Works with no app code. Operations cost per organisation. Named in plug-and-play as option (f) |

So Matura's part for shared storage is to **verify and report**, not to enforce.

### 5.4 Recommendation

1. **(a) and (b) together.** They cover each other's blind side: the kit shows that the running app applies the
   separation; the database check shows that the protection exists on every table and that nothing bypasses it.
2. **(f)** for the database check: daily, and after every manifest update.
3. **(c)** only as two rules inside the gateway design that is planned anyway.
4. **Not** (d) and **not** (e).
5. **Show the result per app** (plug-and-play P2 and D7):

| Level | Shown when | What the customer is told |
|---|---|---|
| **Not declared** | No profile, no evidence | "We do not know how this app separates organisations." |
| **Door only** | A profile is declared (gateway or OIDC); no evidence of separation | "Matura controls who gets in. Separation inside the app is the app maker's statement. Do not put several organisations' confidential data in it." |
| **Verified by probes** | A recorded kit pass with the cross-organisation probes for every declared resource | "Tested from outside on *date*, build *x*: one organisation could not list, read, change, delete, search or export another's records through *n* kinds of record." |
| **Database-enforced** | The database check passes: all mapped tables protected and forced, the app's login cannot bypass, function check passes | "The database itself refuses another organisation's rows for signed-in requests. Checked daily; last on *date*." With the app's declared exceptions listed (for AgentCanvas: public links, background work, saved run state) |
| **Separate storage** | Matura made a schema or database per organisation (`placement` profile), or one instance per organisation | "This organisation's data is in storage that only its own credentials reach." |

   Rules: a level is shown only with its evidence and date. Evidence older than 30 days, or older than the current
   manifest, is shown as out of date and the level falls back. "Verified by probes" and "Database-enforced" are two
   separate marks; an app can hold one or both. The page always lists what the level does **not** cover.

   AgentCanvas after the plan, with no code change: *Database-enforced (signed-in requests)* and *Verified by
   probes*.

## 6. Staged plan

Sizes: S up to 2 days, M up to 2 weeks, L more. Builder: Sonnet 5.5 unless stated. Packages are named V so that they
do not collide with P (plug-and-play) and W (deletion).

| # | Package | Size | Model | Depends on | What changes | Tests | Risks |
|---|---|---|---|---|---|---|---|
| **V0** | **First run of today's kit against a throw-away AgentCanvas** (section 6.2) | S | Sonnet, with the owner's go-ahead for the run | | Nothing. A written result | | Expect `auth/projects/id-token` to fail (F1). Any other failure is news |
| **V1** | **Kit: nested resources and cross-organisation probes** (section 5.2 except the last three rows) | M | Sonnet; reviewed by Fable 5.2 | | `internal/conformance` (manifest types, checker), leaky fixtures in `e2e/fixtures`, `scripts/e2e.sh conformance`, `docs/guide/conformance.md`, contract §10.4 | Each probe: passes on the honest sample, fails on its leaky twin; stable check ids | A probe that reports a leak wrongly costs trust: every probe needs its failing twin |
| **V2** | **Kit: suspension, revocation, export and search, `--report-to`** | S-M | Sonnet | V1; V3 for the report | Same files; a small client for the operator API | As V1 | Reports are an operator's statement; say so in the portal text |
| **V3** | **Recording evidence** | S | Sonnet | | One migration, new tables only: evidence per app (kind `conformance` or `database`, result, counts, manifest hash, kit or engine version, build named by the operator, when, by whom). Operator API to post and read; `api/openapi.yaml`; audit events `app.isolation_checked`, `app.conformance_recorded` | Store and API tests | See "Migrations" below |
| **V4** | **Database check by the data map** (this is W12 of the deletion review) | M | Sonnet on top of W4; W4 itself is Opus 5.5 there | W3, W4 | `internal/datamap`: coverage, null and unknown organisation ids, cross-organisation parent links, catalogue checks of row-level security and of the login named `runtime_role` in the map, the read-only function check. `matura data check --isolation` | Against real Postgres in `internal/testdb`: a table without a policy, a policy not forced, a bypassing login, an owner login, a row with a null organisation, a child under a foreign parent, a policy that is present but wrong (the function check must catch it) | The function check must run in a read-only transaction and never change a session for others |
| **V5** | **Periodic check, alert, readiness control** | S | Sonnet | V3, V4, W6 (the registered check login) | The check runs daily and after a manifest update; metric and alert `MaturaAppIsolationCheckFailed`; readiness control `app-isolation` in `docs/guide/readiness.md`; `alerts.md` | Scheduler tests; a failing check raises the alert once | The deletion review notes that the `job` table's `kind` has a check constraint: a new job kind would need a migration that older binaries may not accept. Prefer the provisioner's existing round; the builder must confirm |
| **V6** | **Isolation level in the portal** | S-M | Sonnet | P2, V3 | App page and the organisation's app list: level, evidence, date, what is not covered. Wording from section 5.4 | Portal tests; out-of-date evidence falls back | Wording is a promise to customers: owner reviews it |
| **V7** | **`matura data rls` and the developer guide** | S | Sonnet | W4 | Prints policy statements from the map. Guide: how to separate organisations, the two-login pattern (requests and background work), what the kit and the check need | Golden files | |
| V8 | Gateway rules for isolation | S (inside P6's design) | Fable 5.2 for the design | P6 | Remove client-sent tenant headers; refuse an address naming another organisation than the token when the manifest says where the organisation is in the address | With P6 | |
| V9 | Canary organisations on the live app (opt-in) | M | Opus 5.5 for the design | V2, V6 | Two operator-owned test organisations that the kit probes on the live stack with real tokens | | Writes test data into a live app. Deferred (V-D3) |

**Truly needing Opus 5.5:** nothing new here. V4 leans on W4 and W5 of the deletion review, which are the Opus
packages; V9's design if it is ever built.

**Order.** V0 now (it needs nothing). V1 and V3 next. V4 after the deletion review's W3 and W4. Then V5, V6, V2, V7.

**Migrations.** The deletion review reserves `0100_data_lifecycle.sql` (`app_data_login`, `data_run`). V3 needs one
more file with new tables only, numbered with the next free number at merge time (`0101_app_evidence.sql` if W6
landed first), listed in `additiveMigrations` in `internal/store/schemacompat_test.go`: an older maturad never names
the tables. If W6 and V3 are built together, `data_run` with a kind `isolation` can hold the database results and
the new file only the kit's. No `-- matura:breaks-older-binaries` is needed unless V5 changes the `job` kinds.

**Documents to change with the code.** Spec §7.9.6 (the "shared Postgres" row: what Matura can now check);
contract §4 rule 4 (`matura lint-db` becomes `matura data check`), §10.4; `docs/guide/conformance.md`;
`designing-apps-for-matura.md`; `readiness.md`; `alerts.md`; `api/openapi.yaml`; ADR 0011 (profiles) gains the
levels; the deletion review's ADR 0012 gains `runtime_role` and the column-limited check login; changelog.

### 6.1 What AgentCanvas changes

Manifest only (no code):

| After | Change in `matura/manifest.json` |
|---|---|
| Now | `conformance`: add `read`, `update`, `delete` for `projects`; add `"enforces_membership": true` (the app already refuses a removed member; V0 shows whether the kit agrees) |
| V1 | More resources: workflows, runs or threads, datasets, knowledge bases, secrets, files, deployments |
| W3 / V4 | The `data` block of the deletion review (it can be generated from `TENANT_TABLES` in `db/rls.py`), with `runtime_role: agentcanvas_app` and the exceptions of section 2.2 written as reasons |

Code fixes, each for the owner's decision since it is their app and branch:

| # | Fix | Size | Finding |
|---|---|---|---|
| A1 | Refuse ID tokens in Matura mode | S | F1 |
| A2 | No `run_id` in the refusal for a thread that is not the caller's | S | F2 |
| A3 | Narrow public deployment, share and webhook requests to their organisation once the credential is checked | S-M | F3 |
| A4 | Fail closed when a workflow's project is unknown | S | F6 |
| A5 | Policies on the `matura_*` tables | S | F4 |
| A6 | A second login for background work; policies that test the login | M | F3 |
| A7 | Thread ids per organisation | M | F2 |
| A8 | Poll the revocation list | S | F10 |

### 6.2 The first live verification, safely

**Never against the owner's running stacks** (`matura`, `agentcanvas-matura`, `agentcanvas-local`) or their volumes.

1. A new Compose project with its own name (for example `agentcanvas-conformance`), its own empty Postgres volume
   and its own ports. Check the name before any `down -v`, as `scripts/e2e.sh:28` does for `matura`.
2. Start `matura-conformance` first. It prints the issuer address and a webhook secret. No Matura stack is needed:
   the kit plays Matura.
3. Start AgentCanvas in that project with `AGENTCANVAS_AUTH_MODE=matura`, the kit's issuer as
   `AGENTCANVAS_OIDC_ISSUER`, its JWKS address, audience `agentcanvas`, the kit's webhook secret, **no**
   `AGENTCANVAS_MATURA_URL` (so that it does not read the real change feed), and the migrate step that makes the
   ordinary login `agentcanvas_app`. The kit's issuer listens on `127.0.0.1:8099` by default; the API container must
   reach it at an address equal to the token's `iss` (`--issuer-addr`). *Not tried:* the builder works this out.
4. Run the kit with AgentCanvas's manifest; keep the JSON report.
5. Remove the project and its volume.

Why this is safe: the tokens are signed by the kit's own key, which no other instance trusts, so the run cannot
touch the live app even by mistake. The database check (V4) is read-only and may later run against the live
database; its first run should still be against a restored copy.

## 7. Decisions for the owner

| # | Decision | Recommendation | Reason |
|---|---|---|---|
| V-D1 | Show an isolation level per app, with these five names | Yes | It is the honest answer to "is my data separate?", and D7 already approved showing guarantees |
| V-D2 | A level needs recorded evidence that is at most 30 days old and not older than the manifest | Yes | A badge without a date becomes untrue silently |
| V-D3 | The kit runs only against instances started for it; no probes with test organisations on the live app for now | Yes; revisit V9 after a second app | No test data in live systems; the kit's own issuer makes mistakes harmless |
| V-D4 | The read-only check login may read **only the key columns** (id, organisation, parent) of mapped tables, by column-level grants; `matura data grants` prints them | Yes | The check needs no content. A login that could read every organisation's rows would itself be the largest isolation risk |
| V-D5 | Matura prints row-level-security statements; it never installs them in an app's database | Yes | Schema belongs to the app's migrations; same as the deletion review's D9 |
| V-D6 | No SQL proxy, no login-per-organisation scheme for apps without code; offer one instance per organisation instead | Yes | Section 5.3: it cannot work without the app naming the organisation |
| V-D7 | No static scanner | Yes | Low trust for high effort; the database check is the neutral form |
| V-D8 | "Database-enforced" is shown with the app's declared exceptions | Yes | For AgentCanvas the database protection covers signed-in requests, not public links and background work (F3) |
| V-D9 | AgentCanvas fixes | A1 to A4 now; A5 with the next migration; A6 to A8 as capacity allows | A1 to A4 are small and close everything a probe would report |
| V-D10 | Run V0 now | Yes | One afternoon, no code, and it turns this review's "by reading" into a result |

## 8. What I verified and what I could not

**Verified by reading the code** (nothing was run): the token mapper and maturad's token decision; AgentCanvas's
token check, organisation choice, `org_scope`, the row-level-security module, the policy migration, the login
script, the start-up checks, the tracked Compose files, the three isolation test files; that the model's 65 tables
equal the 61 with a policy plus the 4 exempt ones; that no Valkey or Redis is used; the kit's manifest types and
guide; the lines behind F1, F2, F3 and F6.

**Read by two helper reviews, key lines re-read by me:** about 45 route files for ids in bodies and list filters;
the public routes; background jobs; saved state and memory; files and the sandbox modes. Their lists of "found
sound" are in section 2.3 as PLAUSIBLE, not PROVEN.

**Not verified:**

- Anything at run time. I did not run the tests, the kit, Docker or any query, and did not look at any database or
  `.env` file. Whether the owner's running stack really connects as `agentcanvas_app`, and whether the policies are
  present in its database, is taken from the Compose file and the migrations.
- That the Postgres-only tests ran in the last QA round (taken from the QA note).
- F2's answer with the other organisation's run id: read from the code, not reproduced.
- Route files the helper only checked for a scoped path parameter: `connections.py` (list), `model_choices.py`,
  `gitsync.py`, `designs.py`, `bridges.py`, `secrets.py`, `playground.py`, `traces.py`, the middle of
  `deployments.py` and `copilot.py`. The route crawl test covers their GET routes.
- The framework adapters other than LangChain, the Helm chart, the web app beyond its sign-in file.
- Whether any pooler can set a per-request organisation for an unaware app (section 5.3): stated from knowledge,
  not from vendor pages.
- The `job` table's constraint (V5): taken from the deletion review.
