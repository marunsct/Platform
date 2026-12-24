# Matura plan

**Start with [16 — Product definition](16-product-definition.md).** Current status and open work:
[doc 22 §10](22-launch-readiness-plan.md#10-status). What is built is described by the
[specification](../spec/README.md) and the [guides](../guide/README.md), not here.

State: *historical* documents are the design of October 2026 and are not kept current; *built* ones record how a part
was planned and decided; *current* ones are kept up to date.

| # | Document | What it covers | State |
|---|---|---|---|
| 00 | [Overview and decision](00-overview.md) | The short answer: what exists in open source, what we adopt, what we build, and why | historical |
| 01 | [Open-source landscape](01-landscape.md) | Every candidate project per area, with licence, fit and verdict | historical |
| 02 | [Architecture](02-architecture.md) | Components, data model, APIs, events, deployment shapes | historical |
| 03 | [Identity and access](03-identity-and-access.md) | Sign-up, sign-in, onboarding by email, social login, MFA, sessions, SSO, SCIM, roles, fine-grained permissions, API keys | historical |
| 04 | [Multi-tenancy and isolation](04-multi-tenancy-and-isolation.md) | Tenant model, isolation tiers, database row-level security, Kubernetes tenancy, keys per tenant, data residency | historical |
| 05 | [Consoles](05-consoles.md) | Tenant admin console, platform admin console, user account portal, developer portal | historical |
| 06 | [Integrating apps](06-app-hosting.md) | The app manifest and how an app plugs in (hosting dropped, see doc 16) | historical |
| 07 | [Security and compliance](07-security-and-compliance.md) | Threat model, controls, encryption, secrets, supply chain, audit, SOC 2 / ISO 27001 / GDPR / HIPAA readiness | historical |
| 08 | [Scale, availability, backup and disaster recovery](08-scale-ha-dr.md) | Hyperscaling, high availability, multi-region, backups, restore drills, RPO/RTO | historical |
| 09 | [Observability and operations](09-observability-and-operations.md) | Metrics, logs, traces, SLOs, alerting, upgrades, runbooks, status page | historical |
| 10 | [Billing, metering and entitlements](10-billing-and-entitlements.md) | Plans, quotas, usage metering, invoices | historical |
| 11 | [Developer experience](11-developer-experience.md) | SDKs, CLI, APIs, webhooks, OpenTofu provider, local development | historical |
| 12 | [Running the open-source project](12-open-source-project.md) | Licence policy, governance, releases, security disclosure, community | historical |
| 13 | [Roadmap](13-roadmap.md) | Phases and sprints with exit criteria; moving AgentCanvas onto Matura | historical |
| 14 | [Risks and open decisions](14-risks-and-decisions.md) | What could go wrong and what the owner decides | historical |
| 15 | [Market and positioning](15-market-and-positioning.md) | Is this a real gap? Competitors, where we stand out, and the narrower 1.0 focus | historical |
| 16 | [Product definition](16-product-definition.md) | **Start here.** The vision, the nine modules, the Readiness module, competitors, what AgentCanvas needs | current |
| 17 | [Performance and concurrency](17-performance-and-concurrency.md) | The app never waits on Matura; caching, fairness, Postgres, audit at 50k events/s, SLO table | historical |
| 18 | [UI and design system](18-ui-and-design-system.md) | Stack, white-label theming, motion, embeddable widgets, passkey-first sign-in, budgets and gates | partly replaced |
| 19 | [Research findings and plan changes](19-research-findings.md) | What deep research found (market, buyers, AI rules, agent auth) and the 14 changes adopted | historical |
| 20 | [End-to-end delivery plan](20-end-to-end-delivery-plan.md) | Milestones M0–M6; identity and tenancy pulled forward so DevFlow and AgentCanvas sign in early; data placement and the app contract | historical |
| 21 | [Build plan to finish the product](21-build-plan.md) | What "finished" means (1.0), the M1 build sequence slice by slice, and what follows | historical |
| 22 | [Launch-readiness review and improvement plan](22-launch-readiness-plan.md) | The 2026-11-26 end-to-end review: 62 work items in order (security, reliability, SDKs, portal, release), what is sound, and the owner's decisions | current (§10) |
| 23 | [Admin console](23-admin-console.md) | The operator area and the missing tenant administration pages: what exists, build plan, decisions | built |
| 24 | [Data service tenancy](24-data-service-tenancy.md) | Apps link to PostgreSQL, Valkey and Celery through Matura with shared or dedicated tenancy: build plan, decisions | built |
| 25 | [Choosing an organisation](25-organisation-selection.md) | People in several organisations pick one after sign-in, in the portal and in apps: build plan, decisions | built |

Specifications: [`../spec/`](../spec/README.md). Decisions: [`../adr/`](../adr/README.md). Guides for app developers: [`../guide/`](../guide/README.md). Research with sources: [`../research/`](../research/README.md).
