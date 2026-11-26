# Running Matura on Kubernetes

The Helm chart in `deploy/helm/matura` runs maturad (two replicas by default) and, unless you bring your own,
Keycloak with Matura's extension. PostgreSQL is not in the chart: use a managed database or CloudNativePG.

## Before you install

1. **Images.** A [release](releasing.md) publishes signed images and this chart to `ghcr.io`; install that chart
   (`oci://ghcr.io/marunsct/charts/matura`) and there is nothing to build. To run your own build instead, build and
   push maturad (`Dockerfile`) and Keycloak with the extension
   (`docker build -f keycloak/Dockerfile -t <registry>/matura-keycloak:<tag> .`, from the repository root; it is
   already optimised for PostgreSQL with health and metrics on, which is what `start --optimized` needs),
   and set `image.repository` and `keycloak.image.repository`.
2. **Databases.** Create the control-plane database with two roles, as `deploy/compose/init-db.sql` does: an owner that
   runs migrations, and `matura_app` with `NOBYPASSRLS` that maturad runs as. Create a separate `keycloak` database.

   ```sql
   CREATE ROLE matura_owner LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '...';
   CREATE ROLE matura_app   LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '...';
   CREATE DATABASE matura OWNER matura_owner;
   CREATE ROLE keycloak LOGIN PASSWORD '...';
   CREATE DATABASE keycloak OWNER keycloak;
   ```
