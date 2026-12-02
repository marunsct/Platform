# Review: identity and access

Date 2026-11-27. Branch `launch-readiness` at `3c4fa36`, changes since `87838a5`. Independent review; nothing was
fixed or committed. Experiments ran in a detached worktree against a private copy of the Compose stack (maturad with
`MATURA_AUTH=oidc`, Keycloak 26.8 with the Matura extension and the shipped realm). The stack, its images and the
scripts were removed afterwards.

Result: **no way was found for a person to reach an organisation they do not belong to, to gain operator access, or
to get a token maturad should refuse.** Authentication, the operator rules, token issue, the chooser, switching and
the app client code held up under every attempt listed in "Checked and found sound". Five defects were found. Three
are rules that hold on the route built for them and can be walked around on another route.

| # | Severity | Finding | Proof | Block 1.0 |
|---|---|---|---|---|
| 1 | High | An admin can take the owner role away from owners through an access review | confirmed | yes |
| 2 | Medium | An admin can switch off "single sign-on only" by deleting the verified domain; the connection still says it is on | confirmed | yes |
| 3 | Medium | A required second factor is silently skipped, and the token still says `acr: "2"`, when the realm's enrol action is disabled or misnamed | confirmed | no, but fix before the passkey option is documented |
| 4 | Low | Turning support access `off` does not end a grant that is already running | confirmed | no |
| 5 | Low | An admin can lock the owners out with the IP allow-list | from reading | no |

Counts: 1 high, 2 medium, 2 low.

## Findings

### 1. An admin removes owners through an access review (High)

**What happens.** Only owners may make or unmake owners. `PATCH` and `DELETE …/members/{uid}` enforce this
(`internal/api/handlers.go:478-487`, `:513-522`). Access reviews do not. Any admin can start a review, mark an
owner's tenant role `revoke` and complete the review; the owner becomes a plain member. The only people a reviewer
cannot decide about are themselves. The last active owner is kept, and the admin chooses which one that is, because
items are applied in email order.

A review started with `on_pending: "revoke"` (the default) needs no decision at all: when it is completed, or when
its deadline passes and the lifecycle worker completes it, every undecided owner but the last is lowered.

**Scenario.** Acme has owners Ann and Bob and an admin Mallory. Mallory starts a review with `on_pending: "keep"`,
marks Ann's owner role `revoke` and completes it. Ann is a member. Bob, who left the company and no longer signs in,
is the only owner; nobody who is active can now change single sign-on, SCIM tokens, support access, keys, exports
or deletion, or remove Mallory's admin role.

**Where.**
- `internal/api/accessreviews.go:47`, `:103`, `:146`: start, complete and decide ask only for `tenantAccess(…, true)`
  (owner or admin).
- `internal/store/accessreviews.go:202`: the only check on who decides (`owner == by`: not your own item).
- `internal/store/accessreviews.go:250`: undecided items are revoked when `on_pending` is `revoke`.
- `internal/store/accessreviews.go:290-322`: `applyRevoke` lowers any tenant role, owner included, to member.
- `internal/store/accessreviews.go:343-364`: the deadline path, with nobody deciding.

**Proof.** CONFIRMED on the live stack. A tenant with two owners and one admin; as the admin:
`PATCH …/members/{owner}` `{"tenant_role":"member"}` answered 403 and `DELETE` answered 403; then
`POST …/access-reviews` 201, `PATCH …/items/{item}` `{"decision":"revoke"}` 200, `POST …/{id}:complete` 200 with
`revoked: 1`; `GET …/members` then showed the second owner as `member`.

The access review code is older than `87838a5`; the owner rule it bypasses was built since.

**Fix (small).** Owner items are decided and applied only by owners: refuse a `revoke` decision on an `owner` item
from a non-owner, and in `CompleteAccessReview` keep an owner item unless an owner decided `revoke` on it (so a
pending owner item is never revoked by default or by the deadline). Add a test beside the members tests.

**Block 1.0:** yes.

