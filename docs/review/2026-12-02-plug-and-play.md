# Plug-and-play apps: integrating with Matura by configuration

*2026-12-02 · research, review and plan · branch `launch-readiness` · nothing was built or changed for this document.*

The owner's requirement: "I don't want developers to change code just to adapt an app to Matura; I want this to be a
plug-and-play module. Can it be done in the configuration file that we already have (the app manifest)?"

## 1. Short answers

| Question | Answer |
|---|---|
| Must every app call `:ready` in code so that its tile opens? | **No.** For an app that keeps all organisations in its own shared database (`mode: shared`, `manager: app`), the call tells Matura nothing it can check. Matura should mark that binding ready itself. This is a small change in Matura (package P0) and needs no app code. |
| Can all of an integration be configuration only? | **Sign-in, access control at the door, launch and sign-out: yes**, with the gateway (Level 0) that the contract already names but nobody has designed or built. **Keeping two organisations' data apart inside one app, and the roles inside the app: no.** No product on the market does that for an app that has no idea of an organisation. An app must either understand organisations and permissions itself, or run as one instance per organisation. |
| What should we do? | Make the manifest say **how** an app integrates (a declared profile), and let Matura adapt to it instead of expecting every app to reach Level 3. Fix the tile now (P0, P1). Then move setup that is done by hand into the manifest (P2 to P5). Then build `matura-gateway` (P6). Directory sync without code (P7, P8) comes last. |

## 2. What triggered this

- `internal/store/launcher.go:58-59` reads the state of the binding of the service `main`, and lines 91-94 show the
  tile as `setting-up` (no link) unless that state is `ready`.
- `internal/store/bindings.go:371-373` (`ensureBindings`) creates every binding as `requested`, whoever manages the
  storage.
- For `manager: app` nothing in Matura ever moves it on. The app must call `PUT …/placements/{tid}`
  (`RegisterBinding`, `bindings.go:166`, sets `provisioned`) and then `POST …:ready` (`BindingReady`,
  `bindings.go:192`). Note that `:ready` alone answers 409 for a `requested` binding: two calls are needed.
- AgentCanvas's manifest (`matura/manifest.json`) declares `modes: ["shared"]`, `managers: ["app"]`. Its vendored SDK
  (`apps/api/agentcanvas/vendor/matura/feed.py`) has only `changes` and `snapshot`; no code calls the placement API.
  So its bindings stay `requested` and its tile never opens.
- The same is true of **any** app with the simplest manifest: `Tenancy.normalizeModes` (`manifest.go:519-525`) fills
  `shared` and `app` when the manifest says nothing, so a manifest with no `tenancy` section also gets a binding that
  waits for ever.

A second problem found on the way: when an organisation is deleted, its bindings become `retiring` and the
organisation stays `deleting` until every app calls `:deleted` (`store/lifecycle.go:193-225`). AgentCanvas does not
call it and does not delete its data on `matura.tenant.deleting` (`services/matura.py:203-210` only marks the
organisation closed). So deleting an organisation that uses AgentCanvas will not finish until an operator vouches for
it with `POST /admin/v1/tenants/{tid}/apps/{app}/bindings/main:data-deleted` (`store/lifecycle.go:389`). I found no
page in `web/src` that offers this call.

## 3. The immediate question: "ready" in the manifest

### 3.1 What the handshake is for

| Purpose of `provisioned` → `ready` | Platform-managed storage | App-kept shared storage |
|---|---|---|
| Matura created a database, schema or user; the app must fetch credentials and migrate before serving | Real work per organisation | Nothing per organisation: one database, one set of tables |
| The SDK refuses an organisation whose storage is not ready (503 `tenant-not-ready`) | Enforced by the SDK routers | Not enforced: the SDKs do not route app-managed storage (`ErrNotRouted`, `sdk/go/README.md:156`) |
| Matura refuses credentials until `provisioned` | Enforced by Matura (409) | No credentials exist (409 always) |
| The launcher tile waits | Yes | Yes, and this is the only effect |

So for `shared` + `app`, the handshake protects nothing. The tile is also not a security control: a member can open
the app's address directly. I did not find a check of the binding's state in sign-in; the contract says the `pmode`
claim is issued "in every state" (spec §7.3 step 3). **Not verified:** I did not read the Keycloak token mapper's
code.

### 3.2 Recommended change

A new manifest setting, per service: **who confirms that the storage is ready**.

