# Plan: turning off the second factor, social sign-in, an app launcher, self sign-up per organisation

Date 2026-11-29. Branch `launch-readiness` at `1d85206`. Planning only: nothing was changed in code, nothing was
committed, no container was started or stopped. The current behaviour below was read from the code; nothing was run,
so every statement about what Keycloak does at run time is marked **[read]** (seen in this repository's code),
**[kc-source]** (read in Keycloak's public source on `main`, not on the 26.8.2 tag the image uses) or **[to confirm]**
(a builder proves it with a live test before relying on it).

The owner asked for four things:

1. an option to disable MFA;
2. sign-in with Google or GitHub accounts;
3. a launch page with the apps available to the organisation;
4. self sign-up as a setting of an organisation, mainly to demo apps.

Not in this plan: sending real email from the local stack (`MATURA_COMPOSE_SMTP_*`, being built separately) and the
visual design of the portal (`docs/review/2026-11-29-portal-redesign.md`, another reviewer). Screens are described
here by what they hold and do.

## 0. Summary

| # | Request | Today | What is planned |
|---|---|---|---|
| 1 | Disable MFA | Three of the five demands can be turned off already (§1.2). The operator demand has a switch in maturad but none in Keycloak or in the Compose file, so on the local stack with real sign-in an operator is always asked. | One setting, `MATURA_OPERATOR_SECOND_FACTOR=off`, that Keycloak obeys too; the Compose variable for it; the organisation's rule may be turned off by owners only; a trap with left-over recovery codes fixed. No switch that stops asking people for a factor they set up themselves. |
| 2 | Google, GitHub | The Helm chart can put both providers into a **new** realm. Nothing for an existing realm, nothing for Compose, and the flow used for a first sign-in is Keycloak's stock one, which has an account-takeover path (§2.2). | maturad creates the providers in Keycloak from its own settings at start-up, in new and existing realms alike. A first-sign-in flow of Matura's that never links to an unconfirmed account. |
| 3 | Launcher | None. The manifest has no address to open and no icon; the portal's "App access" page manages roles only. | `launch` in the manifest (address with `{tenant}`, description, icon), `GET /v1/tenants/{tid}/launcher`, the launcher as the first section of the organisation's home page. |
| 4 | Self sign-up | Anyone can make an account (the realm allows registration) and, with the default `MATURA_TENANT_SIGNUP=open`, an organisation of their own. Nobody can join an existing organisation without an invitation. | Sign-up links per organisation: off until an owner or admin makes one; role `member` only; expiry, use cap, domains, seat limit; a join page in the portal. Accounts whose only memberships came from such links cannot create organisations unless the operator allows it. |

Realm changes are needed for (1) and (2) only, and both reach an existing realm through one script (§6). (3) and (4)
need none.

## 1. Disabling the second factor

### 1.1 Where a second factor is demanded today

All of it happens in Keycloak's flows; maturad answers questions and checks the result.

| # | Who is asked | Where it is decided | Code |
|---|---|---|---|
| A | A member of an organisation whose security policy has `require_mfa` | **At sign-in:** the step `matura-sign-in-policy` asks maturad, which says `mfa_required` when *any* active organisation the person is an active member of requires it; the step raises the sign-in to level 2, and the level-2 sub-flow challenges the factor or enrols one. **At every token:** maturad refuses `mfa_required` for that organisation when the session's level is below 2 (not for a session opened by the organisation's own identity provider). | `MaturaSignInPolicyAuthenticator.java:116-141`; `internal/store/sso.go:382-388`, `:503-520`; `internal/store/tokens.go:224-240`; agents: `internal/store/agenttokens.go:82` |
| B | Everyone who holds the operator role (`matura-operator`) | **Keycloak:** the setting `second_factor_role` on the four `matura-sign-in-policy` steps (password, social, reset, direct grant), and the sub-flow `matura sso operator` after a sign-in through an organisation's identity provider. **maturad:** operator access is taken away from a token whose `acr` is below 2 (403 `operator-second-factor-required`). | realm `keycloak/realm/matura-realm.json` (`authenticatorConfig` `matura sign-in password/social/reset/direct grant`, flow `matura sso operator` at line 534); `MaturaSignInPolicyAuthenticator.java:66-78`, `:116`; `internal/api/server.go:593-601`, `:663-666`; `cmd/maturad/main.go:292-310` |
| C | Anyone who has set up a factor themselves (authenticator app, security key, passkey), **or who has only recovery codes left** | The same step raises the level when `SecondFactors.canBeChallenged(user)`: the person has a factor or recovery codes. Nothing in maturad. | `MaturaSignInPolicyAuthenticator.java:138`; `SecondFactors.java:35-47` |
| D | Anyone signing in to an app that asks for it (`acr_values=2`) | Keycloak's level condition; the last step, `matura-second-factor`, enrols a factor for someone who has none. The portal asks only for operators ("Continue with your second factor"). | realm flows `matura browser level 2`, `matura post broker level 2`; `MaturaSecondFactorAuthenticator.java:25-29`; `web/portal/src/lib/auth.ts:248` |
| E | A sign-in with a social account | No demand of its own: the post-login flow `matura post broker login` runs the same step with `method=social`, so A, B and C apply after the social sign-in. | realm line 311-432; `internal/store/sso.go:321-327` |
| F | An owner of a single-sign-on-only organisation who signs in with a password (break-glass) | maturad answers `mfa_required` and `break_glass`. | `internal/store/sso.go:372-378` |
| G | Forgotten password | The same step (`method=reset`): the factor is asked for before the new password. | realm flow `matura reset credentials` (line 609) |
| H | The password grant | Refused when a factor is required and no one-time code was checked. | `MaturaSignInPolicyAuthenticator.java:118-134` |
| I | Reports | `matura check` lists `require_mfa` off and the operator rule off as gaps. Reports only. | `internal/readiness/controls.go:134-148`, `:308-315` |

Realms imported before the step-up flows use `matura-mfa-policy` instead (`MaturaMfaPolicyAuthenticator.java`,
`POST /internal/v1/mfa-policy`, `internal/api/internal.go:161-178`): demand A only.

### 1.2 What can be turned off today, and how

| Demand | Can it be turned off now? | How |
|---|---|---|
| A, organisation rule | **Yes.** It is off unless someone turned it on (`internal/store/security.go:104-106`: no row means nothing enforced). | Portal: the organisation → Settings → security policy, untick the second-factor rule (`web/portal/src/pages/Security.tsx:33`). API: `PUT /v1/tenants/{tid}/security-policy` with `"require_mfa": false`, by an owner or admin (`internal/api/security.go:151-199`). Takes effect at the next sign-in and the next token. |
| B, operators, in maturad | **Yes.** | `MATURA_OPERATOR_SECOND_FACTOR=off` and restart (`internal/config/config.go:156-159`; chart `maturad.operatorSecondFactor`). An installation that had users when migration `0052` ran is `off` already; a new one is `required`. |
| B, operators, in Keycloak | **Only by hand.** No setting. | Keycloak admin console → realm `matura` → Authentication → in `matura browser`, `matura post broker login`, `matura reset credentials` and `matura direct grant`, open the step **Matura sign-in policy** → settings → empty **Second factor for role**; and set the sub-flow `matura sso operator` (in `matura sso post login`) to Disabled. |
| B on the local stack | **Not without editing a tracked file.** | `deploy/compose/compose.yaml:147-165` does not pass `MATURA_OPERATOR_SECOND_FACTOR` to maturad. With `MATURA_COMPOSE_AUTH=dev` it does not matter: development sign-in counts as having a factor (`internal/api/auth.go:126-127`). With `oidc`, a new stack requires it. Without a code change the owner can do the Keycloak steps above (http://localhost:6002, `admin`/`admin`) and add an untracked `deploy/compose/compose.override.yaml` that sets `services.maturad.environment.MATURA_OPERATOR_SECOND_FACTOR: "off"`, then pass both files with `-f`. |
| C, a person's own factor | **By that person**, not by anyone for everyone. | Keycloak account page (portal → My account → the link to `<issuer>/account`, `web/portal/src/pages/Account.tsx:30`) → Account security → Signing in → delete the authenticator, keys **and the recovery codes** (see the trap in §1.3). An owner or admin can reset a member's factors when the organisation governs the account (`POST /v1/tenants/{tid}/members/{uid}:reset-mfa`, `internal/api/sessions.go:320-323`); a Keycloak administrator can for anyone. |
| D, app step-up | No, and it should not be: the app asked. | An app stops sending `acr_values=2`. |
| E, social | Nothing to turn off beyond A, B, C. | |
| F, break-glass | No. Keep. | It is what makes a password a safe way into an organisation that otherwise forbids passwords. |

So for a demo installation where nobody has set a factor up and no organisation requires one, **the only prompt left
is B, for the person who holds the operator role**, and that is the one without a complete switch.

### 1.3 A defect found while reading (recovery codes re-enrol a factor)

`canBeChallenged` is true for a person who has recovery codes and no factor (`SecondFactors.java:45-47`). Their
sign-in is then raised to level 2 although nothing requires it; the sub-flow asks for a recovery code; and the last
step, `matura-second-factor`, finds no factor and adds the action that enrols one (`SecondFactors.java:75-83`). A
person who deleted their authenticator app to stop being asked, and kept the recovery codes, is therefore made to set
an authenticator up again at the next sign-in. **[read]**, not run. Severity low; it is the reason "I removed it and
it came back".

Fix (part of WP-M1): at level 1, raise the level when `required || SecondFactors.has(user)`, not `canBeChallenged`.
A person with recovery codes only and no rule that requires a factor signs in with the password; the codes stay
usable when a factor is required later (the sub-flow still offers the recovery-code form).

### 1.4 Design: switches at three levels

**Installation (operators): one setting that both sides obey.**

- `MATURA_OPERATOR_SECOND_FACTOR` keeps its values (`required`, `off`) and its default (the installation's,
  `internal/store/installation.go`). New: maturad's answer to `POST /internal/v1/sign-in-policy` gains
  `"operator_second_factor": "required" | "off"` (from `Server.operatorWithoutSecondFactor`,
  `internal/api/server.go:110-112`).
- `MaturaSignInPolicyAuthenticator`: `operator = holdsSecondFactorRole(...) && !"off".equals(answer field)`. A missing
  field (an older maturad) means required, as today. So the four `matura-sign-in-policy` steps need **no realm
  change**: an existing realm obeys the setting as soon as the new Keycloak image and maturad run.
- The sub-flow `matura sso operator` is gated by Keycloak's own `conditional-user-role`, which cannot ask maturad. A
  new condition `matura-operator-second-factor` (a `ConditionalAuthenticator` in the extension: true when the person
  holds the role named in its setting **and** maturad says `required`; maturad unreachable counts as required)
  replaces it in the realm file. This is a realm change (§6). A realm that does not get it keeps asking operators who
  sign in through an organisation's identity provider: the safe side.
- Compose: `MATURA_OPERATOR_SECOND_FACTOR: ${MATURA_COMPOSE_OPERATOR_SECOND_FACTOR:-}` on maturad. Empty keeps the
  installation's default.
- Safe defaults and visibility: unchanged default (`required` for a new installation). When `off`: the start-up
  warning stays (`cmd/maturad/main.go:303-305`), `matura check` keeps reporting the gap, `GET /admin/v1/stats` gains
  `operator_second_factor` so the operator dashboard can show one line ("Operators sign in without a second factor",
  with the setting's name). No API turns it off: it is the installation's setting, changed where the installation is
  configured, not from a browser session that may itself be the attack.

**Organisation: exists; tighten who may turn it off.**

- `require_mfa` stays as it is, off by default.
- Today an admin can turn it off (`tenantAccess(r, tid, true)`). Turning a security control off should be the owners'
  decision, as the IP allow-list already is (`internal/store/security.go:149-153`). Proposed: in
  `PutSecurityPolicy`, `requireOwner` when `require_mfa` goes from true to false. Turning it on stays open to admins.
  Decision D1.
- Turning it on is not softened: members without a factor enrol at their next sign-in, and open sessions are refused
  tokens for that organisation (`mfa_required`) until they step up. The settings screen should say so before saving
  (how many members have no factor is not known to maturad without one Keycloak call per member; say it in words).

**Person: nothing new to switch, one thing to fix, one link to add.**

- A factor a person set up keeps being asked for. An installation-wide "never ask anyone" switch is **not** planned:
  it would silently remove a protection people chose, for every organisation in the realm, and an attacker who
  reaches the setting would have every account's second factor removed at once. Decision D2 records this.
- §1.3 fix.
- Account page: beside the existing link, a line "Second factor: on / off" (from `GET /v1/me/mfa`,
  `internal/api/sessions.go:185-200`) and a link "Manage or remove" to the Keycloak account page's signing-in section
  (`<issuer>/account/account-security/signing-in`). When an organisation of theirs requires one, say that removing it
  only leads to setting it up again.

**Not switched:** D (app step-up), F (break-glass), H follows A and B.

### 1.5 What "MFA off" means after this plan, in one table (for the user guide)

| You want | Do |
|---|---|
| Operators not asked | `MATURA_OPERATOR_SECOND_FACTOR=off` (Compose: `MATURA_COMPOSE_OPERATOR_SECOND_FACTOR=off` in `deploy/compose/.env`), restart maturad. Existing realm: run the realm update once (§6) for the identity-provider case. |
| Members of an organisation not asked | An owner turns the rule off in Settings. |
| Yourself not asked | Remove your factor on the account page. |
| Nobody ever asked | The three above. There is no fourth switch. |

### 1.6 Security analysis

- Turning B off makes an operator's password (or a mailbox that can reset it) enough for every organisation's
  administration through support access and for the whole `/admin/v1`. That is today's behaviour of the maturad
  switch; the change only makes Keycloak agree with it. It must stay loud (log, readiness gap, dashboard line).
- The new field is read from maturad over the internal API, which already decides `mfa_required`; no new trust.
  Fail-safe: field missing, maturad unreachable, unknown value → required.
- The §1.3 fix lowers nothing that was required: `required` still forces level 2, and `has(user)` still does.
- Owner-only turn-off closes a path like finding 5 of the 2026-11-27 review (an admin weakening owners' settings).

### 1.7 Tests

- Java unit (`MaturaSignInPolicyTest`, `MaturaSecondFactorTest`): operator with answer `off` is not raised; field
  missing → raised; recovery codes only and not required → level unchanged; recovery codes only and required → level
  2 and enrolment; the new condition matches only with role and `required`, and when maturad fails.
- Go (`internal/api/secondfactor_test.go`, `operatorsignin_test.go`): the sign-in-policy answer carries the field for
  both settings; an admin's `PUT` that turns `require_mfa` off is 403 owner-only, an owner's is 200, an admin turning
  it on is 200.
- Live (`scripts/e2e_identity.py`, which already covers operators): with `off`, an operator signs in by password,
  social and identity provider without a prompt and `/admin/v1/tenants` answers 200 with `acr` 1; with `required`,
  as today.
- Portal (`web/portal/src/pages/security.test.tsx`): the rule's switch is disabled for an admin when it is on.

## 2. Sign-in with Google or GitHub

### 2.1 Today

| What | State | Code |
|---|---|---|
| Providers in the realm file | None. `keycloak/realm/matura-realm.json` has no `identityProviders`. | the file's top-level keys |
| Helm chart | Adds `google` and/or `github` to the realm **it imports** when `keycloak.socialProviders.<p>.existingSecret` is set: client id and secret come from the Secret as environment variables of the Keycloak pod and are pasted into the import as `${MATURA_GOOGLE_CLIENT_ID}` and so on. `trustEmail` true for Google, false for GitHub; first-login flow Keycloak's stock `first broker login`; post-login flow `matura post broker login`. | `deploy/helm/matura/templates/_helpers.tpl:37-62`, `keycloak.yaml:82-89`, `values.yaml:142-146` |
| An existing realm | Nothing. The guide says to make the same change in Keycloak's admin console by hand. | `docs/guide/kubernetes.md:187-190` |
| Compose | Nothing. | `deploy/compose/compose.yaml` |
| After a social sign-in | `matura post broker login`: sign-in policy with `method=social`. An address in a domain of a single-sign-on-only organisation is refused, owners included (`internal/store/sso.go:373`); a second factor is asked for under rules A, B, C of §1.1. | realm lines 311-432 |
| Tokens | The session's identity provider goes to maturad as `idp_alias`; only an organisation's **own** provider excuses its second-factor rule, so a Google session does not (`internal/store/tokens.go:232-238`). | |
| maturad and Keycloak's providers | maturad's service account already holds `manage-identity-providers` and creates organisations' providers (`internal/keycloak/idp.go:53-120`, `internal/api/sso.go:320-323`), and can tell whether a flow exists (`idp.go:122-135`). | realm file lines 109-114 |
| Tested | The post-login flow, with a throwaway OIDC provider standing in for a social one (`scripts/e2e_identity.py:456-497`, `:613-617`, `:717-726`). Never with Google or GitHub, and never the first-login flow's linking. | review of 2026-11-27, "Not looked at" |

### 2.2 What is wrong with using the stock first-login flow

Keycloak's `first broker login` does this when the social account's address already has a Keycloak account: it asks
"add to existing account?", then lets the person prove the existing account **either** by a link mailed to the
address **or** by signing in to it. Proof by mail does not mark the account's address as confirmed and does not
touch its credentials **[kc-source]** (`IdpEmailVerificationAuthenticator`, `IdpVerifyAccountLinkActionTokenHandler`).

The takeover: Mallory registers `ann@acme.com` with a password of her choosing on the sign-up page. She cannot
finish (the realm requires the address to be confirmed), but the account and its password now exist. Later Ann
clicks "Continue with Google". Keycloak finds the account, Ann proves the address by mail, the Google identity is
linked, Ann confirms the address when asked. The account is now confirmed, Ann uses it, and Mallory still knows its
password. This is the known "pre-hijacking" pattern. It needs no flaw in Google or GitHub.

GitHub in particular **[kc-source]**: Keycloak takes the address from the GitHub profile, or else the entry of
`/user/emails` marked `primary`, and never looks at that entry's `verified` field
(`GitHubIdentityProvider.searchEmail`). A new GitHub account's primary address can be unconfirmed. So an address
from GitHub must never be treated as proven. The chart already sets `trustEmail: false` for GitHub; that stays.

Also: a first social sign-in creates a Keycloak account even when the realm's `registrationAllowed` is false
**[kc-source]** (`IdpCreateUserIfUniqueAuthenticator` has no such check). Turning social sign-in on would silently
open account creation in an installation that had closed it.

### 2.3 Design

**Who configures it: the operator, through maturad's settings.** maturad makes the providers in Keycloak.

| Setting (maturad) | Meaning |
|---|---|
| `MATURA_SOCIAL_GOOGLE_CLIENT_ID`, `MATURA_SOCIAL_GOOGLE_CLIENT_SECRET` | Both set: Google sign-in is on. One without the other: maturad refuses to start. |
| `MATURA_SOCIAL_GITHUB_CLIENT_ID`, `MATURA_SOCIAL_GITHUB_CLIENT_SECRET` | The same for GitHub. |
| `MATURA_SOCIAL_GOOGLE_HOSTED_DOMAIN` (optional) | Passed to Keycloak's Google provider (`hostedDomain`): only accounts of that Google Workspace domain. |

- Compose: `MATURA_COMPOSE_GOOGLE_CLIENT_ID`, `MATURA_COMPOSE_GOOGLE_CLIENT_SECRET`, `MATURA_COMPOSE_GITHUB_CLIENT_ID`,
  `MATURA_COMPOSE_GITHUB_CLIENT_SECRET`, read from `deploy/compose/.env`, which git ignores (`.gitignore`:
  `/deploy/compose/.env`). Empty by default.
- Helm: the values keep their names (`keycloak.socialProviders.google.existingSecret`, keys `clientId`,
  `clientSecret`). The chart gives them to **maturad** as `secretKeyRef` environment variables and stops pasting them
  into the realm import (`_helpers.tpl:42-55` and `keycloak.yaml:82-89` are removed). The secret is then never in a
  ConfigMap, a values file or git.
- Never logged: `config.Config` gains the four fields; nothing prints the struct today, and a test asserts that the
  start-up log and every error path of the reconciler hold neither secret (search the captured log for the value).
  Keycloak masks the secret when the provider is read back **[to confirm]**, so the reconciler does not compare
  secrets: it writes the provider whenever the other fields differ **or** a hash of the secret, kept in the
  provider's `config` as `matura.secretDigest` (SHA-256 of secret and client id, hex), differs.

**The reconciler** (`internal/api` or a new `internal/social`, run from `cmd/maturad/main.go` after
`server.SetKeycloak`, on the worker that holds the leader lock so replicas do not race; it retries with backoff
until Keycloak answers, and never blocks start-up):

1. Needs `MATURA_KEYCLOAK_CLIENT_SECRET`. Without it and with a social setting: start-up error.
2. `FlowExists("matura social first login")`. If not: log an error naming the realm update (§6) and do nothing. It
   never falls back to the stock flow.
3. For each of `google`, `github`: when configured, create or update the provider with alias and `providerId` equal
   to the name, `enabled: true`, `trustEmail` (Google true, GitHub false), `hideOnLogin: false`,
   `firstBrokerLoginFlowAlias: "matura social first login"`, `postBrokerLoginFlowAlias: "matura post broker login"`,
   `config`: `clientId`, `clientSecret`, `syncMode: "IMPORT"`, `matura.managed: "true"`, `matura.secretDigest`, and
   for Google `hostedDomain` when set. When not configured and a provider of that alias carries `matura.managed`,
   set `enabled: false` (not deleted: people's links to it survive a mistake in the settings). A provider of that
   alias without the mark (made by hand, or by the chart's old import) is adopted when configured, and otherwise
   left alone, with a log line saying so.
4. An organisation's SSO connection can never take the aliases `google` or `github`: check how
   `internal/api/sso.go` builds aliases and reserve the two names there.
5. The outcome is kept in memory: `GET /portal/config.json` and the accept and join pages get
   `"social": ["google", "github"]` (the providers that are on), and `GET /admin/v1/stats` gets `social` with each
   provider's state (`on`, `off`, `realm-outdated`, `error`).

**The first-login flow `matura social first login`** (new in the realm file):

| Order | Step | Requirement |
|---|---|---|
| 10 | `matura-social` (new authenticator) | REQUIRED |
| 20 | sub-flow `matura social account` | REQUIRED |
| 20.10 | `idp-create-user-if-unique` | ALTERNATIVE |
| 20.20 | sub-flow `matura social existing account` | ALTERNATIVE |
| 20.20.10 | `idp-confirm-link` | REQUIRED |
| 20.20.20 | sub-flow `matura social prove account`: `idp-email-verification` ALTERNATIVE; sub-flow with `idp-username-password-form` REQUIRED and the conditional second-factor steps as in `matura browser second factor` | REQUIRED |

No "review profile" step: the address is taken from the provider and may not be edited before the account exists.

`matura-social` reads the brokered identity as `MaturaSsoAuthenticator.brokered` does
(`MaturaSsoAuthenticator.java:24-32`), looks for an account with the same address
(`session.users().getUserByEmail`), and asks maturad:

`POST /internal/v1/social-login`

```json
{"provider": "google", "email": "ann@acme.com", "account_exists": true, "account_email_verified": false,
 "registration_allowed": true, "signup": "<the request's matura_signup, if any>"}
```

Answers 200 `{}` or 403 `{"error": "access_denied", "error_description": "<code>", "detail": "<text for the page>"}`
like the other internal routes (`internal/api/internal.go:149-157`). maturad's rules, in order:

| Case | Answer |
|---|---|
| No address from the provider | `social_no_email`: "Your GitHub account shows no email address. Make one public in GitHub, or sign in another way." |
| The address is in a verified domain of an active organisation with single sign-on only | `sso_required` (the registration rule of `SignInPolicy`, `internal/store/sso.go:358-376`, applied before an account exists) |
| An account exists and its address is **not** confirmed | `account_unconfirmed`: "An account with this address exists and its address was never confirmed. Sign in to it with its password (use Forgot password if you do not know it), confirm the address, then add Google under Account." No link is made. This closes the takeover of §2.2: the only way into that account sets a new password first. |
| An account exists and its address is confirmed | allowed; the flow goes on to "add to existing account", proven by mail or by signing in (password and the account's second factor) |
| No account, and `registration_allowed` | allowed |
| No account, registration closed in the realm | allowed only when a pending invitation exists for exactly this address, or `signup` is a usable sign-up code (§4); else `registration_closed`: "This installation does not take new accounts. Ask for an invitation." |

maturad unreachable: the sign-in fails ("unavailable"), as everywhere.

What makes a new social account's address confirmed: Google, when Google's token says `email_verified` (Keycloak
honours the claim only with `trustEmail` on **[kc-source]**, `OIDCIdentityProvider.setEmailVerified`); GitHub,
never by itself, so Keycloak mails the person a confirmation link (realm `verifyEmail`) before the first sign-in
finishes **[to confirm]** for an account made by a provider with `trustEmail` off.

**Linking later.** A signed-in person adds or removes Google or GitHub on the Keycloak account page (the realm's
`idp_link` action is enabled, realm file line 144). That is safe without more rules: they are signed in.

### 2.4 How it meets the rest of the product

| Meets | Behaviour | Change |
|---|---|---|
| Organisation SSO | Addresses of a single-sign-on-only organisation cannot use social sign-in, before or after the account exists. An organisation with SSO that is not "only" lets its people use either; an account first made by Google is linked to the organisation's provider at the first SSO sign-in (`matura sso account`: `idp-auto-link`, for verified domains), as an account made with a password is. | none besides the first-login rule |
| Second factor | Asked after the social sign-in when A, B or C of §1.1 applies; `acr` is 2 only then. A Google session never counts as the organisation's own provider. | none |
| Invitations | The accept page gets "Continue with Google / GitHub" (`kc_idp_hint=<alias>`, with `login_hint`). Acceptance still needs the invited address, confirmed (`internal/store/invitations.go:421-426`): a Google account with another address answers `wrong-invitee`; a GitHub account is `email-not-verified` until the mailed link is used. | `internal/api/accept.html`, its config in `invitations.go:273-274` |
| Someone with no membership | They land on the portal's "You are not in any organisation yet" (`web/portal/src/pages/Home.tsx:33-45`), with "Create an organisation" when the installation allows it. Exactly what a person who registered with a password sees today. | none |
| Operators | An operator who signs in with a social account is asked for the second factor Keycloak holds (rule B). | none |
| Erasure, sessions, sign-out | The account is a Keycloak account like any other. | none |
| Password | A social-only account has no password. "Forgot password" gives it one (and for a break-glass owner that is the documented way, `docs/guide/sso.md:145-146`). | none |

Not planned: a per-organisation switch "no social sign-in for our members". Single sign-on only already says it for
organisations that care. Decision D5 if the owner wants it.

### 2.5 Steps for the owner at Google and GitHub (local stack, Keycloak at http://localhost:6002)

The redirect address Keycloak uses is `<Keycloak address>/realms/matura/broker/<alias>/endpoint`
(`internal/api/sso.go:185` builds the same for organisations' providers). It must match character for character:
`localhost`, not `127.0.0.1`, because the stack's `KC_HOSTNAME` is `http://localhost:6002`
(`deploy/compose/compose.yaml:56`).

**Google**

1. https://console.cloud.google.com → create or choose a project.
2. APIs & Services → OAuth consent screen (Google Auth Platform → Branding): app name, your support address.
   Audience: **External**, publishing status **Testing**, and add under **Test users** every Google address that
   will sign in (up to 100; other accounts are refused by Google until the app is published). Data access: only
   `openid`, `email` and `profile`, which need no review by Google.
3. Clients → Create client → Application type **Web application**. Authorised redirect URIs:
   `http://localhost:6002/realms/matura/broker/google/endpoint`. Leave "Authorised JavaScript origins" empty.
   Google accepts `http` for `localhost` only.
4. Copy the client ID and the client secret into `deploy/compose/.env`:
   `MATURA_COMPOSE_GOOGLE_CLIENT_ID=…` and `MATURA_COMPOSE_GOOGLE_CLIENT_SECRET=…`. Start the stack again.
5. For a real host: add `https://<Keycloak host>/realms/matura/broker/google/endpoint` to the same client, and
   publish the app (or keep test users).

**GitHub**

1. https://github.com/settings/developers → **OAuth Apps** → New OAuth App (an OAuth App, not a GitHub App).
2. Application name: anything. Homepage URL: `http://localhost:6001/portal/`. Authorization callback URL:
   `http://localhost:6002/realms/matura/broker/github/endpoint`. Leave "Enable Device Flow" off.
3. Register, then **Generate a new client secret**. Copy the client ID and the secret (shown once) into
   `deploy/compose/.env`: `MATURA_COMPOSE_GITHUB_CLIENT_ID=…`, `MATURA_COMPOSE_GITHUB_CLIENT_SECRET=…`. Start the
   stack again.
4. A GitHub OAuth App has one callback address: make a second app for a real host, with
   `https://<Keycloak host>/realms/matura/broker/github/endpoint`.
5. People whose GitHub profile shows no public address are still signed in if Keycloak may read their addresses
   (it asks for the scope `user:email`); their address is confirmed by a mail from Keycloak, so GitHub sign-up needs
   a working mail server (Mailpit on the local stack catches it at http://localhost:6003).

The console screens of both companies change often; the field names above are what matters.

### 2.6 Security analysis

| Threat | Answer |
|---|---|
| Takeover by pre-registering someone's address | No link is ever made to an unconfirmed account (§2.3). |
| Takeover through an unconfirmed GitHub address | GitHub addresses are never trusted; a new account is confirmed by mail; an existing confirmed account is linked only after proof of that account. |
| A Google account for an address whose mailbox changed hands | Linking to an existing account always needs proof of that account (mail to the address, or its password and factor). Not automatic. Decision D4 asks whether to make it automatic when both sides are confirmed; recommended no. |
| Getting around single sign-on only | Refused before the account exists and after every sign-in. |
| Getting around a required second factor | The post-login flow asks; maturad refuses tokens below level 2. |
| Secret in git, logs, ConfigMaps | Environment from an ignored file or a Kubernetes Secret; digest, not the secret, stored in Keycloak's config; log test. |
| Opening account creation where it was closed | New social accounts follow the realm's `registrationAllowed`, except for invited addresses and sign-up codes. |
| A hostile "provider" | Only the two aliases, made only by maturad from the operator's settings; organisations cannot take those aliases. |
| Open redirect or phishing through `kc_idp_hint` | The hint only chooses among the realm's providers. |

Residual: whoever controls a person's Google or GitHub account controls their Matura account once linked, as with
any social sign-in. Organisations that do not accept that use single sign-on only or require a second factor.

### 2.7 Tests

- Go: config (one of a pair missing is refused); the reconciler against `internal/keycloak/keycloaktest` (create,
  no-op when unchanged, update on a new secret, disable when unconfigured, adopt, never touch an unmarked provider
  when unconfigured, nothing when the flow is missing); no secret in logs; `social-login` rules, one test per row of
  the table; reserved aliases for SSO connections; `config.json` lists the providers.
- Java: `matura-social` for each answer, and with maturad failing.
- Live (`scripts/e2e_identity.py` already runs a throwaway realm as a social provider; point it at the new
  first-login flow): new account; existing confirmed account linked after password proof; existing unconfirmed
  account refused, then usable after forgot-password and confirmation; single-sign-on-only address refused before an
  account is made; registration closed with and without an invitation; second factor after social sign-in.
- By hand, once, with real Google and GitHub clients on the local stack (the acceptance check in §9). CI cannot.

## 3. A launcher for the organisation's apps

### 3.1 Today

| What | State | Code |
|---|---|---|
| Where an app lives | Matura does not know. The manifest holds `slug`, `name`, `client_id`, `auth.redirect_uris` (which may end in `*`), roles, tenancy, services. No home or launch address, no description, no icon. | `internal/store/manifest.go:17-33`, `:53-63` |
| Apps of an organisation | `tenant_app` (enabled or disabled); `GET /v1/tenants/{tid}/apps` for any member; `GET /v1/apps` gives every registered app with its whole manifest to anyone signed in. | `internal/api/handlers.go:516-523`, `:574-590`; `internal/store/apps.go:116-127`, `:224-257` |
| What a member may do in an app | Role grants (`role_grant`) for the organisation or a workspace, plus the manifest's `owner_role` for owners and admins; a new member gets each enabled app's default role. | `internal/store/tokens.go:305-322`; `internal/store/grants.go:107-135` |
| Portal | "App access" (`/t/{tid}/apps`) lists apps to enable and grant roles. No link opens an app. Members land on the organisation's Overview. | `web/portal/src/pages/Apps.tsx`; `web/portal/src/pages/Home.tsx:20-26`; `web/portal/src/app/Shell.tsx:44-54` |
| Opening an app in a given organisation | The contract has it: the app adds `matura_tenant=<slug or id>` to its authorisation request; no chooser page is shown then. The portal's own switch of organisation is in the browser only and does not change what Keycloak would pick for an app. | `docs/spec/03-app-integration-contract.md:146-150`; `MaturaOrganisationChooser.java:54-57`, `:93-97`; `internal/store/tokens.go:245-261` |
| Portal's content security policy | Images from the portal itself and `data:` only. | `internal/portal/portal.go:62-64` |

### 3.2 Design

**The manifest says how to open the app.** A new optional block:

```json
"launch": {
  "url": "https://canvas.example.com/login?org={tenant}",
  "description": "Design and run agent workflows",
  "icon": "data:image/svg+xml;base64,PHN2ZyB4bWxucz0i…"
}
```

| Field | Rules (in `Manifest.Normalize`, errors are `InvalidError` for the developer) |
|---|---|
| `url` | Absolute `https` address; `http` only for `localhost`, `127.0.0.1`, `[::1]` and names ending in `.localhost`. No user name, no fragment, at most 2000 characters. Its origin must be the origin of one of `auth.redirect_uris`: the launcher never sends people to a host the app does not sign in on. May contain `{tenant}` (the organisation's address name), `{tenant_id}` and `{workspace_id}` (the organisation's default workspace, empty when none), each replaced URL-encoded. No other braces. |
| `description` | Plain text, at most 140 characters. |
| `icon` | A `data:` URI of type `image/png`, `image/svg+xml` or `image/webp`, base64, at most 32 KB decoded. Nothing fetched from elsewhere: the portal's policy forbids it, and an address would let an app's host see who opens the launcher. The portal shows it only in an `<img>`, where an SVG cannot run script. |

The name shown is the manifest's `name`. An app without `launch.url` is not launchable and the launcher says so to
admins only. The manifest is stored as JSON (`app.manifest`), so **no migration**; `launch` appears in
`GET /v1/apps` and in the manifest diff (`internal/store/manifestdiff.go`) like any other field.

**What the app must do at that address** (contract §2, a new paragraph, and the developer guide): start a sign-in
with `matura_tenant` set to the organisation named in the address. If a session of the app is open for another
organisation, start a new sign-in the same way (it is silent: Keycloak's cookie is there). This is OpenID Connect's
"third-party initiated login" with one parameter of Matura's. The sample app's `/login?org=` already does it
(`docs/user-guide/developers.md:157-159`, `:362-366`). An address without a placeholder opens the app as the app
decides, which may show the organisation chooser: allowed, and the launcher marks nothing.

If the organisation requires a second factor and the portal session has none, the app's token request is refused
`mfa_required` and the app redirects with `acr_values=2`, as the contract already says (§2, table of refusals). The
launcher does nothing special.

**API.** `GET /v1/tenants/{tid}/launcher` (any active member; `tenantAccess(r, tid, false)`, so suspended and
deleted organisations, the IP allow-list and agents' tokens are handled as for every other route):

```json
{"items": [
  {"app": "agentcanvas", "name": "AgentCanvas", "description": "Design and run agent workflows",
   "icon": "data:image/svg+xml;base64,…", "url": "https://canvas.example.com/login?org=acme",
   "roles": ["editor"], "launchable": true, "state": "ready"},
  {"app": "notes", "name": "Notes", "roles": ["admin"], "launchable": false, "reason": "no-launch-url"}
]}
```

- Listed: apps that are registered and active, enabled for this organisation, **and in which the caller holds at
  least one role**: an active grant in the organisation or any of its workspaces, or the implicit owner role
  (`rolesFor`, without the workspace filter). No role, no tile: per-user visibility is the role model that exists,
  not a second list to keep.
- `launchable: false` items are returned only to owners and admins (so they see what is missing); members get
  launchable apps only.
- An operator with support access has no roles and gets an empty list.
- `state` is `ready`, or `setting-up` while the app's storage for this organisation is not ready (the binding of the
  service `main` is not in state `ready`, `internal/store/apps.go:227-231`); the portal shows such a tile without a
  link.
- `url` is expanded on the server. The portal renders it only when it starts with `https://` or `http://`.
- Cached by nobody (`Cache-Control: no-store`): it follows role changes at once.
- Store: one query in the organisation's scope, in a new `internal/store/launcher.go`; handler in a new
  `internal/api/launcher.go`; route in `server.go`; `api/openapi.yaml` (`TestOpenAPIMatchesRoutes` enforces it).

Nothing else is added: `GET /v1/apps` and `GET /v1/tenants/{tid}/apps` stay.

**Screen: the launcher, first section of the organisation's home (`/t/{tid}`, today "Overview")**

- Placed as the portal redesign plan has it (its §7.5): everybody lands on `/t/{tid}` as today, and "Your apps" is
  the first thing there; for a person who manages nothing it is most of the page. No new address and no new
  navigation entry. The same list is offered as an "Apps" menu in the top bar on every page.
- One tile per launchable app: icon (or the name's first letter when there is none), name, description. The whole
  tile is a link to `url`, opened in the same tab, `rel="noopener noreferrer"`.
- Owners and admins also see not-launchable apps as disabled tiles with the reason ("This app has no launch address;
  the installation's operators set it in the app's manifest") and a link "Manage app access" to `/t/{tid}/apps`.
- Empty states: no app enabled ("No apps yet", with "Enable an app" for those who may); apps enabled but none the
  person has a role in ("You have no role in any app here. Ask an admin of (organisation).").
- The existing "App access" page keeps its job (enable, roles) and gains an "Open" link per launchable app.
- Operator area, app page: the manifest view shows the launch address and icon. No new screen.

### 3.3 Security analysis

| Threat | Answer |
|---|---|
| A manifest sends people to a phishing page | Only operators register manifests (`PUT /admin/v1/apps/{slug}`), and the address must share an origin with a redirect URI of the same app, which is where sign-in already sends people. |
| Script through the address or the icon | Scheme checked on the server and again in the portal; icon only as `<img>` from a `data:` URI of three image types; the portal's content security policy is unchanged. |
| Learning of apps or organisations one has no part in | The route is per organisation and per caller; no role, no item. It reveals less than `GET /v1/apps` does today. |
| The organisation in the address is forged | It only preselects. Keycloak's mapper asks maturad at every token whether the person is a member, whether the app is enabled and whether the second-factor rule is met (`internal/store/tokens.go:128-152`). |
| Tokens or codes in the launch address | None are put there, and placeholders are ids and names only. |

### 3.4 Tests

- Go: manifest rules (each refusal; origin must match; placeholders; icon type and size); launcher store and handler:
  member with a grant, with a workspace-only grant, with none; admin's implicit role; disabled app; app without
  `launch`; another organisation's member (404 as everywhere); support access; expansion with a name that needs
  encoding; OpenAPI.
- Portal (vitest): tiles, empty states, admin-only tiles, unsafe scheme not rendered, landing rule.
- End to end (`e2e/tests/notes-app.spec.ts` has an app): the notes app's manifest gets `launch`; clicking its tile
  as a member of two organisations opens the app in the organisation the portal shows, without the chooser page.
- AgentCanvas is another repository: its manifest needs `launch` and its sign-in route must take the organisation
  (it has `AGENTCANVAS_AUTH_MODE=matura`; whether its login route takes `org` is **[to confirm]** there).

## 4. Self sign-up per organisation

### 4.1 Today

| What | State | Code |
|---|---|---|
| Making an account | Open to anyone: the realm has `registrationAllowed: true`, `registrationEmailAsUsername: true`, `verifyEmail: true`. Keycloak's sign-in page shows "Register". The registration form asks maturad only whether the address belongs to a single-sign-on-only organisation. | `keycloak/realm/matura-realm.json:4-6`; flow `matura registration form` (line 838); `MaturaSsoRegistration.java:31-53` |
| Joining an organisation | Only by invitation (the invited, confirmed address), by an owner's or operator's direct add (verified domain), by SSO just-in-time, by SCIM, or by import. No way for a person to join by themselves. | `internal/store/invitations.go:394-434`; `internal/api/handlers.go:378-455` |
| What a new member gets | The invitation's tenant role and app roles, and each other enabled app's default role. | `internal/store/invitations.go:467-523`; `internal/store/grants.go:107-135` |
| Seats | `max_members` of the plan, counted under a lock on the tenant row; 402 `plan-limit`. | `internal/store/entitlements.go:187-210`; `internal/store/members.go:53-57` |
| Creating organisations | `MATURA_TENANT_SIGNUP`: `open` (default; any signed-in person) or `operators`. `GET /v1/me` reports it; the portal offers "Create an organisation" on three screens when it is `open`. | `internal/config/config.go:160-163`; `internal/api/handlers.go:27`, `:62-73`; `web/portal/src/pages/Home.tsx:18`, `Organisations.tsx:47`, `app/Shell.tsx:131` |
| A person with an account and no organisation | The portal's "You are not in any organisation yet". | `web/portal/src/pages/Home.tsx:28-50` |
| Where a membership came from | Not recorded. `membership` has no such column. | `internal/store/migrations/0001_core.sql:49-58` |
| The accept page | Signs the invitee in or up at Keycloak (`prompt=create` opens registration) with the portal's public client and comes back to `/invitations/accept`; the client's redirect URIs are that page and `/portal/*`. | `internal/api/accept.html:65-92`; realm file lines 80-83 |
| Rate limits | Per address for unauthenticated routes (`MATURA_RATE_LIMIT_PUBLIC`, default 10 a second, burst 40), per signed-in principal for the rest. | `internal/api/ratelimit.go:80-100`; `internal/config/config.go:177-181` |

So the pieces exist (registration, confirmation by mail, default roles, seat limit); what is missing is a way to
join without an invitation, under the organisation's control.

### 4.2 Design

**Sign-up links.** An organisation has no self sign-up until an owner or admin makes a sign-up link; each link is a
secret address that lets whoever holds it join as a member. "Self sign-up is on" means "there is a usable link".
Several links may exist (one per demo, say), each with its own limits, and each can be ended by itself.

`<public URL>/portal/join?code=<43 random characters>`

The page is inside the portal on purpose: `/portal/*` is already a redirect URI of the portal's client, so **the
realm does not change**.

**Database** (migration `0059_signup_links.sql`: the next free number. The commit this plan was read at ends at `0056`; other
work in progress on 2026-11-29 had added `0057` and `0058` to the working tree. Take the next free one at build time):

```sql
CREATE TABLE signup_link (
    id                    uuid PRIMARY KEY,
    tenant_id             uuid NOT NULL REFERENCES tenant(id),
    label                 text NOT NULL,                      -- "Demo, 3 December"
    token_hash            bytea NOT NULL UNIQUE,              -- SHA-256 of the code, as invitations (HashToken)
    sealed_code           bytea NOT NULL,                     -- the code under the installation's key, to show the link again
    app_roles             jsonb NOT NULL DEFAULT '[]',        -- [{"app","role","workspace_id"?}], as invitation.app_roles
    grant_defaults        boolean NOT NULL DEFAULT true,      -- also give each other enabled app's default role
    allowed_email_domains text[] NOT NULL DEFAULT '{}',       -- empty: any (the security policy's list still applies)
    email_verification    text NOT NULL DEFAULT 'required' CHECK (email_verification IN ('required','none')),
    max_uses              integer NOT NULL CHECK (max_uses BETWEEN 1 AND 10000),
    used                  integer NOT NULL DEFAULT 0,
    expires_at            timestamptz NOT NULL,
    state                 text NOT NULL DEFAULT 'active' CHECK (state IN ('active','revoked')),
    created_by            uuid REFERENCES app_user(id),
    version               bigint NOT NULL,
    created_at            timestamptz NOT NULL DEFAULT now()
);
-- row-level security exactly as on invitation (tenant-owned, forced); grants to the runtime role as migrate.go does
ALTER TABLE membership ADD COLUMN source text NOT NULL DEFAULT 'other' CHECK (source IN ('other','signup'));
ALTER TABLE membership ADD COLUMN signup_link_id uuid REFERENCES signup_link(id);
```

Both `ALTER`s add a column with a constant default: no table rewrite, no lock worth naming, existing rows read
`other`. Nothing is dropped or rewritten, so an upgrade loses no data and the previous maturad keeps working beside
the new schema during a rolling upgrade (it never names the new columns). The role is not a column: a sign-up link
always gives `member`.

**Who may do what**

| Action | Who |
|---|---|
| Make, list, end links | Owner or admin of the organisation (`tenantAccess(r, tid, true)`); operators with support access read only. |
| Whether organisations may have links at all | The operator: `MATURA_SELF_SIGNUP` = `on` (default) or `off`; and the plan: `features.self_signup` when the plan lists it as `false` (`Limits.Features`, `internal/store/entitlements.go:32`). Off: making a link answers 403 `self-signup-off`, and existing links stop working. Decision D6 is the default. |
| Unconfirmed addresses (`email_verification: none`) | Only when the operator set `MATURA_SIGNUP_UNVERIFIED=on` (default off). §4.4. |

**Limits on a link** (checked when it is made and again at every join)

| Limit | Default | Bounds | Why |
|---|---|---|---|
| Expiry | 7 days | 1 hour to 90 days | A forgotten link closes by itself. |
| Uses | 25 | 1 to `MATURA_SIGNUP_LINK_MAX_USES` (default 1000) | A leaked link cannot fill the organisation. |
| Links per organisation | | at most 10 active | |
| Domains | none | up to 20 | "Only people at the customer I am showing this to". The security policy's `allowed_email_domains` applies besides (`SecurityPolicy.AllowsEmail`). |
| Seats | the plan's `max_members` | | `addMember(..., enforce=true)`: 402 `plan-limit`, and nothing is counted as used. |
| Roles | default role of each enabled app | | A named app role may not be the app's `owner_role` and may not hold the permission `*`; the app must be enabled; checked as `checkInvitedRoles` does, and again when joining (a role deleted since is skipped, as for invitations). |
| Rate | | 30 joins an hour per link and replica; the public preview under `MATURA_RATE_LIMIT_PUBLIC`; the join under the per-person limit | Slows a script. In memory (`internal/ratelimit`), like the other limits. |

**Which apps new members get.** With `grant_defaults` (the default): what an invited member gets today, the default
role of every enabled app, with `app_roles` replacing the default where it names an app. Without it: only the apps
named in `app_roles`; they have no role in the others, so those do not appear in their launcher (§3) and their
tokens for them carry no roles.

**API**

| Route | Who | Does |
|---|---|---|
| `GET /v1/tenants/{tid}/signup-links` | owner, admin | `{"allowed": true, "unverified_allowed": false, "items": [...]}`; each usable link with its `url`, so that an owner can copy it again; `state` reads `expired` or `used-up` when that is why one no longer works (then without `url`). |
| `POST /v1/tenants/{tid}/signup-links` | owner, admin | Body: `label`, `expires_in` (seconds) or `expires_at`, `max_uses`, `app_roles`, `grant_defaults`, `allowed_email_domains`, `email_verification`. 201 with the link's record and `"url"` (`Cache-Control: no-store`, on the list too; keep the response out of the idempotency store the way invitation links and temporary passwords are, migration `0026`). |
| `DELETE /v1/tenants/{tid}/signup-links/{id}` | owner, admin | Ends the link. `?remove_members=true` also removes the people who joined with it and are still plain members with `source = 'signup'` (each through `RemoveMember`, so grants are revoked and events go out). 200 `{"removed": n}`. |
| `GET /signup/preview?code=…` | anyone (per-address limit) | `{"tenant_name", "email_verification", "allowed_email_domains", "social": [...], "registration": true}` or 410 `signup-closed`. The same 410 for a code that never existed, expired, was ended, is used up, belongs to an organisation that is not active, or when the operator's switch is off: holding a dead code tells nothing. |
| `POST /v1/signup:join` `{"code"}` | a signed-in person (`personOnly`) | Joins. 200 `{"membership", "tenant": {"id","slug","name"}}`. |
| `GET /v1/me` | | gains `"can_create_tenant": bool` (below). `tenant_signup` stays. |
| `GET /v1/tenants/{tid}/members` | | each member gains `source` and `signup_link_id`. |

`POST /v1/signup:join`, in one transaction in the organisation's scope, in this order:

1. The link by `token_hash`, `FOR UPDATE`; `lockTenant`. Not usable → 410 `signup-closed`.
2. Already an active member → 200 with the membership; nothing counted.
3. A membership of theirs with status `removed` or `deactivated` → 403 `signup-removed` ("an admin removed you from
   this organisation; ask them for an invitation"). A person an owner removed does not walk back in.
4. The caller's address: must be confirmed (`p.EmailVerified`) unless the link says `none` and the operator allows
   it → 403 `email-not-verified`. Must be in the link's domains and the policy's → 403 `signup-domain`.
5. `addMember(tx, tid, user, "member", true)` with `source = 'signup'`, `signup_link_id`; the grants; `used + 1`;
   `app_user.last_tenant_id` (so the next sign-in opens this organisation, as acceptance does,
   `invitations.go:493`).
6. Audit in the organisation's log: `signup.joined` (link id and label, never the code). Refusals 3 and 4 are
   audited as `signup.refused` with the reason. Making and ending links: `signup_link.created`,
   `signup_link.revoked`.

The address needs no check against single sign-on only here: such a person cannot have signed in with a password or
a social account in the first place (§1.1 F, §2.3), and one who came through their organisation's provider may join.

**The join page** (`/portal/join`, a route of the portal that works **before** sign-in; today `main.tsx:79` sends
every visitor to Keycloak first, so the entry code gets one exception for this path):

1. Reads `code`, takes it out of the address bar and keeps it in `sessionStorage` for the trip to Keycloak, as the
   accept page does with invitation tokens (`internal/api/accept.html`).
2. `GET /signup/preview`. Closed → "This sign-up link is no longer open. Ask the person who gave it to you." and a
   link to sign in. Open → "Join **(organisation)**", any domain restriction in words, and:
   - **Create an account** (`prompt=create`; hidden when `registration` is false),
   - **Continue with Google / GitHub** for each provider that is on (`kc_idp_hint=<alias>`),
   - **I already have an account** (`prompt=login`).
   Every one of them carries `matura_signup=<code>` in the authorisation request (Keycloak keeps extra request
   parameters as client notes, the way `matura_tenant` travels, `MaturaTokenMapper.java:46`), for §2.3 and §4.4.
3. Back from Keycloak, signed in: `POST /v1/signup:join`. On success, straight to the launcher of that organisation
   (`/portal/t/{tid}`): **the person is signed in and inside without another step**. With one launchable app,
   still the launcher, not the app: they see where they are.
4. Refusals in words: address not confirmed (with "Send the confirmation again", which starts Keycloak's
   `kc_action=VERIFY_EMAIL`), wrong domain (with the address they are signed in as and "Sign in as someone else"),
   organisation full ("Tell the person who invited you that (organisation) has no free seats"), removed, closed.
5. Someone already signed in to the portal who opens the link skips step 2's buttons: "Join (organisation) as
   (address)?" and one button.

`registration` in the preview: whether the realm takes new password accounts. maturad cannot read the realm's
setting with its service account; it reads Keycloak's discovery document once a minute and looks for `create` in
`prompt_values_supported` **[to confirm]** that Keycloak lists it only when registration is allowed; if that does
not hold, always show the button and let Keycloak's own page say that registration is closed.

**Screens for owners and admins**

- Organisation → Members (or Invitations; the redesign decides): a section **Self sign-up**, off by default, with
  one sentence on what it does. "Turn on" opens the dialog to make the first link.
- **New sign-up link** dialog: label; expires (1 day, 7 days, 30 days, a date); how many people (25); who may use it
  (anyone, or addresses at these domains); what they get: "the default role in every enabled app" (listed, with
  each app's default role) or chosen roles per app; address confirmation ("required", or, only when the installation
  allows it, "not required", with the warning of §4.4). The role "member" is stated, not chosen.
- After creating, and in the list for as long as the link works: the address in a copy field, with the sentence
  "Anyone who has this link and meets its rules becomes a member until it expires."
- The list: label, made by, expires, used / max, state; "End link" with a confirmation that offers "Also remove the
  n people who joined with it".
- "Turn off self sign-up" ends every active link in one confirmation.
- Members list: a mark "joined by sign-up link" (with the link's label) and a filter for it.
- Operator area, tenant page: the count of active links and of members who joined by link. Read only.

**When it is turned off** (a link is ended, expires, is used up, or the operator's or plan's switch goes off): the
join page says closed, to everyone, at once (the check is in the transaction, no cache). People who already joined
**stay members** with what they were given, because they may hold real work by then; the owner removes them from the
members list, or all of a link's at once when ending it. A removed person cannot rejoin by link.

**Organisations of their own.** New rule in `createTenant` (`internal/api/handlers.go:62-73`), after the existing
ones: a person **all** of whose memberships, of any status, have `source = 'signup'` (and who has at least one) may
not create an organisation: 403 `tenant-signup-closed`, unless the operator set
`MATURA_SIGNUP_MEMBERS_CREATE_TENANTS=on` (default off). `GET /v1/me` reports the outcome as `can_create_tenant`,
and the portal's three "Create an organisation" places use that instead of `tenant_signup`. Operators are not bound.

What this does and does not do, to be said in the guide: it keeps people who came in through a demo link from
creating organisations. On an installation with `MATURA_TENANT_SIGNUP=open`, anyone can still register directly and
create one **before** using a link; that is what `open` means, and an operator who wants no self-made organisations
at all sets `MATURA_TENANT_SIGNUP=operators`, which already binds everyone.

**The realm's registration.** Unchanged: `registrationAllowed` stays as each installation has it. With it on
(shipped), a sign-up link adds a membership to an account anyone could already make. With it off, a link works for
people who have an account and, when social sign-in is on, for new social accounts (the code is what lets the
first-login rule of §2.3 create the account); "Create an account" is hidden.

### 4.3 Confirmation of the address, and demos without a mail server

`email_verification: required` (the default) uses what exists: Keycloak mails a link at registration and the
sign-in continues when it is used (the invitation flow does exactly this, `scripts/e2e_invite_signup.mjs`). A demo
needs a way for that mail to arrive:

| Situation | What works with `required` |
|---|---|
| Local stack | Mailpit catches the mail (http://localhost:6003); with the SMTP change being made now, a real mailbox. |
| A host with a mail server | Works. |
| A host with no mail server, Google sign-in on | **Works without any mail**: Google states the address is confirmed. This is the recommended way to demo without a mail server. |
| A host with no mail server, no Google | Does not work: nobody can confirm. Only `none` (§4.4) helps. |

### 4.4 `email_verification: none` (optional work package, decision D7)

What it would take, and why it is separate:

- The realm's `verifyEmail` is one switch for everyone: while it is on, Keycloak stops every unconfirmed account at
  sign-in **[kc-source]** (`VerifyEmail.evaluateTriggers`). So `none` needs the realm switch **off** and a step of
  Matura's that asks for confirmation instead: a required-action provider `matura-email-policy` whose
  `evaluateTriggers` (the technique of the organisation chooser, `MaturaOrganisationChooser.java:83-112`) adds
  Keycloak's `VERIFY_EMAIL` unless maturad says the account is exempt (`POST /internal/v1/email-policy`
  `{user_id, signup}`; unreachable → ask for confirmation). Exempt only when `MATURA_SIGNUP_UNVERIFIED=on` **and**
  either the request carries a usable code of a link with `none`, or the account's active memberships all have
  `source = 'signup'` through links with `none`.
- An unconfirmed account stays unconfirmed (`email_verified: false` in every token) and maturad keeps treating it
  as identifying nobody: it cannot accept invitations (already so), cannot be added by address, cannot create
  organisations, cannot be anything but `member`.
- **The new risk.** Today an unconfirmed account never gets a session, so it cannot set up a passkey, an
  authenticator or a social link. With `none` it can. Mallory signs up through a demo link as `ann@acme.com`, adds a
  passkey, and waits. When Ann later takes the account over with "Forgot password" and confirms the address,
  Mallory's passkey still signs in. Containment: when maturad first sees an account that was exempt arrive with a
  confirmed address (the mapper sends `email_verified` with every token, `internal/api/internal.go:78`), it refuses
  that token, removes the account's second factors, passkeys and identity-provider links and ends its sessions
  through the admin API (`ResetSecondFactors` exists, `internal/keycloak/users.go:119`; removing federated
  identities is new), records `user.confirmed_after_unverified_signup`, and the person signs in again with the
  password they set. This needs a flag on `app_user` (`unverified_signup boolean`) and careful tests.
- Realm change for existing realms (§6), a new extension class, a new internal route, the containment, and a
  readiness gap while the switch is on.

It roughly doubles the Keycloak work of the whole plan and weakens a rule the 2026-11-27 review relied on
("unverified addresses identify nobody" then depends on the containment being right). Recommendation: do not build
it now; demo with Mailpit or the real mail server locally and with Google on a host. The schema and API above
already carry the field, so adding it later changes no contract: until then `none` is refused with 403
`signup-unverified-off`.

### 4.5 Security analysis

| Threat | Answer |
|---|---|
| A leaked link | Expiry, use cap, domains, seat limit, ending it, removing everyone who used it. The code is 256 bits; it is looked up by its hash and kept besides only sealed under the installation's key (as an SSO connection's client secret is, `tenant_sso` `SealedSecret`), readable by the organisation's owners and admins; the join page takes it out of the address bar and the portal sends no referrer (`internal/portal/portal.go:79`). |
| Guessing codes, or learning which organisations have links | One answer for every dead or unknown code; per-address limit on the preview. |
| Mass sign-up by a script | Per-link and per-person rates, the cap, the seat limit; account creation itself is Keycloak's (confirmation mail, brute-force protection; a CAPTCHA on Keycloak's registration page is the operator's choice and not part of this plan). |
| Gaining more than a member has | The role is fixed to `member` in code and by having no column; app roles exclude each app's owner role and `*`; changing a member's role afterwards is the existing owner and admin routes. |
| An admin opening the organisation against the owners' wish | Admins can invite anyone already; a link is the same power made convenient. Everything is in the audit log. Decision D8 if the owner wants links to be owner-only. |
| A sign-up member creating organisations | Refused unless the operator allows (§4.2), with the stated limit of that rule. |
| A removed person returning | 403 `signup-removed`. |
| Cross-organisation effects in the shared realm | A link adds a membership of one organisation. The account is the person's own realm account, as with invitations: joining gives the organisation no control over it (`controlsAccount`, `internal/store/sso.go:525-529`, is not extended), so its admins cannot reset the person's second factor or sessions. |
| Billing | Each join takes a seat; the plan's limit is enforced in the same transaction that counts. Deactivated members hold a seat (existing rule); removing frees it. |
| Unconfirmed addresses | Not possible unless D7 is built and the operator turns it on. |

### 4.6 Tests

- Go store and API (`internal/api/signup_test.go`, `internal/store`): each limit; each refusal and its audit line;
  idempotent re-join; removed person; concurrent joins at the cap and at the seat limit (no over-count); expiry
  without a job; ending with and without removing members, leaving alone a person whose role was raised; operator
  and plan switches; `none` refused; preview's single answer; the code absent from logs, audit and the idempotency
  store, and absent from the list for a link that no longer works; row-level security of `signup_link` in the cross-tenant suite (`internal/store/isolation_test.go`);
  `can_create_tenant` and the 403 for sign-up-only people, with the operator's override; migration up on a database
  with members (`internal/store/migrations_test.go`).
- Portal (vitest): the join page's states; the section and dialog; the link shown only to owners and admins.
- End to end (Playwright, `e2e/tests/signup.spec.ts`, modelled on `invite.spec.ts`): an owner makes a link; a new
  person registers through it, confirms by the mail in Mailpit, lands on the launcher and opens the notes app in
  that organisation; the link ended → closed; "Create an organisation" absent for that person.

## 5. All changes in one place

### 5.1 Settings

| Setting | Values, default | Feature |
|---|---|---|
| `MATURA_OPERATOR_SECOND_FACTOR` (exists) | `required`, `off`; the installation's default | 1; now obeyed by Keycloak too |
| `MATURA_SOCIAL_GOOGLE_CLIENT_ID`, `_CLIENT_SECRET`, `MATURA_SOCIAL_GOOGLE_HOSTED_DOMAIN` | empty | 2 |
| `MATURA_SOCIAL_GITHUB_CLIENT_ID`, `_CLIENT_SECRET` | empty | 2 |
| `MATURA_SELF_SIGNUP` | `on` (default), `off` | 4 |
| `MATURA_SIGNUP_LINK_MAX_USES` | 1000 | 4 |
| `MATURA_SIGNUP_MEMBERS_CREATE_TENANTS` | `off` (default), `on` | 4 |
| `MATURA_SIGNUP_UNVERIFIED` | `off` (default), `on`; `on` is refused at start-up until D7 is built | 4 |
| Compose: `MATURA_COMPOSE_OPERATOR_SECOND_FACTOR`, `MATURA_COMPOSE_GOOGLE_CLIENT_ID`, `_SECRET`, `MATURA_COMPOSE_GITHUB_CLIENT_ID`, `_SECRET` | empty | 1, 2 |
| Chart: `maturad.selfSignup`, `maturad.signupMembersCreateTenants`; `keycloak.socialProviders.*` now feeds maturad | | 2, 4 |

All parsed in `internal/config/config.go` with the file's existing helpers (`onOff`, pairs validated in `Validate`),
documented in the technical specification §10 and `docs/guide/kubernetes.md`.

### 5.2 API

| Route | New or changed | Feature |
|---|---|---|
| `POST /internal/v1/sign-in-policy` | answer gains `operator_second_factor` | 1 |
| `PUT /v1/tenants/{tid}/security-policy` | turning `require_mfa` off is owner-only (D1) | 1 |
| `GET /admin/v1/stats` | gains `operator_second_factor`, `social` | 1, 2 |
| `POST /internal/v1/social-login` | new | 2 |
| `GET /portal/config.json` | gains `social` | 2 |
| `PUT /admin/v1/apps/{slug}` | manifest takes `launch` | 3 |
| `GET /v1/tenants/{tid}/launcher` | new | 3 |
| `GET`, `POST /v1/tenants/{tid}/signup-links`, `DELETE …/{id}` | new | 4 |
| `GET /signup/preview` | new, public | 4 |
| `POST /v1/signup:join` | new | 4 |
| `GET /v1/me` | gains `can_create_tenant` | 4 |
| `GET /v1/tenants/{tid}/members` | members gain `source`, `signup_link_id` | 4 |
| `POST /v1/tenants` | refuses sign-up-only people | 4 |

New problem types: `self-signup-off`, `signup-closed` (410), `signup-removed`, `signup-domain`,
`signup-unverified-off`; reused: `email-not-verified`, `plan-limit`, `tenant-signup-closed`. Every route goes into
`api/openapi.yaml`; `TestOpenAPIMatchesRoutes` fails otherwise. Events: joins emit the existing `membership.added`
and `grant.added`; apps need nothing new. The SDKs are not touched.

### 5.3 Database

One migration, `0059_signup_links.sql` (§4.2): table `signup_link` with row-level security, two columns on
`membership`. If D7 is built later: `app_user.unverified_signup`. Features 1, 2 and 3 store nothing new (the manifest
is JSON; providers live in Keycloak).

### 5.4 Keycloak extension (`keycloak/extensions`)

| Class | Change | Feature |
|---|---|---|
| `MaturaSignInPolicyAuthenticator` | obey `operator_second_factor`; raise for `has(user)`, not `canBeChallenged` | 1 |
| `MaturaOperatorSecondFactorCondition` (+ factory), id `matura-operator-second-factor` | new | 1 |
| `MaturaSocialAuthenticator` (+ factory), id `matura-social` | new | 2 |
| `MaturaClient` | `socialLogin(...)`; the answer's new field | 1, 2 |
| `META-INF/services/org.keycloak.authentication.AuthenticatorFactory` | two more lines | 1, 2 |

No change to the token mapper, the chooser or the theme. Two new classes keep to "few extensions" (HANDOVER §5).

## 6. The realm, and upgrading an installation that exists

Keycloak imports `keycloak/realm/matura-realm.json` only when the realm does not exist
(`deploy/compose/compose.yaml:34`, chart `keycloak.importRealm`). Everything below is therefore delivered twice:
in the file, for new realms, and by another route for existing ones.

| # | Realm change | For | New realm | Existing realm |
|---|---|---|---|---|
| R1 | Flow `matura social first login` with its three sub-flows (§2.3) | 2 | realm file | update script |
| R2 | In `matura sso operator`: the condition `conditional-user-role` replaced by `matura-operator-second-factor` with the same role setting | 1 | realm file | update script |
| R3 | Providers `google`, `github` | 2 | made by maturad at start-up | made by maturad at start-up |
| R4 | The four `matura-sign-in-policy` steps obeying the operator setting | 1 | no realm change | no realm change (new image is enough) |
| (R5) | Only with D7: `verifyEmail` off, required action `matura-email-policy` registered and enabled | 4 | realm file | update script |

Features 3 and 4 change nothing in the realm: the join page is under `/portal/*`, already a redirect URI of
`matura-console` (realm file lines 80-83), and registration, confirmation and `prompt=create` are used as they are.

**The update script: `keycloak/update_realm.py`** (new; Python 3 standard library only, like
`keycloak/require_operator_second_factor.py`, whose `Keycloak` class and `admin_token` it reuses by import).

- `--url <Keycloak admin address> [--realm matura] [--role matura-operator] [--apply]`, credentials from
  `KC_ADMIN_USER`/`KC_ADMIN_PASSWORD` or `KC_ADMIN_TOKEN`. Without `--apply` it changes nothing and prints what is
  missing; with it, it makes the changes and prints each. Exit status 0 when the realm is current, 3 when changes
  are pending (for CI), 1 on error.
- It reads the flows **from the realm file** (`--realm-file`, default beside the script) rather than carrying a
  second copy: for each flow in a fixed list of aliases, create it and its executions (provider, requirement, order,
  settings) when the alias does not exist. A flow that exists is never edited, except for the one named swap of R2,
  which it does only when it finds exactly the stock condition there.
- It refuses to start a change when the Keycloak it talks to does not offer the providers the flows name
  (`GET /admin/realms/{realm}/authentication/authenticator-providers` lacks `matura-social`): the image is too old.
- Safe to run again; safe to run while people sign in (new flows are unused until maturad points a provider at them;
  the R2 swap is one execution replaced within a sub-flow, so do it in one request sequence and test a sign-in
  afterwards with an administrator session left open, as `docs/guide/sso.md:161` advises).

**Local stack.** A one-shot Compose service `keycloak-realm-update` (a pinned `python:3-alpine` image, the script
and the realm file mounted read-only, `--apply`, after `keycloak-dev-setup`) runs at every `up`. The owner's
existing local realm, users, organisations and AgentCanvas onboarding are then brought up to date by
`docker compose -f deploy/compose/compose.yaml up --build`, with no volume touched: Keycloak's and maturad's data
stay in the `pgdata` volume, maturad runs migration `0059` at start, and the realm keeps every user, client and
session. The service is development convenience; production runs the script by hand, once, as it does for the
operator rule today.

**Order of an upgrade (Helm or by hand)**

1. Back up as usual (`docs/guide/backup.md`). Nothing here deletes or rewrites data; this is the standing rule.
2. Upgrade maturad (migration `0059` runs in the chart's migration Job) and the Keycloak image. Both orders work:
   - new maturad, old Keycloak: the new answer field is ignored; social stays off (`realm-outdated`);
   - old maturad, new Keycloak: a missing field means "required"; nothing uses the new flow yet.
3. `python3 keycloak/update_realm.py --url … ` to see, then `--apply`.
4. Set the social settings (if wanted) and restart maturad; the reconciler makes the providers.
5. Check: `GET /admin/v1/stats` shows `social` `on`; sign in with each provider.

**An installation that used the chart's social providers.** Its realm holds `google`/`github` made by the import,
bound to the stock first-login flow. After step 2 the chart passes the same Secret to maturad; until step 3 the
reconciler finds the flow missing and leaves the providers exactly as they are (sign-in keeps working, the log says
`realm-outdated`); after step 3 it adopts them and binds the new flow. People's existing links are kept: the alias
does not change.

**Rolling back.** The previous maturad ignores the new table and columns. Providers bound to
`matura social first login` need the new Keycloak image: before going back to the old image, unset the social
settings and restart maturad so that it disables the providers, or social sign-in fails (closed) at the first step.
Sign-up links stop working with the old maturad (no route) and work again after upgrading; members stay.

**Tests of the path.** `deploy/test.sh --live` already imports the realm into the built image: extend it to (a)
import the **previous release's** realm file (kept as a fixture under `deploy/testdata/realm-1.0.json`), start the
new image on it, run the script without `--apply` (expect exit 3), with it (expect each change), and again (expect
0 and no change); (b) compare the flows the script made with a fresh import, execution by execution.

## 7. Documents to update with the code

`CHANGELOG.md` (1.0, unreleased); `docs/user-guide/operators.md` (settings, social set-up with the steps of §2.5,
the "MFA off" table of §1.5), `organisation-admins.md` (sign-up links, launcher), `members.md` (launcher, joining by
link, social sign-in, removing a factor), `getting-started.md` (Compose variables), `troubleshooting.md`
(`realm-outdated`, "redirect_uri_mismatch" at Google, GitHub without a public address, "it asked me to set up an
authenticator again"); `docs/guide/kubernetes.md` (social section rewritten, the realm update, a second factor for
operators), `upgrade.md`, `sso.md` (social beside SSO), `designing-apps-for-matura.md` and
`docs/user-guide/developers.md` (`launch`); `docs/spec/02-technical-specification.md` §5, §6, §10, §16.2;
`docs/spec/03-app-integration-contract.md` §2 (launch address); `api/openapi.yaml`; `HANDOVER.md`.

## 8. Work packages

Files that several features touch are changed **once, first**, by one builder (WP-0), with stubs; after that each
package owns its files and no two packages edit the same one. `internal/portal/dist` (the committed portal bundle)
is built once, at the end (WP-9).

| WP | Contents | Owns (nobody else edits these) | Needs | Size |
|---|---|---|---|---|
| **0 Scaffold** | Config fields and validation with tests; `Server` setters and fields; every new route registered to a handler in the file its package owns, each a stub answering 501; OpenAPI entries; `main.go` wiring; Compose and chart variables; `MaturaClient` methods and the answer field; services file; migration `0059`; portal: the route `/join`, `types.ts`, `endpoints.ts`, config type, the `can_create_tenant` swap in `Home.tsx`, `Organisations.tsx`, `Shell.tsx`, and the place in `Shell.tsx` for the "Apps" menu (falling back to `tenant_signup` while the field is absent), the pre-sign-in exception in `main.tsx`; a store interface `SignupCodeUsable(ctx, code) (bool, error)` returning false | `internal/config/*`, `internal/api/server.go`, `internal/api/internal.go` (route list only), `cmd/maturad/main.go`, `api/openapi.yaml`, `deploy/compose/compose.yaml`, `deploy/helm/**`, `MaturaClient.java`, `META-INF/services/*`, `internal/store/migrations/0059*`, `web/portal/src/app/router.tsx`, `Shell.tsx`, `lib/types.ts`, `lib/endpoints.ts`, `main.tsx`, `pages/Home.tsx`, `pages/Organisations.tsx` | none | M |
| **1 Second factor** | §1.4, §1.3 | `MaturaSignInPolicyAuthenticator*.java`, `MaturaOperatorSecondFactorCondition*.java`, their tests; the `signInPolicy` handler's answer (a helper in new `internal/api/secondfactor.go` called from `internal.go`'s existing handler: WP-0 adds the call); `internal/store/security.go`, `internal/api/security.go`, `internal/api/console.go` (stats); `web/portal/src/pages/Security.tsx`, `Account.tsx` and their tests | 0 | S |
| **2 Social** | §2.3, §2.4 | new `internal/social/*` (reconciler), new `internal/api/social.go`, new `internal/store/social.go`, `internal/keycloak/idp.go`, `internal/api/sso.go` (reserved aliases), `internal/api/accept.html`, `internal/api/invitations.go` (accept page config), `internal/portal/portal.go`; `MaturaSocialAuthenticator*.java` and tests | 0 | L |
| **3 Realm and upgrade** | §6: R1, R2 in the realm file, `update_realm.py`, the Compose update service (WP-0 leaves a marked place), `deploy/test.sh`, the old-realm fixture, `scripts/e2e_identity.py` additions for 1 and 2 | `keycloak/realm/matura-realm.json`, `keycloak/*.py`, `deploy/test.sh`, `deploy/testdata/*`, `deploy/compose/dev-realm/*`, `scripts/e2e_identity.py` | Java of 1 and 2 for the live tests; the file changes can start at once | M |
| **4 Launcher** | §3 | `internal/store/manifest.go` (+ tests), new `internal/store/launcher.go`, new `internal/api/launcher.go`, new `web/portal/src/app/Launcher.tsx` (the section and the top-bar menu), `pages/Overview.tsx`, `pages/Apps.tsx`, `operator/AppManifest.tsx`, `e2e/fixtures` (notes app manifest), `e2e/tests/launcher.spec.ts` | 0 | M |
| **5 Sign-up** | §4.2 without `none` | new `internal/store/signup.go`, new `internal/api/signup.go`, `internal/store/members.go` (source), `internal/store/models.go` (membership fields), `internal/api/handlers.go` (`getMe`, `createTenant`, member list), new `web/portal/src/pages/Join.tsx`, new `web/portal/src/app/SignupLinks.tsx`, `pages/Members.tsx`, `pages/Invitations.tsx`, `operator/TenantDetail.tsx`, `e2e/tests/signup.spec.ts` | 0; 4 for the landing page (falls back to Overview until it exists) | L |
| **9 Integrate** | Build `internal/portal/dist`; documents of §7; the whole suite (`make test`, Java, portal, `deploy/test.sh --live`, Playwright); the acceptance checks of §9 on the local stack; the by-hand Google and GitHub check with the owner's clients | `internal/portal/dist/**`, `docs/**` (except this file), `CHANGELOG.md`, `HANDOVER.md` | all | M |
| (7 Unconfirmed sign-up) | §4.4, only if D7 says yes | new `MaturaEmailPolicy*.java`, new `internal/api/emailpolicy.go`, `internal/store/users.go`, realm R5 with WP-3's owner | 5 | L |

Order: 0, then 1, 2, 3, 4, 5 in parallel, then 9. Packages 1 and 4 are independent of everything else and can ship
alone; 5 is useful without 2 (password sign-up with confirmation by mail) and better with it.

Working with the portal redesign: the new screens are self-contained components (`Launcher.tsx`, `Join.tsx`,
`SignupLinks.tsx`) with their data hooks apart from their markup, so the redesign restyles them without touching
behaviour. Navigation, landing and where the sign-up section sits are the redesign's to move; this plan fixes only
what each screen holds and does. Whichever of the two lands second rebases, and the bundle is built once after both.

Environment (from the project's notes): no Go on the host, so Go builds and tests run in Docker with the version in
`go.mod` (doc 22 §2.4); the Keycloak extension builds in the image's Maven stage.

## 9. Acceptance checks

On the local stack with `MATURA_COMPOSE_AUTH=oidc`, an existing database and realm from before this work (the
upgrade is part of the check).

**Upgrade**
1. `docker compose … up --build` on the old volumes: maturad starts, migration `0059` applied, every earlier
   organisation, member and app is there, the AgentCanvas client still signs in.
2. `keycloak-realm-update` prints the changes once; a second `up` prints none.

**1 Second factor**
3. With nothing set (a stack that requires it): an operator is asked at sign-in, as before.
4. `MATURA_COMPOSE_OPERATOR_SECOND_FACTOR=off`, `up`: a new operator account signs in with a password alone, the
   operator area works, the dashboard shows the warning line, `matura check` lists the gap.
5. An account with an authenticator app is still asked. After deleting the authenticator and keeping the recovery
   codes, it is **not** asked and not made to enrol.
6. An admin cannot turn `require_mfa` off (403); an owner can; a member of that organisation is then not asked.

**2 Social**
7. With no social setting: Keycloak's sign-in page has no social button; `stats.social` is `off`.
8. With the owner's Google client in `.env`: the button appears; a Google address with no account lands in the
   portal as a new, confirmed account with no organisation.
9. Register `x@…` with a password and do not confirm; "Continue with Google" as `x@…` is refused with the
   unconfirmed-account message; after "Forgot password" and confirming, Google can be added on the account page.
10. An address of a single-sign-on-only organisation is refused through Google.
11. An organisation with `require_mfa`: a member signing in with Google is asked for the Keycloak factor; the app
    token has `acr` 2.
12. GitHub with the owner's client: sign-in works; a new account is asked to confirm its address by mail.
13. `grep` of maturad's and Keycloak's logs and of `git status` shows neither secret; reading the provider back from
    Keycloak's admin API shows no secret.

**3 Launcher**
14. The notes app with `launch` set and enabled in two organisations: a member with a role sees its tile in each;
    the tile opens the app in the organisation the portal shows, without the chooser.
15. A member without a role in an app does not see it; an admin sees an app without a launch address as disabled.
16. A manifest whose launch address is on another origin than its redirect URIs is refused (422).
17. Everybody lands on the organisation's home with "Your apps" first; a plain member sees little else.

**4 Sign-up**
18. A new organisation has no link and the section says off. A member cannot make a link (403).
19. An owner makes a link (7 days, 2 uses). In a private window: the join page names the organisation; "Create an
    account" → registration → the mail in Mailpit → back, signed in, on the launcher; the member appears with role
    `member`, source "sign-up link", and the default app roles.
20. A third person is told the link is closed (2 uses). An address outside the link's domains is refused.
21. With `max_members` reached: "no free seats", and `used` did not grow.
22. That member has no "Create an organisation" anywhere and `POST /v1/tenants` answers 403; with
    `MATURA_SIGNUP_MEMBERS_CREATE_TENANTS=on` both change.
23. Ending the link with "also remove": the two members are gone, an owner who was promoted from them is not; the
    removed person's old link, and a new one, answer "removed".
24. `email_verification: none` is refused.
25. With Google on: the join page offers it, and a new Google account joins without any mail.

**Everywhere**: `make test` (Go, race, against Postgres), the extension's tests, the portal's typecheck and tests,
`deploy/test.sh --live`, Playwright, `scripts/e2e_identity.py`; `TestOpenAPIMatchesRoutes`; the cross-tenant suite
with `signup_link`.

## 10. Decisions for the owner

| # | Decision | Recommendation |
|---|---|---|
| D1 | May an admin turn an organisation's second-factor rule off, or owners only? | Owners only (turning it on stays open to admins). |
| D2 | An installation-wide switch that stops asking people who set a factor up themselves? | No. With operators off and no organisation requiring one, nobody is asked unless they chose to be. Such a switch would remove people's own protection for every organisation at once. |
| D3 | Keep operators' second factor `required` as the default of a new installation? | Yes. The local stack gets one line in `.env` to turn it off. |
| D4 | Link a Google sign-in to an existing account automatically when both addresses are confirmed? | No: ask for proof of the existing account (its password and factor, or a mailed link). One extra step, once per person. |
| D5 | A per-organisation setting "our members may not use social sign-in"? | Not now. Single sign-on only already does it for organisations that need it. |
| D6 | May organisations make sign-up links unless the operator forbids it (`MATURA_SELF_SIGNUP` default `on`), or only after the operator allows it (default `off`)? | Default `on`: it is off for every organisation until its owner or admin acts, and it gives a link's holder less than open registration plus `MATURA_TENANT_SIGNUP=open` already gives everyone. An operator who sells seats can set `off`, or leave `self_signup` out of a plan. |
| D7 | Build sign-up **without** confirming the address (`none`)? | Not now. It needs a realm-wide change and a containment step that must be exactly right (§4.4). Demo with Mailpit or the real mail server locally, and with Google where there is no mail server. |
| D8 | Who makes sign-up links: owners and admins, or owners only? | Owners and admins, as for invitations. |
| D9 | Should the people who joined by a link be removed automatically some days after it ends (a "demo ends" date)? | Later. Ending a link with "also remove" covers it by hand. |
| D10 | Trust GitHub's address when GitHub says it is verified (so GitHub sign-up needs no mail)? | Not now. Keycloak's provider does not read that flag; it would mean a provider of Matura's own. Google covers the no-mail case. |
| D11 | The launcher as the first section of the organisation's home (`/t/{tid}`), or a page of its own? (The redesign plan's D10.) | The first section of the home page, as the redesign plan recommends: no address or navigation changes. The API is the same either way. |
| D12 | Should operators set Google and GitHub up in the portal (client id and secret typed into a dialog), as the redesign plan sketches, instead of in maturad's settings? | Later. Settings first: the secret then lives where the installation's other secrets live, and no API accepts it. The operator's Sign-in page shows the state and the redirect address to register, read-only. If wanted later: `PUT /admin/v1/sign-in/providers/{google|github}`, the secret sealed in the database like an SSO connection's, never returned; settings win when both are given. |

## 11. Agreement with the portal redesign plan

`docs/review/2026-11-29-portal-redesign.md` §7.5 places these features' screens and leaves their behaviour to this
document. Where it asked, the answers are:

| The redesign plan asks or assumes | This plan |
|---|---|
| Is there an app icon the portal may show? | Yes, when the manifest gives one: a `data:` URI in the launcher's answer, which the portal's content security policy already allows. Otherwise the monogram. |
| Is an app the person has no role in shown as "No access"? | No. It is not in the answer. |
| An app being set up | `state: "setting-up"`, no link. |
| An app with no launch address | Returned to owners and admins only, `launchable: false`. |
| Second factor of an organisation: two states or three? | Two: required or not. The existing checkbox stays; owners only may untick it (D1). The installation cannot forbid organisations to turn it off. |
| Operators' second factor on the operator's Sign-in page | Read-only (`GET /admin/v1/stats`), an environment setting. |
| A person's own second factor on My account | State from `GET /v1/me/mfa`; managing and removing happen on Keycloak's account page (a link). The same for "Connected accounts". |
| Self sign-up as one switch with one link, owners only | A switch that makes the first link, then a list of links (label, expiry, uses), each shown in a copy field while it works. Owners and admins (D8). The role is always `member`; app roles and domains are per link. "Turning it off" ends every link. |
| Which system renders the sign-up page? | Both, in two steps: the page that names the organisation and offers the ways in is the portal's `/portal/join` (maturad serves it; no realm change); the form with address and password is Keycloak's registration page, and the confirmation mail is Keycloak's. So the "family of served pages" needs the Keycloak theme to cover registration and "confirm your address" too. |
| Google and GitHub configured on the operator's Sign-in page | Shown there, read-only, with the redirect address to register; set in maturad's settings (D12). |
| An organisation's allowed sign-in methods | Not planned (D5). |
| "The account exists with another method (offer to link)" | Keycloak's own pages ask "add to existing account?" and for proof; an unconfirmed account is refused with the message of §2.3. The theme styles those pages. |
| Whether organisations may enable self sign-up, on the operator's Sign-in page | Read-only: `MATURA_SELF_SIGNUP`, beside `MATURA_TENANT_SIGNUP`. |

The redesign plan's work packages own the look and the shared components; the packages of §8 here deliver each
screen working with the portal's existing components, in files of their own where they can.

## 12. Seen on the way, not part of this plan

- `GET /v1/apps` gives every signed-in person every registered app with its whole manifest
  (`internal/api/handlers.go:516-523`, `internal/store/apps.go:116-127`), whether or not any organisation of theirs
  uses it. With `launch` it also shows each app's address. Low; consider limiting it to operators and to the apps of
  the caller's organisations.
- The realm lets anyone register (`registrationAllowed: true`) and, by default, create an organisation. That is the
  product's choice for a self-service installation; an installation for demos to invited people may want
  `MATURA_TENANT_SIGNUP=operators`. Worth one paragraph in the operators' guide beside sign-up links.
- Keycloak's forgotten-password link does not mark the address as confirmed **[kc-source]**; the account is asked
  to confirm at the next sign-in. The messages in §2.3 are written for that.

## 13. Not verified

- Nothing was run. Everything about Keycloak's own behaviour marked **[kc-source]** was read on Keycloak's `main`
  branch by a helper, not on the 26.8.2 tag, and parts could not be read (what `AbstractIdentityProvider` does for
  the confirmed flag; how the admin API masks a provider's secret; whether creating a provider with an unknown flow
  alias is refused; whether `prompt_values_supported` follows the realm's registration switch). Each has a
  **[to confirm]** above and a test in §2.7, §4.6 or §9.
- Google's and GitHub's console steps are from knowledge of those consoles, not from a walk-through today.
- AgentCanvas's side of the launch address is in another repository and was not read.
- The working tree was being changed by other sessions while this was written (43 tracked files modified, among
  them `internal/api/server.go`, `security.go`, `sessions.go`, `internal/store/sso.go`, `internal/config/config.go`,
  `deploy/compose/compose.yaml`, `MaturaSsoAuthenticator.java`). Every file:line above is as read between commit
  `1d85206` and that work, and may be a few lines off afterwards; the names of functions and flows are the anchor.
