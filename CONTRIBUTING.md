# Contributing

Issues and pull requests are welcome. All contributions are under Apache-2.0 and need a DCO sign-off
(`git commit -s`). Propose a big change in an issue first; a decision that shapes the design is recorded in
[docs/adr/](docs/adr/README.md). Dependencies must follow the [licence policy](docs/adr/0002-licence-policy.md).
Report security problems privately ([SECURITY.md](SECURITY.md)).

[AGENTS.md](AGENTS.md) is the short version, for coding agents and for a first look: the layout, how to test on a small
machine and the rules that are easy to miss.

## Set up

You need the Go version in `go.mod`, PostgreSQL 16 for the tests, and Docker for the Compose stack. The portal and the
TypeScript SDK need Node.js and npm, the Python SDK needs `uv`, the Keycloak extension Java 21 and Maven.

| Part | Test |
|---|---|
| Control plane | `make test` (starts a throwaway local Postgres, and stops if there is no PostgreSQL on the machine), or set `MATURA_TEST_DATABASE_URL` to a superuser URL and run `go test -race ./...` |
| Go SDK (its own module) | `cd sdk/go && go test -race ./...` |
| Python SDK | `cd sdk/python && uv run pytest` (Postgres tests need `MATURA_TEST_DATABASE_URL`) |
| TypeScript SDK | `cd sdk/typescript && npm ci && npm test` |
| React package | `cd sdk/react && npm ci && npm test` |
| SDK packages | `sdk/check-packages.sh` |
| Portal | `make portal-test`; `make portal` rebuilds `internal/portal/dist` |
| Keycloak extension | `make keycloak-ext` |
| Documentation, or a setting | `make docs-check` (a few seconds, no database) |
| Deployment files | `deploy/test.sh`, `deploy/helm/matura/ci/test-alerts.sh`, `deploy/test-backup.sh`; the chart on a kind cluster: `scripts/ci/chart-cluster.sh` |

## Before you open a pull request

- `gofmt -l .` prints nothing, `go vet ./...` and the tests of what you touched pass.
- A behaviour change updates the [technical specification](docs/spec/02-technical-specification.md), the guide in
  `docs/guide/` and [api/openapi.yaml](api/openapi.yaml) (`TestOpenAPIMatchesRoutes` checks the routes). A new
  setting also goes into `internal/config`, the specification's settings table and, where it matters, `matura check`.
- A fix for a security or data defect comes with a test that fails without it.
- A portal change commits the rebuilt `internal/portal/dist`.
- A new or renamed metric or alert updates `docs/guide/alerts.md` and the dashboard.
- Add a line to [CHANGELOG.md](CHANGELOG.md) for anything an operator or app developer notices.
- A new source file starts with `SPDX-License-Identifier: Apache-2.0` in a comment. `python3 scripts/spdx.py` adds
  missing ones and `python3 scripts/spdx.py --check` fails when one is missing.

## The hash of a data map

An operator's approval, the evidence of a deletion that goes on over several turns, an isolation check and
`matura data agent` name a data map by its hash (`internal/datamap/hash.go`), and compare it with one that another
release may have computed. The hash is taken over the map as JSON, so a new field of the map without `omitempty`, a
renamed key or a changed default changes it for maps already approved. `TestHashGolden` fails when that happens. Give a
new field `omitempty` and leave it empty when it is not used. If the hash has to change, every one of those comparisons
must also accept the earlier form, agents of the previous release included, before the golden value is updated.

## Database migrations

Migrations (`internal/store/migrations`) run from `maturad migrate`, or when `maturad` starts with the owner's URL,
while older replicas are still serving. Each file is one transaction, and the files run in name order. A released
migration is never edited. Review each new one against this list:

- [ ] No statement scans or rewrites a table that already holds data while holding a lock that blocks writes.
- [ ] A `CHECK` or foreign-key constraint on an existing table is added `NOT VALID`, and `VALIDATE CONSTRAINT` is in
      a later file of its own (for example `0016_directory_actor.sql` and `0016_directory_actor_validate.sql`). In the
      same file the exclusive lock would last for the whole scan. `TestMigrationsAddConstraintsWithoutScanning`
      checks this.
- [ ] An index on a large existing table does not block writes for long. `CREATE INDEX CONCURRENTLY` cannot run in a
      transaction, so it cannot go in a migration file; discuss such an index in the pull request.
- [ ] Backfills of large tables are not done in the migration; a table that is new in the same release is fine.
- [ ] Row-level security is forced on tenant-owned tables. It applies to the owner too, so a migration that reads or
      changes rows sets `matura.scope` to `operator` first.
- [ ] The previous release's `maturad` still works against the new schema (columns it does not know have defaults). If
      it cannot, the file carries the line `-- matura:breaks-older-binaries` in its leading comment, which stops older
      versions from serving the database ([upgrading](docs/guide/upgrade.md#which-versions-can-serve-a-database)), and
      the changelog says that the upgrade needs an outage. Otherwise the file is added to `additiveMigrations` in
      `internal/store/schemacompat_test.go`; the tests fail for a file in neither.