```json
"tenancy": { "modes": ["shared"], "managers": ["app"], "ready": "auto" }
```

| Value | Meaning | Allowed when |
|---|---|---|
| `auto` | Matura marks the binding `ready` when it creates it. The app is not asked. | Postgres service, the only mode is `shared`, the only manager is `app` |
| `app` | Today's behaviour: the app registers its storage and confirms `:ready`. | Always |

**Default (decision D1):** `auto` where it is allowed, `app` everywhere else. With that default, AgentCanvas and every
simple app work with **no manifest change**. An app that really prepares something per organisation and wants the
tile to wait writes `"ready": "app"`.

What changes in Matura:

| File | Change |
|---|---|
| `internal/store/manifest.go` | `Ready` on `Tenancy` and `Service`; `normalizeModes` fills and checks it (422 for `auto` with another mode, `manager: platform` or a `valkey` service); `StorageServices` carries it; a helper that answers "is this service auto-ready" for stored manifests that lack the field |
| `internal/store/bindings.go` `ensureBindings` | an auto-ready service is inserted as `ready` (also on the re-enable path of `ON CONFLICT`), with `location_label` such as "kept by the app"; emits `binding.ready` and `placement.ready` |
| `internal/store/bindings.go` `ReconcileBindings` | a third pass: bindings that are `requested`, `manager = 'app'`, of a service that is auto-ready, become `ready`, with the event and an audit entry. This is what repairs the rows that exist today |
| `internal/store/launcher.go` | none |
| `internal/store/manifestdiff.go` | none: the preview compares manifests as JSON, so the new field appears by itself |
| SQL migration | none: the manifest is JSON and `ready` is an existing state |

`ReconcileBindings` already runs at the start of every provisioner round, every 5 seconds on the leading replica
(`internal/placement/provisioner.go:104,122`), so existing rows are repaired within seconds of the upgrade.

`BindingReady` on a ready binding is already a no-op, and `RegisterBinding` on a ready binding keeps it ready
(`bindings.go:184,195`), so an app that still makes both calls keeps working.

### 3.3 What it weakens, stated plainly

| Rule | Effect of `auto` |
|---|---|
| "Requests for an organisation that is not ready are refused" (spec §7.3 step 4, DP-5) | Unchanged in practice for this case: nothing enforced it. But the word `ready` on the organisation's data page now means "the app said it needs no preparation", not "the app confirmed". The page should say "kept by the app" so that nobody reads it as Matura's guarantee. |
| Deletion confirmation (`:deleted`) | **Not changed, and must not be.** Matura cannot delete or check data it does not hold. An auto-ready binding still waits in `retiring` for the app's `:deleted` or an operator's vouch. See decision D3. |
| Credentials for platform-managed storage | Not touched: `auto` is refused for `manager: platform`. |
| Events | An app sees `placement.ready` without `placement.provisioned` before it. The contract applies rows by version, so this is harmless, but the contract text must say it. |

### 3.4 What still needs the app's own code

| Case | Why |
|---|---|
| `manager: platform`, any mode | The app must ask for credentials and migrate. For `shared` + `platform` a later step could make this configuration only: credentials as files (`matura bind`, planned in spec §7.9.5) and auto-ready after `provisioned`, because all organisations share one database. Not in this plan's first stages. |
| `schema` and `database` modes | The app must send each request to that organisation's schema or database. |
| `valkey` services | The app must start every key with the binding's `key_prefix`; in shared mode nothing else separates organisations (spec §7.9.6). |
| `celery` services | The tenant header on each task. |
| Deleting an organisation's data | Only the app can do it. |

### 3.5 Alternatives considered

| Alternative | Why not |
|---|---|
| Launcher ignores the binding state for app-managed storage | The binding still says `requested` for ever in the portal, the API and the feed. Hides the problem. |
| Create no binding for `shared` + `app` | The binding is what deletion waits on and what the data page shows. Losing it loses the deletion record. |
| `integration_level` decides readiness | Readiness is a property of a service, not of the app; an app can have one app-kept database and one platform cache. The profile (section 5.4) is still useful for other things. |

## 4. The wider question: where an app needs Matura-specific code today

Read for this table: `docs/spec/03-app-integration-contract.md` (§2, §6, §7, §8, §10), spec §7 and §21,
`docs/adr/0009`, `docs/guide/designing-apps-for-matura.md` §4, and in AgentCanvas `services/matura.py`,
`api/v1/matura.py`, `api/deps.py`, `api/v1/auth.py`, `db/rls.py`, `settings.py`, `web/src/api/auth.ts`.

