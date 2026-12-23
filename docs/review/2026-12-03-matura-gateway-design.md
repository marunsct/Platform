# `matura-gateway`: design (P6, Level 0, IN-4)

*2026-12-03 · design for package P6 of [plug-and-play](2026-12-02-plug-and-play.md) §7 · decision record:
[ADR 0013](../adr/0013-matura-gateway.md) · branch `launch-readiness` · read-only: nothing was built or run.*

Marks: **[C]** read in this repository's code or documents; **[S]** read in a primary source on 2026-12-03;
**[J]** my judgement or behaviour I expect and did not run (each has a test in section 17).

## 1. Short answers

| Question | Answer |
|---|---|
| What is it? | A small reverse proxy, in Go, placed in front of **one app**. It signs people in with the app's own Keycloak client, keeps them in one organisation, checks every request, and forwards it with `X-Matura-*` headers and Matura's access token |
| What does an app need to change? | Nothing in code. It must be reachable only through the gateway. To keep organisations apart it must read `X-Matura-Tenant` (or be run once per organisation) |
| What is it built on? | The Go SDK: `Verifier` (signature, issuer, audience, access tokens only), `Revocations` with `Poll`, `Principal.Expand` for `perms_ref`, `MyTenants`, the HMAC code of `signatures.go` **[C]** `sdk/go` |
| Sessions? | An encrypted cookie. One replica without a store; any number with Valkey |
| Organisation? | Matura's own chooser page in Keycloak; the portal's launch (P4); a switch address. The gateway draws no chooser |
| Rules? | In the manifest, `gateway.rules`: path, methods, and a permission, "member" or "public" |
| What can it not do? | Keep two organisations' records apart inside the app, or check what a response contains (section 15) |
| Size | L: about 6 weeks in 8 packages (section 18); useful from the third |

## 2. Where it sits

```
browser / API client ──TLS──> ingress or web server ──> matura-gateway ──> app (private address)
                                                          │   ├── Keycloak: sign-in, token, sign-out (the app's client)
                                                          │   └── maturad: rules and roles, revocations, organisations
                                                          └── Valkey (optional): sessions
```

- One gateway per app. Its client id is the app's client id, so tokens have the audience the app's tokens have
  everywhere else in Matura. The client is confidential, standard flow, PKCE `S256`.
- It is not the installation's front door. Envoy Gateway or an ingress (plans 02 and 17) may sit in front of it.
- First release: a reverse proxy only. A forward-auth mode (an answer for nginx `auth_request`, Traefik
  `forwardAuth`, Envoy `ext_authz`) is a later mode of the same binary (ADR 0013, alternatives).
- Out of scope for the first release: gRPC, HTTP/3, TCP.

## 3. One request, step by step