### 2. An admin switches off "single sign-on only" by deleting the domain (Medium)

**What happens.** Whether addresses must sign in through the organisation's identity provider is the owners'
decision: `PATCH …/sso` and `DELETE …/sso` are owner-only (`internal/api/sso.go:226`, `:486`). But the rule applies
to addresses in the organisation's **verified domains**, and removing a domain needs only an admin
(`internal/api/sso.go:162`, `internal/store/sso.go:146-158`). With the domain gone, the sign-in policy finds no
match (`internal/store/sso.go:330-341`) and password sign-in, forgotten password and registration work again for
those addresses. `GET …/sso` still answers `sso_only: true`, so the Settings page keeps showing the rule as on.

Deleting the domain also stops sign-in through the identity provider (`domain_not_verified`) and SCIM for those
addresses until someone proves the domain again by DNS.

**Scenario.** Acme requires single sign-on so that disabling a person at its identity provider ends their access.
An admin who expects to be let go deletes `acme.com` from the organisation, uses "Forgot password" to set a
password on their account, and keeps signing in after the identity provider has disabled them. The owners see
`sso_only: true` on Settings. The only trace is one `domain.removed` line in the audit log.

**Proof.** CONFIRMED on the live stack (domain and connection seeded as verified and `sso_only`). As the admin:
`PATCH …/sso {"sso_only":false}` 403, `DELETE …/sso` 403, `DELETE …/domains/{domain}` 204. Before the delete,
`POST /internal/v1/sign-in-policy` for an address in the domain with method `reset` answered 403 `sso_required`;
after it, 200, and method `registration` 200. `GET …/sso` still said `sso_only: true`.

**Fix (small).** Removing a verified domain is owner-only, like the connection (or at least while a connection
exists). Refuse to remove the last verified domain while `sso_only` is on, or turn `sso_only` off in the same
transaction and say so. Adding and verifying a domain widens what the identity provider may assert and which
accounts the organisation governs; consider making those owner-only too.

**Block 1.0:** yes. The fix is a few lines and the control is one customers buy the product for.

### 3. A required second factor is skipped when the enrol action is disabled (Medium)

**What happens.** The last step of every level-2 sub-flow, `matura-second-factor`, makes a person without a second
factor enrol one by adding a required action to the sign-in (`SecondFactors.java:39-44`,
`MaturaSecondFactorAuthenticator.java:25`, `MaturaMfaPolicyAuthenticator.java:45`). The step then succeeds, the
sub-flow has reached level 2, and the token says `acr: "2"`. Keycloak silently drops a required action that is
disabled in the realm or does not exist. The action is `CONFIGURE_TOTP` unless the SPI option `enrol-action` names
another (`EnrolOption.java`). So when the realm has "Configure OTP" disabled, or `enrol-action` names an action that
is disabled or misspelt, the sign-in finishes with a password alone and is reported as having had a second factor.

Everything that trusts level 2 is then open: operator access (`internal/api/auth.go:255`, `server.go:585`), a
tenant's `require_mfa` at sign-in and at token issue (`internal/store/tokens.go:224`), and break-glass sign-in to a
single-sign-on-only organisation. The class comment "a token with `acr: "2"` always had a second factor behind it"
is not true in that realm. The person is still asked to save recovery codes, and later sign-ins ask for one of
those; the first sign-in asks for nothing.

**Scenario.** An installation wants passkeys only. The Keycloak administrator disables the "Configure OTP" required
action and forgets `--spi-authenticator--matura-second-factor--enrol-action=webauthn-register` (or mistypes it).
Nothing fails and nothing is logged. An attacker with an operator's password signs in to the portal and has
operator access.

**Proof.** CONFIRMED on the live stack. Shipped realm: a member of an organisation with `require_mfa` stopped at
"Mobile Authenticator Setup". With `CONFIGURE_TOTP` disabled (one admin API call, nothing else changed): a new
member signed in with the password, was shown recovery codes, and got a token for that organisation with
`acr: "2"`; their credentials were `password` and `recovery-authn-codes`. A new account holding `matura-operator`
signed in to `matura-console` with the password alone, got `acr: "2"`, and `GET /admin/v1/tenants` answered 200.