"Generic component" means something Matura ships once that works for every app: the gateway (P6), a sync process
(P8) or the SDK.

| # | What the app does today | AgentCanvas | Can be configuration | Matura or a generic component can do it | Truly the app's |
|---|---|---|---|---|---|
| 1 | Sign-in with OIDC, code + PKCE | `web/src/api/auth.ts` | Yes, if the app already has a generic OIDC login. Matura already creates the Keycloak client from the manifest | Gateway, for apps with no login | |
| 2 | Verify the token: signature, issuer, audience, expiry | `security/auth.py` | Yes: any JWT library, settings only | Gateway | |
| 3 | Refuse ID tokens (`typ` must be `Bearer`, contract §2.1) | vendored `tokens.py` | No: generic libraries do not check it | Gateway; SDK | |
| 4 | Token lifetime of at most 10 minutes and a required `iat` | none | This is **maturad's** rule for tokens it accepts (spec §21, `MATURA_MAX_TOKEN_LIFETIME`). An app needs nothing unless it applies revocations (row 9) | | |
| 5 | Read `tid`, `wid`, `roles`, `perms`; expand `perms_ref` | `matura.py:322-352` | Partly: if claims can be issued under names the app already reads (P5) | Gateway turns them into headers and always expands `perms_ref` | Mapping permissions to the app's own actions (`role_for`, `matura.py:52`) |
| 6 | Choose or switch the organisation: send `matura_tenant`; honour the launch address `?matura_tenant={tenant}` | `auth.ts` (about 100 lines) | Yes, if the launcher sets the choice before it opens the app (P4) | Gateway | An in-app organisation switcher |
| 7 | Create users and memberships on first request | `matura.py:392-430` | Standard in apps with OIDC login | Sync process | |
| 8 | Change feed and signed webhooks into contract tables | `matura.py:447-495`, `api/v1/matura.py`, vendored `contract.py`, `feed.py`, `signatures.py` | Endpoint and secret: yes (P3) | Sync process writes the tables with no app code (P8); or SCIM push (P7) | Mirroring into the app's own member tables (`recompute`, `matura.py:110-164`) |
| 9 | Refuse stale or revoked tokens | `check_current`, `matura.py:364-389` | Short tokens (5 minutes) already limit the damage with no code | Gateway polls `/revocations` | |
| 10 | Refuse a suspended organisation or a switched-off app | `matura.py:203-263`, `offboarding.py` | Matura already refuses new tokens (`tenant_suspended`, `app_not_enabled`, contract §2.4): access ends within one token lifetime with no code | Gateway | Stopping background work for that organisation |
| 11 | Workspace checks | `matura.py:269-287` | | | Yes, if the app uses workspaces |
| 12 | Separate organisations' data: `tenant_id` columns, row-level security | `db/rls.py`, migrations | **No** | **No** | **Yes, always, in shared mode** |
| 13 | Data placement calls: register, ready, deleted | none | Ready: yes (P0) | | Deleted |
| 14 | Sign-out | OIDC library | Yes: `post_logout_redirect_uris` in the manifest | Gateway | |
| 15 | Links to the portal for member management | `matura.py:299-312` | Yes: a setting | | |
| 16 | Conformance section of the manifest | manifest | Yes, already | The kit runs from outside | |
| 17 | Per-app setup an operator does by hand: webhook endpoint and its secret, app secret for the feed | settings | Yes: declare it in the manifest (P3) | | |

Reading the table: rows 1 to 4, 6, 9, 10 and 14 are a gateway's job. Rows 7 and 8 are a sync component's job. Rows 5
(the mapping), 11 and 12 belong to the app and no configuration removes them.

About half of AgentCanvas's 495 lines mirror Matura's tables into AgentCanvas's own `organization`, `app_user` and
`membership` tables. That mirror exists because AgentCanvas kept its own tables. An app that reads the contract
tables directly, or takes SCIM, does not need it.

## 5. Design options

### 5.1 How other products do it

Sources are listed in section 10. Items I could not confirm from a vendor page are marked there.

