# Sign people in to a FastAPI app with Matura

## What you get

- People sign in with Matura; every route knows the person, their organisation and what they may do.
- Tokens stay in your backend. The browser holds a cookie it cannot read; the session renews itself.
- Switching organisation, a second factor for dangerous actions, and bearer tokens for scripts and agents.

## Before you start

You need Git, Docker, Go 1.27 or later and Python 3.11 or later. This starts a Matura for tests and prints who can sign in:

```sh
git clone https://github.com/marunsct/Platform matura && cd matura && make quickstart
go build -o bin/ ./cmd/matura ./cmd/matura-conformance
export MATURA_SRC="$PWD" PATH="$PWD/bin:$PATH" MATURA_URL=http://localhost:6001
```

In your app's folder, install the SDK from there (it is not published yet):

```sh
pip install "$MATURA_SRC/sdk/python[fastapi]" uvicorn python-multipart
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

**`app.py`**
```python
from html import escape

from fastapi import Depends, FastAPI, Form
from fastapi.responses import HTMLResponse, RedirectResponse
from matura.signin import Session, SignIn

app = FastAPI()
signin = SignIn.from_env()
signin.install(app)  # /auth/sign-in, /auth/callback, /auth/sign-out, /auth/switch, /auth/me, /auth/organisations
notes: dict[str, list[str]] = {}  # yours are in a database, with the organisation's id on every row

PAGE = """<h1>Notes of {organisation}</h1><p>Signed in as {email}</p><ul>{items}</ul>
<form method="post" action="/notes"><input name="text" required><button>Add</button></form>
<form method="post" action="/auth/switch"><button name="organisation" value="@choose">Switch organisation</button></form>
<form method="post" action="/auth/sign-out"><button>Sign out</button></form>"""


@app.get("/", response_class=HTMLResponse)
async def start():
    return '<h1>My app</h1><a href="/notes">Notes</a>'


@app.get("/notes", response_class=HTMLResponse)
async def show(s: Session = Depends(signin.require())):
    p = s.principal
    if not p.has("note.read"):  # a member to whom nobody gave a role in this app
        return HTMLResponse(f"{escape(p.email)} has no access yet. Ask an admin of your organisation.", 403)
    items = "".join(f"<li>{escape(n)}</li>" for n in notes.get(p.tenant_id, []))
    return PAGE.format(organisation=escape(p.tenant_slug or ""), email=escape(p.email), items=items)


@app.post("/notes")
async def add(text: str = Form(), s: Session = Depends(signin.require(permission="note.write"))):
    notes.setdefault(s.principal.tenant_id, []).append(text)
    return RedirectResponse("/notes", 303)


@app.get("/admin")  # asks for a second factor
async def admin(s: Session = Depends(signin.require(permission="note.write", step_up=True))):
    return "For people who may write, after a second factor"


@app.get("/api/notes")  # with the session, or Authorization: Bearer from a script or an agent
async def api(s: Session = Depends(signin.require(permission="note.read", bearer=True))):
    return notes.get(s.principal.tenant_id, [])
```

Keep the settings in `.env`, and `.env` and `secrets.json` out of Git.
Start the app with `set -a; . ./.env; set +a; uvicorn app:app --port 8000` and open http://localhost:8000/notes.

## 4. Prove it

The checker plays Matura, so none need run. This starts it, then your app with the settings it prints:

```sh
matura-conformance signin --app http://localhost:8000 --page /notes --forbidden /admin --step-up /admin \
  --api /api/notes --wait 2m > signin.log 2>&1 & checker=$!
until grep MATURA_ISSUER= signin.log > signin.env || ! kill -0 $checker; do sleep 1; done
env $(cat signin.env) uvicorn app:app --port 8000 > app.log 2>&1 & app=$!
wait $checker; kill $app; cat signin.log
```

The last line must be `20 of 20 checks passed`. `FAILED` lines say what to change; `app.log` has your app's errors.

## 5. Check a permission

Name it under `permissions` in the manifest, give it to roles there, and apply again. The code asks for the permission,
never for a role: `signin.require(permission="note.write")`, or
`s.principal.has("note.write")` in a handler.

## 6. Next

- Several processes, a session store, your own error page: [the SDK's guide](https://github.com/marunsct/Platform/blob/main/sdk/python/README.md#sign-people-in).
- Lists of people, storage per organisation: [designing an app](https://github.com/marunsct/Platform/blob/main/docs/guide/designing-apps-for-matura.md).
- An example with an image of its own: [`examples/fastapi`](https://github.com/marunsct/Platform/tree/main/examples/fastapi).

## Mistakes to avoid

- Taking the organisation from an address, a header or a form. It is `s.principal.tenant_id`, from the token.
- Reading "no permissions" as "everything". A token with over 40 only refers to them: give `SignIn` `role_permissions=`.
- Changing something in a `GET` route: other sites can call it. The kit guards the other methods.
- Several processes without sticky sessions or a store: two that renew one session sign the person out.
- Secrets in Git or in a CI log. `--secrets-file` writes them to a file only you can read.
