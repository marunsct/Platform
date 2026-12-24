# 22. Launch-readiness review and improvement plan

*Written 2026-11-26 from an end-to-end review of branch `launch-readiness`. Sections 1 to 8
describe the state at that review. Status: see [section 10](#10-status).*

## 1. Verdict

Matura is not ready for an enterprise launch. The design is sound and most of the foundations hold up under review
(section 7), but the review found defects that let one tenant or one agent harm another tenant, the installation or
a user's account (S1 to S6), defects that lose audit or billing data (R1 to R3), and a deployment path that ships a
known admin secret and a portal build that is missing four pages (S11, T3). Sections 3 to 6 list 62 work items in the
order they should be done.

Phase 0 and Phase 1 are launch blockers. Phase 2 is required before the first production customer. Phase 3 is
required before calling it 1.0.

## 2. What was reviewed and how

### 2.1 Branch state

`main` is not the full product. The review ran on a local branch, `launch-readiness`, which merges:

| Source | Content |
|---|---|
| `main` (bc5770e) | everything up to the 2026-10-18 end-to-end run |
| `origin/portal-agents-scim-audit` | 17 commits, migrations 0016 to 0023: key management, revocation, billing, access reviews, AI oversight, new portal pages |
| `port-6000-series` | the move to ports 6001 to 6006 |
| `origin/claude/project-thread-hr0gkg` | the account-move handover note |

Three merge conflicts were resolved (`docs/spec/02-technical-specification.md`, `internal/api/readiness_test.go`,
`HANDOVER.md`) and two leftover `8080` references were changed to `6001` (`cmd/matura/importcmd.go`,
`docs/handover/2026-10-18-account-move.md`).

Branches `origin/claude/project-thread-nhbr1g` and `origin/claude/project-thread-wirnvh` are fully merged into `main`
and can be deleted. The review session had no push credentials, so they are still on the remote.

### 2.2 Method

- Four independent read-only code reviews: API authentication, authorization and tenant isolation; cryptography,
  secrets, data lifecycle and background workers; deployment and operations; portal and SDKs.
- A test baseline on `launch-readiness` (section 2.3).
- The reviewer's reading of the code was re-checked by a second reading for the items marked **V** in the tables
  below. Items marked **R** were traced by one reviewer only. No finding was reproduced with a running exploit, so the
  first step of every security item is a failing test that demonstrates it.
- Not reviewed: the Keycloak Java extension beyond its build wiring, `internal/conformance`, the AgentCanvas
  integration, performance under load, and behaviour against live cloud KMS or billing accounts.

### 2.3 Test baseline

| Suite | Result |
|---|---|
| `go build`, `go vet`, `gofmt` | clean |
| `go test -race ./...` | passes on a trust-auth Postgres; `TestDBServers` and `TestPlatformManagedPlacements` fail on a password-auth Postgres (item T1) |
| Go SDK | passes |
| TypeScript SDK | 75 of 75 pass; `npm audit` clean |
| Python SDK | 36 pass, 7 skipped (the Postgres tests, which need `MATURA_TEST_DATABASE_URL`) |
| Portal | typecheck clean, 21 of 21 tests pass, builds; `npm audit` reports `seroval` (moderate) |
| `govulncheck` | 37 reachable vulnerabilities; those inspected are all in the Go 1.24 standard library, fixed in Go 1.25.x |
| `helm lint`, `helm template` | pass |

Statement coverage is low where it matters most: `internal/placement` 2.4%, `internal/store` 12.6%, `internal/mail`
16.3%, `internal/events` 28.9%, `internal/keycloak` 56.8%, `internal/billing` 57.4%. (`internal/api` tests exercise
the store through HTTP, so the store figure understates real coverage.)

### 2.4 Building and testing without a local Go

`make test` starts a throwaway Postgres (`scripts/test-postgres.sh`, in Docker) and runs every Go test. It needs the
Go release that `go.mod` names. Without a local Go, run the same tests in the image `golang:<that release>`, with
`MATURA_TEST_DATABASE_URL` pointing at a Postgres superuser.

Do not run `npm run build` in `web/portal` while Go tests are running: the build rewrites `internal/portal/dist`,
which the Go build embeds.

## 3. Phase 0: put the repository in a shippable state

Do these first; every later item assumes them.

| ID | Item | Where | Done when |
|---|---|---|---|
| B1 | Open a pull request from `launch-readiness` into `main` and merge it, so `main` is the product. Then delete the remote branches `claude/project-thread-nhbr1g`, `claude/project-thread-wirnvh`, `claude/project-thread-hr0gkg`, `portal-agents-scim-audit` and the local `port-6000-series`. | repository | `git branch -a --no-merged main` is empty |
| T1 | **V.** Two tests register the test Postgres as a database server with the made-up admin password `s3cret-value`, so they pass only when the server accepts any password. CI's service container uses password auth, so CI fails as written. Take the password from `MATURA_TEST_DATABASE_URL`, and for the "never returned" assertion check for that real value. | `internal/api/operator_test.go:44-47`, `internal/api/placements_test.go` | the suite passes with the command in 2.4 |
| T2 | **V.** Move to a supported Go. Go 1.24 has been out of support since February 2026; the 37 `govulncheck` findings are fixed in 1.25.x. Use the newest supported release, in `go.mod`, `sdk/go/go.mod`, `Dockerfile` and CI. Bump `golang.org/x/crypto` and the other indirect modules while there. | `go.mod:3`, `sdk/go/go.mod`, `Dockerfile:2` | `govulncheck ./...` reports no reachable vulnerabilities |
| T3 | **V.** Rebuild the portal and commit `internal/portal/dist`. The committed bundle predates the Agents, Directory sync, Audit log and Single sign-on pages, so `maturad` ships without them. Run `npm audit fix` for `seroval` first. | `web/portal`, `internal/portal/dist` | the bundle contains the string `Directory sync`; item C1 keeps it true |
| T4 | **R.** CI runs Go only and has never run (no runners; see doc 21 §6). Add jobs for: portal typecheck, test, build and a check that the build equals the committed `dist`; TypeScript SDK tests; Python SDK tests with Postgres; `mvn package` for the Keycloak extension; `helm lint` and `helm template`; `govulncheck`; `docker build`. Pin actions by commit SHA and add a top-level `permissions: contents: read`. | `.github/workflows/ci.yml` | every job is green on the Phase 0 pull request |

## 4. Phase 1: security defects (launch blockers)

Each item starts with a test that fails on today's code.

### 4.1 Tenant isolation and authorization

| ID | Sev. | Defect | Where | Fix | Done when |
|---|---|---|---|---|---|
| S1 | Critical | **V.** Bring-your-own-key hands the installation's cloud identity to a tenant. A tenant owner (any signed-in user can create a tenant) sets the key provider's `endpoint` (AWS, Google) or `key_url` (Azure, any https host) to their own server; the probe in `SetProvider` sends the installation's bearer token or signed request there. Non-2xx bodies up to 1 MB are echoed in the 422, and redirects are followed, so internal URLs are readable. Only when `MATURA_BYOK_PROVIDERS` is set. | `internal/secrets/customer.go:52-87`, `internal/secrets/providers.go`, `internal/store/tenantkeys.go:403-419`, `internal/api/keys.go:85-106` | Ignore `endpoint` in tenant config. Pin hosts: `*.vault.azure.net` and `*.managedhsm.azure.net`, the fixed Google and AWS KMS hosts. Disable redirects on these clients. For Vault Transit, refuse private, loopback and link-local addresses at dial time (S5's dialer). Return a generic error and log the provider body. | a test with a tenant-supplied `endpoint` or foreign `key_url` gets 422 and the fake server receives no request |
| S2 | Critical | **V.** Delegated (`act`) and agent tokens are not bound to their tenant and are accepted on personal endpoints. `tenantAccess` never compares the path tenant with the token's tenant. An agent holding a delegated token for user U can call `DELETE /v1/me` and erase U's account, export U's data, end U's sessions, accept invitations, create tenants, and read U's other tenants. An agent's own token can create a tenant and become its owner (against spec §20.3). | `internal/api/server.go:547-588`, `internal/api/privacy.go:144`, `internal/api/sessions.go:130`, `internal/api/handlers.go:36`, `internal/api/consents.go:18` | In `tenantAccess`, when the principal is an agent or has an actor, require the path tenant to equal the token's tenant. Apply the existing person-only guard to every `/v1/me` mutation and export, `POST /v1/tenants` and `POST /v1/invitations:accept`. | table-driven test: a delegated token and an agent token get 403 on each of those routes and on another tenant's routes |
| S3 | High | **V.** Any user can take over account-wide controls of a user who belongs to no company tenant. `addMember` adds any existing user by email or id as an active member with no consent; `GovernsUser` then treats the tenant as governing that user because they have no other company membership. The attacker can reset the victim's second factors, sign them out and list their session IP addresses. Victims include operators and newly registered users. `addMember` also reveals whether an email has an account. | `internal/api/handlers.go:324-362`, `internal/store/sso.go:379-395`, `internal/api/sessions.go:214-330` | Decide (section 8, D1): either restrict direct `addMember` to operators and SCIM and route everyone else through invitations, or keep it and make it create a pending invitation. Base governance on a verified domain or on the tenant having created the account, never on the absence of other memberships. | a second tenant cannot reset MFA for, sign out or list sessions of a user it added by email |
| S4 | High | **V.** Operators can grant themselves support access. `PATCH /v1/tenants/{tid}` is an operator route and exempts operators from the owner check on `support_access`; the following support-access request is then auto-approved. The spec says the tenant's owners decide. | `internal/api/handlers.go:107-111`, `internal/api/server.go:530`, `internal/store/support.go:107` | Accept a `support_access` change only from a tenant owner. | an operator `PATCH` of `support_access` gets 403 and the tenant's setting is unchanged |
| S5 | Medium | **R.** Audit sink URLs allow blind request forgery with a result oracle. Only "https, no userinfo" is checked; `last_status` and the dial or certificate error text are returned to the tenant admin. | `internal/store/appcreds.go:164-170`, `internal/store/auditsinks.go:55,107`, `internal/audit/stream.go:106-114` | One shared outbound HTTP client for all tenant-supplied URLs (audit sinks, webhooks, Vault Transit, database-server tests if tenants can reach them) with a `net.Dialer.Control` hook that refuses non-public addresses, a redirect limit of zero, and an operator allow-list for private targets. Store generic error classes. | a sink at `https://127.0.0.1` or `https://169.254.169.254` is refused at delivery; the tenant sees `unreachable` only |
| S6 | High | **V.** The idempotency store keeps one-time secrets in clear text for 24 hours. The portal sends `Idempotency-Key` on every POST; the stored response body contains SCIM bearer tokens, agent client secrets, app and webhook secrets, temporary passwords and invitation links. The table has no row-level security. Replays are keyed on the user, not the actor, and are served before `tenantAccess` runs. | `internal/api/idempotency.go:74-97`, `internal/store/idempotency.go:68`, migration 0003 | Do not store the body when the response has `Cache-Control: no-store` (those handlers already set it); answer a replay of such a request with 409 and a clear problem type. Include the actor in the key. Run the replay after authorization. | after creating a SCIM token with an `Idempotency-Key`, `idempotency_key` holds no row containing the token |
| S7 | Medium | **R.** `maturad` starts normally when its runtime database role bypasses row-level security (a superuser, a `BYPASSRLS` role, or the owner URL reused). | `internal/store/migrate.go:61-68`, `cmd/maturad/main.go:56` | Outside development, refuse to start when `rolsuper OR rolbypassrls` is true for `current_user`, or when the role owns the tenant tables. Add the same check to `matura check`. | start-up test with a superuser URL and `MATURA_ENV=production` fails with a clear message |
| S8 | Medium | **R.** Invitation links and temporary passwords stay in clear text in `email_outbox.body_text` after sending, and rows are never pruned. A database or backup read gives live invitation links. | `internal/store/mail.go:30,54-58` | Clear `body_text` and `body_html` when a row reaches `sent` or `failed`; prune rows older than 30 days. | after the mailer sends, the row has no body; a prune test passes |
| S9 | Medium | **R, unverified exploit.** Temporary-password invitations let any self-made tenant admin create a Keycloak account for an unregistered email with a password the admin knows, and send mail to an arbitrary `deliver_to`, 500 per bulk call. `AcceptInvitation` and `FindUserByEmail` match on email without requiring `email_verified`. | `internal/api/invitations.go:281`, `internal/store` invitation and user lookups | Allow temporary passwords only for addresses in a domain the tenant has verified, or only by operators (section 8, D1). Require `email_verified` wherever an email identifies an account. | a tenant without a verified domain gets 403 on a temporary-password invitation |
| S10 | Medium | **R.** No in-process rate limit on unauthenticated or credential-checking routes: `/v1/sso/discover` (maps a domain to a tenant), `/invitations/preview`, HTTP Basic for apps, SCIM bearer. | `internal/api/server.go` | A token-bucket limiter keyed on client address and on credential id (`golang.org/x/time/rate` is already a dependency); 429 with `Retry-After`. | a burst test gets 429; legitimate SCIM sync rates are unaffected |