| Tier | Products | What the app does | What it cannot give |
|---|---|---|---|
| 1. Proxy that sets plain headers | oauth2-proxy, authentik proxy provider, Entra Application Proxy | Nothing, or reads `X-Forwarded-User`-style headers | The app trusts the network. Anyone who reaches the app around the proxy can be any user. |
| 2. Proxy that also sends a signed assertion | Pomerium, Cloudflare Access, Teleport, Ory Oathkeeper (`id_token` mutator), Envoy `jwt_authn` | Nothing, or verifies one JWT against a JWKS address | Same limits as tier 1 on roles and data, but the app (or a sidecar) can prove where a request came from |
| 3. Standard OIDC or SAML, plus SCIM | Okta Integration Network, Entra gallery | The app implements OIDC login and SCIM `/Users` and `/Groups` once, for every identity provider | Nothing Matura-specific, but the app must already be multi-tenant; Okta requires that for its catalogue |
| 4. Native SDK and events | Matura today, Zitadel Actions | Code | |

Findings that matter for us:

- Keycloak has no proxy of its own any more (Gatekeeper/Louketo ended in 2020) and points to oauth2-proxy and
  `mod_auth_openidc`. Zitadel also documents oauth2-proxy as its answer for apps that cannot change.
- Keycloak's new SCIM API (supported in 26.8) is inbound only. Pushing users to apps would be ours to build.
- Every vendor says the same about tiers 1 and 2: the proxy authenticates; fine-grained permissions and data
  separation stay in the app. Microsoft says so for Application Proxy; authentik notes that domain-level forward auth
  cannot apply per-app rules.
- Header trust has known traps: the app must be unreachable except through the proxy; the proxy must remove incoming
  copies of its own headers; headers with underscores can slip past in CGI/WSGI stacks.

### 5.2 The options for Matura

| Option | What it is | Gives | Gives up | Size |
|---|---|---|---|---|
| (a) `matura-gateway`, Level 0 | A reverse proxy in front of the app. Signs people in, picks the organisation, checks the token and revocations, applies coarse rules from the manifest (path + method → permission), sets `X-Matura-*` headers and passes the access token | Rows 1-4, 6, 9, 10, 14 of section 4 with no app code | The app cannot tell organisations' data apart unless it reads the tenant header. API clients with their own bearer tokens need a pass-through mode. A long-lived websocket outlives a revocation. | L |
| (b) Standard OIDC app + generated configuration | The app keeps its normal OIDC login. The manifest carries the webhook address, claim names and logout address; the launcher sets the organisation | Sign-in by settings only, for apps that already have OIDC | The app still does not know Matura's claims unless they can be mapped to what it reads | M, in parts |
| (c) Middleware per framework | The SDKs' planned `Matura.from_env()` (contract §8): one line to install | Small code, not zero. Best fit for apps we write | Only Python, TypeScript, Go | M |
| (d) Declared profile in the manifest | The manifest says which level the app is at; Matura expects only that | Matura stops waiting for calls the app never makes, and can show customers what is and is not guaranteed for each app | Nothing | S |
| (e) Directory without code | A `matura-sync` process that keeps the contract tables current in the app's database; or SCIM push to apps that have SCIM endpoints (AgentCanvas has one, `api/scim.py`; I did not review how it maps) | Rows 7 and 8 | SCIM has no notion of organisation: one endpoint per organisation is needed | M to L |
| (f) One instance per organisation | The app is single-tenant; each organisation gets its own deployment, behind the gateway | Real data separation with no app code | Cost and operations per organisation; Matura does not deploy apps today | Out of scope; name it in the guide |

### 5.3 No design for the gateway exists yet

`matura-gateway` is named in ADR 0009, contract §10, the design guide §4 and functional requirement IN-4 (sprint M3).
I found no design: no headers specification beyond four names, no session model, no deployment. `docs/plan/02`
and `17` plan Envoy Gateway at the edge for Kubernetes, which is a different thing (the installation's front door,
not a per-app proxy), and the owner's stack is Compose. `docs/plan/25:90` already notes that gateway-level apps have
no way to choose an organisation.

### 5.4 Recommendation

1. **(d) first.** Add an `integration` block to the manifest. It records the profile (`gateway`, `oidc`, `directory`,
   `placement`, which are Levels 0 to 3) and Matura derives from it what to create and what to wait for. P0's `ready`
   setting is the first instance of this idea: Matura adapts to what the app declares.
2. **Move hand-made setup into the manifest (b).** Webhook endpoint, logout address, claim names, and launching with
   the organisation already chosen.
