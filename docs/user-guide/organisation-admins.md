# For owners and admins

You manage one organisation in the portal.

**Owners** can do everything. **Admins** manage people and access. **Members** can only look at a few pages.

Only owners can:

- make, change, deactivate or remove an owner, including inviting one and resending or withdrawing that invitation;
- connect or disconnect single sign-on, require it, and remove a verified email domain;
- change the IP allow-list;
- turn the **Require a second factor** rule off;
- create directory-sync tokens;
- answer support requests and change the support rule;
- turn the assistant on or off for the organisation;
- connect, change or disconnect the organisation's own portal, and choose where members land (**Members use**,
  **Send members to this portal**);
- delete the organisation.

Owners hold every enabled app's owner role without being given it. Nobody else does: admins, like members, have the
roles they are given.

- [How to invite people](#how-to-invite-people)
- [How to let people sign up with a link](#how-to-let-people-sign-up-with-a-link)
- [How to change roles, or remove someone](#how-to-change-roles-or-remove-someone)
- [How to help someone who cannot sign in](#how-to-help-someone-who-cannot-sign-in)
- [How to review who has access](#how-to-review-who-has-access)
- [How to give people access to apps](#how-to-give-people-access-to-apps)
- [How to see what an app holds and who deletes it](#how-to-see-what-an-app-holds-and-who-deletes-it)
- [How to use role collections](#how-to-use-role-collections)
- [How to review access after the upgrade](#how-to-review-access-after-the-upgrade)
- [How to see what members see on the home page](#how-to-see-what-members-see-on-the-home-page)
- [How to set up your organisation's portal](#how-to-set-up-your-organisations-portal)
- [How to create a workspace](#how-to-create-a-workspace)
- [How to set security rules](#how-to-set-security-rules)
- [How to set up single sign-on](#how-to-set-up-single-sign-on)
- [How to sync people from your directory](#how-to-sync-people-from-your-directory)
- [How to create a service account or AI agent](#how-to-create-a-service-account-or-ai-agent)
- [How to manage API keys](#how-to-manage-api-keys)
- [How to read and export the audit log](#how-to-read-and-export-the-audit-log)
- [How to download an app's data](#how-to-download-an-apps-data)
- [How to answer a support request](#how-to-answer-a-support-request)
- [How to turn the assistant on or off](#how-to-turn-the-assistant-on-or-off)
- [How to delete or restore your organisation](#how-to-delete-or-restore-your-organisation)
- [Exports, audit retention and key renewal through the API](api-tasks.md)

## How to invite people

1. Open **Invitations** and click **Invite people**.
2. Type the person's email.
3. Choose an **Organisation role**: owner, admin or member. Only owners can choose owner.
4. Choose what they get in the apps: **Collections** ([role collections](#how-to-use-role-collections)) and, under
   **App roles**, a role per enabled app (**No role** leaves that app out). Nothing is given by default. With neither,
   the dialog warns **This person will be a member with no access to any app.** Under **Collections** the dialog also
   names the collections everyone who joins gets anyway.
5. Click **Send invitation**.

![Invite dialog with email, organisation role and app role fields](images/invite-dialog.png)

**You should see** **Invitation sent**, with a link shown once. If no email arrives, copy that link and send it to the
person yourself. In the list, the invitation shows **pending**, and **accepted** once they join. They get the roles and
collections it names when they accept.

- An owner needs nothing: owners hold every app's owner role. An admin is invited with no app roles unless you choose
  some.
- **Several people at once:** type or paste their addresses into **Email**, separated by commas, spaces or new lines
  (up to 500). All get the same roles and collections. You then see who was invited, each with a link, and who was not
  and why.

- **Send again:** click **Resend**. This makes a new link.
- **Withdraw:** click **Revoke** and confirm.

Admins see no buttons on an invitation for an owner.

| Problem | Fix |
|---|---|
| The invitation is refused because of the domain | Check **Settings** → **Email domains that may be invited**. |
| **This organisation may send … invitations a day** | Invitations sent already stay valid. To go on the same day, [verify your email domain](#how-to-set-up-single-sign-on) (it raises the number, usually from 50 to 200), share a [sign-up link](#how-to-let-people-sign-up-with-a-link), or ask the operator for a higher limit. The count starts again at 00:00 UTC. Resending counts too. |
| **… invitations of this organisation wait for an answer** | Revoke those you no longer need, or ask the operator for a higher limit. |
| The email's subject does not name you or your organisation | It does once your organisation has verified an email domain. The text names both. |
| The person is told the plan is full | Remove someone, or ask the operator for a bigger plan. |

## How to let people sign up with a link

A **sign-up link** lets anyone who has it join your organisation as a member, without an invitation. It is meant for
demos: give it to the people at a session, and end it afterwards. Self sign-up is off until you make a link.

1. Open **Invitations**. Under **Self sign-up**, click **Turn on** (or **New sign-up link** when one exists).
2. Fill in **New sign-up link**:

   | Field | Effect |
   |---|---|
   | **Label** | For you and other admins, such as "Demo, 3 December". |
   | **Expires** | In 1, 7 (the default) or 30 days, or on a date; at most 90 days. |
   | **How many people** | 25 by default. The installation sets the most (1000 unless the operator changed it). |
   | **Who may use it** | **Anyone with the link**, or **Addresses at these domains** (up to 20). Your security policy's email domains apply too. |
   | **Collections** | [Role collections](#how-to-use-role-collections) to give. A collection that holds an app's owner role, or a role with every permission, is not offered: such roles cannot be given by a link. |
   | **Roles** | One role per enabled app, or **No role**. Their organisation role is always member. An app's owner role cannot be given this way. |

   A link gives only what it names, plus the collections given to everyone who joins. With nothing chosen, the dialog
   warns **This person will be a member with no access to any app.**
3. Click **Make link**. Copy the link from **Sign-up link** and pass it on.

**You should see** the link in the list with its label, maker, expiry and how many used it. People who joined are marked
**joined by sign-up link** under **Members**, where **Only people who joined by sign-up link** shows just them.

- People confirm their email address before they join (with Google sign-in, Google has confirmed it already).
- Each person takes a seat of your plan. When the plan is full, people are told there are no free seats.
- Everyone a link is for may use it at the same time. A person who tries it again and again is asked to wait.
- At most 10 links work at a time. Anyone who has a link and meets its rules can join: treat it like a key.
- People who joined only through sign-up links cannot create organisations of their own, unless the operator allows it.
- A link made before [access became only through roles](#how-to-review-access-after-the-upgrade) with **The default
  role in every enabled app** keeps giving each enabled app's default role, as it promised. New links never do.
- While a working link names a collection, the collection cannot be deleted, and a role with full access cannot be
  added to it.

**End a link:** click **End link** and confirm. It stops working at once. People who joined with it stay members, unless
you also tick **Also remove the … people who joined with it**. A person you removed cannot come back with a link.
**Turn off self sign-up** ends every link at once.

If the section says sign-up links are turned off by the installation or its plan, ask the operator.

## How to change roles, or remove someone

1. Open **Members**.
2. To change a role, pick a new one in the person's **Role** list and confirm with **Change role**.
3. To remove someone, click **Remove** and confirm.

![Members page listing three people with their role, app roles and Manage and Remove buttons](images/members.png)

**You should see** a short confirmation. The person loses access at their next sign-in or within a few minutes.

Keep at least two owners, so one can always get in. The last owner cannot be removed or lowered.

## How to help someone who cannot sign in

1. Open **Members** and click **Manage** on their line.
2. Choose what you need:
   - **Deactivate** stops their access to your organisation at once. **Reactivate** brings it back.
   - **Sign out everywhere** ends all their sessions.
   - **Reset second factors** removes their authenticator, passkeys and recovery codes.

Admins cannot do any of this to an owner. The last two appear only if your organisation **governs** the account. That means you verified their email domain, or
your organisation created the account. Otherwise the dialog says **Your organisation does not govern this account**.
Verify your domain, or ask the operator.

## How to review who has access

An **access review** is a list of who holds which role, which you mark keep or revoke. The portal has no page for it
yet: it is done [through the API](api-tasks.md#how-to-run-an-access-review).

- Nobody decides about their own access.
- Only an owner decides whether someone stays an owner. An owner nobody decided about is always kept.
- When the review is completed, or its deadline passes, everything else that nobody decided is revoked, unless the
  review was started with `on_pending: keep`.
- A review with more than 500 roles is applied in steps. Its status is `completing` for some minutes, then `completed`.
  Nobody can change a decision or cancel once it has started. A role you give someone again meanwhile stays.
- A review with more than 1,000 items is read in pages: `GET /v1/tenants/{tid}/access-reviews/{id}/items`.

## How to give people access to apps

People reach an app only through roles: a role you give them here or on their **Manage** sheet, or one a
[role collection](#how-to-use-role-collections), their invitation, their sign-up link or a directory group gives.
Only owners hold an app's owner role without being given it. Admins manage access, but their own access to an app
is a role like anyone else's: an admin who gives themselves one is recorded in the audit log.

1. Open **App access**.
2. Click **Enable** on the app to turn it on for your organisation. (The operator
   [registers apps](operators.md#how-to-register-an-app) first.) Choose who gets the app's default role
   ([below](#how-to-let-everyone-use-an-app)) and click **Enable** again.
3. To give someone a role, click **Grant role**. Choose the **Member**, the **Role** and **Where** (the whole
   organisation or one workspace). Click **Grant**.

![App access page showing an enabled app, who holds which role, and the app's database](images/app-access.png)

**You should see** the app marked **enabled** and the role in the list. People get it at their next sign-in or
token refresh (within about 5 minutes).

- Nobody gets a role by default. The app's **default role** is the role suggested: **Grant role** starts with it
  chosen. Enabling an app gives it to people only if you choose so.
- The **Roles** page shows what each role allows; **owners** marks the role owners hold.
- A member's **Manage** sheet has **Access to apps**: their collections, then per app each role with where it comes
  from (**by hand**, **collection (…)**, **directory (…)**, **owner**), **Give a role**, and **Remove** for roles
  given by hand. **No access to any app** means they have none. The **Members** list shows **App access** per person,
  or **none**.
- **Revoke** takes a role away. A role a collection gives cannot be revoked by hand: Matura refuses and names the
  collection; take the role out of the collection, or the collection from the person. **Disable** turns the app off
  for your organisation and keeps its data.
- The table under the app shows its database and other services. **requested** means it is still waiting, and the text beside it says for whom. If it stays
  so, tell the operator. For some apps Matura marks the storage ready itself, as "assumed ready", when the app has not
  confirmed it within an hour.

### How to let everyone use an app

When you click **Enable**, choose who gets the app's default role:

- **Nobody yet. I give roles myself.** This is chosen at the start.
- **Everyone who joins from now on**: whoever joins, by any way, can open the app at once. Members who are here
  already get nothing, unless they hold the role collection **Everyone**.
- **Every member, now and later**: all active members get it too. Service accounts and AI agents never do.

Matura puts the role into the [role collection](#how-to-use-role-collections) **Everyone**, which it makes when you
have none, and gives that to people. The app then shows **everyone who joins gets …**. **Every member** gives members
all roles the collection holds, for other apps too; the dialog names them. To change it later, open the collection.

Matura refuses when the default role holds every permission, when you have turned off **Give to everyone who joins** on
the collection, and, for **Every member**, when the collection holds a **full access** role. The app then stays off.

## How to see what an app holds and who deletes it

Owners and admins. Under the app's services on **App access**, **What the app holds and who deletes it** says, from what
the app declared to the operator:

- how many tables of its own database hold your organisation's records, and who deletes them when your organisation
  is deleted, after the grace period: the app itself, Matura, or Matura's agent beside the app;
- whether Matura counts the rows afterwards and keeps a report (*Last counted: nothing is left*): it says so once the
  operator has registered a read-only login that passed its test; otherwise Matura cannot check the app's database,
  and the deletion is the app maker's statement;
- what is kept on purpose (for example a record that proves the deletion), and what the app also deletes (files,
  stored objects, cache keys);
- what is **not deleted by us**, with who can delete it: copies sent to other companies are yours to delete in your
  own tools, backups expire at the operator's stated retention;
- or, for an app that has not declared what it holds, that Matura cannot delete or check its data.

When someone who belonged to your organisation deletes their account, apps that marked the records that name a person
erase that person's records of your organisation: records that were theirs alone are deleted, records your members keep
using lose the person's name. Your audit log records it as `app.person_erasure_requested` and `app.person_erased`, with
the person shown as `deleted-user-…`. Text that mentions the person by name stays.

Above these lines, **How the app keeps organisations apart** says which of five levels Matura can show for the app, with
the date of the evidence: *Not declared* (we do not know how the app separates organisations), *Door only* (Matura
controls who gets in; separation inside the app is the app maker's statement, so do not put several organisations'
confidential data in it), *Verified by probes (reported)* (the operator reported a test from outside, with its date;
Matura did not run it itself), *Database-enforced* (the database itself refuses another organisation's rows to the
login the app says it uses, for signed-in requests; checked by Matura) or *Separate storage* (your data is in a schema or
database that Matura made for your organisation). When a reported test found one organisation reaching another's
records, the level is *Door only* and the line says so. **Not covered by this level** is always listed: public routes, the app's
background work, files and search indexes, and any table the app protects only with its own code. Test results older
than 30 days, or for another version of the app's manifest, are not counted, and the page says so; your members see the
same level in one line on the app's tile in your organisation's portal. The words are explained in
[Isolation levels](../guide/isolation-levels.md). When the app maker has said how the app joins Matura (a gateway in
front of it, a standard sign-in, a people directory or storage made for each organisation), the same place shows it under
**How the app joins Matura**. For the first three the words are "Protected at the door only": Matura controls who gets
in; keeping your records apart from other organisations' inside the app is the app maker's work, and the isolation level
above is what says how far that is shown.

While your organisation is being deleted, the service's line says when the app said its data is gone and Matura's count
disagrees: *waiting for the app: Matura counted 6 rows still held in 2 tables*. Nothing is lost by that wait; your
organisation is finished only when the count is zero or an operator confirms it. After a deletion, the line says one of:
*Counted: nothing is left*, *An operator confirmed the deletion; Matura did not count*, or *An operator confirmed the
deletion while 6 rows in 2 tables were still counted*.

## How to use role collections

A **role collection** is a bundle of roles from one or more apps, such as "Analyst: viewer in Notes, reviewer in
AgentCanvas". Give it to people instead of giving roles one by one. Giving it makes ordinary roles, so apps see no
difference.

1. Open **Role collections** (under **Access**; `g` then `c`) and click **New collection**. Type a **Name** and,
   if you like, a **Description**. Click **Create**.
2. On **Roles**, tick the roles each enabled app should give. For an app that uses workspaces, choose **In**: **Whole
   organisation** or one workspace. **full access** marks a role that is the app's owner role or holds every
   permission: give it with care. Apps that are not enabled are under **Not enabled here**.
3. A bar says what the change does ("adds viewer in Notes for 12 people"). Click **Save**.
4. Give it to people:
   - **People** → **Add people**: find members by typing (**Choose all members** adds every active
     member), then **Add**. If it is refused, nobody was added.
   - **Directory groups** → **Add group**: the group's name as your identity provider syncs it
     ([directory sync](#how-to-sync-people-from-your-directory)). Its members hold the collection while they are in it.
   - **Used by** → **Give to everyone who joins**: everyone who joins from now on gets it, by invitation, sign-up link,
     single sign-on or directory sync. Members who are already here are not changed.
   - In an invitation or a sign-up link, under **Collections**, or on a member's **Manage** sheet with **Add a
     collection**.

**You should see** the collection in the list with its apps, number of roles, people and groups, and **everyone who
joins** when that is on. People get its roles at their next sign-in or token refresh.

- Changing a collection's roles changes them for everyone who holds it. Removing a person, a group or the collection
  takes away the roles it gave them that nothing else gives them.
- A role a collection gave cannot be revoked by hand under **App access**: Matura refuses and names the collection.
  If the person also holds it by hand, removing the collection leaves it.
- People who hold it through a directory group are removed from the group, not here (**Through a group**).
- **Used by** lists pending invitations and working sign-up links that name it. While one does, the collection cannot
  be deleted. A collection a working sign-up link names cannot get a **full access** role.
- **applying**: the change reached more than 1,000 people, or more than 5,000 roles in all (people times roles changed). Matura answers at once and applies it in the background, in
  batches; the page updates by itself. **Saved: the change is being applied** says so.
- At most 100 collections per organisation and 50 roles per collection.
- **Duplicate** (in the **⋯** menu) copies the roles, not the people. **Delete** says who loses which roles.
- Owners and admins manage collections. Every change is in the audit log (`role_collection.created`, `.updated`,
  `.deleted`, `.assigned`, `.unassigned`).

## How to review access after the upgrade

If your organisation existed when your installation moved to this version, it changed once to access only through
roles. An organisation created since follows these rules from the start and has nothing to review. The three rules:

1. Only owners hold an app's owner role without being given it.
2. Nothing is given by default: a person gets what their invitation, sign-up link, role collections or directory
   groups name.
3. Everything else is a role given by hand or by a collection. Admins manage access, and a role they give themselves is
   recorded in the audit log.

Nobody lost access in the change, and nothing was revoked:

- Each admin was given, as an ordinary role, the owner role of every enabled app they did not hold yet.
- Each pending invitation now names the default roles it would have given (and an admin's invitation the owner roles).
- An organisation with single sign-on or a directory-sync token got a collection **New members (as before …)** with
  each enabled app's default role, given to everyone who joins. Change it, or turn **Give to everyone who joins** off.
- Every role people already held stays, including those the earlier rule gave every new member.

Owners got an email, **How access to apps works in … has changed**, and the audit log has `tenant.access.changed`. While
there is something to review, **Overview** shows **How access to apps works has changed** under what needs attention.

1. Click that notice, or the link in the email. **Review access** opens (`/portal/t/<organisation>/apps?review=defaults`).
2. Read the two lists:
   - **Probably given automatically**: an app's default role, for the whole organisation, given within seconds of the
     person joining, before the change, and not by a collection or a directory group. This is a guess: some may have
     been given by hand.
   - **Admins who were given their role explicitly**: the owner roles the change gave admins.
3. Tick what to take away (or **Select all**) and click **Revoke selected**, then **Revoke**. Or click **Keep all**.

**You should see** **1 role revoked** (or how many), or **Kept: nothing was revoked**. The notice goes once nothing is
left to review, or once someone chose **Keep all**. The roles you kept stay listed, and any of them can still be
revoked later. A role a collection or directory group gives is not revoked here: the page says which.

## How to see what members see on the home page

Members land on the organisation's portal ([set it up](#how-to-set-up-your-organisations-portal)), which shows **Your
apps**. The organisation's **Overview** starts with **Your apps** too, and the top bar has an **Apps** menu on every
page. Each person sees a tile for every enabled app in which they hold a role: one given under App access, by a
[role collection](#how-to-use-role-collections), an invitation, a sign-up link or a directory group, or, for owners,
the app's owner role. Clicking it opens the app in this organisation. Nothing else decides it: to show an app to
someone, give them a role in it ([App access](#how-to-give-people-access-to-apps)); to hide it, revoke their roles in
it. A member with no role sees **No apps yet**.

Owners and admins also see apps that cannot be opened yet on the Overview, greyed out: **This app has no launch
address** means the app's manifest does not say where to open it (the operator or the app's developer adds it), and
**being set up** means its storage for your organisation is not ready. The members' portal shows neither.

## How to set up your organisation's portal

Members land on your organisation's portal at `/portal/o/<address name>` after signing in. It shows their apps under
your logo and colour, without the admin pages. Owners and admins land on the Overview and open it with **Open the
portal**.

1. Open **Settings** and find **Portal**. **Address of the portal** has the address to copy and hand out, and **Open**.
2. Under branding, set what you want:

   | Field | Effect |
   |---|---|
   | **Logo** | **Choose a logo**: a PNG, SVG or WebP file of at most 64 KB. **Remove** takes it away. |
   | **Accent colour** | A line under the top bar. It must stand out on light and dark pages: very light or very dark colours are refused. Empty: Matura's own. |
   | **Welcome line** | One line under **Your apps**, at most 140 characters. |
   | **Support link** | An `https:` or `mailto:` address. Members see **Support** in the footer and **Contact support** when they have no app. |

3. Check the preview, then click **Save branding**.

**You should see** **Portal branding saved**. Members see the change the next time they open the portal.

- `/o/<address name>` on your Matura address is a short form of the portal's address.
- Owners and admins change the branding. Only owners choose **Members use**: **Matura's portal** or **Our own
  portal**, a portal your organisation built. Connecting one, and sending members there: [your own
  portal](../guide/portals.md#use-a-portal-of-your-own). The installation or your plan may not allow it.
- Branding changes are in the audit log (`tenant.portal.updated`).

## How to create a workspace

A **workspace** is a part of your organisation, such as a team. It matters only in apps that support it.

1. Open **Workspaces** and click **New workspace**.
2. Type a name and click **Create**. No two workspaces may have the same name.

When you no longer need one, open the **…** menu of its row and choose **Archive**. Nobody can work in it or be given a
role in it, and nothing is deleted. **Restore** brings it back. The default workspace cannot be archived.

## How to set security rules

1. Open **Settings** and find **Security policy**.
2. Set what you need:

   | Field | Effect |
   |---|---|
   | **Require a second factor** | Everyone must use one. They set it up at their next sign-in. Admins can turn it on; only owners turn it off. Off, people sign in with a password alone, but a factor someone set up is still asked for. |
   | **Longest sign-in, in minutes** | People sign in again after this long. |
   | **Sign out after idle, in minutes** | Ends sign-ins nobody uses. |
   | **Email domains that may be invited** | One per line. Empty means any address. |
   | **API keys** | Whether scripts may use your apps with [API keys](#how-to-manage-api-keys). Admins can turn them off; only owners allow them again. |
   | **Outside programs** | Whether members may connect programs such as AI assistants to your apps ([guide](../guide/mcp-clients.md)). Off at first. Only owners turn it on; admins can turn it off. |
   | **Longest life of a key, in days** | For keys made from then on. Empty means 365. |
   | **IP allow-list** | Network addresses members may use Matura from: this portal and Matura's own API. It does not cover your apps. Empty means anywhere. Only owners change it. |

3. Click **Save security policy**.

**You should see** **Security policy saved**.

> **Take care with the IP allow-list.** It applies to everyone in the organisation, owners too. Matura refuses a list
> without your own address, but it can still lock out others. If your organisation is locked out, ask the operator to
> **Lift IP allow-list**.

> **The IP allow-list does not limit your apps.** From an address outside it, members can still sign in to an app and
> use it. To limit that, use your identity provider's or your network's own rules, if they have them.

## How to set up single sign-on

**Single sign-on (SSO)** lets people sign in with your company's account system (the **identity provider**, such as
Okta or Microsoft Entra ID).

1. Open **Single sign-on**. Click **Add domain**, type your email domain and click **Add**.
2. Add the shown **TXT record** (name and value) to your domain's DNS. Ask whoever manages your domain.
3. Click **Check now**. DNS changes can take a while. Try again later if needed.
4. Click **Set-up steps** to see what to do at your identity provider. **Copy the message** gives you the steps to send
   to your IT administrator. Then, as an owner, click **Connect an identity provider**. Choose **OpenID Connect** or **SAML 2.0**, fill in the
   fields your identity provider gave you, and click **Connect**.
5. If your identity provider does not have them yet, copy the shown addresses (such as the **Redirect URI**) into it.
6. Test by signing in through it: **Set-up steps** says how.
7. Optional, owners only: turn **Create accounts at first sign-in** off if only people you invited, or your directory
   added, should get in.
8. Optional, owners only: in **Settings**, tick **Require single sign-on**. Owners keep a password or passkey sign-in,
   with a second factor, in case SSO breaks. Make sure an owner has set one up first.

**To give roles by the groups people have there**, without directory sync: require single sign-on, then as an owner click
**Edit** and fill in **Groups claim or attribute**. After a sign-in the page shows the groups that arrived; map them under
**Directory sync**. A change of someone's groups arrives at their next sign-in.
[Details](../guide/sso.md#7a-roles-from-groups-at-sign-in).

**When the client secret expires or an address changes**, an owner clicks **Edit** on the connection. Leave the secret
empty to keep it. People stay connected to their accounts.

Only connect an identity provider whose administrators you trust like owners: it can sign in as your people.

People who join at their first sign-in through it get no app roles of their own: only the
[collections given to everyone who joins](#how-to-use-role-collections) and what their directory groups give.

> **Removing a verified domain** (owners only) stops single sign-on and the "require single sign-on" rule for its
> addresses. While that rule is on, you cannot remove the last verified domain: turn the rule off first, or verify
> another domain. Admins can remove only a domain that is not verified yet.

Provider-specific help: [SSO guide](../guide/sso.md).

## How to sync people from your directory

**SCIM** lets your identity provider add and remove people automatically.

1. [Verify your domain](#how-to-set-up-single-sign-on) first.
2. Open **Directory sync**. Owners: click **New token**, name it and click **Create**.
3. Copy the token now (it is shown once) and the **SCIM base URL**. Paste both into your identity provider.
4. To give a directory group a role, click **New mapping**, type the group name, pick the app and role, and click **Add**.
   To give it a [role collection](#how-to-use-role-collections) instead, choose **Give**: **A role collection**.

People your directory creates get only what their groups' mappings and the collections given to everyone who joins
give them.

Steps for Okta and Entra ID: [SCIM guide](../guide/scim.md).

## How to create a service account or AI agent

These are sign-ins for programs, not people.

1. Open **Agents** and click **New agent**.
2. Choose **AI agent** or **Service account** and name it. Under **Roles**, choose its role in each app it needs, then
   click **Create**.
3. Copy the **Client secret** now. It is shown once. **Get a token** has the whole request that gets the agent's token,
   ready to copy; it contains the secret.

**Change roles** gives it another role in an app, or none, from its next token. Roles for one workspace are shown there
and stay as they are. If a part cannot be saved, the dialog says which and what was saved. **Rotate** makes a new secret
(the old one stops at once) and shows the request again. **Deactivate** stops it. More:
[agents guide](../guide/agents.md).

To see what one did, click its name or **Activity**: what it did and for whom, what was **refused**, who allowed it to act for
them (click **Withdraw** to end that), and what people approved or stopped. You can download what is shown as a CSV file.
What it does inside an app is there only when the app reports it. **Last token** says when it last signed in, to within
five minutes.

## How to manage API keys

An **API key** lets a script use one app without signing in. People make their own under **My account**; you make keys for
service accounts.

1. Open **Agents**. On the row of a service account, click **API keys**, then **New key**.
2. Choose the app, a name, what the key may do and when it expires. Click **Make key**.
3. Copy the key now. It is shown once.

**You should see** the key in the list, with its first characters. Click **Revoke** to stop it; apps may take it for one
more minute. To allow no keys at all, see [security rules](#how-to-set-security-rules). More: [API keys](../guide/api-keys.md).

## How to read and export the audit log

The **audit log** records who changed what, and who signed in: your members' sign-ins, failed sign-ins and sign-outs
are there too, with the address they came from.

Each entry is a sentence, such as "Ana Ito gave Ben Okoro the role editor in Notes." It uses today's names; someone who
has left and changed their account since shows as a short id. An entry that begins with an app's name, such as "Notes: Ana
Ito: Exported 3 notes.", was written by that app about what happened inside it. Open an entry to see its code
(`grant.added`) and its data; exports hold the codes.

1. Open **Audit log**. Choose under **What**: people, access, apps, sign-in and security, agents or the organisation.
   Filter also by who did it and by date. Click an entry to see its details.
2. Click **Verify chain** to check nobody altered the log. **You should see** **Audit chain verified**.
3. Click **Export** to download the chosen dates.
4. To send events to your own log system: **Streaming destinations** → **Add destination**, type an HTTPS address and
   click **Add**. Copy the signing secret shown once.

You can check an exported file yourself, without asking Matura's server: `matura audit verify audit.ndjson`. With an older
export you kept (`--against older.ndjson`) it also shows that nothing in the older one was changed since
([what this proves](operators.md#how-to-show-the-audit-log-was-not-rewritten)).

## How to download an app's data

Your organisation's own export lists where each app keeps your data. For an app that has told Matura which tables hold
your rows, you can also download the data itself: one file per table and a `manifest.json` that lists, for each file,
how many rows it holds and a SHA-256 you can check. Only owners can do this.

1. Open **App access**, open the app, and click **Download this data** under **What … holds and who deletes it**. You
   get a zip, or are told that the app holds nothing of your organisation.
2. Open `manifest.json` first. It says which tables are in the zip, how many rows each has, and which tables or
   columns were left out and why.

What you will not find: other organisations' rows (never read), columns the app marks secret (an encrypted key, a token's
hash), and files the app keeps outside its database. If the app has an export of its own, you get a link to it
instead. If you are told that downloading is not set up, that an operator has to approve the data map, or that Matura
could not prove it can read your rows, ask your installation's operator: nothing was downloaded. A very large export (over 64 MiB) is refused; the operator can make it from the command line. Every export is recorded in your audit log
(`app.data.exported`), with the tables and numbers of rows, never a row.

## How to answer a support request

An operator can ask to look at your organisation. Access is read-only and ends by itself.

1. Owners get an email, and a banner appears in the portal.

   ![Banner asking an owner to approve or deny an operator's support request](images/support-request.png)

2. Read the reason. Click **Approve** or **Deny**.
3. To end access early, open **Settings** and click **Revoke** on the request.

To change the rule (owners only), open **Settings**, choose under **Who may open this organisation** and click
**Save support access**:

| Choice | Effect |
|---|---|
| **With an owner's approval** (the default) | Each request waits for an owner. Choosing it ends access that started without approval. |
| **Without approval** | Access starts as soon as the operator asks. |
| **Off** | Operators cannot ask. Choosing it also ends running access and waiting requests at once. |

## How to turn the assistant on or off

When the operator has turned the assistant on, owners choose whether your organisation uses it. It answers questions
about Matura and, once a person confirms, makes changes for them with their own permissions.

1. Open **Settings** and find **Assistant**.
2. Pick from **Assistant in this organisation**: **The installation's default**, **On** or **Off**. It saves at once.

**You should see** **Assistant setting saved**, and the **Assistant** button in the top bar appears or goes.

- The section names the model and says what is sent to it: what people type and what it reads to answer, which can
  include members' names, email addresses and roles. Secrets are never sent.
- Nobody, owners included, can read another member's conversations. Changes made through it show in the audit log
  marked **via assistant**; the audit log can show only those.
- **Used this month** shows the tokens used against your plan's limit, if it has one.
- "The organisation's plan does not include it": ask the operator.

**Using it.** Owners and admins get forms for five tasks in the panel: **Invite someone**, **Give access to an app**,
**Give a role collection**, **Set up self sign-up** and **Create a workspace**. Submitting a form only makes a card;
nothing changes until you press the card's button. Details: [how to ask the
assistant](members.md#how-to-ask-the-assistant).

## How to delete or restore your organisation

Owners only.

1. Open **Settings** and click **Delete organisation**.
2. Type the organisation's name and click the red button.

**You should see** that it is pending deletion, with a date. Nobody can use it until then.

3. To undo before that date, click **Restore organisation**.

After the date Matura asks each app to delete your organisation's data, and deletes its own records once the apps have
answered ([who deletes what](#how-to-see-what-an-app-holds-and-who-deletes-it)). Copies in backups go when the backups
expire.
