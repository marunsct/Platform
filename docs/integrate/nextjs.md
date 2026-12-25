# Sign people in to a Next.js app with Matura

## What you get

- People sign in with Matura; every route knows the person, their organisation and what they may do.
- Tokens stay in your backend. The browser holds a cookie it cannot read; the session renews itself.
- Switching organisation, a second factor for dangerous actions, and bearer tokens for scripts and agents.

## Before you start

You need Git, Docker, Go 1.27 or later and Node.js 20.9 or later. This starts a Matura for tests and prints who can sign in:

```sh
git clone https://github.com/marunsct/Platform matura && cd matura && make quickstart
go build -o bin/ ./cmd/matura ./cmd/matura-conformance
export MATURA_SRC="$PWD" PATH="$PWD/bin:$PATH" MATURA_URL=http://localhost:6001
```

In your app's folder, install the SDK from there (it is not published yet):

```sh
mkdir -p vendor && (cd "$MATURA_SRC/sdk/typescript" && npm ci && npm pack --pack-destination "$OLDPWD/vendor")
npm install next react react-dom ./vendor/matura-sdk-*.tgz
```

## 1. The manifest

It names your app's addresses, permissions and roles:

```sh
matura app init --slug my-app --name "My app" --confidential --redirect http://localhost:8000/auth/callback
```

Add to `matura.yaml` (the first under the `auth:` that is there):

```yaml
auth:
  post_logout_redirect_uris: ["http://localhost:8000/"]
launch: { url: "http://localhost:8000/auth/sign-in?return_to=/notes" }
```

Register it. `matura login` opens a browser, where a person signs in as the operator, `olga@quickstart.test`:

```sh
matura login
matura app apply --dry-run matura.yaml
matura app apply --secrets-file secrets.json matura.yaml
```

Then `ana@quickstart.test`, an owner, clicks **Enable** on it under **App access** in http://localhost:6001/portal/.

## 2. Environment

| Setting | With the quick start | Meaning |
|---|---|---|
| `MATURA_ISSUER` | `http://localhost:6002/realms/matura` | the realm, as tokens name it |
| `MATURA_CLIENT_ID` | `my-app` | the manifest's `slug` |
| `MATURA_CLIENT_SECRET` | `client_secret` in `secrets.json` | made when the app is first applied, and shown once. A server that calls Matura itself keeps [the app's own secret](../user-guide/developers.md#how-to-get-your-apps-secret) as `MATURA_APP_SECRET` |
| `MATURA_APP_URL` | `http://localhost:8000` | your app's own origin; `https` except on localhost |
| `MATURA_SESSION_SECRET` | what `openssl rand -base64 32` prints | seals the cookie; keep the same one |
| `MATURA_URL` | `http://localhost:6001` | for the list of organisations and the link to the portal |

## 3. Add these files

**`lib/sign-in.ts`**
```ts
import { headers } from "next/headers";
import { redirect } from "next/navigation";
import { NextResponse } from "next/server";
import { createSignIn } from "@matura/sdk/signin";
export const signIn = createSignIn.fromEnv({ next: { headers, redirect, NextResponse } });
```

**`proxy.ts`** answers `/auth/*` and renews the session (before Next.js 16: `middleware.ts`, with `export default`)
```ts
import { signIn } from "./lib/sign-in";
export const proxy = signIn.nextMiddleware({
  protect: ["/notes/:path*", { path: "/admin/:path*", permission: "note.write", stepUp: true }],
});
export const config = { matcher: ["/((?!_next/static|_next/image|favicon.ico).*)"] };
```

**`app/notes/page.tsx`**
```tsx
import { signIn } from "../../lib/sign-in";
export default async function Notes() {
  const { principal } = await signIn.requireSession(); // in every protected page, also when the proxy guards it
  if (!principal.has("note.read")) return <p>{principal.email} has no access yet. Ask an admin of your organisation.</p>;
  return <>
    <h1>Notes of {principal.tenantSlug}</h1><p>Signed in as {principal.email}</p>
    <form method="post" action="/auth/switch"><button name="organisation" value="@choose">Switch organisation</button></form>
    <form method="post" action="/auth/sign-out"><button>Sign out</button></form>
  </>;
}
```

**`app/admin/page.tsx`**
```tsx
import { signIn } from "../../lib/sign-in";
export default async function Admin() {
  const { principal } = await signIn.requireSession({ permission: "note.write", stepUp: true });
  return <p>For {principal.email}, after a second factor</p>;
}
```

**`app/api/notes/route.ts`**
```ts
import { signIn } from "../../../lib/sign-in";
// with the session, or Authorization: Bearer from a script or an agent; select by session.principal.tenantId
export const GET = signIn.withSession(async (request, session) => Response.json({ organisation: session.principal.tenantSlug }),
  { permission: "note.read", bearer: true });
```

Keep the settings in `.env`, and `.env` and `secrets.json` out of Git.
Start the app with `npx next dev -p 8000` (it reads `.env` itself) and open http://localhost:8000/notes.

## 4. Prove it

The checker plays Matura, so none need run. This starts it, then your app with the settings it prints:

```sh
matura-conformance signin --app http://localhost:8000 --page /notes --forbidden /admin --step-up /admin \
  --api /api/notes --wait 2m > signin.log 2>&1 & checker=$!
until grep MATURA_ISSUER= signin.log > signin.env || ! kill -0 $checker; do sleep 1; done
env $(cat signin.env) sh -c 'node_modules/.bin/next build && exec node_modules/.bin/next start -p 8000' > app.log 2>&1 & app=$!
wait $checker; kill $app; cat signin.log
```

The last line must be `20 of 20 checks passed`. `FAILED` lines say what to change; `app.log` has your app's errors.

## 5. Check a permission

Name it under `permissions` in the manifest, give it to roles there, and apply again. The code asks for the permission,
never for a role: `signIn.requireSession({ permission: "note.write" })`,
`signIn.withSession(handler, { permission: "note.write" })`, or `session.principal.has("note.write")`.

## 6. Next

- Several processes, a session store, your own error page: [the SDK's guide](https://github.com/marunsct/Platform/blob/main/sdk/typescript/README.md#nextjs-app-router).
- Lists of people, storage per organisation: [designing an app](https://github.com/marunsct/Platform/blob/main/docs/guide/designing-apps-for-matura.md).
- React components: install `sdk/react` in the same way, wrap `app/layout.tsx`'s children in `<MaturaProvider>`, and use `<OrganisationSwitcher />`, `<UserMenu />` and `useUser()`: [`@matura/react`](https://github.com/marunsct/Platform/tree/main/sdk/react).
- An example with an image of its own: [`examples/nextjs`](https://github.com/marunsct/Platform/tree/main/examples/nextjs).

## Mistakes to avoid

- Taking the organisation from an address, a header or a form. It is `session.principal.tenantId`, from the token.
- Reading "no permissions" as "everything". A token with over 40 only refers to them: give `createSignIn` `rolePermissions`.
- Changing something in a `GET` route: other sites can call it. The kit guards the other methods.
- Several processes without sticky sessions or a store: two that renew one session sign the person out.
- Secrets in Git or in a CI log. `--secrets-file` writes them to a file only you can read.
