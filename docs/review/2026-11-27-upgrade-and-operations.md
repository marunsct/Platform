# Review: upgrade, deployment, reliability and release (2026-11-27)

Candidate: `launch-readiness` at 3c4fa36, against `main` at bc5770e. Review only: nothing in the repository was changed
except this file.

Counts: 1 high (blocks 1.0), 2 medium, 3 low. Items already open in `docs/plan/22` section 10 and the later plans'
status notes are not repeated.

## Findings

### 1. HIGH, blocks 1.0. On the Helm chart, maturad calls Keycloak's admin API at the public hostname, which the chart's own ingress does not route

**What happens.** The chart gives maturad `MATURA_ISSUER` (the public `https://<keycloak.hostname>/realms/matura`) and an
in-cluster `MATURA_JWKS_URL`, but never `MATURA_KEYCLOAK_URL`. maturad then takes the admin API's address from the
issuer, so every call it makes to Keycloak (sessions, second factors, SSO connections, agents, app clients,
temporary-password invitations, account erasure) leaves the cluster for `https://<keycloak.hostname>`. The chart's
ingress publishes only `/realms` and `/resources` on that host. The token request (`/realms/...`) can pass; the admin
API (`/admin/realms/matura/...`) has no route. `docs/guide/kubernetes.md` says the narrow ingress is intended
("the chart's ingress publishes only `/realms` and `/resources`") and never mentions `MATURA_KEYCLOAK_URL`. Compose
sets it, which is why the end-to-end suite does not see this.

**Scenario.** A production install following the guide with `ingress.enabled=true`: sign-in works, but "my sessions",
MFA status and reset, creating an SSO connection, creating an agent, and `matura app apply` creating the app's client
all fail. Without the chart's ingress it depends on whether pods can resolve and reach the public hostname and trust
its certificate, and the `matura-admin` client secret travels through the public gateway either way.

**Where.** `deploy/helm/matura/templates/maturad.yaml:44-46` (no `MATURA_KEYCLOAK_URL`);
`cmd/maturad/main.go:217-223`; `internal/keycloak/client.go:120-123,182`;
`deploy/helm/matura/templates/ingress.yaml:26-33`; `deploy/compose/compose.yaml:126` (set there).

**Proof: CONFIRMED up to the request, last hop PLAUSIBLE.** Chart installed on a kind cluster (Kubernetes 1.35) with
the candidate's images. The maturad Deployment's environment had `MATURA_ISSUER` and `MATURA_JWKS_URL` and no
`MATURA_KEYCLOAK_URL`. With a valid user token, `GET /v1/me` answered 200 and `GET /v1/me/sessions` answered 503;
maturad logged `Post "https://login.example.test/realms/matura/protocol/openid-connect/token": dial tcp: lookup
login.example.test ... no such host`. From a pod, the same `matura-admin` secret against
`http://matura-keycloak:6002` got a token and `GET /admin/realms/matura/users` answered 200, so the in-cluster address
works. I did not get to see the 404 from a real ingress: installing ingress-nginx in the test cluster was refused by a
permission check, and I stopped there.

**Fix (small).** In `maturad.yaml`, when `keycloak.enabled`, set
`MATURA_KEYCLOAK_URL: http://<fullname>-keycloak:6002`, as is already done for the JWKS URL. Add a value for drop-in
mode, document it, and add a `deploy/test.sh` assertion. Then run one Keycloak-backed call on a cluster.

### 2. MEDIUM, does not block. Every existing placement's password falls due at the same instant 30 days after the upgrade, and new placements wait behind the whole backlog

**What happens.** Migration 0042 gives every existing row `password_changed_at = now()`. Rotation is on by default
(720 h), so 30 days after the upgrade every schema-mode and database-mode binding is due in the same second, and they
stay in step every 30 days after. The provisioner is one serial loop that takes role jobs first, then password jobs,
then placement jobs, 100 per round with 2 s between rounds. While password jobs are due, no storage is provisioned or
dropped.

**Scenario.** An installation with 20,000 tenant schemas: 30 days after upgrading, a new customer enables an app and
its placement stays `requested` until 20,000 passwords have been changed one at a time, each with its own connection
to the database server. If one registered server is down, each of its bindings costs up to the 15 s connect timeout
per attempt before backing off, and tenants on healthy servers wait behind them.