1. **Refuse malformed requests** (Go's server already refuses invalid header names and conflicting lengths).
2. **Normalise the path** (section 7.2); refuse what cannot be normalised (400).
3. **Strip** every header and trailer the gateway owns (section 4.3) and its own cookies from `Cookie`.
4. **Reserved path** `/_matura/…`? The gateway answers itself (section 11).
5. **Find the caller**: a bearer token (section 8), else the session cookie (section 5), else nobody.
6. **Find the rule** (section 7): first match by path and method, else the default.
7. **Decide**: public passes; nobody signed in gets a redirect to sign-in (a page navigation) or `401` (anything
   else); a caller without the permission gets `403`.
8. **Refresh** the access token when it has less than 30 seconds left; a refusal ends the session (section 5.4).
9. **Set** the headers (section 4.1), the token (4.5) and the signature (4.4).
10. **Forward**, stream the answer back, and close long-lived connections when the session ends (section 9).

## 4. Headers specification

### 4.1 What the gateway sets

Every header below is set on every forwarded request of a signed-in caller, also when its value is empty, so that
an app never sees a value left by someone else.

| Header | Value | From |
|---|---|---|
| `X-Matura-User` | the person's id (UUID) | `sub` |
| `X-Matura-Email` | email address; empty unless verified | `email`, `email_verified` |
| `X-Matura-Name` | display name, UTF-8 percent-encoded (RFC 3986) | `name` |
| `X-Matura-Tenant` | organisation id (UUID) | `tid` |
| `X-Matura-Tenant-Slug` | organisation address name | `tenant` |
| `X-Matura-Workspace` | workspace id, or empty | `wid` |
| `X-Matura-Tenant-Roles` | comma-separated | `troles` |
| `X-Matura-Roles` | the app's roles of the caller here, comma-separated | `roles` |
| `X-Matura-Perms` | permissions, comma-separated; `*` for full access. **Always expanded**: `perms_ref` is resolved from the app's roles | `perms`, or `roles` through the role table |
| `X-Matura-Kind` | `human`, `service` or `agent` | `kind` |
| `X-Matura-Actor` | for a delegated token, the agent's id; else empty | `act.sub` |
| `X-Matura-MFA` | `true` or `false` | `acr` |
| `X-Matura-Signature` | `t=<unix>,v1=<hex>` (section 4.4); only when a header secret is configured | |
| `Authorization` | `Bearer <access token>` (section 4.5) | |

Rules for values:

- ASCII only. A value with a control character, a comma inside a list item, or a line break is never forwarded: the
  request is refused (`502`) and logged. Role and permission names are checked by maturad when the manifest is
  applied **[C]** `internal/store/manifest.go`; this is the second fence.
- A request on a `public` rule with nobody signed in carries **none** of these headers (they were stripped), and
  `Authorization` is removed unless the rule says `authorization: keep`.
- `X-Matura-Perms` longer than 16 KB: the request is refused (`502`) and logged, and the gateway's start-up check
  warns when the app's largest role could reach that. The gateway never shortens a permission list.

**Mapped headers.** For an app that already reads other names (`X-Forwarded-User`, `Remote-User`,
`X-WEBAUTH-USER`), the manifest may add them: `gateway.headers: {"X-Forwarded-Email": "email"}`. Sources are a fixed
list: `sub`, `email`, `name`, `tenant_id`, `tenant_slug`, `workspace_id`, `roles`, `perms`, `tenant_roles`. Mapped
names are stripped and set under the same rules. maturad refuses names that would break the request (`Host`,
`Cookie`, `Authorization`, `Content-*`, `Transfer-Encoding`, `Connection`, `Upgrade` and the like).

### 4.2 What the contract already said

Contract §10 names `X-Matura-User`, `X-Matura-Tenant`, `X-Matura-Roles`, `X-Matura-Perms` "and the token" **[C]**.
These keep their meaning. The rest is new and goes into the contract with package G6.

### 4.3 Stripping

Before anything else reads the request, the gateway removes:

| What | Rule |
|---|---|
| Its own headers in any spelling | Take the header name, keep only letters and digits, lower-case it. Remove the header when the result starts with `xmatura`. This covers `X-Matura-User`, `x_matura_user`, `X_MATURA_USER`, `X.Matura.User`. CGI, WSGI and PHP turn `-` into `_` and upper-case names, so `X_Matura_User` and `X-Matura-User` are the same variable to the app (plug-and-play §5.1; the Traefik note in its sources) |
| Mapped headers | The same comparison against each mapped name |
| Every value | All values of a removed name, not only the first |
| Trailers | The same rule on declared and received trailers |
| The `Connection` trick | A client can send `Connection: X-Matura-Tenant` so that a proxy drops the header the gateway sets. The gateway uses `ReverseProxy.Rewrite`, for which hop-by-hop headers are removed **before** the gateway sets its own; with the older `Director` they are removed after **[S]** |
| `Authorization` | Replaced by the caller's Matura token on signed-in requests; on public rules removed unless kept |
| `Forwarded`, `X-Forwarded-*` | Removed and set again from the connection, unless the peer is in `MATURA_GATEWAY_TRUSTED_PROXIES` **[S]** (`Rewrite` removes them; `SetXForwarded` sets them) |
| The gateway's cookies | `__Host-matura-gw*` are cut out of `Cookie`; the app never sees the sealed session |

An option, default off, removes **every** request header whose name has an underscore, as nginx does by default.

Each stripped identity header is counted (`matura_gateway_stripped_headers_total{name}`) and logged at a limited
rate: a non-zero count means someone is trying, or a proxy in front adds what it should not.

### 4.4 The request signature

For apps that have no JWT library but can compute an HMAC. Same format and rule as the event signature of contract
§10.2, so one recipe serves both:

```
X-Matura-Signature: t=<unix seconds>,v1=<hex>[,v1=<hex>]
v1 = hex(HMAC-SHA256(secret, t + "." + METHOD + "." + path-and-query + "\n" + lines))
lines = for each X-Matura-* header the gateway set, except the signature, sorted by lower-case name:
        lower-case name + ":" + value + "\n"
```

- The app accepts when `t` is within 300 seconds and any `v1` matches (two during a rotation of the secret).
- Because the gateway strips every other `X-Matura-*` header, the app signs exactly the ones it received.
- It covers the method, the path and the identity. It does **not** cover the body or other headers. It proves "the
  gateway sent a request for this person, organisation, method and path within five minutes"; someone who can
  already reach the app directly and saw such a request could replay it with another body in that time. The token
  (4.5) has the same limit. Network protection (4.6) is what closes it.
- Test vectors go into `docs/contract/test-vectors.json` (a `gateway` section).

### 4.5 The token (tier 2)

The gateway forwards Matura's own access token as `Authorization: Bearer …`: at most 5 minutes old, audience the
app's client id, `typ` `Bearer`. An app or a sidecar verifies it with any JWT library against the realm's keys
(contract §10.1) and then needs to trust no header at all. It is the token an app's backend sends to
`GET /v1/me/tenants`.

`MATURA_GATEWAY_TOKEN_HEADER` moves it to another header (for example `X-Matura-Access-Token`) for an app that
uses `Authorization` for its own purposes; that name is stripped like the others.

The gateway never forwards the ID token or the refresh token.

### 4.6 Direct-access protection

Headers mean nothing if the app can be reached around the gateway. In order of strength:

| Measure | How | Who does it |
|---|---|---|
| **Network** (required) | The app listens only where the gateway can reach it: no published port in Compose; in Kubernetes the app binds `127.0.0.1` with the gateway as a container of the same pod, or a `NetworkPolicy` that admits only the gateway's pods | the operator; the Compose profile and the chart do it by default |
| **Token check** (recommended) | The app or a sidecar verifies the bearer token | configuration of a JWT library |
| **Signature check** | The app compares `X-Matura-Signature` | about ten lines, any language |
| **mTLS to the app** (optional) | The gateway presents a client certificate (`MATURA_GATEWAY_UPSTREAM_CLIENT_CERT`); the app's web server requires it | the operator |

The gateway cannot detect that an app is reachable directly. The guide must say so in its first paragraph, and the
conformance kit gets a probe for it (section 17, test H9).

### 4.7 Towards the browser

- The gateway adds nothing to the app's answers except `Set-Cookie` for its own session.
- Its own pages (`/_matura/…`, refusals) carry `Cache-Control: no-store`, `X-Frame-Options: DENY`,
  `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'`, `Referrer-Policy: no-referrer`.

## 5. Session model

### 5.1 The cookie

| Property | Value |
|---|---|
| Name | `__Host-matura-gw` (so: `Secure`, `Path=/`, no `Domain`); `matura-gw` only with `MATURA_GATEWAY_INSECURE_DEV=true` on `http://localhost` |
| Attributes | `HttpOnly`, `Secure`, `SameSite=Lax`, no `Max-Age` (ends with the browser session; Keycloak's limits end it sooner) |
| Sealing | XChaCha20-Poly1305 with a key from `MATURA_GATEWAY_COOKIE_KEYS` (32 bytes each; the first seals, all open, for rotation). The cookie name and the app's client id are the additional data, so a cookie of one gateway opens in no other |
| Content, cookie-only mode | version, session id (random, 128 bits), `sub`, `sid`, `tid`, the refresh token, created-at. About 1.6 KB **[J]** |
| Content, Valkey mode | version, session id, a 32-byte data key. About 150 bytes |

The access token is **not** in the cookie. Each process keeps, per session id, the current access token and its
verified principal in memory.

### 5.2 Cookie-only mode: one replica

The realm rotates refresh tokens and refuses a used one **[C]** (`revokeRefreshToken: true`,
`refreshTokenMaxReuse: 0`). So:

- refreshes are single-flight per session;
- the request that refreshed answers with a new cookie; requests that arrive in the next 60 seconds with the old
  cookie are matched by a hash of the old refresh token to the new state, served, and given the new cookie too;
- two replicas would each refresh with the same token, and one would be refused. **Cookie-only mode therefore runs
  as one replica.** The gateway says so in its start-up log but cannot see a second replica itself; the chart
  refuses `replicas > 1` without Valkey.

Known edge **[J]**: if the answer that carried the new cookie never reached the browser (the tab was closed
mid-request) and the gateway restarts within the same minutes, the browser holds a used refresh token. The next
request is refused by Keycloak and the person is sent to sign in, which is silent while the Keycloak session lives.
Valkey mode does not have this edge.

### 5.3 Valkey mode: any number of replicas

- `gw:{app}:s:{session id}` holds the state (refresh token, access token, ID token, identity), sealed with the data
  key that only the cookie carries. Someone who reads Valkey learns no token.
- A refresh takes `SET gw:{app}:l:{session id} NX PX 5000`; the others wait for the new state.
- `gw:{app}:k:{sid}` lists the session ids of a Keycloak session, for back-channel sign-out.
- TTL: the refresh token's expiry.
- The Valkey is one the operator registers; the gateway's login needs only the prefix `gw:{app}:`
  (`internal/valkeyacl` makes such logins for app bindings **[C]**; whether the gateway gets its own binding is open
  question 4).

### 5.4 Life of a session

| Event | What happens |
|---|---|
| Sign-in | Code flow with PKCE and `state`; the attempt's `state`, verifier and return path are in a sealed cookie of their own (`__Host-matura-gw-a-<8 hex>`, 10 minutes, at most 4 at a time). The access token is verified with `Verifier` before a session exists. A new session id every time |
| Each request | The cached principal is checked against `Revocations` (kept current by `Poll`, 5 seconds). A covered session ends at once |
| Token nearly expired | Refresh with `matura_tenant=<the session's tid>` (contract §2.4, "Several tabs"). The answer is verified; **a `tid` other than the session's ends the session** |
| Refresh refused | `access_denied` with `not_a_member`, `tenant_suspended`, `tenant_pending_deletion`, `app_not_enabled`, `user_inactive`: the session ends and the gateway's page says why. `mfa_required`: redirect with `acr_values=2&matura_tenant=<slug>`. `session_expired` or an invalid refresh token: sign in again. After one refused attempt the gateway shows the refusal and does not redirect again (contract §2.4) |
| Keycloak or maturad unreachable | The session is kept. Requests are served while the access token is valid (at most 5 minutes), then answered `503` with `Retry-After`, as `Middleware` does for missing keys **[C]** `sdk/go/http.go`. An outage signs nobody out |
| Idle | The gateway has no idle timer. It refreshes only when a request needs it, so Keycloak's idle time (30 minutes in the realm file) and the organisation's own session limits (`session_expired`) apply unchanged |
| Sign-out | `POST /_matura/sign-out` ends the session and sends the browser to Keycloak's end-session address. In Valkey mode with the ID token as hint; in cookie-only mode with `client_id`, where Keycloak asks the person to confirm **[J]** |
| Back-channel sign-out | `POST /_matura/backchannel-logout` verifies the logout token (a new SDK function; the `Verifier` refuses logout tokens by design) and ends every session of that `sid`: by the index in Valkey mode, by an in-memory list of ended `sid`s (15 minutes) in cookie-only mode |

### 5.5 How fast access ends

| Cause | Ends within |
|---|---|
| A revocation in Matura (person removed, suspended, session ended, consent withdrawn) | the poll interval, 5 seconds; while maturad cannot be reached, at the next refresh, at most 5 minutes (contract §2.2: revocation is fail-open). `MATURA_GATEWAY_REVOCATIONS=strict` refuses requests once the list is older than 60 seconds |
| Role or permission change | the next refresh: at most 5 minutes |
| Organisation suspended, app switched off | the next refresh, or sooner by a revocation if Matura issues one |
| Sign-out elsewhere | at once with back-channel sign-out; else the next refresh |

## 6. Choosing the organisation

The gateway asks Keycloak; it draws no list.

| Situation | What the gateway sends | Result |
|---|---|---|
| First request, no session | An authorisation request **without** `matura_tenant` | One organisation: that one. Several: the organisation the portal's launch recorded (P4), else the one chosen earlier in this sign-in session, else Matura's page **[C]** `MaturaOrganisationChooser.decide` |
| The portal's tile | The manifest's `launch.url` is `https://<app>/_matura/launch` (optionally `?rd=/path`). The gateway starts an authorisation request without `matura_tenant` **whether or not it holds a session** | The recorded organisation, with no page. Same organisation as the session: tokens are replaced, the session stays. Another: a new session; the old one is dropped |
| "Switch organisation" | `GET /_matura/switch` sends `matura_tenant=@choose` | Matura's page, always |
| An app with its own switcher | `POST /_matura/switch` with `tenant=<slug>` and the token from `/_matura/me`: a refresh with `matura_tenant=<slug>`, no redirect | A new session for that organisation, or the refusal as JSON; the old session keeps working after a refusal |
| One instance per organisation | `MATURA_GATEWAY_TENANT=<tenant id>`: every authorisation request and refresh names it; every other `tid` is refused | The instance serves one organisation only: real separation with no app code (plug-and-play §5.2, option f) |

**Why launch sends no organisation.** A link is not proof of intent. If `/_matura/launch?tenant=b` switched, anyone
could move a signed-in person to B with a link, and their next upload would land in B. With P4 the only thing that
moves a session silently is a record that maturad wrote for this person and this sign-in session after a click in
the portal ([launch spike](2026-12-03-launch-with-organisation.md) §5.2). A forged link to `/_matura/launch` only
repeats the current choice.

**One organisation per browser and app.** A cookie is shared by all tabs. After a switch every tab is in the new
organisation, and a form opened before the switch is sent in the new one. The gateway cannot see which page a
request came from. The guide says this in plain words; an app that needs two organisations side by side needs its
own code (Level 1) or separate addresses per organisation.

`GET /_matura/me` (same origin, `no-store`) gives a page of the app the person, the organisation, the roles, the
switch and sign-out addresses and a token for the two POST routes, so that even an unchanged app can get a small
"which organisation am I in" banner through a few lines of front-end code. `GET /_matura/organisations` gives the
list from `MyTenants`. Both are optional for the app.

## 7. Rules

### 7.1 In the manifest

```json
"gateway": {
  "default": "member",
  "rules": [
    { "path": "/healthz",        "methods": ["GET"],            "allow": "public" },
    { "path": "/hooks/**",                                       "allow": "public", "authorization": "keep" },
    { "path": "/admin/**",                                       "permission": "settings.manage", "mfa": true },
    { "path": "/api/runs/**",    "methods": ["POST", "DELETE"], "permission": "run.start" },
    { "path": "/api/**",         "methods": ["GET", "HEAD"],    "permission": ["run.read", "run.start"] }
  ],
  "headers": { "X-Forwarded-Email": "email" }
}
```

| Field | Meaning |
|---|---|
| `path` | Exact; `*` is one segment; a final `/**` is everything below (and the path itself). Compared with the normalised path, case-sensitive |
| `methods` | Upper-case list; absent means all. A websocket upgrade is a `GET` |
| `permission` | One name or a list (any of them). The caller's `perms` must hold one, or `*` |
| `allow` | `member`: signed in and holding at least one role in the app. `public`: no sign-in; identity headers are set when a valid session or token happens to be there, never asked for |
| `mfa` | `true`: the token must have `acr` `"2"`; a browser is sent to step up (`acr_values=2`), an API client gets `403` |
| `authorization` | `keep` on a public rule: the caller's own `Authorization` header goes to the app (webhook receivers, an app's own API keys) |
| `default` | For a request no rule matches: `member` (default) or `deny` |

First match wins, top to bottom. At most 200 rules. Exactly one of `permission` and `allow` per rule.

maturad checks the section when the manifest is applied: patterns are well-formed and start with `/`; none starts
with the reserved prefix; methods are known; every permission is in the app's catalogue; a rule that an earlier rule
hides completely is a warning in the dry run. The portal shows the rules on the app's page, because they are part
of what an organisation is told about the app.

A member with no role in the app gets a token with empty `roles` and `perms` (contract §2, "Who holds which role").
With `default: member` the gateway answers `403` with a page that says whom to ask. That is the "door".

### 7.2 Path normalisation

One path is matched and the same path is forwarded, so that the gateway and the app cannot read it differently:

- refuse (`400`) a path with `%00`, an encoded slash or backslash (`%2f`, `%5c`), a backslash, or invalid
  percent-encoding;
- decode percent-encoded unreserved characters; resolve `.` and `..`; collapse repeated slashes;
- forward the result. The query is not interpreted.

An app that needs encoded slashes cannot be put behind the first release.

### 7.3 Preflight

A CORS preflight carries no cookie. `OPTIONS` with `Access-Control-Request-Method` is forwarded without identity,
stripped, unless the rules name `OPTIONS` themselves.

### 7.4 Where the gateway gets the rules

`GET /v1/apps/{app}/gateway` on maturad, with the app's client credentials (as `…/revocations`): the `gateway`
section, the app's roles with their permissions (for `perms_ref`; roles are per app, not per organisation **[C]**
contract §3, `matura_app_role`), and a version. The gateway polls every 30 seconds with `If-None-Match`, keeps the
last good answer, and does not start serving until it has one. `MATURA_GATEWAY_RULES_FILE` gives the same document
from a file, for tests and for a site that wants rules fixed at deployment.

