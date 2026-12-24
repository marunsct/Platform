# Readiness: controls, evidence, trust page and policy templates

Readiness tells an operator which security controls are in place on their Matura installation, shows the evidence
for each, and lists every gap with the setting or step that closes it. It is computed from the installation's real
state each time it is asked for, not from a questionnaire.

**What it is not.** Readiness is not an audit, a certification or an attestation. A passing control means a setting
is in place and Matura could see evidence for it; it does not mean a framework's requirement is met. The framework
references (SOC 2, ISO/IEC 27001:2022, GDPR, EU AI Act, ISO/IEC 42001) are indicative pointers to where a control helps, kept deliberately
narrow. Organisational controls (training, vendor management, HR, risk assessment) are outside what software can
see, and an auditor decides.

## Running a check

`matura check` asks maturad for its readiness report (`GET /admin/v1/readiness`) as an operator:

```sh
go build -o matura ./cmd/matura
export MATURA_URL=https://matura.example.com     # default http://localhost:6001
export MATURA_TOKEN=<operator token>             # an operator token with the scope readiness:read (kubernetes.md,
                                                  # "Scripts and CI"), or an operator's own access token
./matura check                                    # table of controls, then each gap with its fix and docs link
./matura check --json                             # the report as JSON
./matura check --oscal > readiness.oscal.json     # OSCAL 1.1.2 assessment results
./matura check --min-score 80                     # exit 1 when the score is below 80 %
```

On a development install (`MATURA_AUTH=dev`) set `MATURA_DEV_USER` to any UUID instead of a token.

| Exit status | Meaning |
|---|---|
| 0 | report printed, score at or above `--min-score` |
| 1 | score below `--min-score` |
| 2 | usage error, maturad unreachable, or not signed in as an operator |

### Kinds of control and the score

| Kind | Meaning | In the score |
|---|---|---|
| `required` | the installation answers for it; a tenant control fails when one organisation fails it | 1 when it passes, 0 when it fails |
| `customer-choice` | each organisation decides for itself, such as whether to require a second factor. It never fails: with some or none of the organisations it reads `by-choice` | the share of organisations that chose it |
| `informational` | what one replica has seen since it started, or a property of Matura | not counted; `matura check` shows it in brackets |

The **score** is the sum of those ÷ the number of controls that apply, in percent with one decimal. It reads 100 only
when every control that applies passes, in every organisation. A control is *not applicable*
when there is nothing for it to check (no tenants yet, no webhook endpoints, a personal tenant) and does not count
either way. Optional controls count only once configured.

In CI, run it against staging after each deploy so a regression in configuration fails the pipeline:

```sh
MATURA_URL=$STAGING_URL MATURA_TOKEN=$OPERATOR_TOKEN matura check --min-score 90
```

### What maturad looks at

Each report re-reads: maturad's configuration (`MATURA_ENV`, `MATURA_AUTH`, `MATURA_KEK`, `MATURA_SMTP_ADDR`,
`MATURA_METRICS_ADDR`, `MATURA_PUBLIC_URL`, `MATURA_KEK_PROVIDER`, `MATURA_TENANT_KEYS`,
`MATURA_OPERATOR_SECOND_FACTOR`, `MATURA_OPERATOR_SERVICE_ACCOUNTS`); every active tenant's security policy, audit retention and audit destinations; the
stored result of the background check of every audit hash chain (the installation chain and one per active tenant); the app
webhook endpoints; which keys the stored secrets need; and the newest evidence of each kind. The trust page keeps its
result for five minutes.

## Controls

