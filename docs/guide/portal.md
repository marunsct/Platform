# Customer portal

The customer portal is where an organisation's owners and admins manage their people and access without calling the
API: members, invitations, app access and role grants, role collections, workspaces, each app's roles, and My account.
maturad serves it at **`/portal/`**; there is nothing else to deploy. Technical details:
[spec §5.2](../spec/02-technical-specification.md). The same bundle serves each organisation's portal for its members,
`/portal/o/<address name>` ([organisation portals](portals.md)).

## Using it

**Where people land.** After sign-in, a person with several organisations chooses one once per sign-in session;
later visits open the one used last. In it, owners and admins land on the **Overview**, and members on the
organisation's portal of apps (`/portal/o/<address name>`): the organisation's logo, colour and welcome line, a tile
per app they hold a role in, **No apps yet** when they hold none, and no admin navigation
([organisation portals](portals.md#maturas-portal-for-an-organisation)). If the organisation has a portal of its own
and its owner turned on **Send members to this portal**, members are sent to that address instead. From the
members' portal, **Organisation details** in the person menu opens the organisation's pages a member may read
(Overview, Members, App access, Roles, Workspaces); owners and admins see **Manage organisation** there, and on the
Overview and in the organisation switcher **Open the portal**.

| Page | What you can do | Who |
|---|---|---|
| Overview (the organisation's home) | **Your apps** first: a tile per enabled app the person holds a role in, which opens it in this organisation (owners and admins also see apps without a launch address, greyed out); then organisation name, plan, status; counts of members, pending invitations (owners and admins), apps and workspaces; rename; **Open the portal**; **Needs attention**, including **How access to apps works has changed** until the [review](../user-guide/organisation-admins.md#how-to-review-access-after-the-upgrade) is done | everyone sees it; owners and admins rename and see the notices |
| Members | search and filter by role, status and "joined by sign-up link"; **App access** per member (the number of apps, or **none**); change a member's organisation role (owner, admin, member); remove a member; leave; **Manage** opens the member's sheet (below) | everyone sees it; owners and admins change roles and manage members; only owners make, change or remove owners, deactivated ones included; the last owner cannot be demoted, deactivated or leave |
| Invitations | invite one person, or up to 500 at once, by email with an organisation role, role collections and a role per enabled app (a warning when the person would get no access to any app); resend; revoke; state badges (pending, accepted, revoked, expired). Open invitations follow a role that is renamed. **Self sign-up**: sign-up links, which also name collections ([how](../user-guide/organisation-admins.md#how-to-let-people-sign-up-with-a-link)) | owners and admins |
| App access | enable or disable apps; grant a member an app role for the whole organisation or one workspace (the app's suggested role is chosen first); revoke (refused for a role a collection gives); for each enabled app, its services (database, cache, queue) with their state, mode and where they are, Matura's latest count of the organisation's rows in the app's own database where it makes one, and what the app holds and who deletes it (the lines of the app's data map). `?review=defaults` is **Review access** after the change to access only through roles | everyone sees it; owners and admins change it, review access and see the services |
| Role collections | bundles of roles of several apps, each role for the whole organisation or one workspace; give them to people, directory groups or everyone who joins; see where they are used ([how](../user-guide/organisation-admins.md#how-to-use-role-collections)) | owners and admins |
| Workspaces | list, create, rename | everyone sees them; owners and admins change them |
| Roles | each app's roles, the permissions they grant, which is the default (the suggested one) and which owners hold (**owners**) (read-only: roles apply in every organisation, and operators change them in the operator area) | everyone |
| Agents | create service accounts and AI agents (client secret shown once); rotate the secret (asks first); deactivate (kill switch) or reactivate; delete | owners and admins |
| Single sign-on | verify email domains (TXT record shown to copy; check now, which says when the record is not found yet and shows why); only owners remove a verified one; connect an OIDC or SAML identity provider and copy the redirect URI, entity ID and metadata for its administrator; **Edit** it in place; **Create accounts at first sign-in**; name the claim with [people's groups](sso.md#7a-roles-from-groups-at-sign-in) and see which arrived; disconnect | owners and admins manage domains; only owners connect and disconnect (admins see the connection) |
| Directory sync | SCIM base URL and tokens (created, shown once, revoked); map identity-provider groups to app roles (removing a mapping asks first) | owners manage tokens; owners and admins manage mappings |
| Audit log | filter by actor, action and dates; open an event for its details and hashes (its action is a button, so the keyboard works); verify the hash chain; **Export** the chosen dates; **Streaming destinations** (below) | owners and admins |
| Settings › Portal | the organisation's portal: its address to copy; branding (logo, accent colour, welcome line, support link) with a preview; **Members use** Matura's portal or **Our own portal**, which connects one ([organisation portals](portals.md#use-a-portal-of-your-own)) | owners and admins change the branding; only owners connect, change or disconnect the organisation's own portal and choose where members land |
| Settings | security policy: require a second factor, longest sign-in and idle time, email domains that may be invited, IP allow-list (owners only; a list that leaves out your own address is refused); **Require single sign-on** (owners only; needs a connected identity provider); plan and usage against its limits, and the use of earlier months (read-only); owners delete the organisation (typing its name); support access: choose whether operators need an owner's approval (default), may start without it, or are refused; see every request with who answered and how often it was used; approve, deny, revoke; **Assistant**: whether the organisation uses the [in-product assistant](assistant.md), what is sent to its model, and this month's use | owners and admins change the security policy (only owners turn the second-factor rule off); owners require single sign-on, delete the organisation, change and answer support access, and turn the assistant on or off; admins see those |
| My account | your profile as Matura knows it, a link to edit it at the identity provider, your organisations, **Download my data** and **Delete my account**; **Sign-in methods**: password, Google and GitHub with **Connect** and **Disconnect**, an organisation's single sign-on, passkeys ([how](../user-guide/members.md#how-to-connect-google-or-github-to-your-account); only with real sign-in); **Second factor: on / off** with a link to manage or remove it; **Appearance**: theme, single-key shortcuts, collapsed sidebar. Inside an organisation's portal it is `/portal/o/<address name>/account` | everyone |

**Finding your way.** The sidebar groups an organisation's pages: **Overview**; **People** (Members, Invitations);
**Access** (App access, Roles, Role collections, Workspaces, Agents); **Security** (Single sign-on, Directory sync, Audit log);
**Settings**. Pages for owners and admins are left out for others. **My account** is at the foot, above the user menu
(theme, keyboard shortcuts, sign out). On a wide screen the sidebar folds to icons; on a phone it is a menu. The top
bar holds the breadcrumbs (organisation or Installation › page › record), **Search or jump to**, the **Apps** menu (the
same apps as **Your apps**, from any page) and, where the organisation uses it, **Assistant**.

**Command palette.** `Ctrl K` (`⌘K` on a Mac), or `/` outside a field, opens it: go to any page of the current
organisation or of Installation, run the actions the page offers (**Invite people**, **New workspace**, **Register
app** and so on), open an app, find a member by name or email (two letters or more), switch organisation, and, for
operators, find a tenant or a user. With the assistant on, its last line asks the assistant what you typed.

**Keyboard shortcuts.** `?` lists them. `g` then `o` (Overview), `m` (Members), `i` (Invitations), `a` (App access),
`r` (Roles), `c` (Role collections), `w` (Workspaces) or `s` (Settings) goes to that page; `Ctrl J` (`⌘J`) opens the assistant. Shortcuts
without `Ctrl` or `⌘` do nothing while a field, list, menu or dialog has the focus, and can be turned off in the user
menu or under **Appearance** (WCAG 2.1.4); the choice is kept in the browser.

The organisation switcher at the top of the sidebar lists your own organisations (operators too), marks suspended
and deleted ones, and keeps you on the same page when you switch. With more than seven, type part of a name or
address name; arrow keys and Enter choose, Escape closes. At its bottom, **All organisations** opens the full list
and **Create organisation** makes another one that you own; a person
with no organisation is offered the same. **Create organisation** shows only while you may create organisations
(`MATURA_TENANT_SIGNUP`, below; people who joined only by sign-up links may not, unless
`MATURA_SIGNUP_MEMBERS_CREATE_TENANTS=on`).

**Several organisations.** After you sign in, the portal's home shows **Organisations**: all of yours, with your role
and any that are suspended or pending deletion marked so (operators see **Installation** first). Later visits open the
one you used last, never a suspended or deleted one by itself. A link into an organisation, by its id or its address
name (`/portal/t/acme/members`), opens it directly. A link into an organisation you are not a member of says which
account you are signed in with and offers another organisation or another account.

**Managing a member.** **Manage** (in the row's actions) opens a sheet at the side, **Manage** followed by their
name, and the address keeps it (`?member=<id>`), so it can be linked and survives a reload; the command palette opens
the same sheet for a member found by name, read-only for those who may not manage them. **Deactivate** keeps them a
member, with their role and app roles, but ends their access to this organisation at once and refuses them new tokens
for it until you **Reactivate** them. Their **Sessions**, **Sign out everywhere** and **Reset second factors** concern
their whole account, so they are offered only for accounts your organisation governs (it verified their email domain,
or created the account); otherwise the sheet shows the server's reason. Signing out ends every session of theirs.
**Access to apps** in the sheet lists the role collections they hold (**Add a collection**, or remove one; one held
through a directory group is changed there), then per app each role in effect with where it comes from (**by hand**,
**collection (…)**, **directory (…)**, **owner**), **Remove** for roles given by hand, and **Give a role**; **No
access to any app** when they have none.

**Exporting and streaming the audit log.** **Export** downloads the events of the dates chosen under **From** and
**To** (all of them without dates), oldest first, one JSON object per line with its hashes; the actor and action
filters narrow the list on screen only. A download that fails is reported and no file is saved. Under **Streaming
destinations**, **Add destination** takes an HTTPS address (optionally sending the events recorded so far) and shows
the signing secret once. Each destination shows whether it is delivering, how much it received, or the last error
(`unreachable`, or what the receiver answered); there is no separate test button, since adding one records an event
that is delivered at once. **Pause** and **Resume** stop and restart delivery without losing events; **Retry now** tries a failing one at once;
**Delete** removes it.

**Deleting an organisation.** An owner deletes it on Settings. It is then pending deletion: every one of its pages
says so, with the date after which its data is deleted for good, and until then an owner restores it from there.

**When an operator asks for support access**, every active owner gets an email with the operator's address, the
reason, the duration and a link to Settings, and owners and admins see a banner on every page of the organisation
until the request is answered or lapses (24 hours); owners **Approve** or **Deny** it there. Approved access is
read-only, ends by itself, and can be revoked at once. Choosing **Off** under support access also ends what is running
and waiting, and choosing approval ends what started without it. The email needs an SMTP relay (below). Owners of a suspended
organisation, or one pending deletion, cannot use it and so cannot answer; the email says so.

Pages marked "owners and admins" are left out of other people's sidebar; opening one by its address says that admin
access is needed.

People join through invitations, including those who already have an account. Adding an account directly or with a
temporary password is an API call limited to operators and the organisation's verified domains; the portal does not
offer it, and where the server refuses something on those grounds it shows the server's reason and points to a normal
invitation.

Once someone accepts, the page offers **Open** with the organisation's name, which takes them into it in the portal;
their next sign-in to an app starts with it preselected.

When an invitation is sent the portal also shows its link once, so you can pass it on yourself if this server has
no SMTP relay (`MATURA_SMTP_ADDR`). Dialogs that show something only once (this link, an agent secret, a SCIM token)
do not close on a click outside them. If the server says such a request already ran and its secret cannot be shown
again, check the list and rotate, create or resend to get a new one.

## The operator area

Installation operators (the Keycloak realm role `matura-operator`) have a second area at **`/portal/operator`**, the
first entry, **Installation**, of the organisation switcher. The sidebar takes another colour there, with the caption
**Installation: operator pages, across every organisation**: what you do there is about the whole installation. Its
groups are **Dashboard**; **Customers** (Organisations, Users, Deletions); **Platform** (Apps, Plans, Services, Assistant); **Audit
log**. Anyone else who opens the address is told the page does not exist
(the server refuses `/admin/v1` to them in any case). The shipped realm asks operators for a
[second factor](kubernetes.md#a-second-factor-for-operators) at sign-in. An operator whose sign-in shows none (it went
through an organisation's identity provider, or the role was given afterwards) uses the portal as anyone else; the
operator area, and any page that needs operator access, shows **Second factor needed** with **Continue with your second
factor**, which signs in again asking for it and returns to the same page.

| Page | What you can do |
|---|---|
| Dashboard | how many organisations and users there are, by status, and each app with the number of organisations using it; until there is an app and an organisation, **Getting started** with what is left to do; a warning while operators sign in without a second factor (`MATURA_OPERATOR_SECOND_FACTOR=off`) |
| Organisations | every organisation by address name, with status, plan, members and creation date; search by name or address name; filter by status (deleted ones show only when you ask for them); **Load more** after the first 100; a name opens the organisation's record; **New organisation** (below) |
| Users | every account, searched by name or email, **Load more** after 50; a user's page shows the profile and the organisations they belong to; **Deactivate** and **Reactivate**, **Revoke tokens**, **Delete** (below) |
| Apps | every registered app with the number of organisations using it; **Register app** from a manifest; an app's page shows its record (with its **Integration** profile and webhook address), **Update from manifest**, the organisations using it, **Separation between organisations** (the app's [isolation level](isolation-levels.md) with its dated evidence), **Data map and database login** (approve the map, register, test, replace or remove the read-only login, print its grants, ask for an isolation check), **Runs**, its roles (**New role**, **Edit**, **Delete**, which apply in every organisation using it), its secrets and its webhooks (below) |
| Audit log | the installation's own chain, filtered by action, actor and dates, with **Verify chain** (below) |
| Plans | each plan with its member, workspace, agent and daily invitation limits, apps and data placement; **New plan**; **Edit** the name, those limits and the apps |
| Services | the Postgres servers and Valkey instances registered for apps' bindings: **Register instance**, **Test**, **Drain** or **Activate**, **Remove** (refused while bindings use it) |
| Operator tokens | what scripts and CI jobs sign in with: scopes, end, last use; **New token** (shown once), **Revoke** ([user guide](../user-guide/operators.md#how-to-make-a-token-for-a-script)) |
| Assistant | the [in-product assistant](assistant.md)'s model: provider (Anthropic, OpenAI, Local model), address, model, API key (never shown again), the sentence people see, level, effort, organisations' default; **Test connection**, **Save**, **Turn on** / **Turn off**; today's use |
| an organisation | its record, with the reason while it is suspended or pending deletion; usage against its limits, with **Change plan** (the plan, and limits of the organisation's own on top of it); each app's bindings, one per service, with their state, mode, place, failure and drift, and **Assign instance** for a dedicated one that waits; **Lift IP allow-list** for an organisation that locked itself out (the rest of its security policy stays); rename; suspend (a reason is required) and resume; delete and restore (below); support access (below) |

**Plans and limits.** A limit may be set below what an organisation already uses: nothing is removed, and the next addition
is refused (someone accepting an invitation is told that the plan is full). Saving changes only the fields you changed:
where a plan keeps data, its dedicated-server flag, features, meters, Postgres limits and any other keys are set
through the API (`PUT /admin/v1/plans/{id}`) and are kept.

**Registering and updating an app.** Paste the app's manifest as JSON and choose **Preview changes**: Matura checks
it and lists each setting that would be added, changed or removed (before and after), and what happens to the roles;
a role edited in Matura is marked as kept. Nothing is stored until **Register** or **Apply changes**, which applies
exactly the text previewed (editing it asks for a new preview). The same manifest again reports **No changes**, and a
manifest Matura refuses shows why. Scripts and pipelines use
[`matura app apply`](designing-apps-for-matura.md#registering-the-app). The preview also says what happens to the
app's **sign-in client** in Keycloak, which applying creates and updates
([the app's sign-in client](designing-apps-for-matura.md#registering-the-app)); a client made by hand is left alone.
A confidential client's secret is shown **once**, after the apply that creates it. If Keycloak could not be reached,
the dialog says so: apply the same manifest again.

**Secrets and webhooks.** **New secret** gives the app's backend a secret for its change feed and database
credentials, and **Add webhook** an HTTPS address that receives its events, with a signing key. Each is shown **once**:
copy it before you close the dialog. **Revoke** stops a secret at once. A webhook shows its state, how many events were
delivered and dropped, and the last error; **Test** sends a `matura.ping` and shows what the address answered;
**Disable** and **Enable** pause and resume it; a **failed** one can be **Resumed** where it stopped, or **Restarted**,
which skips for good what it missed (the app then needs a snapshot); **Rotate secret** gives it a new signing key, shown
once, with the old one signing for a day more; **Delete** removes it. A manifest that names `events.webhook_url` makes
the webhook when you apply it: the preview says so, and after **Apply changes** a dialog shows the signing key once
(it also shows a new client secret first, when the apply makes one). Applying again changes nothing; a new address
changes the same webhook; taking the address out leaves the webhook, and the preview says so.

**Users.** **Deactivate** refuses the account in every organisation: its tokens stop at once and it gets no new ones
until you **Reactivate** it; memberships and roles stay. **Revoke tokens** stops the access tokens issued so far
but leaves the sign-in sessions, so new ones can be got. **Delete** erases the account for good (the email address
typed out): memberships and app roles end, apps are told, name and email are erased, and the sign-in account is
deleted where Matura manages Keycloak; it is refused for the only owner of an organisation, which the dialog names.
Your own account is for another operator to deactivate or delete; service accounts and agents are managed by their
organisation, so here you can only revoke their tokens.

**The installation's audit log** holds what belongs to no organisation (apps, plans, database servers, users,
refused operator calls) and, as actions starting `operator.`, a copy of what operators did to tenants: creating,
renaming, suspending, resuming, deleting and restoring them, plan changes, owner invitations, support access asked
for and ended, and changes to a security policy. The copy says what the operator set, not what the organisation
keeps. Each organisation's own log stays its own. Actions from before this was added are in the tenants' logs only.

**An organisation for a customer.** **New organisation** asks for the name, the address name (suggested from the name; it cannot
be changed later), kind, plan and the owner's email. It is created with no member, and you do not become one:
the owner gets an invitation by email and has the organisation once they accept it, signed in with that address. Until
then it shows **waiting for its owner**, with **Resend** and **Change address** (each makes a new link, shown
once so you can pass it on if this server has no SMTP relay; earlier links stop working). Once it has an owner,
operators invite nobody into it.

**Deleting an organisation.** **Delete** asks for the days until the purge (0 to 365; empty is the installation's grace
period, `MATURA_TENANT_DELETE_GRACE`), an optional reason, and its address name typed out. Members lose
access at once; the record shows the purge date, and **Restore** calls the deletion off until then, returning the
organisation to the status it had before (a suspended one stays suspended, with its reason). After the purge date its data
is deleted in every app and cannot be restored.

**Support access.** The organisation's page says where yours stands: none, pending, active until a time, denied, expired,
revoked, ended, or off. **Request support access** asks with a reason and a duration of up to 8 hours; an owner of
the organisation approves or denies it (or it starts at once, if the organisation allows that; if it turned support
access off, the request is refused and the dialog says so). A pending request can be withdrawn. While access is
active, **Open organisation** goes to the organisation's own pages, which are read-only, under a note that says until
when, with **End now**.

Nothing in the operator area reads what is a tenant's own business (its members, invitations, grants, workspaces or
audit log); that takes support access. A user's page names the organisations they belong to, not their roles there. Members of a suspended organisation are told that it is suspended, without the
operator's reason.

## Supported browsers

Chrome and Edge 123, Firefox 128 and Safari 17.5, or newer. The sign-in and invitation pages choose their colours with
the CSS function `light-dark()`, which older Chrome, Edge and Safari do not know, and the portal's styles need
Firefox 128.

## Languages

`MATURA_LANGUAGES=en,ja` offers English and Japanese; the first is for a browser that asks for neither. Without it there is
English only and nothing below applies. **Preview:** the Japanese texts have not been checked by a native reader yet.

- **In Japanese:** Keycloak's sign-in pages, the organisation chooser, the invitation page and, in the portal, the frame
  (navigation, menus, search), the members' portal, Overview, Organisations and My account.
- **Still in English:** the other pages of owners, admins and operators; mails; reasons the server gives for a refusal; the
  assistant and these guides.
- **Which language a person gets:** their choice on **My account** → **Appearance** → **Language** (kept in the browser),
  else the first their browser asks for. The portal passes it to the sign-in pages. An app's own sign-in follows the browser,
  or the app's `ui_locales`. A language picked on a sign-in page is Keycloak's to remember.

| Installation | Set |
|---|---|
| One server | `scripts/matura-compose init --force --languages en,ja`, then `scripts/matura-compose up` |
| Helm chart | `maturad.languages: [en, ja]` |
| Development stack | `MATURA_COMPOSE_LANGUAGES=en,ja` in `deploy/compose/.env` |
| Another way | `MATURA_LANGUAGES=en,ja` for maturad, and once `keycloak/update_realm.py --url <keycloak admin URL> --languages en,ja --apply` |

The realm update adds languages to the realm and never removes one: to go back, unset the setting and turn off
**Realm settings** → **Localization** → **Internationalization** in Keycloak.

## Running it

Nothing extra (for local development, the Compose stack publishes its ports on 127.0.0.1 only): `go build ./cmd/maturad` embeds the built portal (`internal/portal/dist` is committed). Point a
browser at `http://localhost:6001/portal/`.

Sign-in uses the realm's public client `matura-console` with authorization code and PKCE. The client's redirect
URIs must include `<public URL>/portal/*` and its post-logout redirect URIs the same; the realm in `keycloak/realm`
takes them from Keycloak's `MATURA_PUBLIC_URL` when it is first imported (the chart and Compose set it). The Compose
stack also adds the portal dev server's `http://localhost:6005/*` (`deploy/compose/dev-realm`). Settings:

| Variable | Used for |
|---|---|
| `MATURA_ISSUER` | the issuer the portal signs in with, given to the browser in `/portal/config.json`; its origin is added to the CSP `connect-src` |
| `MATURA_PORTAL_CLIENT_ID` | the public client (default `matura-console`) |
| `MATURA_TENANT_SIGNUP` | `open` (default): anyone signed in may create organisations; `operators`: only operators do, for installations where you onboard each customer (**New organisation**) |
| `MATURA_AUTH=dev` | development only: the portal asks which user id, email and name to act as (and whether as an operator) and sends `X-Matura-Dev-*` headers instead of signing in; the invitation page accepts as a test user with the invited address |

**The sign-in pages.** Matura's Keycloak image has a sign-in theme of its own, `matura` (the shipped realm uses it;
an existing realm gets it from [the realm update](kubernetes.md#updating-an-existing-realm)): Keycloak's pages with
the portal's look, with **Continue with Google** and **Continue with GitHub** above the form on sign-in and sign-up
when those are on.

**Operators.** In an organisation you are not a member of, you can rename it; its admin pages open only with support
access it approved, are read-only, and say so when that access is missing. The note above those pages shows until when
your access lasts and ends it (**End now**). Where you are a member, you act as that member.

**A sign-in the server refuses.** If the API still answers 401 right after signing in again (a wrong
`MATURA_ISSUER` or audience, a clock far off, a disabled account), the portal stops redirecting and shows the
server's reason with a **Sign out** button.

When the server limits the request rate (429), the portal says how long to wait. Pages that only read try again by
themselves when the wait is at most 30 seconds; nothing that changes data is repeated without you.

Tokens stay in memory. Reloading the page sends the browser through Keycloak again, which returns straight away
while its session lasts, so you rarely see a login form twice.

## Developing it

Source: `web/portal` (React 19, Vite, TypeScript, Tailwind CSS 4, TanStack Router and Query, Lucide icons). Use
the Node release in `.node-version`: CI compares the committed build with one made by that release.

```sh
cd web/portal
npm ci
npm run dev        # http://localhost:6005/portal/, API proxied to maturad on :6001 (MATURAD_URL to change)
npm test           # vitest: PKCE, sign-in flow, API client, and pages rendered in jsdom (src/test/harness.tsx)
npm run typecheck
npm run build      # writes ../../internal/portal/dist; commit it with your change
```

`make portal` runs `npm ci && npm run build`; `make portal-test` runs the typecheck and tests. The Go test
`TestPortalServed` (in `internal/api`) checks maturad serves the index, assets, client routes and `config.json`
with the strict CSP; it reads the committed build, so rebuild before running it after a change.

The dev server's origin `http://localhost:6005` is already a redirect URI of `matura-console`, so the full OIDC
flow works there against a local Keycloak. With a maturad in dev mode no Keycloak is needed.

### Layout

| Path | What |
|---|---|
| `src/lib/` | `pkce.ts`, `auth.ts` (OIDC and dev sign-in), `api.ts` (fetch wrapper, problem+json errors, Idempotency-Key, If-Match), `endpoints.ts` (one function per API call), `types.ts` |
| `src/ui/` | the portal's own kit: Button, IconButton, Input, Select, Field, Checkbox, Switch, RadioCards, Dialog (native `<dialog>`, also as a sheet) and ConfirmDialog, Table and DataTable, Badge, Toast, EmptyState, Menu, Popover, Tooltip, Tabs, CommandPalette, Drawer, Meter, Spinner and Skeleton |
| `src/app/` | shell (rail, top bar, organisation switcher, user menu), `nav.ts` (the groups, page names and breadcrumbs), `commands.ts` (page actions for the palette, `useCommand`), `shortcuts.ts`, the launcher (`Launcher.tsx`), sign-up links (`SignupLinks.tsx`), router, query hooks, loading/error/forbidden states, theme |
| `src/pages/` | one file per page (the join page for sign-up links is `Join.tsx`) |
| `src/assistant/` | the assistant's panel, loaded only when the organisation has it |
| `src/operator/` | the operator area: its pages and API calls, built as a chunk of their own (`pages.ts`) that only that area loads |
| `src/styles.css` | design tokens ("Ink and Paper") as CSS variables for light and dark, mapped into the Tailwind theme; the fonts (Instrument Sans and Geist Mono) ship with the build |

### Rules

- **Tokens, not colours.** Components use the token utilities (`bg-bg-elevated`, `text-fg-muted`, `border-border`,
  `bg-accent` …); new colours go into `styles.css` for both themes.
- **The CSP is strict.** No inline `<script>` or `<style>`, no `eval`, no third-party hosts. React `style` props are
  fine (they go through CSSOM), but prefer classes. Fonts and images ship with the build.
- **Every view has four states:** loading (skeleton rows), error with retry, empty with a next step, and 403 as
  "you need admin access" (`QueryView` in `src/app/states.tsx` does the first two and the last).
- **Mutations** show a toast on success and the server's problem `detail` on failure. Role changes and grant
  revokes update the screen first and roll back on error.
- **Keep the bundle small:** `make portal-size` (`scripts/portal-size.mjs`) prints each built file and fails over the
  budgets: 142 kB gzip for the entry script (raised from 135 kB, which stays the target; the reason is in the
  script), 30 kB for the largest page chunk, 25 kB for the assistant's chunk, 12 kB for the stylesheet, 110 kB for
  all fonts, 215 kB for a cold load. maturad serves the build compressed with gzip. Check before adding a dependency.

## Not built yet

From doc 05 and TS8/TS9: API keys, groups, per-workspace member lists, temporary passwords in the portal (the API has them), tenant-scoped custom roles (RL-7; operators edit an app's roles today, under Installation),
agent grants and expiry, an organisation's own webhooks, branding of the admin pages (the members' portal has its
own, under **Settings › Portal**), a domain of an organisation's own for its portal, and translations of the admin pages and of mails. Doc 18's wider gates (Storybook,
Lighthouse in CI, DTCG tokens through Style Dictionary) are still to come; its choice of Base UI, TanStack Table and
Inter was replaced by the [portal redesign](../review/2026-11-29-portal-redesign.md).
