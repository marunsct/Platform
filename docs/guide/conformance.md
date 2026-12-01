# Conformance kit: prove your app follows the contract

`matura-conformance` checks a running app from the outside, whatever language it is written in
([contract §10.4](../spec/03-app-integration-contract.md#104-proving-it-the-conformance-kit)). It plays Matura: it
runs a test token issuer, mints tokens shaped exactly like Matura's for two random tenants, sends signed events, and
calls your app's own API to see whether it keeps tenants apart and refuses what it should.

## What it checks

| Group | Check | Expected |
|---|---|---|
| seed | signed `matura.tenant.created`, `matura.workspace.created`, `matura.user.updated`, `matura.membership.added`, `matura.grant.added` for tenants A and B (increasing versions) | 2xx, so apps with contract tables know the test users |
| authentication | each resource's list endpoint with a valid token | 2xx |
| | … without a token, with an expired token, a token for another audience, an ID token (right audience, `typ` `ID`), a token signed by an unknown key, a token from another issuer | 401 |
| | … not yet valid (`nbf` in 10 minutes), a payload changed after signing (the tenant made B's, old signature) | 401 |
| | … unsigned (`alg` `none`, `None`, `NONE`), or signed HS256 with the issuer's public key as the secret (its PEM, with and without the last newline, its PKCS #1 PEM, the raw modulus) | 401 |
| | … naming no tenant (no `tid`, `tenant` or `wid`) | 401 or 403 |
| permissions | create, list and read (when `read` is given) with a valid token whose `perms` lack the endpoint's permission | 403 |
| isolation | A creates a record carrying a unique marker | 2xx |
| | A's list contains the marker; B's list does not | 2xx, marker present / absent |
| | A reads the record by id; B reads it by id (when `read` is given) | 2xx; 403 or 404 |
| | B updates A's record by id, then A looks for it; A updates it (when `update` is given) | 403 or 404 and the record unchanged; 2xx |
| | B deletes A's record by id, then A looks for it; A deletes it (when `delete` is given) | 403 or 404 and the record still there; 2xx |
| cache (level 3) | A and B each write and read through the app under the same name | 2xx, each sees its own only; every key and channel touched is under that tenant's prefix |
| tasks (level 3) | A and B each queue a task that makes a record | the record shows up for its tenant only; the keys as above; Celery messages name the tenant |
| | copies of a task message with no tenant, an unknown one, a suspended one | not run |
| events | a validly signed event; the same event again | 2xx (the repeat must not be applied twice) |
| | a changed body with the old signature; a timestamp 10 minutes old; another secret; no signature | 4xx |
| | a further user of tenant A is added, then `matura.membership.removed` is sent for them; their still-valid token calls each resource's list (only with `enforces_membership`) | 401 or 403 |

Seed and event checks run only when the manifest has a `webhook_path`. Tokens carry `typ` (`Bearer`), `iss`, `aud`, `azp`, `sub`,
`iat`, `exp`, `email`, `email_verified`, `name`, `tid`, `tenant`, `wid`, `troles`, `roles`, `perms`, `ver`,
`pmode` and `sid` (contract §2); `perms` lists every permission the manifest names, so the app must not need `"*"`.
`roles` holds the manifest's `owner_role`, else its `default_role`, else its first role. The kit mints these tokens
itself and gives its test users that role directly, so a run does not depend on Matura's grant rules (where only an
organisation's owners hold `owner_role` without a grant, and `default_role` is only suggested). Test the case of a
member with no role in your app (empty `roles` and `perms`) yourself.
The forged tokens carry the published key's `kid`, so that an app looking the key up by it gets as far as the signature.

**What a pass does not show.** The kit does not send `matura.tenant.suspended` or `matura.revocation.created` and
look at what the app then answers, and without `enforces_membership` it does not check a removed member either. It sends
no token with `perms` `["*"]` and no delegated token (`act`). The permissions of `update` and `delete` are not checked:
only another tenant's calls to them are. Only the endpoints the manifest lists are called. For level 3 see also
the end of [Cache keys and tasks](#cache-keys-and-tasks-level-3).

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
| `--json` | off | machine-readable report on stdout (instructions go to stderr) |

The records it creates stay in your app under two throw-away tenants (`conformance-a-…`, `conformance-b-…`); run it
against a development database.

## Cache keys and tasks (level 3)

```sh
docker run --rm -p 127.0.0.1:6379:6379 valkey/valkey:9-alpine valkey-server --requirepass dev-admin
./matura-conformance --app http://localhost:8000 --manifest matura/manifest.json \
  --valkey redis://default:dev-admin@127.0.0.1:6379
```

Use a throw-away server: the checker makes a user `conformance.<slug>` on it (and removes it), limited as Matura's
shared user of your `valkey` services is, and your app writes there. The checker then also answers as Matura: start your
app **and its worker** with the further variables it prints (`MATURA_URL`, `MATURA_APP`, `MATURA_CLIENT_ID`,
`MATURA_CLIENT_SECRET`). It answers the bindings calls of the manifest's `valkey` services only (credentials, bindings,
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
  "enforces_membership": true
}
```

- `webhook_path`: where the app receives Matura webhooks. Leave it out to skip seed and event checks.
- `resources`: one entry per kind of tenant-owned record. `create` and `list` are required; `read`, `update` and
  `delete` are optional. Give `update` and `delete` if the app has them: without them nothing shows that one tenant
  cannot change or remove another's records.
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
- `method` defaults to `POST` for create, `GET` for list and read, `PATCH` for update and `DELETE` for delete.
  `permission` is what the endpoint requires; without it the permission check for create, list or read is skipped.

## Reading the report

One line per check: status, group, what was sent and what was expected, and why:

```
PASS  authentication notes list (GET /api/notes) with an expired token → 401: got 401
FAIL  isolation      tenant B's notes list does not contain A's record: got 200, but the response contains tenant A's marker: data leaks across tenants
SKIP  isolation      tenant A's notes list contains A's record: tenant A could not create a record

FAILED: 18 passed, 1 failed, 2 skipped
```

`SKIP` means a check could not run (no webhook path, no permission given, or an earlier step failed); skips alone do
not fail the run. The exit code is 0 when no check failed, 1 when a check failed or the app never answered, and 2 for bad flags or a
bad manifest, or when the test issuer or Valkey cannot be set up. With
`--json` the report is `{"app", "issuer", "audience", "ok", "passed", "failed", "skipped", "checks": [{"id",
"group", "title", "status", "reason"}]}`; check ids such as `auth/notes/expired` or `isolation/notes/list-other` are
stable, so CI can assert on them.
