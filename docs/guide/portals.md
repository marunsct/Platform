# Organisation portals

Every organisation has a portal: the page where its people open the apps they have access to. It is either Matura's
own, with the organisation's logo and colour, or one the organisation built. The API a portal reads is the
[Portal API](../spec/04-portal-api.md). The admin pages (members, app access, settings) are the
[customer portal](portal.md).

## Matura's portal for an organisation
<!-- audience: all -->

It is at `/portal/o/<address name>` on your Matura address, for example `http://localhost:6001/portal/o/demo`.
`/o/<address name>` is a short form to hand out; it redirects there. It shows a tile for each enabled app in which
the person holds a role, with a search box when there are many, and links to My account and to the person's other
organisations. It has no admin navigation.

- **Members** land there after signing in. Owners and admins land on the organisation's Overview; **Open the
  portal** in the organisation switcher takes them to it.
- A tile opens the app in that organisation. An app whose services are still being made says **being set up**, and
  its tile cannot be opened yet.
- An app without a launch address has no tile.
- Someone who is not signed in is sent to sign in first. A signed-in person who is not a member gets the same answer
  as for a name that does not exist.

## Brand your portal
<!-- audience: admin -->

Owners and admins: **Settings → Portal**.

| Setting | Rules |
|---|---|
| Logo | a PNG, SVG or WebP image of at most 64 KB |
| Accent colour | `#rrggbb`. It must stand out on both the light and the dark theme (a contrast of at least 3:1 against each), so colours that are very light or very dark are refused; `#1a7f6b` passes |
| Welcome line | one line of plain text, at most 140 characters, under **Your apps** |
| Support link | an `https:` or `mailto:` address, offered when a person has no app |

An empty field means Matura's own look, or nothing. The name shown is the organisation's name. An organisation's
own portal can read the same four values from the Portal API.

## Use a portal of your own
<!-- audience: admin -->

Your organisation can send its members to a portal it built: a web app that runs in the browser, or a website that
signs people in on its server. It signs them in through Matura and asks the Portal API which apps to show.

What such a portal can do with a person's sign-in is deliberately little:

- Tokens are made only for **active members of your organisation**. Anyone else gets no token at all, not even an ID
  token, so the portal learns nothing about them.
- The token works on the two read-only routes of the Portal API, for your organisation. Every other route of Matura
  refuses it, so it cannot change anything, even when it belongs to an owner.
- Your organisation's rules apply when the token is made: second factor, longest sign-in and idle time.
- Your organisation is trusted with its own members' names and email addresses, as its admins already are.

### Before you connect

- Only **owners** connect, change or disconnect it. Admins see the settings.
- The installation must allow it (`MATURA_EXTERNAL_PORTALS`, `on` by default) and so must your plan
  (`features.external_portal`; allowed unless the plan turns it off).
- Matura must use real sign-in through its identity provider. It does not work in development sign-in mode.
- Every address must use `https`. `http` is accepted only for `localhost`, `127.0.0.1`, `[::1]` and names ending in
  `.localhost`. No wildcards, no `#` part, no user name; at most 500 characters.

### Connect it

1. **Settings → Portal**, under **Members use** choose **Our own portal**.
2. **Portal address**: where members are sent.
3. **Addresses the sign-in may return to**: one to five, exactly as your portal sends them, character for character.
4. **Addresses sign-out may return to**: optional, up to five.
5. **It signs in from**: **The browser** (a web app; no secret) or **Its server** (a client secret).
6. **Connect**. Copy what is shown into your portal: the issuer, the API address, the organisation, the client ID
   and, for a server, the client secret. **The secret is shown once.**
7. Try your portal. Members still land on Matura's.
8. Turn on **Send members to this portal**. From then on a member who opens Matura's portal is taken to yours. So is a
   new member who joins with a sign-up link, straight after joining; owners and admins still land on the Overview.

The origins that browsers may call the Portal API from are worked out from the addresses; you cannot enter others.
A newly registered address can take up to a minute to work from a browser.

### Change, rotate, disconnect

- **Save addresses** changes the addresses or the kind. A portal that changes from the browser to its server gets a
  secret, shown once.
