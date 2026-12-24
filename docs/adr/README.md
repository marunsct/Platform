# Architecture decision records

| ADR | Decision | Status |
|---|---|---|
| [0001](0001-build-on-keycloak.md) | Build on Keycloak, unforked, extended through its SPIs; build only the missing control plane | accepted; Ory Polis, operator and hosting superseded |
| [0002](0002-licence-policy.md) | Apache-2.0 for our code; only OSI-approved components | accepted |
| [0003](0003-control-plane-in-go.md) | Control plane, operator and CLI in Go | accepted; operator and workers superseded |
| [0004](0004-tenant-workspace-and-tiers.md) | Tenant → workspace model, pool/bridge/silo isolation tiers, Postgres RLS | accepted; tiers superseded by 0006 |
| [0005](0005-openfga-for-permissions.md) | OpenFGA for fine-grained permissions; roles in the control plane | accepted; one store per installation |
| [0006](0006-data-placement-modes.md) | Data placement: shared, schema or database per tenant, managed by the app or by Matura | accepted |
| [0007](0007-app-contract-tables.md) | One shared set of `matura_*` contract tables in every app, kept current by token, events and change feed | accepted |
| [0008](0008-roles-managed-in-platform.md) | Roles are defined, edited and assigned in Matura; apps declare a permission catalogue and read `perms` from the token | accepted |
| [0009](0009-language-neutral-integration.md) | Integration in open standards (OIDC, JWT, SQL, HTTPS, CloudEvents) with levels 0–3, SDKs optional, conformance kit | accepted; level 0 not built |
| [0010](0010-services-bindings-and-drivers.md) | Linked services: a binding per tenant, app and service, a driver per engine, Service Binding credentials | accepted |
| [0011](0011-integration-profiles.md) | Integration profiles: the manifest declares how the app joins Matura (gateway, oidc, directory, placement) and where its events go; shown with honest limits, never raising the isolation level | accepted |
| [0012](0012-app-data-map.md) | App data map: one declaration in the manifest and one engine for checking, deleting, exporting and isolation checks of an app's data | accepted |
| [0013](0013-matura-gateway.md) | `matura-gateway`: our own identity-aware reverse proxy for apps with no Matura code | proposed; not built |

Format: context, decision, alternatives, consequences. The status line under each title says what was built
and what was superseded. An ADR records a decision and is not kept current; what the software does is in the
[specification](../spec/README.md).