## 8. API clients: bearer pass-through

A request with `Authorization: Bearer <JWT>`:

- is verified with the same `Verifier` and `Revocations` (audience: the app's client id; access tokens only);
- **valid**: the cookie, if any, is ignored; rules apply; headers are set; the token is forwarded unchanged. Service
  accounts and agents come this way; `X-Matura-Kind` and `X-Matura-Actor` say what they are;
- **invalid**: `401` with `WWW-Authenticate: Bearer` and a problem document. No redirect, no fallback to the cookie;
- with `MATURA_GATEWAY_TENANT` set: a token for another organisation is `403`.

A bearer value that is not a JWT (an app's own API key) is treated as invalid unless the matched rule is `public`
with `authorization: keep`; then the app decides, and gets no identity headers.

Who is redirected and who gets `401`: a `GET` with `Sec-Fetch-Mode: navigate` (or, without those headers, an
`Accept` that names `text/html`) is a page navigation and is redirected to sign-in. Everything else gets `401` with
`Matura-Sign-In: /_matura/sign-in?rd=…`, so that a script can send the page there.

## 9. Websockets and streams

- Upgrades pass through `ReverseProxy`. The handshake is an ordinary `GET`: session or bearer token, rules, headers.
- A cookie-authenticated upgrade must have an `Origin` equal to the gateway's public origin (or one listed in
  `MATURA_GATEWAY_ALLOWED_ORIGINS`); else `403`.
- **A long-lived connection must not outlive its session.** Each upgraded or streaming request runs under a context
  the gateway can cancel. It is cancelled when: a revocation covers the session; a refresh is refused; the session
  signs out, also by back channel; the organisation is switched; or the connection is older than
  `MATURA_GATEWAY_STREAM_MAX_AGE` (default 12 hours). While connections are open the gateway keeps the session's
  token fresh every 4 minutes, so that removals are noticed although no new request arrives. Cancelling closes the
  connection without a websocket close frame; clients reconnect and meet the gateway's refusal **[J]** (that
  cancelling the request context closes an upgraded connection in `ReverseProxy` is test W3).
