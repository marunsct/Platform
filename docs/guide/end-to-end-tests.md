# End-to-end tests

One command builds the Compose stack from your checkout, runs the whole product against it and removes it again:

```sh
scripts/e2e.sh          # or: make e2e
```

It needs Docker with Compose, Node 24, [uv](https://docs.astral.sh/uv/) and curl, on Linux (the conformance checker is
built in Docker and runs on the host). The first run downloads Chromium and builds the images.

| Stage | Command alone | What it proves |
|---|---|---|
| Portal browser tests ([Playwright](../../e2e/tests)) | `scripts/e2e.sh portal` | Keycloak sign-in and sign-out; every page for an owner, an admin and a member without console errors or refused requests; what an operator who is not a member sees; agent secrets (create, rotate, deactivate, delete, and the secrets really working); SCIM tokens and group mappings; invitations through to a new account; single sign-on through `matura-mockidp`; confirmations and one-time dialogs; the organisation chooser inside sign-in (axe, keyboard, no JavaScript); the portal's Organisations page and switcher; the sample app switching organisation |
| Scripts | `scripts/e2e.sh scripts` | sign-up and invitation with the claims of the app's token (`e2e_invite_signup.mjs`); second factors (operators' included, and adding that rule to an earlier realm), sessions and tenant SSO (`e2e_identity.py`); which organisation a token is for, and the chooser (`e2e_organisations.py`); the Python SDK following the change feed (`e2e_python_sdk.py`) |
| Linked services | `scripts/e2e.sh jobs` | a sample FastAPI and Celery app (`e2e/fixtures/jobs_app.py`; web, worker and beat in containers) on the Compose file's `valkey` profile and Postgres, with Keycloak's tokens, for two organisations: each one's tasks run in its own data, one cannot ask after another's, beat's entry runs for both, a suspended organisation's waiting task is not run, and Valkey refuses the app's user nothing (`e2e_jobs.py`; maturad in development authentication) |
| Conformance | `scripts/e2e.sh conformance` | [`matura-conformance`](conformance.md) against a small app written on the Python SDK (`e2e/fixtures/notes_app.py`), and its level 3 checks against a sample with a cache and Celery tasks (`conformance_jobs_app.py`) on a Valkey container: the honest one passes, the one told to leak fails the right checks; needs no stack |
| Quick start | `scripts/e2e.sh quickstart` (not part of the whole run) | `make quickstart`'s stack ([quickstart.yaml](../../deploy/compose/quickstart.yaml), project `matura-e2e-quickstart`): its three people sign in with their passwords, the sample app `examples/fastapi` signs Ben in and out, and a restart of maturad seeds nothing again |
| Examples | `scripts/e2e.sh examples` (not part of the whole run; CI job `e2e-examples`) | the five apps of [`examples/`](../../examples), each in its own image, registered with `matura app apply`, on a stack of their own (project `matura-e2e-examples`). In each web app: sign-in, a cookie no script reads, switching organisation without leaving the app, a second factor for deleting, a role taken away that ends with the next token, and a sign-out that ends Keycloak's session without the browser. Two tabs renew one session across the end of its token, and an old copy of the cookie does not sign the person out. The MCP server's agent, for itself and for a person |

Arguments after `portal` and `examples` go to Playwright, for example `scripts/e2e.sh portal scim --headed`, or
`scripts/e2e.sh examples -g Express` for one app. In the examples' stack the four web apps' access tokens live 40 seconds,
so that the tests see them end.

## The stack it uses

It is its own Compose project (`matura-e2e`) on its own ports, so it runs beside the development stack (`make up`):

| Port | Service |
|---|---|
| 27001 | maturad (`MATURA_AUTH=oidc`; the Python SDK and linked-services stages restart it with `dev`; the script exports `MATURA_COMPOSE_AUTH`, so `deploy/compose/.env` does not change a run) |
| 27002 | Keycloak |
| 27003 | Mailpit |
| 27004 | OpenFGA |
| 27005 | `matura-mockidp` ([e2e/compose.yaml](../../e2e/compose.yaml); it signs in whoever asks) |
| 27006 | a second `matura-mockidp`, the SAML identity provider |
| 27007 | the sample app's pages, for the browser tests of choosing an organisation; the quick start's sample app |
| 27008, 27009 | the conformance stage's sample app and token issuer |
| 27010 | the sample FastAPI and Celery app of the linked-services stage |
| 27011, 27012 | the conformance stage's Valkey and the address the checker gives its sample for it |
| 27020 to 27024 | the examples: FastAPI, Go, MCP, Next.js and Express |

