# Running Matura on Kubernetes

The Helm chart in `deploy/helm/matura` runs maturad (two replicas by default) and, unless you bring your own,
Keycloak with Matura's extension. PostgreSQL is not in the chart: use a managed database or CloudNativePG.

## Before you install

1. **Images.** Build and push maturad (`Dockerfile`) and Keycloak with the extension
   (`deploy/compose/keycloak.Dockerfile`, then run `kc.sh build` in a derived image so `start --optimized` works),
   and set `image.repository` and `keycloak.image.repository`.
2. **Databases.** Create the control-plane database with two roles, as `deploy/compose/init-db.sql` does: an owner that
   runs migrations, and `matura_app` with `NOBYPASSRLS` that maturad runs as. Create a separate `keycloak` database.
3. **Secrets.**

   | Secret | Keys |
   |---|---|
   | `database.existingSecret` | `url` (runtime role), `migrateUrl` (owner role) |
   | `secrets.existingSecret` | `kek` (`openssl rand -base64 32`), `internalToken` (`openssl rand -hex 32`) |
   | `keycloak.database.existingSecret` | `url` (`jdbc:postgresql://…/keycloak`), `username`, `password` |
   | `keycloak.adminSecret` | `username`, `password` (bootstrap admin; remove after first sign-in) |
   | `smtp.existingSecret` (optional) | `user`, `password` |

   Keep the KEK somewhere other than the database backups: without it, stored app secrets and webhook keys cannot be read.
   Better, keep it out of maturad altogether: set `keys.provider` to `transit` (OpenBao or Vault, with
   `keys.transit.addr` and a Secret holding its token in `keys.transit.tokenSecret`), `awskms` (`keys.aws.keyId`,
   `keys.aws.region`, credentials from IRSA or pod identity), `gcpkms` (`keys.gcp.key`, workload identity) or
   `azurekv` (`keys.azure.keyUrl`, managed identity); `secrets.kek` is then optional. Moving an installation that
   already has secrets: keep the old `kek` in the Secret, switch the provider, then call
   `POST /admin/v1/keys:rewrap` and remove the old key (technical specification §9.1). `keys.byokProviders` lets
   tenants bring their own key: this is a **preview**, off by default and not yet verified against live cloud
   accounts. Cloud keys are used at the providers' own addresses only; a tenant's transit server must be at a public
   address or one in `MATURA_OUTBOUND_ALLOW`. `keys.tenantKeys` (on) gives each tenant its own key, destroyed when it is deleted.