- Server-sent events and long polls: `FlushInterval: -1`, the same cancellation.
- The headers are set once, at the handshake. A role change during a connection does not reach the app until the
  next connection; the maximum age bounds it.

## 10. Time-outs and limits

| What | Default | Setting |
|---|---|---|
| Reading request headers | 10 s | `MATURA_GATEWAY_READ_HEADER_TIMEOUT` |
| Request headers size | 64 KB | `…_MAX_HEADER_BYTES` |
| Request body | no limit, streamed | `…_MAX_BODY_BYTES` |
| Connecting to the app | 5 s | `…_UPSTREAM_DIAL_TIMEOUT` |
| The app's first answer byte | 60 s | `…_UPSTREAM_HEADER_TIMEOUT` |
| Idle keep-alive, both sides | 90 s | `…_IDLE_TIMEOUT` |
| Whole request | none (streams) | |
| Stream or websocket age | 12 h | `…_STREAM_MAX_AGE` |
| Token and sign-out calls to Keycloak | 5 s | `…_IDP_TIMEOUT` |
| Refresh before expiry | 30 s | fixed |
| Sign-in attempt | 10 min | fixed |
| Revocation poll | 5 s | `…_REVOCATIONS_POLL` |
| Rules poll | 30 s | fixed |
| Shutdown | 30 s for open requests; streams are closed | `…_SHUTDOWN_TIMEOUT` |