3. **Build our own small `matura-gateway` (a)** in Go, in this repository, on the Go SDK that already has the
   verifier, `Middleware`, `Revocations` and `MyTenants`. Tier 2 from the start: it passes Matura's own access token,
   which any app or sidecar can verify against the realm's keys. Write the design and an ADR before building.
   - Why not adopt oauth2-proxy: one OIDC client per instance, no knowledge of `matura_tenant`, of the `typ` check,
     of `perms_ref` or of revocations; by default it passes the ID token, which the contract tells apps to refuse.
     It is a workable stop-gap for sign-in only, and I do not recommend shipping it as ours.
4. **(c) for our own apps:** finish `from_env()` so that a Matura-aware app is a few lines, not 500.
5. **(e) later,** when a second app needs it.

The minimum an app must have, per profile:

| Profile | The app must | Matura guarantees |
|---|---|---|
| `gateway` | be reachable only through the gateway | only signed-in members holding a role in the app reach it; the organisation and permissions are in headers |
| `oidc` | have a generic OIDC login and check the token | the token names one organisation and the person's permissions there |
| `directory` | also keep the contract tables (itself, or by `matura-sync`) | people and removals arrive within seconds; the feed repairs gaps |
| `placement` | also route to per-organisation storage | storage that only that organisation's credentials reach |

## 6. Tenant isolation: what is true

For an app with no Matura code, in shared mode:

| Matura can guarantee | Matura cannot guarantee |
|---|---|
| Who gets in: only a member of the organisation who holds a role in the app gets a token, or passes the gateway | That the app shows organisation A only A's records. If the app has one set of tables and does not filter by the tenant, every user sees everything |
| That the token or header names exactly one organisation, chosen by the person | That the app applies the permissions it is given. The gateway can refuse by path and method; it cannot see inside a response |
| That a suspended or removed person stops getting tokens: at most one token lifetime (5 minutes) | That the app removes a person's local account, API keys or sessions it issued itself |
| That one app's platform-made credentials cannot reach another app's data (spec §7.9.6) | That an organisation's data is deleted when the organisation is. Only the app, or an operator's word, says so |

Even with full integration, shared Postgres is "only as good as the app's forced policies" (spec §7.9.6). The
conformance kit is the only outside proof: it creates records as A and reads as B through the app's own API.

What to tell customers, in these words or close to them:

- "Matura controls who can sign in to each app, in which organisation, and with which permissions."
- "Keeping organisations' data apart inside an app is the app's work. For each app we state how it is done: tested by
  our conformance kit, separate storage per organisation made by Matura, or one instance per organisation."
- "An app connected only through the gateway is protected at the door. Unless it is listed as conformance-tested or
  runs one instance per organisation, do not put several organisations' confidential data in it."

The portal should show this per app, from the declared profile and the last conformance result (P2).

## 7. Staged plan

Sizes: S up to 2 days, M up to 2 weeks, L more. **P0 and P1 unblock the AgentCanvas tile with no app code** and
should go first; they depend on nothing.

