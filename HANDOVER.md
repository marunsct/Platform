# Handover

*Last updated 2026-12-01. Read this first when starting work on Matura in a new project or session. Update it at the
end of every sprint.*

## 1. What Matura is

An open-source (Apache-2.0), self-hosted **enterprise-readiness layer**: any app adds one SDK and a few self-hosted
services and gets what business buyers demand: Identity (SSO, SCIM, MFA, passkeys on Keycloak), Tenancy (tenants,
workspaces, Postgres row-level security, per-tenant keys), Access (OpenFGA), customer Admin portal, tamper-evident
Audit, Backup with restore tests, Privacy (export, delete, residency), Readiness (SOC 2 / ISO 27001 / ISO 42001 / GDPR /
EU AI Act controls, readiness score, evidence), Entitlements, and Agent identity (MCP authorisation, on-behalf-of
tokens). It never hosts the app. Full definition: [docs/plan/16-product-definition.md](docs/plan/16-product-definition.md).

Owner's vision: building prototypes is easy, selling them to businesses is not. Matura removes the enterprise hurdles
(policies, multi-tenancy, audits, backups) so apps are market-ready, while users keep full control (open source,
self-hosted, open standards, nothing phones home).

## 2. Status

### Now (2026-12-01): the backend review is built

Every item of the [backend review](docs/review/2026-11-29-backend.md) (waves 1 to 3) is built on `launch-readiness`.
Rounds two and three were committed on 2026-12-01. What changed for operators and app developers is in
[CHANGELOG.md](CHANGELOG.md) and [upgrading](docs/guide/upgrade.md) (migrations up to 0099). The third round:

- Lists of `/v1` and snapshots come in pages; a snapshot over 5,000 rows needs `limit`. Update apps' SDKs before
  maturad.
- Problem types are `urn:matura:problem:<name>`; contract §12 says what is frozen at 1.0.
- `maturad migrate --check`, the `schema_compat` table (0097) and `maturad reconcile`.
- Access tokens over 10 minutes or without `iat` are refused; revocations allow 5 s of clock difference; the internal
  token can be changed without an outage.
- Imports and key rewraps as jobs (0098); `matura import` follows them.
- `If-Match` on workspaces, members and app roles; `PATCH` of a tenant changes `status` or `assistant` alone.
- Tenant exports hold more sections; erasure removes SCIM records too (0099).
- Matura's Keycloak image must be rebuilt (event listener, sign-in metrics).

Open:

- `deploy/test-backup.sh` passed on 2026-12-01 (the owner allowed it). It found that GPG run inside a container whose
  process 1 is Postgres restarts the database; the script now refuses that and the guides run it from a container of
  its own. The documented Compose commands themselves and a full restore of an installation are untested.
- The internal-token rotation, `maturad reconcile` against a restored installation, the chart's backup CronJobs and
  an upgrade on a cluster are untested; the documents say so where they describe them.

### Earlier (2026-11-30): portals, role collections, linking, assistant forms

Built on `launch-readiness` (uncommitted when this was written), from the plans
[portals, role collections and linking](docs/review/2026-11-30-portals-roles-linking.md) and
[assistant UX](docs/review/2026-11-30-assistant-ux.md) §12:

- **A portal per organisation** for members at `/portal/o/<name>` with branding (Settings › Portal), where members
  land; an organisation's **own portal** as a Keycloak client `matura-portal-<id>` on the read-only
  [Portal API](docs/spec/04-portal-api.md) with CORS, `@matura/sdk/portal` and `sdk/portal-starter`;
  `MATURA_EXTERNAL_PORTALS`. Guide: [docs/guide/portals.md](docs/guide/portals.md).
