# Handover

*Last updated 2026-12-24. Read this first when starting work on Matura in a new project or session, then
[AGENTS.md](AGENTS.md) for the layout, the tests and the rules. Update it at the end of every sprint.*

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

Version 1.0 is not released: no image, chart or SDK package is published, and `CHANGELOG.md` keeps the notes under
"1.0.0 (unreleased)". What an upgrade from earlier code needs is in [upgrading](docs/guide/upgrade.md).

### What is built

- **Identity.** Keycloak 26.8 with Matura's extension and sign-in theme: password, passkeys, Google and GitHub, second
  factors with recovery codes, single sign-on per organisation (OIDC, SAML) with verified domains, SCIM 2.0, the
  organisation chooser. Operators need a second factor.
- **Tenancy and access.** Organisations, workspaces, members, invitations, sign-up links, import from Auth0, Clerk and
  Keycloak. Access to an app only through roles and role collections; OpenFGA for permissions on single records
  (optional); access reviews; consent per app for agents; revocation of tokens before they expire.
- **Apps.** A manifest, applied in the portal or with `matura app apply`; signed webhooks, a change feed and snapshots;
  storage per organisation (shared tables, schema or database, on PostgreSQL and Valkey); a data map, by which rows are
  counted, exported, deleted and erased; isolation levels from dated evidence; SDKs for Python, TypeScript and Go; the
  contract SQL and the conformance kit for any other language.
- **Portals.** The admin portal and the operator area at `/portal/`, a portal per organisation at `/portal/o/<name>`,
  and the [Portal API](docs/spec/04-portal-api.md) for an organisation's own. An in-product assistant, off by default.
- **Evidence.** A tamper-evident audit log per organisation, streamed to a SIEM; readiness controls, trust page, policy
  templates and OSCAL; usage metering and export to Stripe, Lago or OpenMeter; keys per organisation under a key service.
- **Operations.** Helm chart, backups with restore tests, metrics, alerts and runbooks; `matura login`, `doctor`,
  `check` and `token`; signed releases by tag. Migrations run to `0116_usage_billed.sql`;
  `maturad migrate --check` says beforehand whether the versions now serving can stay.

### What proves it

CI runs the Go, portal, SDK and Java tests, the chart and Compose checks, backup and restore, the vulnerability scans and
the live Keycloak tests (`.github/workflows/ci.yml`). `scripts/e2e.sh` runs the whole product on the Compose stack
([end-to-end tests](docs/guide/end-to-end-tests.md)). Each operator guide says what was run and what is untested.

### What is open

- **Not done yet:** an installation or upgrade on a real cluster, a full restore of an installation, load tests, a
  penetration test, and runs against live cloud key services, billing providers and Google or GitHub clients.
- **Not built:** the gateway (integration level 0, [ADR 0013](docs/adr/0013-matura-gateway.md)) and what each guide lists
  under "Not built yet".
- **The owner's:** a security contact and support period (`SECURITY.md`), the trademark and domain checks (§4), the
  accounts and environments that the first item needs, and the first release ([how](docs/guide/releasing.md)).

How the product got here, sprint by sprint: the changelog, [docs/plan](docs/plan/README.md),
[docs/review](docs/review) and the [handover of 2026-10-18](docs/handover/2026-10-18-account-move.md).

## 3. Where to read

| Need | Document |
|---|---|
| What is true now | [docs/spec](docs/spec/README.md), then the [guides](docs/guide/README.md); the numbered documents below are plans |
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
- 2026-10-17: AgentCanvas is the first app on Matura. DevFlow waits until the owner asks for it.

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
