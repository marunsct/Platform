# Portal API

*Version 1 · 2026-11-30. What a portal reads to show a member their organisation and apps: Matura's own portal at
`/portal/o/<name>` and a portal an organisation built. Guide: [organisation portals](../guide/portals.md). Machine
form: `api/openapi.yaml`, tag `portal`.*

## Compatibility

Version 1 changes only by addition: new routes, new members of an answer, new values of a problem `type` or a
refusal code. A portal ignores members it does not know and treats a code it does not know as a refusal. The routes
and members described here keep their meaning.

## Who may call

Two kinds of access token are accepted, both as `Authorization: Bearer <token>`:

| Token | Good for |
|---|---|
| A portal client's: issued to the organisation's own portal client, `matura-portal-<organisation id>`, and for it (`azp` and `aud`) | that organisation only, named in the path, with the token's `tid`; these two routes only |
| Matura's portal's own (audience `matura-api`) | any organisation the person is an active member of |

In both cases the person must be an active member of the organisation. Agents are refused. Operators get nothing
here that a member would not.

A portal client's token is refused with `401` on every other route of Matura. There is no route that lists the
person's other organisations for it: to switch, a portal links to `links.organisations`.

## Sign-in for an organisation's own portal

OpenID Connect against the issuer Matura shows when the portal is connected:

- authorisation code flow only, PKCE with `S256` required, scope `openid`;
- a public client (browser) sends no secret; a confidential client (server) authenticates at the token endpoint with
  its secret;
- redirect and post-logout addresses are matched exactly against the registered ones;
- addresses are `https`, or `http` on `localhost`, `127.0.0.1`, `[::1]` and names ending in `.localhost`.

The organisation is the client's own, whatever a `matura_tenant` parameter says. A token is made only for an active
member of an open organisation, within its session limits and second-factor rule. Its claims include `tid`, `tenant`
(the address name) and the person's role in the organisation (`troles`); it holds no app roles and no permissions.
Read the person and the apps from this API rather than from the token. The access token lives at most five minutes.

A refusal is answered by the token endpoint with `error=access_denied` and the code as `error_description`; nobody
refused gets any token.

| Code | Why |
|---|---|
| `not_a_member` | not an active member of the organisation. Someone who is not learns nothing else about it, not even that it is suspended |
| `user_inactive` | the account is deactivated |
| `tenant_suspended`, `tenant_pending_deletion` | the organisation is not open |
| `session_expired` | the organisation's session limits are over; the sign-in session ends |
| `mfa_required` | the organisation requires a second factor: send `acr_values=2` |
| `portal_disconnected` | the portal is not connected, or the installation or plan does not allow it |

## Routes

`{org}` is the organisation's address name or id. Both routes are `GET`, and answer `Cache-Control: no-store`.

### The organisation

`GET /v1/portal/{org}`

```json
{
  "organisation": {
    "id": "0190a000-0000-7000-8000-000000000001",
    "slug": "acme",
    "name": "Acme",
    "logo": "data:image/png;base64,iVBORw0KGgo…",
    "accent": "#1a7f6b",
    "welcome": "Everything you need for the day.",
    "support_url": "mailto:help@acme.example"
  },
  "me": {"id": "0190a000-0000-7000-8000-0000000000aa", "name": "Ann", "email": "ann@acme.example", "tenant_role": "member"},
  "portal": {"mode": "external", "url": "https://apps.acme.example/"},
  "links": {
    "account": "https://matura.example.com/portal/o/acme/account",
    "organisations": "https://matura.example.com/portal/organisations"
  }
}
```

| Member | Meaning |
|---|---|
| `organisation.logo`, `accent`, `welcome`, `support_url` | the branding; each is `null` when not set. `logo` is a `data:` URI of a PNG, SVG or WebP of at most 64 KB: show it only in an `<img>`. `accent` is `#rrggbb`. `support_url` is `https:` or `mailto:` |
| `me.name`, `me.email` | `null` when unknown |
| `me.tenant_role` | `owner`, `admin`, `billing` or `member` |
| `portal` | where the organisation's members land: `external` with the organisation's own address once members are sent there, else `builtin` with Matura's portal for it |
| `links.account` | My account, in Matura's portal |
| `links.organisations` | the person's organisations, in Matura's portal |
| `links.manage` | the organisation's admin pages; present for owners and admins only |