3. **Secrets.**

   | Secret | Keys |
   |---|---|
   | `database.existingSecret` | `url` (runtime role), `migrateUrl` (owner role, direct connection), `workerUrl` (optional) |
   | `secrets.existingSecret` | `kek` (`openssl rand -base64 32`), `internalToken` (`openssl rand -hex 32`), `keycloakClientSecret` (`openssl rand -hex 32`: the secret of the realm's `matura-admin` client, which can manage users, clients and identity providers) |
   | `keycloak.database.existingSecret` | `url` (`jdbc:postgresql://…/keycloak`), `username`, `password` |
   | `keycloak.adminSecret` | `username`, `password` (bootstrap admin; remove after first sign-in) |
   | `smtp.existingSecret` (optional) | `user`, `password` |

   For example (the same names as in the install command below):

   ```sh
   kubectl create secret generic matura-db \
     --from-literal=url="postgres://matura_app:$APP_PW@db:5432/matura?sslmode=require" \
     --from-literal=migrateUrl="postgres://matura_owner:$OWNER_PW@db:5432/matura?sslmode=require"
   kubectl create secret generic matura-secrets \
     --from-literal=kek="$(openssl rand -base64 32)" \
     --from-literal=internalToken="$(openssl rand -hex 32)" \
     --from-literal=keycloakClientSecret="$(openssl rand -hex 32)"
   kubectl create secret generic keycloak-db \
     --from-literal=url=jdbc:postgresql://db:5432/keycloak --from-literal=username=keycloak \
     --from-literal=password="$KC_DB_PW"
   kubectl create secret generic keycloak-admin \
     --from-literal=username=admin --from-literal=password="$KC_ADMIN_PW"
   ```

   The chart generates no secret, so upgrades never change one: put them in `secrets.existingSecret`, or pass
   `secrets.kek`, `secrets.internalToken` and `secrets.keycloakClientSecret`. An installation whose secrets an earlier
   chart generated keeps them on upgrade (read from the release's Secret; `helm template` and tools that render
   without the cluster need them in the values). Pods restart when a value changes. The realm is imported only once:
   after changing `keycloakClientSecret`, set the same secret on the `matura-admin` client in Keycloak.

   Keep the KEK somewhere other than the database backups: without it, stored app secrets and webhook keys cannot be read.
   Better, keep it out of maturad altogether: set `keys.provider` to `transit` (OpenBao or Vault, with
   `keys.transit.addr` and a Secret holding its token in `keys.transit.tokenSecret`), `awskms` (`keys.aws.keyId`,
   `keys.aws.region`, credentials from IRSA or pod identity), `gcpkms` (`keys.gcp.key`, workload identity) or
   `azurekv` (`keys.azure.keyUrl`, managed identity); `secrets.kek` is then optional. Moving an installation that
   already has secrets: keep the old `kek` in the Secret (or the old key-service key in `keys.previous`), switch the
   provider, then call `POST /admin/v1/keys:rewrap` and remove the old key once `GET /admin/v1/keys` allows it
   ([switching keys](key-rotation.md#switching-to-another-key-or-provider)). `keys.byokProviders` lets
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

Apps that need Postgres extensions in the storage Matura creates for them (`spec.tenancy.extensions`) get only those
named in `MATURA_POSTGRES_EXTENSIONS` (none by default), also set through `maturad.extraEnv`, for example
`vector,pg_trgm`. The extension must be installed on the registered database server (technical specification §7.7).

The passwords of the database roles and Valkey users Matura creates are replaced every 30 days
(`MATURA_POSTGRES_PASSWORD_ROTATION`, for example `168h` or `off`). Apps that use the SDKs' routing need nothing; turn
it off if anything else holds those passwords, such as a pooler's user list (technical specification §7.4). Upgrade
the apps' SDKs before the first change is due, 30 days after the upgrade.

## Install

`publicURL` and `keycloak.hostname` (or, with your own Keycloak, `keycloak.issuer`) are required. Unless
`env=development`, they must be https URLs that are not localhost or a loopback address: the chart refuses anything
else, and so does maturad.
`MATURA_INVITE_ACCEPT_URL`, if you set it, must be such a URL too.

```sh
helm install matura deploy/helm/matura \
  --set publicURL=https://id.example.com \
  --set keycloak.hostname=https://login.example.com \
  --set database.existingSecret=matura-db --set secrets.existingSecret=matura-secrets \
  --set keycloak.database.existingSecret=keycloak-db --set keycloak.adminSecret=keycloak-admin \
  --set ingress.enabled=true --set ingress.className=nginx \
  --set ingress.maturad.host=id.example.com --set ingress.keycloak.host=login.example.com \
  --set 'ingress.tls[0].secretName=matura-tls' --set 'ingress.tls[0].hosts={id.example.com,login.example.com}' \
  --set smtp.addr=smtp.example.com:587 --set smtp.from=no-reply@example.com
```

A Job (`maturad migrate`, a pre-install and pre-upgrade hook) migrates the database with the owner's URL before
anything else changes; the serving pods hold the runtime role's URL only, and refuse to start on a database that lacks
a migration. If the Job fails, the install or upgrade stops: read `kubectl logs job/<release>-matura-migrate`. The
database and both roles must exist beforehand. The runtime role must not be a superuser, have `BYPASSRLS`, own the
tables or be a member of the owner role. To keep the owner URL apart from what the pods can reference, put it in
`database.migrateSecret`.

Background work (event relay, webhooks, provisioning, email, audit streaming, purges) runs on one replica at a time,
chosen by Postgres advisory locks. A lock belongs to a database session: if `url` goes through PgBouncer in
transaction mode or a similar pooler, add `workerUrl`, the same database and runtime role over a direct connection
(up to 8 connections per replica). Keep the migration URL direct too. A loop that finds its lock gone stops
and is elected again; the log says so.

The realm needs no editing. The portal's redirect URIs on the `matura-console` client come from `publicURL`, and
social sign-in is off unless you configure it: create a Secret with the keys `clientId` and `clientSecret` and set
`keycloak.socialProviders.google.existingSecret` or `keycloak.socialProviders.github.existingSecret` (redirect URI to
register with the provider: `<keycloak.hostname>/realms/matura/broker/google/endpoint`, or `github`).

Keycloak imports the realm only when it does not exist yet. If you change `publicURL` or add a social provider later,
make the same change in Keycloak's admin console. A realm imported by an earlier version also holds the demo client
`agentcanvas` (redirect URIs on localhost) and the unconfigured `google` and `github` providers: delete them unless you
use them.

## After installing

1. Open `<keycloak.hostname>/admin`, sign in with the bootstrap administrator, and in the realm `matura` create your
   user and give it the realm role `matura-operator`. Then replace the bootstrap administrator with a personal one.
2. Check `<publicURL>/healthz/ready` (204) and sign in at `<publicURL>/portal/`.
3. Run `matura check` with an operator's access token ([readiness](readiness.md)) and work through the gaps.
4. Set up [backups](backup.md) and [monitoring](alerts.md).

Further: [upgrading and rolling back](upgrade.md), [key rotation](key-rotation.md), [sizing](sizing.md).

## Rotate the old `matura-admin` secret

Installations whose realm was imported by an earlier chart or Compose file have the development secret
`matura-admin-development-secret-0001` on the `matura-admin` client, **whatever secret you configured**: the realm
file used a placeholder form that Keycloak does not resolve. Anyone who can reach Keycloak can use it to manage users,
clients and identity providers. Set your own at once (Keycloak admin console → realm `matura` → Clients →
`matura-admin` → Credentials, or the commands below), put the same value in `keycloakClientSecret`, restart maturad,
and check the realm's admin events and users for changes you did not make.

```sh
CID=$(kcadm.sh get clients -r matura -q clientId=matura-admin --fields id --format csv --noquotes)
kcadm.sh update "clients/$CID" -r matura -s "secret=$NEW_SECRET"
```

The same applies to the realm's SMTP settings, which were imported as `mailpit:1025` (Realm settings → Email).

## Upgrading Keycloak from 26.4 to 26.8

The image moves to Keycloak 26.8. Back up the `keycloak` database first, and read Keycloak's
[upgrading guide](https://www.keycloak.org/docs/latest/upgrading/index.html) for what applies to settings you added
yourself. Shut every Keycloak pod down and start the new ones together (`kubectl scale --replicas=0` before
`helm upgrade`): 26.8 does not support a rolling upgrade from older releases.

The realm is imported only once, so an existing `matura` realm needs two changes by hand, after the new version has
started. Without the first, maturad's session, MFA, SSO and agent calls fail with 401; without the second, creating
an agent fails with 403.

```sh
kcadm.sh config credentials --server <keycloak URL> --realm master --user <admin>
CID=$(kcadm.sh get clients -r matura -q clientId=matura-admin --fields id --format csv --noquotes)
SCOPE=$(kcadm.sh get client-scopes -r matura --fields id,name --format csv --noquotes | sed -n 's/,kc-admin-api$//p')
kcadm.sh update "clients/$CID/default-client-scopes/$SCOPE" -r matura
kcadm.sh update realms/matura -s 'attributes.allowedProtocolMapperTypesForClientAdministrators=matura-token-mapper'
```

Also new in these releases: people who register themselves verify their email before they choose a password.

## Adding the organisation chooser to an existing realm

A person in several organisations who signs in to an app that names none is now asked which one
(`matura-select-organisation`, [technical specification §6](../spec/02-technical-specification.md)). The realm file
registers the step; an existing `matura` realm needs it registered once, after the new Keycloak image has started.
Until then nobody is asked and tokens are for the organisation used last, as before.

```sh
kcadm.sh config credentials --server <keycloak URL> --realm master --user <admin>
kcadm.sh create authentication/register-required-action -r matura \
  -s providerId=matura-select-organisation -s 'name=Matura: choose an organisation'
```

It must stay enabled, not be a default action, and come after every other required action (a newly registered one
does). To turn the chooser off for the whole installation, disable it
(`kcadm.sh update authentication/required-actions/matura-select-organisation -r matura -s enabled=false`); one app
opts out by sending `matura_tenant=@last` with its authorisation requests.

A tenant's second-factor rule is checked again at every token an app asks for (`mfa_required`) only when the realm's
browser flow has the step-up levels of the current realm file; with older flows the rule is applied at sign-in alone,
and Keycloak logs a warning. [Update the flows](sso.md#updating-a-realm-imported-earlier) to close that.

## Drop-in mode: your own Keycloak

Set `keycloak.enabled=false` and `keycloak.issuer=https://your-keycloak/realms/<realm>`. Install the Matura extension
jar (`make keycloak-ext`) in that Keycloak's `providers/` (the extension is built for Keycloak 26.8), set `MATURA_URL`
and `MATURA_INTERNAL_TOKEN` there, give the `matura-admin` client the `kc-admin-api` default client scope, set the
realm's allowed protocol mapper types for client administrators to `matura-token-mapper`, and add
the Matura token mapper to the clients of apps that use Matura. For the organisation chooser, register its required
action ([above](#adding-the-organisation-chooser-to-an-existing-realm)). Existing users keep signing in as before; they join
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

## Client addresses behind the ingress

Set `trustedProxies` to the addresses or CIDR ranges your ingress controller connects from (often the cluster's pod
network):

```sh
  --set 'trustedProxies={10.244.0.0/16}'
```

maturad then takes the client address from `X-Forwarded-For` (`MATURA_TRUSTED_PROXIES`), and Keycloak believes
forwarded headers only from those addresses (`KC_PROXY_TRUSTED_ADDRESSES`). Without it, tenant IP allow-lists and the
audit log see the ingress pod, and every client shares one rate-limit budget. List only addresses that clients cannot
connect from directly.

## Rollouts without dropped requests

A stopping maturad pod first waits `maturad.preStopSeconds` (5; needs Kubernetes 1.30, set 0 on older clusters), so
endpoints and ingress controllers stop sending to it, then fails its readiness probe and keeps serving for
`maturad.shutdownDelay` (`5s`), then finishes what is in progress for up to 20 s.
`maturad.terminationGracePeriodSeconds` (45) must exceed the three together.

## Rate limits

maturad limits public lookups, app and SCIM credentials, signed-in requests and wrong internal tokens per replica
([technical specification §9.4](../spec/02-technical-specification.md)). Behind an ingress, set `trustedProxies`
(above), or every client shares one budget. Change a limit with `MATURA_RATE_LIMIT_PUBLIC`, `_AUTH_FAILURES`, `_USER`,
`_APP` or `_SCIM` in `maturad.extraEnv` (`<per second>:<burst>`, or `off`). A script that works through many records
with one operator token is held to `_USER` (50 a second, bursts of 200): honour `Retry-After` on a 429.

## Logs

maturad writes JSON lines to standard output. Each request is one `request` line with `request_id` (also in the
`X-Request-Id` response header and the audit log), `route`, `status`, `duration_ms`, `tenant` and the caller; paths,
query strings, tokens and bodies are never written. Successful health probes are left out
([technical specification §9.3](../spec/02-technical-specification.md)).

## What the chart sets up

- Pods (maturad, the migration Job, Keycloak and OpenFGA) run as non-root with a read-only root filesystem, no
  capabilities and the runtime-default seccomp profile. Keycloak writes to `emptyDir` volumes only.
- maturad, Keycloak and OpenFGA have readiness and liveness probes, spread their replicas across nodes and have a pod
  disruption budget.
- Network policies allow only the HTTP ports, Keycloak's cache port between Keycloak pods, and OpenFGA from maturad.
  maturad's metrics port (6006) is reachable from the `monitoring` namespace only; change that with
  `networkPolicy.metricsFrom` (a list of NetworkPolicy peers).
- With `ingress.enabled`, outside `env=development`, `ingress.tls` must list both hosts.
- `autoscaling.enabled` adds a CPU-based autoscaler; `metrics.serviceMonitor.enabled` scrapes `/metrics` on port 6006
  (`MATURA_METRICS_ADDR`) with the Prometheus Operator.
- `metrics.prometheusRule.enabled` adds alert rules and `metrics.grafanaDashboard.enabled` a Grafana dashboard, both
  off by default ([monitoring](alerts.md)).

Check the chart with `deploy/test.sh` (`helm lint`, `helm template`, refusals, kubeconform and kube-score) and the
alert rules with `deploy/helm/matura/ci/test-alerts.sh`. The chart has not yet been installed on a real cluster as part
of release testing.
Backups: [backup.md](backup.md).
