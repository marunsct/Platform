# Working on Matura

For coding agents, and people in a hurry. The rules are [CONTRIBUTING.md](CONTRIBUTING.md)'s; this is where to look. To add
Matura to an app of your own, go to [docs/integrate](docs/integrate/README.md).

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
| `docs/integrate` | adding Matura to an app, one file per stack; `check.sh` there follows them and proves the result |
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
- After changing `docs/guide/README.md` or a title in `docs/integrate`, run `scripts/llms-txt.sh`. After changing a sign-in kit or
  a file of `docs/integrate`, run `docs/integrate/check.sh`: people copy that code.
- Dependencies need an OSI-approved licence ([ADR 0002](docs/adr/0002-licence-policy.md)). The repository is public: report a
  vulnerability as [SECURITY.md](SECURITY.md) says, never in an issue, commit or pull request.

## Integrate an app

One file for each stack has the manifest, the settings, the code and the command that proves sign-in works:
[FastAPI](docs/integrate/fastapi.md), [Next.js](docs/integrate/nextjs.md), [Express](docs/integrate/express.md),
[Go](docs/integrate/go.md). [docs/integrate](docs/integrate/README.md) has the rest: other languages, what comes after
sign-in, and five mistakes to avoid. [The contract](docs/spec/03-app-integration-contract.md) wins where they differ.