### The apps

`GET /v1/portal/{org}/apps`

```json
{
  "items": [
    {"app": "notes", "name": "Notes", "description": "Shared notes", "icon": "data:image/svg+xml;base64,…",
     "url": "https://notes.example.com/?matura_tenant=acme", "roles": ["editor"], "state": "ready"},
    {"app": "reports", "name": "Reports", "roles": ["viewer"], "state": "setting-up"}
  ]
}
```

The enabled, active apps in which the person holds a role and which can be opened, ordered by name. An app without a
launch address is never listed.

| Member | Meaning |
|---|---|
| `app`, `name` | the app's id and name |
| `description`, `icon` | may be absent. `icon` is a `data:` URI (PNG, SVG or WebP): show it only in an `<img>` |
| `url` | where to open the app in this organisation; **absent while `state` is `setting-up`**. When the person's token names its Keycloak sign-in session (`sid`), this is Matura's launch address `https://<matura>/v1/launch?t=<ticket>`: link to it as it is (a plain `<a href>`). It is valid 10 minutes and once, so read the list again when the page is shown again; opening it records the organisation for the person's sign-in and then opens the app there without a chooser page ([contract §2.4](03-app-integration-contract.md#24-choosing-and-switching-the-tenant)) |
| `app_url` | the app's own address, when `url` is Matura's launch address: for display only |
| `roles` | the person's roles in the app |
| `state` | `ready`, or `setting-up` while the app's services for the organisation are being made |
| `isolation` | how the app keeps organisations apart (`level`, `label`, `short`; [isolation levels](../guide/isolation-levels.md)). **Absent** when the app has declared nothing about it, or when it cannot be read: show nothing then |

An empty `items` means the person has access to no app.

## Errors

Problem details (RFC 9457, `application/problem+json`); `type` ends in the code.

| Status | `type` ends in | When |
|---|---|---|
| 401 | `unauthenticated` | no token, or one that is invalid or expired. For a portal client's token also: another organisation in the path than the token's, a disconnected portal, a portal the installation or plan no longer allows, an agent |
| 401 | `token-revoked` | the token was revoked |
| 403 | `user-inactive` | the account is deactivated |
| 403 | `tenant-suspended`, `tenant-pending-deletion` | the person is a member, and the organisation is suspended or pending deletion |
| 403 | `ip-not-allowed` | the organisation's IP allow-list does not take the address the request came from |
| 403 | `forbidden` | an agent with a token of Matura's own audience |
| 404 | `not-found` | no such organisation, or the person is not a member of it: the two are answered alike |
| 429 | `rate-limited` | too many requests; wait as `Retry-After` says |
| 503 | | Matura cannot answer now; try again |

## CORS

For browsers, on `/v1/portal/` only.

- A preflight (`OPTIONS`, no token) is answered when its `Origin` is an origin of a connected portal of an active
  organisation: `Access-Control-Allow-Origin` that origin, `Access-Control-Allow-Methods: GET`,
  `Access-Control-Allow-Headers: Authorization`, `Access-Control-Max-Age: 600`.
- An answer names the origin only when it is one of the origins of the portal the token belongs to.
- Never `*`, never `Access-Control-Allow-Credentials`: send the token in the header and no cookies. `Authorization`
  is the only request header to add.
- The origins are those of the registered portal, return and sign-out addresses. Each server process reads a change
  within a minute, and a browser may keep a preflight's answer for ten.

- A refusal made before the token's portal is known, `401` for an invalid, expired or revoked token and `429`, names
  the origin when it is an origin of any connected portal, and exposes `Retry-After` and `WWW-Authenticate`: a
  portal can read that it must sign in again or wait. It holds only the refusal.

Some refusals still carry no CORS header, so a page sees only a failed request: `401` for a disconnected portal,
and anything sent from an origin that no connected portal has. The preflight of a suspended organisation's origin is not answered either,
so its page may be unable to read the `403`. A browser portal therefore treats a failed request as possibly one of
these: it offers to sign in again, and does not retry in a tight loop. The identity provider may likewise refuse a
sign-in without letting the page read why.
