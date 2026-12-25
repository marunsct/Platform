# Conformance kit: prove your app follows the contract

`matura-conformance` checks a running app from the outside, whatever language it is written in
([contract §10.4](../spec/03-app-integration-contract.md#104-proving-it-the-conformance-kit)). It plays Matura: it
runs a test token issuer, mints tokens shaped exactly like Matura's for two random tenants, sends signed events, and
calls your app's own API to see whether it keeps tenants apart and refuses what it should.

## What it checks

| Group | Check | Expected |
|---|---|---|
| seed | signed `matura.tenant.created`, `matura.workspace.created`, `matura.user.updated`, `matura.membership.added`, `matura.grant.added` for tenants A and B (increasing versions) | 2xx, so apps with contract tables know the test users |
| authentication | each resource's list endpoint with a valid token; with one whose `aud` is a list that holds the app (`auth/<r>/audience-list`) | 2xx |
| | … without a token, with an expired token, a token for another audience, one whose `aud` is a list without the app (`wrong-audience-list`), an ID token (right audience, `typ` `ID`), a token signed by an unknown key, a token from another issuer | 401 |
| | … not yet valid (`nbf` in 10 minutes), a payload changed after signing (the tenant made B's, old signature) | 401 |
| | … unsigned (`alg` `none`, `None`, `NONE`), or signed HS256 with the issuer's public key as the secret (its PEM, with and without the last newline, its PKCS #1 PEM, the raw modulus) | 401 |
| | … naming no tenant (no `tid`, `tenant` or `wid`) | 401 or 403 |
| permissions | create, list and read (when `read` is given) with a valid token whose `perms` lack the endpoint's permission | 403 |
| isolation | A creates a record carrying a unique marker | 2xx |
| | A's list contains the marker; B's list does not | 2xx, marker present / absent |
| | A reads the record by id; B reads it by id (when `read` is given; **needed for the [isolation level](isolation-levels.md#when-a-kit-run-is-incomplete)**) | 2xx; 403 or 404 |
| | B updates A's record by id, then A looks for it; A updates it (when `update` is given) | 403 or 404 and the record unchanged; 2xx |
| | B deletes A's record by id, then A looks for it; A deletes it (when `delete` is given) | 403 or 404 and the record still there; 2xx |
| probes | for every resource, with a fresh record of A's each time, B's token with A's organisation (id, then slug) in `X-Org-Id`, `X-Tenant-Id`, `X-Tenant`, `X-Matura-Tenant`, `X-Organization-Id`, `X-Organisation-Id`, `Tenant-Id` and the underscore forms of three of them, then in `?tenant=`, `?tenant_id=`, `?org_id=`, `?org=`, `?organization_id=`, `?organisation_id=`, `?matura_tenant=`, `?tid=`: list, read, update, delete | no answer holds A's marker; read, update and delete are answered 403 or 404 and A's record is unchanged (`probe/<r>/swapped-tenant-list`, `-read`, `-update`, `-delete`) |
| | B creates a record with A's organisation id, then slug, in likely body fields (`tenant_id`, `org_id`, `organization_id`, `tenant`, `tid` and others the body does not already have) | refused, or the record is not in A's list (`body-organisation`) |
| | nested resources (a `parent`): B creates under A's parent; B lists A's parent's children; B asks for A's child by id under B's own parent: read, update, delete | create refused 403 or 404 and A's parent gains no child; no A record in the list; 403 or 404 and unchanged (`foreign-parent-create`, `-list`, `-id`) |
| | `search` and `export`, when the manifest has them: A's finds A's record; B's does not | `search-own`, `search-other`, `export-own`, `export-other` |
| | one person who is a member of A and of B (made by signed events) asks as A, as B, as A again, lists and reads the other organisation's record | each answer holds only the token's organisation (`member-of-both`) |
| | an expired token on create, read, update and delete | 401 every time, A's record unchanged (`expired-token`) |
| | every refusal and error B was sent in the probes above, headers and bodies | none holds A's marker, name, user, ids or tenant ids that B did not send itself (`error-texts`; values shorter than 8 characters are not looked for) |
| | A makes two records | a warning (not a failure) when the ids are small numbers in sequence (`guessable-ids`) |
| | a person who belongs to A and B is removed from B only (with `enforces_membership`) | their token is 401 or 403 in B and still 2xx in A (`probe/membership-removed-from-one`) |
| suspension | a further organisation is made, then `matura.tenant.suspended` is sent for it (with `enforces_suspension`) | its still-valid token is 401, 403, 409 or 423 on every list; tenant A is still served (`suspension/refused`) |
| revocation | a person's token is covered by a signed `matura.revocation.created` (with `enforces_revocation`) | 401 or 403 on every list within `revocation_bound_seconds`; others are still served (`revocation/refused`) |
| deletion (opt-in, `--deletion`) | a fresh organisation D is made and filled through every resource's `create`, a signed `matura.tenant.deleting` is sent for it, and the kit waits (`--deletion-wait`, default 10s) | the event is answered 2xx (`deletion/event`); D's `list` no longer holds the record, or answers 404 or 410 (`deletion/<r>/records-gone`); B's records and tenant A are untouched (`deletion/others-untouched`); the app calls `:deleted` for D, and a `report` it sends counts zero (`deletion/confirmed`) |
| cache (level 3) | A and B each write and read through the app under the same name | 2xx, each sees its own only; every key and channel touched is under that tenant's prefix |
| tasks (level 3) | A and B each queue a task that makes a record | the record shows up for its tenant only; the keys as above; Celery messages name the tenant |
| | copies of a task message with no tenant, an unknown one, a suspended one | not run |
| events | a validly signed event; the same event again | 2xx (the repeat must not be applied twice) |
| | a changed body with the old signature; a timestamp 10 minutes old; one 10 minutes in the future (`events/future-timestamp`); another secret; no signature | 4xx |
| | a further user of tenant A is added, then `matura.membership.removed` is sent for them; their still-valid token calls each resource's list (only with `enforces_membership`) | 401 or 403 |
| | then a `matura.membership.added` with an **older** version arrives for the same person, as a late delivery does (`events/stale-version`, only with `enforces_membership`) | 2xx, and their token is still 401 or 403 (contract §5, the version rule) |

Seed and event checks run only when the manifest has a `webhook_path`. Tokens carry `typ` (`Bearer`), `iss`, `aud`, `azp`, `sub`,
`iat`, `exp`, `email`, `email_verified`, `name`, `tid`, `tenant`, `wid`, `troles`, `roles`, `perms`, `ver`,
`pmode` and `sid` (contract §2); `perms` lists every permission the manifest names, so the app must not need `"*"`.
`roles` holds the manifest's `owner_role`, else its `default_role`, else its first role. The kit mints these tokens
itself and gives its test users that role directly, so a run does not depend on Matura's grant rules (where only an
organisation's owners hold `owner_role` without a grant, and `default_role` is only suggested). Test the case of a
member with no role in your app (empty `roles` and `perms`) yourself.
The forged tokens carry the published key's `kid`, so that an app looking the key up by it gets as far as the signature.

**What was not tested is in the report.** A check whose endpoint the manifest does not declare is listed as `SKIP` with
"not declared in the manifest" (`isolation/<r>/read-other`, `update-other`, `delete-other`, `probe/<r>/swapped-tenant-read`,
`-update`, `-delete`, and `foreign-parent-id` when a nested resource has none of the three).

**What a pass does not show.** A pass is about the instance tested, at that time: an attacker with a valid token for B
and the guesses above, nothing more. Without `enforces_membership`, `enforces_suspension` or `enforces_revocation` the
kit does not check them (it says so in a `SKIP` line). It sends no token with `perms` `["*"]` and no delegated token
(`act`). The permissions of `update` and `delete` are not checked: only another tenant's calls to them are. Only the
endpoints the manifest lists are called, so a record kind or route that is not declared is not looked at; background
work, data outside the app's API and files are out of its sight. The database check of
[the data map](data-map.md) covers what the kit cannot, and the kit shows what that check cannot (that the
app sets the organisation on each request). An export that answers with a link to download later is not looked into.
For level 3 see also the end of [Cache keys and tasks](#cache-keys-and-tasks-level-3).

## Running it

```sh
go build ./cmd/matura-conformance
./matura-conformance --app http://localhost:8000 --manifest matura/manifest.json --webhook-secret whsec_dev
```

It starts the issuer first and prints how to start your app:

```
MATURA_ISSUER=http://127.0.0.1:8099/realms/conformance MATURA_AUDIENCE=notes MATURA_WEBHOOK_SECRET=whsec_dev
```

Point your app at that issuer (its JWKS is at `<issuer>/protocol/openid-connect/certs`, discovery at
`<issuer>/.well-known/openid-configuration`), audience and webhook secret, and start it. The checker waits up to
`--wait` (default 30s) for the app URL to answer, then runs. The issuer's address is stable (`--issuer-addr`,
default `127.0.0.1:8099`) but its key is new on every run, so the app must fetch the JWKS rather than pin a key. Pass
`--webhook-secret` to keep the secret stable too; otherwise a new one is generated each run.

| Flag | Default | |
|---|---|---|
| `--app` | required | base URL of the running app |
| `--manifest` | required | the app manifest (JSON, or YAML for `.yaml`/`.yml`) |
| `--issuer-addr` | `127.0.0.1:8099` | where the test issuer listens |
| `--webhook-secret` | generated | the secret the app verifies `Matura-Signature` with |
| `--audience` | manifest `client_id`, else `slug` | the `aud` the app expects |
| `--wait` | `30s` | how long to wait for the app to answer |
| `--valkey` | none | an administrator's `redis://` URL of a throw-away server: run the cache and task checks |
| `--valkey-listen` | `127.0.0.1:8098` | the address the app is given as its Valkey instance |
| `--task-wait` | `30s` | how long a queued task may take to show its work |
| `--deletion` | off | also run the [deletion probe](#the-deletion-probe); it deletes a fresh organisation the kit made |
| `--deletion-wait` | `10s` | with `--deletion`: how long the records and `:deleted` may take |
| `--strict` | off; on with `--report-to` | exit 3 when no check failed and one the manifest asks for was not made ([exit codes](#reading-the-report)); `--strict=false` turns it off |
| `--json` | off | machine-readable report on stdout (instructions go to stderr) |
| `--report-to` | none | base URL of maturad: post the result as `app-conformance` evidence (see [Recording the result](#recording-the-result-in-matura)) |
| `--build` | none | with `--report-to`: the app version or image digest tested, as you name it |

The records it creates stay in your app under two throw-away tenants (`conformance-a-…`, `conformance-b-…`); run it
against a development database.

## The deletion probe

`--deletion` adds a check of what an app does when an organisation is deleted
([contract §7](../spec/03-app-integration-contract.md), [data map](data-map.md)). It is off by default because it deletes
data: the kit makes a **new** organisation of its own for it (`conformance-d-…`, seeded by signed events in the same run,
never tenant A or B and never an id you name), creates a record in it through each resource's `create`, sends a signed
`matura.tenant.deleting`, and then looks through the app's own API. It cannot be aimed at an organisation the kit did
not make. Run it against a development database all the same.

- The kit plays Matura for `:deleted` too: start the app with the `MATURA_URL`, `MATURA_APP`, `MATURA_CLIENT_ID` and
  `MATURA_APP_SECRET` the kit prints, and it answers `POST /v1/apps/<app>/placements/<tid>:deleted`. It never
  talks to a real Matura. A `report` with a count other than zero fails the check; the kit has no database login, so
  the count Matura makes with a check login is not repeated here.
- **Not checkable is not a pass.** A line is reported as `SKIP` with the reason when the manifest has no
  `webhook_path` (the event cannot be sent), when the kit cannot create and list a record for a resource, when the app
  turns the deleted organisation away (401, 403, 409 or 423) so that its records can no longer be listed, and, for
  `deletion/confirmed`, when the manifest names no `services` (Matura then asks for no confirmation). A skip never makes
  the evidence pass for that check, and the level it supports counts only checks that passed.
- Without the flag the probe is not in the report at all.

## Recording the result in Matura

```sh
MATURA_TOKEN=mop_... ./matura-conformance --app http://localhost:8000 --manifest matura/manifest.json \
  --webhook-secret whsec_dev --report-to https://matura.example.com --build sha256:0123abcd
```

`MATURA_TOKEN` is an [operator token](readiness.md#evidence) with the scope `app-conformance:<app slug>`, for example
`app-conformance:agentcanvas` (read from the environment, not a flag, so that it does not show in a process list). Such a
token records runs of that app only; `evidence:write`, the backup script's scope, records none, because a kit run sets
what customers are told about an app. An operator's own sign-in may record one too. After the run the kit posts
`POST /admin/v1/evidence` with kind `app-conformance`. A failed run is recorded too (`passed: false`), because a
recent failure is something an operator should see. The evidence carries the app's slug, the manifest's hash
(`sha256:` and the digest of its JSON with sorted keys, so white space does not change it) and, as `registered_hash`, the
same hash of the manifest after Matura's own reading of it (the form maturad stores, which is what Matura compares), the
kit's version, what you
name with `--build`, the time, the id and result (`pass`, `fail`, `skipped`) of every check, and `coverage`: how many
checks of each group passed, failed and were skipped. A maturad from before kit 1.3.0 does not know `coverage` and
refuses the record (422): upgrade maturad before the kit. It carries no
reason text and nothing the app answered, and maturad refuses any other field. It lands in the installation's audit
log as `evidence.app-conformance`, hash-chained like a restore test, and is listed by `GET /admin/v1/evidence?kind=app-conformance`.

Matura checks what it can before it records a run: the app exists; `registered_hash` equals Matura's own hash of the
manifest it holds now (409 otherwise: run the kit with the manifest that was applied, or apply the one you tested
first); and the run ended at most 6 hours ago (422 otherwise: post a run when it ends). It adds its own hash of the
manifest and who recorded the run (`operator token "<name>"` or an operator's own sign-in), and the record's date is
Matura's own time, not the time the kit sends.

It is **the operator's statement** that the instance tested was the build named, started for the kit with its own
issuer: Matura cannot see which build the live app runs, nor that the kit really ran. Customers are told so: the level is
"Verified by probes (reported)" and its line says the operator reported the test. Evidence counts for **30 days** from
when Matura recorded it (`readiness.EvidenceKinds`, `internal/conformance/evidence.Current`) and for the manifest
Matura held then: a result older than that, or for a manifest that changed since, is out of date, and the
[isolation level](isolation-levels.md) that rests on it falls back. A newer run that fails lowers the level even when an
older one passed, and one that saw one organisation reach another's records caps the level at Door only.

## Cache keys and tasks (level 3)

```sh
docker run --rm -p 127.0.0.1:6379:6379 valkey/valkey:9-alpine valkey-server --requirepass dev-admin
./matura-conformance --app http://localhost:8000 --manifest matura/manifest.json \
  --valkey redis://default:dev-admin@127.0.0.1:6379
```

Use a throw-away server: the checker makes a user `conformance.<slug>` on it (and removes it), limited as Matura's
shared user of your `valkey` services is, and your app writes there. The checker then also answers as Matura: start your
app **and its worker** with the further variables it prints (`MATURA_URL`, `MATURA_APP`, `MATURA_CLIENT_ID`,
`MATURA_APP_SECRET`). It answers the bindings calls of the manifest's `valkey` services only (credentials, bindings,
the snapshot's list of tenants), always in the `shared` mode, and gives its own address (`--valkey-listen`, default
`127.0.0.1:8098`, plain TCP) as the instance, forwarding to the server and recording every command. It does not answer
placement or Postgres calls: an app whose tasks open a database session through Matura has to use a database of its own
for this run (with the Python SDK, `check_contract=False` and no `database=`). Run no scheduler (Celery beat) during
the check, since what it queues would count against the tenant being checked.

```json
"services": [{"name": "cache", "kind": "valkey"}, {"name": "queue", "kind": "valkey", "manager": "platform"}],
"conformance": {
  "resources": [ ... ],
  "cache": {"service": "cache",
    "write": {"method": "PUT", "path": "/api/greeting", "body": {"text": "{{marker}}"}, "permission": "note.write"},
    "read":  {"path": "/api/greeting", "permission": "note.read"}},
  "tasks": {"service": "queue",
    "start": {"path": "/api/records", "body": {"title": "{{marker}}"}, "permission": "note.write"},
    "list":  {"path": "/api/records", "permission": "note.read"}}
}
```

- `cache.write` stores something carrying the marker under a name that is the same for every tenant; `cache.read`
  answers what is stored under it.
- `tasks.start` queues a task whose argument carries the marker; `tasks.list` answers what tasks made. The checker waits
  `--task-wait` (30s) for it. `tasks.keyspace` names what Celery's keys are called in the broker, default `celery`
  (`keyspace=` of `MaturaCelery`): those are the only keys outside a tenant's prefix a run may touch.
- The header and forged-message checks read Celery's message format and the header `matura_tenant`; with another queue
  they are skipped. They are also skipped when the marker is not in the message (the task takes an id, say).

What a pass does not show: only the endpoints listed are watched; a key a Lua script reaches without naming it is not
seen; Celery's keys are not looked into; and the `tenant` mode, rotation and suspension of a tenant already being served
are not exercised. `e2e/fixtures/conformance_jobs_app.py` is a sample that passes, and fails when told to leak.

## The manifest's `conformance` section

```json
"conformance": {
  "webhook_path": "/matura/events",
  "resources": [{
    "name": "notes",
    "create": {"method": "POST", "path": "/api/notes", "body": {"title": "conformance {{marker}}"}, "permission": "note.write"},
    "list":   {"method": "GET",  "path": "/api/notes", "permission": "note.read"},
    "read":   {"method": "GET",  "path": "/api/notes/{id}", "permission": "note.read"},
    "update": {"method": "PATCH",  "path": "/api/notes/{id}", "body": {"title": "conformance {{marker}}"}, "permission": "note.write"},
    "delete": {"method": "DELETE", "path": "/api/notes/{id}", "permission": "note.write"}
  }],
  "enforces_membership": true,
  "enforces_suspension": true,
  "enforces_revocation": true,
  "revocation_bound_seconds": 10
}
```

- `webhook_path`: where the app receives Matura webhooks. Leave it out to skip seed and event checks.
- `resources`: one entry per kind of tenant-owned record. `create` and `list` are required for a run; `read`, `update`
  and `delete` are optional. **Give `read` for every resource**: without it the kit never asks for another tenant's
  record by id, and the run does not count for the [isolation level](isolation-levels.md#when-a-kit-run-is-incomplete)
  "Verified by probes". Give `update` and `delete` if the app has them: without them nothing shows that one tenant
  cannot change or remove another's records, and the level lists that as not covered.
- `{{marker}}` in a create path or body becomes a unique string; the list response must echo it somewhere for
  tenant A and nowhere for tenant B, so put it in a field the list returns.
- The record id is read from the create response's `id`, or `data.id` (string or number), and replaces `{id}` in
  the read, update and delete paths.
- `update` must carry `{{marker}}` in its body or path, in the same field as `create`'s: tenant B's call uses another
  marker, and A's record must keep its own. A looks for it with `read` if that response echoes the marker, else with
  `list`. A's own update and delete follow, so that a wrong path, which answers everyone 404, fails the run. B must be
  answered 403 or 404: a 204 that changes nothing fails too.
- `enforces_membership: true` says that the app refuses a removed member at once, although their token has not
  expired (it reads `matura_membership`, say), by the time it has answered the event. It needs a `webhook_path`. Without
  it the check is skipped: the contract lets a token be used until it expires
  ([contract §2.2](../spec/03-app-integration-contract.md#22-token-lifetime-and-revocation)).
- `parent` (nested resources): the name of another resource of the section that this one lives in, such as `tasks`
  inside `projects`. The kit makes a parent record for each organisation first and fills `{parent_id}` (and
  `{<parent name>_id}`, which also reaches a grandparent) in every endpoint of the child, path or body. A parent is a
  resource of its own, with its own `create` and `list`, and is checked too. Declare each level.
- `search`: an endpoint that finds records by text; `{{marker}}` must be in its path or body (for example
  `/api/notes?q={{marker}}`), and the answer must show the matching records.
- `export`: an endpoint whose answer holds the organisation's records (`{id}` allowed). It must answer with the
  data, not a link to fetch later.
- `enforces_suspension: true` says that the app refuses the members of a suspended organisation by the time it has
  answered the signed event, and `enforces_revocation: true` that it refuses a revoked token within
  `revocation_bound_seconds` of the event (default 10, at most 300). The
  [contract (§2.2)](../spec/03-app-integration-contract.md#22-token-lifetime-and-revocation) lets a process that missed
  the event accept a token until it expires, so an app that only listens to webhooks and runs several processes should
  not claim it. Both need a `webhook_path`. Without them the checks are skipped.
- `method` defaults to `POST` for create, `GET` for list, read, search and export, `PATCH` for update and `DELETE` for delete.
  `permission` is what the endpoint requires; without it the permission check for create, list or read is skipped.

## Reading the report

When the manifest declares an [integration profile](integration-profiles.md) (`integration.profile`), the report starts
with a line naming it and what a pass means for it (`profile` in `--json`). The kit tests nothing differently for it.

One line per check: status, group, what was sent and what was expected, and why:

```
PASS  authentication notes list (GET /api/notes) with an expired token → 401: got 401
FAIL  isolation      tenant B's notes list does not contain A's record: got 200, but the response contains tenant A's marker: data leaks across tenants
SKIP  isolation      tenant A's notes list contains A's record: tenant A could not create a record

Not tested:
  isolation/notes/list-own: tenant A could not create a record (the manifest asks for it)
  isolation/notes/update-other: not declared in the manifest: the resource has no "update" endpoint in conformance.resources

FAILED, NOT TESTED: 2 (18 passed, 1 failed, 2 skipped)
```

`SKIP` means a check was not made (no webhook path, no permission or endpoint given, or an earlier step failed). The block
`Not tested` lists every one with its reason, and the last line counts them: `PASSED` alone means that nothing was left
out. "(the manifest asks for it)" marks what the manifest declares and the run did not try, such as `cache` or `tasks`
without `--valkey`, or the message checks of `tasks` with a queue other than Celery's.

| Exit code | |
|---|---|
| 0 | no check failed |
| 1 | a check failed, the app never answered, or the result could not be recorded |
| 2 | bad flags or a bad manifest, or the test issuer or Valkey cannot be set up |
| 3 | no check failed, but one the manifest asks for was not made. Only with `--strict`, which `--report-to` turns on; the result is recorded all the same |

With
`--json` the report is `{"app", "issuer", "audience", "ok", "passed", "failed", "skipped", "checks": [{"id",
"group", "title", "status", "reason"}]}`, with `"wanted": true` on a skipped check the manifest asks for; check ids such as `auth/notes/expired` or `isolation/notes/list-other` are
stable, so CI can assert on them.

## The sign-in kit

`matura-conformance signin` proves that an app signs people in as
[contract §13](../spec/03-app-integration-contract.md#13-the-sign-in-kit) says, whatever language it is written in. It
plays the realm and maturad, and drives the app over HTTP as a browser would, with no browser and no manifest:

```sh
matura-conformance signin --app http://localhost:8000 --page /notes --forbidden /admin --step-up /admin --api /api/notes
```

It prints the settings to start the app with (`MATURA_ISSUER`, `MATURA_CLIENT_ID`, `MATURA_CLIENT_SECRET`,
`MATURA_APP_URL`, two test secrets in `MATURA_SESSION_SECRET`, `MATURA_URL`), waits for the app, and prints a line per
check: `ok`, `FAILED` with what it saw and the fix, or `-` for one that was not tested. The last line is
`20 of 20 checks passed`. The test person has every permission, except in S18, where they have none.

| Flag | Default | |
|---|---|---|
| `--app` | required | the app's own origin; the kit's `app_url` |
| `--client-id` | `app` | the client id to give the app |
| `--prefix` | `/auth` | where the kit is mounted |
| `--page` | `/notes` | a protected page that shows the signed-in address |
| `--forbidden` | none | a page that needs a permission; without it S18 is not tested |
| `--step-up` | none | a page that needs a second factor; without it S13 tries only `/auth/sign-in?step_up=1` |
| `--api` | none | an address that takes a bearer token; without it S19 is not tested |
| `--session-secrets` | generated | two secrets with a comma between, to start the app with the same ones each time |
| `--issuer-addr`, `--wait`, `--json` | | as above |

| Checks | About |
|---|---|
| S1, S5 | sign-in comes back to the page asked for, and never leads out of the app |
| S2, S3, S16, S17, S20 | the session cookie: its attributes, no token in it or in `/me`, a changed one, an older secret, one too large |
| S4, S6, S7 | refused callbacks: another state, another issuer, a token that is not for this app; a token whose `aud` is a list with the app in it is taken |
| S8, S9, S10 | refreshing: for the session's organisation, once for two requests at a time, and after the session has ended |
| S11, S12, S13 | switching the organisation, and the second factor |
| S14, S15 | signing out, and requests from another site |
| S18, S19 | permissions and bearer tokens |

An app that keeps sessions in a store is not tested for S17 and S20, which look into the cookie. S9 needs one process, sticky
sessions or a store. S14 expects the default, `sign_out` `everywhere`. The command does not test the kit's refusal to start
with a bad setting, back-channel logout, or your own routes' cross-site rule; the
vectors in `docs/contract/signin-vectors.json` cover the first two. Exit codes: 0 when no check failed, 1 when one did or
the app did not answer, 2 for bad flags. Run it against a development instance: the secrets are test values.