**Fix (small).** In `enrolIfMissing`, when the person has no second factor, look the enrol action up in the realm
(`realm.getRequiredActionProviderByAlias`) and fail the sign-in with an error page when it is missing or disabled,
instead of succeeding. Log it at start-up too. A unit test for both authenticators and one line in the live test.

**Block 1.0:** no for the shipped realm, which is not affected. Fix it before the passkey option is documented for
operators, because the failure is silent and total.

### 4. Turning support access off leaves a running grant running (Low)

**What happens.** An owner who sets `support_access` to `off` stops new requests (`support-access-off`), but an
approved grant keeps working until it expires, up to 8 hours. `UseSupportAccess` looks only at the grant
(`internal/store/support.go:244-258`), and `UpdateTenant` does not touch grants (`internal/store/tenants.go:161-198`).
With the setting `allowed`, an operator's request is approved at once, so an operator can hold a grant the owner
never saw.

**Proof.** CONFIRMED on the live stack: owner sets `allowed`; operator's request is `active`; owner sets `off`;
the operator still reads `…/members` and `…/audit` (200); a new request answers 403 `support-access-off`.

**Fix (small).** When the setting changes to `off`, end pending and approved grants in the same transaction (the
purger already does this for a deleted tenant), or have `UseSupportAccess` refuse while the tenant's setting is
`off`. Otherwise say on the Settings page that running grants must be revoked one by one.

**Block 1.0:** no.

### 5. An admin can lock the owners out with the IP allow-list (Low)

**What happens.** The security policy may be changed by owners and admins. The only guard on the allow-list is that
it must contain the caller's own address (`internal/api/security.go:185-190`). The list then applies to every
member, owners included, before any role check (`internal/api/server.go:818`). An admin who sets it to their own
address alone shuts the owners out of the organisation's API and portal pages; the owners cannot change the policy
back or remove the admin, and need an operator to lift it.

**Proof.** PLAUSIBLE from reading; not run, because every request to the test stack comes from one address.

**Fix (small).** Either make the IP allow-list an owner-only setting, or let owners read and replace the security
policy from any address.

**Block 1.0:** no. Decide whether admins should hold this setting at all.

## Checked and found sound

Each line was read, and the ones marked (live) were also tried on the running stack.

**maturad authentication** (`internal/api/auth.go`, `server.go`)
- Access tokens only: ID, refresh and logout tokens are refused; issuer, audience, expiry and signature method are
  checked; `HS*` is not accepted.
- An app's token is accepted on `GET /v1/me/tenants` and nowhere else (live: `/v1/me`, `/v1/tenants`,
  `/admin/v1/tenants`, `/v1/me/tenants/` all 401; `?app=<another app>` 403). It never carries operator access, and
  an agent's or delegated token sees one organisation.
- Operator access: refused to service accounts and to tokens that do not show a person's sign-in; needs `acr` 2;
  taken away from delegated and agent tokens. A refused operator keeps only what their memberships give, and the
  answer does not reveal whether a tenant exists. `/admin/v1` cannot be reached by path tricks; the routes outside
  it that give operators more use the same flag.