### 4.2 Deployment secrets

| ID | Sev. | Defect | Where | Fix | Done when |
|---|---|---|---|---|---|
| S11 | Critical | **V.** A documented Kubernetes install imports the `matura-admin` Keycloak client (manage users, clients and identity providers) with a secret printed in the repository. The realm falls back to `matura-admin-development-secret-0001`, the chart marks the secret optional, and the install guide omits it. | `keycloak/realm/matura-realm.json:48`, `deploy/helm/matura/templates/keycloak.yaml:69`, `docs/guide/kubernetes.md:18` | Remove the fallback from the realm (Compose sets the variable explicitly). Make the key required in both deployments. Document it. | `helm template` without the secret fails; the realm file contains no default secret |
| S12 | High | **V.** Chart-generated secrets change on every `helm upgrade` (`randAlphaNum` on each render), so `maturad` and Keycloak disagree on the internal token and the client secret drifts from the imported realm. | `deploy/helm/matura/templates/secrets.yaml:28-29` | Reuse the existing Secret with `lookup`, or require explicit values or `existingSecret` and `fail` otherwise. Add a `checksum/secrets` pod annotation. | two consecutive `helm upgrade` runs leave the Secret unchanged |
| S13 | High | **R.** The production realm is the development realm: `matura-console` redirect URIs are localhost only (portal sign-in fails on a real host), the demo client `agentcanvas` with `localhost:7777` ships, and the Google and GitHub providers default to `set-me`. Operators are told to hand-edit JSON. | `keycloak/realm/matura-realm.json:69-110`, `deploy/helm/matura/templates/keycloak.yaml:14`, `docs/guide/kubernetes.md:49` | Template redirect URIs and web origins from `publicURL` (realm import supports `${env.X}`); move the demo client to a Compose-only overlay; leave social providers out unless configured. | a chart install with `publicURL=https://id.example.com` signs in to the portal with no manual realm edit |
| S14 | High | **R.** Production accepts `http://localhost` URLs: `MATURA_PUBLIC_URL` defaults to `http://localhost:6001` and `Validate` does not check it; the chart renders `env: production` with localhost URLs. | `internal/config/config.go:72,119-160`, `deploy/helm/matura/values.yaml` | Outside development require https and a non-loopback host for the public URL and issuer; `fail` in the chart when `publicURL` is unset. | config test and `helm template` both fail on a localhost production URL |
| S15 | Medium | **R.** Every `maturad` replica holds the database owner credentials (`MATURA_MIGRATE_DATABASE_URL`), which weakens the split that row-level security depends on. | `deploy/helm/matura/templates/maturad.yaml:52-53` | Run migrations from a pre-install and pre-upgrade Job (`maturad migrate` subcommand); runtime pods get the runtime URL only. | the runtime pod spec has no owner URL |
| S16 | Medium | **R.** The Compose stack runs `MATURA_AUTH=dev` and Keycloak `admin/admin` published on all interfaces, so anyone on the network is an operator. | `deploy/compose/compose.yaml:27-28,72,87` | Bind every published port to `127.0.0.1`; say in the file header that it is for development only. | `docker compose config` shows `127.0.0.1:` on every port |

