# Assistant recipes

How-to answers that span several pages, and the steps for diagnosing common problems. The in-product assistant
searches this file with the guides; each section names its audience in a comment, and links to the guide sections
that hold the details. Keep it short: a recipe says what to check and in which order, the guides say how.

## Someone cannot sign in
<!-- audience: admin -->

Check, in this order, and say what you checked:

1. **Are they a member, and active?** On **Members**, find them. A deactivated member keeps their role but cannot use
   the organisation until an admin chooses **Reactivate**
   ([help someone who cannot sign in](../user-guide/organisation-admins.md#how-to-help-someone-who-cannot-sign-in)).
   Someone who was never a member needs an invitation; a pending invitation shows on **Invitations**.
2. **Is the organisation suspended or pending deletion?** Members of a suspended organisation are told that it is
   suspended; only the operator resumes it. A deleted one is restored by an owner on **Settings** until its purge date.
3. **Does the security policy require a second factor?** With **Require a second factor** on, they must set one up at
   their next sign-in. A lost second factor is reset by an admin with **Reset second factors**, or they use a recovery
   code ([security rules](../user-guide/organisation-admins.md#how-to-set-security-rules)).
4. **Is single sign-on required?** With **Require single sign-on**, people with an address in a verified domain must
   sign in through the identity provider. If that is broken, owners can still sign in with a password or passkey and
   a second factor ([require single sign-on](../guide/sso.md#6-require-single-sign-on)).
5. **Does an IP allow-list leave out their network?** The allow-list covers the portal and Matura's API for everyone,
   owners too. A locked-out organisation asks the operator to **Lift IP allow-list**.
6. **Is the plan full?** Someone accepting an invitation into a full plan is told so: remove someone or ask the
   operator for a bigger plan.

Signing someone out and resetting second factors work only for accounts the organisation **governs**: it verified
their email domain, or created the account.

## Someone cannot see an app
<!-- audience: admin -->

1. On **App access**, check that the app is **enabled** for the organisation. Only owners and admins enable it, and
   the operator must have registered it first
   ([give people access to apps](../user-guide/organisation-admins.md#how-to-give-people-access-to-apps)).
2. Check their role in the app on their **Manage** sheet (**Access to apps**). Access is only through roles: nobody
   gets the app's **default role** by themselves, and only owners hold the owner role without a grant. Give a role by
   hand, or a [role collection](../user-guide/organisation-admins.md#how-to-use-role-collections), for the whole
   organisation or one workspace. The **Roles** page shows what each role allows.
3. A new grant reaches them at their next sign-in or token refresh, within about five minutes.
4. If the app's services show **requested** for long, the operator must register a database or cache server.

## Someone in the organisation's portal cannot see an app
<!-- audience: admin -->

A member's portal (`/portal/o/<address name>`) shows a tile only for an enabled app in which they hold a role, that
can be opened. Check, in this order:

1. **Do they see No apps yet?** They hold no role in any app. Since access became only through roles, a person who
   joins gets only what their invitation, sign-up link, directory groups and the collections given to everyone who
   joins name ([what members see](../user-guide/organisation-admins.md#how-to-see-what-members-see-on-the-home-page)).
2. **Is the app enabled?** On **App access**, the app must be **enabled** for the organisation.
3. **Do they hold a role in it?** Their **Manage** sheet lists each role with where it comes from. If none, give one:
   **Give access to an app** in the assistant's **Do** cards, **Grant role** on **App access**, or a collection with
   **Give a role collection** ([role collections](../user-guide/organisation-admins.md#how-to-use-role-collections)).
4. **Was a role taken away?** A role a collection gave goes when the role leaves the collection or the person leaves
   it; a role a directory group gave goes when they leave the group.
5. **Can the app be opened?** An app whose storage is **being set up**, or whose manifest has no launch address, has no
   working tile in the members' portal. Owners and admins see it greyed out on the Overview.
6. **Was it an admin after the upgrade?** Admins no longer hold apps' owner roles implicitly; the upgrade gave them as
   grants, which someone may have revoked on **Review access**
   ([review after the upgrade](../user-guide/organisation-admins.md#how-to-review-access-after-the-upgrade)).
7. **Does the organisation use a portal of its own?** Then members see that portal; it reads the same list
   ([own portal](../guide/portals.md#use-a-portal-of-your-own)).

The change reaches them at their next sign-in or token refresh; the portal shows it when reloaded.

## Giving someone a role collection
<!-- audience: admin -->

1. Make sure the collection exists and holds the right roles: **Role collections**, then the collection's **Roles**
   tab ([role collections](../user-guide/organisation-admins.md#how-to-use-role-collections)).
2. In the assistant, the **Do** card **Give a role collection**, or ask ("give Mia the Analyst collection"): the form
   asks for **Role collection** and **Member**, chosen from lists. Nothing changes yet.
3. **Continue** shows the card, "Give the role collection … to …". **Give collection** gives it; **Edit** goes back;
   **Cancel** drops it.
4. The person gets every role of the collection at their next sign-in. To give it to a whole team, give it to their
   directory group on the collection's **Directory groups** tab, or turn on **Give to everyone who joins**.
5. To take it away, remove the person on the collection's **People** tab, or the chip on their **Manage** sheet. A role
   the collection gave cannot be revoked by hand on **App access**.

## Setting up access for a new team
<!-- audience: admin -->

1. Create a role collection named after the job (for example "Analyst") with a role in each app the team needs.
2. Invite each person with the assistant's **Invite someone** form: email, organisation role, then the collection
   under **Role collections**. With no collection and no app role, the form says they join with no access to any app.
3. Or, for a demo, **Set up self sign-up**: a sign-up link that names the collection. A collection with full access
   to an app cannot be given by a link.
4. If your people arrive through single sign-on or directory sync, give the collection to their directory group, or
   mark it **Give to everyone who joins**.

## Inviting someone with the right access
<!-- audience: admin -->

1. Ask for the email, the organisation role (owner, admin or member; only owners invite owners) and what they need in
   the apps: role collections, or a role per enabled app. Nothing is given by default: with neither, they join with no
   access to any app. Owners need nothing.
2. Invite them on **Invitations** ([how to invite people](../user-guide/organisation-admins.md#how-to-invite-people)),
   or with the assistant's **Invite someone** form; the invitation is sent only when you press **Send invitation** on
   the card. The link is shown once; pass it on yourself if no email arrives.
3. If the invitation is refused because of the domain, check **Email domains that may be invited** on **Settings**.
4. **Resend** makes a new link and the old one stops working; **Revoke** withdraws it.

## Offboarding someone
<!-- audience: admin -->

1. **Remove** them on **Members**, or **Deactivate** them to keep their roles for later. They lose access at their
   next sign-in or within a few minutes ([change roles, or remove someone](../user-guide/organisation-admins.md#how-to-change-roles-or-remove-someone)).
2. To end their access at once, also **Sign out everywhere** (only for accounts the organisation governs).
3. If the directory provisions people over SCIM, remove them in the identity provider instead: SCIM deprovisions them
   ([what happens to people](../guide/scim.md#6-what-happens-to-people)).
4. Keep at least two owners; the last owner cannot be removed or lowered.

## Making the organisation more secure
<!-- audience: admin -->

1. Turn on **Require a second factor** on **Settings**, and set the longest sign-in and idle time.
2. Limit invitations to your own email domains.
3. Verify your domain and connect your identity provider; then owners may **Require single sign-on**
   ([set up single sign-on](../user-guide/organisation-admins.md#how-to-set-up-single-sign-on)).
4. Stream the audit log to your own log system, and verify the chain now and then
   ([read and export the audit log](../user-guide/organisation-admins.md#how-to-read-and-export-the-audit-log)).
5. Run an access review through the API ([review who has access](../user-guide/organisation-admins.md#how-to-review-who-has-access)).
6. Take care with the IP allow-list: it locks out everyone, owners too, from addresses outside it.

## An operator asks for support access
<!-- audience: admin -->

Owners get an email and see a banner; they **Approve** or **Deny** on **Settings**. Approved access is read-only,
ends by itself and can be revoked at once. The rule for whether operators need approval is on **Settings** too
([answer a support request](../user-guide/organisation-admins.md#how-to-answer-a-support-request)).

## Setting up a new customer
<!-- audience: operator -->

1. Make sure the plan exists ([create a plan](../user-guide/operators.md#how-to-create-a-plan)).
2. Create the organisation with its owner's email; the owner gets an invitation and has the organisation once they accept
   it ([create an organisation for a customer](../user-guide/operators.md#how-to-create-an-organisation-for-a-customer)).
3. Until then the organisation shows **waiting for its owner**, with **Resend** and **Change address**.
4. Operators do not become members, and read nothing of the organisation's own business without support access.

## An app's storage stays requested or failed
<!-- audience: operator -->

1. On **Installation › Services**, check that a server or instance of the right kind is registered and active, and
   **Test** it ([register a database or cache server](../user-guide/operators.md#how-to-register-a-database-or-cache-server)).
2. A dedicated binding waits until an operator assigns an instance on the organisation's page.
3. `503 tenant-not-ready` in the app means its migration has not run for that organisation yet.

## Checking that the installation is healthy
<!-- audience: operator -->

Run the readiness report and the trust page checks ([running a check](../guide/readiness.md#running-a-check)), read
the alerts runbooks for anything firing ([monitoring and alert runbooks](../guide/alerts.md#metrics)), and see
[how to check the installation is healthy](../user-guide/operators.md#how-to-check-the-installation-is-healthy).

## Connecting an app to Matura
<!-- audience: developer -->

1. Register the app from its manifest ([register your app](../user-guide/developers.md#how-to-register-your-app)).
2. Get the app's secret ([get your app's secret](../user-guide/developers.md#how-to-get-your-apps-secret)).
3. Check tokens in the app and use the organisation and permissions they carry
   ([how sign-in and permissions work](../user-guide/developers.md#how-sign-in-and-permissions-work)).
4. Give each organisation its own data ([PostgreSQL](../user-guide/developers.md#how-to-give-each-organisation-its-own-data-in-postgresql)).
5. Prove it with the conformance kit ([what it checks](../guide/conformance.md#what-it-checks)).
