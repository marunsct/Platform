# Notes on Next.js: an app that signs people in with Matura

The [FastAPI sample](../fastapi/README.md) again, on Next.js 16 (App Router), the SDK's sign-in kit
([`@matura/sdk/signin`](../../sdk/typescript/README.md#nextjs-app-router)) and the components of
[`@matura/react`](../../sdk/react/README.md).

| File | Holds |
|---|---|
| [`lib/sign-in.ts`](lib/sign-in.ts), [`proxy.ts`](proxy.ts) | the kit; the proxy answers `/auth/*`, renews sessions and guards pages |
| [`app/layout.tsx`](app/layout.tsx) | the provider, the organisation switcher and the user menu |
| [`app/notes`](app/notes), [`app/admin`](app/admin/page.tsx) | protected pages, and server actions that check who calls them |
| [`app/api/notes/route.ts`](app/api/notes/route.ts) | JSON, for the session or a bearer token |
| [`app/error.tsx`](app/error.tsx), [`instrumentation.ts`](instrumentation.ts) | after a refused action; when a setting is missing |
| [`matura.yaml`](matura.yaml) | the manifest that registers the app |

## Run it against the quick start

From the repository's root, with Node.js 20.9 or later and Go (for the `matura` command):

1. Start Matura: `make quickstart`.
2. Register the app as the operator (Olga; the quick start prints her password):

   ```sh
   go run ./cmd/matura login
   go run ./cmd/matura app apply examples/nextjs/matura.yaml
   ```

3. Enable it for Acme: sign in to http://localhost:6001/portal/ as Ana, open **App access**, and enable **Notes (Next.js)**
   with a role for everyone.
4. Build the SDKs, which are not in the npm registry yet, and install:

   ```sh
   (cd sdk/typescript && npm ci) && (cd sdk/react && npm ci)
   (cd examples/nextjs && npm ci && npm run build)
   ```

5. Start it, and open http://localhost:6013:

   ```sh
   export MATURA_SESSION_SECRET=$(openssl rand -base64 32)   # keep it: a new one signs everybody out
   export MATURA_APP_URL=http://localhost:6013 MATURA_CLIENT_ID=notes-nextjs
   export MATURA_ISSUER=http://localhost:6002/realms/matura MATURA_URL=http://localhost:6001
   npm start --prefix examples/nextjs   # or npm run dev, without the build
   ```

The other settings are those of every app ([contract §13.1](../../docs/spec/03-app-integration-contract.md#131-settings)).
Prove that sign-in works, against a realm the checker plays: `go build -o bin/ ./cmd/matura-conformance`, then
`examples/nextjs/test.sh`.

## Before you copy it

- In your app, install the SDKs as [docs/integrate/nextjs.md](../../docs/integrate/nextjs.md) says; the `file:` paths and
  `.npmrc` here are for this repository only. After a change to an SDK, run `npm ci` again in it and here.
- Call `requireSession` in every protected page and every server action, also when `proxy.ts` guards the page.
- Notes live in one process's memory. A real app keeps them in its database, with the organisation's id on every row, and
  the [contract tables](../../docs/guide/designing-apps-for-matura.md) beside them.
- The session is in the browser's cookie, sealed. Several processes need sticky sessions or a
  [store](../../sdk/typescript/README.md#one-process-or-a-store).
- Take the organisation from the verified token (`principal.tenantId`), never from an address or a form, and check
  permissions (`note.write`), never the names of roles.
- Serve it over HTTPS, and give each installation its own session secret.
