# Notes: a FastAPI app that signs people in with Matura

One file, [`app.py`](app.py), on the SDK's sign-in kit ([`matura.signin`](../../sdk/python/README.md#sign-people-in)):
sign-in, sign-out, switching organisation, pages and an API route that check permissions, a page that asks for a second
factor, and notes that stay in their organisation. [`matura.yaml`](matura.yaml) is the manifest that registers it.

## Run it

From the repository's root, `make quickstart` starts Matura with this app at http://localhost:6010 and prints who to sign
in as. After a change to `app.py`, run it again.

To run it by itself beside another Matura, register it as an operator with `matura app apply examples/fastapi/matura.yaml`
and start it with its settings:

```sh
export MATURA_SESSION_SECRET=$(openssl rand -base64 32)   # keep it: a new one signs everybody out
export MATURA_APP_URL=http://localhost:6010 MATURA_CLIENT_ID=notes
export MATURA_ISSUER=http://localhost:6002/realms/matura MATURA_URL=http://localhost:6001
uv run --project sdk/python --extra fastapi --with uvicorn uvicorn --app-dir examples/fastapi app:app --port 6010
```

| Setting | Meaning |
|---|---|
| `MATURA_SESSION_SECRET` | seals the session cookie; the app does not start without one |
| `MATURA_APP_URL` | this app's own address; the manifest's redirect address must match it |
| `MATURA_CLIENT_ID` | the app's client: the manifest's `slug` |
| `MATURA_ISSUER` | the realm, as tokens name it |
| `MATURA_URL` | maturad, for the list of the person's organisations |

Prove that sign-in works, against a realm the checker plays: `go build -o bin/ ./cmd/matura-conformance`, then
`uv run --project sdk/python --locked pytest examples/fastapi`.

## Before you copy it

- Notes live in one process's memory. A real app keeps them in its database, with the organisation's id on every row, and
  the [contract tables](../../docs/guide/designing-apps-for-matura.md) beside them.
- The session is in the browser's cookie, sealed. Several processes need sticky sessions or a
  [store](../../sdk/python/README.md#sign-people-in).
- Take the organisation from the verified token (`s.principal.tenant_id`), never from an address or a form, and check
  permissions (`note.write`), never the names of roles.
- Serve it over HTTPS, and give each installation its own session secret.