URLs that tenants supply (audit streaming destinations, their own transit key's address, single sign-on metadata)
may only reach public addresses, with no redirects and no HTTP proxy. To let them reach a private target, such as a
SIEM inside your network, set `MATURA_OUTBOUND_ALLOW` (CIDR ranges, addresses, host names or `*.suffix`) through
`maturad.extraEnv`:

```yaml
maturad:
  extraEnv:
    - { name: MATURA_OUTBOUND_ALLOW, value: "siem.logging.svc.cluster.local,10.20.0.0/16" }
```

Keycloak fetches single sign-on metadata itself, so restrict its egress as well (technical specification §9.5).

## Install

Outside `env: development`, maturad starts only when `publicURL` and the issuer (`keycloak.hostname` or
`keycloak.issuer`) are https URLs that are not localhost, so set both. `MATURA_INVITE_ACCEPT_URL`, if you set it, must
be one too.

```sh
helm install matura deploy/helm/matura \
  --set publicURL=https://id.example.com \
  --set keycloak.hostname=https://login.example.com \
  --set database.existingSecret=matura-db --set secrets.existingSecret=matura-secrets \
  --set keycloak.database.existingSecret=keycloak-db --set keycloak.adminSecret=keycloak-admin \
  --set ingress.enabled=true --set ingress.className=nginx \
  --set ingress.maturad.host=id.example.com --set ingress.keycloak.host=login.example.com \
  --set smtp.addr=smtp.example.com:587 --set smtp.from=no-reply@example.com
```

Migrations run with `maturad migrate`, which needs only `MATURA_MIGRATE_DATABASE_URL` (the owner role) and
`MATURA_RUNTIME_ROLE`: run it before each install and upgrade, so that the serving pods hold the runtime credential
only. A server without the owner URL refuses to start while the schema is behind. With the owner URL set, maturad
instead migrates on start-up under an advisory lock, so replicas can start together. Background work
(event relay, webhooks, provisioning, email, audit streaming, purges) runs on one replica at a time, chosen by
Postgres advisory locks; there is nothing to configure.

Add the redirect URIs of your hosts to the `matura-console` client in the realm (`keycloak/realm/matura-realm.json`)
before installing, or in Keycloak's admin console afterwards.

**Connection poolers.** The locks above belong to a database session. If `MATURA_DATABASE_URL` goes through
PgBouncer in transaction mode or a similar pooler, set `MATURA_WORKER_DATABASE_URL` to a direct connection (same
database and runtime role), and keep the migration URL direct too. A loop that finds its lock gone stops and is
elected again; the log says so.

## Drop-in mode: your own Keycloak

Set `keycloak.enabled=false` and `keycloak.issuer=https://your-keycloak/realms/<realm>`. Install the Matura extension
jar (`make keycloak-ext`) in that Keycloak's `providers/`, set `MATURA_URL` and `MATURA_INTERNAL_TOKEN` there, and add
the Matura token mapper to the clients of apps that use Matura. Existing users keep signing in as before; they join
tenants when invited or added.

## Fine-grained permissions (OpenFGA, optional)

Off by default; maturad's permission endpoints then answer 501. To turn them on, either run OpenFGA with the chart:

```sh
  --set openfga.enabled=true \
  --set openfga.datastore.existingSecret=openfga-db \     # key uri: postgres://openfga:…@db:5432/openfga
  --set openfga.presharedKeySecret=openfga-key            # key key: openssl rand -hex 32 (maturad sends it)
```

or point maturad at an OpenFGA you run yourself with `--set openfga.url=http://openfga.example:6004`. OpenFGA runs
two replicas against its own Postgres database (an init container runs `openfga migrate`); a network policy lets
only maturad reach it. `openfga.datastore.engine=memory` is for throwaway test installs (one replica; maturad writes
its facts again when the store disappears, but tuples apps wrote are lost). How tenants and apps share the store:
[technical specification §18](../spec/02-technical-specification.md).

## Rollouts

On `SIGTERM` maturad fails its readiness probe, keeps serving for `MATURA_SHUTDOWN_DELAY` (5 s by default; set it
with `maturad.extraEnv`) so that endpoints and ingress controllers stop sending requests, then finishes what is in
progress for up to 20 s. Keep `terminationGracePeriodSeconds` above the sum of any `preStop` wait, the delay and
20 s.

## Rate limits and the ingress

maturad limits public lookups, app and SCIM credentials, signed-in requests and wrong internal tokens per replica
([technical specification §9.4](../spec/02-technical-specification.md)). Behind an ingress, set
`MATURA_TRUSTED_PROXIES` (with `maturad.extraEnv`) to the ingress's addresses, or every client shares one budget and
tenant IP allow-lists see only the ingress. Change a limit with `MATURA_RATE_LIMIT_PUBLIC`, `_AUTH_FAILURES`, `_APP`,
`_SCIM` or `_USER` (`<per second>:<burst>`, or `off`). A script that works through many records with one operator
token is held to `_USER` (50 a second, bursts of 200): honour `Retry-After` on a 429.

## Logs

maturad writes JSON lines to standard output. Each request is one `request` line with `request_id` (also in the
`X-Request-Id` response header and the audit log), `route`, `status`, `duration_ms`, `tenant` and the caller; paths,
query strings, tokens and bodies are never written. Successful health probes are left out
([technical specification §9.5](../spec/02-technical-specification.md)).

## What the chart sets up

- Pods run as non-root with a read-only root filesystem, no capabilities and the runtime-default seccomp profile.
- A pod disruption budget keeps one maturad running during node drains; replicas spread across nodes.
- Network policies allow only the HTTP ports, Keycloak's cache port between Keycloak pods, and OpenFGA from maturad.
- `autoscaling.enabled` adds a CPU-based autoscaler; `metrics.serviceMonitor.enabled` scrapes `/metrics` on port 6006
  (`MATURA_METRICS_ADDR`) with the Prometheus Operator.

Check the chart with `helm lint deploy/helm/matura` and `helm template … | kubeconform -strict`.
Backups: [backup.md](backup.md).
