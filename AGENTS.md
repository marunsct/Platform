# Working on Matura, and with it

For coding agents, and people in a hurry. The rules are [CONTRIBUTING.md](CONTRIBUTING.md)'s; this is where to look.

**What it is.** Matura is a self-hosted enterprise-readiness layer that runs beside an app: Keycloak signs people in,
`maturad` (Go, PostgreSQL) holds organisations, members, roles, consent, audit and data placement, and a portal shows
them. An app joins over OIDC, signed webhooks and SQL, with an SDK or without. Matura never proxies or hosts the app.
"Tenant" in the code and API is "organisation" in the portal and guides.

## Layout

| Path | What |
|---|---|
| `cmd/maturad`, `cmd/matura` | the server; the operator's command line (`app`, `check`, `data`, `doctor`, `login`, `token` …) |
| `cmd/matura-conformance`, `cmd/matura-mockidp` | the kit that tests an app; an identity provider for tests |
| `internal/api`, `internal/store` | HTTP handlers and `Routes()`; every database statement, and `migrations/` |
| `internal/placement`, `internal/datamap` | storage per organisation; counting, exporting and deleting an app's rows |
| `api/openapi.yaml` | the API, by hand; tests hold it to the routes |
| `sdk/python`, `sdk/typescript`, `sdk/go` | three SDKs with the same behaviour (`docs/contract/test-vectors.json`) |
| `web/portal` | the portal's source; its build is committed in `internal/portal/dist` |
| `keycloak`, `deploy` | realm and Java extension; Compose stack, Helm chart, examples |
| `docs/spec` | what is true. `docs/plan`, `docs/review` and `docs/handover` are history: where they differ, the spec wins |

## Run and test

[README.md](README.md#try-it-on-your-machine) starts it, with Docker or without, and says who to sign in as.

```sh
eval "$(scripts/test-postgres.sh)"                      # a throwaway PostgreSQL; without it, database tests skip
go build ./... && go vet ./internal/store/
go test -count=1 -run TestInvitations ./internal/api/   # one package at a time on a small machine
cd web/portal && npm ci && npm run typecheck && npx vitest run src/pages/dev-sign-in.test.tsx
```

`make test` runs all Go tests. SDKs, chart, Keycloak: the table in [CONTRIBUTING.md](CONTRIBUTING.md#set-up). A run that
says `ok` with `MATURA_TEST_DATABASE_URL` unset has tested little: look for `SKIP` with `-v`.

## Rules that bite

- **Migrations** (`internal/store/migrations`) take the next number, are one transaction, and are never edited once
  released. No scan or rewrite of a filled table under a lock that blocks writes; a constraint is added `NOT VALID` and
  validated in a file of its own (`NNNN_name_validate.sql`). List each file in `additiveMigrations`
  (`internal/store/schemacompat_test.go`) and give it a section in `docs/guide/upgrade.md`.
- **Routes and `api/openapi.yaml` change together** (`TestOpenAPIMatchesRoutes`).
- **Every handler under `/v1/tenants/{tid}` calls `tenantAccess`.** It decides who may read or manage, and answers 404 to
  strangers. Tables with a tenant's rows have forced row-level security; do not go round it with operator scope.
- **A secret is shown once**, and its response field carries `x-matura-secret: true`, which keeps it from the assistant.
  Never log one.
- **`internal/portal/dist` comes from `make portal` only**, with the Node release of `.node-version`. Never edit it.
- A new setting goes into `internal/config` and the settings table of `docs/spec/02-technical-specification.md`.
- What an operator or app developer notices gets a line in `CHANGELOG.md`. New source files start with the SPDX line.
- After changing `docs/guide/README.md`, run `scripts/llms-txt.sh`.
- Dependencies need an OSI-approved licence ([ADR 0002](docs/adr/0002-licence-policy.md)). The repository is public: report a
  vulnerability as [SECURITY.md](SECURITY.md) says, never in an issue, commit or pull request.

## Integrate an app

Read [the contract](docs/spec/03-app-integration-contract.md), then [the design guide](docs/guide/designing-apps-for-matura.md);
[the developer guide](docs/user-guide/developers.md) has a small app that runs. The packages are not published yet:
install the SDK from `sdk/`.

**Level 1, sign-in** (users, organisation and permissions on every request):

1. Write the manifest, `matura.yaml`: `slug`, `auth.redirect_uris`, `permissions`, `roles`, `default_role`, `owner_role`,
   `tenancy` (schema `Manifest` in `api/openapi.yaml`).
2. Register it, as an operator:

   ```sh
   go build -o bin/ ./cmd/matura ./cmd/matura-conformance
   export MATURA_URL=http://localhost:6001
   bin/matura login                                # real sign-in, in the browser. Development mode: export MATURA_DEV_USER=<a UUID>
   bin/matura doctor                               # address, clocks, sign-in, role, versions, each with its fix (--json for programs)
   bin/matura app apply --dry-run matura.yaml      # what would change
   bin/matura app apply matura.yaml                # secrets are printed once; in a pipeline use --secrets-file
   ```

3. Sign people in with authorisation code and PKCE. On every request check the access token: signature, `iss`, `aud` (your
   client id), `exp`, and that it is an access token (§2.1). The person is `sub`, the organisation `tid`.
4. Check a permission from `perms`, never a role's name.

**Level 2, directory** (names and members of people who are not signed in, and removals):

5. Create the contract tables: `docs/contract/sql/`, or the SDK.
6. Name `events.webhook_url` in the manifest and apply. Verify `Matura-Signature` on the raw body, record the event id,
   apply by `version`, answer 2xx, also to types you do not know.
7. Read the change feed at start-up and hourly. Poll the revocations.

**Prove it**, against a development database:

```sh
bin/matura-conformance --app http://localhost:8000 --manifest matura.yaml --webhook-secret "$MATURA_WEBHOOK_SECRET"
```

It prints the issuer, audience and secret to start the app with, and exits with an error when a check fails.

## Five mistakes to avoid

1. **One database role in shared mode.** Row-level security does not bind the role that owns the contract tables, nor
   a superuser. Use an owner role and a runtime role, and check at start-up: Python `check_runtime_role`, TypeScript `checkRuntimeRole`, Go `maturapg.CheckRuntimeRole`.
2. **An empty webhook secret.** Refuse to start without `MATURA_WEBHOOK_SECRET`; a signature made with an empty key proves
   nothing.
3. **Ignoring `perms_ref`.** A token of a person with more than 40 permissions carries it instead of `perms`. Read them
   from `matura_app_role` (the SDKs' `RolePermissions`); do not read "no `perms`" as "everything" or as "nothing".
4. **Trusting `tid` without membership.** Take the organisation from the token, never from a header or address, and
   remember that a removed member's token lives for minutes: check `matura_membership` or poll the revocations.
5. **Printing secrets in CI.** `matura app apply --secrets-file PATH` writes them to a file only you can read. Give each job
   an operator token of its own (`matura token create`), not a person's.
