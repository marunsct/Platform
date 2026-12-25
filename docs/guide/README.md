# Matura guides

Adding Matura to an app? Start with the file for your stack in [docs/integrate](../integrate/README.md).

| Guide | For |
|---|---|
| [Designing an app for Matura](designing-apps-for-matura.md) | developers building a new app on Matura or moving an existing one: what lives where, permissions, tenant-safe data models, storage modes, sync, UI, testing and a ship checklist |
| [One small server](single-server.md) | operators running Matura on one machine with Docker Compose: certificates, backups, upgrades and going back |
| [Kubernetes](kubernetes.md) | operators installing Matura with the Helm chart, including drop-in mode with an existing Keycloak |
| [Releases](releasing.md) | maintainers publishing a release; operators checking the signatures of what they deploy |
| [Upgrading and rolling back](upgrade.md) | operators changing versions |
| [Backups](backup.md) | operators backing up, test-restoring and restoring Matura's databases |
| [Key rotation](key-rotation.md) | operators rotating the key-encryption key, tenant keys and other secrets |
| [Monitoring and alert runbooks](alerts.md) | operators collecting metrics and answering each alert |
| [Sizing](sizing.md) | operators planning resources: defaults, built-in limits and what is unmeasured |
| [Enterprise SSO](sso.md) | tenant admins connecting an OIDC or SAML identity provider (domain verification, setup, sign-in rules) and developers adding home-realm discovery; sessions and MFA reset |
| [SCIM provisioning](scim.md) | tenant admins letting Okta, Microsoft Entra ID or another SCIM client create, update, deactivate and remove people and groups, and mapping groups to app roles |
| [Agents and service accounts](agents.md) | tenant admins creating service accounts and AI agents; developers getting agent and delegated (on-behalf-of) tokens, checking them in an app, and exposing an MCP server with Keycloak as its authorisation server |
| [Outside MCP clients](mcp-clients.md) | operators and owners letting members connect AI assistants to apps; members connecting one |
| [API keys](api-keys.md) | people and admins making keys for scripts; developers taking them in an app; owners forbidding or shortening them |
| [Metering, quotas and billing](billing.md) | operators putting meters in plans and sending usage to Stripe, Lago or OpenMeter; developers consuming quota and reporting usage |
| [Moving from Auth0, Clerk or Keycloak](migrating.md) | operators importing people, organisations and roles with `matura import` |
| [The in-product assistant](assistant.md) | operators choosing the assistant's model (Anthropic, OpenAI or a local one such as Ollama), what it sends where, its limits, turning it off, and its fake model for tests |
| [Customer portal](portal.md) | anyone running, using or developing the customer admin portal served at `/portal/` |
| [Organisation portals](portals.md) | owners and admins branding the portal where their members open apps (`/portal/o/<name>`); developers building an organisation's own portal on the [Portal API](../spec/04-portal-api.md) with `@matura/sdk/portal` or the starter |
| [End-to-end tests](end-to-end-tests.md) | contributors running the whole product (portal browser tests, scripts, conformance) with one command |
| [Readiness](readiness.md) | operators checking which security controls are in place (`matura check`), recording evidence, exporting OSCAL, turning on the trust page and filling the policy templates |
| [App data map](data-map.md) | developers declaring which tables hold an organisation's rows (the manifest's `data` block); operators checking with `matura data` that a deleted organisation's rows are gone, and making the read-only login for it |
| [Deleting with the agent](data-agent.md) | developers and operators of an app that keeps folders on disk or will not give Matura a database login: `matura data agent` beside the app deletes a deleted organisation's folders and rows by the approved map and confirms it (`delete.by: agent`) |
| [Isolation levels](isolation-levels.md) | operators and developers: what Matura tells customers about how each app keeps organisations apart, how the level is worked out from dated evidence, and how it falls back |
| [Integration profiles](integration-profiles.md) | developers and operators: the `integration` block of the manifest (oidc, directory, placement), what each guarantees and asks of the app, the webhook address in the manifest and its secret |
| [Conformance kit](conformance.md) | anyone checking that an app, in any language, refuses bad tokens and missing permissions, keeps tenants apart and verifies signed events |

SDKs ([what each has](designing-apps-for-matura.md#what-each-sdk-has)):

| Language | Package | Guide |
|---|---|---|
| Python (FastAPI) | `matura` | [sdk/python](../../sdk/python/README.md) |
| TypeScript (Node.js 20+) | `@matura/sdk` | [sdk/typescript](../../sdk/typescript/README.md) |
| Go 1.26+ (net/http; PostgreSQL parts with pgx v5, optional) | `github.com/marunsct/Platform/sdk/go` | [sdk/go](../../sdk/go/README.md) |

Any other language: the contract SQL in [docs/contract/sql](../contract/sql/README.md) and the shared
[test vectors](../contract/test-vectors.json).

Reference: [app integration contract](../spec/03-app-integration-contract.md) · build order:
[doc 21](../plan/21-build-plan.md).