| # | Package | Size | Depends on | Changes | Tests | Risks |
|---|---|---|---|---|---|---|
| **P0** | **Auto-ready for app-kept shared storage** (section 3.2) | S | | `manifest.go`, `bindings.go`; spec §7.2, §7.3, §7.9.2; contract §6, §10 (Level 3 row); functional spec DP-5; `designing-apps-for-matura.md`; `upgrade.md`; changelog. No SQL migration | manifest: default, 422 cases, a stored manifest without the field; `ensureBindings` makes `ready` and emits the events; re-enable after deletion; reconcile repairs `requested` rows and is idempotent; an app that still calls register and `:ready`; launcher shows `ready`; deletion still waits for `:deleted` | An app that relied on the tile waiting; it sets `ready: app`. During a rolling upgrade an old replica still creates `requested`; the reconcile pass fixes it |
| **P1** | **Show what a binding waits for** | S | | Launcher item gains a reason (`waiting-for-app`); a health count and metric for app-managed bindings `requested` longer than an hour (`store/health.go:87` counts platform ones only); operator page: organisations in `deleting` and which app they wait on, with the existing vouch call behind a confirmation | API and portal tests; the metric | None of note |
| P2 | Declared integration profile | S-M | P0 | `integration` block in the manifest; app page and organisation app list show the profile and what is guaranteed; conformance kit reads it; new ADR 0011; contract §10 rewritten around profiles | manifest validation; portal | Naming; keep `tenancy` and `services` meaning what they mean |
| P3 | Webhook endpoint and app credentials from the manifest | M | | `events.webhook_url` in the manifest: applying creates or updates the endpoint (today `POST /admin/v1/apps/{slug}/webhooks`, by hand) and shows the secret once, as for a confidential client | apply, re-apply, rotation, dry run | Secrets shown once: the portal flow must make that hard to miss |
| P4 | Launch with the organisation already chosen | M | a spike first (S) | The tile opens a Matura address that records the chosen organisation for the person's sign-in session and the app's client, then sends the browser to the app's plain address. A standard OIDC app then gets a token for that organisation without sending `matura_tenant` | sign-in tests with the mock IdP; two tabs; refusals | **Not verified** that the Keycloak side can set the choice outside an authorisation request; contract §2.4 says the choice "belongs to the sign-in session and client", which suggests it can. Spike before committing |
| P5 | Claims and logout by configuration | M | P2 | `auth.claims` (issue roles or permissions under a name the app already reads, always inline for the `oidc` profile, no `perms_ref`); `auth.backchannel_logout_uri` set on the client | mapper tests; contract test vectors | Token size; keep the 2 KB aim |
| P6 | `matura-gateway` (Level 0, IN-4) | S design + L build | P2, P4 | Design and ADR first: headers, signed token pass-through, session (encrypted cookie; Valkey optional), organisation chooser, rules in the manifest (`gateway.rules`: path, methods, permission), header stripping, bearer pass-through for API clients, websockets, time-outs. Then `cmd/matura-gateway`, a Compose profile, Helm, guide, a sample app with no auth code | unit; end-to-end with the sample app; the conformance kit run through the gateway; header-spoofing tests (underscore forms, direct access) | Largest item. Security review needed before release |
| P7 | SDK `from_env()` and generic helpers | M | | Python, TypeScript, Go: one call that installs verifier, revocations, webhook receiver and feed loop from settings; move the generic parts of AgentCanvas's `matura.py` (`check_current`, first-request provisioning) into the SDK | SDK suites; conformance | API stability of the SDKs |
| P8 | Directory without code | M-L | P3 | `matura-sync`: a process that keeps the contract tables current in a database it is given (Go `maturapg.Sync` exists). SCIM push to apps is a separate, later decision (D6) | sync suites against Postgres | A second writer in the app's database: needs its own role and clear ownership of the `matura_*` tables |

### 7.1 What AgentCanvas changes

| After | AgentCanvas |
|---|---|
| P0 with the recommended default | Nothing. Optionally one line, `"ready": "auto"`, to say it explicitly |
| P1 | Nothing |
| P3 | One manifest line for its webhook address; the operator stops registering it by hand |
| P4 | Could delete the `matura_tenant` handling in `web/src/api/auth.ts`; not required |
| P7 | Could replace the vendored SDK and about half of `services/matura.py`; not required |
| Any time | **Should** delete an organisation's data on `matura.tenant.deleting` and call `:deleted`. This is real app work that no configuration replaces; until then an operator vouches |

### 7.2 Migrating the running stack

1. Build and deploy maturad with P0 in the usual way (not done as part of this review).
2. With the recommended default: nothing else. Within a few seconds the reconcile pass turns AgentCanvas's
   `requested` bindings to `ready` and writes `placement.ready` to the audit log and the feed.
3. If the owner prefers the explicit setting (D1): add `"ready": "auto"` to AgentCanvas's `matura/manifest.json`,
   then in the portal, signed in as an operator: **Apps → AgentCanvas → Update from manifest**, check that the
   preview shows only `tenancy.ready` added, **Apply changes**. The reconcile pass then repairs the rows.
4. Check: the tile opens; the organisation's data page shows the binding `ready`, "kept by the app".

I did not look at the database, so the report of rows `requested` since 2026-11-27 is taken from the brief.

## 8. Decisions for the owner

