# Sign people in to an Express app with Matura

## What you get

- People sign in with Matura; every route knows the person, their organisation and what they may do.
- Tokens stay in your backend. The browser holds a cookie it cannot read; the session renews itself.
- Switching organisation, a second factor for dangerous actions, and bearer tokens for scripts and agents.

## Before you start

You need Git, Docker, Go 1.27 or later and Node.js 20 or later. This starts a Matura for tests and prints who can sign in:

```sh
git clone https://github.com/marunsct/Platform matura && cd matura && make quickstart
go build -o bin/ ./cmd/matura ./cmd/matura-conformance
export MATURA_SRC="$PWD" PATH="$PWD/bin:$PATH" MATURA_URL=http://localhost:6001
```

In your app's folder, install the SDK from there (it is not published yet):

```sh
mkdir -p vendor && (cd "$MATURA_SRC/sdk/typescript" && npm ci && npm pack --pack-destination "$OLDPWD/vendor")
npm install express ./vendor/matura-sdk-*.tgz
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

**`server.mjs`**
```js
import express from "express";
import { createSignIn } from "@matura/sdk/signin";

const signIn = createSignIn.fromEnv();
const app = express();
app.use(signIn.express()); // /auth/sign-in, /auth/callback, /auth/sign-out, /auth/switch, /auth/me, /auth/organisations
app.use(express.urlencoded());

const notes = new Map(); // yours are in a database, with the organisation's id on every row
const escape = (s) => String(s).replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
const page = (p, items) => `<h1>Notes of ${escape(p.tenantSlug)}</h1><p>Signed in as ${escape(p.email)}</p><ul>${items}</ul>
<form method="post" action="/notes"><input name="text" required><button>Add</button></form>
<form method="post" action="/auth/switch"><button name="organisation" value="@choose">Switch organisation</button></form>
<form method="post" action="/auth/sign-out"><button>Sign out</button></form>`;

app.get("/", (req, res) => res.send('<h1>My app</h1><a href="/notes">Notes</a>'));

app.get("/notes", signIn.requireUser(), (req, res) => {
  const { principal } = req.matura;
  if (!principal.has("note.read")) { // a member to whom nobody gave a role in this app
    return res.status(403).send(`${escape(principal.email)} has no access yet. Ask an admin of your organisation.`);
  }
  res.send(page(principal, (notes.get(principal.tenantId) ?? []).map((n) => `<li>${escape(n)}</li>`).join("")));
});

app.post("/notes", signIn.requireUser({ permission: "note.write" }), (req, res) => {
  const { tenantId } = req.matura.principal;
  notes.set(tenantId, [...(notes.get(tenantId) ?? []), String(req.body?.text ?? "")]);
  res.redirect(303, "/notes");
});

app.get("/admin", signIn.requireUser({ permission: "note.write", stepUp: true }), (req, res) => {
  res.send("For people who may write, after a second factor");
});

// with the session, or Authorization: Bearer from a script or an agent
app.get("/api/notes", signIn.requireUser({ permission: "note.read", bearer: true }), (req, res) => {
  res.json(notes.get(req.matura.principal.tenantId) ?? []);
});

app.listen(8000);
```

Keep the settings in `.env`, and `.env` and `secrets.json` out of Git.
Start the app with `node --env-file=.env server.mjs` and open http://localhost:8000/notes.

## 4. Prove it

The checker plays Matura, so none need run. This starts it, then your app with the settings it prints:

```sh
matura-conformance signin --app http://localhost:8000 --page /notes --forbidden /admin --step-up /admin \
  --api /api/notes --wait 2m > signin.log 2>&1 & checker=$!
until grep MATURA_ISSUER= signin.log > signin.env || ! kill -0 $checker; do sleep 1; done
env $(cat signin.env) node server.mjs > app.log 2>&1 & app=$!
wait $checker; kill $app; cat signin.log
```

The last line must be `20 of 20 checks passed`. `FAILED` lines say what to change; `app.log` has your app's errors.

## 5. Check a permission

Name it under `permissions` in the manifest, give it to roles there, and apply again. The code asks for the permission,
never for a role: `signIn.requireUser({ permission: "note.write" })`, or
`principal.has("note.write")` in a handler.

## 6. Next

- Several processes, a session store, your own error page: [the SDK's guide](https://github.com/marunsct/Platform/blob/main/sdk/typescript/README.md#sign-people-in-maturasdksignin).
- Lists of people, storage per organisation: [designing an app](https://github.com/marunsct/Platform/blob/main/docs/guide/designing-apps-for-matura.md).
- An example with an image of its own: [`examples/express`](https://github.com/marunsct/Platform/tree/main/examples/express).

## Mistakes to avoid

- Taking the organisation from an address, a header or a form. It is `req.matura.principal.tenantId`, from the token.
- Reading "no permissions" as "everything". A token with over 40 only refers to them: give `createSignIn` `rolePermissions`.
- Changing something in a `GET` route: other sites can call it. The kit guards the other methods.
- Several processes without sticky sessions or a store: two that renew one session sign the person out.
- Secrets in Git or in a CI log. `--secrets-file` writes them to a file only you can read.