## 5. Phase 2: reliability and data correctness

| ID | Sev. | Defect | Where | Fix | Done when |
|---|---|---|---|---|---|
| R1 | High | **V.** One tenant's unreadable audit sink stops audit streaming for every tenant. `DueAuditSinks` fails the whole batch when one sink secret does not open. Tenant deletion destroys the tenant's keys but leaves its sinks enabled, so this happens after any deletion with a sink; a tenant can also cause it by making its own key server refuse. | `internal/store/auditsinks.go:163-167`, `internal/audit/stream.go:86-89`, `internal/store/lifecycle.go:203-211` | On a per-sink open error, mark that sink failed (or disabled when the key is destroyed) and continue. Disable sinks in `FinishDeletedTenants`. | test: tenant A deleted with a sink, tenant B's sink still receives events |
| R2 | High | **V.** Billing export can skip usage permanently. The exporter's cursor is `seq > cursor`, and `seq` is a `bigserial` assigned at insert, not at commit; a long transaction's rows fall behind the cursor. | `internal/store/migrations/0020_metering_billing.sql`, `internal/store/metering.go:420-434` | Assign the export sequence in commit order the way the outbox sequencer does, or export only rows older than the oldest in-flight transaction. | concurrency test: a slow 1,000-event transaction and a fast one both reach the provider |
| R3 | High | **R.** Billing export has no poison handling: any permanent 4xx (a meter with no match at Stripe or Lago, one bad row in a batch) blocks the cursor for all tenants and meters. | `internal/billing/billing.go:100-107,161,277-297` | On a non-retryable 4xx, record the row in a dead-letter table, raise a metric and advance. Operator endpoint to list and replay. | a rejected row does not stop later rows |
| R4 | High | **R.** A slow tenant key server can exhaust the connection pool: the key-management call (10 s timeout) runs inside a store transaction, with no single-flight on a cache miss. Same shape in `provider()` and `rewrapAll`. | `internal/store/tenantkeys.go:142,196-212,502-506` | Read the row in the transaction, unwrap after it closes, single-flight per tenant and key version. | with a tarpit key server and 50 concurrent requests, other tenants' requests still succeed |
| R5 | High | **V.** Unauthenticated memory growth through metrics: a series is created for every distinct unmatched path. | `internal/metrics/metrics.go:49-67,101-111` | Label with the router's matched pattern (`r.Pattern`), and `unmatched` when there is none. | 10,000 requests to random paths create one series |
| R6 | Medium | **R.** The audit streamer and the webhook relay deliver serially, so one slow receiver delays every tenant; in the relay it also delays sequencing. | `internal/audit/stream.go:90-94`, `internal/events/relay.go:110-116` | A bounded worker pool with a per-receiver time budget; keep per-receiver ordering. | a receiver that takes 10 s does not delay another tenant's delivery beyond 1 s |
| R7 | Medium | **R.** Tenant export builds the whole audit chain in memory before checking the size cap; a very large chain crashes the leader, and the export is retried every 15 minutes. | `internal/store/exports.go:166,177,337-350` | Stream-encode and stop when the running size passes `MaxExportBytes`; mark the export failed after a bounded number of attempts. | an export over the cap fails cleanly with constant memory |
| R8 | Medium | **R.** The mailer can hang for ever: `Send` ignores its context and `smtp.SendMail` has no deadline. The mail leader keeps its advisory lock, no replica takes over, and shutdown hangs. | `internal/mail/mail.go:35,54` | Dial with a timeout, set a connection deadline, then `smtp.NewClient`. | a stalled SMTP server test returns within the deadline |
| R9 | Medium | **R.** No panic recovery, no access log, and the request id is not in log lines. A handler panic drops the connection and prints a plain-text stack. | `cmd/maturad/main.go:41`, `internal/api/server.go` | Recovery middleware returning problem+json 500; one structured access-log line per request with request id, route pattern, status, duration, tenant and principal. | a panicking test handler returns 500 problem+json and logs one structured line |
| R10 | Medium | **R.** Rollouts can drop requests: readiness does not fail during shutdown and the chart has no `preStop`. A metrics listener bind failure is only logged. | `cmd/maturad/main.go:201,224-228`, `deploy/helm/matura/templates/maturad.yaml` | Fail readiness on SIGTERM, wait a few seconds, then shut down; add `preStop` sleep; treat a metrics bind failure as fatal. | a rolling restart under load returns no connection errors |
| R11 | Medium | **R.** Backups miss the OpenFGA database; the backup guide says there are two databases. | `scripts/backup.sh:35`, `docs/guide/backup.md:3` | Add `openfga` to the default set and to the restore test. | the restore test verifies a tuple written before the backup |
| R12 | Low | **R.** Migration 0016 drops and re-adds a CHECK constraint on `audit_event` without `NOT VALID`, scanning the table under an exclusive lock while every write waits. | `internal/store/migrations/0016_directory_actor.sql` | It is unreleased, so edit it: `ADD ... NOT VALID`, then `VALIDATE CONSTRAINT`. Write the rule into `CONTRIBUTING.md`. | migration review checklist exists |
| R13 | Low | **R.** Crypto-shredding does not clear cached tenant keys on other replicas for up to the cache lifetime, and expired entries are never evicted. | `internal/store/lifecycle.go:180-186`, `internal/store/tenantkeys.go:192` | Sweep expired entries; re-check key status on a cache hit for export and destroy paths. Document the window. | unit test for eviction |
| R14 | Medium | **R.** The chart cannot set trusted proxies, so behind an ingress the client address is the ingress pod: tenant IP allow-lists and audit addresses are wrong. | `internal/api/security.go:38`, `deploy/helm/matura/values.yaml` | Add a `trustedProxies` value wired to the existing setting. | audit records the real client address behind the ingress |
| R15 | Medium | **R.** Keycloak and OpenFGA pods are less hardened than the guide claims: no PodDisruptionBudget or topology spread, no liveness probe or read-only root filesystem for Keycloak. The `maturad` NetworkPolicy opens the metrics port to every namespace. Ingress TLS is off by default. | `deploy/helm/matura/templates/keycloak.yaml`, `openfga.yaml`, `networkpolicy.yaml:14`, `values.yaml:121`, `docs/guide/kubernetes.md:77` | Bring both to the `maturad` pod's standard; restrict metrics to a configurable namespace selector; require TLS hosts when the ingress is enabled in production. | `helm template` output passes a `kubeconform` and `kube-score` (or equivalent) check in CI |

