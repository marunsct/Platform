# Portal starter

A portal for one organisation in three files, with no build step and no dependency: `index.html`, `portal.js` and
`portal.css`. It signs a member in through Matura, shows the organisation's name, logo and colour, lists the apps
they may open and signs them out. Copy the folder and change what you like.

Background: [organisation portals](../../docs/guide/portals.md) and the [Portal API](../../docs/spec/04-portal-api.md).

## Try it on the local stack

The stack must use real sign-in (`MATURA_COMPOSE_AUTH=oidc`), and you must be an owner of the organisation.

1. Serve this folder on a port of your own:

   ```sh
   cd sdk/portal-starter && python3 -m http.server 8100 --bind 127.0.0.1
   ```

2. In Matura, open the organisation's **Settings → Portal**, choose **Our own portal** and connect it:

   | Field | Value |
   |---|---|
   | Portal address | `http://localhost:8100/` |
   | Addresses the sign-in may return to | `http://localhost:8100/` |
   | Addresses sign-out may return to | `http://localhost:8100/` |
   | It signs in from | The browser |

3. Put the values Matura shows into the `matura-*` `<meta>` elements of `index.html`: the API address, the issuer,
   the organisation and the client ID.
4. In the same file, set `connect-src` of the Content Security Policy to the origins of the API address and of the
   issuer (the local stack's are there already).
5. Open `http://localhost:8100/` (with `localhost` and the `/`, exactly as registered) and sign in.

Members are sent to your portal only after you turn on **Send members to this portal**.

## Deploy it

Any static file server over `https` will do. Register the page's address, exactly as the browser shows it without a
query, as the portal address, return address and sign-out address. Send the Content Security Policy as a response
header too, with `frame-ancestors 'none'` added, which a `<meta>` element cannot say.

## What it does with tokens

- It is a public client: authorisation code with PKCE, `state` and `nonce`. There is no secret in it. Do not add one:
  everything here is readable by anyone.
- Tokens stay in memory. Only the sign-in under way (`state`, `nonce`, the PKCE verifier) is in `sessionStorage`.
- The access token goes to the Matura API and nowhere else; the ID token goes back to the identity provider at
  sign-out. No request follows a redirect or sends a cookie.
- It does not refresh: it reads the organisation and apps once after sign-in. After a reload the person selects
  **Sign in**, which needs no password while their session lasts.

For a portal that keeps reading, or that signs in on its server, use
[`@matura/sdk/portal`](../typescript/README.md), which refreshes tokens and checks ID token signatures for servers.