| Variable | Effect |
|---|---|
| `E2E_PORT_BASE` | moves the ports (default 27000) |
| `E2E_PROJECT` | Compose project name; its containers and **volumes** are removed before and after the run |
| `E2E_KEEP=1` | leaves the stack running, to look at it or to run tests again |
| `E2E_INSTALL_DEPS=1` | also installs Chromium's system packages (CI runners; needs root) |
| `PLAYWRIGHT_BROWSERS_PATH` | where browsers are kept (default `e2e/.browsers`) |

With a kept stack, run Playwright directly:

```sh
E2E_KEEP=1 scripts/e2e.sh portal
cd e2e && PLAYWRIGHT_BROWSERS_PATH=$PWD/.browsers \
  MATURA_E2E_PSQL="docker exec -i matura-e2e-postgres-1 psql -U postgres -d matura" npx playwright test sso
```

The sample app's test needs the app, which the script stops when it ends; without `MATURA_E2E_NOTES` it is skipped.

Without `MATURA_E2E_PSQL` the single sign-on test is skipped: a domain is verified through DNS, which a test cannot
publish, so it marks the domain verified in the database.

## SDK database routing and cache helpers

`scripts/e2e-routing.sh` (CI job `sdk-routing`) is separate from the stack above. It builds `maturad`, starts a Postgres
of its own (port 27532) and runs `maturad` against it with the server registered for platform-managed storage. For each
SDK, in `shared`, `schema` and `database` mode: the Python migration helper migrates every tenant (suspended ones are
skipped; the plan's `statement_timeout` does not cut a migration short); sessions are routed and see their tenant's rows
only; an extension resolves; `TenantSync` fills every tenant's contract tables from the real snapshot and feed, each
storage holding its own tenants only, while one database refuses connections and one tenant is suspended (the others go
on, both miss nothing), by webhook events too, and a newly provisioned storage gets its full copy; a token's rows are
written under row-level security; a
suspended tenant is refused and, once resumed, served again without a failed login; and a load in all three modes runs
through three password changes with no failed request.

It also starts a Valkey server and a cluster of one node (ports 27533 and 27534) and, for each SDK on both, checks the
cache helpers against the users the Valkey driver made, with two tenants in each mode (`scripts/e2e_sdk_cache.py`): the
same names give each tenant its own keys; a tenant with a user of its own is refused every other's keys and channels; a
published message reaches its own tenant only; a suspended tenant is refused and served again; and passwords replaced in
place fail no request. `ROUTING_VALKEY_IMAGE` chooses the engine (Valkey 9 by default; Valkey 8 and Redis 7 work too).

On the single server it first runs `matura.celery` with Celery's own worker, beat and command line, logged in as the
user the driver made (`scripts/e2e_sdk_jobs.py`): canvas, retries, remote control, revoke, events, redelivery after a
lost worker and after the visibility timeout, refusals and suspension, password replacement, and that the server refused
the user nothing and no key left the app's key space.

It needs Docker, uv, Node 24 and,
unless Go is installed, a Go image; Linux. `ROUTING_SKIP="go typescript"` runs the Python SDK alone, `valkey` in it
leaves the cache checks out; the script's
header lists the other settings.

## When something fails

Playwright keeps a trace and a screenshot of each failed test in `e2e/test-results/`
(`npx playwright show-trace <trace.zip>`), and the script saves the stack's logs to `e2e/test-results/compose.log`. The
examples' stage also prints the end of each app's log.

The browser tests use the portal that `maturad` embeds (`internal/portal/dist`), which is what ships: after changing
`web/portal`, run `make portal` before them.

A browser test fails on any console error, page error or HTTP status of 400 or more that it did not declare with
`problems.expectHttp` or `problems.expectPageError`: each test declares the refusals it provokes. Two recur: the 404
that means an organisation has no identity provider yet, and a script error on Keycloak 26.8's own registration page.