| # | Decision | Recommendation | Reason |
|---|---|---|---|
| D1 | Is `auto` the default for `shared` + `app`, or must a manifest ask for it? | Default | The simplest manifest should work. Nothing enforced the old meaning in this case, and apps that still confirm keep working |
| D2 | Name of the setting | `ready: auto \| app`, on `tenancy` and on each service | Short, says who confirms |
| D3 | Deleting an organisation whose app never confirms deletion | Keep waiting; show it to operators with the vouch action (P1). Do not confirm automatically | Matura must not record that data was deleted when nobody said so |
| D4 | Gateway: build our own or adopt oauth2-proxy | Our own, small, in Go, design first | The existing proxies know nothing of organisations, revocations or Matura's token rules |
| D5 | May a gateway-only app in shared mode be offered to several organisations? | Yes, but labelled "protected at the door only" unless it passes the conformance kit | Honest labelling instead of a ban |
| D6 | SCIM push from Matura to apps | Defer until a second app needs it | Large, and SCIM has no organisation concept; `matura-sync` covers our own apps |
| D7 | Show the integration profile and its guarantees to customers in the portal | Yes | It is the honest answer to "is my data separate?" |
| D8 | Order after P0 and P1 | P2, P3, P4, P5, then P6; P7 and P8 as capacity allows | Each step removes hand work for every later app; the gateway needs P2 and P4 |

## 9. What I could not verify

- The Keycloak token mapper's code: that sign-in does not depend on the binding's state, and that P4 is possible.
- The database rows; the running stack. Nothing was run.
- The portal's built pages for bindings; I searched `web/src` for the vouch call and found none.
- AgentCanvas's SCIM implementation beyond its header comment.
- Some product facts, marked below.

## 10. Sources for section 5.1

Fetched 2026-12-02. "Unverified" means I did not confirm it on a vendor page.

| Product | Source |
|---|---|
| oauth2-proxy: modes, headers, header stripping, sessions | https://oauth2-proxy.github.io/oauth2-proxy/configuration/overview , https://oauth2-proxy.github.io/oauth2-proxy/configuration/integrations/nginx , https://github.com/oauth2-proxy/oauth2-proxy . Unverified: the `GAP-Signature` header in the current release; back-channel logout support |
| Pomerium: signed assertion, JWKS, identity headers | https://www.pomerium.com/docs/capabilities/getting-users-identity , https://www.pomerium.com/docs/reference/routes/pass-identity-headers-per-route . Unverified: licence split, policy language details |
| authentik: proxy provider, headers, SCIM push | https://docs.goauthentik.io/add-secure-apps/providers/proxy/ , https://docs.goauthentik.io/add-secure-apps/providers/proxy/header_authentication/ , https://docs.goauthentik.io/add-secure-apps/providers/scim/ . Unverified: an `X-authentik-jwt` header |
| Keycloak: Louketo ended; recommended libraries; SCIM API inbound | https://www.keycloak.org/2020/08/sunsetting-louketo-project.adoc , https://www.keycloak.org/securing-apps/overview , https://www.keycloak.org/2026/10/keycloak-2680-released |
| Cloudflare Access: validate the assertion at the origin | https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/authorization-cookie/validating-json/ |
| Okta catalogue prerequisites | https://developer.okta.com/docs/guides/submit-app-prereq/main/ |
| Entra: app roles, SCIM, Application Proxy headers | https://learn.microsoft.com/en-us/entra/identity-platform/howto-add-app-roles-in-apps , https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups , https://learn.microsoft.com/en-us/entra/identity/app-proxy/application-proxy-configure-single-sign-on-with-headers |
| Zitadel: claims, Actions v2, oauth2-proxy guide | https://zitadel.com/docs/apis/openidoauth/claims , https://zitadel.com/docs/guides/integrate/actions/migrate-from-v1 , https://zitadel.com/docs/examples/identity-proxy/oauth2-proxy |
| Ory Oathkeeper: mutators; 2026 advisory | https://www.ory.com/docs/oathkeeper/pipeline/mutator , https://nvd.nist.gov/vuln/detail/CVE-2026-33494 . Kratos not researched |
| Teleport: JWT assertion header | https://goteleport.com/docs/enroll-resources/application-access/jwt/introduction/ |
| Envoy, Envoy Gateway, Traefik, mod_auth_openidc | https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/http/jwt_authn/v3/config.proto , https://gateway.envoyproxy.io/docs/tasks/security/jwt-claim-authorization , https://doc.traefik.io/traefik/reference/routing-configuration/http/middlewares/forwardauth/ , https://doc.traefik.io/traefik/security/header-underscores/ , https://github.com/OpenIDC/mod_auth_openidc/blob/master/auth_openidc.conf |
| Shared Signals, CAEP, RISC final | https://openid.net/press-release-openid-foundation-finalizes-global-standards-for-real-time-identity-security/ |
