# Notes on Express: an app that signs people in with Matura

The [FastAPI sample](../fastapi/README.md) again, on Express 5 and the SDK's sign-in kit
([`@matura/sdk/signin`](../../sdk/typescript/README.md#express)). JavaScript, no build step.

| File | Holds |
|---|---|
| [`app.js`](app.js) | the routes, what each needs, and the notes |
| [`pages.js`](pages.js) | the pages, as template strings that escape what people wrote |
| [`server.js`](server.js) | reads the settings and listens |
| [`matura.yaml`](matura.yaml) | the manifest that registers the app |

## Run it against the quick start

From the repository's root, with Node.js 20 or later and Go (for the `matura` command):

1. Start Matura: `make quickstart`.
2. Register the app as the operator (Olga; the quick start prints her password):

   ```sh
   go run ./cmd/matura login
   go run ./cmd/matura app apply examples/express/matura.yaml
   ```

3. Enable it for Acme: sign in to http://localhost:6001/portal/ as Ana, open **App access**, and enable **Notes (Express)**
   with a role for everyone.
4. Build the SDK, which is not in the npm registry yet, and install:

   ```sh
   (cd sdk/typescript && npm ci)
   (cd examples/express && npm ci)
   ```

5. Start it, and open http://localhost:6014:

   ```sh
   export MATURA_SESSION_SECRET=$(openssl rand -base64 32)   # keep it: a new one signs everybody out
   export MATURA_APP_URL=http://localhost:6014 MATURA_CLIENT_ID=notes-express
   export MATURA_ISSUER=http://localhost:6002/realms/matura MATURA_URL=http://localhost:6001
   npm start --prefix examples/express
   ```

`HOST` and `PORT` are where it listens (`localhost`, `6014`). The other settings are those of every app
([contract §13.1](../../docs/spec/03-app-integration-contract.md#131-settings)).

Prove that sign-in works, against a realm the checker plays: `go build -o bin/ ./cmd/matura-conformance`, then
`npm test --prefix examples/express`.

## Before you copy it

- In your app, install the SDK as [docs/integrate/express.md](../../docs/integrate/express.md) says; the `file:` path and
  `.npmrc` here are for this repository only. After a change to the SDK, run both `npm ci` again.
- Set `NODE_ENV=production`, as the `Dockerfile` does.
- Notes live in one process's memory. A real app keeps them in its database, with the organisation's id on every row, and
  the [contract tables](../../docs/guide/designing-apps-for-matura.md) beside them.
- The session is in the browser's cookie, sealed. Several processes need sticky sessions or a
  [store](../../sdk/typescript/README.md#one-process-or-a-store).
- Take the organisation from the verified token (`principal.tenantId`), never from an address or a form, and check
  permissions (`note.write`), never the names of roles.
- Serve it over HTTPS, and give each installation its own session secret.
