# Common problems

## Starting and signing in

| Problem | Cause and fix |
|---|---|
| The portal asks for a **User id** | Matura is in developer mode. Add the line `MATURA_COMPOSE_AUTH=oidc` to `deploy/compose/.env`, or change the `MATURA_COMPOSE_AUTH` line that is there, keeping the other lines ([step 2](getting-started.md#how-to-start-matura)); then `docker compose -f deploy/compose/compose.yaml up -d`. |
| `service "sign-in-mode-check" didn't complete successfully` | The stack used real sign-in and this start did not say which mode. Read `docker compose -f deploy/compose/compose.yaml logs sign-in-mode-check`, then [choose the mode](getting-started.md#how-to-start-matura). |
| `port is already allocated` | Another program uses a port. [Set other ports](getting-started.md#how-to-stop-restart-or-delete-it). |
| The page does not load just after starting | The sign-in server takes longer than Matura. Wait a minute and reload. See the logs with `docker compose -f deploy/compose/compose.yaml logs keycloak maturad`. |
| **Invalid parameter: redirect_uri** | The app's address is not in its manifest. Add it to `auth.redirect_uris` and apply again. For the portal after changing its address, update the `matura-console` client in Keycloak. |
| **Something went wrong** on an invitation | Open the email link again. In developer mode an older version always showed this: update, or switch to [real sign-in](getting-started.md#how-to-start-matura) (delete the data first with `down -v`). |
| **Not accepted: ...** on an invitation in developer mode | The invited address already belongs to another test user: type that user's **User id**. |
| No emails arrive | Test machine: emails go to http://localhost:6003 unless you [set up real email](getting-started.md#send-real-email). Production: check the mail settings, for both Matura and the sign-in server ([outgoing email](../guide/kubernetes.md#outgoing-email)). You can pass the invitation link shown in the portal by hand. |
| The email link says it expired | Verification and password links last 5 minutes. Ask for a new one. |
| **Invalid authenticator code** | A code works once. Wait for the next one. Check the clock. |
| **This sign-in needs a second factor, and ...** | The sign-in server cannot set one up or ask for it. Its administrator [fixes it](operators.md#how-to-become-an-operator). |
| Lost second factor | Use a recovery code. Otherwise ask an admin or operator to [reset it](organisation-admins.md#how-to-help-someone-who-cannot-sign-in). |
| It asked me to set up an authenticator again after I removed mine | An organisation of yours requires a second factor (**My account** says which), or you are an operator and the installation requires one ([turning it off](operators.md#how-to-stop-asking-for-a-second-factor)). Before this version, left-over recovery codes did it too: update. |
| **Invalid parameter: redirect_uri** when signing in on the agent consent page | The sign-in server was set up by an earlier version, without that page's address. Run [the realm update](operators.md#how-to-bring-the-sign-in-server-up-to-date); a test machine does it at every `up`. |
| No **Continue with Google** or **GitHub** button | Check both settings of the pair are set, and restart. `GET /admin/v1/stats` shows `social`: `realm-outdated` means [the realm update](operators.md#how-to-bring-the-sign-in-server-up-to-date) is missing; `error` means read maturad's log. The button appears a minute or two after the start. |
| Google says **Error 400: redirect_uri_mismatch** | The client's **Authorised redirect URIs** must hold exactly `<sign-in server>/realms/matura/broker/google/endpoint`: on a test machine `http://localhost:6002/…`, with `localhost`, not `127.0.0.1`, and no slash at the end. |
| GitHub says the redirect URI is not associated with the app | The OAuth App's **Authorization callback URL** must be `<sign-in server>/realms/matura/broker/github/endpoint`. An app has one: make another for a second address. |
| **Your GitHub account shows no email address** | GitHub gave Matura no address. Add an email address to the GitHub account (making it public works too), or sign in another way. |
| A new GitHub account waits for an email | GitHub addresses are confirmed by email. On a test machine it is at http://localhost:6003; elsewhere the sign-in server needs [working mail](../guide/kubernetes.md#outgoing-email). |
| Google refuses with **Access blocked** or "has not completed the Google verification process" | The Google app is in **Testing**: add the address under **Test users**, or publish the app. |

## Portal

| Problem | Cause and fix |
|---|---|
| **This email address already belongs to another account** after signing in | The person's sign-in account was deleted and made again, or this test machine still holds old data. [Delete the old account](operators.md#how-to-free-an-email-address). On a test machine you can instead delete all data with `down -v`. |
| Registering an app says its client is left as it is | The sign-in server already has a client of that name that Matura did not make. Delete it there (realm `matura`, **Clients**) if nothing else uses it, then **Update from manifest** again. |
| A menu item is missing | Your role does not allow it. Ask an owner. |
| **Second factor needed** | Operator pages need it. Click **Continue with your second factor**. |
| **Operator** pages say not found | Your account does not have the `matura-operator` role. Sign out and in after getting it. |
| "Too many requests" | Wait the time shown, then try again. |
| **Your organisation does not govern this account** when you sign someone out or reset their second factor | Your organisation did not create the account, and has not verified the domain of its verified email address. [Verify your domain](../guide/sso.md), or ask the operator. This cannot be done in a personal workspace. |
| An admin cannot remove a domain, change the IP allow-list or resend an owner's invitation | Only owners can. Ask one. |
| An operator's support access stopped | An owner ended it or changed the rule. Ask again if still needed. |
| Locked out by the IP allow-list | The operator opens the organisation and clicks **Lift IP allow-list**. |
| Finding the pages a `matura check` fix names | **Security policy** is on the organisation's **Settings** page; **Streaming destinations** is a tab of its **Audit log** page. An older `matura check` called them **Security** and **Audit**. |
| An app's storage shows **failed** | See [database and cache servers](operators.md#how-to-register-a-database-or-cache-server). |
| An app is missing from **Your apps** | You hold no role in it, or it is not enabled. Ask an admin ([what decides it](organisation-admins.md#how-to-see-what-members-see-on-the-home-page)). |
| **No apps yet** in the organisation's portal after joining | Nothing is given by default: your invitation, sign-up link or directory group named no role. An admin gives you one, or a [role collection](organisation-admins.md#how-to-use-role-collections). |
| An admin lost an app's admin role | Since access became only through roles, only owners hold an app's owner role without a grant. The upgrade gave admins theirs as grants; one revoked since must be given again ([review after the upgrade](organisation-admins.md#how-to-review-access-after-the-upgrade)). |
| Revoking a role says **the role collection … gives this role** | A collection gave it. Take the role out of the collection, or the collection from the person ([role collections](organisation-admins.md#how-to-use-role-collections)). |
| **How access to apps works has changed** on the Overview | Roles the earlier rules gave are waiting for a decision. [Review them](organisation-admins.md#how-to-review-access-after-the-upgrade). |
| **Disconnect** is greyed out under **Sign-in methods** | It is your only way to sign in. Set a password first ([how](members.md#how-to-connect-google-or-github-to-your-account)). |
| No **Sign-in methods** on **My account** | The installation runs in developer mode, or maturad cannot reach the sign-in server's administration. |
| A member opening the portal is sent to another website | The organisation uses a portal of its own and sends members there ([your own portal](../guide/portals.md#use-a-portal-of-your-own)). |
| **This app has no launch address** | The app's manifest has no `launch.url` ([developers](developers.md#how-to-put-your-app-on-the-organisations-home-page)). |
| No **Assistant** button | The operator has not turned it on, or your organisation has it off (**Settings** → **Assistant**). |
| The assistant says it is unavailable | The model server failed. The operator runs **Test connection** ([what the results mean](../guide/assistant.md#when-the-connection-test-fails)). |

## Apps (for developers)

| Message | Meaning and fix |
|---|---|
| `not_a_member` | The person is not in that organisation. |
| `app_not_enabled` | An admin must enable the app under **App access**. |
| `mfa_required` | The organisation requires a second factor. Send the person to sign in with `acr_values=2`. |
| `session_expired` | Sign in again. |
| `410` `cursor-expired` from the change feed | The app has not read the feed for about 30 days. Take a snapshot and continue from its cursor; the SDKs do this themselves. |
| `tenant_suspended`, `tenant_pending_deletion` | Let the person choose another organisation. |
| `401` | Token missing, expired or for another app. Check the issuer and client id. |
| `403` "you need the permission ..." | The person's role does not include it. |
| `503` `tenant-not-ready` | The organisation's database is not ready. Run your migration, and check a server is [registered](operators.md#how-to-register-a-database-or-cache-server). |
| Cannot reach host `postgres` or `valkey` | On a test machine your app must run on Matura's Docker network. See [developers](developers.md#how-to-prepare-your-test-machine). |

## Production

| Problem | Cause and fix |
|---|---|
| maturad refuses to start | Read the last log line. Outside development it needs https public addresses, a key-encryption key, and a database user that cannot bypass row-level security. |
| `helm install` fails at the migration | `kubectl logs job/matura-migrate --all-containers`. |
| `helm upgrade` fails at `matura-realm-update` | Matura runs; only the realm was not updated. `kubectl logs job/matura-realm-update --all-containers`, then [what to set](../guide/kubernetes.md#updating-an-existing-realm). |
| Sessions, second-factor reset or creating an agent fails | maturad cannot reach Keycloak's administration address. With the chart's Keycloak it is set for you; check your network rules. With your own, set `keycloak.adminURL`. |
| Sign-ins fail during or after an upgrade; your own Keycloak gets 404 from Matura | The internal API moved to port 6007. See [upgrade](production.md#how-to-upgrade). |
| Keycloak pods stay in `Init` | They wait until maturad answers on port 6007. Check `kubectl logs deploy/matura`. |
| Anyone with a database login can run `matura_audit_purge` after a restore | Run `maturad migrate` (an upgrade or restart that migrates does too): it takes the right back. See [restore](production.md#how-to-restore). |
| `403 operator-second-factor-required` from a script | The token must show a second factor; or give the script an operator token. See [Scripts and CI](../guide/kubernetes.md#scripts-and-ci). |
| `403 operator-service-account` | Scripts must use an operator token or a person-like account, not a client's service account. |
| `403 operator-token-scope` | The operator token lacks the scope the problem names (`scope`), or no token may call that address (`scope` is null). Make a token with that scope; see [Scripts and CI](../guide/kubernetes.md#scripts-and-ci). |
| `401` with a `mop_` token | The operator token is wrong, expired (90 days at most) or revoked. Make a new one. |
