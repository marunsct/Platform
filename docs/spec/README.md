# Matura specifications

*Proposed 2026-10-16, for milestones M0–M2 of the [delivery plan](../plan/20-end-to-end-delivery-plan.md).*

| # | Document | For |
|---|---|---|
| 01 | [Functional specification](01-functional-specification.md) | what Matura does for end users, tenant admins, operators and apps, with requirement ids and acceptance criteria |
| 02 | [Technical specification](02-technical-specification.md) | components, control-plane schema, API, tokens, data placement in three modes, outbox and change feed, security, tests |
| 03 | [App integration contract](03-app-integration-contract.md) | how user information reaches an app: token claims, the `matura_*` tables every app keeps, events, change feed, SDK |
| 04 | [Portal API](04-portal-api.md) | what a portal, Matura's or an organisation's own, reads about an organisation and the apps a member may open: routes, tokens, errors, CORS |