Upstream errors: no answer in time `504`, cannot connect `502`, with the gateway's plain page for navigations and
a problem document otherwise. The gateway does not retry.

## 11. Reserved paths

The prefix is `/_matura/` (`MATURA_GATEWAY_PREFIX`; not `/.matura/`, because many web servers refuse paths that
start with a dot). No rule can match it and nothing below it reaches the app.

| Path | Method | Purpose |
|---|---|---|
| `/_matura/sign-in?rd=` | GET | start a sign-in; `rd` must be a path on this origin (one leading `/`, no `//`, no backslash) |
| `/_matura/callback` | GET | the redirect URI |
| `/_matura/launch?rd=` | GET | the portal's tile (section 6) |
| `/_matura/switch` | GET, POST | section 6 |
| `/_matura/sign-out` | POST; GET shows a page with the button | section 5.4 |
| `/_matura/backchannel-logout` | POST | from Keycloak |
| `/_matura/me`, `/_matura/organisations` | GET | section 6 |
| `/_matura/healthz` | GET | `200` when the process serves; details only on the admin listener |

A second listener (`MATURA_GATEWAY_ADMIN_LISTEN`, default `127.0.0.1:9091`) has `/readyz` (rules loaded, keys
loaded, Valkey reachable) and `/metrics`.

