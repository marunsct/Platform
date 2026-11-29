# For owners and admins

You manage one organisation in the portal.

**Owners** can do everything. **Admins** manage people and access. **Members** can only look at a few pages.

Only owners can:

- make, change, deactivate or remove an owner, including inviting one and resending or withdrawing that invitation;
- connect or disconnect single sign-on, require it, and remove a verified email domain;
- change the IP allow-list;
- create directory-sync tokens;
- answer support requests and change the support rule;
- delete the organisation.

- [How to invite people](#how-to-invite-people)
- [How to change roles, or remove someone](#how-to-change-roles-or-remove-someone)
- [How to help someone who cannot sign in](#how-to-help-someone-who-cannot-sign-in)
- [How to review who has access](#how-to-review-who-has-access)
- [How to give people access to apps](#how-to-give-people-access-to-apps)
- [How to create a workspace](#how-to-create-a-workspace)
- [How to set security rules](#how-to-set-security-rules)
- [How to set up single sign-on](#how-to-set-up-single-sign-on)
- [How to sync people from your directory](#how-to-sync-people-from-your-directory)
- [How to create a service account or AI agent](#how-to-create-a-service-account-or-ai-agent)
- [How to read and export the audit log](#how-to-read-and-export-the-audit-log)
- [How to answer a support request](#how-to-answer-a-support-request)
- [How to delete or restore your organisation](#how-to-delete-or-restore-your-organisation)

## How to invite people

1. Open **Invitations** and click **Invite people**.
2. Type the person's email.
3. Choose an **Organisation role**: owner, admin or member. Only owners can choose owner.
4. If apps are switched on, choose a role in each, or leave **Default role**.
5. Click **Send invitation**.

![Invite dialog with email, organisation role and app role fields](images/invite-dialog.png)

**You should see** **Invitation sent**, with a link shown once. If no email arrives, copy that link and send it to the
person yourself. In the list, the invitation shows **pending**, and **accepted** once they join.

- **Send again:** click **Resend**. This makes a new link.
- **Withdraw:** click **Revoke** and confirm.

Admins see no buttons on an invitation for an owner.

| Problem | Fix |
|---|---|
| The invitation is refused because of the domain | Check **Settings** → **Email domains that may be invited**. |
| The person is told the plan is full | Remove someone, or ask the operator for a bigger plan. |

## How to change roles, or remove someone

1. Open **Members**.
2. To change a role, pick a new one in the person's **Role** list. It saves at once.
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
yet: it is done through the API ([how](../guide/readiness.md#tenant-access-review)).

- Nobody decides about their own access.
- Only an owner decides whether someone stays an owner. An owner nobody decided about is always kept.
- When the review is completed, or its deadline passes, everything else that nobody decided is revoked, unless the
  review was started with `on_pending: keep`.

## How to give people access to apps

1. Open **App access**.
2. Click **Enable** on the app. (The operator [registers apps](operators.md#how-to-register-an-app) first.)
3. To give someone a role, click **Grant role**. Choose the **Member**, the **Role** and **Where** (the whole
   organisation or one workspace). Click **Grant**.

![App access page showing an enabled app, who holds which role, and the app's database](images/app-access.png)

**You should see** the app marked **enabled** and the role in the list. People get it at their next sign-in or
token refresh (within about 5 minutes).

- Everyone gets the app's **default role** without any grant.
- The **Roles** page shows what each role allows.
- **Revoke** takes a role away. **Disable** turns the app off for your organisation and keeps its data.
- The table under the app shows its database and other services. **requested** means it is still waiting. If it stays
  so, tell the operator.

## How to create a workspace

A **workspace** is a part of your organisation, such as a team. It matters only in apps that support it.

1. Open **Workspaces** and click **New workspace**.
2. Type a name and click **Create**.

## How to set security rules

1. Open **Settings** and find **Security policy**.
2. Set what you need:

   | Field | Effect |
   |---|---|
   | **Require a second factor** | Everyone must use one. They set it up at their next sign-in. |
   | **Longest sign-in, in minutes** | People sign in again after this long. |
   | **Sign out after idle, in minutes** | Ends sign-ins nobody uses. |
   | **Email domains that may be invited** | One per line. Empty means any address. |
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
4. As an owner, click **Connect an identity provider**. Choose **OpenID Connect** or **SAML 2.0**, fill in the
   fields your identity provider gave you, and click **Connect**.
5. Copy the shown addresses (such as the **Redirect URI**) into your identity provider.
6. Test by signing in through it.
7. Optional, owners only: in **Settings**, tick **Require single sign-on**. Owners keep a password or passkey sign-in,
   with a second factor, in case SSO breaks. Make sure an owner has set one up first.

Only connect an identity provider whose administrators you trust like owners: it can sign in as your people.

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

Steps for Okta and Entra ID: [SCIM guide](../guide/scim.md).

## How to create a service account or AI agent

These are sign-ins for programs, not people.

1. Open **Agents** and click **New agent**.
2. Choose **AI agent** or **Service account**, name it and click **Create**.
3. Copy the **Client secret** now. It is shown once.
4. Give it roles under **App access**.

**Rotate** makes a new secret (the old one stops at once). **Deactivate** stops it. More: [agents guide](../guide/agents.md).

## How to read and export the audit log

The **audit log** records who changed what.

1. Open **Audit log**. Filter by person, action or date. Click an action to see details.
2. Click **Verify chain** to check nobody altered the log. **You should see** **Audit chain verified**.
3. Click **Export** to download the chosen dates.
4. To send events to your own log system: **Streaming destinations** → **Add destination**, type an HTTPS address and
   click **Add**. Copy the signing secret shown once.

## How to answer a support request

An operator can ask to look at your organisation. Access is read-only and ends by itself.

1. Owners get an email, and a banner appears in the portal.

   ![Banner asking an owner to approve or deny an operator's support request](images/support-request.png)

2. Read the reason. Click **Approve** or **Deny**.
3. To end access early, open **Settings** and click **Revoke** on the request.

To change the rule (owners only), open **Settings** and pick from **Who may open this organisation**:

| Choice | Effect |
|---|---|
| **With an owner's approval** (the default) | Each request waits for an owner. Choosing it ends access that started without approval. |
| **Without approval** | Access starts as soon as the operator asks. |
| **Off** | Operators cannot ask. Choosing it also ends running access and waiting requests at once. |

## How to delete or restore your organisation

Owners only.

1. Open **Settings** and click **Delete organisation**.
2. Type the organisation's name and click the red button.

**You should see** that it is pending deletion, with a date. Nobody can use it until then.

3. To undo before that date, click **Restore organisation**.

After the date, the data is deleted for good.
