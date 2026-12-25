# SCIM provisioning (Okta, Microsoft Entra ID)

This guide is for tenant administrators who want their identity provider (IdP) to create, update, deactivate and
remove people and groups in Matura automatically. Matura is a SCIM 2.0 service provider (RFC 7643, RFC 7644) for
each organisation. Reference: [technical specification §19](../spec/02-technical-specification.md#19-scim-20-provisioning-ts14).

SCIM handles provisioning: who belongs to the organisation. Sign-in is handled separately, by
[enterprise SSO](sso.md). Most organisations set up both, starting with SSO.

## 1. Before you start

- You need a **company** organisation (personal workspaces have no SCIM) and an **owner** account to create tokens.
  Owners and admins can map groups to roles.
- **Verify your email domains** ([SSO guide §1](sso.md#1-prove-you-own-your-email-domain)). Matura refuses to
  provision an address outside your verified domains (400 `invalidValue`), so an IdP cannot take over someone
  else's account.
- Connect your IdP for sign-in ([SSO guide §2](sso.md#2-connect-the-identity-provider)). People that SCIM creates
  get an account without a password and sign in through your IdP. The SSO connection's `default_tenant_role` is
  also the role that provisioned people join with (`member` when there is no connection).

## 2. Create a SCIM token

```sh
curl -X POST "$MATURA/v1/tenants/$TID/scim/tokens" -H "Authorization: Bearer $TOKEN" \
     -H 'Content-Type: application/json' -d '{"name": "okta"}'
# → {"id": "…", "name": "okta", "prefix": "scim_AbCdEfG", "token": "scim_AbCdEfG…",
#    "scim_base_url": "https://matura.example.com/scim/v2/tenants/<tid>", …}
```

`token` is shown **once**. Matura keeps only a hash of it. Paste it into the IdP straight away.
`expires_at` (RFC 3339) is optional; tokens do not expire by default.

- `GET /v1/tenants/$TID/scim/tokens` lists tokens with their `prefix` and `last_used_at`.
- `DELETE /v1/tenants/$TID/scim/tokens/{id}` revokes a token immediately.
- To rotate a token: create a new one, put it in the IdP, check that `last_used_at` moves on the new token, then
  revoke the old one. An organisation can have up to five live tokens.

Every token change appears in the audit log. Changes made through SCIM are audited with actor kind `directory`, the
token's id and the name `scim:<token name>`.

Every SCIM request sends the token as `Authorization: Bearer scim_…`. A token only works on the base URL of its
own organisation.

## 3. Okta

1. In the Okta admin console, open **Applications → Applications → Browse App Catalog**. Add **SCIM 2.0 Test App
   (OAuth Bearer Token)**, or turn on SCIM provisioning in the app integration you already use for SSO
   (**General → App Settings → Provisioning: SCIM**).
2. Open **Provisioning → Integration** and set:
   - **SCIM connector base URL:** the `scim_base_url` from step 2.
   - **Unique identifier field for users:** `userName`.
   - **Supported provisioning actions:** Push New Users, Push Profile Updates, Push Groups.
   - **Authentication Mode:** HTTP Header. Under **Authorization**, enter the token. Okta adds the `Bearer` prefix
     for you.
3. Click **Test Connector Configuration**, then **Save**.
4. Open **Provisioning → To App** and enable **Create Users**, **Update User Attributes** and
   **Deactivate Users**.
5. Check the attribute mappings under **Provisioning → To App**:
   - Required: `userName` (the email), `givenName`, `familyName`, `email` (primary work email).
   - Optional: `employeeNumber` and `department`. These go to the enterprise extension and are stored as Keycloak
     user attributes.
6. Assign people or groups under **Assignments**.
7. To send groups, add them under **Push Groups**. Then map them to roles (step 5 below).

What Okta does, and how Matura answers:

- Okta first looks a person up with `GET /Users?filter=userName eq "…"`, then creates them with `POST /Users`.
- Unassigning or deactivating someone sends `PATCH {"op":"replace","value":{"active":false}}`.
- Okta does not delete users. People stay deactivated until you remove them in Matura or another client sends
  `DELETE`.

## 4. Microsoft Entra ID

1. In the Entra admin centre, open **Enterprise applications → New application → Create your own application**.
   Choose **Integrate any other application you don't find in the gallery (Non-gallery)**. If you already use an
   app for SSO, open that one instead.
2. Open **Provisioning → Get started** and set **Provisioning Mode** to **Automatic**.
3. Under **Admin Credentials**, set:
   - **Tenant URL:** the `scim_base_url`.
   - **Secret Token:** the token.
   Click **Test Connection**, then **Save**.
4. Under **Mappings → Provision Microsoft Entra ID Users**, check the attribute mappings:
   - `userPrincipalName` (or `mail`) → `userName`.
   - `mail` → `emails[type eq "work"].value`.
   - `givenName` → `name.givenName`, `surname` → `name.familyName`.
   - `Switch([IsSoftDeleted], …)` → `active`.
   - `employeeId` → `urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:employeeNumber`.
   - `department` → `urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:department`.
   Keep **Matching precedence 1** on `userName`. If `userPrincipalName` is not the person's email, map `mail` to
   `userName` instead.
5. Under **Mappings → Provision Microsoft Entra ID Groups**, keep `displayName`, `members` and `externalId`
   (`objectId`).
6. Assign users and groups under **Users and groups**. Set **Scope** to *Sync only assigned users and groups*.
   Set **Provisioning Status** to **On**.

Entra provisions on a cycle of about 40 minutes. Use **Provision on demand** to try one person straight away.

What Entra does, and how Matura answers:

- Removing someone from the app sends `active: false` (as `"False"`; Matura accepts both forms).
- After the soft-delete period, or when the user is deleted in Entra, Entra sends `DELETE /Users/{id}`.
- Group membership changes come as PATCH operations on `members`.

## 5. Map groups to app roles

Groups pushed by the IdP do nothing until you map them. A mapping gives every active member of the group the app
role, for the whole organisation. `group` is the group's name (ignoring case), its `externalId` (as the IdP sends it)
or its SCIM `id`; the last two stay when the group is renamed at the IdP.

```sh
curl -X POST "$MATURA/v1/tenants/$TID/scim/group-mappings" -H "Authorization: Bearer $TOKEN" \
     -H 'Content-Type: application/json' -d '{"group": "Finance", "app": "ledger", "role": "approver"}'
```

Without SCIM, the same mappings can use the groups your identity provider sends at sign-in
([how](sso.md#7a-roles-from-groups-at-sign-in)). While you have a live SCIM token only the groups it provisions count.

`app` is the app's slug and `role` one of its roles. `GET` lists mappings and `DELETE …/group-mappings/{id}` removes
one.

A mapping may name a [role collection](../user-guide/organisation-admins.md#how-to-use-role-collections) instead of
an app and role, so that the group's members get all of its roles (in the portal: **Give**, **A role collection**):

```sh
curl -X POST "$MATURA/v1/tenants/$TID/scim/group-mappings" -H "Authorization: Bearer $TOKEN" \
     -H 'Content-Type: application/json' -d '{"group": "Finance", "collection_id": "<collection id>"}'
```

Give `app` and `role`, or `collection_id`, not both. Such a mapping is the collection given to the group: it shows on
the collection's **Directory groups** tab too, and removing either removes both. A group with more members than one
request handles answers 202 and the collection shows **applying** until every member has its roles.

- Matura keeps the grants in step with group membership. Joining, leaving, renaming or deleting a group, changing a
  mapping, deactivating or reactivating a person all add or revoke the grants the mapping made. Grants made by hand
  are never touched.
- A mapping for an app your organisation has not enabled takes effect when you enable the app. Someone who is
  reactivated, or removed and added again, gets their groups' roles back.
- Renaming a role moves its mappings to the new name; the people keep their grants.
- Group membership is also available to apps that use [fine-grained permissions](../spec/02-technical-specification.md#18-fine-grained-permissions-ts11)
  as `group:<id>#member`.

## 6. What happens to people

| IdP action | In Matura |
|---|---|
| **Create**, email in a verified domain | If a Matura account with that email exists, it is linked (refused with 409 while the account has not verified the email, and for an [operator's account](#operator-accounts)); otherwise one is created (email verified, no password). The person joins the organisation with the default role (member), the roles their groups' mappings give, and the collections given to everyone who joins; no app's default role. Someone who is already a member, for example after signing in through SSO, is adopted. |
| **Create**, other domain | Refused (400). |
| **Create**, organisation full | Refused (403, "plan limit"). Raise `max_members` or remove members. |
| **Update** | Name, email (in a verified domain), employee number and department are kept in your organisation's record. They are copied to the person's Matura profile and sign-in account only while that account's email is in your verified domains, or SCIM or your temporary-password invitation created it. |
| **Deactivate** (`active: false`) | The membership is deactivated and group grants are revoked: no new tokens for your organisation, and its current access tokens are revoked at once (an app that does not follow revocations accepts them for up to 5 minutes). If your organisation governs the account (its email is in a verified domain, or SCIM or your invitation created it), the person is also signed out everywhere. The last active owner cannot be deactivated or deleted (409): make someone else owner, and the IdP's next attempt succeeds. |
| **Reactivate** | The membership and its group grants come back. |
| **Delete** | The person leaves the organisation and its groups and their grants are revoked; if your organisation governs the account they are signed out. Their account is **erased** only when all three hold: SCIM created it, its email is in your verified domains, and the person belongs to no other organisation, their personal workspace included. Otherwise the account stays, because it is still theirs elsewhere. |

**Removed stays removed.** While your organisation has a live SCIM token (not revoked or expired), someone who was
removed, by SCIM `DELETE` or by hand, does not rejoin by signing in through your [identity
provider](sso.md#3-what-happens-at-sign-in): that sign-in is refused with "your organisation's directory has not
assigned you" until the directory creates them again, or an owner or admin adds or invites them. Someone who was
never a member still joins at their first sign-in, unless an owner has turned
[`jit_provisioning`](sso.md#3-what-happens-at-sign-in) off: then only people who are already active members get in,
and the directory, an invitation or an import adds everyone else. A `DELETE` that erased the account (see the table) leaves nothing to
recognise them by, so also unassign them from the application in your identity provider.

### Operator accounts

An account that runs this Matura installation is outside every
organisation's control ([SSO guide §1](sso.md#1-prove-you-own-your-email-domain)). Creating a user for it answers
409. If it is provisioned already, updates, deactivation and deletion change your organisation's record and
membership only; the account is not renamed, signed out or erased. While maturad cannot ask Keycloak for an account's
roles, a request that would touch the account answers 503 and the identity provider retries; a deactivation takes
effect for your organisation at once, and the retry signs the person out.

### Agents and service accounts

Agents and service accounts ([agents guide](agents.md)) are not SCIM users. They never appear in `/Users` and
cannot be provisioned.

## 7. Troubleshooting

| Symptom | Cause |
|---|---|
| 401 on every request | The token is wrong, revoked or expired, or belongs to another organisation's URL. Okta: do not type `Bearer` yourself. |
| 403 "this organisation is not active" | The organisation is suspended. |
| 400 `invalidValue` "…not in one of this organisation's verified domains" | Verify the domain (§1), or fix the IdP's `userName` / email mapping. |
| 409 "…exists but has not verified it" | An account was registered with the address and never confirmed it. An operator deletes it (or its owner confirms it, if they created it themselves); then the IdP retries. |
| 409 "…managed by its operators" | The address belongs to an account that runs the installation. Take it out of the assignment; an owner or admin can add it as a member by hand. |
| 409 `uniqueness` | That `userName` or `externalId` is already provisioned. The IdP should match the existing user (Okta and Entra do so through a filter). |
| 409 "…only active owner" | The IdP deactivates or removes the last owner. Make someone else owner in Matura; the audit log records the refusal once (`scim.last_owner_refused`). |
| 412 | The resource changed since the IdP read it (`If-Match`). The IdP retries after reading it again. A `PATCH` without `If-Match` that does more than add and remove members is applied again by Matura (up to three times) before it answers 412. |
| 400 `invalidFilter` | Only `eq` filters joined by `and` are supported (see spec §19.2). |
| 503 | Keycloak was unreachable, the request ran out of time, or the database was busy; the IdP retries (after `Retry-After`, when the answer has it). Retries are safe: an unchanged update does not change the version, and a repeated deactivation signs out again. |

Try the endpoint by hand:

```sh
curl "$MATURA/scim/v2/tenants/$TID/Users?filter=userName%20eq%20%22ana@acme.com%22" \
     -H "Authorization: Bearer $SCIM_TOKEN"
curl "$MATURA/scim/v2/tenants/$TID/ServiceProviderConfig" -H "Authorization: Bearer $SCIM_TOKEN"
```

Bulk requests (`POST …/Bulk`, up to 100 operations) are supported; operations that were not started within 20 seconds
are answered with status 503 and have to be sent again; a later operation can refer to a user or group
created earlier in the same request as `bulkId:<id>`. Each change is audited as the connection that made it
(`scim:<token name>`). Matura does not support sorting or `or`/`co`/`sw` filters; Okta and Entra need neither.

## Large groups

- A request about a group (`POST`, `PUT` or `PATCH` of `/Groups`) may be up to **8 MB**, about 75,000 members as Okta
  writes them. Every other SCIM request may be up to 1 MB. A larger one is answered 413.
- Adding or removing members one by one with `PATCH`, as Entra ID does, costs the same in a group of 10 and of 50,000
  members, and several such requests for one group at the same time all count.
- Each member added or removed is recorded and gets or loses the mapped roles in the request: a first push of 20,000
  members took 37 seconds on a small test machine. Requests about groups may run for 10 minutes; if your IdP gives up
  earlier it sends the group again. If that never succeeds, push the members in several smaller `PATCH` requests.

## Rate limits

Each replica allows a token 50 requests a second with bursts of 200 (`MATURA_RATE_LIMIT_SCIM`), which is above what
identity providers send. Beyond that, and after repeated wrong tokens from one address, maturad answers `429` with
`Retry-After`; provisioning clients retry.