## 12. Configuration

Deployment-specific values are environment variables (each secret also as `…_FILE`); what describes the app is in
the manifest.

| Variable | Meaning |
|---|---|
| `MATURA_URL`, `MATURA_ISSUER` | maturad and the realm, as for the SDKs |
| `MATURA_APP`, `MATURA_CLIENT_ID`, `MATURA_CLIENT_SECRET` | the app's slug and its client |
| `MATURA_GATEWAY_UPSTREAM` | the app, e.g. `http://127.0.0.1:8000` |
| `MATURA_GATEWAY_PUBLIC_URL` | the address people use. Redirect URIs and the origin check come from here, never from the `Host` header |
| `MATURA_GATEWAY_LISTEN` | default `:8080` |
| `MATURA_GATEWAY_COOKIE_KEYS` | one or more 32-byte keys, base64 |
| `MATURA_GATEWAY_HEADER_SECRET` | one or two secrets for `X-Matura-Signature`; unset: no signature |
| `MATURA_GATEWAY_VALKEY_URL` | unset: cookie-only mode |
| `MATURA_GATEWAY_TRUSTED_PROXIES` | CIDRs whose `X-Forwarded-*` are kept |
| `MATURA_GATEWAY_TENANT` | serve one organisation only |
| `MATURA_GATEWAY_UPSTREAM_HOST` | `preserve` (default: the app sees the public host) or `upstream` |

The Keycloak client needs: confidential; redirect URI `<public URL>/_matura/callback`; post-logout redirect
`<public URL>/`; back-channel logout address `<public URL>/_matura/backchannel-logout` (P5's
`auth.backchannel_logout_uri`). All of it is in the manifest's `auth` section today; the integration block can
derive it from one address.

## 13. Deployment

**Image.** A second target in the existing `Dockerfile`: static binary, distroless, non-root, read-only root file
system, no shell. Released and signed with maturad.

**Compose.** A profile `gateway` in `deploy/compose/compose.yaml` with two services: `sample-noauth` (a small app
with no authentication code that prints the headers it receives and keeps a list of notes per `X-Matura-Tenant`;
no published port) and `sample-gateway` (published port `MATURA_COMPOSE_GATEWAY_PORT`). It uses the stack's
Keycloak and maturad, cookie-only mode; with `--profile valkey` also the store. This is the acceptance test of
IN-4: "a sample app with no auth code gets sign-in and tenants through the gateway" **[C]** functional
specification. A guide section shows the same two services for an operator's own app.

**Kubernetes.** A small chart of its own, `deploy/helm/matura-gateway`, one release per app, because the gateway
belongs to the app's deployment, not to Matura's:

- mode `sidecar` (recommended): the chart gives a container and a `Service` to add to the app's pod; the app binds
  `127.0.0.1`;
- mode `standalone`: a `Deployment`, `Service`, and a `NetworkPolicy` for the app's pods that admits only the
  gateway;
- `replicas: 1` unless `valkey.url` is set (the template fails otherwise); `PodDisruptionBudget` and anti-affinity
  with Valkey;
- secrets from an existing `Secret`; the chart never creates keys;
- probes on the admin listener; `ServiceMonitor` optional.

Matura's own chart gets nothing but a note in `NOTES.txt` and the guide.

## 14. How it combines with the rest

| With | How |
|---|---|
| **P4, launch** | `launch.url` is `/_matura/launch`; the recorded choice decides the organisation (section 6). P6 depends on P4 for a silent, unforgeable launch. Without P4 the gateway still works: the tile leads to Matura's chooser page |
| **The integration block (P2)** | An app whose integration block says profile `gateway` must have a `gateway` section (it may be empty: default `member`), gets a confidential client, and may have its redirect, sign-out and launch addresses derived. For any other profile the `gateway` section is refused or ignored: the builder of that package decides, this design only needs the profile to be readable from the stored manifest |
| **P5, claims and logout** | The gateway needs `auth.backchannel_logout_uri`. It does not need claim renaming: mapped headers do that job |
| **P0, auto-ready** | A gateway-only app keeps its organisations in its own storage: `shared` and `app`, ready automatically |
| **Isolation levels** | An app with profile `gateway` and nothing else is **Door only** (`docs/guide/isolation-levels.md`). It moves up by the same steps as any app: the conformance kit run through the gateway, a data map, or `MATURA_GATEWAY_TENANT` with one instance per organisation |
| **Conformance kit** | Runs against the gateway's address with the kit's test issuer as the gateway's issuer (`MATURA_ISSUER`, a static key set). The kit's bearer tokens pass through section 8; it creates records as A and reads as B |
| **Directory (Level 2)** | Not the gateway's job. An app that lists people still needs the contract tables or `matura-sync` (P8) |
| **Audit** | Sign-ins and refusals at the token are in Matura's audit log already (Keycloak events). Refusals by a rule are in the gateway's log and metrics only (open question 5) |

## 15. What it cannot guarantee

Say these to customers and in the guide, close to these words:

1. **It does not separate organisations' data inside the app.** The gateway tells the app which organisation a
   request is for. If the app ignores `X-Matura-Tenant` and keeps one set of records, every signed-in member of every
   organisation sees all of them.
