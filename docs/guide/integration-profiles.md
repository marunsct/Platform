# Integration profiles and the webhook address

How an app tells Matura what it does, and what Matura then shows. For developers who write a manifest and operators who
read an app's page. The design is [ADR 0011](../adr/0011-integration-profiles.md); the levels are those of
[contract §10](../spec/03-app-integration-contract.md#10-any-language-or-framework).

## The integration block

```json
"integration": { "profile": "oidc" }
```

Say which profile the app is at. Leave the block out when you do not want to say: Matura then shows nothing about it
(and an older manifest without it works as before). `tenancy` and `services` mean what they always meant; the profile is
about how people and organisations reach the app, not about where its data is.

| Profile | Level | The app must | Matura guarantees |
|---|---|---|---|
| `gateway` (planned, not built) | 0 | be reachable only through the gateway | nothing yet |
| `oidc` | 1 | have a generic OIDC login and check the token | the token names one organisation and the person's permissions there |
| `directory` | 2 | also keep the contract tables | people and removals arrive within seconds; the change feed repairs gaps |
| `placement` | 3 | also route to per-organisation storage | storage that only that organisation's credentials reach |

Each profile includes the ones before it. `placement` needs a postgres service that can run in the `schema` or
`database` mode; a manifest that says `placement` without one is refused (422). A profile that is not one of the four
is refused too.

**`gateway` is planned, not built.** A manifest that newly says it is refused (422). An app that already says it keeps
it; Matura then tells people that it does not check it and that your own proxy must.

### The launch address of an `oidc` app

For the `oidc` profile, make the manifest's `launch.url` the app's "start sign-in" address: the address that sends the
browser to Matura's sign-in, such as `https://notes.example.com/oauth2/authorization/matura` (Spring Security),
`/login/generic_oauth` (Grafana) or `/auth/login`. The portal's tile records the organisation for the person's sign-in
and then opens this address, so every launch signs in again and lands in the organisation of the tile, also when the
app is already open in another one. A bare home page works only when the app is not signed in yet; applying a manifest
warns about it (`warning:` in `matura app apply`, `warnings` in the answer) and does not refuse it.
[Contract §2.4](../spec/03-app-integration-contract.md#24-choosing-and-switching-the-tenant) has the details.

## What it does not promise

None of the profiles says that the app shows organisation A only A's records. For `gateway`, `oidc` and `directory`
the guarantee ends at who gets in, and Matura says so in these words: **"Protected at the door only: keeping
organisations' records apart inside the app is the app's own work."** Unless the app's
[isolation level](isolation-levels.md) shows more (a conformance run, a checked database, or separate storage), do not
put several organisations' confidential data in an app that is only protected at the door.

The profile never changes the isolation level. The level rests on dated evidence; the profile is the app's statement and
is shown beside it.

## Where it is shown

- **Update from manifest** (operators): a change of the profile is marked in the preview, with what people will be told.
- **Apps**, the app's page (operators): **Integration**, with the guarantee and the sentence above.
- **App access**, under the app (organisation admins): **How *the app* joins Matura**, beside the isolation level.
- The [conformance kit](conformance.md) prints the declared profile at the top of its report and as `profile` in the
  JSON report. It tests nothing differently: it tests what the app does through its API, not whether a gateway stands
  in front.

A change of the profile changes the manifest, so a kit run recorded before it reads as made for another version of the
manifest (see [isolation levels](isolation-levels.md)): run the kit again.

## The webhook address

```json
"events": { "webhook_url": "https://notes.example.com/matura/events" }
```

Before, an operator registered the app's webhook endpoint by hand. With this line, applying the manifest does it
(`matura app apply`, or **Update from manifest** in the portal):

| The manifest | Applying does | The secret |
|---|---|---|
| names an address no endpoint has | makes the endpoint | shown **once**, in the apply answer |
| names the address an endpoint has | nothing | none |
| names a new address, and an endpoint has the old one | gives that endpoint the new address, keeping its secret and position | none |
| no longer names an address | nothing: the endpoint stays and keeps receiving events | none |

The preview and `--dry-run` show the same states and make nothing. The address follows the rules of the endpoint API:
`https` (plain `http` only in a development installation), no user name or password, no fragment, at most 2000
characters; anything else is refused (422). It may be a private address, as for endpoints made by hand. The endpoint is
found by its address: one you made by hand at the same address is the same endpoint, and one whose address you changed
by hand is no longer found (the next apply makes another). The audit log records `app.webhook.created` or
`app.webhook.updated` with `source: manifest`, never the secret.

**Keep the secret when you see it.** `matura app apply` prints `webhook signing secret (shown once, store it now)` in a terminal, or writes it to `--secrets-file`; the
portal shows it in a dialog that a click outside does not close, after the client secret when the apply made one too. The
answer is never stored for an `Idempotency-Key`: a retry of the same request answers 409. If you lose the secret, rotate
it: **Rotate secret** on the webhook in the portal, or `POST /admin/v1/apps/{app}/webhooks/{id}:rotate-secret`. The old
secret goes on signing for a day (`overlap_seconds`), so the receiver can change over
([key rotation](key-rotation.md#webhook-and-audit-stream-secrets)).

To stop events, delete the webhook (**Delete** on the endpoint): leaving the line out never does it. An endpoint receives
every event of the app's feed; the manifest has no event list because endpoints have none.

## Claims under your own names, and sign-out from Keycloak

Both are in the manifest's `auth` block and are made by applying the manifest. They are meant for an app with a generic
OIDC login (profile `oidc`) that cannot, or should not, be changed to read Matura's claim names.

```json
"auth": {
  "claims": { "roles": "groups", "permissions": "permissions" },
  "backchannel_logout_uri": "https://notes.example.com/auth/backchannel-logout"
}
```

### `auth.claims`

Matura issues the person's roles in the app as `roles` and their permissions as `perms` (contract §2). `claims.roles`
and `claims.permissions` add a copy under the name your login library already reads (`groups`, `permissions`, a
name of your own). Both are lists of strings. The standard claims stay: the SDK reads those.

- **Always inline.** The permissions claim always holds the whole list. Matura then never sends `perms_ref` to this
  app, however many permissions the person has (the usual switch is above 40).
- **Names.** At most 40 characters of letters, digits, `_`, `-` and `:`, starting with a letter or `_`; no dots (Keycloak
  reads a dot as a nested claim). The two names must differ.
- **Reserved names** are refused (422): Matura's own (`tid`, `tenant`, `wid`, `troles`, `roles`, `perms`, `perms_ref`,
  `ver`, `pmode`, `kind`, `act`), the registered and OpenID claims (`iss`, `sub`, `aud`, `exp`, `nbf`, `iat`, `jti`, `typ`,
  `azp`, `sid`, `scope`, `acr`, `amr`, `email`, `name`, and the rest of the list in the contract) and Keycloak's
  (`realm_access`, `resource_access`, `allowed-origins`). Case does not matter. Keycloak's mapper checks the rule again.
- **Size.** Tokens aim at about 2 KB. A claim is issued twice, so the names of all the app's roles may take at most 300
  bytes (each name counts its length plus 3) and those of all its permissions at most 600. A manifest over the bound is
  refused (422) with the figure. The way out is to shorten the names, or leave `claims.permissions` out and read
  `perms_ref`.

The preview marks a change of the claims with the effect `claims`.

### `auth.backchannel_logout_uri`

When a person's Keycloak session ends (sign-out, expiry, an administrator), Keycloak POSTs a *logout token* to this
address, so the app can end its own session at once instead of at the next refresh
([OpenID Connect Back-Channel Logout 1.0](https://openid.net/specs/openid-connect-backchannel-1_0.html)). Matura sets
the address on the app's client and asks for the session id (`backchannel.logout.session.required`).

- **Address.** `https`, no user name or password, no fragment, at most 2000 characters (plain `http` only in a
  development installation), as for the webhook address. Because Keycloak, not maturad, makes the call, maturad also
  checks when the manifest is applied that the address is public, or one the operator allows with
  `MATURA_OUTBOUND_ALLOW`; anything else is refused (422). An address that does not resolve is refused too.
- **What the app receives.** A form POST with `logout_token=<JWT>`, signed by the realm's key (the same keys as the
  access tokens; its algorithm is the one Keycloak signs the app's tokens with, RS256 unless the realm says otherwise).
  Check the signature against the realm's JWKS, `iss`, `aud` (your client id) and `iat`, and that the token has
  `events["http://schemas.openid.net/event/backchannel-logout"]` and **no `nonce`**. It has `sid` (the Keycloak session
  id, the same value as the `sid` of the access tokens of that session), `sub` (the user id), or both: end every session
  of your app that holds that `sid`, or all of that `sub`'s sessions when there is no `sid`. Answer `200` (or `204`);
  Keycloak does not retry, so answer after you have ended the session.
- **Not an access token.** A logout token has `typ` `Logout`; an access-token check (contract §2.1) refuses it. The
  matura SDK's verifier refuses it by design. Check it with your OIDC library's logout-token function, or by the list
  above.
- **Clearing.** Leave the line out and the next apply clears the address on the client.
- **Public or confidential client.** The address does not depend on the kind of client. See the note below.

The preview marks it with the effect `logout`, and the client's own change list says `backchannel_logout_uri`.

**What to run against a real Keycloak.** Matura's tests use a fake admin API, so they show that the attributes are written
(`backchannel.logout.url`, `backchannel.logout.session.required`) but not that Keycloak then calls the address, nor
the exact claims and header of its logout token, nor whether it does so for a public client. Do that once per Keycloak
version before relying on it.

## The manifest hash

`auth.claims` and `auth.backchannel_logout_uri` are part of the manifest, so they are part of `store.ManifestHash`. A
change of either makes recorded conformance runs read as made for another version of the manifest: run the kit again.