**Where.** `internal/store/migrations/0042_password_rotation.sql:10-13`;
`internal/placement/provisioner.go:88-118`; `internal/store/passwords.go:64-98`; `internal/config/config.go:215`.

**Proof: CONFIRMED at small scale.** On the database upgraded from main, with 205 real schema placements: a new
placement was provisioned 0.6 s after it was requested; after setting the 205 passwords due (as day 30 would), the
next new placement stayed `requested` until all 205 had been rotated (8.3 s, about 37 rotations a second against a
local server). The down-server case is from reading the timeouts, not run.

**Fix (small).** Spread the next change over the period (a per-row offset when the migration or the first rotation
sets `password_changed_at`), and give each round a share for each kind of job instead of strict priority. The hourly
drift check has the same shared instant (`0048`) but runs last, so it delays nothing.

### 3. MEDIUM, does not block. `trustedCA` is not given to the migration Job

**What happens.** `trustedCA.existingSecret` is described as trusted "for every TLS connection maturad makes". The
serving pods get the mount and `SSL_CERT_DIR`; the pre-install and pre-upgrade Job gets neither.

**Scenario.** The control-plane Postgres has a certificate from a private authority (CloudNativePG's default) and the
URLs use `sslmode=verify-full`. The serving pods would connect, but `helm install` fails in the migration Job with an
unknown-authority error, and there is no other chart value to give the Job a CA file.

**Where.** `deploy/helm/matura/templates/migrate.yaml:44-58` against `templates/maturad.yaml:135-143,158-162`.

**Proof: CONFIRMED by rendering, effect PLAUSIBLE.** `helm template ... --set trustedCA.existingSecret=my-ca` shows
`SSL_CERT_DIR` and the `trusted-ca` volume on the Deployment only. The TLS failure itself was not run.

**Fix (small).** Mount the same Secret and set `SSL_CERT_DIR` in the Job; assert it in `deploy/test.sh`.

### 4. LOW. CHANGELOG "Upgrading" and the upgrade guide's test record stop at migration 0029

The candidate has migrations up to 0053. CHANGELOG.md:60-63 lists "0016 to 0023 and 0026 to 0029";
`docs/guide/upgrade.md:9` says the tested upgrade went "to 1.0 (up to 0029)". 0033/0034, 0046 to 0048, 0050 to 0052
are described elsewhere; 0031, 0032, 0035 to 0039, 0042 and 0053 are named nowhere as migrations. An operator reading
the list cannot tell what will run. CONFIRMED by reading. Fix: one line listing 0016 to 0053 and what needs attention,
and a new dated row for the upgrade actually exercised (this review ran main to 0053). Small.

### 5. LOW. The role check scans every binding every two seconds

`NextRoleJob` (`internal/store/placementroles.go:44-56`) joins all bindings to their tenants and plans on each
provisioner round and has no index to use. CONFIRMED: 80 to 135 ms per call at 90,000 bindings (EXPLAIN shows a
sequential scan with 90,004 tenant lookups), every 2 s, for ever. Harmless at hundreds of tenants; a steady load that
grows with the tenant count. Fix: a flag or partial index for "role change pending", set when a tenant's status or
limits change. Medium size.

### 6. LOW, older than this branch. Outbox pruning walks the whole retained feed once an hour, on the relay's own loop

`PruneOutbox` (`internal/store/sync.go:137`) finds the newest row older than 30 days by walking the `seq` index
backwards and filtering on `created_at`, which is not indexed. CONFIRMED: 13 to 17 s on 3,000,000 rows, during which
the relay delivers nothing. The query is the same on main. Fix: an index on `created_at`, or scan forward from the
oldest row. Small.

## Checked and found sound

- **Schema upgrade on real data.** main's build on a fresh database, populated through its API (three apps, two
  tenants, six placements provisioned in shared, schema and database mode on a registered server, webhooks, audit
  sinks, SCIM tokens, invitations, exports, idempotency keys), then `maturad migrate` from the candidate: 44 files
  applied, the candidate served, every secret sealed by main opened (`/admin/v1/keys`: 14 items, none unopenable),
  both audit chains verified, placement credentials unchanged, an old `Idempotency-Key` answered 409 as documented,
  `operator_second_factor` defaulted to `off`.
