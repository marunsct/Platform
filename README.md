# Matura

**Make any open-source app enterprise-ready.** Add one SDK, run Matura beside your app, and get the multi-tenancy,
SSO, access control, audit, privacy and readiness features business buyers ask for. Matura never runs your app and
never phones home: everything is open source and stays on your infrastructure.

> **Status: 1.0 is not released yet.** The software below is built and tested in this repository. No images, chart or
> SDK packages are published, so you build them from source. It has not been load tested, installed on a production
> Kubernetes cluster as part of release testing, or penetration tested. Open work:
> [launch-readiness plan](docs/plan/22-launch-readiness-plan.md). Changes: [CHANGELOG.md](CHANGELOG.md).

## What it gives an app

| You get | How |
|---|---|
| Sign-up, sign-in, social sign-in, passkeys, MFA, password policy, sessions | Keycloak 26.8 with Matura's extension |
| Tenants, workspaces, invitations, bulk and imported users, per-app roles | `maturad`, the control plane (Go, PostgreSQL with row-level security) |
| Enterprise SSO per tenant (OIDC, SAML) with domain verification, and SCIM 2.0 | [SSO](docs/guide/sso.md), [SCIM](docs/guide/scim.md) |
| Fine-grained permissions ("can edit this document") | OpenFGA, optional |
| Customer portal, operator API, access reviews | [portal](docs/guide/portal.md) at `/portal/` |
| Audit log with a hash chain per organisation, streamed to a SIEM; checkable outside the server | [`matura audit verify`](docs/user-guide/operators.md#how-to-show-the-audit-log-was-not-rewritten) |
| Per-tenant encryption keys, key-encryption key in a KMS (adapters not yet verified against live accounts) | [key rotation](docs/guide/key-rotation.md) |
| Metering, quotas, entitlements, export to Stripe, Lago or OpenMeter | [billing](docs/guide/billing.md) |
| Agent identity: delegated tokens, consent, oversight records | [agents](docs/guide/agents.md) |
| Readiness controls, evidence, trust page, policy templates | [readiness](docs/guide/readiness.md). Matura adds controls and evidence; auditors decide compliance |
| Data placement per tenant: shared tables, schema or database | [designing apps](docs/guide/designing-apps-for-matura.md) |
| SDKs for Python, TypeScript and Go; contract SQL and a conformance kit for any other language | [guides](docs/guide/README.md) |
| Helm chart, backups with restore tests, metrics, alerts and a dashboard | [Kubernetes](docs/guide/kubernetes.md), [backups](docs/guide/backup.md), [monitoring](docs/guide/alerts.md) |

## Try it on your machine

**For development only.** You need Git, `make` and Docker with Compose; the first build takes some minutes.

```sh
git clone https://github.com/marunsct/Platform matura && cd matura
make quickstart
```

| Open | Sign in as | Password |
|---|---|---|
| http://localhost:6001/portal/ the portal, as operator | `olga@quickstart.test` | `quickstart-olga-1` |
| http://localhost:6001/portal/ the portal, as owner of Acme | `ana@quickstart.test` | `quickstart-ana-1` |
| http://localhost:6010 the sample app Notes, as a member | `ben@quickstart.test` | `quickstart-ben-1` |
| http://localhost:6003 every email Matura sends | | |

These passwords are public. The quick start listens on this computer only. Never put it on a network.

**What to try**, each person in a private window: as Ben, sign in to Notes; as Ana, invite someone and read the mail at
:6003; as Olga, look at the installation. The app's code: [examples/fastapi](examples/fastapi/README.md). Next:
[more to try, and other ports](docs/user-guide/getting-started.md), then [connect an app](docs/user-guide/developers.md).
`make quickstart-down` stops it and deletes its data.

### For API tests, without passwords

Here sign-in is simulated: maturad believes the headers that say who you are.

**With Docker**: `make up` starts maturad on port 6001, Keycloak on 6002 (admin / admin, realm `matura`), Mailpit on
6003 and OpenFGA on 6004, on this computer only; `make down` stops them.

**Without Docker** (Git, the Go version in `go.mod`, PostgreSQL 16): maturad and the portal alone, without Keycloak,
email and OpenFGA. In bash or zsh:

```sh
export MATURA_TEST_PGPORT=55432                                    # a PostgreSQL of its own, in /tmp/matura-test-pg
eval "$(scripts/test-postgres.sh)"
psql "$MATURA_TEST_DATABASE_URL" -f deploy/compose/init-db.sql     # the first time only: the roles and the database

db="localhost:$MATURA_TEST_PGPORT/matura?sslmode=disable"
export MATURA_ENV=development MATURA_AUTH=dev MATURA_PUBLIC_URL=http://localhost:6001
export MATURA_HTTP_ADDR=127.0.0.1:6001 MATURA_METRICS_ADDR=127.0.0.1:6006
export MATURA_DATABASE_URL="postgres://matura_app:matura-app-dev@$db"
export MATURA_MIGRATE_DATABASE_URL="postgres://matura_owner:matura-owner-dev@$db"
export MATURA_KEK=bWF0dXJhLWRldmVsb3BtZW50LW9ubHkta2V5LTAwMDE=     # public: for development only
go run ./cmd/maturad                                               # migrates the database, then serves
```

**Then, in a second terminal**, register an app, create an organisation and enable the app for it.

```sh
M=http://localhost:6001
until curl -sf $M/healthz/ready; do sleep 2; done

ME=(-H 'X-Matura-Dev-User: 0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d11' -H 'X-Matura-Dev-Email: ana@acme.test'
    -H 'Content-Type: application/json')

# as an operator: register an app from its manifest
curl -sX PUT $M/admin/v1/apps/notes "${ME[@]}" -H 'X-Matura-Dev-Operator: true' -d '{
  "slug": "notes", "name": "Notes",
  "auth": {"redirect_uris": ["http://localhost:8000/callback"], "public_client": true},
  "roles": [{"name": "admin", "permissions": ["*"]}, {"name": "reader", "permissions": ["note.read"]}],
  "default_role": "reader", "owner_role": "admin",
  "tenancy": {"modes": ["shared"], "managers": ["app"]}}'

# as a person: create an organisation, keep its id, and enable the app
ACME=$(curl -sX POST $M/v1/tenants "${ME[@]}" -d '{"slug": "acme", "name": "Acme"}' | sed 's/^{"id":"\([^"]*\)".*/\1/')
curl -sX PUT "$M/v1/tenants/$ACME/apps/notes" "${ME[@]}"
```

**Sign in** at http://localhost:6001/portal/: the form **Sign in as a test user** is filled in with the person of the
commands above. Click **Continue**. You should see the overview of Acme, with you as its owner. Tick **Installation
operator** to see the operator's pages too.

**Without Docker, stop it** with Ctrl-C and `scripts/test-postgres.sh stop`; its data is in `/tmp/matura-test-pg`.

## Install it for real

On Kubernetes, with your own PostgreSQL (CI tests 16 and 18; 16 is recommended), a mail relay, an ingress with TLS and two host names (for example
`id.example.com` and `login.example.com`). You need `kubectl`, Helm, Docker and a container registry.

```sh
# 1. build and push the two images, tagged by commit: a tag that is used again leaves old pods on old images
export REGISTRY=registry.example.com/you TAG=$(git rev-parse --short HEAD)
docker build -t "$REGISTRY/maturad:$TAG" .
docker build -t "$REGISTRY/matura-keycloak:$TAG" -f keycloak/Dockerfile .
docker push "$REGISTRY/maturad:$TAG" && docker push "$REGISTRY/matura-keycloak:$TAG"

# 2. create the databases, their roles and the four Secrets: docs/guide/kubernetes.md, "Before you install";
#    and matura-tls, the certificate of the two host names (from cert-manager, or kubectl create secret tls)

# 3. install, with your own names, and in trustedProxies the addresses your ingress controller connects from
#    (often the cluster's pod network): only what they say about a client's address is believed
helm install matura deploy/helm/matura \
  --set image.repository="$REGISTRY/maturad" --set-string image.tag="$TAG" \
  --set keycloak.image.repository="$REGISTRY/matura-keycloak" --set-string keycloak.image.tag="$TAG" \
  --set publicURL=https://id.example.com --set keycloak.hostname=https://login.example.com \
  --set database.existingSecret=matura-db --set secrets.existingSecret=matura-secrets \
  --set keycloak.database.existingSecret=keycloak-db --set keycloak.adminSecret=keycloak-admin \
  --set ingress.enabled=true --set ingress.className=traefik \
  --set ingress.maturad.host=id.example.com --set ingress.keycloak.host=login.example.com \
  --set 'trustedProxies={<CIDR of your ingress controller pods>}' \
  --set 'ingress.tls[0].secretName=matura-tls' --set 'ingress.tls[0].hosts={id.example.com,login.example.com}' \
  --set smtp.addr=smtp.example.com:587 --set smtp.from=no-reply@example.com
```

If the mail server asks for a login, put `user` and `password` in a Secret and add
`--set smtp.existingSecret=<its name>`.

4. Follow [After installing](docs/guide/kubernetes.md#after-installing): make yourself an operator, check the
   installation, set up backups and monitoring.

The [Kubernetes guide](docs/guide/kubernetes.md) explains every setting, how to use your own Keycloak and how to turn
on OpenFGA. Keep the key-encryption key somewhere safe: without it stored secrets cannot be read, from the database or
from a backup.

**Supported browsers**, for the portal and the sign-in pages: Chrome and Edge 123, Firefox 128 and Safari 17.5, or newer.

## Documentation

| For | Start at |
|---|---|
| App developers | [Designing an app for Matura](docs/guide/designing-apps-for-matura.md), [integration contract](docs/spec/03-app-integration-contract.md), SDKs: [Python](sdk/python/README.md), [TypeScript](sdk/typescript/README.md), [Go](sdk/go/README.md) |
| Operators | [All guides](docs/guide/README.md), [upgrading](docs/guide/upgrade.md) |
| API | [OpenAPI document](api/openapi.yaml) |
| Design | [Specifications](docs/spec/README.md), [decisions](docs/adr/README.md), [product definition](docs/plan/16-product-definition.md) |
| Contributors | [CONTRIBUTING.md](CONTRIBUTING.md), then [HANDOVER.md](HANDOVER.md) |
| Coding agents | adding Matura to an app: [docs/integrate](docs/integrate/README.md); working on Matura: [AGENTS.md](AGENTS.md); an index of the guides: [llms.txt](llms.txt) |
| Security reports | [SECURITY.md](SECURITY.md) |

## Licence

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE). Bundled components must use an OSI-approved licence;
see [ADR 0002](docs/adr/0002-licence-policy.md).