## 6. Phase 3: SDKs, portal, release engineering and proof

### 6.1 SDKs

| ID | Sev. | Defect | Where | Fix | Done when |
|---|---|---|---|---|---|
| K1 | High | **R.** Go SDK: `Sync.CatchUp` never applies revocations from the feed, so a Go app keeps accepting revoked tokens until they expire. TypeScript and Python apply them. | `sdk/go/sync.go:134` | Call `s.Revocations.Apply(e)` in the loop when set. | a shared vector test: a revocation event in the feed makes the next verification fail, in all three SDKs |
| K2 | High | **R.** TypeScript SDK: the JWKS fetch has no timeout, and after a failure the unknown-`kid` back-off is bypassed, so during an outage any unauthenticated request with an unknown `kid` triggers an outbound fetch. | `sdk/typescript/src/tokens.ts:202,242,248` | `AbortSignal.timeout(10_000)`; track the last attempt separately, as the Go SDK does. | test with a hanging JWKS server and repeated unknown `kid` values makes one fetch per back-off window |
| K3 | Medium | **R.** Python SDK: when the JWKS endpoint is down and the cache has expired, every token is rejected, unlike the other two SDKs, which keep the last good keys. The `pyjwt>=2.9` floor allows releases older than the locked one. | `sdk/python/src/matura/tokens.py:45,59`, `sdk/python/pyproject.toml` | Fall back to the last good key set, pass an explicit timeout, raise the floor to the locked version. | outage test keeps verifying with cached keys |
| K4 | Medium | **R.** Python SDK: webhook verification raises (500) on a non-ASCII signature or a non-ASCII digit timestamp instead of rejecting (401). | `sdk/python/src/matura/signatures.py:34,39` | `t.isascii() and t.isdigit()`; compare bytes. Add both cases to the shared vectors. | the vectors pass in all three SDKs |
| K5 | Medium | **R.** Packaging: the TypeScript package has no `prepare` or `prepublishOnly` and `dist/` is ignored, so a publish ships an empty package; Python has no `py.typed` and no install line in its README; no SDK directory contains the licence; the Go module has no `sdk/go/v0.1.0` tag. | `sdk/typescript/package.json`, `sdk/python`, `sdk/go` | Fix each; add a CI step that packs each SDK and installs it into an empty project. | the packed artefacts import and verify a test token |
| K6 | Low | **R, unverified.** Design questions for all three SDKs: ID tokens are accepted as access tokens (no `typ` or `azp` check); revocation is per process and fail-open (only Go has `Poll`); a role rename is not version-guarded. | `sdk/*` | Decide and document in the contract (section 8, D4); add `Poll` to TypeScript and Python. | contract doc 03 states the rule; vectors cover it |