2. **It does not check what an answer contains.** Rules are by path and method. A list endpoint that returns other
   people's records passes.
3. **It does not apply fine-grained permissions.** "May edit this document" is the app's decision.
4. **It does not protect an app that can be reached around it.**
5. **It does not end what the app itself issued**: local accounts, API keys, sessions of the app's own.
6. **It does not delete data.** Removing an organisation still waits for the app's `:deleted` or an operator's word.
7. **It keeps one organisation per browser and app at a time**, and a page opened before a switch acts in the new
   organisation.
8. **A websocket's identity is fixed at its handshake**; the gateway closes it when access ends, but cannot change
   it.
9. **Revocation is as fast as the gateway hears of it**: 5 seconds normally, 5 minutes at worst (strict mode: 60
   seconds, then refusal).
10. **It does not replace the app's own CSRF protection.** `SameSite=Lax` stops cross-site POSTs with the session;
    same-site pages and `GET`s that change things remain the app's concern.

## 16. Comparison with oauth2-proxy and Envoy

Only as argued in plug-and-play §5.1 and §5.4; no new research.

| | oauth2-proxy | Envoy `jwt_authn` / Envoy Gateway | `matura-gateway` |
|---|---|---|---|
| Browser session | yes | no | yes |
| One organisation per session, chosen and kept | no notion of it | no | yes |
| Refuses ID tokens; forwards the access token | forwards the ID token by default | verifies what it is given | yes |
| `perms_ref` expanded | no | no | yes |
| Matura's revocations | no | no | yes |
| Rules by Matura permission, from the manifest | no | claim matching, configured apart | yes |
| Follows the portal's launch | no | no | yes |

oauth2-proxy stays a workable stop-gap for sign-in only. Envoy is the installation's front door and can stand in
front of the gateway.

## 17. Tests

**Header spoofing (suite H, runs in CI against the built binary and an echo app; each case as a browser session,
as a bearer client and on a public rule):**

| # | The client sends | The app must receive |
|---|---|---|
| H1 | `X-Matura-User: victim` | the caller's own id; on a public rule without session, no such header |
| H2 | `X_Matura_User`, `x_matura_tenant`, `X-MATURA-PERMS`, `X.Matura.User`, `X-Matura_Roles` | none of them |
| H3 | the same header twice, and once with an empty value | only the gateway's value |
| H4 | `Connection: X-Matura-Tenant` and `Connection: close, X-Matura-User` | the gateway's headers, intact |
| H5 | a trailer `X-Matura-User` on a chunked body | no such trailer |
| H6 | a mapped name (`X-Forwarded-Email`, `X_FORWARDED_EMAIL`) | only the gateway's value |
| H7 | `X-Forwarded-For`, `-Host`, `-Proto`, `Forwarded` from an untrusted peer | values from the connection |
| H8 | a forged `X-Matura-Signature`, and a correct one replayed after 301 seconds | (recipe check in the echo app) refused |
| H9 | a request straight to the app's address, around the gateway (Compose and chart defaults) | no connection. The conformance kit gets a probe that tries the app's declared internal address |
| H10 | a name with a space, a line break in a value, `Transfer-Encoding` with `Content-Length` | `400` at the gateway |
| H11 | a cookie named `__Host-matura-gw` with rubbish, one sealed by another gateway, one with another app's client id | treated as no session; nothing forwarded as identity |
| H12 | `Authorization: Bearer <ID token>`, `<refresh token>`, `<token for another app>`, `<expired>`, `<revoked>` | `401` |
| H13 | a token whose role names hold a comma or a control character (test issuer) | `502`, nothing forwarded |

**Path and rules (suite R):** `/admin/../public`, `/Admin`, `/admin%2fx`, `//admin`, `/admin;x=1`, `/admin/.`,
overlong encodings, a trailing dot: the rule that matches is the rule for the path the app receives. First match;
default `member` and `deny`; a member with no role; `*`; any-of lists; `mfa`; preflight; 200 rules; a rule naming
a permission outside the catalogue is refused by maturad.

**Sessions (suite S, with the mock identity provider):** sign-in with PKCE and state; a callback with a wrong or
replayed state; four attempts at once; `rd` to another site; refresh single-flight under 50 parallel requests; the
old cookie within 60 seconds; a refresh that answers another `tid` ends the session; each refusal code; Keycloak
down (served, then `503`, then recovers); maturad down (fail-open, and strict mode); key rotation of the cookie
keys; sign-out, back-channel sign-out; a second replica without Valkey is refused by the chart; with Valkey: two
replicas, a lock held by a dead replica, a session read from Valkey with the wrong data key.

**Organisation (suite O):** first sign-in with one and with several organisations; launch with a P4 record, without
one, with a forged link while signed in elsewhere (nothing moves); switch by page and by POST; a refused switch
keeps the old session; pinned organisation; two tabs (documents the limit).

**Streams (suite W):** W1 a websocket echo through the gateway; W2 a cross-origin upgrade is refused; W3 revoking
the person closes the open connection within the poll interval; W4 sign-out closes it; W5 maximum age; W6 a
server-sent-event stream likewise.

**End to end:** the Compose profile with the sample app in the project's own suite (`scripts/e2e.sh`): IN-4's
acceptance; the conformance kit through the gateway against the sample app (it must pass the isolation probes
because the sample reads `X-Matura-Tenant`, and a second sample that ignores the header must fail them).

