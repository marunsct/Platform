# Enterprise single sign-on

This guide is for tenant owners and administrators connecting their company's identity provider (IdP), and for app developers
who want "Sign in with your company account" to work. Reference: [technical specification §16–17](../spec/02-technical-specification.md#17-enterprise-sso-ts13).

## 1. Prove you own your email domain

Sign-ins through your IdP are accepted only for addresses in domains your organisation has verified. That stops an
IdP from signing in someone else's address.

```sh
curl -X POST "$MATURA/v1/tenants/$TID/domains" -H "Authorization: Bearer $TOKEN" \
     -H 'Content-Type: application/json' -d '{"domain": "acme.com"}'
# → {"domain": "acme.com", "record_name": "_matura-challenge.acme.com",
#    "record_value": "matura-verification=Q2h…", "verified": false, …}
```

Publish a DNS TXT record named `record_name` with the value `record_value`, wait for it to propagate, then:

```sh
curl -X POST "$MATURA/v1/tenants/$TID/domains/acme.com:verify" -H "Authorization: Bearer $TOKEN"
```

A 422 `domain-not-verified` says what was found; try again later. A domain can be verified by one organisation only.
Keep the record published: Matura looks it up again every 30 days. A domain whose record is gone stays verified, but
`last_error` says what the check found (`last_checked_at` when), your audit log shows `domain.check_failed`, and the
installation's readiness report lists it until the record is back (`domain.check_passed`; `…:verify` checks at once).
When an organisation is deleted, its domains are released at the end of the deletion, so another organisation can
verify them.
Only owners remove a verified domain, and while SSO only is on (below) the last one cannot be removed: turn the rule
off first, or verify another domain.
Verifying a domain also lets your owners and admins manage the sessions and second factors of people with addresses
in it, even when they belong to other organisations too. Without it, you manage only accounts your organisation
created (through SCIM or a temporary-password invitation); belonging to no other organisation is not enough.

**The installation's operator accounts are the exception.** An account that holds the operator role
(`matura-operator`, or the role `MATURA_OPERATOR_ROLE` names, held directly, through a composite role or through a
group) is managed by operators only, whatever domain its address is in and whoever created it:

- Your owners and admins can still add it as a member and remove it, but listing its sessions, signing it out and
  resetting its second factors answer 403 `not-governed`.
- SCIM does not link it (409). If you provision it already, SCIM changes your organisation's record and membership
  only: the account's email, name and sign-in stay as they are, and it is never signed out or erased.
- Your identity provider cannot sign it in for the first time while it has no second factor. Its holder signs in
  without your identity provider and sets one up first. One that has a second factor is linked, and asked for it.

maturad asks Keycloak for the account's roles each time. While Keycloak does not answer, these requests answer 503
and leave the account alone; try again.

Operators: give operator accounts addresses in a domain that no organisation verifies, and keep them apart from
people's everyday accounts.

## 2. Connect the identity provider

You need an owner account and a verified domain. Admins can see the connection but not change it.

**Who controls the identity provider controls the accounts.** It can sign in as anyone whose address is in your
verified domains, your owners included, without asking for a second factor they set up in Matura. Give access to its
administration only to people you would trust as owners. If an earlier version let an admin create your connection,
an owner should check that it points where you expect (`sso.created` in the audit log shows who made it). Create an application in your IdP first, using the
values Matura shows under **Set-up steps** on the portal's **Single sign-on** page, or after you connect.

### What your IT administrator needs

**Set-up steps** lists what to do at the identity provider, by SAML or OpenID Connect, with your organisation's values,
before anything is connected. **Copy the message** gives the same as text to send to the person who runs it. It holds no
secret. They send back the SAML metadata file, or for OpenID Connect the issuer URL and client ID by mail and the client
secret by a way you trust, not by mail. The steps are the same for every provider: names in its console may differ.

`GET /v1/tenants/$TID/sso/setup` (owners and admins) has the values: `redirect_uri`, `entity_id`, `idp_hint`,
`scim_base_url` and your verified `domains`. `sp_metadata_url` appears once a SAML connection exists; before that,
enter the entity ID and the assertion consumer service URL (`redirect_uri`) by hand.

To test the connection, open the portal in a private window, add `&kc_idp_hint=t-<slug>` (the `idp_hint`) to the end of
the sign-in page's address, and press Enter.

### OIDC (Okta, Microsoft Entra ID, Google Workspace, Auth0, Keycloak…)

```sh
curl -X POST "$MATURA/v1/tenants/$TID/sso" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "protocol": "oidc",
  "discovery_url": "https://login.microsoftonline.com/<tenant-id>/v2.0",
  "client_id": "…", "client_secret": "…",
  "default_tenant_role": "member"
}'
```

`discovery_url` is the issuer or its `/.well-known/openid-configuration`. The identity provider's URLs, and the endpoints its discovery document or metadata names, must be public
addresses; for one on a private network, ask the operator to allow it (`MATURA_OUTBOUND_ALLOW`).
In the IdP, register the returned
`redirect_uri` (`https://<keycloak>/realms/matura/broker/t-<slug>/endpoint`) and grant the `openid email profile`
scopes. The client secret is stored encrypted and never shown again.

### SAML 2.0 (ADFS, Ping, OneLogin, JumpCloud…)

```sh
curl -X POST "$MATURA/v1/tenants/$TID/sso" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "protocol": "saml",
  "metadata_url": "https://idp.acme.com/metadata.xml",
  "email_attribute": "email", "first_name_attribute": "firstName", "last_name_attribute": "lastName"
}'
```

In the IdP, create a SAML application from the returned `metadata_url` (or enter `entity_id` and the assertion
consumer service URL `redirect_uri` by hand), send NameID in email format, sign assertions, and release the email,
first-name and last-name attributes under the names you gave (defaults `email`, `firstName`, `lastName`).

**If the metadata is not reachable from Keycloak**, upload it as a file: in the portal choose **File** under
"Identity provider metadata", or send the XML as `metadata_xml` instead of `metadata_url`:

```sh
jq -n --rawfile xml metadata.xml '{protocol: "saml", metadata_xml: $xml}' |
  curl -X POST "$MATURA/v1/tenants/$TID/sso" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d @-
```

The file is UTF-8, at most 256 kB, without a document type declaration. Matura keeps its hash and the time, not the file.
The artifact resolution endpoint it names, which Keycloak may call, must be a public address, as above.

`GET /v1/tenants/$TID/sso` shows the connection again; `DELETE` removes it (and the links between accounts and the IdP).

## 3. What happens at sign-in

- The IdP must assert an email in one of your verified domains, or the sign-in is refused.
- A person signing in for the first time gets an account, or is linked to the existing account with that email.
- An existing account that never verified its address is **not** linked if anyone could be using it: it has a
  password, a passkey or another credential, a social or other identity-provider link, a user directory behind it, or
  a sign-up waiting for the address to be verified. Whoever made it has not shown that they hold the address. The
  sign-in is refused; the operator deletes that account (Keycloak's admin console, and **Installation, then Users** if
  Matura lists it), and the person signs in again. Nobody should verify an account they did not create. An unverified
  account with none of these, as a [user import](migrating.md) leaves one, is linked.
- They join your organisation with `default_tenant_role` (member unless you chose admin or billing), the
  [role collections given to everyone who joins](../user-guide/organisation-admins.md#how-to-use-role-collections)
  and what their directory groups give; no app's default role, and nothing else. Organisations that had single
  sign-on when access became only through roles got a collection **New members (as before …)** that gives each
  enabled app's default role to everyone who joins, as before
  ([the upgrade](../user-guide/organisation-admins.md#how-to-review-access-after-the-upgrade)); change it or turn it
  off. Someone whose membership you deactivated is refused.
- If the connection takes [groups from sign-in](#7a-roles-from-groups-at-sign-in), those the IdP sent replace the ones of
  the last sign-in, and the roles they are mapped to follow.
- To stop people joining at sign-in, owners set `jit_provisioning` to `off`
  (`PATCH /v1/tenants/$TID/sso` with `{"jit_provisioning": "off"}`; `on` is the default). Only people who are already
  active members then get in; everyone else is refused ("your organisation has not given you access: ask its admin to
  add you", `not_provisioned`), before an account is made for them. Add people by invitation, import or
  [SCIM](scim.md).
- Someone who was removed from your organisation joins again at their next sign-in, unless you have a live
  [SCIM](scim.md) token: your directory decides who belongs then, and the sign-in is refused ("your organisation's
  directory has not assigned you", `not_provisioned`) until it provisions them again. This covers a removal by hand
  too. It cannot recognise someone whose account was erased, as SCIM `DELETE` does to an account it created that
  belongs to no other organisation: your identity provider must also stop letting them sign in.
- Multi-factor authentication is your IdP's job for these sign-ins; Matura's `require_mfa` applies to password and
  social sign-ins. A session your IdP opened gets app tokens for your organisation without a second factor from
  Matura, but not for another organisation of that person that requires one (`mfa_required`, until a step-up), and a
  session opened any other way (another organisation's IdP included) gets none for yours until it gives one.

## 4. Send people to their IdP (home-realm discovery)

Apps ask Matura where an address signs in, then add `kc_idp_hint` to the authorisation request so Keycloak goes
straight to the IdP. Ask from your backend (or through a proxy on your own origin): the endpoint sends no CORS headers,
so a page on another origin cannot read the answer.

```js
const r = await fetch(`${MATURA}/v1/sso/discover?email=${encodeURIComponent(email)}`).then(r => r.json());
// {"sso": true, "idp_hint": "t-acme", "tenant": "acme"}  or  {"sso": false}
const auth = new URL(`${ISSUER}/protocol/openid-connect/auth`);
auth.search = new URLSearchParams({ client_id, redirect_uri, response_type: "code", scope: "openid",
  code_challenge, code_challenge_method: "S256", login_hint: email,
  ...(r.sso ? { kc_idp_hint: r.idp_hint, matura_tenant: r.tenant } : {}) });
location.assign(auth);
```

Pass both: `kc_idp_hint` alone signs the person in at their IdP but names no organisation, so someone in several is
shown the organisation chooser with yours preselected (technical specification §6) instead of going straight in, and
with `matura_tenant=@last` or `prompt=none` may get a token for another organisation.

The endpoint is public and needs no token. Without `kc_idp_hint` people see Keycloak's normal sign-in page (tenant
IdPs are hidden there).

## 5. Sessions and second factors

| Who | Can |
|---|---|
| Everyone | `GET /v1/me/sessions`, end one (`DELETE /v1/me/sessions/{id}`), all (`DELETE /v1/me/sessions`) or all others (`?keep_current=true`); `GET /v1/me/mfa` |
| Owners, admins | for members they govern (email in a verified domain, or an account the organisation created): list sessions, `POST …/members/{uid}:sign-out`, `POST …/members/{uid}:reset-mfa`; admins not for owners |

A sign-in that needs a second factor fails, with a message that asks for an administrator, when the realm cannot
provide one (the enrolment action disabled, or the second-factor steps switched off): see
[passkeys instead of an authenticator app](kubernetes.md#a-second-factor-for-operators).

Set `require_mfa` (**Require a second factor** on the portal's **Settings** page) in the [security policy](../spec/02-technical-specification.md#134-security-policies): members
without a second factor are asked to set up an authenticator app at their next password sign-in, and everyone with
one is asked for it. Anyone who has or sets up a second factor is also asked to save recovery codes, which stand in
for a lost device. A forgotten password needs the second factor as well as the emailed link. The rule also holds
whenever an app asks for a token: someone who joined your organisation during a sign-in without a second factor, or
was signed in when you turned the rule on, gets `access_denied` `mfa_required` until the app sends them back with
`acr_values=2`. `session_max_age` and
`idle_timeout` end sign-ins that are too old or idle when an app asks for a new token.

## 6. Require single sign-on

Owners only: **Require single sign-on** on the portal's **Settings** page, or

```sh
curl -X PATCH "$MATURA/v1/tenants/$TID/sso" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
     -d '{"sso_only": true}'
```

From then on, people with an address in your verified domains sign in only through your IdP. Their passwords,
passkeys, social sign-ins, sign-ups and forgotten-password links are refused with "your organisation requires single
sign-on". Test a sign-in through the IdP first. People already signed in stay so until their session ends; sign them
out to apply it at once. Addresses outside your domains are not affected.

**Break-glass.** Your organisation's owners keep password (or passkey) sign-in in the browser and the
forgotten-password link, so you can still get in when the IdP is down or misconfigured. A second factor is always
required of them there: an owner without one enrols it at that sign-in, so have at least one owner set it up (and
store the recovery codes) before you need it. An owner who joined through the IdP has no password until they use
"Forgot password". Each use appears in your audit log as `sso.break_glass`. Keep the number of owners small.

The rule goes by the account's current address. Remove people who leave (or provision with
[SCIM](scim.md)): do not rely on SSO-only to remove their membership. Turn it off with `{"sso_only": false}`.

### Updating a realm imported earlier

Keycloak imports the realm file only when the realm does not exist. A realm made by an earlier version keeps its old
flows: `require_mfa` still works at sign-in (but is not checked again when apps ask for tokens), step-up does not, and turning SSO-only on answers `realm-outdated`. Upgrade maturad
and the Keycloak image first, then, in the admin console, recreate from `keycloak/realm/matura-realm.json` every flow
whose alias starts with `matura` (each execution with its requirement, order and settings), and bind
`matura browser`, `matura registration`, `matura reset credentials` and `matura direct grant` as the realm's flows.
Check that the required action "Recovery Authentication Codes" is enabled, and register the
[organisation chooser](kubernetes.md#adding-the-organisation-chooser-to-an-existing-realm). Social providers keep using
`matura post broker login` and tenant providers `matura sso post login`, so those two are changed in place. Bind the
new flows only when all are complete, and test a sign-in with an administrator session left open. The current flows
also ask [operators for a second factor](kubernetes.md#a-second-factor-for-operators); a realm whose flows are current
but older than that rule gets it from `keycloak/require_operator_second_factor.py`.
`keycloak/update_realm.py --apply`, which the chart runs after every upgrade
([what it does](kubernetes.md#updating-an-existing-realm)), also switches off the
password grant of the realm's client `admin-cli`, so that people sign in through the browser flows only.

## 7. Change the connection

When your identity provider's settings change (an expired or rotated OIDC client secret, a new discovery URL, a new
SAML metadata address), owners click **Edit** on the connection in the portal, or send the new settings with `PUT`; the protocol stays
the same:

```sh
curl -X PUT "$MATURA/v1/tenants/$TID/sso" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
     -H 'If-Match: "<version>"' -d '{
  "protocol": "oidc",
  "discovery_url": "https://login.microsoftonline.com/<tenant-id>/v2.0",
  "client_id": "…", "client_secret": "<the new secret>"
}'
```

Keycloak reads the discovery document or metadata again and its identity provider is updated in place: the links
between accounts and your IdP stay, and so do `sso_only` and `jit_provisioning`. Leave out `client_secret` to keep the
stored one; a `display_name`, `default_tenant_role` or SAML attribute name you leave out keeps its current value.
`If-Match` is optional (412 when the connection changed meanwhile). It is recorded as `sso.updated`.
For a connection made from a metadata file, send the new file as `metadata_xml` (portal: **Edit**, "Upload a new file");
without one the metadata stays and only the other settings change.

When only the IdP's own metadata changed, for example after it rolled its SAML signing certificate, owners and admins
read it again without retyping anything:

```sh
curl -X POST "$MATURA/v1/tenants/$TID/sso:refresh" -H "Authorization: Bearer $TOKEN"
```

That is recorded as `sso.refreshed`. For SAML, the connection shows `certificate_expires_at`: when the last of the
IdP's signing certificates expires and sign-ins stop. Matura mails your owners 30 days before
(`sso.certificate_expiring` in the audit log), and the installation's readiness report flags it. Publish the new
certificate at the IdP before then, and refresh. Uploaded metadata cannot be read again (409 `metadata-uploaded`):
upload the new file.

## 7a. Roles from groups at sign-in

Without [SCIM](scim.md), the groups your IdP sends when a person signs in can give them roles.

1. [Require single sign-on](#6-require-single-sign-on). Only then does every sign-in bring the groups.
2. Have the IdP send each person's groups as a list of names, and only the groups you need here:
   - **Microsoft Entra ID**: add a groups claim to the application, limited to the groups assigned to it. It sends object
     ids unless you choose names; map whichever arrives. By OIDC the claim is `groups`, by SAML
     `http://schemas.microsoft.com/ws/2008/06/identity/claims/groups`. For a person in very many groups (about 200, by
     SAML 150) Entra sends no list, and that person loses the roles from groups.
   - **Okta**: by SAML, a group attribute statement; by OIDC, a groups claim that comes with the scopes `openid email
     profile`, the only ones Matura asks for.
   - **Google Workspace**: by SAML, group membership in the application's attribute mapping. Google sends no groups by OIDC.
3. As an owner, open **Single sign-on**, click **Edit** and fill in **Groups claim or attribute**, or send the connection's
   settings with `PUT …/sso` and `"groups_claim": "groups"` (empty: none; left out: as it is). In an OIDC claim's name a
   dot leads into a nested claim; write `\.` for a dot in the name itself.
4. Sign in once. The page, and `sign_in_groups` in `GET …/sso`, shows the groups that arrived.
5. [Map each group](scim.md#5-map-groups-to-app-roles) to an app role or a role collection.

What holds:

- The groups count in your organisation only, and never make anyone an owner or admin of it.
- **A change at the IdP arrives at the person's next sign-in.** Until then they keep their roles, and so do their API
  keys. `session_max_age` in the [security policy](#5-sessions-and-second-factors) limits how long that can be for someone
  who is signed in. Remove people who leave: someone who never signs in again keeps what they had.
- While you have a live SCIM token, your directory decides: groups in a sign-in are not used, and a person's earlier ones
  go at their next sign-in.
- Single sign-on stays required while the claim is set (409 `groups-claim-set`). Taking the claim out, or deleting the
  connection, takes away the roles it gave at once. Someone whose address left your domains loses theirs when they sign
  in another way.
- At most 200 groups a person, each name at most 255 characters; the rest are left out. Your audit log has each change as
  `sso.groups_changed`.
- Apps do not see these groups: they are not SCIM groups, and [fine-grained
  permissions](../spec/02-technical-specification.md#18-fine-grained-permissions-ts11) do not know them.

## 8. Not built yet

A trace of a test sign-in. Owners connect a provider in the portal, under **Single sign-on**
([portal](portal.md)); it has no steps for a particular provider. OIDC client secrets have no expiry Matura can
read: note yours, and change it with `PUT` before it runs out.

## Testing sign-in in CI: the mock identity provider

`cmd/matura-mockidp` is a small OpenID Connect provider for tests and CI, so you can connect a tenant's SSO, or
have an app sign in, without a real Okta or Entra. It signs RS256 tokens with a key made at start, supports the
authorization code flow (with PKCE, S256) and client credentials, and asks nothing: the authorization endpoint signs
in the person named by `login_hint`, or the first person, at once. With `-choose` it shows a pick list instead.

```sh
go run ./cmd/matura-mockidp -issuer http://localhost:9400 \
  -user 'ana@acme.test:Ana Example:engineering,admins' -user 'bo@acme.test:Bo' \
  -client 'matura:matura-secret'
```

Then connect it as the tenant's OIDC connection: the discovery URL is
`http://localhost:9400/.well-known/openid-configuration`, and the client is `matura` with secret `matura-secret`.
The mock sends a person's groups in the claim `groups`; `curl -d user=ana@acme.test -d group=admins
http://localhost:9400/groups` changes them from the next sign-in. It keeps everything in memory and has no sign-in security at all: never run it where real
people sign in.

The same command is a SAML 2.0 identity provider, with metadata at `/saml/metadata` and single sign-on at
`/saml/sso` (redirect and POST bindings). It signs the response and the assertion (RSA-SHA256, with a certificate
made at start, so connect the tenant again after restarting it), sends the email address as the NameID and the
attributes `email`, `firstName`, `lastName` and, for people with groups, `groups`. Connect it as a SAML connection:

```sh
go run ./cmd/matura-mockidp -issuer http://localhost:9400 -choose -user 'ana@acme.test:Ana Example'
curl -X POST "$MATURA/v1/tenants/$TID/sso" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
     -d '{"protocol": "saml", "metadata_url": "http://localhost:9400/saml/metadata"}'
```

Keycloak fetches the metadata URL itself, so it must resolve from Keycloak (in containers, use the mock's service
name there and keep `-issuer` at the address the browser uses); a development maturad needs
`MATURA_OUTBOUND_ALLOW` for it. A plain-HTTP metadata URL is accepted in development only. `-choose` shows a pick
list; without it the first person signs in unless the request names another. The mock answers any service provider
and does not check signatures on requests; it has no IdP-initiated sign-in, single logout or encrypted assertions.