- **Access only through roles and role collections** (migrations 0073, 0075): only owners hold an app's owner role
  implicitly; nothing is granted by default; a new organisation follows this from creation; for each existing one a
  one-time change, run by the leader after migration, turns admins' implicit roles into grants and revokes nothing;
  owners review on `/t/<id>/apps?review=defaults`.
  [Upgrade notes](docs/guide/upgrade.md#portals-role-collections-and-linking-migrations-0072-to-0075-0091-and-0092).
- **Sign-in methods** on My account: connect Google or GitHub (`idp_link`), disconnect through maturad (migration
  0074); the realm update adds the link events and the console's home address.
- **Assistant task forms** (migrations 0091, 0092): five server-written forms; submitting makes a card, nothing runs
  until it is confirmed. Recipes and evaluation cases: `docs/assistant/`.
- Open: there is no operator button to turn off one organisation's portal (the admin route exists). The owner's own
  website as `demo`'s portal and the AgentCanvas `matura_tenant` fix (plan §1.4, §1.7) belong to their own
  repositories and are not tracked here. Linking was not tried with real Google or GitHub clients from this
  repository's documents.

### Earlier (2026-11-26)

- An end-to-end review ([doc 22](docs/plan/22-launch-readiness-plan.md)) found that Matura was not ready to launch and
  listed the work to 1.0. It is being done on the branch `launch-readiness`, which also merges the work of 2026-10-18
  and the move to ports 6001 to 6006. `main` does not yet hold it.
- The security and reliability items are built and merged there; release engineering, documents and proof follow.
  Doc 22 §10 has the status and what is left for the owner. What changed for operators and app developers is in
  [CHANGELOG.md](CHANGELOG.md) (1.0, unreleased).
- Operator documents: [upgrading](docs/guide/upgrade.md), [backups](docs/guide/backup.md),
  [key rotation](docs/guide/key-rotation.md), [monitoring and alerts](docs/guide/alerts.md),
  [sizing](docs/guide/sizing.md). Each says what was executed and what is untested.
- Building and testing without a local Go is described in doc 22 §2.4 (use the Go version in `go.mod`).

### History (to 2026-10-18)

- The plan is draft PR [#1](https://github.com/marunsct/Platform/pull/1) (branch `claude/project-thread-wirnvh`):
  `docs/plan/` 00–19, `docs/adr/` 0001–0005, `docs/research/`.
- 2026-10-16: the owner asked for the end-to-end plan, functional and technical specifications, and to start
  development. Branch `claude/project-thread-nhbr1g` (stacked on PR #1) adds `docs/plan/20` (delivery plan, which
  re-orders doc 13 so DevFlow and AgentCanvas sign in early), `docs/spec/01–03`, ADRs 0006 (data placement: shared,
  schema or database, managed by the app or by Matura) and 0007 (shared `matura_*` contract tables), and the first
  code: TS1 and most of TS2.
- **Built (TS1/TS2):** Go module; `maturad` with tenants, workspaces, members (last-owner rule), apps from manifests,
  roles, grants, tenant apps with placement selection (plan-required mode wins); Postgres schema with forced RLS on
  tenant-owned tables (fails closed), version sequence and outbox; dev and OIDC authentication; problem+json;
  If-Match; Compose (Postgres, Keycloak realm, Mailpit, maturad); CI workflow; tests incl. the cross-tenant suite.
- 2026-10-16 (later): the owner asked for role definitions to be managed in Matura and for integration to work from
  any language. ADR 0008 (permission catalogue in the manifest, roles created/edited/deleted in Matura, `perms`
  claim, `matura_app_role` contract table) and ADR 0009 (levels 0–3 over OIDC, JWT, SQL, HTTPS, CloudEvents; SDKs
  optional; conformance kit; sprint TS7e) are written, and role management is built (migration 0002, role API).
- 2026-10-16: PRs #1 and #2 merged into `main`; development continues in a new PR from `claude/project-thread-nhbr1g`.
  It adds operator endpoints for plans and database servers (`/admin/v1/plans`, `/admin/v1/db-servers`, with a
  connection test), envelope-encrypted secrets (`internal/secrets`, AES-256-GCM under `MATURA_KEK`; the admin
  password is never returned, only a fingerprint), and `Idempotency-Key` on every POST (migration 0003).
- 2026-10-17: the owner asked to plan and build the rest of the product and for an app design guide. Added
  `docs/plan/21` (what finished means and the M1 build sequence) and `docs/guide/designing-apps-for-matura.md`.
  Owner decision: **AgentCanvas is the first app (TS9a in M1); DevFlow moves to M2.**
- **Built 2026-10-17:** `/v1/me/tenants`; operator users (search, deactivate, delete with anonymisation); app
  secrets (HTTP Basic for app backends); outbox sequencer (`seq` in commit order), change feed and snapshot per app
  with per-app filtering; webhook endpoints with an in-order, signed relay (one leader, backoff, give-up after 24 h);
  migration 0004; `internal/events` (CloudEvents envelope, `Matura-Signature`).
- **Also built 2026-10-17:** token claims (`POST /internal/v1/token-context`) and the Keycloak mapper
  (`keycloak/extensions`, `make keycloak-ext`); realm client `agentcanvas` with the mapper on the client (not a realm client scope: listing scopes in the import drops Keycloak's built-in `basic`, `profile`, `email`, `web-origins`); Python SDK
  (`sdk/python`, `uv run pytest` there; Postgres too with `MATURA_TEST_DATABASE_URL`); shared test vectors;
  `scripts/e2e_python_sdk.py` (passes against a local maturad).
- **OpenAPI:** `api/openapi.yaml` covers every route; `TestOpenAPIMatchesRoutes` keeps it in step with the router.
- **AgentCanvas on Matura (TS9a), 2026-10-17:** draft marunsct/AgentCanvas#49 (v0.27.0, branch
  `claude/project-thread-nhbr1g`): `AGENTCANVAS_AUTH_MODE=matura`, permissions `canvas.read`/`inbox.review`/
  `workflow.build`/`org.admin` mapped onto its four roles, webhooks at `/v1/matura/events`, change feed, vendored SDK,
  `matura/manifest.json`. Ask the owner before merging it (not covered by AgentCanvas's sprint merge grant).
- **Data placement (TS7b), 2026-10-17:** `internal/placement` provisioner (run by maturad), placement endpoints, migration
  0006; `TestPlatformManagedPlacements` provisions all three modes on the test server and checks tenants cannot
  reach each other's schema or database.
- **Invitations and email (TS6), 2026-10-17:** invitation API and accept page (`internal/api/invitations.go`,
  `accept.html`), default roles on joining (RL-4), email outbox and SMTP mailer (`internal/mail`), migration 0007;
  `TestInvitations`. Temporary-password delivery and bulk CSV were added on 2026-10-18 (§5.1).
- **End to end, 2026-10-17:** `scripts/e2e_invite_signup.mjs` (Playwright) passed against Keycloak 26.4 with the
  extension, maturad (OIDC) and Mailpit: owner invites, invitee signs up on the accept page, verifies email, joins
  with the invited AgentCanvas role, and the AgentCanvas token carries `tid`, `roles`, `perms`.
- **Conformance kit, 2026-10-17:** `matura-conformance` with a sample notes app in its tests (honest passes all 21 checks; each leak fails its check). Not yet checked: feed catch-up, version ordering, `tenant-not-ready`.
- **TypeScript SDK, 2026-10-17:** `sdk/typescript` (`npm test`: 67 tests incl. all vectors on node:sqlite; Postgres
  dialect not yet run against a server). Known gap in both SDKs: placement events set `data_mode` without a version
  check, so a late replay of an older placement could overwrite a newer mode.
- **Conformance on AgentCanvas, 2026-10-17:** 19/19 pass after fixing `role_for` in AgentCanvas#49 (a role skipping a rung no longer maps upward).
- **2026-10-17/18, owner grant:** build the complete product without waiting for permission (merging included);
  **do not touch DevFlow**. Built and merged on `claude/project-thread-nhbr1g`: Go SDK, Helm chart, backups,
  metrics, audit log, operator console backend, portal, data rights, readiness and trust page, MFA and sessions,
  tenant SSO, OpenFGA, SCIM, agent identity (migrations 0008–0015; spec 02 §13–§20). AgentCanvas#50 (workspaces,
  RLS, portal links, audit sink, v0.28.0) merged into AgentCanvas `main`. Full status and gaps: doc 21 §5.
- **End to end, 2026-10-18:** onboarding, identity (sessions, MFA, SSO) and AgentCanvas conformance all pass against a
  real Keycloak. The run found pool starvation (fixed in `store.Open`) and the realm's hard-coded SMTP host (now env).
- **Built 2026-10-18 on `portal-agents-scim-audit` (migrations 0016–0023):** portal pages for agents, directory sync,
  audit log and SSO (source only); SCIM Bulk and per-connection audit; instant token revocation (§21) in API and
  all SDKs; agent consent (§20.5); KEK providers (Vault Transit, AWS KMS, GCP KMS, Azure Key Vault), per-tenant keys,
  BYOK and crypto-shredding (§9); metering, quotas and billing export to Stripe/Lago/OpenMeter (§22); access reviews
  (§18.4); AI oversight records and EU AI Act / ISO 42001 readiness mapping (§20.6); temporary-password and bulk
  invitations (§5.1); `matura import` from Auth0/Clerk/Keycloak (§5.1.1); `:list-users` (who has access);
  `matura-mockidp`; sealed export bundles; whitepaper and questionnaire templates. Full Go suite passes with
  `-race` against PostgreSQL 16; TS SDK 75/75. Doc 21 §5 lists what is left.
- **Left for the owner (cannot be done in the cloud workspace, npm and most networks blocked):** build the portal
  (`cd web/portal && npm ci && npm run typecheck && npm test && npm run build`, commit `internal/portal/dist`); run
  the Python SDK suite (`uv run pytest`); build the Keycloak extension and rerun the e2e scripts against a real
  Keycloak (SSO-only enforcement with break-glass and step-up `acr` need Java work in `keycloak/extensions`); real
  cloud KMS and billing-provider accounts; a Kubernetes install, load tests at doc 17 scale, a DR game day, an
  external pen test, and the 1.0 release. DevFlow (TS7d) only when the owner asks.
- **2026-10-18, account move:** the owner is continuing from another account. What is pending (AgentCanvas#36,
  Dependabot PRs, DevFlow branches), the merge order and next steps: [docs/handover/2026-10-18-account-move.md](docs/handover/2026-10-18-account-move.md).

## 3. Where to read

| Need | Document |
|---|---|
| What and why | 16 product definition, 19 research findings |
| How it performs | 17 performance and concurrency (rule: the app never waits on Matura) |
| How it looks | 18 UI and design system |
| What to build, in order | 20 delivery plan (order), 13 roadmap (sprint contents) (TS1–TS27 to 1.0; TS3 design system first; TS15 agent identity; TS21 performance; TS26 AgentCanvas on Matura) |
| Component choices and licences | 01 landscape, ADRs 0001–0005 |
| Open decisions | 14 risks and decisions |

## 4. Decisions already made by the owner

- 2026-10-11: separate open-source repository (this one), built on existing open source rather than from scratch.
- 2026-10-11: narrower 1.0 focus adopted; later refined to the enterprise-readiness layer; app hosting dropped.
- 2026-10-11: renamed from "Tenantry" to **Matura**. GitHub org `matura-dev` and npm/PyPI `matura` were free on that
  date; trademark (classes 9/42) and domain checks are still open.
- 2026-10-12: Matura moves into its own Claude project, separate from AgentCanvas.

## 5. Rules

- Licence policy: OSI-approved licences only; no BSL, SSPL, ELv2 or other source-available components (Zitadel is AGPL
  since v3, Phase Two Keycloak extensions are ELv2, MinIO community edition is archived, Citus is AGPL so not bundled).
- Keycloak stays unforked; extend through SPIs and keep custom extensions few.
- Never claim Matura makes anyone compliant: it adds controls and evidence; auditors decide.
- Sprints are numbered `TS<n>`. Each ends with tests green, docs updated, a changelog entry, a tagged pre-release and
  this file updated.
- Commits and PRs end with the attribution lines the session provides.

## 6. Relationship to AgentCanvas

AgentCanvas ([marunsct/AgentCanvas](https://github.com/marunsct/AgentCanvas)) is Matura's first app and lives in its own
project. Its side of the plan is in the AgentCanvas repository, not this one: the files
`agent-canvas-spec/18-identity-and-tenancy-plan.md` and `adr/0019-identity-and-tenancy-platform.md` under its `docs`
directory, added by [marunsct/AgentCanvas#36](https://github.com/marunsct/AgentCanvas/pull/36) (a draft on
2026-10-18). AgentCanvas keeps one track of its
own (T5: workspace columns and RLS on its tables); everything else becomes Matura sprint TS26.

## 7. Suggested project instructions for the new Claude project

> This project builds Matura (repository marunsct/Platform), an open-source, self-hosted enterprise-readiness layer
> for any app. Read HANDOVER.md first and keep it updated at the end of every sprint. Follow the plan in docs/plan
> (roadmap: doc 13) and the licence policy (OSI only). Do not implement or merge anything the owner has not approved.
> AgentCanvas (marunsct/AgentCanvas) is the first app and lives in a separate project.

## 8. Known environment quirks (from the AgentCanvas project)

- GitHub Actions had no runners from 2026-10-08; PR checks failed without running. Verify locally.
- The cloud git proxy prints "This repository moved" on push to `marunsct/Platform`; the push still succeeds.
- The cloud git proxy refuses remote branch deletion.