- **Rotate secret** makes a new secret; the old one stops working at once.
- Turning **Send members to this portal** off, or choosing **Matura's portal**, brings members back and keeps yours
  connected.
- **Disconnect** stops your portal's sign-in and tokens at once. The addresses are kept, so you can connect again.

Connecting, changing, rotating and disconnecting are in the organisation's audit log (`tenant.portal.updated`,
`tenant.portal.external.connected`, `.secret_rotated`, `.disconnected`). Deleting the organisation removes the
portal's sign-in client.

Operators see to it that a portal can be turned off: `DELETE /admin/v1/tenants/{tid}/portal/external` disconnects one
organisation's, and `MATURA_EXTERNAL_PORTALS=off` stops all of them.

## Start from the starter
<!-- audience: developer -->

[`sdk/portal-starter`](../../sdk/portal-starter/README.md) is a whole portal in the browser: `index.html`,
`portal.js` and a style sheet, with no build step and no dependency. It signs a person in, shows the organisation's
logo, name and colour, draws the tiles and signs out. Serve the folder, register its address as a browser portal and
put the values shown into `index.html`. Its README has the steps.

## Build one in the browser
<!-- audience: developer -->

`@matura/sdk/portal` is an entry of the [TypeScript SDK](../../sdk/typescript/README.md) without dependencies. The
package is not published yet: build it from your copy of the repository, as its README says.

```ts
import { createPortal, PortalError } from "@matura/sdk/portal";

// what Matura showed when you connected the portal; none of it is secret
const portal = createPortal({
  matura: "https://matura.example.com",
  issuer: "https://id.example.com/realms/matura",
  clientId: "matura-portal-0190a000-0000-7000-8000-000000000001",
  organisation: "acme",
  postLogoutRedirectUri: "https://apps.acme.example/",
});

async function start() {
  try {
    if (!(await portal.handleCallback())) return await portal.signIn();
    const { organisation, links } = await portal.organisation();
    const apps = await portal.apps();
    show(organisation, links, apps); // your own page
  } catch (error) {
    if (!(error instanceof PortalError)) throw error;
    if (error.code === "mfa_required") return await portal.signIn({ acrValues: "2" });
    showProblem(error.code, error.message); // offer portal.signIn() or portal.signOut()
  }
}
```

- The return address defaults to the page's own address without its query; set `redirectUri` otherwise. Register it
  exactly.
- Tokens are kept in memory. After a reload `signIn()` goes to the identity provider and straight back while the
  person's session there lasts. Call it from a button, or guard it, so that a refusal cannot send the browser round in
  a circle.
- The library refreshes tokens, and refuses a client secret. Never put a secret in code a browser loads.
- Show a logo or an icon only in an `<img>`, put names and texts into the page as text, and follow a link only when
  it is an `http` or `https` address (`mailto:` too for the support link).

### Content Security Policy

Allow your page to call Matura and the identity provider, and nothing you do not need:

```
default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:;
connect-src https://matura.example.com https://id.example.com; base-uri 'none'; form-action 'none';
frame-ancestors 'none'
```

Logos and icons are `data:` addresses, hence `img-src data:`. Send the policy as a response header where you can:
`frame-ancestors` has no effect in a `<meta>` element.

## Build one on a server
<!-- audience: developer -->

Choose **Its server**. The browser then holds only your own session cookie; tokens and the secret stay on your
server. This is the whole flow with `node:http`, with sessions in memory:

