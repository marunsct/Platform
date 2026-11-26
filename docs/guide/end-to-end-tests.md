# End-to-end tests

One command builds the Compose stack from your checkout, runs the whole product against it and removes it again:

```sh
scripts/e2e.sh          # or: make e2e
```

It needs Docker with Compose, Node 24, [uv](https://docs.astral.sh/uv/) and curl, on Linux (the conformance checker is
built in Docker and runs on the host). The first run downloads Chromium and builds the images.

| Stage | Command alone | What it proves |
|---|---|---|
| Portal browser tests ([Playwright](../../e2e/tests)) | `scripts/e2e.sh portal` | Keycloak sign-in and sign-out; every page for an owner, an admin and a member without console errors or refused requests; what an operator who is not a member sees; agent secrets (create, rotate, deactivate, delete, and the secrets really working); SCIM tokens and group mappings; invitations through to a new account; single sign-on through `matura-mockidp`; confirmations and one-time dialogs |
| Scripts | `scripts/e2e.sh scripts` | sign-up and invitation with the claims of the app's token (`e2e_invite_signup.mjs`); second factors, sessions and tenant SSO (`e2e_identity.py`); the Python SDK following the change feed (`e2e_python_sdk.py`) |
| Conformance | `scripts/e2e.sh conformance` | [`matura-conformance`](conformance.md) against a small app written on the Python SDK (`e2e/fixtures/notes_app.py`); needs no stack |

Arguments after `portal` go to Playwright, for example `scripts/e2e.sh portal scim --headed`.

## The stack it uses

It is its own Compose project (`matura-e2e`) on its own ports, so it runs beside the development stack (`make up`):

| Port | Service |
|---|---|
| 27001 | maturad (`MATURA_AUTH=oidc`; the Python SDK stage restarts it with `dev`) |
| 27002 | Keycloak |
| 27003 | Mailpit |
| 27004 | OpenFGA |
| 27005 | `matura-mockidp` ([e2e/compose.yaml](../../e2e/compose.yaml); it signs in whoever asks) |
| 27008, 27009 | the conformance stage's sample app and token issuer |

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

Without `MATURA_E2E_PSQL` the single sign-on test is skipped: a domain is verified through DNS, which a test cannot
publish, so it marks the domain verified in the database.

## When something fails

Playwright keeps a trace and a screenshot of each failed test in `e2e/test-results/`
(`npx playwright show-trace <trace.zip>`), and the script saves the stack's logs to `e2e/test-results/compose.log`.

The browser tests use the portal that `maturad` embeds (`internal/portal/dist`), which is what ships: after changing
`web/portal`, run `make portal` before them.

A browser test fails on any console error, page error or HTTP status of 400 or more that it did not declare with
`problems.expectHttp` or `problems.expectPageError`. Two are expected: the 404 that means an organisation has no
identity provider yet, and a script error on Keycloak 26.8's own registration page.
