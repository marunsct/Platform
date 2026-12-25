# Notes: a FastAPI app that signs people in with Matura

One file, [`app.py`](app.py): sign-in, sign-out, switching organisation, a page and an API route that check
permissions, and notes that stay in their organisation. [`matura.yaml`](matura.yaml) is the manifest that registers it.

## Run it

From the repository's root, `make quickstart` starts Matura with this app at http://localhost:6010 and prints who to sign
in as. After a change to `app.py`, run it again.

| Setting | Default | Meaning |
|---|---|---|
| `MATURA_APP_URL` | `http://localhost:6010` | this app's own address; the manifest's redirect address must match it |
| `MATURA_ISSUER` | `http://localhost:6002/realms/matura` | the realm, as tokens name it; browser and app both reach it there |
| `MATURA_CLIENT_ID` | `notes` | the app's client: the manifest's `slug` |
| `MATURA_URL` | `http://localhost:6001` | maturad, for the list of the person's organisations |
| `MATURA_PORTAL_URL` | `http://localhost:6001/portal/` | where someone without an organisation is sent |

To run it outside a container beside another Matura, register it as an operator with
`matura app apply examples/fastapi/matura.yaml` and start it:

```sh
uv run --project sdk/python --extra fastapi --with uvicorn uvicorn --app-dir examples/fastapi app:app --port 6010
```

Its tests sign in against a fake realm: `uv run --project sdk/python --locked pytest examples/fastapi`.

## Before you copy it

- Sessions and notes live in one process's memory. A real app keeps both in its database, with the organisation's id on
  every row ([designing an app](../../docs/guide/designing-apps-for-matura.md)).
- The browser holds a random session id, never a token. Keep it that way, and serve the app over HTTPS: the cookie is
  then marked `Secure`.
- Take the organisation from the verified token (`s.who.tenant_id`), never from an address or a form, and check
  permissions (`note.write`), never the names of roles.
