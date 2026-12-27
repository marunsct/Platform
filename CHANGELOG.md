# Changelog

## 1.0.0 (unreleased)

No earlier version was released. "Upgrading" and "Security" are for installations and apps built from earlier code
(`main` as of 2026-10-18). Step-by-step: [upgrading and rolling back](docs/guide/upgrade.md).

### Upgrading: do these first

- **The chart updates the realm itself.** After every install and upgrade a Job runs `keycloak/update_realm.py --apply`;
  "run the realm update" below is for installations without the chart. **If you replaced Keycloak's first administrator**,
  set `keycloak.realmUpdate.adminSecret`, or `keycloak.realmUpdate.enabled=false`, before you upgrade: otherwise the Job
  fails and `helm` reports a failed release, though the new pods serve
  ([guide](docs/guide/kubernetes.md#updating-an-existing-realm)).
- **Run `keycloak/update_realm.py --apply` once** for `matura login`: it adds the client `matura-cli` to an existing realm.
  The id is now Matura's own: an app that uses it as its `client_id` must take another.
- **The Compose stack's ports now also listen on IPv6.** Each of the four ports (6001 to 6004) is published on
  `127.0.0.1` and on `[::1]`, still on this computer only. `http://localhost:6001/portal/` works whichever address your
  browser tries first. The change applies when the containers are recreated (`docker compose up -d`). Sign-in
  still needs the name `localhost`, not `[::1]` (the realm's redirect addresses use `localhost`).
- **Update the SDKs of your apps first, then maturad.** SDKs from before this release cannot read large snapshots
  (they do not page) and compare problem types as the earlier URIs (see lists, snapshots and problem types
  below).
- **Approve the data maps of apps whose data you let organisations export.** An app data export now needs the approved
  map: until an operator approves it, the answer is 409 `export-unapproved`
  ([guide](docs/guide/data-map.md#17-exporting-an-organisations-data)).
- **A new billing provider bills from its first round on**, not from the oldest usage kept; [rewind the
  export](docs/guide/billing.md#bill-usage-from-before) for earlier usage. **Migrations 0115 and 0116** break nothing;
  with Stripe and event ids over 50 characters read the
  [upgrade guide](docs/guide/upgrade.md#mail-by-address-usage-billed-once-migrations-0115-and-0116) first.
- **Migration 0117** (API keys: a new table, two columns on `security_policy`) breaks nothing. **API keys are allowed in
  every organisation** until an owner or admin turns them off ([upgrade guide](docs/guide/upgrade.md#api-keys-migration-0117)).
- **Migration 0120** (outside MCP clients: a new table, a column on `security_policy`) breaks nothing, and lets nothing in
  by itself ([upgrade guide](docs/guide/upgrade.md#outside-mcp-clients-migration-0120)).
- **Migration 0112** (access reviews: one more state, `completing`, and a small index) runs after the others and breaks
  nothing. Scripts that complete large access reviews must expect 202
  ([upgrade guide](docs/guide/upgrade.md#access-reviews-in-steps-migration-0112)).
- **Migration 0113** (a column on the assistant's `assistant_turn_lease`) runs after the others and breaks nothing
  ([upgrade guide](docs/guide/upgrade.md#stopping-the-assistants-answers-migration-0113)).
- **Migration 0110** (consent per app: a nullable column on `agent_consent`, an index on `agent`) runs after the others
  and breaks nothing. **Add private webhook receivers to `MATURA_OUTBOUND_ALLOW`** if you use the webhook test call
  ([upgrade guide](docs/guide/upgrade.md#consent-per-app-a-complete-clean-up-and-webhook-health-migration-0110)).
- **Migration 0111** (three partial indexes on `binding`) runs after the others and breaks nothing. **Check the database
  login of `matura data agent`**: one that is a superuser or has `BYPASSRLS` is refused
  ([upgrade guide](docs/guide/upgrade.md#the-provisioners-work-migration-0111)).
- **Migration 0106** (counts of invitations on `tenant`, three nullable columns and an index on `email_outbox`) runs
  after the others and breaks nothing. **Check the new limits on invitations** (below) before organisations invite
  their staff ([upgrade guide](docs/guide/upgrade.md#limits-on-invitations-and-mail-that-is-sent-once-migration-0106)).
- **Run the conformance kit again for apps shown as "Verified by probes (reported)".** A run now counts only when it was
  made with kit 1.3.0 or later and asked for another organisation's records of every kind by id; until then the app is
  shown as *Door only*, to its customers too, unless its database or its storage holds a higher level. Give every entry of
  the manifest's `conformance.resources` a `read` endpoint with `{id}`, apply it, and run the kit with `--report-to`. The
  app's page says what is missing ([steps](docs/guide/isolation-levels.md#when-a-kit-run-is-incomplete)). **Migration
  0107** (an index on `audit_event` for the kit's results) holds writes to the audit log while it is built: on a large
  log create it beforehand ([upgrade guide](docs/guide/upgrade.md#the-conformance-kits-evidence-migration-0107)).
- **Migration 0105** (erasing a person inside apps: two nullable columns on `data_run`, `subject_id` and
  `next_attempt_at`, and two partial indexes) runs after the others and breaks nothing. **Maps that mark person
  columns now erase.** A `person` mark was stored and did nothing; after the upgrade, erasing a person erases their
  rows in apps whose map marks them and says `delete.by: matura` or `agent`, by the approved map. Check the marks of
  your maps first ([upgrade guide](docs/guide/upgrade.md#erasing-a-person-inside-apps-migration-0105)).
- **Migration 0104** (the export login: the list of purposes of a registered data login grows by `export`; nothing
  else changes) runs after the others and breaks nothing
  ([upgrade guide](docs/guide/upgrade.md#the-export-login-migration-0104)).
- **Migration 0102** (launch with the organisation chosen: three new tables of maturad's own, nothing changed) runs
  after the others and breaks nothing. **Rebuild Matura's Keycloak image** for it; maturad and the image may be
  upgraded in either order, and either alone behaves as before
  ([upgrade guide](docs/guide/upgrade.md#launch-with-the-organisation-chosen-migration-0102)).
- **Migration 0100** (the data lifecycle: three new tables, nothing changed) and **0101** (two nullable columns on
  `binding`: what was in force when a deletion began) run after them and break nothing
  ([upgrade guide](docs/guide/upgrade.md#the-data-lifecycle-migration-0100),
  [0101](docs/guide/upgrade.md#what-was-in-force-when-a-deletion-began-and-the-reviews-fixes-migration-0101)).
- **Data maps that say `delete.by: matura` now delete.** Such a map was stored and did nothing; after the upgrade
  Matura deletes the rows of every organisation that is `deleting`, once the map is approved (and, for storage the app
  manages, a delete login is registered and tested). Check `delete_by` in `GET /admin/v1/apps/{app}/data` first.
  **Migration 0103** (two nullable columns on `binding`) records who deletes when a deletion begins: a later change
  of `delete.by` applies to deletions that begin afterwards
  ([upgrade guide](docs/guide/upgrade.md#matura-deletes-by-the-data-map-migration-0103)).
- **Migrations 0097 to 0099** (which versions can serve a database, background jobs, erasure of directory records) run
  after those below. None of them stops an earlier build of 1.0 from working beside the new schema. 0099 builds an
  index on `scim_user`, which holds writes to it until it commits, and **deletes** the SCIM records and group
  memberships of people already erased; take the backup first
  ([upgrade guide](docs/guide/upgrade.md#lists-in-pages-problem-types-jobs-and-erasure-migrations-0098-and-0099)).
- **Access tokens that live longer than 10 minutes, or carry no `iat` claim, are refused** (401, naming the setting).
  The shipped realm issues 5-minute tokens: check your realm's access token lifespan and clients that override it, then
  shorten them or set `MATURA_MAX_TOKEN_LIFETIME` (chart `maturad.maxTokenLifetime`, 1 minute to 24 hours). Above 10
  minutes an app must load or poll the revocation list: one fed by webhooks alone forgets a revocation after 15
  ([upgrade guide](docs/guide/upgrade.md#schema-compatibility-reconcile-and-token-lifetimes-migration-0097)).
- **Problem types are URNs:** every error's `type` is `urn:matura:problem:<name>` (was
  `https://matura.dev/problems/<name>`; the names are the same). The SDKs and the portal of this release read both.
  Code that compares the whole URI, or takes the text after the last `/`, must change.
- **Rebuild or pull Matura's Keycloak image** of this release and upgrade it after maturad: its extension carries the
  sign-in event listener and a cheaper answer cache, and the image now counts sign-ins and their errors in Keycloak's
  metrics. With an image of your own, build it with `--event-metrics-user-enabled=true`.
- **Helm chart:** this upgrade restarts the pods once (annotation `checksum/refs`, for Secrets you reference), and the
  Secret the chart makes gains an empty key `internalTokenPrevious`.
- **Migrations 0093 to 0096** (operator tokens, destinations for the installation's audit log, a second webhook
  signing secret, the 120-character limit on names) run at start or in the chart's Job. 0093 takes a short exclusive
  lock on `audit_event`, then reads it once without stopping writes
  ([upgrade guide](docs/guide/upgrade.md#operator-tokens-webhooks-sign-in-events-mail-and-backups-migrations-0093-to-0096)).
- **maturad now requires TLS for mail.** `MATURA_SMTP_SECURITY` is applied: outside development the default is
  `starttls`, and nothing is sent to a server that offers no STARTTLS (the messages wait and are retried). `none`
  needs a mail server on a loopback address. The server's certificate and name are checked whenever TLS is used.
- **Helm chart, mail:** `smtp.security` now reaches maturad too. With `tls` it speaks TLS from the first byte to
  `smtp.addr`; `smtp.maturadAddr` is no longer needed, and one set beside `tls` is still treated as the server's
  STARTTLS address. The chart refuses `smtp.security: none` outside development unless maturad's mail address is a
  loopback one.
- **Self-service organisations are limited.** An account may own 10 organisations
  (`MATURA_MAX_TENANTS_PER_USER`; `0` for any number; operators are not held to it), and with
  `MATURA_DEFAULT_PLAN` those people create get that plan. The plan must exist, or maturad does not start.
- **Names of organisations and workspaces** have at most 120 characters and no control characters (422; also in user
  import). Longer names already stored stay until someone changes them.
- **Go SDK, breaking:** what it does in PostgreSQL moved to the package `…/sdk/go/maturapg`: `Contract`,
  `NewContract`, `Sync`, `TenantSync`, `TenantPool`, `NewTenantPool`, `WithTenant`, `WithPrincipalTenant`,
  `SetTenant` and the webhook handlers that write the contract tables (`maturapg.NewWebhookHandler`,
  `maturapg.NewTenantWebhookHandler`). `matura.NewWebhookHandler(secret, apply)` now takes a function, and
  `WebhookHandler.Apply` replaces its `Contract`, `DB` and `Tenants` fields. The module needs Go 1.26 or later, and
  an app that does not import `maturapg` does not build pgx.
- **SDKs repeat calls.** All three make calls to maturad that are safe to repeat up to 3 more times after 429, 502,
  503, 504 and failed connections, waiting at most 30 s in all, and send an `Idempotency-Key` with the other `POST`s.
  An app with its own retries around them should turn one of the two off ([Go](sdk/go/README.md),
  [Python](sdk/python/README.md), [TypeScript](sdk/typescript/README.md)).
- **Lists of `/v1` come a page at a time, and so do snapshots.** A script or integration that reads
  `GET /v1/tenants`, `…/members`, `…/grants`, `…/invitations`, `…/workspaces`, `…/agents`, `…/signup-links`,
  `…/support-access`, `…/access-reviews` or `…/role-collections/{id}/assignments` now gets 100 items unless it asks
  for more (`limit`, at most 1,000) and must follow `next_cursor` (passed back as `cursor`), which a list answers only
  when it left items out. An app's `GET /v1/apps/{app}/snapshot` without `limit` answers `422 too-many-rows` above
  5,000 rows instead of one very large answer: update the SDKs, which read snapshots in pages, before upgrading
  maturad; an app on an earlier SDK fails its catch-up once a tenant or the index is larger than that
  ([contract §7](docs/spec/03-app-integration-contract.md#7-change-feed)). `GET /v1/tenants/{tid}/exports`, which
  stopped at the 50 newest without a sign, is paged the same way.
- **Sign-ins in the audit log:** upgrade maturad, then Matura's Keycloak image, then run
  `keycloak/update_realm.py --apply`: it adds the event listener `matura-events` and the event
  `CODE_TO_TOKEN_ERROR`. A realm that keeps no events needs
  [this command](docs/guide/kubernetes.md#sign-in-events-in-an-existing-realm) instead. Expect more audit events.
- **The backup script is new.** `scripts/backup.sh` was largely rewritten (encryption, signatures, a manifest, a new
  order of dumps, `latest`, `prune`), and the chart can run it from CronJobs (`backup.enabled`, off by default). Its
  test (`deploy/test-backup.sh`, throwaway PostgreSQL and OpenFGA) passed on 2026-12-01; the CronJobs have not run on
  a cluster. Run `backup`, `restore-test` and a restore on a copy of your data before you rely on it. **With the
  Compose stack, run it from a container of its own**, no longer inside the database container, where GPG would restart
  the database; the script now refuses GPG there ([backups](docs/guide/backup.md)).
- **Migrations 0072 to 0075, 0091 and 0092, and access to apps only through roles.** The migrations add the tables
  of organisation portals, role collections and linked Google and GitHub accounts, and the assistant's widgets; they
  are numbered below 0090 and are applied all the same. After them, maturad changes each organisation once: admins
  no longer hold apps' owner roles implicitly (each is given them as ordinary grants first), new members get no
  default roles, pending invitations keep the default roles they promised, and an organisation with single sign-on
  or a SCIM token gets a collection "New members (as before …)" given to everyone who joins. **Nothing is revoked.**
  Owners are mailed and see a review screen of what the earlier rules gave; `matura check` reports organisations not
  changed yet. Organisations created by this build follow the new rules from the start, with no change, mail or
  review. Rolling back gives admins their implicit roles again
  ([upgrade guide](docs/guide/upgrade.md#portals-role-collections-and-linking-migrations-0072-to-0075-0091-and-0092)).
- **Run the realm update again** (`keycloak/update_realm.py --apply`): it adds the events of connecting and
  disconnecting Google and GitHub and gives `matura-console` the account page as its home address.
- **Migration 0114** adds a column to `invitation`, fills it and builds two indexes on it. Accepting, resending and
  withdrawing invitations wait meanwhile, some seconds for some hundred thousand invitations; more can be prepared before
  the upgrade
  ([upgrade guide](docs/guide/upgrade.md#invitations-by-address-and-whole-installation-reads-migration-0114)).
- **Migrations 0108 and 0109** build twelve indexes, and nothing that is audited can change until 0108 commits. On a
  large installation, create those on `audit_event`, `role_grant`, `role_collection_grant` and `app_user` beforehand
  ([upgrade guide](docs/guide/upgrade.md#lookup-indexes-and-audit-retention-migrations-0108-and-0109)).
- **Migrations 0061 to 0064, 0068 and 0090** run at start or in the chart's Job. 0061 builds three indexes on
  `audit_event`, and nothing that is audited can change until it commits; 0062 builds one on `usage_event`, and usage
  reports wait for it. On a large audit log, create 0061's indexes beforehand with `CREATE INDEX CONCURRENTLY`
  ([upgrade guide](docs/guide/upgrade.md#database-limits-lifecycle-sso-and-scim-migrations-0061-to-0064-0068-and-0090)).
- **Database time limits.** Every transaction of maturad now runs with `statement_timeout` 30 s and `lock_timeout`
  5 s (`MATURA_DB_STATEMENT_TIMEOUT`, `MATURA_DB_LOCK_TIMEOUT`; `0` for none). They replace limits set on the server,
  the role or the database URL. A request that reaches one answers 503 `timeout` with `Retry-After` (SCIM: a SCIM
  503). Background loops and the long calls have 10 minutes a statement.
- **Tenants deleted before this version are cleaned up** after the upgrade, by the purger's hourly pass: their
  domains, SCIM directory, invitations, access reviews, support access, agent consents, security policy, billing
  customer and exports are deleted, memberships become `removed`, grants `revoked`, and their identity providers are
  removed from Keycloak. Take the backup first if you may need any of it.
- **Usage events older than 400 days are deleted**, hourly (`MATURA_USAGE_RETENTION`, at least `35d`). Events the
  billing provider has not had yet are kept. Export what you keep longer before upgrading.
- **Proxies in front of maturad:** user import, `keys:rewrap`, bulk invitations, SCIM Bulk and group writes, role
  renames and deletions, export downloads, app snapshots, enabling an app and SCIM group mappings may now take 10
  minutes. Raise the proxy's timeout for these paths, or send smaller batches.
- **New settings are checked at start**, and a bad value stops maturad: `MATURA_LOG_LEVEL`, `MATURA_DB_*`,
  `MATURA_USAGE_RETENTION`, `MATURA_INSTALLATION_AUDIT_RETENTION`, `MATURA_MAX_TENANTS_PER_USER` and
  `MATURA_SMTP_SECURITY` (`none` outside development needs a mail server on a loopback address).
- **Run the realm update once** after upgrading maturad and Matura's Keycloak image:
  `python3 keycloak/update_realm.py --url <keycloak admin URL>` to see, then `--apply`. It adds the flow of Google and
  GitHub sign-in, Matura's operator condition, the sign-in theme `matura` and the agent consent page's redirect URI;
  Compose runs it at every `up` (service `keycloak-realm-update`). Migrations 0059 (sign-up links) and 0060 (the
  assistant) run at start. Rolling back needs social sign-in turned off first
  ([upgrade guide](docs/guide/upgrade.md#sign-in-features-the-redesigned-portal-and-the-assistant-migrations-0059-and-0060)).
- **Helm chart, social sign-in:** `keycloak.socialProviders.<google|github>.existingSecret` now feeds maturad, which
  makes the providers in new and existing realms; the chart no longer puts them in the realm import. Providers an
  earlier import made are adopted after the realm update.
- **Building from source** needs Anthropic's Go SDK (`github.com/anthropics/anthropic-sdk-go/v2`), maturad's first
  dependency on a vendor SDK, for the assistant's Anthropic provider.
- **Upgrade the Keycloak image too.** Part of the protection of operator accounts is in Matura's Keycloak extension.
  As before, upgrade `maturad` first.
- **Do not upgrade during a database dump, a long export or an open transaction.** A migration now gives up on a table
  lock after 10 s (`MATURA_MIGRATE_LOCK_TIMEOUT`, `database.migrate.lockTimeout`), tries six times, then fails and
  names who held the lock.
- **Key service:** outside development `maturad` refuses to start when it cannot wrap and unwrap a value with the
  current key. A key service that is down also stops new replicas.
- **Helm chart, ingress:** outside development it refuses to render with an ingress and no `trustedProxies`
  (`ingress.directClientAddresses=true` only if client addresses reach the pods unchanged).
- **Helm chart, metrics:** port 6006 moved from the public Service to `<release>-matura-metrics`. Point scrape
  settings of your own there.
- **Helm chart, mistakes it refuses.** Setting names it does not know and values of the wrong kind (`values.schema.json`):
  run `helm lint` with your values first. OpenFGA without `openfga.presharedKeySecret` outside development. An upgrade
  whose migrations would stop the maturad that is serving, unless `database.migrate.allowBreaking` is set
  ([upgrade guide](docs/guide/upgrade.md#which-versions-can-serve-a-database)).
- **Helm chart, identity and drains:** maturad runs as a ServiceAccount of its own: bind cloud and OpenBao roles to
  it. The disruption budget is now `maxUnavailable: 1`; a values file that sets `minAvailable` keeps that.
- **Audit verification:** `audit:verify` answers the stored result of a background check; add `?full=true` to check
  now. Until that check has reached the end of a chain, `matura check` and the trust page fail the chain's control
  ("not yet verified").
- **`matura import --timeout`** now bounds each batch, its wait included (default 30 minutes), not the whole run.
- **Conformance kit:** stricter. An app that passed before may fail now
  ([what it checks](docs/guide/conformance.md#what-it-checks)). It now runs cross-organisation probes for every
  resource its manifest lists (the organisation named in headers, query parameters and the body, a parent of another
  organisation, search and export, one person in two organisations, expired tokens on every verb, what refusals say);
  a manifest that already lists `read`, `update` and `delete` is probed on those too. The kit's own check ids are
  stable; the new ones start with `probe/`.
- **Conformance kit 1.3.0** says what it did not test: checks of endpoints the manifest does not declare are listed as
  skipped, the report ends with a block `Not tested`, and the last line reads `PASSED, NOT TESTED: n (...)` when anything
  was left out. New `--strict`, on by default with `--report-to`: exit code 3 when a check the manifest asks for was not
  made (`cache` or `tasks` without `--valkey`, say). New checks: an event signature dated in the future is refused, and an
  older membership event that arrives late changes nothing (with `enforces_membership`). The evidence carries `coverage`,
  which an older maturad refuses: upgrade maturad before the kit ([guide](docs/guide/conformance.md#reading-the-report)).
- **Conformance kit 1.4.0**: an app must take a token whose `aud` is a list that holds it, as tokens are when the manifest
  sets `auth.delegation`, and refuse one whose list does not. An app that compares `aud` as text fails
  `auth/<resource>/audience-list`: look for the client id in the list, as the SDKs do. `matura-conformance signin` checks
  the same in S7 and S19. Runs of kit 1.3.0 still count for the isolation level.
- **Isolation levels:** kinds of record with no `update` or `delete` endpoint declared to the kit are named under *Not
  covered*. What organisations are shown may be up to a minute old.
- **Compose: real email.** Set `MATURA_COMPOSE_SMTP_*` in `deploy/compose/.env` to deliver through your own mail server
  ([Send real email](docs/user-guide/getting-started.md#send-real-email)); without them mail still goes to Mailpit.
  Each start now sets the realm's mail server from these settings, replacing one entered by hand in Keycloak.
- The "Minimal install" example in the chart's `values.yaml` names the Keycloak database and administrator Secrets, so
  it renders.
- **Compose: real sign-in is not silently dropped.** A stack started with `MATURA_COMPOSE_AUTH=oidc` no longer starts
  maturad in development mode when the variable is missing: the new service `sign-in-mode-check` stops it and says what
  to set. Keep the choice in `deploy/compose/.env`. A stack from before this change is remembered from its next start.
- **The chart's ingress publishes less of Keycloak:** the sign-in realm (the issuer's) and `/resources`, no longer all
  of `/realms`. The administrator realm `master` is no longer reachable from outside: administer inside the pod or over
  `kubectl port-forward`, and list any other realm people sign in to in `ingress.keycloak.extraPaths`
  ([upgrade guide](docs/guide/upgrade.md#mail-settings-and-the-public-keycloak-paths)). maturad also reads the keys of
  the issuer's realm, so a realm of another name works with the chart's Keycloak.
- **Keycloak's mail (Helm chart).** An existing realm keeps the mail settings it was imported with (often
  `mailpit:1025`, which no cluster has): after upgrading,
  [move it to your server](docs/guide/kubernetes.md#mail-settings-of-an-existing-realm). An SMTP login holding `"`,
  `\` or `${` needs `keycloak.importRealm: false`
  ([upgrade guide](docs/guide/upgrade.md#mail-settings-and-the-public-keycloak-paths)).
- Scripts that use a client's service account as operator stop working: `maturad` refuses it
  (403 `operator-service-account`) unless `MATURA_OPERATOR_SERVICE_ACCOUNTS=on`. Operator clients need the `basic` and
  `profile` scopes.
- Existing installations do not require a second factor on operator requests until you set
  `MATURA_OPERATOR_SECOND_FACTOR=required`, after upgrading the Keycloak image and the realm's flows. New installations
  require it.
- New realms require a second factor of operators; existing realms change only after running
  `keycloak/require_operator_second_factor.py`. Enrol operators and update scripts first
  ([how](docs/guide/kubernetes.md)).
- The control-plane database must be Postgres 15 or newer. Until every `maturad` replica is upgraded, apply no
  manifest with `services` and no plan with `limits.services`, and keep earlier encryption keys
  ([upgrade guide](docs/guide/upgrade.md)).
- An hourly drift check now reverts hand changes to `PUBLIC` grants and tenant role logins on registered database
  servers, and audits them.
- Upgrade `maturad` before the Keycloak extension; upgrading both at once refuses tokens briefly. Existing realms must
  register the `matura-select-organisation` required action to turn the organisation chooser on
  ([how](docs/guide/kubernetes.md)).
- Database passwords of platform-managed roles now change every 30 days. Upgrade app SDKs before the first change, and
  check hand-written clients and pooler user lists, or set `MATURA_POSTGRES_PASSWORD_ROTATION=off`.
- **Rotate the `matura-admin` client secret.** Every earlier Kubernetes and Compose install imported the development
  secret printed in this repository, whatever was configured, and kept it. That client manages users, clients and
  identity providers. Set your own, then check the realm's admin events and users
  ([how](docs/guide/kubernetes.md#rotate-the-old-matura-admin-secret)). The SMTP settings of such a realm are the
  development ones too.
- **Plan an outage, not a rolling upgrade.** Keycloak 26.8 cannot run beside 26.4, and an earlier `maturad` cannot
  open secrets that this version writes. Rolling back means restoring the backup taken before the upgrade.
- **Keycloak 26.8.2.** An existing `matura` realm needs two changes by hand: give `matura-admin` the `kc-admin-api`
  default client scope (without it session, MFA, SSO and agent calls fail with 401) and allow
  `matura-token-mapper` to client administrators (without it creating an agent fails with 403)
  ([steps](docs/guide/kubernetes.md#upgrading-keycloak-from-264-to-268)). Self-registering people now verify their
  email before choosing a password. Drop-in installs need the extension built for 26.8.
- **https URLs are required** outside `MATURA_ENV=development`: `MATURA_PUBLIC_URL`, `MATURA_ISSUER` and, when set,
  `MATURA_INVITE_ACCEPT_URL` must be https and not localhost or a loopback address. The chart requires `publicURL` and
  `keycloak.hostname` (or `keycloak.issuer`).
- **New ports:** maturad 6001 (was 8080), Keycloak 6002, Mailpit 6003, OpenFGA 6004, portal development server 6005,
  metrics 6006 (was 9090). Update proxies, scrape settings, redirect URIs of an existing realm, `MATURA_URL` and any
  other address that names the old ones. In the Helm chart the internal API is on 6007.
- **Database role:** outside development maturad refuses to start when its database role is a superuser, has
  `BYPASSRLS` or owns the tables, directly or through membership.
- **Migrations 0016 to 0058** (34 files; some numbers are unused). Migration 0026 drops every stored idempotent
  response (a retry of an earlier request answers 409); 0027 erases the bodies of emails already sent or failed; 0046
  renames `db_server` and `placement`, leaving views; after 0036 and 0037, logins of the database roles of tenants that
  are suspended or waiting for deletion are disabled and a plan's `limits.postgres` is applied; from 0022 a tenant with
  agents keeps its audit log at least six months.
  [What each one asks of you](docs/guide/upgrade.md#migrations-0016-to-0058). `maturad migrate` is a new command;
  without `MATURA_MIGRATE_DATABASE_URL` a serving maturad refuses to start on a schema that lacks a migration.
- **Helm chart:** a pre-install and pre-upgrade Job migrates and the serving pods no longer get the owner URL; the
  chart generates no secret, so `kek`, `internalToken` and `keycloakClientSecret` (at least 32 characters) must come
  from values, your Secret or the release's existing one; an enabled ingress needs `ingress.tls` for its hosts outside
  development; the metrics port is reachable from the `monitoring` namespace only (`networkPolicy.metricsFrom`); the
  preStop wait needs Kubernetes 1.30 (`maturad.preStopSeconds=0` on older clusters); set `trustedProxies` behind an
  ingress. With the bundled Keycloak, maturad calls its admin API at the Service inside the cluster
  (`MATURA_KEYCLOAK_URL`; `keycloak.adminURL` changes it), and `trustedCA` also reaches the migration Job, OpenFGA
  and, as files for its JDBC URL, Keycloak.
- **The internal API (`/internal/v1`) has its own port** in the Helm chart (6007, Service
  `<release>-matura-internal`; `MATURA_INTERNAL_ADDR`), and the public port no longer serves it. Your own Keycloak
  (drop-in) must be pointed there and named in `internalAPI.allowFrom`. Upgrading a release of an earlier chart
  without refusing sign-ins takes
  [two upgrades](docs/guide/upgrade.md#the-internal-api-moves-to-its-own-port). Compose and installs that do not set
  `MATURA_INTERNAL_ADDR` serve it as before.
- **Realm and Compose:** the production realm takes the portal's redirect URIs from `MATURA_PUBLIC_URL`, has no demo
  client, and has Google or GitHub sign-in only when configured. A realm imported earlier keeps `agentcanvas`, `google`
  and `github`: delete what you do not use. Matura's Keycloak image refuses `--import-realm` without a client secret
  of 32 characters and without `MATURA_PUBLIC_URL`. Compose publishes its ports on 127.0.0.1 only.
- **Building from source needs Go 1.27** (the Go SDK module too).

### Changed behaviour that apps, scripts and administrators notice

- **Single sign-on:** of two changes of one connection at the same moment, the second answers 409.
- **Apps that declared nothing about isolation:** their tile and `GET /v1/portal/{org}/apps` have no `isolation`; every
  declared level is shown as before. Admins still read *Not declared*, with whom to ask.
- **Database connections:** unless its database URL sets `pool_max_conns`, a maturad replica may open two more: `max(4, CPUs)`
  and 11, one for each background loop. If you set `pool_max_conns` or a tight `max_connections`, include the eleven
  ([technical specification §8.1](docs/spec/02-technical-specification.md#81-leader-election)).
- **Replacing retention or the security policy says its switch:** `PUT …/retention` without `legal_hold`, and
  `PUT …/security-policy` without `require_mfa`, is 422 and changes nothing. Before, left out meant off. Scripts that send
  part of the settings must send all of them.
- **Manifests:** `integration.profile: gateway` is refused (422) for an app that does not already say it: the gateway is not
  available in this release. An app that says it keeps it, and people read that Matura does not check it.
- **Audit log:** each replica runs one full verification (`audit:verify?full=true`) and one export of a chain at a time, and
  at most four of each; more are 429 with `Retry-After`. The stored result of the last verification is answered as before.
- **Every list pages alike:** `cursor` and `limit` (100 unless said, more than 1,000 is taken as 1,000, no number is 400), and
  `next_cursor` only when there is more; the audit lists alone answer `null` on their last page. New for
  `/admin/v1/users` (`after` still works, for one release), `/admin/v1/tenants` (100 a page, was 50; a wrong cursor is
  400, was 422), `/admin/v1/evidence`, billing dead letters and data runs.
- **Read one again after a 412:** `GET /v1/tenants/{tid}/members/{uid}`, `GET …/workspaces/{wid}` and
  `GET /admin/v1/apps/{slug}/roles/{name}` answer the `ETag` that a change takes as `If-Match`.
- **The first save of settings is checked too.** `If-Match: "0"` (the version of a security policy, retention, portal or
  assistant settings never saved) is refused with 412 once someone else has saved them.
- **SDKs, tokens:** all three refuse a token issued more than the leeway (30 s) in the future (Python did). With a
  revocation set they also refuse a token without `iat`, let a revocation cover tokens issued up to 5 seconds after it, as
  maturad does, and keep revocations as long as the loaded list says. Go `VerifyClaims` checks revocations too.
- **SDKs, more than 40 permissions:** a permission check answers 500, not 403, for a token with `perms_ref` until the
  verifier is given `RolePermissions` (Added, below).
- **SDKs, webhooks:** a receiver with an empty signing secret is refused when it is made (Go panics; a handler literal
  answers 500). Python answers an event that lacks a needed field 400 (`matura.InvalidEvent`), not 500.
- **SDKs, change feed:** in `Sync`, an event of one tenant that cannot be applied holds back that tenant only, and an invalid
  one is skipped. Catch-up logs both and no longer fails for them; `CatchUpReport` (`catch_up_report`, `catchUpReport`)
  returns them.
- **SDKs, shared mode:** an app that connects as the owner of its tables, a superuser or a role with `BYPASSRLS` gets an error
  in its log: row-level security does not bind that role
  ([two roles](docs/guide/designing-apps-for-matura.md#71-every-tenant-owned-table)).
- **Python SDK:** the `fastapi` extra needs FastAPI 0.121, so that `tenant_session` commits before the answer is sent.
- **Contract tables:** new index `matura_inbox_received`, for pruning. `Create` or the SQL file adds it (it blocks writes to
  `matura_inbox` meanwhile); in MySQL [by hand](docs/contract/sql/README.md).
- **Go SDK, tenant routing:** `TenantPool` and `TenantKeys` renew credentials beside the requests and remember a refusal
  for 5 s or until the tenant's next event: pass your events to `HandleEvent`. A schema or database tenant's pool closes
  after 60 s without use (10 minutes before) and keeps to the plan's `connection_limit` divided by the new option
  `Replicas`. No connection within `AcquireTimeout` (5 s), or a database that takes no more, is `ErrTenantNotReady` (503).
- **Go SDK, `TenantSync`:** `Timeout` now bounds each step, not a storage's whole copy, so a run may take longer. Copies
  made are kept when a run ends early. A new member's profile is applied just after the membership, in a transaction of
  its own. `matura.tenant.deleted` reaches shared storage, with its hooks. Up to `Connections` (32) stay open during a run.
- **TypeScript SDK, tenant routing and `TenantSync`:** as in Go. The options are `replicas`, `acquireTimeoutMs`,
  `allowOwnerRole` (`TenantClients`) and `connections` (`TenantSync`); `idleMs` is 60 s for a schema or database tenant and
  10 minutes for the shared pool, and `timeoutMs` bounds each step. A role of shared tenants that row-level security does
  not bind is reported to `onWarning`. Storage the app manages itself is copied once more by the first catch-up: its note
  now names it as the Go SDK does.
- **Python SDK, tenant routing and `TenantSync`:** the same as in Go, with the options `replicas`, `acquire_timeout` and
  `connections`. The routers' shared pool has 10 connections, not 20 (`shared_max_overflow` is 0). `TenantCaches` renews
  and remembers as the routers do. App-managed storage is copied once more: its `copy:` row now names it as Go does.
- **Python SDK, `for_each_tenant`** publishes for every tenant that has the app, suspended ones too, and counts them; the
  worker drops those that may not run.
- **`matura app apply` prints new client and webhook secrets in a terminal only.** Elsewhere it applies nothing and exits 2
  when a secret would be made, unless `--secrets-file PATH` (or `--show-secrets`) is given; `--json` leaves secrets out
  ([guide](docs/guide/designing-apps-for-matura.md#registering-the-app)).
- **`matura import clerk` with a CSV** imports an address as verified only when `verified_email_addresses` lists it, and
  banned or locked people as deactivated. Without the column everyone is unverified, with a warning.
- The commands of `matura` do not follow redirects: set `MATURA_URL` to maturad's own address. `-h` exits 0 everywhere.
- `matura data agent` logs `maturad-<status>` when maturad refuses it, instead of `unreachable`.
- `matura-mockidp` listens on `127.0.0.1:9400` unless `-addr` says otherwise.
- **`POST /v1/tenants` with `owner_email` answers with the owner invitation's link** (`accept_url`, once), which the
  portal shows on the new organisation's page. The answer is `no-store`: a retry with the same `Idempotency-Key` gets
  409 `idempotency-not-replayable`, as for other one-time secrets.
- Operators with support access, which only reads, are offered no changes on Agents, Invitations and role collections.
- **The readiness report counts what each organisation chooses by share**
  ([guide](docs/guide/readiness.md#kinds-of-control-and-the-score)). Such controls (`kind: customer-choice`) no longer
  fail when one organisation lacks them: the status is then `by-choice`. Three controls are `informational` and not
  scored. Scores change: check your `--min-score`. A control's `tenants` holds only the first 20 that fail, beside the new
  `passing` and `total`.
- **The trust page shows them as "Available"** with the percentage of organisations that chose them; `in_place` and
  `applicable` count the rest. `tenant-agent-logs` is no longer on it, and four controls have more exact titles.
- **The policy templates say what the installation does**, from its settings, and name the limits of deletion,
  revocation, isolation and backups. Fill yours again; `backup_protection` and `internal_encryption` are new.
- In OSCAL a finding names a fix only when its control is not satisfied.
- **Usage is billed by one provider at most.** Where Matura cannot tell whether an event was counted, it does not bill:
  the event becomes a dead letter with `may_be_counted: true` that `dead-letters:replay` leaves out
  ([guide](docs/guide/billing.md#refused-usage)).
- **Backlogs of usage and webhooks leave without pauses**: receivers see a higher rate while they catch up.
- **`/healthz` of `matura data agent` is about the agent alone**: 200 while its work goes on, also during a long deletion
  and while maturad is down. Whether the change feed can be read is on the new `/readyz` and in `matura_agent_feed_ok`
  ([guide](docs/guide/data-agent.md#71-the-probes)).
- **An operator can vouch for a person's erasure only once a turn of it has stopped, or after a day**; before, the answer
  is 409. An app that repeats `:erased` within a minute gets the same answer, and nothing more is recorded.
- A service added to an app's manifest gets its bindings at the provisioner's next round, as before; other bindings
  that are owed are looked for every 30 seconds instead of every two.
- **Access reviews of any size**: a review with more than 500 grants is applied in steps. `:complete` answers 202 with
  the new status `completing`, and the background finishes it, going on where it stopped if it is interrupted. A review
  with more than 1,000 items is answered with `items` empty, `items_truncated: true` and `item_count`; its items are
  listed in pages by the new `GET /v1/tenants/{tid}/access-reviews/{id}/items`.
- **Consents of an agent** (`GET /v1/tenants/{tid}/agents/{id}/consents`) come in pages: `limit` (default and most 1,000),
  `cursor` and `next_cursor`.
- **SCIM groups**: a PATCH that adds or removes members touches those members only, and several at the same time all
  succeed. Requests about groups may be 8 MB (other SCIM requests 1 MB).
- **Role collections**: a change goes to the background (202, `applying`) when it gives or takes more than 5,000 roles in
  all (people times roles changed), not only when it reaches more than 1,000 people.
- **Consent to an agent is given app by app.** On the consent screen a permission unticked in one app is refused in
  that app, whatever is ticked in others, and "everything you can do" ticked for one app stays there.
  `POST /v1/me/consents` takes `apps: [{app, permissions}]`, the consent lists return it, and
  `GET /v1/me/consent-request` names each app's `slug`. The flat `permissions` list still means the same names in every
  app, and consents given before keep exactly that meaning; people who want to tell apps apart allow the agent again.
- **Deleting an organisation removes more.** When its deletion finishes, its agents and service accounts become deleted
  and their clients, with their secrets, are removed from Keycloak; its sign-up links and audit destinations are
  deleted. Organisations deleted earlier are cleaned up the same way within an hour of the upgrade.
- **A webhook endpoint counts as failing after five minutes without a delivery**, in the portal, the readiness report and
  `matura_webhooks_failing`; before, only after an event was dropped, a day later. An event answered with 400, 404, 410
  or 422 is skipped after one hour instead of 24; `MATURA_WEBHOOK_GIVE_UP` sets the time for other failures.
- **The webhook test call follows `MATURA_OUTBOUND_ALLOW`** and tells operator tokens the class of an error (`status`,
  `refused`, `timeout`, `tls`, `unreachable`) instead of its text.
- **Invitations have limits per organisation:** 200 a day made or resent, 50 until the organisation has verified an
  email domain, and 500 open at once. Past one, the answer is 402 `plan-limit` (`limit` `invitations_per_day` or
  `pending_invitations`; an error per row in a bulk upload) and says what the admin can do. Settings
  `MATURA_INVITATIONS_PER_DAY`, `MATURA_INVITATIONS_PER_DAY_UNVERIFIED`, `MATURA_PENDING_INVITATIONS`; per plan or
  organisation `max_invitations_per_day`. Operators are not limited.
- **The subject of an invitation** of an organisation without a verified domain is "You are invited to join an
  organisation on Matura"; the text still names the inviter and the organisation.
- **Storage an app keeps in shared tables is ready as soon as an organisation enables the app.** A new manifest
  setting `ready: auto | app` (on `tenancy` and on each Postgres service) says who confirms that storage is ready. The
  default is `auto` for exactly the combination Postgres, mode `shared`, manager `app` (also with no `tenancy`
  section), and `app` everywhere else; `auto` elsewhere is refused (422). Applying a manifest writes the default out;
  **a manifest stored before this release says nothing and first keeps the app-confirmed flow**: its apply's preview
  shows the change of `ready`, and a binding of such an app (shared, kept by the app, no `ready` stored) that has waited
  in `requested` for more than `MATURA_APP_READY_GRACE` (default `1h`; `off` or `0` turns it off; chart
  `maturad.appReadyGrace`) is marked `ready` by Matura, labelled "assumed ready: no confirmation from the app after
  1h", with the audit entry `binding.assumed-ready` naming the rule `legacy-ready-grace`; `ready: app` is never marked
  and an app that confirms in time is not affected. Matura makes such a binding `ready` itself, with the same events and audit entry
  as the app's `:ready`, and within seconds of that apply marks the organisations' bindings that are still `requested`
  ready, so launcher tiles stop saying "setting up" without any call from the app. The app's own register and `:ready` calls stay harmless. An app that really prepares something
  per organisation and wants the tile to wait writes `"ready": "app"`. Deleting is not changed: Matura never confirms
  an app's data deletion, whatever `ready` says
  ([technical specification §7.2, §7.3](docs/spec/02-technical-specification.md)).
- **A token issued within 5 seconds after a revocation is refused**, as one issued before it, to allow for Keycloak's
  clock being ahead of the database's: someone who signs in again within those seconds is asked once more. maturad
  keeps and lists a revocation for as long as a token it covers could be accepted.
- **A newer schema can stop an older maturad.** A migration an older version cannot work beside is marked; from
  migration 0097 on, a maturad that lacks a marked migration refuses to start and to migrate, and a replica already
  serving fails readiness within 30 seconds and stops its background work (metric `matura_schema_compatible`, alert
  `MaturaSchemaIncompatible`). `maturad migrate --check` (with the new version, changes nothing) exits 0 when a rolling
  upgrade may keep the old version serving, 2 when it needs an outage and 1 when it cannot tell
  ([upgrade guide](docs/guide/upgrade.md#which-versions-can-serve-a-database)). A start with
  `MATURA_MIGRATE_DATABASE_URL` set checks the schema after migrating too.
- **`If-Match` is honoured on workspaces, members and app roles:** their `PATCH` answers an `ETag`, and a stale
  version now gets 412 `version-mismatch` where the header was ignored before.
- **`PATCH /v1/tenants/{tid}` changes `status` or `assistant` alone:** sent with other fields it answers 422, where it
  could save the fields and then fail on the status.
- **Keycloak's refusals reach operators only:** a 502 `keycloak-error` tells a tenant's admins that the identity
  service refused, without its message, which operators and maturad's log still get.
- **Imports and key rewraps can run as jobs:** with `Prefer: respond-async`, `POST /admin/v1/users:import` and
  `…/keys:rewrap` answer 202 with a job that one replica runs (`GET /admin/v1/jobs/{id}`, kept a day after it ends;
  migration 0098, background loop `jobs`). Without the header they answer as before. `matura import` asks for jobs,
  follows them, and still works against an earlier maturad.
- **Tenant exports hold more** ([what is in them](docs/spec/02-technical-specification.md#141-tenant-data-export)):
  also role collection assignments, sign-up links, domains, the SSO connection, SCIM connections, users, groups and
  mappings, agents and their consents, access reviews, oversight records, entitlements, usage counters, the billing
  link, support access and audit destinations, never their secrets or codes. The format is still
  `matura.tenant-export/v1`: a reader must ignore fields it does not know. A larger bundle reaches the 64 MiB limit
  sooner.
- **Erasing a person removes what directories provisioned about them:** their SCIM records and group memberships in
  every organisation are deleted, and the audit log shows the pseudonym for their userName, externalId, addresses and
  names. A directory that still assigns them may provision them again.
- **No list is cut without a sign.** The lists above, and `/admin/v1/tenants/{tid}/support-access`, follow one
  convention: `limit` (default 100, at most 1,000; more is taken as 1,000, less than 1 is `400`), `cursor`, and
  `next_cursor` whenever items were left out. Pages are read in a fixed order after the last item's place, so an item
  added or removed between two pages neither repeats another nor hides one. Invitations (cut at 500 before), sign-up
  links and support access requests (cut at 200) now list every one. `GET /v1/tenants/{tid}/members` takes `q`
  (email or display name, any case). A cursor of another list, or a made-up one, is `400`. The portal reads every
  page of the lists it shows; the assistant reads records page by page when it shows them on a card, and says when an
  organisation has more members (or other choices) than a question or form offers.
- **Snapshots in pages, and what they cannot carry is repaired** (contract §7). `GET /v1/apps/{app}/snapshot` takes
  `limit` (at most 5,000) and `page` and answers `next_page`; parts come in the order workspaces, memberships, users,
  grants. Every page carries `as_of_version`; the index adds `tenants_left` (tenants that turned the app off or are
  being or were deleted, with their rows and the app's switch), and a tenant that turned the app off answers its row
  with `app_status: "disabled"` rather than 404. The SDKs' `Sync` and `TenantSync` read snapshots in pages (each in a
  transaction of its own) and, after an expired cursor, mark deleted the roles the index no longer names and revoke
  their grants, give tenants that left the `matura.tenant_app.disabled`, `matura.tenant.deleting` and `.deleted`
  events they missed (with the app's hooks, once), and mark purged tenants deleted. New SDK helpers: Go
  `Client.SnapshotPage`, `SnapshotPages`, `Index`, `maturapg.Contract.ApplyLeft`, `Reconcile`; Python
  `snapshot_pages`, `index`, `SyncMaturaAPI.tenants`, `Contract.apply_left`, `reconcile`; TypeScript `snapshotPages`,
  `index`, `Contract.applyLeft`, `reconcile`. The Go client returns `ErrResponseTooLarge` for an answer over 64 MiB
  instead of parsing a cut one.
- **Access to apps is only through roles.** Only an organisation's owners hold an app's `owner_role` without a
  grant; admins hold what they are given. A manifest's `default_role` is now the role suggested where an admin picks
  one and is never granted by itself: people who join get what their invitation, sign-up link, role collections and
  directory groups name. An app may get a token with empty `roles` and `perms` for a member, and must handle it
  ([design rules](docs/guide/designing-apps-for-matura.md#6-authorisation-design-rules)). SSO and SCIM joins get only
  the collections marked "everyone who joins" and their groups' roles.
- New sign-up links have `grant_defaults` off unless the request sets it; links made earlier keep theirs.
- Revoking by hand a grant a role collection made answers 409 naming the collection.
- Members land on their organisation's portal (`/portal/o/<address name>`) after sign-in, not on its Overview; owners
  and admins still land on the Overview. A member reaches the organisation's pages from **Organisation details**.
- **The assistant's limits hold inside an answer, and are shared out.** An answer reads at most 150,000 input tokens over
  all its model requests (`MATURA_ASSISTANT_MAX_INPUT_TOKENS`) and stops when its own use reaches the plan's limit or the
  daily budget; it keeps what it holds and says why. While an installation has more than one active organisation,
  **one organisation may use 25 % of `MATURA_ASSISTANT_DAILY_TOKEN_BUDGET` a day** (`MATURA_ASSISTANT_TENANT_SHARE`; 100
  for no share). A replica works on 16 answers at a time (`MATURA_ASSISTANT_MAX_TURNS`), a quarter of them for one
  organisation while there are others; one more is refused with 429 `assistant-busy` and `Retry-After`. The assistant
  reads at most 16 KB of one result. Installation › Assistant says when no daily budget is set (`warnings` in
  `GET /admin/v1/assistant`) ([limits](docs/guide/assistant.md#limits)).
- **Stop ends the assistant's answer on the server**: the request to the model is closed, what was written is kept, its
  tokens are counted and the next message is taken. API: `POST …/assistant/conversations/{id}/turn:stop`
  ([limits](docs/guide/assistant.md#limits)).
- The assistant asks which member, app, workspace or role collection a change is about in a question that Matura words;
  the record chosen there counts as named by the person, so a removal can follow without typing the address.
- On a touch keyboard Enter makes a new line in the assistant's message box; the button sends.
- The assistant's panel: the line under the message box names the model and links **What is sent?**; there is no
  "About the model" any more. The confirm button names the act (**Send invitation**, **Give access**…).
- **Deleting a tenant now removes what identifies its people** when the deletion finishes: its verified domains (so
  another tenant can verify them), SCIM directory, invitations, access reviews, support access, agent consents,
  security policy, billing customer and exports; memberships become `removed` and grants `revoked`, without events;
  its identity provider is removed from Keycloak. `tenant.data_purged` records the counts. The tenant row, audit log,
  usage, bindings and accounts stay ([what stays](docs/guide/backup.md)).
- Verified domains are looked up again every 30 days, so maturad needs DNS. A domain whose TXT record is gone stays
  verified; `last_error` and the audit log (`domain.check_failed`) say so, and the readiness control
  `tenant-sso-identity-provider` fails until it is back.
- SCIM: deactivating or deleting the only active owner answers 409 (was 400), audited once
  (`scim.last_owner_refused`); Bulk takes at most 100 operations (was 1000) and answers 503 for those not started
  within 20 s; a `PATCH` without `If-Match` is applied again, up to three times, when the resource changed meanwhile.
  A request stopped at a database limit answers 503 with `Retry-After` instead of 500.
- SCIM group mappings take effect when the app is enabled, and for someone who is reactivated or rejoins, instead of
  at the group's next change.
- The assistant: a choice the person clicks no longer counts as their own words (see Security). In a conversation
  started before the upgrade, earlier messages do not count either; the person names the target again. Messages in
  `GET /v1/tenants/{tid}/assistant/conversations/{id}` gain `origin` (user messages) and `choices` (an answer that
  asked).
- The purger handles tenants, access reviews and domains one by one: one that fails is logged and tried again next
  round instead of stopping the round. Expired idempotency keys are deleted by the purger in batches.
- **Operator tokens.** `POST /admin/v1/operator-tokens` gives automation a scoped token (`mop_…`) that lives at
  most 90 days, in place of a person's password and second factor. It reaches only the routes of its scopes (403
  `operator-token-scope`), and the audit log names it as actor kind `operator-token`. The readiness control
  `install-operator-tokens` names tokens unused for 30 days
  ([how](docs/guide/kubernetes.md#scripts-and-ci)).
- **The installation's own audit log** can be exported (`GET /admin/v1/audit/export`) and streamed to destinations
  (`/admin/v1/audit/sinks`).
- **Webhook signing secrets can be rotated** (`POST /admin/v1/apps/{slug}/webhooks/{id}:rotate-secret`). For the
  overlap (24 hours unless asked otherwise, at most 7 days) each delivery carries two `v1` signatures. A receiver of
  your own must accept any one of them
  ([key rotation](docs/guide/key-rotation.md#webhook-and-audit-stream-secrets)).
- The webhook relay no longer opens the secret of an endpoint that has nothing new, and it and the audit streamer keep
  an opened secret for 5 minutes, so a key service is asked far less often.
- **Sign-ins, failed sign-ins and sign-outs** appear in audit logs (`user.signed_in`, `user.sign_in_failed`,
  `user.signed_out`), with the address they came from.
- At the limit on organisations per account, `POST /v1/tenants` answers 402 `plan-limit` (`limit` `max_tenants`).
- Repeating a `PATCH` of an agent that names its name, description or status now reaches Keycloak again, so a failed
  update there is repaired. Callers that need Keycloak's admin token share one sign-in, and a failed one is answered
  for a second without asking again.
- **Metrics and alerts:** maturad reports failed and waiting work, each background loop's leader and rounds, calls to
  other services, refused requests, database pools and the process, with 20 new alert rules (placements,
  provisioning, audit chains and destinations, exports, deletions, permission and billing sync, pools, dependencies,
  key services), new thresholds under `metrics.prometheusRule.thresholds` and a larger Grafana dashboard
  ([monitoring](docs/guide/alerts.md)). Review the alerts before you route them to someone on call.
- **SDKs:** the three now cover plan entitlements, usage and quotas, field encryption (the same values in all three)
  and typed API errors, and `Sync` and `TenantSync` prune `matura_inbox`. TypeScript also ships CommonJS and adds
  `maturaMiddleware`, `withPrincipal` and `currentPrincipal`; its placement, credential and binding calls return
  typed results, so TypeScript code that treated them as untyped may need a change. Python errors are
  `matura.MaturaAPIError`, still an `httpx.HTTPStatusError`
  ([what each SDK has](docs/guide/designing-apps-for-matura.md#what-each-sdk-has)).
- **Backups:** the databases are dumped `matura` first, then `keycloak`, then `openfga`; dumps can be encrypted (age
  or GPG) and signed; `manifest.json` records each dump's time and log position; `restore` checks the files first;
  `restore-test --report` needs an operator token with the scope `evidence:write`. After a restore, force a full
  permission sync ([restore](docs/guide/backup.md#restore)). As above, untested.
- `MATURA_OPERATOR_SECOND_FACTOR=off` is now obeyed by Keycloak too: operators sign in without being asked for or made
  to set up a second factor (Compose: `MATURA_COMPOSE_OPERATOR_SECOND_FACTOR=off`). The dashboard and `matura check`
  say so ([how](docs/user-guide/operators.md#how-to-stop-asking-for-a-second-factor)).
- Only owners can turn an organisation's **Require a second factor** off; admins can still turn it on.
- People whose only memberships came from sign-up links cannot create organisations (403 `tenant-signup-closed`)
  unless `MATURA_SIGNUP_MEMBERS_CREATE_TENANTS=on`; `GET /v1/me` gains `can_create_tenant`.
- The organisation's home (**Overview**) starts with **Your apps**, so a plain member sees their apps first.
- `GET /v1/tenants/{tid}/domains` also answers `sso: {connected, sso_only}`.
- The portal is redesigned ("Ink and Paper"): grouped navigation, a top bar with breadcrumbs, members managed in a
  sheet at `?member=<id>`, views and filters in the address, self-hosted fonts, and maturad serves it with gzip. Page
  names, addresses and button texts are kept ([portal guide](docs/guide/portal.md#using-it)).
- Keycloak's sign-in and sign-up pages use Matura's theme `matura`, with Google and GitHub above the form.

- Tenant owners and admins can no longer list or end the sessions of an operator's account, or reset its second
  factors; SCIM does not link, rename, sign out or erase it. An identity provider cannot sign it in for the first
  time while it has no second factor, and does not link an unverified account that is in use.
- While a tenant has a live SCIM token, a removed member does not rejoin by signing in through SSO
  (`not_provisioned`).
- A request is stopped after 25 s (a few bulk calls: 10 minutes) with 503 `timeout`. Headers over 64 KiB are refused.
  Unknown API paths and methods answer 404 and 405 as problem documents.
- Refused requests are audited at most 5 times in a burst, then once a minute, per caller, reason and tenant, with the
  route as the target. An audit event keeps at most 512 bytes of target and 64 KiB of data.
- **Idempotency:** a first attempt that ended without storing a response answers 409 `idempotency-in-flight` with
  `Retry-After`, then, after about 2 minutes, `idempotency-unknown`. It is not run again under that key.
- With `MATURA_TENANT_KEYS=off`, calls that would change or create keys now do nothing besides answering 501.
- Statements on registered database servers time out (`MATURA_PROVISIONER_STATEMENT_TIMEOUT`, 2m; lock waits 10 s)
  and are retried. Passwords are sent to those servers as SCRAM-SHA-256 verifiers; a server that refuses pre-hashed
  passwords fails the placement.
- The OpenFGA mirror's full resync removes stale tuples. A change that is refused or unreadable 20 times in a row is
  skipped and audited (`fga.change_skipped`).
- **SDKs:** answer 503 with `Retry-After`, not 401, while no signing key can be loaded (Python `KeysUnavailable`, and
  the same in TypeScript; Go `ErrKeysUnavailable`). A token with a known key no longer waits for a key fetch. Webhook
  bodies over 1 MiB are refused (413).
- **Go SDK:** `EntitlementCache` returns stale entries at once and refreshes them in the background; `FieldCipher`
  bounds and expires the data keys it holds.
- `matura import` takes a fresh token from `MATURA_TOKEN_COMMAND`, resumes with `--state`, and exits 3 when it is
  signed out.
- The conformance kit also sends not-yet-valid, tampered, unsigned, HS256-signed and tenant-less tokens, checks the
  read permission, tests the manifest's new `update` and `delete` endpoints from another tenant and, with
  `enforces_membership`, a removed member.
- Only owners remove a verified domain (the last one stays while SSO only is on) and change the IP allow-list. Admins
  can no longer revoke an owner's tokens or change owner invitations.
- A sign-in that needs a second factor now fails, naming the cause, when the realm cannot enrol or ask for one (update
  the Keycloak image).
- Turning support access off ends the access that is running.
- A person in several organisations signing in to an app that names none is now asked which one. To keep the old
  behaviour, send `matura_tenant=@last`.
- An organisation that requires a second factor now refuses app tokens (`mfa_required`) to sessions without one, except
  through its own identity provider; send the person back to sign in with `acr_values=2`.
- A refresh token can now yield tokens for any of the person's organisations (`matura_tenant`), each fully checked.
- **Adding members (decision D1):** only operators add any existing account directly. Others may add one only when its
  verified email is in a domain the tenant has verified; otherwise 403 `domain-not-verified`, whether or not the
  account exists. Invite instead. A tenant governs only accounts it controls (verified domain, or created by the
  tenant): this limits MFA reset, session listing and sign-out, and what SCIM changes, signs out or erases.
- **Temporary-password invitations** outside operator calls need a verified domain.
- **Unverified email identifies nobody:** accepting an invitation, adding a member by email, listing invitations in a
  person's export and SCIM account linking require a verified email.
- **Access tokens only:** maturad and the three SDKs refuse ID, refresh, logout and DPoP tokens (an ID token sent as a
  bearer token now answers 401). The conformance kit sends an ID token and expects refusal.
- **Agent and delegated tokens are bound to their tenant** (403 `token-tenant-mismatch` elsewhere) and are refused on
  personal endpoints: changing `/v1/me`, reading sessions, second factors and exports, creating a tenant, accepting an
  invitation and leaving a tenant. Tenant lists show an agent its own tenant only.
- **Rate limits** per replica: public lookups 10 a second (burst 40), wrong app, SCIM or internal credentials 1 (30),
  each app 500 (1000), each SCIM token 50 (200), each signed-in principal 50 (200). Refusals answer 429 with
  `Retry-After`. Change them with `MATURA_RATE_LIMIT_*`. Behind a proxy set `MATURA_TRUSTED_PROXIES`.
- **Idempotency:** responses holding a one-time secret are no longer stored; a retry answers 409
  `idempotency-not-replayable`. Invitation create, resend and bulk are among them. Keys are scoped by user, actor and
  token tenant.
- **Metric labels:** `route` is the router's pattern or `unmatched`, never the request path, and unknown methods are
  `other`. Update dashboards and rules that matched paths.
- A webhook endpoint that can no longer catch up is now `failed` (migrations 0033 and 0034): its next event was
  pruned from the 30-day change feed, or nothing could be delivered to it for 30 days. Nothing is sent to it until an
  operator resumes it (`PATCH`) or, skipping what it missed, calls
  `POST /admin/v1/apps/{app}/webhooks/{id}:restart`. New alert `MaturaWebhooksFailed`, metric `matura_webhooks_failed`;
  `install-webhooks` fails for it. Endpoints already past the horizon become `failed` after the upgrade.
- Only a tenant's owners change its `support_access`; operators no longer can.
- Only a tenant's owners create, change (`sso_only`) and delete its SSO connection; admins can still read it and
  manage domains. After upgrading, owners of a tenant whose connection an admin made should check it.
- User import (`POST /admin/v1/users:import`, `matura import`) gives no new owner to a tenant that has an active
  owner; the person is reported under `issues` and nothing of that entry is imported. A tenant without an active owner
  can still be recovered this way (audited as `tenant.owner_recovered`). The operator's own account is added only to
  tenants it owns.
- URLs that tenants supply (audit destinations, their own transit key, SSO metadata) may reach public addresses only,
  without redirects or proxy, unless listed in `MATURA_OUTBOUND_ALLOW`; failures are reported as `unreachable` or the
  receiver's status.
- Bring-your-own-key is marked preview, refuses a tenant-set `endpoint`, and pins cloud key hosts.
- Readiness and drain: after `SIGTERM` readiness fails first and maturad keeps serving for `MATURA_SHUTDOWN_DELAY`
  (5 s outside development). A metrics listener that cannot open stops maturad.
- Role renames now give every grant of the role a new version and emit `matura.grant.updated` (with
  `previous_role`); a late rename no longer moves newer grants. A rename that cannot get its locks answers 409.
- **SDKs:** TypeScript and Python gain `poll`; Python keeps the last good signing keys through a JWKS outage and
  refetches at most every `jwks_refetch_min_seconds`; TypeScript times out the JWKS fetch (`jwksTimeoutSeconds`);
  revocation stays per process and fail-open, bounded by the access-token lifetime (5 minutes in the shipped realm).
- **An app data export without rows is JSON, not a zip:** `{"format", "empty": true, "detail", "manifest"}`. Exports that
  are refused for the map or fail are in the organisation's audit log as `app.data.export_refused`.
- `matura data export` takes `--sample-org`, and exits with 3 and keeps nothing when no row showed that the login reads
  the tables.
- **Matura's Keycloak image checks its settings at start** and may refuse one it started with before: see
  [the upgrade guide](docs/guide/upgrade.md#the-keycloak-image-checks-its-settings-no-migration) first.

- **Performance on large installations.** A person's export of their data, adding someone by address, sign-in through an
  organisation's identity provider, deleting or renaming a role, access reviews, SCIM lists and a member's access page
  look up what they show instead of reading whole tables. The hourly audit retention reads what it deletes, not the
  whole log.
- **Portal pages ask for what they show**: members, invitations, an app's roles and the access review load 50 rows at a
  time (**Load more**) and are searched on the server. **Members** on the overview counts deactivated members too, as the
  plan does.
- **Portal: changing a role asks first**, and support access has a **Save support access** button.
- **API:** the lists of members, grants and invitations take filters and `count=true`, an organisation's apps carry
  `roles_granted`, and `POST …/role-collections/{id}/assignments:bulk` gives a collection to many members or to all.
- **Reads of the whole installation go in pages.** A full sync of permissions to OpenFGA, the key status and a rewrap
  take the same small amount of memory however large the installation is. Exporting, streaming and verifying an audit log
  read each page of it once. Exporting and erasing a person, and a first sign-in with Google or GitHub, find invitations
  by index.
- **Permissions of deleted organisations:** deleting one no longer reads the whole OpenFGA store. What its apps wrote
  there goes with one pass for all organisations deleted since the last, at most once an hour; maturad refuses apps'
  permission questions about them from the start, as before.
- While OpenFGA is slow to take one app's authorization model, the permission checks of other apps go on, and those of the
  app end at their own deadline.
- **A page of an app's change feed may be short, or empty, before the feed's end**, with `has_more: true`: one page looks
  at 50,000 events of all apps at most. The SDKs read on by themselves; a client of your own must go by `has_more` and
  not by the number of items.
- **Metrics:** queue sizes are read at most every 15 s; `matura_database_up` says whether the database answers, and the
  new `matura_metrics_query_ok` whether the queue sizes could be read (alert `MaturaQueueMetricsMissing`).
- The operator's search for organisations and people takes `%` and `_` as they are, not as wildcards.
- A batch of usage events that crosses the 80% and 100% thresholds of several meters announces them by meter name and
  time, not in the order of the batch, and two batches at once no longer end in a 500 for one of them.
- **Data maps: more findings refuse a run before it writes.** A `keep` rule on a table that points, by a foreign
  key, at rows a deletion removes stops the deletion's plan (`keep-blocks-parent`, or `cascade` when the key sets null or
  a default); a key without an action into a table erased by deleting, from rows the erasure does not delete first,
  stops the erasure's plan (`erase-blocked`). A foreign key that cascades, or sets null or a default, into one partition
  of a table (`cascade`), and a table that inherits from a mapped one under another rule (`parts-differ`), stop both. Run `matura data delete --dry-run` for maps with `keep`
  ([guide](docs/guide/data-map.md#7-findings)).
- **The test of a registered database login** also looks at the tables the map lists as `shared` and at Matura's
  contract tables: a check or export login that can write there, and any login that owns them or can insert or truncate
  there, is refused at its next test or job.
- A deletion by Matura or the agent that goes on over several turns counts large tables in full only in its first and
  last turn.

### Security

- One organisation can have only so many invitation messages sent in a day, and organisations take turns in the mail
  queue, so a long queue of one does not hold up the others' messages.
- The images are built with Go 1.27.5 (fixes in `net/http`, its HTTP/2 code and `encoding/json`) and on Keycloak
  26.8.3.
- **Deleting an organisation's data: the review of Matura's own deletion and the agent** (ADR 0012 §22). Who deletes
  is recorded when the deletion begins (`binding.data_delete_by`, migration 0103), so a manifest that changes
  `delete.by` cannot move a deletion under way to another runner. The agent, and `Plan.RemoveFiles`, refuse a `files`
  column that is not unique: a row of one organisation could otherwise name another's folder
  (`column-not-unique`; **add a unique index** to such a column). Matura's turns and the agent refuse a database
  address that leads through a connection pooler (`pooler`). An operator's word for a service Matura deletes itself
  needs the override and a reason while Matura's latest turn did not find the data gone. The line of a held deletion
  shows table and constraint names to operators only. A database too slow for a turn is held with a line that says
  so, and tried again after an hour or more.

- The data lifecycle and the isolation levels were reviewed before release
  ([review](docs/review/2026-12-02-data-lifecycle-review.md), [ADR 0012](docs/adr/0012-app-data-map.md) §18). Fixed
  before any release: a kit run that any `evidence:write` token could post for any app, with its own date and hash, set
  the level customers see; "Database-enforced" and a passing isolation check could rest on one table of many, or on
  none, and on the check login's policies rather than the app's; a deletion's hold could be lifted by removing the
  check login or the map, and a zero was believed by a map nobody approved and by a login proven once for every table
  and for ever; a login that failed its test was used; a reported leak did not lower the level; an app could reset the
  hold's back-off; overriding a hold and the login's connection test were open to a broad token scope; a large
  database was scanned in full every hour within a fixed minute; the password fingerprint of a check login went to the
  audit log; identifiers could hold invisible format characters.
- **`GET /v1/apps` answers by who asks.** Operators get every app with its whole manifest. Anyone else gets the apps
  that organisations they are an active member of have enabled or turned off, with the public part of the manifest
  (names, roles, permissions, launch, `owner_role`, `default_role`, `tenancy.workspace_scoped`, `integration.profile`)
  and an empty `client_id`; an agent's token gets those of its organisation. Owners and admins also get the names of
  the other apps, to enable them. `GET /v1/apps/{app}/roles` answers 404 for apps no organisation of the caller's has
  or had, and the portal's Roles page lists only those the organisation has or had.
- **A sign-up link gives no full access through "everyone who joins" collections.** One that holds an app's owner role
  or a role with every permission is left out of such a join and audited; while a link works, such a collection cannot
  be made or changed to be given to everyone who joins, and while there is one no link can be made (422). The same
  holds for the default roles of a link with `grant_defaults`. Other ways of joining give them as before.
- **An organisation's revocation of a member's tokens covers all its routes:** `/v1/tenants/{tid}…` and `/v1/portal/{org}` refuse the member's
  older tokens whichever organisation they name (401 `token-revoked`). `/v1/me` and other organisations take them.
- **Apps get profile changes of members only.** `matura.user.*` events and a snapshot's `users` leave out people who
  left the organisation; `matura.user.deleted` still reaches the apps of organisations they left. When someone comes
  back, `matura.user.updated` follows `matura.membership.added` with their profile as it is.
- The audit event `app.data_login.tested` no longer carries the password's fingerprint. Events already stored keep it.
- Erasure left a person's SCIM records (userName, externalId, addresses, names, enterprise attributes) and group
  memberships behind, and the audit log still showed their userName and externalId. Both are removed, also for people
  erased before this release (migration 0099).
- maturad accepted access tokens of any lifetime although apps forget a revocation after 15 minutes, and a Keycloak
  clock slightly ahead of the database's could let a token issued just before a revocation survive it. Long tokens are
  refused and 5 seconds of difference are allowed for.
- A tenant's admins could read Keycloak's error messages in `keycloak-error` answers.
- maturad sent invitation links and temporary passwords without TLS to a mail server that offered no STARTTLS, which
  an attacker on the network could bring about. It now requires TLS outside development.
- Operator automation needed a person's password and authenticator key in a script; operator tokens replace that with
  scoped, expiring credentials.
- **Admins were app admins without a trace.** Every admin of an organisation held each app's owner role implicitly,
  with no grant and nothing in the audit log, and every new member got each app's default role. Now only owners hold
  the owner role implicitly; an admin's access to an app is a grant, recorded like anyone else's.
- **Disconnecting Google or GitHub** needs a sign-in from the last five minutes, with the second factor when the
  account has one, and is refused when it is the account's last way in (409 `last-sign-in-method`). Connecting asks
  for the same fresh sign-in. Every change, also one made on Keycloak's own account page, is audited
  (`account.identity.linked`, `.unlinked`) and mailed to the person.
- **An organisation's own portal** gets tokens only for that organisation's active members (anyone else gets none,
  not even an ID token), with the portal client as audience and no app roles; they work on the two read-only routes
  of the Portal API and are refused everywhere else. CORS answers on `/v1/portal/` only, for registered origins,
  never with credentials. Return addresses are exact, without wildcards.
- **A clicked choice counted as the person's own words.** A choice in the assistant's question is written by the
  model; clicking it sent its text as an ordinary message, which counted as the person naming the target of a
  proposal in a turn that had read organisation-written text. Injected text could thus get past that check with one
  click (the card's warning and confirmation still held). maturad now records whether a message was typed or a
  choice, recognising choices from those it stored with the question, and only typed text counts (migration 0090).
- **The assistant after it has read the organisation's data** offers portal pages without values, proposes changes
  that can give more access only for a target the person named, takes only whole words, addresses, ids and
  distinctive names as naming one, never the label of its own question, needs a request to change a setting rather
  than a question about it, and has its cards confirmed one by one
  ([assistant guide](docs/guide/assistant.md#what-the-assistant-will-not-do-after-reading-your-data)).
- The assistant makes no card for a record that does not exist in the organisation or cannot be looked up.
- SCIM answers no longer pass on what Keycloak said; it goes to the operator's log.
- Erasing a person whose Keycloak account could not be deleted at that moment left the account there for good: the
  deletion is now queued and retried until it succeeds (migration 0068), also for accounts maturad made and could not
  use.
- Google and GitHub sign-in never link to an existing account whose address was never confirmed (a pre-registered
  account could have been taken over), never trust an address from GitHub, refuse addresses of organisations that
  require single sign-on, and create accounts only where the realm takes them, or for an invitation or sign-up link.
- The assistant acts only through Matura's API with the signed-in person's own token, changes nothing without their
  confirmation on a card maturad writes, never sends a one-time value or secret to the model, and its conversations
  are sealed and private to their owner.
- A tenant owner whose verified domain held an installation operator's address could take that account over.
- Single sign-on linked an existing account whose address was never verified, leaving its password in place.
- A member removed from a tenant came back at their next SSO sign-in although a SCIM directory no longer assigned them.
- Any signed-in account could grow the installation audit chain without limit by being refused.
- Passwords of tenants' database roles were sent in clear text and could reach server logs.
- A request could wait on a database lock without limit, and tenant key calls answered 501 and then did the work.
- An admin could lower an owner's role through an access review, undo SSO only by removing the verified domain, or lock
  owners out with the IP allow-list. Only owners can now.
- With the realm's second-factor setup disabled or misnamed, a password alone counted as two factors.
- A client's service account holding the operator role no longer has operator access by default, and `maturad` can
  require proof of a second factor on every operator request.
- An admin could reactivate, demote or remove a deactivated owner; only owners can now.
- A tenant admin could sign in as an owner, past the owner's second factor, by connecting an identity provider they
  controlled.
- A tenant could send the installation's cloud identity to its own host through bring-your-own-key.
- Agent and delegated tokens worked on other tenants and on the person's own account.
- A self-made tenant could add any account as a member and then control its sessions and second factors.
- Operators could grant themselves support access, directly or by making themselves owner through user import.
- The idempotency store kept one-time secrets in clear text; the email outbox kept invitation links and temporary
  passwords. `idempotency_key` and `webhook_endpoint` now have row-level security.
- Audit destinations allowed blind requests into the network, with error text as an oracle.
- Temporary passwords could be created for addresses the tenant did not control.
- Chart secrets changed on every upgrade; every replica held the database owner's credential; Keycloak and OpenFGA
  pods are hardened (read-only root filesystem, disruption budgets, spread); images are pinned by digest.
- The Helm chart's ingress published `/internal/v1`, Keycloak's API into maturad, protected by its bearer token
  alone. It now has a listener and Service of its own that no ingress reaches, opened to Keycloak only.
- Requests to random paths grew metrics memory without bound; public and credential routes had no rate limit.
- An app data export now needs the approved data map, as deletion does, and is refused when Matura cannot show that the
  export login reads the organisation's rows.
- Matura's Keycloak image starts only with an internal token of 32 characters or more, and imports a realm only with a
  `MATURA_PUBLIC_URL` that is `https://` and a host, and with TLS for mail. The realm file asks for STARTTLS unless
  `MATURA_KEYCLOAK_SMTP_STARTTLS` says otherwise. Plain http and mail without TLS stay possible in development.
- No client of the shipped realm takes a password at the token endpoint, Keycloak's `admin-cli` in that realm included;
  `keycloak/update_realm.py --apply` sets the same in an existing realm.
- Errors of key services quote at most 512 bytes of the answer, on one line, and tokens from a cloud's metadata service
  are asked for without the process's HTTP proxy.

### Fixed

- Portal: agents' names instead of ids among an app's roles; apps by name and logo, not by address name, on every page
  (directory sync, members, agents, invitations, usage, dashboard), in one colour everywhere; dates in the page's
  language; long names and welcome lines wrap; the focus returns to the button that opened a dialog; the reason when the
  sign-in service cannot be reached.
- API: the detail of a 409 `conflict` no longer starts with `conflict: ` or names a database constraint where a person
  can cause it. Compare the problem type, not the detail. A name of only spaces is refused (422).
- The bare address of an installation leads to the portal instead of "404 page not found".
- A new organisation is no longer counted as one whose audit log fails to verify until its first check
  (`tenant-audit-chain` in the readiness report, and the trust page).
- An address with a null character is refused (400) instead of failing (500), and a JSON body of the wrong kind is
  explained without Go's type names.
- Sign-up and password pages say what to do ("Choose a password", its length before you type, "No email yet?") in
  English and Japanese. Take the new Keycloak image for it.
- Saving a security policy as it was writes no audit event. The portal asks before it deactivates an agent.

- **An audit log with a number spelled `1000000.0` or `1e6` in its data verifies**: the labels of a database server could hold
  one, and the check then reported the event as changed. Events recorded before keep their hash and are still reported.
- **Sign-ins go on while maturad is restarted or replaced:** Keycloak's extension asks once more when the connection to
  maturad failed, and Matura's Keycloak image remembers host names for one second instead of 30, so that a new maturad
  container is found at once. Take the new Keycloak image for it.
- **maturad picks up a new signing key of the realm at once**, for every request that arrives with it. Requests that
  need a new key share one fetch, at most one a second; before, there was one in five minutes. The same holds when
  maturad starts before Keycloak answers.
- The first sign-in with a temporary password to an organisation whose plan is full is refused in words (`plan_limit`)
  instead of failing; the invitation waits until there is room.
- **README:** the Kubernetes command names `trustedProxies`, tags the images by commit and needs no mail login; the quick
  start says who to sign in as.
- `make test` stops with a message when it has no PostgreSQL to test against. The Compose health checks ask PostgreSQL
  over TCP, maturad starts again if it fails there, and the data agent's example waits for a database that answers.
- Portal: invitation dialogs say whether this installation sends email (`mail` in `/portal/config.json`); an
  organisation's audit log leaves its own address out of each target; the operator's pages say organisation throughout,
  offer no support request where the organisation allows none, and no longer show Suspend as the main action. On a phone,
  sign-up links and a manifest's changes are readable. Update from manifest can start from the stored manifest.
- Backups: one that fails or is killed no longer fills the volume, the chart prunes before each backup too, and what a
  killed restore test left does not fail the next.
- Portal: a page whose requests found out together that a sign-in was needed could start several, and the first to come
  back was refused with "state mismatch". One leaves for all.
- **SDKs:** a Go `Client` written as a literal has the 10-second limit. The TypeScript client refuses `.` and `..` as a
  tenant, app or service. Python answers 401, not 500, to a token whose `alg` does not fit its key.
- SCIM: a `remove` of `members` (or another list) whose value is one object removes that one, as a list of one does. Only
  a `remove` that names nobody empties the list.
- **Changes made at the same time do not end each other.** Changes that write both an organisation's audit log and the
  installation's (agents, SCIM users, manifests) lock them in one order, as do an owner invitation sent again and its
  acceptance. If the database still ends a change because of another one, the answer is 503 `busy` with
  `Retry-After: 1`, not 500.
- **Two requests to connect single sign-on at once** leave one working connection: the second answers 409. An identity
  provider left at Keycloak by a request that did not finish does not stop the next one.
- **`Idempotency-Key`:** after a 408, 425 or 429, or a refusal with `Retry-After`, the retry runs, where it got the
  stored refusal for 24 hours. A response over 1 MiB is not kept for replays; its retry answers 409
  `idempotency-not-replayable`.
- **Sign-up links take everyone they are for.** A link takes as many people an hour as it has uses (at least 30; before,
  30 for every link), a person's repeated calls count against that person only, and `GET …/signup-links` returns
  `joins_per_hour`.
- **Request bodies:** one over the limit answers 413 `too-large` with the limit, not 400; data after the JSON value is
  400; the user import takes 8 MiB.
- A failed domain check says "no such name", "timed out" or "the resolver did not answer"; the resolver's own words are
  in maturad's log.
- SCIM answers 503 with `Retry-After`, not 500, when a request runs out of time.
- `/trust` and the Portal API's preflights answer from what they last read while one request reads the database again,
  and count against `MATURA_RATE_LIMIT_PUBLIC`.
- **A suspension takes effect while other work is slow.** An organisation's own login is closed, and opened again, beside
  the provisioner's other work: another organisation's storage being made or dropped, or a long deletion, no longer
  delays it. The metric `matura_role_change_oldest_seconds` and the alert `MaturaSuspensionNotApplied` show one that has
  not taken effect. When one kind of the provisioner's work fails, the other kinds still have their turn in that round.
- A failed check of an organisation's verified domain says why in general words (no such name, timed out, the resolver
  did not answer); the resolver's own message is in the log.
- Invitation emails name the product set in `MATURA_PRODUCT_NAME`, as the trust page does.
- **Mail outlives an outage of the mail server.** While the server cannot be reached or refuses maturad itself, messages
  wait with their text and use up no attempt, for up to 72 hours (`MATURA_MAIL_GIVE_UP`). A message refused for good
  is given up at once.
- **No message is sent twice** after a lost connection, a database outage or a restart in the middle of a delivery: one
  the mail server may have taken is given up instead. An invitation sent again or withdrawn while its mail waits goes
  out once, with the link that works, or not at all.
- `MATURA_SMTP_FROM` may hold a display name (`Acme ID <no-reply@acme.com>`), maturad gives the mail server the public
  URL's host in `EHLO` (or `MATURA_SMTP_HELO`), and its messages say `Auto-Submitted: auto-generated`.
- The assistant's tools follow Anthropic's rules for strict schemas, and at most 20 of them are sent as strict, the
  limit of Claude 5.5 and earlier. **Test connection** sends the tools of the configured level, so a server that
  refuses them fails the test.
- The assistant is told when a documentation section it reads has more parts, and searches the documentation in English
  whatever language the person writes. A message with the same words as the one before is handed back when the
  connection dropped before it arrived.
- The assistant sends a model request that failed at once, before anything was shown, a second time. A tool call the model
  wrote wrongly goes back to it to correct. Neither that, nor an answer that ran out of time, nor a 429 of the provider
  makes the assistant unavailable to everyone for a minute; the provider's `Retry-After` is kept to. The tokens of a
  request that broke off are counted, by estimate.
- With Anthropic, the assistant's input tokens include those read from and written to the prompt cache, so plan
  limits and the daily budget count the same thing for every provider. Recorded use rises accordingly.
- `DELETE /v1/tenants/{tid}/grants/{id}` refuses a grant a directory group's mapping made (409), as revoking several
  does. A role cannot be granted to a member while they are being removed. Ending one's own session can be asked again
  when storing its revocation failed.
- **`TestInvitationsPaged` failed now and then** because it compared the invitations' `created_at` as strings, and
  times are written with trailing zeros left off (`…05.123Z` is earlier than `…05.1231Z` but sorts after it). The list
  itself was already in a fixed order (created time, then id, newest first, in the query and in the cursor); the test now
  compares times and ids, and a test shows the old comparison was wrong.
- Issuing a token no longer locks the person's row, and runs fewer transactions, when their profile has not changed.
  The Keycloak extension sweeps its answer cache at most once a second instead of on every call once it is large.
- A change of the internal token no longer costs a sign-in outage: `MATURA_INTERNAL_TOKEN_PREVIOUS` (chart
  `secrets.internalTokenPrevious`) lists tokens still accepted beside the current one
  ([steps](docs/guide/key-rotation.md#the-internal-token); not tried on a cluster).
- Long calls (user import, `keys:rewrap`, SCIM Bulk, large downloads) were cut off by the 30 s write timeout and
  their result lost; they have 10 minutes.
- A SCIM bulk operation failed with 409 when a display name contained `bulkId:x`: references are resolved only in the
  path, a PATCH path's filter (`members[value eq "bulkId:x"]`), and data strings that are exactly `bulkId:<id>` under
  `value` or `$ref`, or a plain-string `manager`.
- SCIM changed the Keycloak account before saving in the database, so a failed save left the two apart; the save is
  tried first and Keycloak is put back if it fails anyway.
- `meta.location` of SCIM schemas and resource types pointed at routes that did not exist
  (`/Schemas/{id}`, `/ResourceTypes/{id}`).
- One tenant or access review that failed held up every later step of the purger's round, for ever.
- A deleted tenant's verified domain stayed taken for ever, and its identity provider stayed in Keycloak.
- Signing in on the agent consent page failed with "Invalid parameter: redirect_uri": `matura-console` lacked the
  page's address. New realms have it; the realm update adds it.
- Someone who removed their authenticator but kept recovery codes was made to set an authenticator up again at the
  next sign-in.

- The readiness report and the public trust page no longer recompute every audit chain inside one request; audit reads
  no longer load every erased user.
- Revocation checks no longer queue behind one database read; the list of recently seen users is bounded.
- Cloud key services can use IRSA, EKS Pod Identity, AKS Workload Identity, and for OpenBao or Vault a token file or
  Kubernetes auth ([how](docs/guide/key-rotation.md#how-maturad-logs-in-to-a-key-service)); calls are retried. Not run
  against a live cloud.
- The chart gains image pull secrets, a registry mirror, zone spread, more Keycloak and OpenFGA settings, and optional
  network policy limits on who connects and where maturad and Keycloak connect.
- The Python SDK escapes path segments.
- Releases attach the `matura` and `matura-conformance` binaries and publish the `matura-cli` image. CI adds
  vulnerability, image, licence, secret and static analysis checks, live Keycloak tests and a weekly run.
- Documentation no longer says that a snapshot repairs deletions, that a webhook secret can be rotated or that the
  three SDKs are equal.

- The Compose stack no longer makes a demo client `agentcanvas` of its own. Registering an app of that name left it
  unmanaged: Matura set neither its redirect URIs nor its token settings. On a stack that has it, delete the client in
  Keycloak (realm `matura`, **Clients**), then open the app in the portal and use **Update from manifest** with the
  same manifest.
- `membership.removed` events carried the time of the membership's last change before the removal as `updated_at`.
- An account whose email address another account already holds (usually a sign-in account deleted in Keycloak and made
  again) was refused with `conflict: app_user_email`. The answer is now 409 `email-in-use` and says what to do; the log
  names the account that holds the address (`holder`).
- Re-applying a manifest with `conformance` or `authorization` reported a change.
- A failed audit export no longer returns a complete-looking file.
- A restored suspended tenant keeps its suspension reason.
- After a database restore, every database role could run `matura_audit_purge`, which deletes audit history: dumps
  leave privileges out. `maturad migrate` (and start-up migration) now revokes it again, also on a database restored
  earlier. `scripts/backup.sh verify` no longer asks for `MATURA_BACKUP_URL`.
- With development authentication (`MATURA_AUTH=dev`, the default Compose stack) accepting an invitation failed
  with "Something went wrong". The page now says it is in development mode and accepts as a test user.
- Refusing to sign out a member or reset their second factors no longer claims they belong to other organisations;
  the message says the organisation does not govern the account, and when it would.
- `matura check` fix texts named portal pages **Security** and **Audit**, which do not exist: they now name
  **Settings** (Security policy) and **Audit log** (Streaming destinations).
- A change-feed read that ran while old events were being pruned could skip them silently, for a reader about 30 days
  behind (an app, a webhook endpoint or the permission syncer). It now gets "cursor expired".
- The invitation page says when a plan is full instead of "Something went wrong".
- The hourly pruning of the change feed no longer stops webhook delivery while it runs, and no longer reads the whole
  feed to find what to delete.
- A new user's simultaneous first requests no longer fail with 409.
- Schema-mode sessions and migrations resolve the app's Postgres extensions.
- The Python migration helper no longer runs under the plan's timeouts.
- Shared mode: Matura's changes can be applied under row-level security. The `matura_*` contract tables no longer force
  it on their owner (apply webhooks and the feed with `purpose: migrate` credentials, and never serve requests as the
  owner); the runtime role may insert a user from a token. Run the migration helper again to repair existing tables.
- A resumed tenant gets credentials only once its database role can log in.
- Suspending a tenant now closes its database roles and refuses its credentials (tenants already suspended are closed
  on upgrade).
- Provisioning with a database admin that is not a superuser (managed Postgres) failed on retries and for a second
  shared tenant.
- Database-mode tenants on Postgres 15 could not create tables. Roles provisioned there earlier need
  `ALTER ROLE … INHERIT`.
- Turning tenant keys off no longer makes secrets, export bundles and data keys sealed under them unreadable.
- One unreadable audit destination stopped audit streaming for every tenant.
- A webhook endpoint past the change-feed horizon stayed `active`, delivered nothing and only wrote a log line. A
  failing endpoint showed `active` again after a round with only other apps' events. After 30 idle days, new webhook
  endpoints and snapshots started at an expired cursor.
- Billing export could skip usage for good, and one refused record blocked all export. Refused records are now dead
  letters with replay (`/admin/v1/billing/dead-letters`, `matura_billing_dead_letters`).
- A slow tenant key server could exhaust the database pool; slow webhook and audit receivers delayed everyone.
- Email delivery could hang for ever; mail accepted while stopping was sent twice; error text that Postgres refused
  blocked mail, placement and billing queues.
- Tenant export built the whole bundle before checking the size cap and retried for ever.
- Database placement: tenants with long, similar slugs shared one database; shared-mode provisioning of a new tenant
  broke earlier tenants' credentials.
- Background leaders stop when they lose their lock; `MATURA_WORKER_DATABASE_URL` gives them a direct connection.
- Handler panics answer 500; each request writes one log line with a request id.
- Expired tenant keys are dropped from memory, and crypto-shredding on one replica takes effect on others for data
  keys and exports. Documents now say what crypto-shredding covers: only bring-your-own-key reaches backups.
- The Go SDK did not apply revocations from the change feed. Python webhook verification answered 500, not 401, to
  malformed signatures. SDK packages ship their build, types and licence.
- Role renames now reach SCIM group mappings, open invitations and OpenFGA.
- Backups include the OpenFGA database.
- Portal: pages for non-admins no longer load for ever; domain checks, confirmations, one-time secret dialogs, 401
  and 429 handling and keyboard access to audit details.
- maturad's connection pool now has room beside the background leaders. Each leader holds a connection for as long
  as it leads, and pgx's default of max(4, CPUs) left none for requests on a small machine: sign-in hung on the MFA
  policy call. The pool gets nine more connections unless the URL sets `pool_max_conns`.
- An app data export asks the app's database for a row's size first and never loads a row larger than what is left of the
  size cap.
- `POST …/data-export` and `POST …/bindings/{service}/credentials` accept an empty chunked body.
- The OpenAPI document gives `:approve` of a data map, `:vouch`, `:report` and `:erased` paths of their own, lists `export`
  as a login's purpose, and says what Matura does with the delete login.
- The OpenAPI document declares what the server sends: a `default` problem and each error status of an operation, the scope
  an operator token needs (`x-matura-operator-scope`), `Idempotency-Key` on every POST that honours it and on nothing else,
  the members of `data-held` and other problems, request bodies that take no other fields, and members it left out
  (`auth.resources` and `conformance` of a manifest, a plan's `services`, most sections of an organisation's export). A
  change of a workspace takes `active` or `archived`, one of a member `active` or `deactivated`. The server is unchanged.
- **Sign-in events reach the audit log after an outage of maturad.** Keycloak's listener keeps them for ten minutes and
  sends them again, in batches, with sign-ins and sign-outs ahead of failed sign-ins. What is lost all the same is
  recorded as `signin.events_lost` in the installation log and counted in `matura_signin_events_lost_total`.
- **Keycloak's log says why sign-ins fail** when the Matura extension cannot ask maturad (once a minute, at `ERROR`), and
  maturad warns at start when it runs without `MATURA_INTERNAL_TOKEN` outside development.
- Sealing and opening secrets no longer waits for new credentials of the key service while those held are still valid.
- Deletions and erasures by a data map work on partitioned tables, and tables others inherit from, that have no key.
- **Portal: what a change reports is over an open dialog**, where it can be read, dismissed and announced by a screen
  reader. A refusal to delete an agent, remove a domain or disconnect the identity provider is told in the dialog that
  asked.
- Portal: a secret shown once is left by its button only: Escape does not close it, and there is no Close button.
- Portal: a click outside no longer closes a dialog in which something was typed or chosen. Escape and Cancel do.
- Portal: when someone else changes the security policy, the form keeps what was typed and says so; what was left alone
  follows the stored policy, and **Load their version** starts from it.
- Portal: why someone cannot be removed, or an organisation renamed, is told in the dialog that asked.
- Portal: a refused **Confirm anyway** on the Deletions page says why, and a new sign-up link starts from an empty dialog.
- Portal: when the identity provider cannot be reached while a token is renewed, the page and what was typed stay and the
  portal tries again. A sign-out that did not reach it says so, with **Try again**.
- Portal: **Create an organisation** has an **Address name** of its own, suggested from the name, and says there when it
  is taken or reserved.
- Portal: **Sign-in methods** shows passkeys and an organisation's single sign-on also where no social provider is on.
- Portal: a join that was refused offers **Try again** and **Your organisations**; a sign-up link asks before joining
  unless a way in was chosen for that same link.
- Portal: switching organisation from a collection opens the other's collections, and from a page one may not open there
  its Overview.
- The invitation page tells an unconfirmed address and a deactivated account from a wrong account. It and the agents'
  consent page announce what changes to screen readers.
- Development sign-in starts as the README's user and offers the test users used before in this browser.

### Added

- Portal: archive and restore workspaces, a search above long app lists, and role collections, workspaces and agents in
  the search box (Ctrl K).

- **Japanese (preview).** `MATURA_LANGUAGES=en,ja` (chart: `maturad.languages`; one server: `init --languages en,ja`) shows the
  sign-in pages, the invitation page, the portal's frame and people's own pages in Japanese to browsers that ask for it; a
  person chooses on **My account**. The admin's pages and mails are still English. The realm needs the languages too: the
  chart and both Compose set-ups give them to it, elsewhere run `keycloak/update_realm.py --languages en,ja --apply` once
  ([guide](docs/guide/portal.md#languages)).
- **Set-up steps for single sign-on.** **Single sign-on** shows what to do at the identity provider, with the
  organisation's own values before anything is connected, and a message to copy for the IT administrator.
  `GET /v1/tenants/{tid}/sso/setup` (preview) has the values ([guide](docs/guide/sso.md#what-your-it-administrator-needs)).
- **SAML metadata from a file.** Where Keycloak cannot fetch the identity provider's metadata, an owner uploads the file under
  **Single sign-on**, or sends it as `metadata_xml` (`POST` and `PUT /v1/tenants/{tid}/sso`). The page shows the upload's date
  and when the signing certificate expires; `…/sso:refresh` answers 409 `metadata-uploaded` for such a connection
  ([guide](docs/guide/sso.md#saml-20-adfs-ping-onelogin-jumpcloud)).
- **Members can connect AI assistants to apps.** A program that nobody registered, known by the `https://` address of the
  document that describes it (an MCP client ID metadata document), sends a person to sign in; a page there asks what it may
  do for them, in which organisation and for how long, and its token holds that and no more. Off until an operator names the
  hosts such programs may come from (`MATURA_MCP_CLIENT_HOSTS`, chart: `maturad.mcpClientHosts`) and an organisation's owner
  turns it on. The SDKs' `actor.kind` can be `client` ([guide](docs/guide/mcp-clients.md)).
- **API keys for scripts.** A person makes a key for one app under **My account**, an owner or admin one for a service
  account under **Agents**: with permissions they choose, never more than its holder has at that moment, for 90 days or up
  to 365. An organisation may forbid keys or shorten their life. The three SDKs verify them (`ApiKeys`, `apiKeys`,
  `NewAPIKeys`), and routes of the sign-in kits that take bearer tokens take keys too once `MATURA_URL` and
  `MATURA_APP_SECRET` are set ([guide](docs/guide/api-keys.md)).
- **Matura on one small server.** `scripts/matura-compose` runs a production Compose file with TLS and passwords of its own:
  `init`, `up`, `status`, `backup`, `restore`, `upgrade` and `rollback` ([guide](docs/guide/single-server.md)). `adopt` moves a
  development stack with its data there, and back ([guide](docs/guide/single-server.md#move-a-development-stack-here)).
- **`maturad keys rewrap` and `maturad keys status`** rotate the key-encryption key without an operator token
  ([guide](docs/guide/key-rotation.md#local-key-encryption-key)).
- **Apps write their own actions into the organisation's audit log**: `POST /v1/apps/{app}/tenants/{tid}/audit`, and in the
  SDKs `AuditQueue` (Python, Go) and `auditQueue` (TypeScript), which send events beside the request. They are recorded as
  `app.event.<app>.<name>`, with the agent or person the app names as actor
  ([agents guide](docs/guide/agents.md#6-human-oversight-and-your-apps-own-actions)).
- **What an agent did:** **Activity** on the portal's **Agents** page shows what an agent did and for whom, what was refused,
  who allowed it to act for them and what people decided about it, with a CSV of what is shown; **Last token** says when it
  last got one. Tokens refused to an agent are audited as `agent.token_refused`. New: `GET …/agents/{id}/oversight`, and
  `outcome=refused` for the audit log ([agents guide](docs/guide/agents.md#what-an-agent-did)). Migration 0119 adds two
  columns and an index.
- **An agent may prepare, and a person approves.** An app asks one person before an agent acts, they answer under **My
  account**, and the app goes on once; the answer is in the organisation's audit log. SDKs: `request_approval` and
  `approved` ([agents guide](docs/guide/agents.md#6-human-oversight-and-your-apps-own-actions)). Migration 0118 adds a
  table and breaks nothing.
- **Sign-in kits: a step-up route tells a program what its token lacks**, with the `WWW-Authenticate` challenge of RFC 9470
  beside the same 401 and body.
- **Where an installation runs**: `MATURA_REGION` (chart: `maturad.region`; `matura-compose init --region`) names the place on
  the trust page, in `/trust.json` and in the policy templates. One installation is one region; the setting is a label. What
  works while maturad is away is in the [sizing guide](docs/guide/sizing.md#when-maturad-or-its-database-is-away).
- **`matura audit verify` and `matura audit head`** check a copy of the audit log without asking the server: exports or what
  an audit sink stored, against heads or an older copy kept elsewhere
  ([operators' guide](docs/user-guide/operators.md#how-to-show-the-audit-log-was-not-rewritten)).
- **Usage of earlier months.** Settings → **Plan and usage** → **Earlier months** shows an organisation's admins what each
  app's meters counted by month; `GET /v1/tenants/{tid}/usage` answers it ([guide](docs/guide/billing.md#see-what-was-used)).
- **Delegation from the manifest**: with `"auth": {"delegation": "organisation_agents"}` an organisation's AI agents that
  hold a role in the app can exchange a person's token for the app for one in that person's name, with no audience mapper
  made in Keycloak. The `aud` of such an app's tokens is an array when agents are named, 20 at most; for every other app
  nothing changes. Needs this release's Keycloak image; mappers made by hand keep working
  ([guide](docs/guide/agents.md#3-acting-for-a-person-delegation-rfc-8693)).
- **`make quickstart`** starts Matura on your own computer with real sign-in, an operator, an organisation with an owner
  and a member, and the sample app `examples/fastapi` ([try it](docs/user-guide/getting-started.md#the-quick-start)). It
  is a Compose project of its own, `matura-quickstart`, and never touches the data of a stack started from
  `compose.yaml`. The setting behind it, `MATURA_DEV_SEED`, works in development on localhost and on an empty
  installation only.
- **[docs/integrate](docs/integrate/README.md)**: one file each for FastAPI, Next.js, Express and Go, to copy into an app or
  give to a coding agent: manifest, settings, code, and the command that proves sign-in works.
- **`matura-conformance signin`** proves an app's sign-in from the outside, with twenty checks and a fix for each that fails
  ([guide](docs/guide/conformance.md#the-sign-in-kit)). The behaviour it checks is written down in
  [contract §13](docs/spec/03-app-integration-contract.md#13-the-sign-in-kit), with test vectors for any language in
  `docs/contract/signin-vectors.json`.
- **Examples to run and copy from**: Notes for FastAPI, now on the sign-in kit, and for Go, and an MCP server with an agent
  that calls it ([examples](examples/README.md)).
- **Python SDK: `matura.signin`** signs people in to a FastAPI app: `signin.install(app)` adds the routes, `signin.require()`
  gives a route its session, with a permission, a second factor or a bearer token ([README](sdk/python/README.md#sign-people-in)).
- **Examples for Next.js and Express**: Notes on the TypeScript sign-in kit; the Next.js one also uses the React components
  ([Next.js](examples/nextjs/README.md), [Express](examples/express/README.md)).
- **`@matura/sdk/signin`** signs people in to an Express, Next.js or other TypeScript app: it mounts the routes of contract
  §13, protects your own, and keeps the tokens out of the browser ([README](sdk/typescript/README.md)).
- **Go SDK: sign-in for net/http.** The package `…/sdk/go/maturasignin` mounts sign-in, sign-out and switching organisation,
  and protects your routes; no token reaches the browser ([README](sdk/go/README.md#sign-people-in-nethttp)).
  `Verifier.VerifyLogoutToken` checks back-channel logout tokens.
- **`@matura/react`**: React hooks and components for an app that uses one of the sign-in kits: who is signed in, what they
  may do, switching organisation, a user menu and signing out ([README](sdk/react/README.md)).
- **The sign-in kits' page for a refusal** is one a person can use, the same in all three SDKs: a heading, what happened,
  the links that may help and one back to the app, on a phone and in dark mode too. `error_page` still replaces it.
  `matura.signin` exports `Refused`, for a page of your own when Matura does not answer.
- **`MATURA_APP_SECRET`** names the app's own secret, for its calls to Matura; `MATURA_CLIENT_SECRET` stays the sign-in
  client's. `matura-migrate` and `matura data agent` read the new name first, then the earlier one.
- **`maturad operator add <email>`** makes a person an operator, with a password for the first sign-in or, with `--mail`,
  a link by email; `maturad operator remove <email>` takes the role away
  ([guide](docs/user-guide/production.md#how-to-create-the-first-operator)).
- **The audit log reads as sentences:** "Ana Ito gave Ben Okoro the role editor in Notes." The code (`grant.added`), the
  target and the data are in the opened event, and the filter offers kinds of events instead of a code to type. In the
  API, `include=names` adds the names of a page's ids, and `action` takes up to ten starts of actions. Exports, streaming
  and the hash chain are as they were.
- **An agent gets its roles as it is created:** the portal's **New agent** has a role per enabled app, and **Change roles**
  changes them later. The credentials, also after **Rotate**, come with the request that gets a token, ready to copy.
- **An agent's token request may name the app by its slug** (`matura_app=notes`) when the agent has a role in it. Client
  ids and resources go first, so a name that worked means what it meant ([guide](docs/guide/agents.md#2-the-agents-own-token)).
- **[AGENTS.md](AGENTS.md)** for coding agents (layout, tests, rules) and `llms.txt`, an index of the
  guides. The README starts maturad without Docker too, and names the supported browsers.
- **Helm chart:** `restore.reconcile.enabled` starts everything but maturad after a restore and runs `maturad reconcile`
  ([backups](docs/guide/backup.md#reconcile-after-a-restore)); `keycloak.updateStrategy`; pull policies for Keycloak and
  OpenFGA.
- **SDKs:** `RolePermissions` gives the verifier the permissions of tokens with `perms_ref`; a ready source reads
  `matura_app_role` and keeps it 60 seconds. `CheckRuntimeRole` tells whether row-level security binds the database role.
  Python: `Revocations.load_sync` and `poll_in_thread` for apps without an event loop, and `on_principal` may return
  another principal. Shared test vectors for revocations, `perms_ref` and invalid events.
- `GET /v1/apps/{app}/snapshot?tenant=…&users=…` answers the rows of up to 100 named members of a tenant, and the
  credentials of a tenant's own database role say its `connection_limit`.
- **`matura login` and `matura logout`** ([guide](docs/guide/kubernetes.md#signing-in-from-the-command-line)): an operator
  signs in from the command line, in the browser and with the second factor, through the realm's new public client
  `matura-cli` (authorisation code with PKCE). Every command uses the sign-in and renews it, `matura import` included;
  `MATURA_TOKEN` and `MATURA_DEV_USER` win over it. Only its owner can read the file that keeps it.
- **`matura app init`** writes a first manifest and the schema by which an editor checks it; **`matura app schema`** prints
  that schema, `docs/contract/manifest.schema.json` ([guide](docs/guide/designing-apps-for-matura.md#registering-the-app)).
  The manifest names the app's start page as an address that sign-out may return to (`auth.post_logout_redirect_uris`).
- **`matura token create`, `list` and `revoke`** for operator tokens: a new token goes to a file, never to the output.
- **`matura doctor [--json]`** checks the address, the clocks, the sign-in, the operator role, the second factor and the
  versions, with a fix for each problem. `GET /admin/v1/stats` has a new field `version`.
- `matura help <command>`; `matura import` works on development installations (`MATURA_DEV_USER`).
- **The operator's dashboard says what to do first**: until there is an app and an organisation, **Getting started** lists
  both and ticks off what is done; empty lists offer the same. The pages say "organisation" where they said "tenant".
- **Portal:** **Operator tokens** (make one with chosen scopes, shown once; revoke); **Edit** and **Create accounts at
  first sign-in** on an identity provider connection; several invitations at once, with a result per address; **Download
  my data** and **Delete my account** on My account; **Download this data** for each app that declares what it holds
  (owners); **Max invitations a day** in plans and an organisation's limits. The guide has a page for what is still
  [done through the API](docs/user-guide/api-tasks.md).
- `GET /admin/v1/readiness/controls/{id}/tenants` (scope `readiness:read`): every organisation's result for one control.
- `POST /admin/v1/billing/exports/{provider}:rewind`; the metric `matura_webhook_oldest_undelivered_seconds` and its
  alert `MaturaWebhookOldestUndelivered` (threshold `webhookAgeSeconds`, 1800).
- **Erasing a person inside apps by the data map** (package W11; [ADR 0012](docs/adr/0012-app-data-map.md) §23;
  [data map guide §18](docs/guide/data-map.md#18-erasing-a-person-inside-your-app)). Erasing a person
  (`DELETE /v1/me`, `DELETE /admin/v1/users/{uid}`, a directory's delete) now makes one erase run per organisation the
  person ever belonged to, for every app service whose map marks person columns: `person` on a table (`erase: delete`,
  or `erase: clear` with the columns to null; on a `shared` table only `clear`), and `people` (the columns hold Matura's
  user id, or the app's own id through a shared table of people). Every statement names the organisation and the
  person: the person's rows of another organisation, and other people's rows, are never touched; a shared row is never
  deleted. maturad erases for `delete.by: matura` (delete or owner login, approved map, one direct connection, batches,
  counts before and after, a dry run, never partial success), `matura data agent` for `agent`
  (`GET /v1/apps/{app}/data/erasures`, `POST …/data/erasures/{run}:report`), and an app that erases itself is told as
  before and may say what it erased (`POST /v1/apps/{app}/users/{uid}:erased`). A run that does not finish is held and
  tried again; operators read the runs of a person (`GET /admin/v1/users/{uid}/data-erasures`), the held ones
  (`?held=true&kind=erase`) and give their own word with a reason (`POST /admin/v1/data-runs/{id}:vouch`). Reports,
  lists, events and audit entries (`app.person_erasure_requested`, `app.person_erased`, `.held`, `.claimed`,
  `.vouched`, `.superseded`) name the person by pseudonym only. `matura data grants --purpose delete` adds `UPDATE` on
  the columns to clear and `SELECT` on the person columns. New findings stop an erasure: `people-not-unique`,
  `clear-not-null`, `clear-key`, `erase-cascade`; `person-unmarked` notes a table that refers to people without a mark.
  After review: an erase run keeps what its turns showed of what the login sees from turn to turn (`evidence` in its
  report), so a long erasure is not left `unproven`; an agent's `erased` counts only by the approved hash of the map
  as it is; a stored map this release refuses (`erase: delete` on a shared table) holds the run as `map-invalid`
  instead of failing every few minutes; an erase run that an older replica closed as failed during a rolling upgrade is
  queued again, and erase runs are never pruned; an erasure nobody has taken for a day shows in the held list; a report
  says `person-unknown` when the app's table of people held no row for the person. A person whose every organisation
  using the app is being deleted (or deleted) no longer keeps their row of the app's shared table of people: when no
  organisation's run reaches that database, or an organisation's run ends `superseded`, a run of the **shared rows
  only** (no organisation, `tenant_id` null; the agent's listing says `"shared": true`) clears the person's row of
  every `shared` entry with a `person` mark, by the approved map and the registered login, and touches no other row;
  it ends `nothing_to_erase` when Matura holds no storage of the app on that server any more (ADR 0012 §23.7).
  The manifest preview marks a change of person marks as `effect: erasure`, and the map needs approving again. Free
  text that mentions a person is not found by any map, and the guides say so.
- **Export by the data map, and `matura data rls`** (packages W10 and W12). `matura data export --tenant ID --out DIR`
  writes one organisation's rows of the mapped tables, a file per table (JSON lines) and a `manifest.json` with each
  file's rows, bytes and SHA-256, with a login of the new purpose `export` (`matura data grants --purpose export
  --from-database`: every column but the ones the table marks `secret`, which are never read; it can write nothing).
  An organisation's owner downloads the same as one zip from `POST /v1/tenants/{tid}/apps/{app}/data-export`, and an
  operator from `POST /admin/v1/tenants/{tid}/apps/{app}/data-export`; the export login is registered like the others
  at `…/data/{service}/logins/export` (a person's own sign-in; **migration 0104** only allows the new purpose). Size cap
  as the tenant export's (64 MiB); nothing is stored; each export is in the organisation's audit log
  (`app.data.exported`); answers name no server. A map with `delete.by: app` may give `app_export` (an https address):
  Matura then links to the app's own export. `matura data rls` prints the policies and `ENABLE`/`FORCE ROW LEVEL
  SECURITY` for a map's tables, by organisation column or parent chain, for the app's own migration (Matura never
  installs them); `matura data rls --check` is the isolation check
  ([guide](docs/guide/data-map.md#16-row-level-security-matura-data-rls)).
- **Conformance kit: deletion probe** (`matura-conformance --deletion`, kit version 1.2.0, off by default). The kit makes
  a fresh organisation of its own, fills it through the manifest's `create` endpoints, sends a signed
  `matura.tenant.deleting` and expects its records gone through the app's `list`, tenant B's and A's untouched, and the
  app's `:deleted` call (answered by the kit, never by a real Matura; a `report` with counts above zero fails). Checks
  it cannot make (no `webhook_path`, no way to list after the organisation is turned away, no service to confirm) are
  `skipped`, never passed. Evidence of kind `app-conformance` and the JSON report carry the new `deletion/...` ids.
  See the [conformance guide](docs/guide/conformance.md#the-deletion-probe).
- **Launch with the organisation chosen** ([review](docs/review/2026-12-03-launch-with-organisation.md),
  [contract §2.4](docs/spec/03-app-integration-contract.md#24-choosing-and-switching-the-tenant), migration 0102). A
  tile in the portal (and in an organisation's own portal) now opens `GET /v1/launch?t=<ticket>`: a ticket maturad
  signs for the person, the sign-in session of their token (`sid`), the app and the organisation, valid 10 minutes and
  once. maturad records the organisation for that sign-in session and app (12 hours; a later launch replaces it) and
  sends the browser to the app's launch address from its manifest. Keycloak's organisation chooser uses the recorded
  organisation at the app's next sign-in, without its page and also with `prompt=none`, so a standard OIDC app that
  never sends `matura_tenant` opens in the organisation of the tile; a request that names one, or `@choose`, is not
  changed, and a page choice made after the launch wins. The record grants nothing and is never read when a token is
  issued or refreshed. The launcher's `url` is the launch address when the token names a session, and `app_url` the
  app's own; `tenant-choices` takes `session_id` and answers `chosen` and `chosen_at`. A forged or changed ticket is
  400; an expired or used one, or one for an organisation the person may no longer open the app in (removed,
  suspended, app switched off), records nothing and returns to the portal, which asks "Open … in …?" with one button;
  prefetches and `HEAD` record nothing. Ending a session, signing out everywhere, revoking a person's tokens and
  erasure remove the records. For the `oidc` profile, `launch.url` should be the app's "start sign-in" address:
  applying a manifest whose address is a bare home page answers a warning (`warnings`, printed by `matura app apply`).
  The record is not part of a person's data export: it holds ids only and lasts 12 hours.
- **Claims under the app's own names and back-channel logout in the manifest** ([guide](docs/guide/integration-profiles.md#claims-under-your-own-names-and-sign-out-from-keycloak); no migration;
  needs the new Keycloak extension, `make keycloak-ext`). `auth.claims.roles` and `auth.claims.permissions` add the app's
  roles and permissions to its tokens under a claim name the app already reads (`groups`, `permissions`), next to
  Matura's own claims; the permissions are then always inline and never `perms_ref`. Reserved names (Matura's, the
  registered and OpenID ones, Keycloak's) and names over the 2 KB token bound answer 422. `auth.backchannel_logout_uri`
  is set on the app's Keycloak client with the session id required, so the app learns of a sign-out at once; it is held
  to the outbound policy (`MATURA_OUTBOUND_ALLOW`) because Keycloak makes the call. Previews mark the changes
  (`effect: claims` and `effect: logout`); both are part of the manifest hash, so run the conformance kit again. An
  older maturad refuses the new fields (400): upgrade before you apply them.
- **Integration profiles and the webhook address in the manifest** ([guide](docs/guide/integration-profiles.md),
  [ADR 0011](docs/adr/0011-integration-profiles.md); no migration). The manifest takes `integration.profile` (`gateway`,
  `oidc`, `directory` or `placement`: Levels 0 to 3 of contract §10) and `events.webhook_url`. The profile is the app's
  statement: it is shown on the app's page, beside the isolation level on the organisation's App access page
  (`integration` in `GET /v1/tenants/{tid}/apps/{app}/data`) and in the conformance kit's report, with what Matura
  guarantees, and for `gateway`, `oidc` and `directory` with "Protected at the door only"; it never changes the computed
  isolation level, `tenancy` or `services`. An unknown profile, or `placement` without a postgres service that can run
  in the `schema` or `database` mode, answers 422; a stored manifest without the blocks loads as before. Applying a
  manifest with `events.webhook_url` makes the app's webhook endpoint and tells its signing secret **once** (`webhook`
  in the answer, under `Cache-Control: no-store`; `matura app apply` prints it, the portal shows it in a dialog like a
  client secret); applying again changes nothing, a new address changes the same endpoint, an address taken out
  deletes nothing, and the preview and dry run say which. The address follows the rules of the endpoint API; the audit
  log gets `app.webhook.created` or `app.webhook.updated` with `source: manifest`. Previews mark the changes
  (`effect: integration` and `effect: webhook`). The portal has **Rotate secret** on each webhook, which was only an API
  call. An older maturad refuses a manifest with the new blocks: upgrade first.
- **Guide: field encryption as an extra layer** ([designing apps](docs/guide/designing-apps-for-matura.md), section
  7.6): when to use `FieldCipher`, what it costs, and what it does not cover.
- **Conformance kit: isolation probes, suspension, revocation and evidence**
  ([guide](docs/guide/conformance.md)). The manifest's `conformance` section takes, per resource, `parent` (nested
  resources: the kit makes the parent records and fills `{parent_id}` and `{<parent name>_id}`), `search` and `export`
  endpoints next to `read`, `update` and `delete`, and the flags `enforces_suspension`, `enforces_revocation` and
  `revocation_bound_seconds`; all are validated. New probes, each with a deliberately leaky sample app in the kit's
  tests that must fail it: `swapped-tenant-*`, `body-organisation`, `foreign-parent-*`, `search-*`, `export-*`,
  `member-of-both`, `expired-token`, `error-texts`, `guessable-ids` (a warning), `membership-removed-from-one`,
  `suspension/refused` and `revocation/refused`.
- **Kit results as evidence.** `matura-conformance --report-to <maturad URL> [--build <version or digest>]` (operator
  token with the scope `app-conformance:<app slug>` in `MATURA_TOKEN`; `evidence:write` records no kit run) posts the
  result to `POST /admin/v1/evidence` as the new kind `app-conformance`: the app, the manifest's hash, the kit's
  version, the time and each check's id and result, no data of the app. maturad validates it (422 for any other field,
  for counts that do not match, for `passed` that disagrees with the failed checks, for an app it does not hold or a
  run older than 6 hours; 409 when the run is for another manifest than the one Matura holds), adds its own hash of the
  manifest and who recorded it, stores it in the installation audit chain as `evidence.app-conformance`, and lists it
  with the other evidence. It stays current for 30 days from when Matura recorded it. No migration.
- **App data map** ([ADR 0012](docs/adr/0012-app-data-map.md), accepted). A manifest may declare, in a top-level `data`
  block, per Postgres service in the `shared` mode, which tables hold an organisation's rows and how each row is tied
  to it (its own column, a chain of parents, or a prefix), which tables are shared, and who deletes. maturad validates
  it (422 naming the service and the table; unknown fields inside are refused), stores it normalised, names each map
  by a hash, shows a change of it in the apply preview as `effect: deletion` and records `app.data_map.changed` in the
  installation's audit log. It changes nothing else yet: an app's `:deleted` still finishes a deletion alone.
  **`matura data`** uses it today: `lint` (offline), `plan` (compiles the map against the app's database and reports
  missing tables or columns, wrong types, tables the map does not name, and missing privileges), `count` and `check`
  (one organisation's rows per table, read-only, with the verdicts `verified`, `rows_remain`, `incomplete`, `unproven`
  and `failed`), `grants` (the statements for a login that reads key columns only) and `delete --dry-run`
  ([data map guide](docs/guide/data-map.md)).
- **Matura counts after an app says it deleted** ([ADR 0012](docs/adr/0012-app-data-map.md) §5, read-only half;
  migration 0100). Where an app declares a data map and an operator registers a read-only **check login** for the
  service (`matura data login set`, or `PUT /admin/v1/apps/{app}/data/{service}/logins/check`, which Matura tests: not a
  superuser, no `BYPASSRLS`, owns nothing mapped, cannot write; only a login whose test passed is used, and its powers
  are looked at again before every count), an app's `:deleted` no longer finishes the binding: Matura records the
  claim, counts the organisation's rows in the app's own database, each table in a short transaction within a time
  budget (`MATURA_DATA_CHECK_BUDGET`, default 1 minute), and finishes the binding only at zero, against a map a person
  approved, when the run showed for every table under row-level security that the login sees its rows (this
  organisation's rows before the deletion with the same login and policies, or another live organisation's now) and
  that it reads the app's live data. Rows left, a database that cannot be reached, a map that does not cover the
  database or was not approved, a table where nothing showed the login sees rows, or a database too large for the
  budget (counted in parts, an hour or more apart) hold the deletion: the binding stays `retiring` with a plain reason, the app gets
  one `matura.binding.data_held` event, and the check is repeated after a minute, then at up to an hour's distance, so an
  app that finishes later leaves the hold by itself. The operator's `:data-deleted` word stays the way out: with a check
  login it queues a count when none is recent, is refused (409 `data-held`, with what was counted) while the count
  disagrees, and is accepted on purpose with `{"override_hold": true, "reason": "…"}`, which is recorded with what was
  counted; an override needs an operator's own sign-in. What was in force when the deletion began (the map's hash and
  the check login) is recorded on the binding (migration 0101): removing the login then needs a person and a reason,
  dropping or changing the map does not finish the deletion, and an app's repeated `:deleted` does not hurry the
  check. Without a data map or a login nothing changes. `:deleted` takes an optional `report` of the app's own counts.
  A person approves a map by its hash (`POST …/data/{service}:approve`; tokens cannot, and a manifest that changes the
  map removes the approval). New: operator token scopes `data:read`, `data:write` and `data-logins:write`; runs and reports
  (`GET /admin/v1/data-runs`, `?held=true`); a count when an organisation is deleted; for organisations,
  `GET /v1/tenants/{tid}/apps/{app}/data` and the lines "What the app holds and who deletes it" on App access;
  the **Deletions** page shows Matura's count next to each binding; `matura data login|approve|run|runs|report`;
  metrics `matura_app_data_held` and `matura_app_data_held_oldest_seconds` and the alert `MaturaAppDataHeld`
  ([upgrade guide](docs/guide/upgrade.md#the-data-lifecycle-migration-0100)). maturad deletes nothing in an app's
  database.
- **Deleting by the data map, run by an operator** ([ADR 0012](docs/adr/0012-app-data-map.md) §4.5 and §19,
  [data map guide](docs/guide/data-map.md#14-deleting-with-matura-data-delete)). `matura data delete --tenant ID
  --confirm-org ID` deletes one organisation's rows in the app's database with a delete login (`matura data grants
  --purpose delete --from-database` prints it; the database address comes from a variable or a file, never an
  argument, and is never printed). It refuses without `--confirm-org` repeating the id, and before deleting anything
  on any finding that stops a deletion: a table the map does not name, a foreign key from outside the map, a cycle, a
  missing column or privilege, or a foreign key that cascades from rows the map does not tie to the organisation
  (a row of another organisation pointing that way refuses the run). It also refuses where deleting a person could
  reach another organisation (a cascading key from Matura's memberships or grants to `matura_user`, or row-level
  security that hides other organisations' memberships from the login), and where a cascade would delete rows a `keep`
  rule leaves ([review](docs/review/2026-12-03-w5-review.md)). It deletes children before parents in batches of
  their own transactions (lock time-out 10 s, statement time-out 30 s, the map's `session` settings so that row-level
  security still applies), never relying on `ON DELETE CASCADE`, with the organisation named in every statement; leaves
  `keep` rows, `shared` tables and the `matura_tenant` row; removes Matura's contract rows of the organisation and the
  people no other organisation has; stops when a table would lose more rows than were counted plus an allowance; and
  ends `deleted` (exit 0) only when a count afterwards finds nothing left and the login was shown to see the rows. A
  stopped run is taken up by running the command again; `--progress FILE` keeps the report after every batch.
  `delete --dry-run` counts in the same order and now also says when a deletion would be refused; `delete` uses
  `--login delete` unless told otherwise. maturad runs it for `delete.by: matura` and the agent for `delete.by: agent`
  (next entries).
- **Matura deletes: `delete.by: matura`** ([ADR 0012](docs/adr/0012-app-data-map.md) §21,
  [guide](docs/guide/data-map.md#15-matura-deletes-deleteby-matura); no migration, no new route). For a Postgres service
  whose map says `matura`, the provisioner no longer waits for the app's `:deleted`: once the organisation is `deleting`
  and the binding `retiring`, it deletes the organisation's rows itself with the engine of `matura data delete`, with the
  delete login an operator registered and tested (storage the app manages) or the owner login Matura holds (shared
  storage Matura manages), and only by a map a person approved as it is. One turn a round, 30 s of deleting with a count
  before and after, one connection of its own each turn, closed afterwards; a long deletion takes turns with the loop's
  other work and goes on after a restart. The binding is finished only after a count of zero shown to be seen by the
  login (this deletion's earlier turns count as that proof); `binding.data_deleted` (runner `matura`, the rows deleted,
  the map's hash and version) goes to the organisation's audit log, and a shared binding is dropped only after that or
  an operator's word. A turn that stops holds the binding with a line of codes (`data held (check): `, never the
  database's text), retried after 1 to 60 minutes, on the held list and `MaturaAppDataHeld`; the operator's word works
  as before. The app's `:deleted` for such a service is recorded and changes nothing. Also: row-level security that
  applies to a deleting login on `matura_workspace` or `matura_role_grant` now stops a deletion (W5 review, finding 6),
  and a password change of shared roles no longer clears a held deletion's line.
- **`matura data agent`: deletion by an agent beside the app** (`delete.by: agent`; [ADR 0012](docs/adr/0012-app-data-map.md)
  §20, [guide](docs/guide/data-agent.md); no migration). One small program per app, with the app's own client credentials
  and a delete login (`DATABASE_URL`, never an argument, never logged). It follows the app's change feed
  (`matura.tenant.deleting`, `matura.binding.retiring`), catches up with bindings that are already `retiring` at start
  and every hour, reads the binding and the app's approved map from maturad again for each organisation, and refuses a
  map that is not the agent's, not approved, or whose hash differs from what maturad declares. It then removes the
  organisation's folders and files (`--root NAME=PATH`: only inside the declared root, only names of letters, digits, `_`
  and `-`, never through a symbolic link), deletes its rows with the engine of `matura data delete` (the organisation's
  id from the event is the engine's confirmation), and confirms `:deleted` with the counts, the map's hash and
  `runner: agent`. A restart goes on where it stopped, a repeated event does nothing new, `--dry-run` changes nothing,
  `--once` exits after one pass, `--listen` serves `/healthz` and `/metrics`. Run it only for organisations whose app has
  stopped writing. New: `GET /v1/apps/{app}/bindings?state=retiring` (without `tenant`: the app's bindings of every
  tenant in that state), `map_hash` and `runner` in the `:deleted` report, `files` columns in a delete login's grants,
  `Client.DataMaps` and `Client.RetiringBindings` in the Go SDK, and examples for Compose and Helm
  (`deploy/examples/data-agent/`).
- **Isolation check of an app's database** ([ADR 0012](docs/adr/0012-app-data-map.md) §8,
  [guide](docs/guide/data-map.md#13-isolation-checks); no migration). With the same map and read-only check login,
  `matura data isolation` (and `GET /admin/v1/apps/{slug}/isolation`, `POST …/data/{service}/isolation-runs`, scopes
  `data:read` and `data:write`) tells whether the database keeps organisations apart: every table is in the map or
  excused (and a table with an organisation column that is not is called out), row-level security is enabled **and
  forced** where the map says the database protects, the app's `runtime_role` is no superuser, has no `BYPASSRLS` and
  owns nothing, and per sampled organisation a read-only session set to it sees none of another's rows (and none at
  all with the setting left out). Also counted where the login sees whole tables: rows with no or an unknown
  organisation, children under another organisation's parent, orphaned rows. Results `passed`, `findings`, `unproven`
  (nothing wrong, not everything shown: for instance a protected table where fewer than two organisations hold rows;
  a pass needs every protected table shown) and `failed`, per finding code, as a `data_run` of kind `isolation` with no
  row, no content and no organisation's id. The reading policies that apply to the app's `runtime_role` are compared
  with the check login's: one that lets only the runtime role read fails (`rls-role-policies`), one the check cannot
  compare is unproven (`rls-role-unproven`). **Matura runs it by itself** once a day (`MATURA_ISOLATION_CHECK_EVERY`,
  chart `maturad.isolationCheckEvery`, `off` or 1 to 648 hours, jittered, one check per service at a time, one per
  provisioner round, each count in a transaction of its own and capped, within a budget,
  `MATURA_ISOLATION_CHECK_BUDGET`, default 2 minutes) and again when the map changes. New: metrics
  `matura_app_isolation_*`, alerts `MaturaIsolationCheckFailing` and `MaturaIsolationCheckStale` (threshold
  `isolationCheckStaleSeconds`, 259200), the readiness control `install-app-isolation` (also on the trust page), the
  audit entry `app.isolation_checked`, and `matura data grants --from-database` also grants the foreign-key columns the
  link check reads. A pass says nothing about whether the app sets the organisation on each request: that is the
  conformance kit's mark.
- **Isolation levels** ([guide](docs/guide/isolation-levels.md), [ADR 0012](docs/adr/0012-app-data-map.md) §17; no
  migration). Matura works out, per app and each time it is read, how the app keeps organisations apart: *Not declared*,
  *Door only*, *Verified by probes (reported)*, *Database-enforced* or *Separate storage*, each with the date of its
  evidence and a list of what it does not cover. A conformance kit run counts when it is the latest, recorded at most 30
  days ago for the manifest Matura holds, has no failed check and tested a kind of record across organisations; it is
  told to customers as the operator's report, never as a test Matura made, and one that saw an organisation reach
  another's records caps the level at *Door only*. The database check counts when it passed with the current map within
  30 days on every shareable database service whose map names at least one table the database protects (the line says
  in how many of the map's tables); anything else is shown as not counted, with the reason, and the level falls back. Shown to operators on the app's page (`level` in `GET
  /admin/v1/apps/{slug}/isolation`), to organisation admins under the app on App access (`isolation` in `GET
  /v1/tenants/{tid}/apps/{app}/data`) and in one line on the app's tile (`isolation` in `GET /v1/portal/{org}/apps`).
  The kit now also sends `registered_hash`, its hash of the manifest after Matura's own reading of it, which Matura
  compares with its own when it records the run. A declared integration profile (below) is shown
  beside the level and does not change it: "Not declared" and "Door only" are told apart by what the app declares.
- **The operator's portal covers an app's data lifecycle.** The app's page has **Separation between organisations**,
  **Data map and database login** (approve the map; register, test, replace and remove the read-only counting login with
  a password that is typed once and kept nowhere in the page; print the grants; ask for an isolation check) and **Runs**
  with their reports. **Deletions** lists the deletions Matura's count holds, and **Count now** asks for a count of an
  organisation's rows. They load as chunks of their own.
- **What a binding waits for is shown.** Bindings in `GET /v1/tenants/{tid}/bindings` and in the app's own reads
  carry `waiting_for` (`app`, `operator` or `matura`), `waiting` (in words) and `waiting_since`; the portal shows them
  in the organisation's apps. The metric `matura_app_binding_oldest_waiting_seconds` and the alert
  `MaturaAppBindingWaiting` (threshold `appBindingWaitingSeconds`, 3600) report app-managed bindings that wait too
  long ([alerts](docs/guide/alerts.md#maturaappbindingwaiting)).
- **An operator page for deleted organisations that wait** lists, per organisation in `deleting`, each binding, how
  long it has waited and who must act, with the operator's confirmation that an app's data is gone, behind a dialog
  and audited with the operator's name.
- **`maturad reconcile`** compares the database with Keycloak and the data servers, for after a restore
  (`--after-restore`, `--repair`, `--json`; exit status 2 while differences or unchecked things remain). Not yet run
  against a restored installation ([reconcile](docs/guide/backup.md#reconcile-after-a-restore)).
- **A catalogue of problem types** (the `ProblemType` schema of `api/openapi.yaml`) and a statement of what stays
  stable in the contract ([contract §12](docs/spec/03-app-integration-contract.md)).
- Readiness controls `install-token-lifetime` and `install-trusted-proxies`.
- Helm chart: `keycloak.metrics.serviceMonitor` scrapes Keycloak and adds the alerts `MaturaKeycloakDown` and
  `MaturaSignInErrors` (off by default; [monitoring](docs/guide/alerts.md#keycloak)).
- **A portal per organisation** for its members at `/portal/o/<address name>` (`/o/<address name>` redirects there):
  the apps they may open under the organisation's logo, accent colour, welcome line and support link, set by owners
  and admins in **Settings › Portal** ([admins' guide](docs/user-guide/organisation-admins.md#how-to-set-up-your-organisations-portal)).
- **An organisation's own portal**: owners register its addresses, maturad makes the Keycloak client
  `matura-portal-<organisation id>`, and the portal reads `GET /v1/portal/{org}` and `/v1/portal/{org}/apps`
  ([Portal API](docs/spec/04-portal-api.md), [guide](docs/guide/portals.md)); the client library
  `@matura/sdk/portal` and `sdk/portal-starter`. `MATURA_EXTERNAL_PORTALS` (on by default), the plan feature
  `external_portal`, and `DELETE /admin/v1/tenants/{tid}/portal/external` for operators.
- **Enabling an app can let everyone in**: the dialog, and `default_role` on `PUT /v1/tenants/{tid}/apps/{app}`, give the
  app's default role to nobody (as before), to everyone who joins from now on, or to every member, by the role
  collection "Everyone" ([guide](docs/user-guide/organisation-admins.md#how-to-let-everyone-use-an-app)).
- **Role collections**: bundles of roles of several apps, given to members, directory groups (a SCIM group mapping
  may name a collection), invitations, sign-up links or everyone who joins; materialised as ordinary grants. At most
  100 per organisation and 50 roles each; a change reaching more than 1,000 people answers 202 and is applied in the
  background ([how](docs/user-guide/organisation-admins.md#how-to-use-role-collections)). A member's sheet shows
  where each of their roles comes from (`GET /v1/tenants/{tid}/members/{uid}/access`).
- **The review after the change to access only through roles**, with **Revoke selected** and **Keep all**
  ([how](docs/user-guide/organisation-admins.md#how-to-review-access-after-the-upgrade)).
- **Sign-in methods** on My account: connect Google or GitHub to an existing account, see and disconnect them
  (`GET /v1/me/identities`, `POST /v1/me/identities:sync`, `DELETE /v1/me/identities/{alias}`)
  ([how](docs/user-guide/members.md#how-to-connect-google-or-github-to-your-account)).
- **The assistant's forms and questions search** the members, apps, workspaces and role collections beyond the first 50
  they list. API: `GET …/assistant/conversations/{id}/options`.
- **The assistant's task forms**: Invite someone, Give access to an app, Give a role collection, Set up self sign-up
  and Create a workspace, written by the server; submitting one makes a card to confirm, nothing more
  ([assistant guide](docs/guide/assistant.md#task-forms)).
- **The assistant and the new features** (`internal/assistant/catalogue/catalogue.yaml`, to be reviewed by the owner):
  it reads role collections, who holds them, a member's access, the portal's settings and the person's own sign-in
  methods; it proposes making, renaming and deleting a collection and giving one to a member (changing a
  collection's roles or making one with roles is sensitive), and changing the portal's colour, welcome line and
  support link (disconnecting the organisation's own portal is sensitive). The logo, the own portal and its secret,
  taking a collection back, and connecting or disconnecting Google or GitHub stay on their pages.
- **The Portal API's early refusals are readable by portals**: `401` for an invalid, expired or revoked token and
  `429` name the request's origin when it is an origin of a connected portal, and expose `Retry-After` and
  `WWW-Authenticate`.
- **Changing an SSO connection:** `PUT /v1/tenants/{tid}/sso` (owners) updates the identity provider in place,
  keeping account links, `sso_only` and `jit_provisioning`; `POST …/sso:refresh` (owners and admins) reads the IdP's
  metadata again after a certificate rollover. SAML connections show `certificate_expires_at`; owners are mailed 30
  days before ([SSO guide](docs/guide/sso.md#7-change-the-connection)).
- **Roles from the groups in a sign-in**, for organisations without SCIM: an owner names the claim or attribute
  (`groups_claim`) once single sign-on is required, and group mappings use what the identity provider sends at each sign-in;
  migration 0121, new Keycloak image ([SSO guide](docs/guide/sso.md#7a-roles-from-groups-at-sign-in)).
- `jit_provisioning` on an SSO connection: `off` lets in only people who are already members.
- SCIM group mappings by `externalId` or group id, which survive a rename at the identity provider.
- `MATURA_INSTALLATION_AUDIT_RETENTION` (at least `400d`; default: kept for ever) for the installation's own audit
  chain (migration 0063), and `MATURA_USAGE_RETENTION`.
- `POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}:data-deleted`: an operator confirms the data deletion of
  an app that never will, so the tenant's deletion can finish.
- `MATURA_LOG_LEVEL` (`debug`, `info`, `warn`, `error`).
- The readiness control `tenant-sso-identity-provider` (an expiring SAML certificate, a domain whose record is gone).
- **Google and GitHub sign-in**, made in Keycloak by maturad from `MATURA_SOCIAL_GOOGLE_CLIENT_ID`, `_CLIENT_SECRET`,
  `MATURA_SOCIAL_GOOGLE_HOSTED_DOMAIN`, `MATURA_SOCIAL_GITHUB_CLIENT_ID` and `_CLIENT_SECRET` (Compose:
  `MATURA_COMPOSE_GOOGLE_*`, `MATURA_COMPOSE_GITHUB_*`), with Matura's first-login flow; `GET /admin/v1/stats` reports
  each provider's state ([set-up](docs/user-guide/operators.md#how-to-turn-on-google-or-github-sign-in)).
- **App launcher:** a manifest's `launch` block (address with `{tenant}`, description, icon) puts the app on the
  organisation's home (**Your apps**) and in the top bar's **Apps** menu for everyone holding a role in it;
  `GET /v1/tenants/{tid}/launcher` ([developers](docs/user-guide/developers.md#how-to-put-your-app-on-the-organisations-home-page)).
- **Sign-up links:** owners and admins let people join as members without an invitation, with expiry, a use cap,
  domains and the plan's seats, ended at once with an option to remove who joined; the public page `/portal/join`;
  `MATURA_SELF_SIGNUP`, `MATURA_SIGNUP_LINK_MAX_USES`, `MATURA_SIGNUP_MEMBERS_CREATE_TENANTS` (and
  `MATURA_SIGNUP_UNVERIFIED`, refused at start-up in this version)
  ([how](docs/user-guide/organisation-admins.md#how-to-let-people-sign-up-with-a-link)).
- **Turning the second factor off**, at each level, in one table:
  [operators' guide](docs/user-guide/operators.md#how-to-stop-asking-for-a-second-factor). **My account** shows
  whether yours is on, with a link to manage or remove it.
- **The in-product assistant:** answers from the documentation embedded in maturad (this changelog included), reads
  the organisation's data and proposes changes the person confirms, marked **via assistant** in the audit log.
  Operators choose its model on Installation › Assistant: Anthropic, OpenAI or a local model such as Ollama; it starts
  off. Owners turn it on or off per organisation; `MATURA_ASSISTANT=off` removes it; limits and retention are
  `MATURA_ASSISTANT_*` settings ([assistant guide](docs/guide/assistant.md)).
- Portal: command palette (`Ctrl K` / `⌘K`, `/`), keyboard shortcuts (`g` then a letter; `?` lists them), the
  **Appearance** section of My account, and the operator page **Assistant**.
- `keycloak/update_realm.py`, which brings an existing realm up to date with the realm file
  ([how](docs/guide/kubernetes.md#updating-an-existing-realm)).
- Celery: `matura.celery` runs tasks per tenant on the app's binding; manifests accept `celery` services; Valkey users
  may run `TIME`. Anyone holding the app secret or shared login can publish a task for any runnable tenant. Disabling
  an app does not stop its tasks.
- Compose `valkey` profile, a FastAPI and Celery sample, and Helm trust for a private certificate authority
  (`trustedCA.existingSecret`).
- `matura-conformance --valkey` checks cache keys and tasks.
- Portal: bindings per app for tenant administrators; service instances and bindings for operators.
- Applying a manifest (API, CLI, portal) creates and updates the app's Keycloak client (PKCE; optional
  `auth.web_origins`); hand-made clients are left alone.
- Valkey and Redis 7+ services: an access-control user per app or per tenant, with suspension, rotation, drift repair
  and deletion, registered under `/admin/v1/service-instances`. In shared mode only the key prefix separates tenants.
- SDK cache helpers give each tenant its own keys and channels (Python client, Go and TypeScript key helpers). The
  Python helper needs redis-py 8.0 or newer.
- Operators register and update apps in the portal with a preview of the changes, see which organisations use each,
  and manage secrets and webhooks. `PUT /admin/v1/apps/{slug}?dry_run=true`, `GET /admin/v1/tenants?app=`.
- `matura app apply` registers and updates apps from manifest files.
- Linked services: apps can declare several Postgres services; each tenant gets a binding of each, announced by
  `matura.binding.*` events; a bindings API with Service Binding credential names and SDK clients. Database servers and
  placements are now stored as service instances and bindings.
- Portal: choose an organisation after sign-in; searchable switcher with each organisation's status; links by address
  name; a clear page for organisations you are not in; the invitation page ends with a link into the organisation.
- Apps can list their user's organisations with the user's token, learning each one's name, status, role and whether
  it can be chosen, nothing more (`GET /v1/me/tenants`; `MyTenants`, `my_tenants`,
  `myTenants` in the SDKs). Guide and contract describe choosing and switching organisation.
- Choosing an organisation: a chooser page in the sign-in (search, reasons for unavailable organisations, works
  without JavaScript), `@choose` and `@last`, and switching with `matura_tenant` on a refresh or code exchange.
- `GET /v1/me/tenants` takes `app` and `q`, reports `last_used`, `app_enabled`, `selectable`, `reason` and
  `requires_mfa`, and lists the last used first. Accepting an invitation makes that organisation the last used.
- SDKs: `TenantSync` keeps the `matura_*` tables in every tenant's storage in schema and database modes; one
  unavailable tenant neither blocks others nor loses events. Run `catch_up` at start-up and at least hourly.
- Database passwords of platform-managed roles rotate in place with a true `expires_at`; SDKs retry a refused login.
- ADR 0010 and the specification of linked services, bindings, drivers and the credential format (not yet built).
- Portal: security policy and SSO-only (owners) on Settings; member deactivation, sessions, sign-out and
  second-factor reset; audit export and streaming destinations. Operators can lift an IP allow-list, manage users and
  read the installation audit log. Operators' tenant actions are now also recorded there (`operator.*`).
- `GET /admin/v1/users/{uid}` lists the user's tenants.
- Operator area: delete and restore tenants; create a tenant for an owner's email address without joining it
  (`owner_email`, owner invitation); plans and per-tenant limits; app roles under Installation > Apps (tenant Roles
  pages are now read-only).
- `MATURA_TENANT_SIGNUP=open|operators` controls who creates organisations (default `open`).
- Owners can see plan usage, delete their organisation and restore it in the portal.
- Portal: an operator area (Installation) with a dashboard, a searchable and paged tenant table, and each tenant's
  record with usage and data placements; operators rename, suspend and resume tenants there. The organisation switcher
  no longer lists every tenant to operators.
- Support access in the portal: operators request, use and end it; owners configure, approve, deny and revoke it on a
  new Settings page, and are emailed about each request.
- Plans can require a dedicated database server, which an operator assigns
  (`PUT /admin/v1/tenants/{tid}/apps/{app}/db-server`). Replacing a plan without `dedicated` removes the flag.
- Plans limit tenant database roles (`limits.postgres`); apps can list Postgres extensions the operator allows
  (`MATURA_POSTGRES_EXTENSIONS`). Timeouts are defaults a role can change; the connection limit is enforced.
- Python SDK: database sessions routed and scoped per tenant, for shared, schema and database tenants (sync, async,
  FastAPI).
- Go SDK: `TenantPool` for all three storage modes.
- TypeScript SDK: `TenantClients.tenantClient` for `pg`.
- Python SDK: `matura-migrate` migrates every tenant's storage and reports it ready.
- Switching the installation's key: earlier keys of any key service can be kept as open-only previous keys
  (`MATURA_KEK_PREVIOUS_<n>_*`, chart `keys.previous`), so a move to another provider, to a local key, to another key
  or to a new Azure Key Vault key version keeps stored secrets opening. `GET /admin/v1/keys`, start-up warnings and
  the readiness control `install-stored-keys` say what each key still seals and when it can be removed.
  `keys:rewrap` saves row by row, keeps its progress when cut short, and works with tenant keys off
  ([switching keys](docs/guide/key-rotation.md#switching-to-another-key-or-provider)).
- Operator documents: upgrading and rollback, key rotation, backup and restore, a runbook for each alert and a sizing
  guide (docs/guide). The chart can install Prometheus alert rules (`metrics.prometheusRule.enabled`) and a Grafana
  dashboard (`metrics.grafanaDashboard.enabled`); both are off by default.
- `maturad migrate`; `trustedProxies` and rollout settings in the chart; a production Keycloak image
  (`keycloak/Dockerfile`).
- `SECURITY.md` reporting route and supported versions, `NOTICE`, and SPDX licence identifiers in source files.
- Instant token revocation (spec 02 §21): removing, deactivating or signing someone out revokes their tokens across
  apps within seconds through a revocation feed the Go, Python and TypeScript SDKs apply (migration 0017).
- Agent consent (§20.5): agents can require each person's consent, narrowed to the permissions they agreed to; a
  consent page at `/agents/consent`; withdrawal revokes the agent's tokens (migration 0018).
- Key providers and tenant keys (§9.1, §9.2): the key-encryption key can live in Vault Transit, AWS KMS, Google Cloud
  KMS or Azure Key Vault (`MATURA_KEK_PROVIDER`); per-tenant keys with rotation, customer-managed keys (BYOK),
  crypto-shredding on deletion, data keys for apps' field encryption (Go SDK `FieldCipher`) and `keys:rewrap`
  (migration 0019). Tenant export bundles are sealed under the tenant key at rest.
- Metering and billing (§22): usage events, atomic quotas, threshold events, app entitlements, and export to Stripe,
  Lago or OpenMeter (migration 0020, docs/guide/billing.md).
- Access reviews (§18.4): owners review who has access and the review closes at its deadline; readiness control
  `tenant-access-review` (migration 0021).
- AI oversight (§20.6): apps record human oversight of agents; audit retention of at least 183 days while a tenant has
  agents; readiness controls mapped to the EU AI Act and ISO/IEC 42001 (migration 0022).
- Onboarding (§5.1): temporary-password and set-up-email invitations, bulk invitations from CSV (migration 0023).
- User import (§5.1.1): `matura import` from Auth0, Clerk or Keycloak exports (docs/guide/migrating.md).
- SCIM Bulk and per-connection audit actors (migration 0016).
- Who has access: `:list-users` on app permissions, in the API and the three SDKs (§18).
- `cmd/matura-mockidp`: a mock OpenID Connect provider for CI (docs/guide/sso.md).
- Templates: a security whitepaper and a questionnaire answer bank grouped by CSA CAIQ v4 domain and SIG Lite topic
  (answers only), filled by `matura check --policies`.
- Portal pages for single sign-on, agents, directory sync (SCIM tokens and group mappings) and the audit log.
- Agents and service accounts as tenant principals (TS15): agent tokens through Keycloak carry `kind` and `act`
  (who the agent acts for); SDK helpers for principal kind and protected resources; migration 0015
  (docs/guide/agents.md, spec 02 §20).
- SCIM 2.0 per tenant (TS14): users and groups provisioned from Okta or Entra ID, groups feeding OpenFGA; migration
  0014 (docs/guide/scim.md, spec 02 §19).
- Fine-grained permissions on OpenFGA (TS11): a syncer writes tuples from memberships and grants; check and list
  endpoints answer 501 until `MATURA_OPENFGA_URL` is set; Compose runs OpenFGA (migration 0013, spec 02 §18).
- MFA and sessions (TS12): tenants can require a second factor (Keycloak authenticator `matura-mfa-policy`); users
  list and end their sessions; owners list members' sessions and reset their MFA (spec 02 §16).
- Per-tenant SSO (TS13): tenants connect an OIDC or SAML identity provider, verify their email domains, and sign-ins
  through it join the tenant just in time; other domains are refused (migration 0011, docs/guide/sso.md, §17).
- Readiness and trust (TS24, TS25): `matura check` scores an installation's settings, collects evidence, and an
  optional public trust page; policy templates in docs/templates (docs/guide/readiness.md, §15).
- Data rights and retention (TS17): tenant export, user access and erasure requests (Keycloak accounts of erased
  users are deleted), audit retention (migration 0012, §14).
- Operator console backend (TS10): tenant lifecycle (suspend, delete with a grace period, purge), entitlements and
  time-boxed support access (migration 0009, §5.3).
- Audit log (TS9): every change is written with a hash chain in the same transaction, streamed to external sinks, and
  readable per tenant; tenant security policies (migration 0008, §13).
- Customer portal (TS3, TS8), served by maturad at `/portal/`: members, invitations, apps, workspaces, roles and the
  user's own account, on a small design system with PKCE sign-in (docs/guide/portal.md).
- Go SDK (`sdk/go`, its own module); placement changes are versioned on their own in the contract tables, which
  closes the late-replay gap in the Python and TypeScript SDKs.
- Helm chart (`deploy/helm/matura`: maturad, Keycloak, ingress, network policy, ServiceMonitor), backup and restore
  tooling (`scripts/backup.sh`) and Prometheus metrics on a separate listener (`MATURA_METRICS_ADDR`, port 6006)
  (docs/guide/kubernetes.md, docs/guide/backup.md).
- The realm's mail server comes from `MATURA_KEYCLOAK_SMTP_*` (the chart sets them from `smtp`), so Keycloak's
  verification and reset emails reach a real mail server, with a login from `smtp.existingSecret` over STARTTLS or TLS
  (`smtp.security`). Without `smtp.addr` the realm has no mail server (it was the test server `mailpit`). Keycloak
  trusts `trustedCA.existingSecret`.
- Manifests may carry a `conformance` section (kept, not used by maturad). AgentCanvas passes all 19
  `matura-conformance` checks; the run found and fixed a role-mapping gap in AgentCanvas#49.
- TypeScript SDK `@matura/sdk` (sdk/typescript, no runtime dependencies): token verification, `Principal`, webhook
  signatures, contract tables with the version rule, change feed and placement client, framework-agnostic HTTP
  helpers and a fake issuer; runs the shared test vectors.
- `matura-conformance` (`cmd/matura-conformance`, `internal/conformance`): a black-box checker for any app. It runs a
  test issuer, seeds two tenants with signed events, and checks token refusals, permissions, tenant isolation through
  the app's own API (manifest `conformance` section) and webhook signature handling (docs/guide/conformance.md).
- `scripts/e2e_invite_signup.mjs`: browser test of sign-up, invitation and the resulting AgentCanvas token claims
  against running Keycloak, maturad and Mailpit.
- OpenAPI 3.1 document for every maturad route (`api/openapi.yaml`), with a test that fails when the router and the
  document disagree.
- Any-language kit, first part (TS7e): contract SQL for PostgreSQL (plus shared-mode RLS), MySQL/MariaDB, SQL Server
  and SQLite with version-rule upserts per database (`docs/contract/sql`); token and apply vectors added to
  `docs/contract/test-vectors.json` (`scripts/gen_contract_vectors.py`), run by the Python SDK.
- Invitations and email (TS6): admins invite by email with a tenant role and app roles (`/v1/tenants/{tid}/invitations`,
  resend, revoke); links carry a single-use token stored only as a hash and expire after 7 days; the invitee accepts
  on maturad's page (`/invitations/accept`, Keycloak sign-in or sign-up with PKCE) or through
  `POST /v1/invitations:accept`. New members get each enabled app's default role unless the invitation names one
  (RL-4), also when added directly. Email outbox written with the change and an SMTP mailer with retries (migration
  0007; `MATURA_SMTP_*`, `MATURA_PUBLIC_URL`); Compose sends through Mailpit.
- Data placement (TS7b): a provisioner creates platform-managed storage on registered database servers (shared:
  `<app>_shared` with owner and runtime roles; schema: `t_<tenant>` in `<app>_bridge`, owned by the tenant's role;
  database: `<app>_t_<tenant>`, CONNECT revoked from PUBLIC), retries failed steps, and drops a deleted tenant's
  schema or database once the app confirms its data is gone. App endpoints: `GET`/`PUT /v1/apps/{app}/placements/{tid}`,
  `POST …/{tid}:ready`, `…/{tid}:deleted`, `…/{tid}/credentials` (runtime or migrate); tenants read
  `GET /v1/tenants/{tid}/placements`. Deleting a tenant moves its placements to `retiring`. Python SDK:
  `MaturaAPI.placement`, `register_placement`, `credentials`, `placement_ready`, `placement_deleted`.
- End-to-end delivery plan (docs/plan/20), functional and technical specifications and the app integration contract
  (docs/spec), ADR 0006 (data placement modes) and ADR 0007 (contract tables).
- `maturad` control plane: tenants, workspaces, members, apps from manifests, app roles and grants, tenant apps with
  data placement selection, all behind Postgres row-level security that fails closed, with a versioned outbox.
- Roles managed in Matura (ADR 0008): apps declare a permission catalogue; operators create, rename, edit and delete
  roles through `/admin/v1/apps/{app}/roles`; re-applied manifests never overwrite them.
- Any-language integration design (ADR 0009) and contract §10: integration levels, recipes, test vectors and the
  conformance kit (planned in TS7e).
- Operator endpoints for plans and database servers, including a connection test (`POST /admin/v1/db-servers/{id}/test`).
- Stored secrets are envelope-encrypted under `MATURA_KEK` (required outside development); database server passwords
  are never returned, only a fingerprint.
- `Idempotency-Key` on POST requests: retries replay the first response for 24 hours (see Security above for
  responses that hold a secret); reusing a key for a different request answers 422, and a retry racing the first
  attempt answers 409.
- `GET /v1/me/tenants` and operator user management (`/admin/v1/users`: search, deactivate, delete with the row kept
  anonymised).
- App backends authenticate with their client id and a secret (`/admin/v1/apps/{app}/secrets`) and read their change
  feed (`GET /v1/apps/{app}/changes`) and snapshots (`GET /v1/apps/{app}/snapshot`), filtered to tenants that enabled
  the app.
- Signed webhooks (`/admin/v1/apps/{app}/webhooks`): CloudEvents delivered in order per endpoint with
  `Matura-Signature`, retried with backoff for 24 hours, plus a test delivery.
- Token claims for apps: `POST /internal/v1/token-context` (tenant, workspace, tenant role, app roles, permissions
  or `perms_ref`, versions, placement mode; refusals for non-members, disabled apps and inactive users) and the
  Keycloak extension `matura-token-mapper` that puts them in access tokens (keycloak/extensions, Java 21).
- Realm with the token mapper on its clients (so the import keeps Keycloak's built-in scopes such as `basic`, which
  carries `sub`); Compose builds Keycloak with the extension.
- Python SDK `matura` (sdk/python): token verification and `Principal`, `require_permission` for FastAPI, the
  `matura_*` contract tables for PostgreSQL (with shared-mode RLS) and SQLite, `apply` with the version rule and
  hooks, signed webhook receiver, change-feed sync with snapshot bootstrap, and a fake issuer for tests.
- Shared webhook signature test vectors (docs/contract/test-vectors.json), checked by the Go and Python tests;
  `scripts/e2e_python_sdk.py` checks the SDK against a running maturad.
- Build plan to 1.0 (docs/plan/21) and a guide for designing apps on Matura (docs/guide).
- Docker Compose stack with Postgres, Keycloak (realm `matura`), Mailpit and `maturad`; CI with Postgres-backed tests.