- A level-1 session of a person who has a second factor cannot add, replace or remove a factor (live: every
  `kc_action` for a factor asks for the existing one; `DELETE /account/credentials/{id}` answers 403 "Insufficient
  level of authentication"). A person cannot change their own email through Keycloak's account API (live).
- Revocations, the per-principal rate limit and the one-minute recheck of a deactivated account.

**Owners, admins, members** (`handlers.go`, `store/members.go`, `invitations.go`)
- Only owners invite, add or make owners, also in bulk and with a temporary password; admins cannot change, remove,
  sign out or reset the second factor of an owner, active or deactivated; the last owner is kept everywhere.
- Direct add and temporary passwords need a verified domain; acceptance needs the invited, verified address; expired
  and revoked links are dead; unverified addresses identify nobody.
- Single sign-on connections, SCIM tokens, keys, exports, support access decisions and deletion are owner-only, and
  an operator with support access is not an owner for any of them.

**Operators and customers' organisations** (`console.go`, `firstowner.go`, `userimport.go`, `store/support.go`)
- Support access is read-only, per operator, time-boxed and counted; owner-only routes stay closed to it.
- A tenant created for an owner's email has no member; the owner invitation can be re-sent only while no owner has
  ever existed; an import gives no owner to a tenant that has one and does not add the operator who runs it.
- `MATURA_TENANT_SIGNUP=operators` closes the only route that creates organisations.

**Token issue, choosing and switching** (`store/tokens.go`, `choices.go`, the Keycloak extension)
- Every token is decided by `token-context`: membership, tenant status, app enabled, session limits, second factor.
  The chooser only writes the same note an app could send; a forged choice is refused by the page and again at the
  token. The mapper fails closed when maturad does not answer.
- The second-factor rule at token issue fails closed when the level is unknown (-1); the level cannot be raised by
  an abandoned enrolment (Keycloak attaches the session only after required actions).
- The chooser page escapes organisation names (live, with a name made of markup).
- Sign-in policy: single sign-on only, break-glass for owners, registration, forgotten password, password grant.

**App clients from manifests** (`appclient.go`, `keycloak/appclients.go`)
- Reserved client ids are refused; a client Matura did not create for this app is never changed; redirect URIs with
  a wildcard anywhere but the end of the path, user info, fragments or script schemes are refused.
- (live) A created client has no password grant, implicit flow or service account, `fullScopeAllowed: false`, PKCE
  S256; two updates in a row keep it Matura's and change only the redirect URIs. An operator's token from such a
  client has no `realm_access` and audience the app alone. The client secret is returned by a `PUT`, which the
  idempotency store never keeps.

**Portal and pages** (`web/portal/src`, `accept.html`, `internal/portal`)
- Tokens are kept in memory only; requests carry a bearer token, so there is nothing for another site to forge;
  the return path after sign-in is limited to the portal; no HTML is built from server data.
- (live) The portal is served with a strict content security policy, `frame-ancestors 'none'` and `no-referrer`. The
  accept page has a nonce policy and removes the invitation token from the address bar.
- Mail headers refuse line breaks.

**Accepted risks, checked that the code is not worse than described.** A sign-in through an organisation's identity
provider gives a level-1 session; with it the portal's API can be used in any organisation of that account,
including one that requires a second factor (live). This is the sum of two accepted items (the identity provider
signs in without a Matura-held factor; the portal's token is not bound to a tenant). App tokens for such an
organisation are refused (`mfa_required`), and the session cannot enrol a factor of its own while the account has
one, so it goes no further than described.

## Not looked at

- The other reviewers' areas: tenant isolation in data services and SDKs (including `myTenants` in the SDKs and
  what `…/bindings` and `…/placements` show), and upgrade, deployment and operations. In particular: what an
  upgraded installation gets when its realm is not updated (the mapper skips the second-factor rule in a realm
  without the step-up flows, and operator second factor defaults to `off` for an installation with users);
  `require_operator_second_factor.py`; whether `/internal/v1` is reachable from outside in the chart; the Keycloak
  image and Helm settings.
- SCIM beyond its domain and ownership checks; agents and consent beyond the rules above (that code is older than
  `87838a5` and was read only where new rules lean on it).
- Whether a delegated (agent) token should also meet a tenant's second-factor rule; plan 25 does not say.
- Social sign-in end to end (the stack has no social provider configured); the SAML path of the mock provider.
- The portal's pages one by one; only its sign-in code, storage, links and response headers were read.
- Rate limits were read, not load-tested. No fuzzing was done.
- Finding 5 was not run. The Go test suites were not re-run; they are the other sessions' evidence, not mine.
