# Notes in Go: a net/http app that signs people in with Matura

The [FastAPI sample](../fastapi/README.md) again, on the standard library and the SDK's sign-in kit
([`maturasignin`](../../sdk/go/README.md#sign-people-in-nethttp)).

| File | Holds |
|---|---|
| [`main.go`](main.go) | the routes, what each needs, and the notes |
| [`pages.html`](pages.html) | the pages, as templates that escape what people wrote |
| [`matura.yaml`](matura.yaml) | the manifest that registers the app |

## Run it against the quick start

From the repository's root, with Go:

1. Start Matura: `make quickstart`.
2. Register the app as the operator (Olga; the quick start prints her password):

   ```sh
   go run ./cmd/matura login
   go run ./cmd/matura app apply examples/go/matura.yaml
   ```

3. Enable it for Acme: sign in to http://localhost:6001/portal/ as Ana, open **App access**, and enable **Notes (Go)** with
   a role for everyone.
4. Start it, and open http://localhost:6011:

   ```sh
   export MATURA_SESSION_SECRET=$(openssl rand -base64 32)   # keep it: a new one signs everybody out
   export MATURA_APP_URL=http://localhost:6011 MATURA_CLIENT_ID=notes-go
   export MATURA_ISSUER=http://localhost:6002/realms/matura MATURA_URL=http://localhost:6001
   go run -C examples/go .
   ```

`ADDR` is where it listens (`localhost:6011`). The other settings are those of every app
([contract §13.1](../../docs/spec/03-app-integration-contract.md#131-settings)).

Prove that sign-in works, against a realm the checker plays: `go build -o bin/ ./cmd/matura-conformance`, then
`go test -C examples/go`.

## Before you copy it

- Drop the `replace` line of `go.mod` once the SDK is published, or point it at your checkout.
- Notes live in one process's memory. A real app keeps them in its database, with the organisation's id on every row, and
  the [contract tables](../../docs/guide/designing-apps-for-matura.md) beside them.
- The session is in the browser's cookie, sealed. Several processes need sticky sessions or a
  [store](../../sdk/go/README.md#sessions-on-the-server).
- Take the organisation from the verified token (`Principal.TenantID`), never from an address or a form, and check
  permissions (`note.write`), never the names of roles.
- Serve it over HTTPS, and give each installation its own session secret.
