# 0013 — `matura-gateway`: our own identity-aware reverse proxy for apps with no Matura code

Status: proposed · 2026-12-03. Design:
[matura-gateway design](../review/2026-12-03-matura-gateway-design.md). Background:
[plug-and-play](../review/2026-12-02-plug-and-play.md) §5 (decision D4, approved by the owner) and
[launch with the organisation already chosen](../review/2026-12-03-launch-with-organisation.md). Number 0011 is kept
for the integration block of the manifest.

## Context
ADR 0009 names Level 0: an app that cannot change its code sits behind `matura-gateway`, which signs people in and
forwards identity headers (functional requirement IN-4). Contract §10 names four headers and "the token". Nothing
else was designed: no session model, no rules, no deployment (plug-and-play §5.3).

A gateway for Matura has to do what no general proxy does: sign in to **one organisation** and stay in it, refuse ID
tokens (contract §2.1), expand `perms_ref`, apply Matura's revocations within seconds, and follow the portal's
launch. The Go SDK already has the parts: `Verifier`, `Middleware`, `Revocations`, `Principal.Expand`, `MyTenants`.

## Decision
1. **We build `matura-gateway` ourselves**, in Go, in this repository (`cmd/matura-gateway`, package
   `internal/gateway`), on the Go SDK. It is a reverse proxy placed in front of **one app**: one gateway process (or
   a few replicas) per app, using that app's own Keycloak client.
2. **Tier 2 from the first release.** Every forwarded request carries Matura's own access token, which the app or a
   sidecar can verify against the realm's keys, beside plain `X-Matura-*` headers for apps that verify nothing. A
   request signature (`X-Matura-Signature`, HMAC, the format of contract §10.2) is added for apps that can compare
   an HMAC but have no JWT library.
3. **The gateway removes what it sets.** Every incoming header whose name, lower-cased and with `_` read as `-`,
   starts with `x-matura-` or equals a mapped header is removed before anything else, with trailers and the
   `Connection` header's list treated the same way. The app must be reachable only through the gateway; the design
   says how, per deployment.
4. **Sessions are an encrypted cookie.** The cookie holds the refresh token and the session's identity, sealed with
   a key ring; access tokens stay in memory. Because the realm rotates refresh tokens, a cookie-only gateway runs
   as **one replica**; with Valkey the session moves to the store, sealed with a key that only the cookie holds, and
   any number of replicas can run.
5. **One organisation per session, kept by the gateway.** The gateway sends `matura_tenant=<tid>` with every refresh
   and ends the session if the answer names another organisation. It draws no chooser of its own: the first sign-in
   uses Matura's page in Keycloak, `/_matura/switch` asks for that page, and `/_matura/launch` starts a sign-in whose
   organisation the portal recorded (P4).
6. **Coarse rules live in the manifest** (`gateway.rules`: path, methods, and a permission, "any member" or
   "public"), are validated by maturad against the app's permission catalogue, and are fetched by the gateway with
   the app's credentials. First match wins; the default is "signed in and holding a role in the app".
7. **API clients pass through with their own bearer token**, verified by the same `Verifier`; agents' and service
   accounts' tokens included.
8. **Long-lived connections are closed when the session ends**: websockets and streams are cancelled on a
   revocation, a refused refresh, a sign-out or a maximum age.
9. **It guarantees the door, not the rooms.** Matura's documents and portal say that an app behind the gateway is
   "protected at the door only" unless it reads the organisation header and passes the conformance kit, or runs one
   instance per organisation.

## Alternatives
- **Adopt oauth2-proxy** (plug-and-play §5.4): one OIDC client per instance and no notion of `matura_tenant`, of the
  token-type check, of `perms_ref` or of revocations; by default it forwards the ID token, which the contract tells
  apps to refuse. A stop-gap for sign-in only, not something to ship as ours.
- **Envoy with `jwt_authn`, or Envoy Gateway at the edge** (plans 02 and 17): verifies a bearer token and can match
  claims, but holds no browser session, chooses no organisation and knows no revocation feed; it is the
  installation's front door, a different thing from a per-app proxy. It can sit in front of `matura-gateway`.
- **Forward-auth only** (an `/auth` endpoint for nginx, Traefik or Envoy `ext_authz`): keeps the data path out of
  our process, but each web server then does the header stripping its own way, and websockets and stream closing
  are out of our hands. Planned as a later mode of the same binary, not the first.
- **A sidecar in every SDK language instead**: not "no code change".
- **Plain headers only (tier 1)**: the app must trust the network completely. Rejected in plug-and-play §5.4.

## Consequences
- One more binary to release, document and review; it terminates browser sessions, so it needs its own security
  review before release, and a header-spoofing test suite that runs in CI.
- maturad gains one read route (the gateway's configuration) and the manifest a `gateway` section; the integration
  block decides when that section is required.
- The Go SDK gains what the gateway needs and apps can reuse: a logout-token check, a refresh helper, and the
  header names as constants.
- A cookie-only deployment is limited to one replica; operators who want two or more register a Valkey.
- The limits are part of the product's wording: one organisation per browser and app at a time; rules by path and
  method only; nothing inside a response is checked.
