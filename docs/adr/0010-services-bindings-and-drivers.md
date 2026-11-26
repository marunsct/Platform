# 0010 — Linked services: bindings per tenant, a driver per engine, Service Binding credentials

Status: accepted · 2026-11-26 (the owner accepted every recommendation of
[plan 24](../plan/24-data-service-tenancy.md) §7). Specified in the
[technical specification §7.9](../spec/02-technical-specification.md); built up to the SDK cache helpers (plan 24 B2–B7); B8–B11 are not built yet.

## Context
A placement (ADR 0006) gives a tenant's Postgres storage for an app: one store per (tenant, app), one engine. Apps also
use caches and job queues, and may need more than one database. Each tenant's share of every such service must be
created, handed to the app, suspended, rotated and removed with the tenant, in shared and in separate form. No
standard offers a binding per tenant: the Open Service Broker API has had no dated release since 2019, Kubernetes
Service Catalog and the Service Binding Operator are archived, and what the platforms checked link is a service per app
or environment (plan 24 §3.4). The Service Binding Specification 1.1.0 remains in use as a format for credentials.

## Decision
1. **Four terms.** A **service instance** is a running engine an operator registers (`postgres`, `valkey`; later
   `rabbitmq`, `s3`). A **service** is what an app declares it needs, by name, in its manifest. A **binding** is what
   Matura made for one (tenant, app, service): mode, instance, namespace, credentials, state; an **app binding** has no
   tenant and carries what the app's shared tenants use. A **driver** is the code in `maturad` that knows one engine.
2. **Matura registers instances and does not run them**, managed services included. A Compose profile serves
   development; creating instances on Kubernetes through existing operators may come later.
3. **One ladder of modes for every engine**: shared, a namespace of the tenant's own on a shared instance, and a
   dedicated instance.
4. **One reconciling loop, generalised**, calling a driver (`Check`, `Ensure`, `Suspend`, `Resume`, `Rotate`, `Drop`,
   `Observe`). Drivers speak the engine's own protocol. A slow pass repairs drift.
5. **Credentials use the Service Binding Specification's key names**, in the API's answer and as files under
   `$SERVICE_BINDING_ROOT/<service>/`. Passwords are replaced in place with a true `expires_at`, and SDKs ask again when
   a login is refused; roles per request (OpenBao) come after 1.0.
6. **Valkey** is the documented and tested cache and the first Celery broker (its driver); Redis 7 or newer is a
   supported target for the same driver. Per-database ACLs are not used, so both behave alike.
7. **The shared mode of cache and jobs is enforced by the SDK, not by the engine**, and the guides say so. The `tenant`
   mode and dedicated instances are for tenants that need the engine to enforce it.
8. **Names are added, not replaced**: `spec.services` and the bindings API arrive; `spec.tenancy`, the placement API and
   `placement.*` events remain through 1.x as aliases for the Postgres service named `main`.
9. Registered Postgres servers are version 15 or newer. Moving a tenant between modes or servers is after 1.0.

## Alternatives
- Kubernetes resources only (Crossplane, operators): excludes Compose, VM and managed-service installations.
- The Open Service Broker API: unmaintained, and it binds per app, not per tenant.
- Dapr between app and services: no level below the app, and apps would give up their native clients.
- A proxy in the data path (tenant-aware pooler, key-prefix proxy): the app would wait on Matura at run time, and no
  existing proxy enforces a key prefix.
- An ACL user per tenant in Valkey for everyone, or a RabbitMQ vhost per tenant by default: a connection, or a worker
  set, per tenant in the app. Kept for the modes that ask for it.
- Numbered databases as the Redis tenant unit: they isolate no resources, and per-database ACLs exist only in new
  Valkey.
- Replacing Celery with Temporal or Hatchet: apps already use Celery; fair scheduling can be offered later.
- Matura running the engines: it would answer for every customer's data durability (hosting was dropped, plan 16).

## Consequences
+ One model, API and lifecycle for every engine; a new engine is a driver and an SDK helper.
+ Apps that read the Service Binding format get app credentials without a Matura SDK.
+ Existing manifests, placements and clients keep working through 1.x.
− Matura holds admin credentials for more kinds of server.
− In the shared mode of cache and jobs a raw client call with a hand-built key crosses tenants of one app. Nothing on a
  shared instance divides CPU, memory or I/O, and Celery cannot schedule tenants fairly.
− Two names for the same thing (placement and binding) until 2.0.