### 6.2 Portal

| ID | Sev. | Defect | Where | Fix |
|---|---|---|---|---|
| P1 | Medium | **R.** Non-admins see an endless loading state on Agents, Single sign-on and the SCIM mappings: the queries are disabled, and a disabled query stays pending. "Add domain" shows for every role. | `web/portal/src/pages/Agents.tsx:97`, `Sso.tsx:38,69,149`, `Scim.tsx:25`, `components/states.tsx:56` | Return the existing "need admin" state when `!canManage`, as `Invitations.tsx:185` does; hide admin-only navigation entries. |
| P2 | Medium | **R.** A failed domain check is handled on the success path: the server answers 422 `domain-not-verified`, so the user sees a generic error and the card's last error is stale. | `web/portal/src/pages/Sso.tsx:53`, `internal/api/sso.go:146` | Treat that problem code as "not verified yet" and refresh in `onError`. |
| P3 | Medium | **R.** One-time secrets and destructive actions are easy to lose: "Rotate" invalidates a live secret on one click, SCIM "Remove" has no confirmation, and the secret dialogs close on a backdrop click. | `Agents.tsx:166`, `Scim.tsx:121`, `components/Dialog.tsx:50` | Confirmation on both actions; no backdrop close on secret dialogs. |
| P4 | Low | **R.** The audit event detail opens only with a mouse (click handler on a table row). | `Audit.tsx:76` | A button in the row with `aria-expanded`. |
| P5 | Low | **R, unverified.** A persistently rejected token would loop to the identity provider on every 401; operators see controls that return 403 with a misleading message; audit filters refetch on every keystroke. | `web/portal/src/lib/api.ts:73` | Stop after one re-authentication attempt and show the error; operator-specific message; debounce. |
| P6 | Medium | Not built. The portal has 21 unit tests and no browser test of the new pages. | `web/portal`, `scripts/e2e_*.mjs` | Playwright run in CI against Compose with `matura-mockidp`: sign in, each page loads for owner, admin and member, create and rotate an agent secret, create a SCIM token. |