```ts
import { randomUUID } from "node:crypto";
import { createServer, type IncomingMessage } from "node:http";
import {
  authorizationUrl, exchangeCode, fetchApps, type AuthorizationRequest, type PortalTokens,
} from "@matura/sdk/portal";

const env = process.env as Record<string, string>;
const client = {
  issuer: env.MATURA_ISSUER!,
  clientId: env.MATURA_PORTAL_CLIENT_ID!,
  clientSecret: env.MATURA_PORTAL_CLIENT_SECRET!,
};
const api = { matura: env.MATURA_API_URL!, organisation: env.MATURA_ORGANISATION! };
const redirectUri = "https://www.acme.example/auth/callback";

const pending = new Map<string, AuthorizationRequest>(); // give these an age limit, and the sessions too
const sessions = new Map<string, PortalTokens>();
const cookie = (name: string, value: string) => `${name}=${value}; Path=/; HttpOnly; Secure; SameSite=Lax`;
const read = (req: IncomingMessage, name: string) =>
  new RegExp(`(?:^|; )${name}=([^;]+)`).exec(req.headers.cookie ?? "")?.[1] ?? "";

createServer(async (req, res) => {
  res.setHeader("Cache-Control", "no-store");
  try {
    const path = new URL(req.url!, redirectUri).pathname;
    if (path === "/auth/sign-in") {
      const asked = await authorizationUrl(client, { redirectUri });
      const id = randomUUID();
      pending.set(id, asked);
      res.writeHead(302, { "Set-Cookie": cookie("__Host-flow", id), Location: asked.url }).end();
    } else if (path === "/auth/callback") {
      const flow = read(req, "__Host-flow");
      const asked = pending.get(flow);
      pending.delete(flow);
      if (!asked) return void res.writeHead(400).end("Sign in again.");
      const tokens = await exchangeCode(client, { ...asked, callbackUrl: req.url!, redirectUri });
      const id = randomUUID(); // a new id at every sign-in
      sessions.set(id, tokens);
      res.writeHead(302, { "Set-Cookie": cookie("__Host-session", id), Location: "/apps" }).end();
    } else if (path === "/apps") {
      const tokens = sessions.get(read(req, "__Host-session"));
      if (!tokens) return void res.writeHead(302, { Location: "/auth/sign-in" }).end();
      const apps = await fetchApps(api, tokens.accessToken);
      res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify(apps));
    } else res.writeHead(404).end();
  } catch (error) {
    console.error(error instanceof Error ? error.message : error);
    res.writeHead(403).end("Sign-in did not work.");
  }
}).listen(3000);
```

A real portal adds to this:

- `refresh(client, tokens)` before `tokens.expiresAt`. A refresh token works once: run one refresh at a time for each
  session and store what it answers. When it fails with `sign_in_required` or `invalid_grant`, drop the session.
- Sign-out: drop the session, then send the browser to the identity provider's end-session address (its discovery
  document names it) with `client_id`, `id_token_hint` and a registered `post_logout_redirect_uri`. Protect the
  request that signs out against other sites.
- Start sign-in from a link, not a form. A policy with `form-action 'self'` can block a form post that is answered by
  a redirect to the identity provider.
- If your server reaches Matura or the identity provider over `http` on a private network, the library asks you to
  say so with `allowInsecureHttp: true`. Tokens and the secret then cross that network unencrypted.
- If your organisation limits the addresses requests may come from (IP allow-list), the address of **your server**
  must be on it: Matura does not trust forwarded headers from your portal.

In another language, use any OpenID Connect library: authorisation code with PKCE (`S256`), scope `openid`, the
issuer from the settings, and the access token as `Authorization: Bearer …` on the two routes of the
[Portal API](../spec/04-portal-api.md).

## When sign-in or a call is refused

| What you see | Meaning and what to do |
|---|---|
| `not_a_member` | the person is not an active member of the organisation; offer to sign out and use another account |
| `mfa_required` | the organisation requires a second factor; sign in again with `acr_values=2` |
| `session_expired` | longer signed in, or idle, than the organisation allows; sign in again |
| `tenant_suspended`, `tenant_pending_deletion` | the organisation is closed for now |
| `portal_disconnected` | the portal is disconnected, or the installation or plan no longer allows it |
| `user_inactive` | the account is deactivated |
| The identity provider says the redirect address is invalid | the address your portal sends is not one of the registered ones, character for character |
| The browser says a request failed (library: `network`) | the page's origin is not one of the portal's, `connect-src` blocks it, or the refusal could not be read by the page ([which](../spec/04-portal-api.md#cors)) |
| `401` from the Portal API | the token has expired or been revoked, is for another organisation, or the portal was disconnected: refresh once, then sign in again |
| `404` from the Portal API | the person is no longer a member, or the organisation's name is wrong |