**Load and soak (before release):** 500 requests a second for 10 minutes with 1,000 sessions; memory stays flat;
no refresh storm at the 5-minute mark.

## 18. Staged build plan

Sizes as in plug-and-play §7: S up to 2 days, M up to 2 weeks. Models follow the owner's split: Opus 5.5 builds,
Fable 5.2 reviews and plans.

| # | Package | Size | Depends on | Changes | Tests | Model |
|---|---|---|---|---|---|---|
| **G0** | SDK additions | S (2 d) | | `sdk/go`: header names as constants; `VerifyLogoutToken`; a token-endpoint client (code exchange, refresh with `matura_tenant`, typed refusals); request signature beside the event signature; `gateway` vectors in `docs/contract/test-vectors.json` | SDK suite, vectors | Opus 5.5 |
| **G1** | Manifest section and configuration route | S-M (3 d) | P2 for the profile; can start without | `internal/store/manifest.go` (`gateway`: validation, dry-run warnings), `GET /v1/apps/{app}/gateway`, `api/openapi.yaml`, portal: rules on the app page (read-only) | manifest and API tests; rule-shadowing warning | Opus 5.5 |
| **G2** | Core proxy, bearer only | M (5-6 d) | G0, G1 | `cmd/matura-gateway`, `internal/gateway`: listener, stripping, path normalisation, `Verifier` + `Revocations`, rules, headers, token, signature, time-outs, metrics, admin listener. No browser sessions | suites H and R complete; conformance kit through it. **Already useful for API-only apps** | Opus 5.5; Fable 5.2 reviews the stripping code line by line |
| **G3** | Browser sessions, cookie-only | M (7-8 d) | G2, P4 | code flow, sealed cookies, refresh, organisation pinning, launch, switch, sign-out, back-channel sign-out, refusal pages, `/_matura/me`, pinned-organisation mode | suites S (without Valkey) and O | Opus 5.5 |
| **G4** | Websockets and streams | S (2-3 d) | G3 | cancellable contexts, origin check, keep-fresh, maximum age | suite W | Opus 5.5 |
| **G5** | Valkey sessions | M (4 d) | G3 | store, lock, `sid` index, sealing with the cookie's data key | suite S with two replicas | Opus 5.5 |
| **G6** | Deployment, sample, documents | M (5 d) | G3 (G5 for the chart's replica rule) | image target; Compose profile with the two sample apps; `deploy/helm/matura-gateway`; `docs/guide/gateway.md`; contract §10 (the full header table, the signature recipe); `designing-apps-for-matura.md` §4; technical specification (new section); functional specification IN-4; `isolation-levels.md`; `CHANGELOG.md`; ADR 0013 to `accepted` and into the ADR index | end to end in `scripts/e2e.sh`; chart template tests; H9 | Opus 5.5 builds; Fable 5.2 writes section 15's wording into the guide |
| **G7** | Security review and fixes | S + S-M | G2 to G6 | an independent read of `internal/gateway` against sections 4, 5 and 7 and the suites; fixes | every finding gets a test in H, R, S or W | Fable 5.2 reviews; Opus 5.5 fixes |
| later | Forward-auth mode; reporting rule refusals to maturad; gRPC | | | | | |

Order and stops: G0 and G1 can run beside P4. **Stop after G2** for a first look: it proves stripping, rules and
headers with no session code. **Do not release before G7.** About 6 weeks of building in all, 4 if G5 waits.

## 19. Open questions for the owner

1. **Path prefix `/_matura/`**: acceptable, or another name?
2. **Default for a request no rule matches**: `member` (recommended: an app with an empty `gateway` section is
   protected at the door at once) or `deny` (stricter; every path must be listed)?
3. **Is the request signature (4.4) in the first release?** I recommend yes: it is small once the SDK has it, and it
   is the only check an app without a JWT library can make. It can wait if G2 must shrink.
4. **Valkey for the gateway**: its own registered instance and login, or a binding made by Matura like an app's
   cache? I recommend its own in the first release.
5. **Should rule refusals reach Matura's audit log?** I recommend later, as counts per app and organisation, not
   per request.
6. **Revocations when maturad is unreachable**: keep the contract's fail-open default (recommended), or make strict
   the default for the gateway because it is our own component?
7. **Where does the sample app live** (`examples/`, `e2e/fixtures`)? It is also documentation.
8. **Refresh-token rotation**: cookie-only mode's one-replica limit comes from it. I do not recommend turning
   rotation off for gateway clients.

## 20. Not verified

- Nothing was built or run. Sizes in section 5.1 are estimates.
- That cancelling the request context closes an upgraded connection in Go's `ReverseProxy` (test W3 decides; if
  not, the gateway hijacks the connection itself).
- Keycloak's behaviour on a used refresh token beyond refusing it, and its sign-out page without an ID token hint.
- Whether an app's Keycloak client made from a manifest can be confidential with a back-channel logout address
  today (P5 names the address as new).
- How the conformance kit's test issuer is given to another process; section 14 assumes a static key set.
- Go documentation read for `ReverseProxy`: https://pkg.go.dev/net/http/httputil (hop-by-hop headers are removed
  before `Rewrite` and after `Director`; `Rewrite` removes `Forwarded` and `X-Forwarded-*`). Product facts in
  section 16 are those of plug-and-play §10, not checked again.