- **Scale.** The same on a 7 GB copy (5M audit events, 2M idempotency keys, 500,000 sent emails, 3M outbox rows,
  90,000 placements): 36 s in all, 28 s in 0026, 4 s in 0027, under 2 s for each constraint validation and for 0046.
  The NOT VALID then VALIDATE pattern is used wherever a constraint changes.
- **Row-level security of new tables.** Every new tenant-owned table has it enabled and forced. Those without
  (`app_client`, `billing_export`, `installation_default`) are installation-wide by design; left to the isolation
  review.
- **Keycloak realm upgrade.** A realm imported by main on Keycloak 26.4.7 with users, a scripts client and an agent,
  then the candidate's 26.8.2 image on the same database: before the manual steps maturad's calls fail with 401 as
  the guide says; the guide's commands (`kc-admin-api` scope, allowed mapper type, chooser registration) run as
  written and fix them; browser and password sign-in still work on the old flows; agents made by main keep working;
  app clients are created. A diff against a freshly imported realm showed no other difference that matters apart
  from the flows (known open item).
- **Backup and restore.** `scripts/backup.sh` backup, restore-test and a full restore as the owner of the upgraded
  database, then migrate and start: chains verified and secrets opened. The owner cannot dump, as the guide says.
- **Leader election.** Two replicas: killing the leader's lock connections moved all loops to the other replica
  within 12 s; after a Postgres stop and start both replicas answered ready again and each loop had one leader.
  Readiness is 503 and liveness 204 while Postgres is down. maturad started before Keycloak recovers its signing keys.
- **Helm chart on a cluster** (kind, 1.35; partly closes "no cluster run yet"): install with the migration hook, two
  Keycloak replicas forming one cluster with one realm import, network policy enforced (metrics port refused from
  outside `monitoring`), a rolling upgrade under load (32,848 requests, none failed), a failing migration Job stops
  `helm upgrade` and leaves the old pods serving, and the next upgrade recovers.
- **CI and release workflows.** All 12 pinned action SHAs match their version tags on GitHub (anonymous
  `git ls-remote`). `scripts/release/test.sh` passes. `ci.yml` is callable from `release.yml` with the permissions it
  needs. Pool sizing by CPU count is documented in `docs/guide/sizing.md`.
- main's chart could not have run on Kubernetes (`runAsNonRoot` with a non-numeric image user), so there is no Helm
  upgrade path from main to break.

## Not looked at

- The 404 from a real ingress in finding 1 (blocked, see there); ingress, TLS, autoscaling and OpenFGA in the chart.
- The workflows running on GitHub; multi-arch image builds; cosign signing; `deploy/test.sh --live`, `deploy/test-backup.sh`.
- Old replicas of main running against the new schema: the guide requires an outage, and I did not test otherwise.
- Hand-recreating the sign-in flows in an existing realm and `require_operator_second_factor.py --apply` (it stops
  until the flows are current, as designed).
- Valkey failure and Celery paths, key-service outages, billing export, SMTP outage, OpenFGA.
- Compose upgrade from main with its volumes; the Go test suites; the portal; the SDKs.
- A `kindest/node` image was already on the machine and is left; the helper's Postgres container
  `matura-dev-pg-review-operations` is left empty. Everything else I created is removed.

## Before a 1.0 tag

1. Fix finding 1 and prove one Keycloak-backed call on a cluster with the ingress on.
2. Fix finding 3 or document that a privately signed control-plane database is not supported by the chart.
3. Bring CHANGELOG "Upgrading" and the upgrade guide's test table up to 0053 (finding 4); decide on finding 2 or
   document the day-30 behaviour.
4. Set `version` and `appVersion` in `Chart.yaml` to 1.0.0 and date the changelog section (the release check requires
   it); decide the versions of the TypeScript and Python SDKs, still 0.1.0 and not published by the workflow.
5. Run CI and a release-candidate tag on GitHub once: neither workflow has ever run there (known, C2).