### 6.3 Release engineering and documents

| ID | Item | Where | Done when |
|---|---|---|---|
| C1 | CI check that the portal build equals the committed `dist` (part of T4). | `.github/workflows/ci.yml` | a source change without a rebuild fails CI |
| C2 | **R.** A release pipeline. The chart references `ghcr.io/marunsct/maturad:0.1.0` and `matura-keycloak:0.1.0`, which nothing builds; there are no tags; the binary has no version. On a tag: build and push both images with provenance and an SBOM, sign them, package and push the chart, create the release from the changelog. Add a `-ldflags` version and a `maturad version` command. | `.github/workflows`, `Dockerfile`, `cmd/maturad` | a tag on a fork produces pullable images and a chart that installs |
| C3 | **R.** The Keycloak image is not built for production: the chart runs `start --optimized` but `deploy/compose/keycloak.Dockerfile` has no `kc.sh build` stage. Move the file to `keycloak/Dockerfile`, add the build stage (Postgres, health and metrics on). | `deploy/compose/keycloak.Dockerfile`, `deploy/helm/matura/templates/keycloak.yaml:37` | the chart's Keycloak pod becomes ready from the published image |
| C4 | Upgrade Keycloak from 26.4 to the current 26.8 line (the extension's `keycloak.version` too). Releases since 26.4 fix account-takeover and SAML defects. Read the migration guide for each minor version crossed; rerun `scripts/e2e_invite_signup.mjs` and `scripts/e2e_identity.py`. | `deploy/compose/keycloak.Dockerfile:2,9`, `keycloak/extensions/pom.xml:16` | both end-to-end scripts pass on the new version |
| C5 | **R.** Pin base images by digest (`golang`, `distroless`, `keycloak`, `openfga`, `postgres`, `mailpit`) and add Dependabot or Renovate for Go, npm, `uv`, Maven, Docker and Actions. | `Dockerfile`, `deploy` | a bot pull request arrives for an outdated pin |
| C6 | **R.** Documents that are wrong or missing: `README.md:8-9` says sign-in and the SDK "come next"; `CONTRIBUTING.md` says "planning phase" and points at `docs/rfcs/`, which does not exist; `HANDOVER.md:127-128` links two missing files; `SECURITY.md` has no contact address and no supported-versions section; no source file has a licence header and there is no `NOTICE`; `docs/guide/kubernetes.md` omits the Keycloak client secret and claims a read-only root filesystem for all pods. | as listed | a link checker passes in CI; a new reader can install from the README alone |
| C7 | Write the operator documents an enterprise buyer asks for: upgrade and rollback procedure, key rotation runbook, backup and restore runbook with measured recovery time, incident runbook for each alert, and a sizing guide. Ship Prometheus alert rules and a Grafana dashboard with the chart. | `docs/guide`, `deploy/helm/matura` | each runbook has been followed once on a test cluster |

### 6.4 Proof (from doc 21 §5, still open)

| ID | Item | Done when |
|---|---|---|
| V1 | Raise coverage where the review found the least: `internal/placement`, `internal/mail`, `internal/events`, `internal/billing`, and store paths for tenant keys and metering. Add a cross-tenant test for every table created in migrations 0016 to 0023. | each package above 60%; the cross-tenant suite lists every tenant-owned table by querying the catalogue, so a new table without a test fails |
| V2 | Keycloak Java work: SSO-only enforcement with break-glass, step-up (`acr`), recovery-code prompts. | the identity end-to-end script covers each |
| V3 | Run the key-management adapters and billing adapters against live accounts (they are tested against fakes only). Build a mock SAML identity provider. | a recorded run per provider is in `docs/` |
| V4 | Kubernetes install on a real cluster with two replicas of everything; first-install race check (two Keycloak pods importing the realm, two OpenFGA migrate containers). | install, upgrade and rollback each succeed twice |
| V5 | Load test at the scale in doc 17, including the leader-only workers. Check the 30 s `WriteTimeout` against audit export, tenant export, SCIM bulk and `keys:rewrap`. | results recorded against doc 17's targets |
| V6 | Disaster-recovery game day: restore all three databases to a new cluster and verify the audit chain and a tenant key. | measured recovery time and point are in the backup guide |
| V7 | External penetration test, after Phase 1. Give the tester this document. | report received, findings triaged |

## 7. What the review found sound

These were checked and need no work:

- **Configuration:** `MATURA_ENV` defaults to production; production refuses to start with dev auth, a missing key-encryption key or a missing issuer.
- **Token verification** in `maturad` and all three SDKs: issuer, audience, expiry, asymmetric algorithm allow-list, key-type binding, 30 s leeway.
- **Routing:** every `/v1/tenants/{tid}` handler calls `tenantAccess` or `ownerAccess`; `/admin/*` is gated in middleware; `/internal/v1` uses a constant-time compare and is not served when its token is unset.
- **Row-level security:** forced, with a policy, on every tenant-owned table in migrations 0016 to 0023. (Four shared tables have none by design; see D3.)
- **SQL:** parameterised throughout; `internal/placement` sanitises identifiers.
- **Secrets at rest:** envelope format, nonce generation, associated-data binding, SigV4 signing, `crypto/rand` everywhere, hashed SCIM tokens, app secrets and invitation tokens.
- **Audit hash chain:** per-chain lock, verification, and the runtime role cannot update or delete.
- **Outbox sequencer** and migrations under advisory locks; leader-elected workers.
- **Webhook signatures:** timestamp, tolerance, constant-time compare, raw body.
- **Portal:** PKCE, state check, tokens in memory only, no open redirect, no `dangerouslySetInnerHTML`, strict security headers, correct caching. Every route and field the new pages use matches the Go handlers.
- **`maturad` pod and image:** distroless, non-root, read-only root filesystem, capabilities dropped, probes on named ports, PodDisruptionBudget, two replicas.
- **Ports:** no old port numbers remain in code, chart, Compose, realm, scripts or guides.
- **Closed since the handover:** the placement `data_mode` replay gap is fixed in all three SDKs (`placement_version < :version`).

## 8. Decisions for the owner

Also decided on 2026-11-26: **D8** user import and other operator routes must not assign an owner to a tenant that has
one; **D9** a webhook past the 30-day horizon is marked failed and an operator restarts it from the current position,
skipping the missed events; and earlier keys from any key-management provider must keep opening stored secrets until
they are rewrapped.

Decided by the owner on 2026-11-26: **D1** follows the recommendation, and **D7** the release target is **1.0**, so every
phase is in scope. D2 to D6 were not answered; development proceeds on the recommendations until the owner says otherwise.

| ID | Decision | Recommendation |
|---|---|---|
| D1 | May a tenant admin add an existing user directly, and create accounts with temporary passwords, without owning the user's email domain? (S3, S9) | No. Direct add and temporary passwords only for a verified domain; everyone else is invited and must accept. This is what enterprise identity products do, and it closes S3 at the root. |
| D2 | Should bring-your-own-key ship in the first release? (S1, R4) | Keep it off by default and mark it preview until S1 and R4 are fixed and V3 has run against live accounts. |
| D3 | `outbox`, `idempotency_key`, `webhook_endpoint` and `app_secret` have no row-level security. | Accept for `outbox` and `app_secret` (installation-scoped readers), add policies to the other two, and record the reasoning in the specification. |
| D4 | SDK rules: reject ID tokens as access tokens; revocation fail-open or fail-closed; token lifetime ceiling. (K6) | Reject ID tokens; stay fail-open with a documented 5-minute access-token ceiling and a `Poll` in every SDK. |
| D5 | Crypto-shredding with the installation's own key does not remove tenant keys from backups taken before deletion. | Document it plainly; state that only bring-your-own-key gives full shredding; set a backup retention that bounds the window. |
| D6 | Leader election uses session advisory locks, while the specification recommends PgBouncer in transaction mode. The combination can give two leaders. Unverified. | Give the workers a direct (unpooled) connection setting and document it; verify in V4. |
| D7 | Scope of the first release. | Recommended a 0.9 candidate first; **decided: target 1.0.** |

## 9. Order of work and size

| Step | Items | Rough size |
|---|---|---|
| 1 | B1, T1, T2, T3, T4 | 2 days |
| 2 | S1, S2, S3, S4, S6, S11, S12 (the critical and high security items) | 5 days |
| 3 | S5, S7 to S10, S13 to S16 | 4 days |
| 4 | R1 to R5 (data loss and availability) | 4 days |
| 5 | R6 to R15 | 5 days |
| 6 | K1 to K6, P1 to P6 | 5 days |
| 7 | C2 to C7 | 5 days |
| 8 | V1 to V7 | 2 to 3 weeks, mostly elapsed time and external parties |

Sizes are estimates for one developer session per item with review, not measurements.

Rules for the development sessions:

1. One item, one commit, with the item id in the message. Security items add the failing test in the same commit.
2. Update `docs/spec/02-technical-specification.md` and `api/openapi.yaml` when behaviour changes; `TestOpenAPIMatchesRoutes` enforces the second.
3. Items marked **R** start by confirming the defect. If it does not reproduce, record why here and close it.
4. After each step, run the full baseline in section 2.4 plus the SDK and portal suites, and update the status column below.

## 10. Status

| Step | Status |
|---|---|
| 1: T1, T2, T3 | done 2026-11-26 (Go 1.27.4, the newest release; 1.25 is also out of support since 1.27 shipped) |
| 1: B1 | done |
| 2 to 6: S1 to S16, R1 to R15, K1 to K6, P1 to P5, D2 to D6 | built and merged into `launch-readiness` 2026-11-26 |
| 7: C3, C4, image pinning from C5 | done |
| 8: V1; 1: T4; 6: P6; 7: C1, C6, rest of C5; 8: V2 and the mock SAML provider | done and merged |
| 7: C2 | built; unproven until a tag runs on GitHub |
| 7: C7 | runbooks written; not yet followed on a cluster |
| D8, D9 and moving between key-management keys | done and merged |
| Operator self-import, identity-provider takeover and the live Keycloak tests | decided and done (below) |
| 8: V3 to V7 | need the owner: live provider accounts, a cluster, load and recovery environments, a penetration tester |

`scripts/e2e.sh` passed on the merged tree on 2026-11-26: 22 browser tests, onboarding, identity (including SSO-only,
step-up, recovery codes and SAML), the Python SDK script and 22 conformance checks. CI runs on GitHub since
December 2026.

Found while building and fixed: ID tokens accepted by `maturad` (F1); role renames leaving old names in app tables,
SCIM mappings, invitations and OpenFGA, and a deadlock in the fix (F2, F6 to F8); the invitation accept URL not
checked (F3); signed-in and internal routes not rate limited (F4). S11 was worse than written: Keycloak never resolves
`${env.X:default}`, so every earlier install got the public admin secret whatever was configured.

Decided by the owner and done afterwards:

- An import adds the operator's own account only to tenants it owns. The operator can still import another account
  they control; the tenant's audit log shows it.
- A tenant admin could become owner by connecting their own identity provider (reproduced against Keycloak 26.8.2:
  signed in as an owner who had a second factor). Only owners now create, change and delete the connection.
- A deactivated owner still counts as owner, so a tenant whose only owner left is recovered by reactivating them.
- The four live Keycloak tests (`TestAgainstKeycloak`, `TestRealmExportImports`, `TestAgentsAgainstKeycloak` and
  `TestSCIMAgainstKeycloak`) are updated and run in CI (job `keycloak-live`).

Open:

- Whoever runs a tenant's identity provider (the owners choose it; often a company IT administrator runs it) can sign
  in as any account whose address is in a verified domain, without a second factor Keycloak holds, including an account
  that also belongs to other tenants; an operator's account is excepted. Consider asking for that factor after single
  sign-on.
- Existing realms receive new sign-in flows only when `keycloak/update_realm.py` is run. Every active owner is a
  break-glass account. Keycloak issues 12 recovery codes; plan 03 says 10.
- Moving between key-management keys is tested against fakes only; an Azure key URL without a version is expected to
  stop opening old secrets (V3).
- `SECURITY.md` needs a contact address, and `NOTICE` a copyright holder.
- User import still links accounts by unverified email; account erasure still matches on unverified email.
- BYOK stays preview: a tenant can still name any cloud key the installation's identity can use.
- Keycloak fetches SSO metadata itself, so its egress must be restricted.
- No cluster run yet: Helm hooks, `preStop`, upgrades and rolling restarts are unproven (V4).
- Data made stale by role renames before F2 is not repaired.

### Not in 1.0

What earlier plans or the specification describe and this release does not have. "After 1.0" means wanted, without a
date; "dropped" means not planned.

| Not built | Described in | When |
|---|---|---|
| `matura-gateway`, `matura-sync` and SDK set-up from the environment (`from_env()`) | [ADR 0013](../adr/0013-matura-gateway.md), [plug-and-play](../review/2026-12-02-plug-and-play.md) | after 1.0 * |
| Backup of apps' databases and files, restoring one tenant, immutable copies | doc 16 §3 | after 1.0 * |
| Data residency: choosing a server by region. An instance's region is a label | doc 16 §3, doc 04 | after 1.0 * |
| API keys and API tokens for tenant owners; agents' client credentials exist | doc 16 §3, doc 03 | after 1.0 * |
| A route for apps to write their own events to the tenant's audit log | doc 16 §6 | after 1.0 * |
| Audit destinations other than a webhook (S3, Splunk, Sentinel, Datadog, syslog), OCSF | doc 19 change 3 | after 1.0 * |
| Any language but English in the portal; right-to-left layout | doc 18 decision 14 | after 1.0 * |
| Moving a tenant between storage modes or servers | DP-8, doc 24 D10 | after 1.0 |
| App credentials as files (Service Binding) | doc 24 D7 | after 1.0 |
| Roles a tenant makes itself | RL-7 | after 1.0 |
| Components to embed in an app (`@matura/react`, `@matura/elements`) | CO-4, doc 18 decision 11 | after 1.0 |
| Java and .NET SDKs; Node and Java sample apps; recipes per framework | IN-1, IN-5, doc 20 TS7e | after 1.0 |
| MCP Client ID Metadata Documents | doc 19 change 2 | after 1.0 |
| `matura check` on an app's repository, and fixes as pull requests | doc 16 §4, doc 19 change 6 | after 1.0 |
| Policy templates for information security and data retention; organisational controls of ISO 42001 and the EU AI Act; MFA coverage measured from Keycloak | doc 16 §4 | after 1.0 |
| A request limit per tenant (limits are per address, person, app and SCIM token) | backend review, capability 11 | after 1.0 |
| TLS on maturad's own listeners; a FIPS build | capability 6 | after 1.0 |
| `traceparent` passed on to other services | capability 10 | after 1.0 |
| A support bundle | capability 14 | after 1.0 |
| Several identity providers for one tenant; sign-out started by a tenant's provider | capability 5 | after 1.0 |
| `security.txt` and a bug bounty | doc 19 change 14 | after 1.0 |
| Live tail of the audit log and server-sent cache messages | doc 18 decisions 7 and 10 | after 1.0 |
| Storybook, Lighthouse, Web Vitals and size-limit gates | doc 18 decision 16 | after 1.0 |
| Charts in the portal | doc 18 decision 8 | dropped * |
| ClickHouse for audit and metering | doc 19 change 11 | dropped * |
| App hosting, a Kubernetes operator, NATS, Temporal | docs 02 and 06 | dropped |

\* A default: the owner has still to confirm it.

## 11. Sources for the version findings

- Go support window: <https://endoflife.date/go>, <https://go.dev/doc/devel/release>
- Keycloak releases and fixes: <https://www.keycloak.org/2026/11/keycloak-2682-released>, <https://www.keycloak.org/2026/10/keycloak-2681-released>
