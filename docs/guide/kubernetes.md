# Running Matura on Kubernetes

The Helm chart in `deploy/helm/matura` runs maturad (two replicas by default) and, unless you bring your own,
Keycloak with Matura's extension. PostgreSQL is not in the chart: use a managed database or CloudNativePG.

## Before you install

1. **Images.** No version has been released yet, so build the images yourself. (Once there is one, a
   [release](releasing.md) publishes signed images and this chart to `ghcr.io`, and installing
   `oci://ghcr.io/marunsct/charts/matura` needs no build.) Build and push maturad (`Dockerfile`) and Keycloak with the extension
   (`docker build -f keycloak/Dockerfile -t <registry>/matura-keycloak:<tag> .`, from the repository root; it is
   already optimised for PostgreSQL with health and metrics on, which is what `start --optimized` needs),
   and set `image.repository` and `keycloak.image.repository` (for a private registry or a network without internet
   access, see [private registries](#private-registries-and-installs-without-internet-access)).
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
   | `keycloak.adminSecret` | `username`, `password` (bootstrap admin, whom the [realm update](#updating-an-existing-realm) signs in as too; replace the account [after installing](#after-installing)) |
   | `smtp.existingSecret` (when the mail server asks for a login) | `user`, `password` ([outgoing email](#outgoing-email)) |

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
   `keys.transit.addr` and either `keys.transit.kubernetes.role` or a Secret holding a token in
   `keys.transit.tokenSecret`), `awskms` (`keys.aws.keyId`, `keys.aws.region`), `gcpkms` (`keys.gcp.key`) or
   `azurekv` (`keys.azure.keyUrl`); `secrets.kek` is then optional. How maturad proves who it is to each of them:
   [cloud identities](#cloud-identities-for-key-services). Moving an installation that
   already has secrets: keep the old `kek` in the Secret (or the old key-service key in `keys.previous`), switch the
   provider, then call `POST /admin/v1/keys:rewrap` and remove the old key once `GET /admin/v1/keys` allows it
   ([switching keys](key-rotation.md#switching-to-another-key-or-provider)). `keys.byokProviders` lets
   tenants bring their own key: this is a **preview**, off by default and not yet verified against live cloud
   accounts. Cloud keys are used at the providers' own addresses only; a tenant's transit server must be at a public
   address or one in `MATURA_OUTBOUND_ALLOW`. `keys.tenantKeys` (on) gives each tenant its own key, destroyed when it is deleted.

### Cloud identities for key services

The chart makes a ServiceAccount for maturad, named like its Deployment (`matura` for the release `matura`;
[names](#the-names-on-this-page)). Only maturad's pods use it: bind the cloud role or the OpenBao role to it, so that
nothing else in the cluster can use the key. Pods get an identity when they are created, so the chart restarts them
when the `serviceAccount` values change. `serviceAccount.create: false` with `serviceAccount.name` uses one you made.
The Kubernetes API token is not mounted (`serviceAccount.automount`); none of the identities below needs it.

How maturad uses each identity, and the order it tries them in, is in
[key rotation](key-rotation.md#how-maturad-logs-in-to-a-key-service). **None of this has been run against a live cloud
account, OpenBao or Vault**: the chart's rendering is checked, and maturad's code against fake services.

- **AWS, IAM roles for service accounts (IRSA).** Let the role's trust policy name
  `system:serviceaccount:<namespace>:matura`, and annotate the account. The EKS webhook gives the pods
  `AWS_ROLE_ARN` and the token file.

  ```yaml
  keys:
    provider: awskms
    aws: { keyId: "arn:aws:kms:eu-west-1:111122223333:key/…", region: eu-west-1 }
  serviceAccount:
    annotations: { eks.amazonaws.com/role-arn: "arn:aws:iam::111122223333:role/matura-kms" }
  ```

- **AWS, EKS Pod Identity.** No annotation: associate the role with the account
  (`aws eks create-pod-identity-association --cluster-name … --namespace <namespace> --service-account matura
  --role-arn …`), then restart maturad if it already runs.
- **Azure, AKS Workload Identity.** Add a federated credential to the managed identity for the subject
  `system:serviceaccount:<namespace>:matura`. Both the annotation and the pod label are needed; without them maturad
  asks the metadata service and gets the node's identity, which every pod on the node shares.

  ```yaml
  keys:
    provider: azurekv
    azure: { keyUrl: "https://<vault>.vault.azure.net/keys/<name>/<version>" }
  serviceAccount:
    annotations: { azure.workload.identity/client-id: "<client id>" }
  maturad:
    podLabels: { azure.workload.identity/use: "true" }
  ```

- **Google, GKE Workload Identity.** Allow the account to act as the Google service account
  (`roles/iam.workloadIdentityUser` for `serviceAccount:<project>.svc.id.goog[<namespace>/matura]`) and annotate it:
  `serviceAccount.annotations: { iam.gke.io/gcp-service-account: "<name>@<project>.iam.gserviceaccount.com" }`.
- **OpenBao or Vault, Kubernetes auth.** The chart mounts a short-lived token of the account into maturad's pods
  (a projected volume, for this use only) and sets `MATURA_TRANSIT_K8S_ROLE`, `_MOUNT` and `_TOKEN_FILE`. Leave
  `keys.transit.tokenSecret` unset. Create the role for the account and the release's namespace, with a policy that
  allows `encrypt` and `decrypt` on the transit key; the server must be able to review the cluster's tokens (see its
  documentation of the Kubernetes auth method). Set `audience` only if the role names one.

  ```yaml
  keys:
    provider: transit
    transit:
      addr: https://bao.example.com:8200
      kubernetes: { role: matura, mount: kubernetes, audience: "" }
  ```

  An earlier transit key in `keys.previous` takes `transit.kubernetes` the same way.

maturad wraps and unwraps a value with the current key before it serves, and outside `env=development` does not start
when that fails: after a change of identity, read the new pod's log. `secrets.kek` may stay in the Secret as an earlier
key. Tenants' own keys (`keys.byokProviders`) on cloud services are reached with the same identity. With
[egress rules](#restricting-traffic) on, allow the identity's endpoint.

URLs that tenants supply (audit streaming destinations, their own transit key's address, single sign-on metadata)
may only reach public addresses, with no redirects and no HTTP proxy. To let them reach a private target, such as a
SIEM inside your network, set `MATURA_OUTBOUND_ALLOW` (CIDR ranges, addresses, host names or `*.suffix`) through
`maturad.extraEnv`:

```yaml
maturad:
  extraEnv:
    - { name: MATURA_OUTBOUND_ALLOW, value: "siem.logging.svc.cluster.local,10.20.0.0/16" }
```

Keycloak fetches single sign-on metadata itself, so [restrict its egress](#restricting-traffic) as well (technical
specification §9.5).

Apps that need Postgres extensions in the storage Matura creates for them (`spec.tenancy.extensions`) get only those
named in `MATURA_POSTGRES_EXTENSIONS` (none by default), also set through `maturad.extraEnv`, for example
`vector,pg_trgm`. The extension must be installed on the registered database server (technical specification §7.7).

The passwords of the database roles and Valkey users Matura creates are replaced every 30 days
(`MATURA_POSTGRES_PASSWORD_ROTATION`, for example `168h` or `off`). Apps that use the SDKs' routing need nothing; turn
it off if anything else holds those passwords, such as a pooler's user list (technical specification §7.4). Upgrade
the apps' SDKs before the first change is due, 30 days after the upgrade.

A statement maturad runs on a registered database server is ended after two minutes. A server that needs longer (a
very large database to create or drop) takes `maturad.provisionerStatementTimeout`
(`MATURA_PROVISIONER_STATEMENT_TIMEOUT`, `1s` to `24h`).

A binding of shared storage that an app keeps, whose manifest was stored before the setting `ready` existed and says
nothing, is marked ready when the app has not confirmed it within `maturad.appReadyGrace` (`MATURA_APP_READY_GRACE`:
default `1h`; `off` or `0` never; otherwise `10s` to `720h`). A manifest that says `"ready": "app"` is never marked
([upgrade guide](upgrade.md#storage-ready-without-the-app-no-migration)).

maturad checks each app database that has a data map and a registered check login, once a day, for the separation of
organisations ([data map guide](data-map.md#13-isolation-checks)). Another period, or none, is
`maturad.isolationCheckEvery` (`MATURA_ISOLATION_CHECK_EVERY`: `off`, or `1h` to `648h`); set
`metrics.prometheusRule.thresholds.isolationCheckStaleSeconds` to three times it. `maturad.dataCheckBudget` and
`maturad.isolationCheckBudget` (`MATURA_DATA_CHECK_BUDGET`, `MATURA_ISOLATION_CHECK_BUDGET`: `10s` to `30m`, defaults
`1m` and `2m`) bound one count and one isolation check in an app's database; a large database is counted in parts.

### Registering an existing Valkey

The chart installs no Valkey and no broker, and takes no address of one: apps that declare a `valkey` service (a cache,
or Celery's queue) use instances you run, in the cluster or managed, which an operator registers once maturad is up.
Prepare the server first: Valkey 7.2 or newer, or Redis 7 or newer; an ACL file (`aclfile`), which keeps the users
Matura creates across restarts; a password for the `default` user, or the user off; and an administrator who may run
`ACL` (with `WHOAMI` and `DRYRUN`, which the connection test uses), `CLIENT KILL` and `LIST`, `SCAN`, `UNLINK`,
`SELECT`, `INFO`, `CONFIG GET`, `COMMAND INFO`, `PING` and, on a cluster, `CLUSTER NODES`
([an ACL line](designing-apps-for-matura.md#73-storage-modes)). Every replica or cluster node
must be reachable from maturad under the address the server itself announces. A managed service that does not allow ACL
users or an ACL file cannot be used. Then:

```sh
curl -fsS "$PUBLIC_URL/admin/v1/service-instances" -H "Authorization: Bearer $OPERATOR_TOKEN" \
  -H 'Content-Type: application/json' -d '{"kind":"valkey","name":"eu-1","host":"valkey.data.svc","port":6379,
  "admin_user":"matura","admin_password":"…","sslmode":"verify-full","region":"eu"}'
curl -fsS -X POST "$PUBLIC_URL/admin/v1/service-instances/<id>/test" -H "Authorization: Bearer $OPERATOR_TOKEN"
```

`sslmode` is `verify-full` (default), `require` (encrypted, unverified) or `disable`. If a private authority signed the
server's certificate, put its certificate in a Secret and set `trustedCA.existingSecret`; it is then trusted for every
TLS connection maturad and its migration Job make (and Keycloak and OpenFGA), and your apps need it too (`client_options={"ssl_ca_certs": …}` for the cache helpers,
`tls={"ssl_ca_certs": …}` for `MaturaCelery`). Apps reach the instance at the registered `host` and `port`, so that name
must resolve for them as well; with network policies of your own, allow both maturad and the apps to it. A Celery
broker needs an instance that is not a cluster. For development, the Compose file has a Valkey behind
`--profile valkey`.

## Install

`publicURL` and `keycloak.hostname` (or, with your own Keycloak, `keycloak.issuer`) are required. Unless
`env=development`, they must be https URLs that are not localhost or a loopback address: the chart refuses anything
else, and so does maturad.
`MATURA_INVITE_ACCEPT_URL`, if you set it, must be such a URL too.

With the chart's Keycloak, four Secrets are required too: `database.existingSecret` (or the URLs in the values),
`secrets.existingSecret` (or the three values), `keycloak.database.existingSecret` and `keycloak.adminSecret`. The
smallest command that renders is at the top of the chart's `values.yaml`; the one below adds an ingress and a mail
server.

```sh
helm install matura deploy/helm/matura \
  --set publicURL=https://id.example.com \
  --set keycloak.hostname=https://login.example.com \
  --set database.existingSecret=matura-db --set secrets.existingSecret=matura-secrets \
  --set keycloak.database.existingSecret=keycloak-db --set keycloak.adminSecret=keycloak-admin \
  --set ingress.enabled=true --set ingress.className=traefik \
  --set ingress.maturad.host=id.example.com --set ingress.keycloak.host=login.example.com \
  --set 'trustedProxies={10.244.0.0/16}' \
  --set 'ingress.tls[0].secretName=matura-tls' --set 'ingress.tls[0].hosts={id.example.com,login.example.com}' \
  --set smtp.addr=smtp.example.com:587 --set smtp.from=no-reply@example.com --set smtp.existingSecret=matura-smtp
```

With an ingress, `trustedProxies` is required too (outside `env=development`): the addresses your ingress controller
connects from, often the cluster's pod network, **not** the example's value
([client addresses](#client-addresses-behind-the-ingress)).

**A private certificate authority.** If the databases' certificates are signed by an authority of your own (as
CloudNativePG's are) and the URLs use `sslmode=verify-full`, put its certificate in a Secret and set
`trustedCA.existingSecret` at the first install:

```sh
kubectl create secret generic matura-ca --from-file=ca.crt=ca.crt
helm install … --set trustedCA.existingSecret=matura-ca
```

maturad, the migration Job, Keycloak (for the mail server and identity providers) and OpenFGA then trust it besides the
public authorities (leave `sslrootcert` out of the database URLs of maturad and OpenFGA). Keycloak connects to its
database through JDBC, which takes the file from its URL:
`jdbc:postgresql://db:5432/keycloak?sslmode=verify-full&sslrootcert=/etc/matura/ca/ca.crt` in
`keycloak.database.existingSecret`.

A Job (`maturad migrate`, a pre-install and pre-upgrade hook) migrates the database with the owner's URL before
anything else changes; the serving pods hold the runtime role's URL only, and refuse to start on a database that lacks
a migration. If the Job fails, the install or upgrade stops: read `kubectl logs job/matura-migrate` (the release
`matura`; see [names](#the-names-on-this-page)). The
database and both roles must exist beforehand. The runtime role must not be a superuser, have `BYPASSRLS`, own the
tables or be a member of the owner role. To keep the owner URL apart from what the pods can reference, put it in
`database.migrateSecret`.

The old pods keep serving while the Job migrates, so a migration does not queue for a table lock: after
`database.migrate.lockTimeout` (`10s`; `MATURA_MIGRATE_LOCK_TIMEOUT`) it gives way, pauses and tries again, six times
in all, then fails and names the sessions that held the lock. **Do not upgrade while a database dump, a long export or
an open transaction is running.** `"0"` waits for ever, and new statements on that table then queue behind the
migration. A longer timeout needs a longer `database.migrate.activeDeadlineSeconds`.

Background work (event relay, webhooks, provisioning, email, audit streaming, purges) runs on one replica at a time,
chosen by Postgres advisory locks. A lock belongs to a database session: if `url` goes through PgBouncer in
transaction mode or a similar pooler, add `workerUrl`, the same database and runtime role over a direct connection
(up to 8 connections per replica). Keep the migration URL direct too. A loop that finds its lock gone stops
and is elected again; the log says so.

maturad calls Keycloak's admin API (sessions, second factors, single sign-on connections, agents, app clients,
temporary-password invitations, account erasure) at the chart's Keycloak Service inside the cluster
(`MATURA_KEYCLOAK_URL`), because the chart's ingress publishes only [the sign-in paths](#what-the-ingress-publishes-of-keycloak). The issuer, and every
link and address people or apps are given, stays the public one. `keycloak.adminURL` changes the address: set it in
[drop-in mode](#drop-in-mode-your-own-keycloak) when the pods cannot reach `/admin` at the issuer's address. If a
network policy of your own restricts egress, allow maturad to Keycloak's port 6002.

The examples use [Traefik](https://traefik.io) (`IngressClass` `traefik`); the chart sets no controller-specific
annotation, so another controller works with its own class name. Do not use ingress-nginx: it was retired in March
2026 and gets no more fixes.

The realm needs no editing. The portal's redirect URIs on the `matura-console` client come from `publicURL`, and
social sign-in is off unless you [configure it](#sign-in-with-google-or-github).

Keycloak imports the realm only when it does not exist yet. If you change `publicURL` later, make the same change in
Keycloak's admin console. What later versions add to the realm file reaches an existing realm through
[the realm update](#updating-an-existing-realm). A realm imported by an earlier version also holds the demo client
`agentcanvas` (redirect URIs on localhost) and, from before maturad made them, unconfigured `google` and `github`
providers: delete them unless you use them.

### Sign-in with Google or GitHub

maturad makes the providers in Keycloak, in a new or an existing realm, from its own settings, and keeps them as the
settings say. The chart feeds those settings from a Secret per provider with the keys `clientId` and `clientSecret`:

```sh
kubectl create secret generic matura-google --from-literal=clientId=… --from-literal=clientSecret=…
helm upgrade … --set keycloak.socialProviders.google.existingSecret=matura-google
```

| Setting of maturad | Chart | Meaning |
|---|---|---|
| `MATURA_SOCIAL_GOOGLE_CLIENT_ID`, `MATURA_SOCIAL_GOOGLE_CLIENT_SECRET` | `keycloak.socialProviders.google.existingSecret` | both set: Google sign-in is on; one without the other: maturad refuses to start |
| `MATURA_SOCIAL_GOOGLE_HOSTED_DOMAIN` | `keycloak.socialProviders.google.hostedDomain` | optional: only accounts of that Google Workspace domain |
| `MATURA_SOCIAL_GITHUB_CLIENT_ID`, `MATURA_SOCIAL_GITHUB_CLIENT_SECRET` | `keycloak.socialProviders.github.existingSecret` | the same for GitHub |

Any of the `MATURA_SOCIAL_*` settings (`MATURA_SOCIAL_GOOGLE_*`, `MATURA_SOCIAL_GITHUB_*`) needs
`MATURA_KEYCLOAK_CLIENT_SECRET` (the chart sets it). Register
`<keycloak.hostname>/realms/matura/broker/google/endpoint` (or `…/github/endpoint`) as the redirect address with the
provider; the steps at Google and GitHub are in the [operators' guide](../user-guide/operators.md#how-to-turn-on-google-or-github-sign-in).
maturad hands the secret to Keycloak's provider; it is never logged, and never in the realm import, a ConfigMap or the
values. Removing a provider's settings disables a provider that maturad made or adopted (people's links to it are
kept); one made by hand is left alone. `GET /admin/v1/stats` reports each provider's
state in `social`: `on`, `off`, `realm-outdated` (run [the realm update](#updating-an-existing-realm)) or `error`
(maturad's log says why).

A first sign-in with Google or GitHub follows Matura's flow `matura social first login`: it never links the social
account to an existing account whose address was never confirmed, and refuses addresses of organisations that require
single sign-on. GitHub addresses are never trusted: a new GitHub account confirms its address by email, so it needs
working mail.

People connect Google or GitHub to an account they already have under **My account** › **Sign-in methods**, through
Keycloak's application-initiated action `idp_link` with the same redirect address; disconnecting goes through maturad
(`DELETE /v1/me/identities/{alias}`), which asks for a sign-in from the last five minutes and refuses to remove the last
way into an account ([members' guide](../user-guide/members.md#how-to-connect-google-or-github-to-your-account)).
maturad records each change in `user_identity` (migration 0074), audits it as `account.identity.linked` or
`.unlinked`, and mails the person.

### Self sign-up links

Owners and admins of an organisation can make [sign-up links](../user-guide/organisation-admins.md#how-to-let-people-sign-up-with-a-link)
that let people join without an invitation, mainly for demos.

| Setting of maturad | Chart | Meaning |
|---|---|---|
| `MATURA_SELF_SIGNUP` | `maturad.selfSignup` (`true`) | `on` (default): organisations may make sign-up links; `off`: making one is refused, and existing links stop working |
| `MATURA_SIGNUP_LINK_MAX_USES` | `maturad.extraEnv` | the most people one link may let in (default `1000`, at most `10000`) |
| `MATURA_SIGNUP_MEMBERS_CREATE_TENANTS` | `maturad.signupMembersCreateTenants` (`false`) | `on`: people whose only memberships came from sign-up links may create organisations; default `off` |
| `MATURA_SIGNUP_UNVERIFIED` | — | not available in this version: `on` is refused at start-up. Sign-up links take confirmed addresses only |

A plan can leave sign-up links out with `"features": {"self_signup": false}`. Anyone can still register and create an
organisation while `MATURA_TENANT_SIGNUP=open` (the default): for an installation that only shows demos to invited
people, set it to `operators`.

### An organisation's own portal

| Setting of maturad | Chart | Meaning |
|---|---|---|
| `MATURA_EXTERNAL_PORTALS` | `maturad.externalPortals` (`true`) | `on` (default): an organisation's owners may connect a portal of their own, which signs its members in through Matura and lists their apps; `off`: none can be connected, and connected ones stop working (members land on Matura's portal) |

A plan forbids it with `"features": {"external_portal": false}`; an operator turns off one organisation's with
`DELETE /admin/v1/tenants/{tid}/portal/external`. Each connected portal is a Keycloak client
`matura-portal-<organisation id>` that maturad makes with its service account, as it makes apps' clients
([organisation portals](portals.md#use-a-portal-of-your-own)).

### Updating an existing realm

`keycloak/update_realm.py` brings a realm that an earlier version imported up to date with the realm file, for what
Keycloak's import cannot do. **The chart runs it** after every install and upgrade, in the Job `matura-realm-update`
(`keycloak.realmUpdate`, on by default), once a Keycloak pod of the release is ready. `helm` waits for it: pass
`--timeout 15m` where Keycloak starts slowly. Read what it changed:

```sh
kubectl logs job/matura-realm-update --all-containers
```

It updates the sign-in realm (`keycloak.issuer`); one that the chart does not import, after upgrades only. It does not run
in drop-in mode or while [a restore](backup.md) is compared. If it fails, `helm` reports a failed release although the
new pods serve (do not combine it with `--atomic`, which would roll them back). Fix the cause and upgrade again:

- **"could not sign in as the administrator"**: the account in `keycloak.adminSecret` was replaced. Name a Secret
  (`username`, `password`) of another one in `keycloak.realmUpdate.adminSecret`: an administrator in Keycloak's `master`
  realm, for this Job alone, with a long password and no second factor, which the script cannot give.
- **The Python image cannot be pulled**: mirror it, or set `keycloak.realmUpdate.image`.
- Or set `keycloak.realmUpdate.enabled: false` and run the script by hand.

The Job has not yet been run on a cluster. **By hand** the script needs Python 3 only, and a Keycloak that runs Matura's
image of this release:

```sh
KC_ADMIN_USER=<admin> KC_ADMIN_PASSWORD=<password> python3 keycloak/update_realm.py --url <keycloak admin URL>
KC_ADMIN_USER=<admin> KC_ADMIN_PASSWORD=<password> python3 keycloak/update_realm.py --url <keycloak admin URL> --apply
```

Without `--apply` it changes nothing and lists what is missing (exit status 3; 0 when the realm is current). With it,
it makes the changes and prints each; run it again at any time. It adds the flow `matura social first login` for
Google and GitHub; replaces, in the sub-flow `matura sso operator`, Keycloak's role condition by Matura's
`matura-operator-second-factor`, so that `MATURA_OPERATOR_SECOND_FACTOR=off` holds for operators who sign in through
an organisation's identity provider too; sets the sign-in theme `matura` where the realm still has Keycloak's own;
adds `<publicURL>/agents/consent` to the redirect URIs of `matura-console`; gives `matura-console` the account page
`<publicURL>/portal/account` as its home address, so that Keycloak's error pages (such as after connecting a Google
account another account uses) offer a way back; adds `FEDERATED_IDENTITY_LINK`, `REMOVE_FEDERATED_IDENTITY`, their
`_ERROR` forms and `CODE_TO_TOKEN_ERROR` to the event types the realm keeps, when it keeps a list; and adds Matura's
event listener `matura-events` to the realm's listeners, so that sign-ins reach maturad's audit log
([sign-in events](#sign-in-events)); and switches off the password grant of Keycloak's client `admin-cli` in this realm
(not in the master realm, where administrators use it); and adds the client `matura-cli` of `matura login`. With `--languages en,ja` (chart: `maturad.languages`) it also offers
those [languages](portal.md#languages) on the sign-in pages. Flows that exist are not edited, a theme or home address chosen by hand is kept,
listeners you added are kept, and users and sessions are left alone. Reach the admin address as in
[Reaching Keycloak's administration](#reaching-keycloaks-administration). The Compose stack runs it at every `up`
(the service `keycloak-realm-update`).

### Other settings of maturad

| Setting | Chart | Meaning |
|---|---|---|
| `MATURA_EVENT_SOURCE` | `maturad.eventSource` | the `source` of the CloudEvents maturad sends to apps; default `matura://installation/main` (the chart: `matura://installation/<release>`) |
| `MATURA_MAX_TOKEN_LIFETIME` | `maturad.maxTokenLifetime` | the longest an access token may live (`exp` minus `iat`), 1m to 24h, default 10m; longer ones answer 401. Revocations are kept to match. Apps' SDKs do so once they have loaded the list; one fed by webhooks alone keeps them 15 minutes, so stay at 10m or below |

### Changed Secrets

The chart's pods carry checksums of the Secrets they read, so `helm upgrade` restarts them when one was renamed or its
content changed. That takes a cluster to read from: `helm template`, Argo CD and Flux render without one, and nothing
restarts a pod when a Secret changes between upgrades (an operator rotating a database password, for example). Use a
reloader there. [Reloader](https://github.com/stakater/Reloader) reads the Deployments' annotations (the chart's
`podAnnotations` go on the pods):

```sh
kubectl annotate deploy/<release>-matura deploy/<release>-matura-keycloak reloader.stakater.com/auto=true
```

The chart does not set annotations on its Deployments, and this has not been tried with Matura.

### The names on this page

The chart names its objects after the release, adding `-matura` unless the release name already contains `matura`.
For `helm install matura …` they are `matura`, `matura-keycloak`, `matura-internal`, `matura-metrics` and the Jobs
`matura-migrate` and `matura-realm-update`; for a release `prod` they are `prod-matura`, `prod-matura-keycloak`, `prod-matura-internal`,
`prod-matura-metrics`, `prod-matura-migrate` and `prod-matura-realm-update`.
Commands below use the release `matura`.

## Outgoing email

maturad sends invitations and notices; Keycloak sends address verification and password reset emails. Both use the
`smtp` values. Without a verification email nobody can register, so set a mail server before people use the
installation.

| Value | Meaning |
|---|---|
| `smtp.addr` | `host:port`. Empty (the default): no mail server. maturad queues emails without sending them, and the realm is imported with no mail settings, so Keycloak's emails fail |
| `smtp.from` | The sender address; use one your server accepts. The address alone: Keycloak gets the same value and takes no display name in it |
| `smtp.existingSecret` | A Secret with the keys `user` and `password`, for a server that asks for a login. Leave it out for a relay that takes mail by network address |
| `smtp.security` | `starttls` (default, usually port 587), `tls` (TLS from the first byte, usually 465) or `none` (TLS not required: only in `env=development`, or without a login to a server on a loopback address) |
| `smtp.maturadAddr` | Optional: a `host:port` maturad uses instead of `addr`. With `tls`, an address given here is the server's STARTTLS address, and maturad uses STARTTLS on it |

```sh
kubectl create secret generic matura-smtp --from-literal=user=no-reply@example.com --from-literal=password="$SMTP_PW"
helm install … --set smtp.addr=smtp.example.com:587 --set smtp.from=no-reply@example.com \
  --set smtp.existingSecret=matura-smtp
```

The login reaches both pods as environment variables from the Secret. It is not written into the chart's values or the
realm's ConfigMap. Keycloak stores it in its database, and its admin API masks it.

- **Keycloak** requires what `security` says: with `starttls` it sends nothing, the password included, to a server
  that offers no TLS. It checks the server's certificate and name.
- **maturad** requires the same (`MATURA_SMTP_SECURITY`): with `starttls` a message to a server that offers no
  STARTTLS is not sent and is tried again later (the log says why); with `tls` it speaks TLS from the first byte. With
  `none` it still upgrades if the server offers STARTTLS. It checks the server's certificate and name whenever it uses
  TLS, and never sends a password without TLS, except to a server on a loopback address.
- **When the mail server is away** (it cannot be reached, or refuses maturad's login or sender address), maturad keeps
  every message and tries again after 1, 2, 4, 8 and then every 15 minutes. Messages still waiting after 72 hours are
  given up. A message the server refuses for good (a 5xx answer to the recipient or the text) is given up at once; one
  it refuses for now (4xx) after 8 tries in about two hours. No message is sent twice: when the server took a message
  and its answer was lost, maturad gives the message up, with the reason in `email_outbox.last_error`. Resend the
  invitation if it did not arrive. An invitation sent again or withdrawn while mail waits goes out once, or not at all.
- **Limits on invitations** keep one organisation from sending mail without end from your domain: 200 a day, 50 until
  it has verified an email domain, and 500 open at once. An admin past a limit is told what to do. Raise it for one
  organisation or plan with `max_invitations_per_day` in the plan's limits or the organisation's overrides
  (`PUT /admin/v1/plans/{id}`, `PUT /admin/v1/tenants/{tid}/plan`), or for all with the settings below. If your
  organisations do not verify domains, raise `MATURA_INVITATIONS_PER_DAY_UNVERIFIED` before they invite their staff.

Settings for `maturad.extraEnv`:

| Setting | Default | Meaning |
|---|---|---|
| `MATURA_SMTP_HELO` | the host of the public URL | The name maturad gives the mail server (`EHLO`) |
| `MATURA_MAIL_GIVE_UP` | `72h` | How long an outage may last before waiting messages are given up (`1h` to `720h`) |
| `MATURA_INVITATIONS_PER_DAY` | `200` | Invitations a day of an organisation with a verified domain; `0`: no limit |
| `MATURA_INVITATIONS_PER_DAY_UNVERIFIED` | `50` | The same without a verified domain |
| `MATURA_PENDING_INVITATIONS` | `500` | Open invitations of an organisation; `0`: no limit |

- **A certificate from your own authority:** `trustedCA.existingSecret` is trusted by both.
- **Characters Keycloak cannot take:** the realm import puts the user and password into JSON as they are, so the
  Keycloak image refuses to start with `--import-realm` if either holds `"`, `\`, `${`, a line break or another control
  character. Create the Secret with `--from-literal`, or from a file without a trailing line break, and choose a
  password without those. If the realm already exists and you must keep such a password, set
  `keycloak.importRealm=false` and enter it in the admin console.
- **Without the chart:** the realm asks for STARTTLS unless `MATURA_KEYCLOAK_SMTP_STARTTLS=false`, or
  `MATURA_KEYCLOAK_SMTP_SSL=true` for a server that speaks TLS from the first byte. With neither, the Keycloak image
  starts with `--import-realm` only for a server on a loopback address, or in a development installation.

### Mail settings of an existing realm

Keycloak reads these values only when it first imports the realm. Changing `smtp`, or the Secret, later changes
maturad (restart it after changing the Secret) but not the realm. A realm imported by an earlier version has the
server `mailpit:1025`, which does not exist in a cluster, or your server without a login and without TLS.

Upgrade first, so that the Keycloak pods hold the new settings. Then open a shell in one
([reaching Keycloak's administration](#reaching-keycloaks-administration)), sign in with `kcadm.sh` and run:

```sh
./kcadm.sh update realms/matura $C -f - <<END
{"smtpServer": {"host": "$MATURA_KEYCLOAK_SMTP_HOST", "port": "$MATURA_KEYCLOAK_SMTP_PORT",
  "from": "$MATURA_KEYCLOAK_SMTP_FROM", "starttls": "$MATURA_KEYCLOAK_SMTP_STARTTLS",
  "ssl": "$MATURA_KEYCLOAK_SMTP_SSL", "auth": "$MATURA_KEYCLOAK_SMTP_AUTH",
  "user": "$MATURA_KEYCLOAK_SMTP_USER", "password": "$MATURA_KEYCLOAK_SMTP_PASSWORD"}}
END
```

It replaces all of the realm's mail settings, so set a display name or reply-to address again afterwards if you had
one. The shell inside the pod fills in the values, so you type no secret. If you have no mail server yet, remove the
old settings instead:

```sh
./kcadm.sh update realms/matura $C -s 'smtpServer={}'
```

To check, use **Forgot password** on the sign-in page with your own address, or the admin console's **Test
connection** (realm `matura` → Realm settings → Email; it sends to the signed-in administrator's address). A failure
is logged by the Keycloak pod.

## What the ingress publishes of Keycloak

| Path | Match | What it serves |
|---|---|---|
| `/realms/<realm>` and `/realms/<realm>/` | exact, and prefix | The sign-in realm: discovery, authorisation, token, keys, logout, device sign-in, single sign-on and social broker endpoints, SAML, the account console, links in emails |
| `/resources/` | prefix | The sign-in pages' files |

`<realm>` is the last part of the issuer (`keycloak.issuer`, default `…/realms/matura`); maturad reads that realm's
keys too. The administrator realm `master` is **not** published, nor `/admin` (the admin console and admin API),
health or metrics. The rules are standard Ingress paths with no controller's annotation. A controller that compares a
prefix as text gets no further, because both prefixes end in `/`. Disguised paths (`..`, `%2e%2e`, `;`, `//`) that a
controller might forward unchanged are refused by Keycloak itself (it accepts normalised paths only; do not set its
`http-accept-non-normalized-paths`). With your own reverse proxy, publish the same paths.

Two things are not published, as before this rule: `/.well-known/oauth-authorization-server/realms/<realm>` (OAuth
server metadata at the root; apps use the realm's `.well-known/openid-configuration`) and anything of a second realm.
To publish more, list path prefixes in `ingress.keycloak.extraPaths`:

```yaml
ingress:
  keycloak:
    extraPaths: ["/realms/partners/"]
```

Adding `/realms/`, `/realms/master/` or `/admin` there puts Keycloak's administration on the internet.

## Reaching Keycloak's administration

The ingress publishes neither the admin console and admin API (`/admin`) nor the realm `master` that administrators
sign in to. Use Keycloak's command-line tool inside a pod. Its root filesystem is read-only, so keep its settings file
in `/tmp`:

```sh
kubectl exec -it deploy/matura-keycloak -- bash
cd /opt/keycloak/bin
C="--config /tmp/kcadm.config"
./kcadm.sh config credentials --server http://localhost:6002 --realm master --user <admin> $C
```

Add `$C` to each `kcadm.sh` command on this page when you run it there.

**From your machine** (a script that calls the admin API, such as `keycloak/require_operator_second_factor.py`), forward
the port and use `http://localhost:6002` wherever this guide says `<keycloak admin URL>`:

```sh
kubectl port-forward svc/matura-keycloak 6002:6002
```

`<keycloak admin URL>` means an address that reaches `/admin` and `/realms/master`: this one, or your own restricted
route. Tried on a kind cluster on 2026-11-27: `kcadm.sh` inside the pod, and over the forwarded port the admin API and
the second-factor script.

**The admin console** (the web pages) does not work over the forwarded port: it sends its sign-in to the public
address. If you need it, publish it to your operators' network only, with a second Ingress for the Keycloak host beside
the chart's. With Traefik, reuse the `operators-only` middleware of
[the operator API](#keeping-the-operator-api-to-your-own-network) (this rule has not been tried through an ingress):

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: matura-keycloak-admin
  annotations:
    traefik.ingress.kubernetes.io/router.middlewares: default-operators-only@kubernetescrd
spec:
  ingressClassName: traefik
  tls: [{ secretName: matura-tls, hosts: [login.example.com] }]
  rules:
    - host: login.example.com
      http:
        paths:
          - path: /admin
            pathType: Prefix
            backend: { service: { name: matura-keycloak, port: { name: http } } }
          - path: /realms/master
            pathType: Prefix
            backend: { service: { name: matura-keycloak, port: { name: http } } }
```

## After installing

1. Make yourself an operator:

   ```sh
   kubectl exec deploy/matura -- /maturad operator add you@example.com --name "Your Name"
   ```

   It prints a password for the first sign-in, or with `--mail` sends you a link
   ([more](../user-guide/production.md#how-to-create-the-first-operator)). Sign in to `<publicURL>/portal/` at once:
   operators need a [second factor](#a-second-factor-for-operators), and the first sign-in sets it up. Narrow where the
   operator API can be [reached from](#keeping-the-operator-api-to-your-own-network).
   Then replace Keycloak's bootstrap administrator with a personal one
   ([inside the Keycloak pod](#reaching-keycloaks-administration)), and give the realm update an account
   ([how](#updating-an-existing-realm)), or the next upgrade fails at it.
2. Check `<publicURL>/healthz/ready` (204) and sign in at `<publicURL>/portal/`.
3. Run `matura check` with an operator's access token ([readiness](readiness.md)) and work through the gaps.
4. Set up [backups](backup.md) and [monitoring](alerts.md).

Further: [upgrading and rolling back](upgrade.md), [key rotation](key-rotation.md), [sizing](sizing.md).

## A second factor for operators

The shipped realm asks everyone who holds the operator role (`maturad.operatorRole`, `matura-operator`), directly,
through a group or through a composite role, for a second factor, whatever their organisations require
([technical specification §16.2](../spec/02-technical-specification.md#162-mfa-enforcement-step-up-and-recovery-codes)):

| How the operator signs in | What happens |
|---|---|
| Browser (password, passkey, social account) | An operator without a second factor sets up an authenticator app during the sign-in and saves recovery codes; afterwards the code (or key) is asked for |
| An organisation's identity provider | The same, with a factor Keycloak holds, whatever the identity provider asked for |
| Forgotten password | The factor is asked for before the new password; one is set up if there is none |
| Password grant | Refused (`access_denied`) without a one-time code set up; afterwards the request must carry it as `totp` |

**maturad asks too.** Every request that uses operator access must come with a token that shows the factor
(`acr` `"2"`; [technical specification §4](../spec/02-technical-specification.md#4-authentication-of-callers-to-maturad)),
or it answers 403 `operator-second-factor-required`. That also covers what Keycloak's flows leave open: a sign-in
through an organisation's identity provider, a session opened before the role was given and a token exchange all say
`"1"`. The portal then offers **Continue with your second factor**, which signs in again with `acr_values=2` (an
operator who came through an identity provider is asked for Keycloak's code a second time). Everything the person may
do as a member of an organisation works without it. `MATURA_OPERATOR_SECOND_FACTOR` (chart:
`maturad.operatorSecondFactor`) is `required` or `off`; a new installation needs no setting and requires it, an
upgraded one has it off until you set it ([below](#an-existing-realm)). Set `off` if your own Keycloak does not say
`acr` `"2"` after a second factor: its flows need Keycloak's level-of-authentication condition with level 2, as the
shipped realm's have.

**`off` turns the operators' factor off on both sides.** Keycloak's Matura sign-in steps ask maturad, so with `off`
an operator signs in with a password (or passkey, or social account) alone and is not made to set a factor up; an
existing realm needs [the realm update](#updating-an-existing-realm) once for operators who sign in through an
organisation's identity provider. A factor an operator set up themselves is still asked for. maturad logs a warning at
start-up, `matura check` reports the gap, and the operator dashboard says "Operators sign in without a second factor".
No API changes this setting.

**Passkeys or security keys instead of an authenticator app.** Start Keycloak with
`--spi-authenticator--matura-second-factor--enrol-action=webauthn-register` (and
`--spi-authenticator--matura-mfa-policy--enrol-action=webauthn-register` for a realm with the older flows; with the
chart, list them in `keycloak.extraArgs`), and keep
that required action enabled (admin console → Authentication → Required actions) before you disable **Configure OTP**.
If the action that enrols a factor is disabled or misspelt, everyone who needs a second factor and has none is refused
at sign-in, with a message naming the action; Keycloak's log says the same at start-up.

Nobody is locked out of the browser while that action is enabled: an operator without a factor is led through setting one up. **Do that as soon as
the role is given**: until then, whoever knows the password (or can reset it by email) can set up their own. A session
that was open before the role was given is not asked again; end it (admin console → Users → the user → Sessions). An
operator who lost every factor uses a recovery code; without one, a Keycloak administrator deletes the credential
(Users → the user → Credentials) and the next sign-in sets up a new one.

### Signing in from the command line

```sh
export MATURA_URL=https://id.example.com
matura login          # opens your browser; asks for your second factor
matura doctor         # address, clocks, sign-in, operator role, second factor, versions: what is wrong and how to fix it
matura logout
```

`matura login` signs you in as yourself with the realm's public client `matura-cli` (authorisation code with PKCE, back to
a port of `127.0.0.1`) and keeps the sign-in in `matura/<host>.json` in your configuration directory (`~/.config`, on macOS
`~/Library/Application Support`, on Windows `%AppData%`), readable by you only. The commands of `matura` renew it as they use it; it ends when Keycloak's
session does (30 minutes without use, unless you changed the realm). `MATURA_TOKEN` and `MATURA_DEV_USER` win over it. On
a server without a browser use `matura login --no-browser --port 8765` through `ssh -L 8765:127.0.0.1:8765`. A realm
imported earlier needs [the update](#updating-an-existing-realm) once: until then Keycloak answers "Client not found".

### Scripts and CI

`matura`, `scripts/backup.sh --report` and your own scripts send `MATURA_TOKEN` as a bearer token. Give each job an
**operator token** of its own: an operator makes it from their own sign-in (with the second factor), it reaches only
the routes of the scopes it was given, lives at most 90 days (the default), and stops at once when revoked. A leaked
CI variable is then that job's few routes until the token is revoked, not an operator.

In the portal: **Installation** → **Operator tokens** → **New token**. The token is shown once. Or by the API:

```sh
matura login          # as an operator
matura token create --name "release pipeline" --scope apps:write,readiness:read --token-file ./token
```

The token (`mop_` and 43 characters) is written to the file, which only you can read, and never printed; maturad keeps
only its hash. Put it in your CI's secret store as `MATURA_TOKEN` and delete the file. `--expires-in 720h` sets an
earlier end. (The API: `POST /admin/v1/operator-tokens`.) The scopes:

| Scope | Reaches |
|---|---|
| `apps:write` | `PUT /admin/v1/apps/{slug}` (`matura app apply`), app roles, app secrets and webhooks (`:rotate-secret` included) |
| `evidence:write` | `POST /admin/v1/evidence` (`scripts/backup.sh --report`), any kind but `app-conformance` |
| `app-conformance:<app slug>` | `POST /admin/v1/evidence` of kind `app-conformance` for that app only (the conformance kit's `--report-to`); one scope per app |
| `readiness:read` | `GET /admin/v1/readiness` (`matura check`), `GET /admin/v1/evidence`, `GET /admin/v1/stats` |
| `tenants:read` | the organisation list and plans, and an organisation's record, placements, bindings, entitlements, usage, security policy, owner invitation and sign-up link counts |
| `tenants:write` | suspending, resuming, restoring and deleting organisations; plans; an organisation's name and security policy; disconnecting its own portal |
| `service-instances:write` | database servers and service instances, assigning them to organisations, and an operator's word that an app's data is gone (`:data-deleted`, without overriding a hold) |
| `data:read`, `data:write` | an app's data map, its runs and isolation checks: reading them, and asking for a plan, a check or an isolation check |
| `data-logins:write` | registering, testing and removing an app's read-only check login (`matura data login`); removing it while organisations' deletions depend on it needs a person |
| `keys:rewrap` | `GET /admin/v1/keys` and `POST /admin/v1/keys:rewrap` |
| `audit:read` | the installation log: `GET /admin/v1/audit`, `audit:verify`, `audit/export` and the list of its destinations |

No token reaches anything else: it never makes or manages tokens, people's accounts or their import, support access,
owner invitations, billing, the assistant's settings or the installation log's destinations, and never acts as a
member of an organisation (its members, apps, audit log). There it answers 403 `operator-token-scope`, naming the
scope a route needs. An unknown, expired or revoked token answers 401, and wrong guesses count against the address
as wrong app secrets do. What a token does is recorded with the actor kind `operator-token` and the token's id; its
making, first use and revocation are in the installation log (`operator_token.created`, `.used_first`, `.revoked`).
`matura token list` lists the tokens (never the tokens themselves), `matura token revoke ID` revokes one, and readiness reports those nothing has used for 30 days (`install-operator-tokens`). An installation
holds at most 100 live ones; make the next before one expires.

**A person's sign-in instead.** A job can also sign in as an account of its own that holds the operator role, through
a client that allows the password grant, sending the account's one-time code. Its token can do everything an operator
can, and the password, the client secret and the authenticator key together are the account: a script holding all
three has no second factor in any practical sense. Prefer an operator token. If you must:

```sh
kcadm.sh config credentials --server <keycloak admin URL> --realm master --user <admin>
kcadm.sh create clients -r matura -s clientId=matura-scripts -s enabled=true -s publicClient=false \
  -s secret="$CLIENT_SECRET" -s standardFlowEnabled=false -s directAccessGrantsEnabled=true \
  -s 'protocolMappers=[{"name":"audience matura-api","protocol":"openid-connect","protocolMapper":"oidc-audience-mapper","config":{"included.client.audience":"matura-api","access.token.claim":"true"}}]'
```

Sign that account in once in a browser (`<publicURL>/portal/`), choose "Unable to scan?" on the authenticator page and
keep the shown key in your CI's secret store: it is what generates the codes. Then, for each token:

```sh
CODE=$(oathtool --totp --base32 "$TOTP_KEY")          # or any RFC 6238 generator: SHA-1, 6 digits, 30 seconds
export MATURA_TOKEN=$(curl -fsS <keycloak URL>/realms/matura/protocol/openid-connect/token \
  -d grant_type=password -d client_id=matura-scripts -d client_secret="$CLIENT_SECRET" \
  -d username="$OPERATOR_EMAIL" --data-urlencode password="$OPERATOR_PASSWORD" -d totp="$CODE" | jq -r .access_token)
```

A code works once: wait for the next 30-second step before asking for another token with it. A token lives five
minutes.

**A client's service account is not an operator.** It signs in with the client secret alone, so maturad refuses it
operator access even when it holds the role (403 `operator-service-account`): a script signs in as an account of its
own, as above. An installation that has to use one sets `MATURA_OPERATOR_SERVICE_ACCOUNTS=on`
(`maturad.operatorServiceAccounts: true` in the chart); `matura check` then reports it. A client that scripts or
people sign in through for operator work needs Keycloak's default client scopes `basic` and `profile` (a new client
has them): maturad tells a person's token by its `sid` and `preferred_username`
([technical specification §4](../spec/02-technical-specification.md#4-authentication-of-callers-to-maturad)).

**Upgrading with a service account in use:** its operator calls stop with this version. Move the job to an account of
its own first, or set the setting before you upgrade (older versions ignore it).

### An existing realm

Keycloak imports the realm file only once, so an installation made before this has no such rule until you add it.
Nothing changes by upgrading alone. In this order:

1. Upgrade maturad, then the Keycloak image. The realm's flows must be the current ones
   ([updating them](sso.md#updating-a-realm-imported-earlier)).
2. Run the check. It changes nothing, and names each operator without a second factor:

   ```sh
   KC_ADMIN_USER=<admin> KC_ADMIN_PASSWORD=<password> \
     python3 keycloak/require_operator_second_factor.py --url <keycloak admin URL>     # --role if yours differs
   ```
3. Have each of them set one up (`<keycloak URL>/realms/matura/account` → Account security → Signing in → Set up
   Authenticator application), and change scripts that use the password grant to send `totp` ([above](#scripts-and-ci)).
4. Run it again with `--apply`, then sign the operators out so that open sessions end.
5. Have maturad ask for the factor too: set `MATURA_OPERATOR_SECOND_FACTOR=required` (chart:
   `maturad.operatorSecondFactor: required`) and restart it. Do this last: the password grant says `acr` `"2"` only
   with the Keycloak image of this release, and the browser only with the current flows. To check before you do, sign in
   with a one-time code and decode the access token: it must hold `"acr":"2"`. Setting it back to `off` undoes it.

By hand instead: in the admin console, realm `matura` → Authentication, open each **Matura sign-in policy** step's
settings (in `matura browser`, `matura post broker login`, `matura reset credentials` and `matura direct grant`) and
set **Second factor for role** to `matura-operator`; and in `matura sso post login` add the conditional sub-flow
`matura sso operator` as the realm file `keycloak/realm/matura-realm.json` has it (condition "user role"
`matura-operator`, the second-factor challenge, then **Matura second factor enrolment**). With your own Keycloak
(drop-in mode), the rule exists only if your flows use Matura's steps; otherwise require the factor with Keycloak's own
conditional OTP.

## Keeping the operator API to your own network

Allow `/admin/v1` (the operator API) and `/portal/operator` (the operator pages) only from the addresses your
operators work from. This is the gateway's job; maturad has no setting for it. With Traefik, add an
[IPAllowList middleware](https://doc.traefik.io/traefik/reference/routing-configuration/http/middlewares/ipallowlist/)
and a second Ingress for the same host beside the chart's. Traefik prefers the longer rule, so these two paths take
precedence over the chart's `/`. Tested on 2026-11-27 with Traefik 3.8.0 on a kind cluster:

```yaml
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: operators-only
  namespace: default                 # the release's namespace
spec:
  ipAllowList:
    sourceRange:
      - 203.0.113.0/24
      - 2001:db8::/48
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: matura-operator-only
  namespace: default
  annotations:
    # <namespace>-<middleware name>@kubernetescrd (an underscore instead of the "-" between them if your Traefik has
    # safeNaming on)
    traefik.ingress.kubernetes.io/router.middlewares: default-operators-only@kubernetescrd
spec:
  ingressClassName: traefik
  tls: [{ secretName: matura-tls, hosts: [id.example.com] }]
  rules:
    - host: id.example.com
      http:
        paths:
          - path: /admin/v1
            pathType: Prefix
            backend: { service: { name: matura, port: { name: http } } }   # the release's maturad Service
          - path: /portal/operator
            pathType: Prefix
            backend: { service: { name: matura, port: { name: http } } }
```

It needs Traefik's Kubernetes custom resources (the `Middleware` kind), which its Helm chart installs. A refused
address gets 403.

Behind plain nginx (in front of maturad's Service):

```nginx
location /admin/v1/        { allow 203.0.113.0/24; deny all; proxy_pass http://matura:6001; }
location /portal/operator  { allow 203.0.113.0/24; deny all; proxy_pass http://matura:6001; }
```

The gateway must see the real client address (for a Traefik behind a load balancer, `externalTrafficPolicy: Local` on
its Service or the PROXY protocol; behind another proxy, the middleware's `ipStrategy`), and match paths after
normalising them. Check from an address outside the list that `curl -i https://id.example.com/admin/v1/stats` answers
403 from the gateway.

What this does **not** cover:

- Operators also act through tenant routes under `/v1/tenants` (creating a tenant, renaming and deleting one, its
  entitlements, usage, placements and security policy), which every member's portal uses too; they stay reachable.
- `/portal/operator` is a page of the single-page portal: blocking it stops the address being opened, not the portal's
  own navigation. The protection is that every call those pages make to `/admin/v1` is refused.
- Keycloak's administration (`/admin` and the realm `master`) is separate; the chart's ingress
  [publishes neither](#what-the-ingress-publishes-of-keycloak). Keep any route you add to them just as narrow.
- Jobs that call `/admin/v1` (CI running `matura check` or `matura app apply`, backup reports) need an allowed address.

## Rotate the old `matura-admin` secret

Installations whose realm was imported by an earlier chart or Compose file have the development secret
`matura-admin-development-secret-0001` on the `matura-admin` client, **whatever secret you configured**: the realm
file used a placeholder form that Keycloak does not resolve. Anyone who can reach Keycloak can use it to manage users,
clients and identity providers. Set your own at once (Keycloak admin console → realm `matura` → Clients →
`matura-admin` → Credentials, or the commands below), put the same value in `keycloakClientSecret`, restart maturad,
and check the realm's users, clients and identity providers for changes you did not make. A realm imported by an
earlier version kept no events, so it holds no record of who used the old secret;
[turn them on](#sign-in-events-in-an-existing-realm) now.

```sh
CID=$(kcadm.sh get clients -r matura -q clientId=matura-admin --fields id --format csv --noquotes)
kcadm.sh update "clients/$CID" -r matura -s "secret=$NEW_SECRET"
```

The same applies to the realm's [mail settings](#mail-settings-of-an-existing-realm).

## Sign-in events

The shipped realm keeps, for 90 days, who signed in and out, failed sign-ins (of people and of clients), tokens refused
after a sign-in (`CODE_TO_TOKEN_ERROR`: an organisation's portal refusing someone who is not a member, say),
registrations, changes of passwords and second factors, and administrators' actions (which resource, by whom, from
where; not what was set, which could hold secrets). Read them in the admin console (realm `matura` → Events), with
`kcadm.sh get events -r matura` and `kcadm.sh get admin-events -r matura`, or from Keycloak's log, which also carries
the failures. They take space in Keycloak's database; change how long they stay in the realm settings.

Matura's event listener `matura-events` (in Matura's Keycloak image, listed in the realm's event listeners) also sends
each sign-in, failed sign-in and sign-out to maturad, which records it in the audit log as `user.signed_in`,
`user.sign_in_failed` (with Keycloak's error code, and `stage: token` for a refused token) or `user.signed_out`, with
the person, the client and the address Keycloak saw:

- in the log of the organisation the sign-in was for, when the person is an active member of it;
- otherwise in the log of each organisation of theirs that has the client's app enabled, or whose own portal the client
  is; a sign-in to the installation's portal (`matura-console`) or command line (`matura-cli`), and a sign-out that names
  no client, is recorded in
  every organisation the person belongs to;
- otherwise, and for an account maturad does not know (a mistyped address, say), in the installation log only.

So organisations' owners and admins read their members' sign-ins in their own audit log and its export and stream,
kept as long as the rest of their log. Failed sign-ins are recorded about ten a minute per account (bursts of 20), and
for unknown accounts per address and in all, so that guessing at the sign-in page cannot fill the log; Keycloak's own
store still has every one. The listener never makes a sign-in wait for maturad: it sends from queues in the
background, sign-ins and sign-outs before failures. While maturad is away it keeps the events (10,000 of each sort in
each Keycloak pod) and sends them again until they are ten minutes old; an event whose answer was lost can then be
recorded twice. What does not fit, grows too old or is refused is dropped, and Keycloak's log says how many and why, at
most once a minute. maturad records how many never reached it as `signin.events_lost` in the installation log and in the
metric `matura_signin_events_lost_total`. Events still waiting when a Keycloak pod stops are lost without a count. The
listener uses `MATURA_URL` and `MATURA_INTERNAL_TOKEN`, which Keycloak has already for the token mapper.

### Sign-in events in an existing realm

An installation whose realm was imported by an earlier version records nothing until you turn events on, and sends no
sign-ins to maturad until its realm lists `matura-events`. `keycloak/update_realm.py --apply`
([updating an existing realm](#updating-an-existing-realm)) adds the listener and the newer event types to a realm that
keeps events. For a realm that keeps none, run this once ([in a Keycloak pod](#reaching-keycloaks-administration)),
with Matura's Keycloak image of this release running. It replaces the realm's list of event listeners: add any of
your own to it.

```sh
./kcadm.sh update realms/matura $C -s eventsEnabled=true -s eventsExpiration=7776000 \
  -s 'eventsListeners=["jboss-logging","matura-events"]' -s adminEventsEnabled=true -s adminEventsDetailsEnabled=false \
  -s 'attributes.adminEventsExpiration=7776000' \
  -s 'enabledEventTypes=["LOGIN","LOGIN_ERROR","LOGOUT","CODE_TO_TOKEN_ERROR","CLIENT_LOGIN_ERROR","REGISTER","IDENTITY_PROVIDER_LOGIN","IDENTITY_PROVIDER_LOGIN_ERROR","RESET_PASSWORD","RESET_PASSWORD_ERROR","UPDATE_PASSWORD","UPDATE_TOTP","REMOVE_TOTP","UPDATE_CREDENTIAL","REMOVE_CREDENTIAL","FEDERATED_IDENTITY_LINK","FEDERATED_IDENTITY_LINK_ERROR","REMOVE_FEDERATED_IDENTITY","REMOVE_FEDERATED_IDENTITY_ERROR"]'
```

## Upgrading Keycloak from 26.4 to 26.8

The image moves to Keycloak 26.8. Back up the `keycloak` database first, and read Keycloak's
[upgrading guide](https://www.keycloak.org/docs/latest/upgrading/index.html) for what applies to settings you added
yourself. Shut every Keycloak pod down before the new ones start
(`--set keycloak.updateStrategy=Recreate` for this upgrade): 26.8 does not support a rolling upgrade from older releases.

The realm is imported only once, so an existing `matura` realm needs two changes by hand, after the new version has
started. Without the first, maturad's session, MFA, SSO, agent and app-client calls fail with 401; without the
second, creating an agent or an app's client fails with 403. Agents and app clients also need the realm-management
roles `view-clients` and `manage-clients` on the service account `service-account-matura-admin`, as the realm file
gives it.

```sh
kcadm.sh config credentials --server <keycloak admin URL> --realm master --user <admin>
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
kcadm.sh config credentials --server <keycloak admin URL> --realm master --user <admin>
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

## The internal API

Keycloak asks maturad about every token and sign-in over `/internal/v1`, with `internalToken`. The chart keeps that
off the public side: maturad serves it on port 6007 only (`MATURA_INTERNAL_ADDR`), behind the Service
`<release>-matura-internal` (`matura-internal` for a release called `matura`). The ingress, and anything else you point
at the public Service (port 6001), gets 404 for it. The network policy opens 6007 to the chart's Keycloak pods and to
`internalAPI.allowFrom`. Check from outside, which must print 404:

```sh
curl -s -o /dev/null -w '%{http_code}\n' -X POST https://id.example.com/internal/v1/mfa-policy
```

Never point an ingress or a public load balancer at port 6007. With `networkPolicy.enabled=false`, or a network plugin
that does not enforce policies, any pod in the cluster can reach it and only the token protects it.
`internalAPI.onPublicPort=true` serves it on the public port too; it is for
[upgrades](upgrade.md#the-internal-api-moves-to-its-own-port) only.

Matura's Keycloak image does not start without `MATURA_INTERNAL_TOKEN` of at least 32 characters: its extension could
ask maturad nothing, and every sign-in would fail. When it cannot ask for another reason (a wrong `MATURA_URL`, a token
that is not maturad's, a network policy), sign-ins fail with "unavailable" and Keycloak's log names the reason once a
minute, in a line with `Matura:` at `ERROR`.

A new Keycloak pod starts only once a maturad answers on port 6007 (init container `wait-for-maturad`), so while no
maturad runs, restarted Keycloak pods wait.

## Drop-in mode: your own Keycloak

Set `keycloak.enabled=false` and `keycloak.issuer=https://your-keycloak/realms/<realm>`. The realm needs what the
shipped one (`keycloak/realm/matura-realm.json`) has: the public client `matura-console`, the audience `matura-api` in
its tokens, the operator role, and the confidential client `matura-admin` with a service account holding the
`realm-management` roles `view-users`, `manage-users`, `view-identity-providers`, `manage-identity-providers`,
`view-clients` and `manage-clients`. Give maturad that client's secret as `keycloakClientSecret`: without it the
session, second-factor and single sign-on endpoints answer 503. Install the Matura extension
jar (`make keycloak-ext`) in that Keycloak's `providers/` (the extension is built for Keycloak 26.8), set `MATURA_URL`
and `MATURA_INTERNAL_TOKEN` there, give the `matura-admin` client the `kc-admin-api` default client scope, set the
realm's allowed protocol mapper types for client administrators to `matura-token-mapper`, and add
the Matura token mapper to the clients of apps that use Matura. For the organisation chooser, register its required
action ([above](#adding-the-organisation-chooser-to-an-existing-realm)). Existing users keep signing in as before; they join
tenants when invited or added. maturad calls the admin API (`/admin/realms/<realm>`) at the issuer's address; when
that path is not open to the pods, set `keycloak.adminURL` to an address where it is (Keycloak's base URL, without
`/realms/…`), and `trustedCA.existingSecret` if a private authority signed its certificate.

**Reaching the [internal API](#the-internal-api).** Your Keycloak's `MATURA_URL` must lead to port 6007 of the
internal Service, not to the public URL, and the network policy must name it in `internalAPI.allowFrom`; until both are
done it cannot issue tokens that need Matura.

- **Keycloak in the same cluster:** `MATURA_URL=http://<release>-matura-internal.<namespace>.svc:6007`, and allow its
  pods:

  ```yaml
  internalAPI:
    allowFrom:
      - namespaceSelector: { matchLabels: { kubernetes.io/metadata.name: identity } }
        podSelector: { matchLabels: { app: keycloak } }
  ```

- **Keycloak outside the cluster:** the port speaks plain HTTP and carries the token and people's data, so put TLS in
  front of it on a private route: an internal gateway or a second, private ingress controller with a rule to the
  internal Service (`MATURA_URL=https://matura-internal.corp.example.com`), reachable from your Keycloak's addresses
  only, and its pods in `internalAPI.allowFrom`. Over a network that is already private and encrypted (a VPN), a
  private load balancer will do: `internalAPI.service.type=LoadBalancer` with your provider's "internal" annotation in
  `internalAPI.service.annotations`, and the source addresses maturad's pods see in `allowFrom` (`ipBlock`; behind a
  load balancer these are often the nodes' addresses). A certificate of a private authority goes into Keycloak's
  truststore.

## Fine-grained permissions (OpenFGA, optional)

Off by default; maturad's permission endpoints then answer 501. To turn them on, either run OpenFGA with the chart:

```sh
  --set openfga.enabled=true \
  --set openfga.datastore.existingSecret=openfga-db \     # key uri: postgres://openfga:…@db:5432/openfga
  --set openfga.presharedKeySecret=openfga-key            # key key: openssl rand -hex 32
```

or point maturad at an OpenFGA you run yourself with `--set openfga.url=http://openfga.example:6004`. OpenFGA runs
two replicas against its own Postgres database (an init container runs `openfga migrate`); a network policy lets
only maturad reach it. Not every network plugin enforces such policies, so outside `env=development` the chart requires
the key: without one, any pod that reaches OpenFGA can read and change every permission. `openfga.datastore.engine=memory` is for throwaway test installs (one replica; maturad writes
its facts again when the store disappears, but tuples apps wrote are lost). How tenants and apps share the store:
[technical specification §18](../spec/02-technical-specification.md).

## Client addresses behind the ingress

Set `trustedProxies` to the addresses or CIDR ranges your ingress controller connects from (often the cluster's pod
network). With `ingress.enabled` outside `env=development` the chart refuses to render without it:

```sh
  --set 'trustedProxies={10.244.0.0/16}'
```

maturad (`MATURA_TRUSTED_PROXIES`) and Keycloak (`KC_PROXY_TRUSTED_ADDRESSES`) then believe `X-Forwarded-For` from those
addresses only. Without it, tenant IP allow-lists and the audit log see the ingress pod, and every client shares one
rate-limit budget. List only addresses that clients cannot connect from directly. If your ingress hands each client's
own address to the pods (a pass-through that keeps the source address), set `ingress.directClientAddresses=true`
instead. Behind a proxy that is not the chart's ingress, set `trustedProxies` too: the chart cannot check that one, but
maturad counts requests it did not believe (`matura_untrusted_forwarded_requests_total`), and the readiness control
[`install-trusted-proxies`](readiness.md#install-trusted-proxies) fails when it sees them and trusts no proxy.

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

## The in-product assistant

Operators choose the assistant's model on **Installation › Assistant**: Anthropic, OpenAI, or a local model on any
server that speaks the OpenAI Chat Completions format (Ollama, vLLM, llama.cpp). The page stores the provider, the
address, the model and the API key (sealed with the installation's key, never shown again); it starts turned off, so
nothing connects to a model until an operator turns it on. Every replica follows a change within 10 seconds.

Turning it on, privacy and the providers: [the assistant guide](assistant.md).

`assistant.enabled: false` (Compose: `MATURA_COMPOSE_ASSISTANT=off` in `deploy/compose/.env`) removes the assistant from the installation, whatever
the page says: only `GET /v1/assistant` answers, with `{"enabled": false}`, and no model connection is ever made. Its
limits stay settings of maturad (`maturad.extraEnv`):

| Setting | Default | Meaning |
|---|---|---|
| `MATURA_ASSISTANT` | empty | `off` removes the assistant; empty lets the page decide |
| `MATURA_ASSISTANT_RATE_USER` | `10/minute,200/day` | messages one person may send |
| `MATURA_ASSISTANT_MAX_TOOL_CALLS` | `12` | tool calls in one answer |
| `MATURA_ASSISTANT_TURN_TIMEOUT` | `120s` | how long one answer may take (5s to 30m) |
| `MATURA_ASSISTANT_MAX_OUTPUT_TOKENS` | `4000` | tokens the model may write in one answer |
| `MATURA_ASSISTANT_MAX_INPUT_TOKENS` | `150000` | tokens the model may read in one answer, over all its requests (at least 1000) |
| `MATURA_ASSISTANT_MAX_TURNS` | `16` | answers one replica works on at the same time; one organisation has at most a quarter of them while there are others |
| `MATURA_ASSISTANT_TENANT_SHARE` | `25` | percent of the daily token budget one organisation may use while there are others (1 to 100; no effect without a budget) |
| `MATURA_ASSISTANT_DAILY_TOKEN_BUDGET` | `0` (none) | tokens the whole installation may use in a day (UTC) |
| `MATURA_ASSISTANT_RETENTION_DAYS` | `30` | days a conversation is kept after its last message; `0` keeps it an hour |

With `networkPolicy.egress.enabled`, a model server at a private address (a local model in the cluster) must be listed
in `networkPolicy.egress.maturadTo`. A hosted provider is a public address and needs nothing. Answers stream as
server-sent events: an ingress that buffers responses must not buffer `/v1/tenants/*/assistant/conversations/*/turns`
(maturad sends `X-Accel-Buffering: no` for nginx).

## Logs

maturad writes JSON lines to standard output. Each request is one `request` line with `request_id` (also in the
`X-Request-Id` response header and the audit log), `route`, `status`, `duration_ms`, `tenant` and the caller; paths,
query strings, tokens and bodies are never written. Successful health probes are left out
([technical specification §9.3](../spec/02-technical-specification.md)).

## Restricting traffic

By default every pod in the cluster can reach maturad's port 6001 and Keycloak's port 6002, the latter with Keycloak's
admin API, which the ingress does not publish; and maturad and Keycloak may connect anywhere. Both can be narrowed. The
rules need a network plugin that enforces NetworkPolicies, and **have not been tried on such a cluster**.

**Who may connect** (recommended). `networkPolicy.ingressFrom` lists the NetworkPolicy peers that may reach 6001 and
6002: your ingress controller's namespace, and apps that call Matura or Keycloak from inside the cluster (token keys,
token exchange, the API). maturad and Keycloak reach each other whatever it lists. `kubectl port-forward` and the
kubelet's probes are unaffected on the usual plugins.

```yaml
networkPolicy:
  ingressFrom:
    - namespaceSelector: { matchLabels: { kubernetes.io/metadata.name: traefik } }
```

**Where they may connect** (recommended; off by default). With `networkPolicy.egress.enabled`, maturad and Keycloak
may reach DNS (port 53), each other, maturad the chart's OpenFGA, public addresses, and what you list. Public means
everything outside `networkPolicy.egress.privateCIDRs`: the private (RFC 1918 and `fc00::/7`), carrier-grade and
link-local ranges. If your cluster's pod or service ranges lie outside those, add them (the value replaces the list, so
repeat the defaults). So a tenant's identity provider or webhook cannot lead into your network or to a cloud metadata
address. The realm update's Job then reaches DNS and Keycloak only. The migration Job and OpenFGA are not limited.

```yaml
networkPolicy:
  egress:
    enabled: true
    maturadTo:                                   # peers; all ports
      - ipBlock: { cidr: 10.20.0.0/24 }          # Postgres, the mail server, registered database servers and Valkey
    keycloakTo:
      - ipBlock: { cidr: 10.20.0.0/24 }          # Keycloak's database and the mail server
```

List everything maturad or Keycloak reaches at a private address, or it stops working:

- **maturad:** its database (and pooler), the mail server, registered database servers and Valkey instances, OpenBao or
  Vault, an OpenFGA or (drop-in mode) a Keycloak of your own, a private endpoint of a cloud key service, private
  targets in `MATURA_OUTBOUND_ALLOW`, the assistant's model server when it is a local one, and the issuer's address
  where it resolves to a private one.
- **Keycloak:** its database, the mail server, identity providers inside your network.
- **Cloud identities** use link-local addresses, which are excluded: EKS Pod Identity `169.254.170.23/32` (IPv6
  `fd00:ec2::23/128`); the metadata service for GKE and Azure managed identity `169.254.169.254/32` (some GKE clusters
  need `169.254.169.252/32`; see Google's documentation). Add them to `maturadTo` only.

Cluster plugins differ in whether an `ipBlock` matches pods; for a database or mail server that runs in the cluster,
name it with a `namespaceSelector` (and `podSelector`).

## Private registries and installs without internet access

`imagePullSecrets` (for example `[{ name: regcred }]`) goes to every pod and the migration Job.
`global.imageRegistry` points every image at a mirror: it replaces the registry in each repository, or is put before one
that names none. The chart pulls four images:

| Image | Value | Mirrored as, with `global.imageRegistry: mirror.example.com` |
|---|---|---|
| maturad (also the migration Job) | `image` | `mirror.example.com/marunsct/maturad` |
| Keycloak with Matura's extension | `keycloak.image` | `mirror.example.com/marunsct/matura-keycloak` |
| OpenFGA (only with `openfga.enabled`) | `openfga.image` | `mirror.example.com/openfga/openfga` |
| Python, for the [realm update](#updating-an-existing-realm) | `keycloak.realmUpdate.image` | `mirror.example.com/python` |

The tags of OpenFGA and Python in `values.yaml` carry their digests; copy them with a tool that keeps digests (`skopeo copy --all`,
`crane copy`). maturad and Keycloak have no published digests before a release: build them
([above](#before-you-install)), push them, and pin yours as `tag: "<tag>@sha256:<digest>"`. Check what a release would
pull with `helm template … | grep 'image:'`. The cluster, PostgreSQL, the mail server and any key service are yours.

## What the chart sets up

- Pods (maturad, the Jobs, Keycloak and OpenFGA) run as non-root with a read-only root filesystem, no
  capabilities and the runtime-default seccomp profile. Keycloak writes to `emptyDir` volumes only.
- maturad, Keycloak and OpenFGA have readiness and liveness probes, spread their replicas across nodes and zones
  (where it can: `ScheduleAnyway`) and have a pod disruption budget that lets a drain take one pod at a time
  (`podDisruptionBudget.maxUnavailable`; `minAvailable` instead blocks drains when it equals the replica count).
- `priorityClassName` applies to every pod; `maturad`, `keycloak`, `openfga`, `database.migrate` and `keycloak.realmUpdate` take `podLabels`
  and `podAnnotations`; `keycloak.extraEnv`, `keycloak.extraArgs`, `keycloak.affinity` and `openfga.extraEnv` add to
  those components. `nodeSelector` and `tolerations` apply to all, `affinity` to maturad and the migration Job.
- The chart refuses setting names it does not know, and values of the wrong kind (`values.schema.json`).
- Network policies allow only the HTTP ports, maturad's [internal API](#the-internal-api) (6007) from Keycloak,
  Keycloak's cache port between Keycloak pods, and OpenFGA from maturad. maturad's metrics port (6006) is reachable from the `monitoring` namespace only; change that with
  `networkPolicy.metricsFrom` (a list of NetworkPolicy peers). [Restricting traffic](#restricting-traffic) narrows the
  rest.
- The metrics port is on a headless Service of its own, `<release>-matura-metrics` (`matura-metrics`), not on the
  public Service, so a `service.type=LoadBalancer` does not publish it. A scrape configuration of your own that used
  the public Service's port 6006 has to use this one.
- With `ingress.enabled`, outside `env=development`, `ingress.tls` must list both hosts.
- `autoscaling.enabled` adds a CPU-based autoscaler; `metrics.serviceMonitor.enabled` scrapes `/metrics` on port 6006
  (`MATURA_METRICS_ADDR`) with the Prometheus Operator, under the same `job` as before (the maturad name).
- `metrics.prometheusRule.enabled` adds alert rules and `metrics.grafanaDashboard.enabled` a Grafana dashboard, both
  off by default ([monitoring](alerts.md)).

`deploy/test.sh` checks the chart, and `scripts/ci/chart-cluster.sh` installs and upgrades it on a small cluster in every CI run.
Backups: [backup.md](backup.md).
