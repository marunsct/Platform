# API keys

An API key lets a script use **one app** of one organisation without a sign-in. The script sends it as
`Authorization: Bearer mk_…`; the app asks Matura what the key may do.

- A key belongs to a **holder**: a person (their own key), or a service account (the organisation's key). AI agents have
  none: they get tokens ([agents](agents.md)).
- It carries only the permissions ticked when it was made, and at each use only those its holder still has. When the
  holder loses a role, the key loses it too.
- It carries no role and no second factor, and works at no other app, and not at Matura's own API.
- It ends on its date (90 days unless you choose, 365 at most), when revoked, and when its holder leaves the organisation
  or is erased. It pauses while the holder, the organisation or the app there is deactivated.

## Make a key

| Whose | Where |
|---|---|
| Your own | portal: **My account** → **API keys** → **New key** |
| A service account's (owners and admins) | portal: **Agents**, on its row **API keys** → **New key** |
| Either, from a program with a person's sign-in | `POST /v1/me/api-keys`, `POST /v1/tenants/{tid}/agents/{id}/api-keys` |

Choose the app, a name, the permissions and how long it lives. The key is shown **once**: Matura keeps only its SHA-256.
A person holds up to 20 live keys in an organisation, an organisation 500. To replace one, make the new key, change the
script, then revoke the old one.

Permissions given in one workspace only do not count: a key has what its holder may do in the default workspace.

If a key may have leaked, revoke it. Signing out everywhere, or stopping someone's tokens, does not end their keys.
Keys start with `mk_`, so that secret scanners can find them.

## Take keys in your app

Your server needs [the app's own secret](../user-guide/developers.md#how-to-get-your-apps-secret), also when its sign-in
client is a public one. With the sign-in kit, set `MATURA_URL` and `MATURA_APP_SECRET` (and `MATURA_APP`, the app's slug,
when that is not its client id). Every route that takes bearer tokens then takes keys:

| | Route |
|---|---|
| Python | `Depends(signin.require("note.read", bearer=True))` |
| TypeScript | `signIn.withSession(handler, { permission: "note.read", bearer: true })` |
| Go | `kit.Require(h, maturasignin.WithPermission("note.read"), maturasignin.WithBearer())` |

The handler gets the usual principal; `api_key` (`apiKey`, `APIKey`) says which key it was. A route that needs a second
factor answers a key 403 `key_not_allowed`. Without `MATURA_APP_SECRET` a key is refused like any unknown token.

Without the kit, verify the value yourself when it starts with `mk_`:

```python
keys = ApiKeys(MaturaAPI(MATURA_URL, "notes", CLIENT_ID, MATURA_APP_SECRET))  # one per process
principal = await keys.verify(value)                                          # None: answer 401
```

```ts
const keys = apiKeys({ baseUrl: MATURA_URL, clientId: CLIENT_ID, clientSecret: MATURA_APP_SECRET }, "notes");
const principal = await keys.verify(value); // null: answer 401
```

```go
keys := matura.NewAPIKeys(matura.NewClient(maturaURL, clientID, appSecret), "notes")
principal, err := keys.Verify(ctx, value) // errors.Is(err, matura.ErrInvalidAPIKey): answer 401
```

In any other language: `POST /v1/apps/{app}/api-keys:verify` with `{"key": "mk_…"}` and the app's client id and secret
(HTTP Basic). The answer is `{"active": false}`, or `active`, `ttl` and `principal`: claims named as in an access token.
Keep it for `ttl` seconds at most, under a hash of the key.

- **Up to 60 seconds.** The SDKs keep an answer for a minute, so a revoked key or a lost permission stops within that time.
- **When Matura is away,** requests with a key get 503 after a minute at most. People's sessions go on. Nothing is accepted
  that was not verified.
- **Limit requests with wrong keys** as you limit sign-in attempts: each new wrong key is a question to Matura, and counts
  against your app's limit there.
- **Never log the `Authorization` header.** Write the principal's `user_id` and key id into your own log.

## What an organisation decides

**Settings → Security policy**: **API keys**, allowed or not, and the **longest life of a key**.

- **Not allowed** stops every key of the organisation within a minute, and nobody can make one. Admins can turn keys off;
  only owners allow them again, and the keys that were not revoked then work again.
- A shorter longest life counts for keys made from then on. Revoke older ones.
- **A key works without a second factor.** Where the organisation requires one, people make a key only from a sign-in that
  had it (with the organisation's own identity provider, that provider decides). If scripts must not get round the rule,
  turn keys off.
- The IP allow-list covers Matura, not your apps: a key works from any address the app accepts.

Owners and admins see every key, never its secret, and revoke any: `GET /v1/tenants/{tid}/api-keys`, `DELETE …/{id}`; a
service account's also on **Agents**. The [audit log](../user-guide/organisation-admins.md#how-to-read-and-export-the-audit-log)
says who made and revoked each, and when it was first used.