| Id | Control | Scope | Public | SOC 2 | ISO/IEC 27001:2022 | GDPR | EU AI Act | ISO/IEC 42001 |
|---|---|---|---|---|---|---|---|---|
| [install-kek](#install-kek) | Stored secrets are encrypted under an operator-held key | installation | yes | CC6.1 | A.8.24 | Art. 32(1)(a) | | |
| [install-stored-keys](#install-stored-keys) | Every stored secret opens with a configured key | installation | | | | | | |
| [install-tenant-keys](#install-tenant-keys) | Each tenant's secrets are sealed under its own key, destroyed when it is deleted | installation | yes | | A.8.10, A.8.24 | Art. 17, Art. 32(1)(a) | | |
| [install-database-role](#install-database-role) | The database enforces tenant isolation on maturad's role | installation | yes | CC6.1 | A.8.3 | Art. 32(1)(b) | | |
| [install-oidc](#install-oidc) | People sign in through OpenID Connect | installation | yes | CC6.1 | A.8.5 | | | |
| [install-token-lifetime](#install-token-lifetime) | Access tokens are short-lived | installation | | CC6.1 | A.8.5 | | | |
| [install-operator-sign-in](#install-operator-sign-in) | Operator access takes a person's sign-in with a second factor | installation | | | A.8.2, A.8.5 | | | |
| [install-operator-tokens](#install-operator-tokens) | Operator API tokens are in use, scoped and short-lived | installation | | CC6.2 | A.5.18, A.8.2 | | | |
| [install-production](#install-production) | Development mode is off | installation | yes | | A.8.31 | | | |
| [install-tls](#install-tls) | The public address uses HTTPS | installation | yes | CC6.7 | A.8.24 | Art. 32(1)(a) | | |
| [install-trusted-proxies](#install-trusted-proxies) | Client addresses behind a proxy are the clients' own | installation | | CC6.6 | A.8.15 | | | |
| [install-smtp](#install-smtp) | Outgoing email is configured | installation | | | | | | |
| [install-metrics](#install-metrics) | Metrics are exported for monitoring | installation | | CC7.2 | A.8.16 | | | |
| [install-audit-chain](#install-audit-chain) | The installation audit log verifies | installation | yes | CC7.2 | A.8.15 | | | |
| [install-webhooks](#install-webhooks) | Webhook deliveries to apps are healthy | installation | | | | | | |
| [install-restore-test](#install-restore-test) | A restored backup passed its check in the last 35 days | installation | yes | A1.3 | A.8.13 | Art. 32(1)(c), 32(1)(d) | | |
| [install-app-isolation](#install-app-isolation) | Databases of the apps registered for it are checked for the separation of organisations | installation | yes | CC6.1 | A.8.3 | Art. 32(1)(b) | | |
| [install-access-review](#install-access-review) | A review of who has access was recorded in the last 92 days | installation | yes | CC6.2, CC6.3 | A.5.18 | | | |
| [install-vulnerability-scan](#install-vulnerability-scan) | A passed vulnerability scan was recorded in the last 35 days | installation | yes | CC7.1 | A.8.8 | | | |
| [tenant-audit-chain](#tenant-audit-chain) | Every tenant's audit log verifies | tenant | yes | CC7.2 | A.8.15 | | | |
| [tenant-access-review](#tenant-access-review) | Organisations review who has access at least quarterly | tenant | | CC6.2, CC6.3 | A.5.18 | | | |
| [tenant-agent-accountability](#tenant-agent-accountability) | Every AI agent has a person accountable for it | tenant | yes | | | | Art. 26(2) | A.3.2 |
| [tenant-agent-oversight](#tenant-agent-oversight) | People oversee what AI agents do, and it is recorded | tenant | yes | | | | Art. 14, Art. 26(5) | A.9.2 |
| [tenant-agent-logs](#tenant-agent-logs) | Changes AI agents make in Matura are logged and kept at least six months | tenant | | | | | Art. 12, Art. 26(6) | A.6.2.8 |
| [tenant-security-policy](#tenant-security-policy) | Each organisation has a security policy | tenant | | CC6.1 | | | | |
| [tenant-mfa](#tenant-mfa) | Organisations require multi-factor authentication | tenant | yes | CC6.1 | A.8.5 | | | |
| [tenant-session-limits](#tenant-session-limits) | Organisations limit session length and idle time | tenant | | CC6.1 | A.8.5 | | | |
| [tenant-invite-domains](#tenant-invite-domains) | Company invitations are limited to the company's domains | tenant | | CC6.2 | A.5.16 | | | |
| [tenant-audit-streaming](#tenant-audit-streaming) | Company audit logs stream to the company's own systems | tenant | | CC7.2 | A.8.15 | | | |
| [tenant-sso-identity-provider](#tenant-sso-identity-provider) | Single sign-on keeps working: certificate and domains current | tenant | | CC6.1 | A.8.5 | | | |
| [tenant-ip-allowlist](#tenant-ip-allowlist) | Organisations restrict API access by network (optional) | tenant | | CC6.6 | A.8.20 | | | |

Tenant controls are evaluated for every **active** tenant they apply to. The report gives how many pass (`passing`) of
how many (`total`), and in `tenants` the first 20 that do not; the evidence names up to five. The result of every tenant
is at `GET /admin/v1/readiness/controls/{id}/tenants?status=&cursor=&limit=` (`status`: `pass`, `fail` or
`not-applicable`), for operators and operator tokens with the scope `readiness:read`.

Of the tenant controls, `tenant-audit-chain` and `tenant-sso-identity-provider` are `required`, `tenant-agent-logs` is
`informational` and the others are `customer-choice`. Of the installation controls, `install-token-lifetime` and
`install-trusted-proxies` are `informational` and the others are `required`. The catalogue is
`internal/readiness/controls.go`.

### install-kek

Passes when `MATURA_KEK` is set, or when the key-encryption key is held by OpenBao/Vault transit or a cloud KMS
(`MATURA_KEK_PROVIDER`, technical specification §9.1). Without either (development only) maturad seals secrets with a
random key for the run. Fix: `openssl rand -base64 32` into `MATURA_KEK`, and back the key up apart from the
database backups, or move the key to a KMS.

### install-stored-keys

Passes when every stored secret names a configured key-encryption key and one item of each column opens under each of
those keys; the evidence says which previous keys are still needed or can be removed. It calls the key services, for
15 s at most, and is not on the trust page. Fix: configure the missing key as a previous key, check that maturad may
decrypt with it, then rewrap ([key rotation](key-rotation.md#when-a-previous-key-can-be-removed)).

### install-tenant-keys

Passes when tenant keys are on (`MATURA_TENANT_KEYS`, on by default): each tenant's secrets and the data keys its
apps encrypt fields with are sealed under a key of its own, which is destroyed when the tenant is deleted, so its
sealed data cannot be read from the live installation again. Backups taken earlier can still open it until they
expire, unless the tenant brought its own key and destroyed it ([backup guide](backup.md#deleted-tenants-and-backups),
technical specification §9.2). Fix: remove `MATURA_TENANT_KEYS=off`.

### install-database-role

Passes when row-level security binds the role in `MATURA_DATABASE_URL`: it is not a superuser, has no `BYPASSRLS`,
is not a member of such a role and does not own (or belong to the owner of) the protected tables. Outside development
maturad refuses to start otherwise. Fix: run maturad as the runtime role (`matura_app` in
`deploy/compose/init-db.sql`); only `MATURA_MIGRATE_DATABASE_URL` uses the owner.

### install-oidc

Passes when `MATURA_AUTH=oidc`. `dev` trusts `X-Matura-Dev-*` headers. Fix: `MATURA_AUTH=oidc` with `MATURA_ISSUER`.

### install-token-lifetime

Informational: not counted in the score. Passes when maturad verifies access tokens, accepts none that lives longer than `MATURA_MAX_TOKEN_LIFETIME` (default
10m) and that limit is at most 10 minutes. Fails when the limit is longer (apps' SDKs forget a revocation after 15
minutes), or when the replica answering has refused a token for living too long since it started. Not applicable with
development sign-in, or before it has verified a token (a report asked for with an operator token only). It sees the
tokens that reach this replica; it does not read Keycloak's settings. Fix: shorten the access token lifespan of the
realm and of clients that override it.

### install-operator-sign-in

Passes when maturad gives operator access only to a person's sign-in that had a second factor
([kubernetes.md](kubernetes.md#a-second-factor-for-operators)): proof of the factor is asked
(`MATURA_OPERATOR_SECOND_FACTOR`, which is `off` on an installation upgraded from before it until you set it
`required`) and a client's service account that holds the operator role is refused. Fix:
`MATURA_OPERATOR_SECOND_FACTOR=required`, `MATURA_OPERATOR_SERVICE_ACCOUNTS` off, and an
[operator token](kubernetes.md#scripts-and-ci) for scripts.

### install-operator-tokens

Not applicable while the installation holds no live operator token. Passes when every live one has been used in the
last 30 days (a token made in the last 30 days counts as in use); each lives at most 90 days and reaches only the
routes of its scopes ([scripts and CI](kubernetes.md#scripts-and-ci)). Fails naming the tokens nothing has used for
longer: a credential nobody needs is one more to leak. Fix: revoke them (`DELETE /admin/v1/operator-tokens/{id}`), and
give each job a token of its own with only the scopes it needs.

### install-production

Passes unless `MATURA_ENV=development`, which allows plain-HTTP webhooks and header sign-in. Fix: `MATURA_ENV=production`.

### install-tls

Passes when `MATURA_PUBLIC_URL` starts with `https://`. maturad does not terminate TLS itself; put it behind a proxy
that does, and set the public URL to that address. This checks the configured address, not the proxy's TLS settings.

### install-trusted-proxies

Informational: not counted in the score. Passes when `MATURA_TRUSTED_PROXIES` (chart `trustedProxies`) names at least one address range; the evidence counts the
requests whose `X-Forwarded-For` came from elsewhere. Fails when none is named and the replica answering has had a
request with `X-Forwarded-For`: behind a proxy, every client then has the proxy's address. Not applicable when none is
named and no such request arrived: maturad cannot see a proxy that sends no header, and a single client that sends the
header itself makes the control fail. Counts are one replica's, since it started. Fix: name your proxy's addresses.

### install-smtp

Passes when `MATURA_SMTP_ADDR` is set; otherwise invitation emails are queued and never sent. Not mapped to a
framework: it is operational.

### install-metrics

Passes when `MATURA_METRICS_ADDR` is not empty. Scrape `/metrics` and alert on the webhook and email backlogs.

### install-audit-chain

Passes when the background check of the installation chain (apps, roles, plans, operator actions, evidence), which
recomputes the hashes and checks the links and the head (technical specification §13.2), reached the end of the chain in
the last 24 hours and found no break. A failure names the first break, or says that the chain is not yet verified. A break
means history was changed outside maturad, which only a database superuser or the owner role can do; one who rebuilds
the whole chain is not found out this way.

### install-webhooks

Passes when no app webhook endpoint is in the `failing` or `failed` state; not applicable without endpoints
([runbooks](alerts.md#maturawebhooksfailed)). The evidence also
counts events dropped after their retry time (apps catch up from the change feed). Not mapped: it is operational.

### install-restore-test

Passes when the newest restore-test evidence passed and is at most 35 days old. Run
`scripts/backup.sh restore-test <dir> --report <maturad URL>` weekly with `MATURA_TOKEN` set: the script restores
into throwaway databases, compares row counts and posts the result (passed or failed, with per-database details) to
`POST /admin/v1/evidence`. See [backups](backup.md).

### install-app-isolation

Not applicable until an app has both a [data map](data-map.md) and a registered check login. Then Matura checks each
such app service daily (`MATURA_ISOLATION_CHECK_EVERY`) and again when its map changes, read only
([isolation checks](data-map.md#13-isolation-checks)), and the control passes when the latest check of every one passed,
with the map as it is now, within three periods (at least three days). It fails, naming the services, when a check found
a problem, could not show the separation, could not be made, has not run yet, or is out of date. It is a statement about
the databases of the apps that opted in, and about the database only: whether an app asks its database for the right
organisation on each request is shown by the conformance kit. Fix: open the result (`matura data isolation --app NAME`),
correct what each finding names, and run the check again (`--run`). The alerts are
[MaturaIsolationCheckFailing](alerts.md#maturaisolationcheckfailing) and
[MaturaIsolationCheckStale](alerts.md#maturaisolationcheckstale).

### install-access-review

Passes when an access review passed in the last 92 days. Review installation operators and each organisation's
owners and admins, then record it:

```sh
curl -X POST "$MATURA_URL/admin/v1/evidence" -H "Authorization: Bearer $MATURA_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"kind":"access-review","passed":true,"details":{"reviewer":"jane@acme.example","removed":2}}'
```

### install-vulnerability-scan

Passes when a vulnerability scan passed in the last 35 days. Scan the deployed images (Trivy, Grype) on each release
and at least monthly, and record it with `kind: vulnerability-scan` (put the scanner, image digests and counts by
severity in `details`). "Passed" is your judgement against your own remediation SLAs.

### tenant-audit-chain

The same verification for each active tenant's chain.

### tenant-access-review

Passes when the organisation completed an access review (technical specification §18.4) in the last 92 days.
Owners and admins start one (`POST /v1/tenants/{tid}/access-reviews`), mark each grant and admin role keep or
revoke, and complete it (`POST …/{id}:complete`; a review with more than 500 grants answers 202 and counts once its
status is `completed`). At the deadline, anything nobody decided is revoked, unless the review was started with
`on_pending: keep`. Only owners decide whether an owner stays one, and an owner nobody decided about is always kept. Personal tenants are not applicable.

### tenant-agent-accountability

Not applicable without agents. Passes when every active agent and service account has an owner who is an active
person in the organisation. Fix: set `owner_id` on the agent.

### tenant-agent-oversight

Not applicable without agents. Passes when the organisation's apps recorded at least one human oversight decision
in the last 90 days (`POST /v1/apps/{app}/tenants/{tid}/oversight`, technical specification §20.6): an approval,
rejection, override, intervention or stop. Requiring consent for delegated agents (§20.5) and the kill switch
(deactivation) are the other oversight measures Matura gives.

### tenant-agent-logs

Informational: a property of Matura, not a check, so it is not counted and not on the trust page. Not applicable without
agents. The changes agents make in Matura, on their own or for a person, are in the hash-chained audit log (what an
agent does inside an app is the app's to record), and a tenant with agents keeps it at least 183 days whatever its retention setting (Art.
26(6) of the EU AI Act asks deployers to keep logs at least six months).

### tenant-security-policy

Passes when a company or shared tenant has saved a security policy (personal tenants are not applicable).

### tenant-mfa

Passes when the tenant's policy has `require_mfa: true`. Keycloak enforces it at sign-in (TS12): Matura's realm
flows challenge members who have a second factor and make members without one enrol TOTP before the sign-in
finishes (password, social and forgotten-password sign-ins; with the tenant's own
SSO, MFA is the customer IdP's job), and no app token goes to a session that had none (technical specification §6). The control checks the setting, not how many members have enrolled, and it
assumes Keycloak runs Matura's realm flows and extension.

### tenant-session-limits

Passes when the policy sets both `session_max_age` and `idle_timeout`. They are enforced when an app asks for a
token (TS12): Matura's token mapper sends the Keycloak session's age and idle time, maturad refuses a session past
either limit with `session_expired`, and the mapper ends that session so the person signs in again.

### tenant-invite-domains

Company tenants only: passes when `allowed_email_domains` is not empty, which maturad enforces on new invitations.

### tenant-audit-streaming

Company tenants only: passes when at least one audit destination is delivering and none is failing.

### tenant-sso-identity-provider

Fails when the signing certificate of the organisation's SAML identity provider expires within 30 days (or has
expired), or when a verified domain's TXT record was not found at its last check. maturad reads the certificate's
expiry whenever it imports the provider's metadata (connecting it, `PUT …/sso`, `POST …/sso:refresh`), mails the
owners 30 days before, and looks up every verified domain's record again every 30 days; a domain whose record is gone
stays verified. Not applicable to an organisation with neither a SAML certificate nor a failing domain check. See the
[single sign-on guide](sso.md#7-change-the-connection).

### tenant-ip-allowlist

Optional: passes when the tenant set `ip_allowlist`; a tenant without one is not applicable rather than failing.

## Evidence

`POST /admin/v1/evidence` (operators) records evidence of kind `restore-test`, `access-review`,
`vulnerability-scan` or `app-conformance` with `passed` and optional `details` (a JSON object up to 16 KiB; for
`app-conformance`, which the [conformance kit](conformance.md#recording-the-result-in-matura) posts, a checked record of
up to 128 KiB). It is written to the
installation audit chain as action `evidence.<kind>`, so it is hash-chained and cannot be changed or deleted
through maturad. `GET /admin/v1/evidence?kind=` lists it newest first. Restore tests and scans stay current for 35
days, access reviews for 92, kit results for 30. A kit result is not a control of this report: it is the evidence behind an app's isolation level.
A token records it only with the scope `app-conformance:<app slug>` of that app, not with `evidence:write`, and Matura
records it only for the manifest it holds (409 otherwise) and within 6 hours of the run.

## OSCAL and JSON export

`matura check --oscal` writes a minimal OSCAL 1.1.2 *assessment results* document: one result, one observation per
control (its evidence, status, kind and framework references as props, a link to this guide) and one finding per control
that applies and counts, with target status `satisfied` or `not-satisfied`. A `by-choice` control is `not-satisfied` with
the reason `other` and a remark with the number of organisations; the fix is named only where a control is not satisfied. UUIDs are derived from the report, so the same report
gives the same document. The output validates against NIST's published JSON schema for assessment results; it has
not yet been imported into each GRC tool (Vanta, Drata, Comp AI, Probo, CISO Assistant), and its `import-ap` points
to this guide rather than a full OSCAL assessment plan. `--json` is the report exactly as the API returns it.

## Trust page

maturad can serve a public trust page at `/trust` (and `/trust.json`) showing the installation's posture from the
controls marked *public* above: each one's title, whether it is in place, and its framework references. A public
`customer-choice` control reads **Available** with the percentage of organisations that chose it, rounded down (for
example "required by 99% of organisations"), and is not counted among the controls in place. With only a few
organisations such a percentage says something about each of them: consider that before you turn the page on.

It is **off by default** (privacy: a public page tells anyone which controls are missing). Turn it on with:

| Variable | Meaning |
|---|---|
| `MATURA_TRUST_PAGE` | `on` serves `/trust` and `/trust.json`; `off` (default) answers 404 |
| `MATURA_PRODUCT_NAME` | name on the page and in reports (default `Matura`) |
| `MATURA_SECURITY_CONTACT` | optional address shown for security reports |

What it never shows: evidence text, tenant names or slugs, numbers of tenants, per-tenant results, settings values, non-public controls.
The page is plain HTML with no scripts, one inline stylesheet allowed by its hash in a strict
Content-Security-Policy (`default-src 'none'`, `script-src 'none'`, `frame-ancestors 'none'`), light and dark
themes from the system setting, and `Cache-Control: public, max-age=300`. maturad renders it on the first request
and keeps the result for five minutes (evidence recorded through that replica renders it again at once), so it is cheap to serve. Link it from
your own site, or put a CDN in front of it.

## Policy templates

[`docs/templates`](../templates/README.md) holds five templates: access control, incident response and backup
policies, a security whitepaper for customers, and a questionnaire answer bank grouped by CSA CAIQ v4 domain and SIG
Lite topic (answers only; the questionnaires are not reproduced). They are marked as templates; adopting one means reviewing, changing and approving it. `matura check` fills the
placeholders it can from the report and leaves the rest:

```sh
./matura check --policies docs/templates --out policies \
  --set organisation="Acme Ltd" --set policy_owner="Head of Engineering" --set backup_frequency=daily
```

It writes each filled template to `--out` (default `./policies`) and lists the placeholders still open per file.
`--set key=value` supplies or overrides any placeholder; what you set is not checked against the installation.

The fixed sentences describe what Matura does with any setting, and say where a limit is; what depends on a setting is a
placeholder filled from the report. No document names a tenant. Fill them again after a change of settings.

| Placeholder | Filled from |
|---|---|
| `product_name`, `public_url` | `MATURA_PRODUCT_NAME`, `MATURA_PUBLIC_URL` |
| `generated_at`, `readiness_score` | the report |
| `sign_in_method` | `MATURA_AUTH` |
| `mfa_requirement`, `tenants`, `tenants_mfa`, `tenants_session_limits`, `tenants_domain_restricted`, `tenants_ip_allowlist`, `tenants_audit_streaming` | active tenants' security policies and audit destinations |
| `audit_chains`, `audit_chains_verified` | the audit chains of the installation and the active tenants, and those whose check passed in the last 24 hours |
| `audit_retention` | active tenants' retention settings and legal holds |
| `operator_sign_in`, `tenant_keys` | sentences on what `install-operator-sign-in` and `install-tenant-keys` found |
| `restore_test`, `access_review`, `vulnerability_scan` | the evidence of `install-restore-test`, `install-access-review` and `install-vulnerability-scan` |
| `last_restore_test`, `last_restore_test_result`, `restore_tests_90d` | restore-test evidence |
| `last_access_review`, `last_vulnerability_scan` | evidence |
| `control_<id>` (dashes as underscores, e.g. `control_tenant_mfa`) | each control's status; for one that is `by-choice`, "N of M organisations" |
| `organisation`, `policy_owner`, `approver`, `effective_date`, `review_cycle`, `leaver_sla`, `access_review_cycle`, `incident_contact`, `incident_lead`, `communications_lead`, `sev1_response`, `sev2_response`, `review_window`, `record_retention`, `backup_frequency`, `backup_retention`, `backup_location`, `backup_protection`, `rpo`, `rto`, `restore_test_frequency`, `backup_admins`, `security_contact`, `hosting_provider`, `hosting_region`, `kek_location`, `storage_encryption`, `internal_encryption`, `data_location`, `subprocessors`, `patch_sla`, `pen_test`, `customer_notification_window`, `independent_audits`, `change_process`, `policy_set`, `hr_controls`, `network_controls`, `endpoint_controls`, `vendor_review` | `--set` only: organisational choices |

## Not built yet

Fuller control packs for ISO/IEC 42001 and the EU AI Act (risk classification, conformity documentation and
other organisational controls), opening fix pull requests, MFA coverage measured from Keycloak
(rather than the policy setting), SSO and SCIM status, and readiness views in the consoles (doc 13 TS24, TS25).
