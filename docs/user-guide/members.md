# For members

You use apps that sign you in through Matura. This page covers joining, signing in and looking after your account.

- [How to accept an invitation](#how-to-accept-an-invitation)
- [How to join with a sign-up link](#how-to-join-with-a-sign-up-link)
- [How to create an account without an invitation](#how-to-create-an-account-without-an-invitation)
- [How to sign in](#how-to-sign-in)
- [How to sign in with Google or GitHub](#how-to-sign-in-with-google-or-github)
- [How to connect Google or GitHub to your account](#how-to-connect-google-or-github-to-your-account)
- [How to reset a forgotten password](#how-to-reset-a-forgotten-password)
- [How to set up a second factor](#how-to-set-up-a-second-factor)
- [How to remove your second factor](#how-to-remove-your-second-factor)
- [How to use a passkey](#how-to-use-a-passkey)
- [How to open your apps](#how-to-open-your-apps)
- [How to find your way in the portal](#how-to-find-your-way-in-the-portal)
- [How to ask the assistant](#how-to-ask-the-assistant)
- [How to choose or switch organisation](#how-to-choose-or-switch-organisation)
- [How to create or leave an organisation](#how-to-create-or-leave-an-organisation)
- [How to answer a request for approval](#how-to-answer-a-request-for-approval)
- [How to look after your account](#how-to-look-after-your-account)
- [How to change the language](#how-to-change-the-language)
- [How to download your data, or delete your account](#how-to-download-your-data-or-delete-your-account)
- [What deleting your account erases](#what-deleting-your-account-erases)

## How to accept an invitation

An invitation link works once, for 7 days, and only for the email address it was sent to.

1. Open the link in the invitation email.

   ![Invitation page saying Join Acme, with buttons Sign in and accept and Create an account](images/accept-invitation.png)

2. If you already have an account with that address, click **Sign in and accept** and sign in.
   Otherwise click **Create an account** and continue below.
3. Type the invited email address and your name, and submit.
4. Open the **Verify email** message and follow its link within 5 minutes.
5. Choose a password of at least 12 characters.
6. If asked, [set up a second factor](#how-to-set-up-a-second-factor).

**You should see** **You're in**. Click **Open** followed by your organisation's name.

| Problem | Fix |
|---|---|
| **This invitation is no longer valid** | It was used, withdrawn or is older than 7 days. Ask an admin to send a new one. |
| **Wrong account** | Sign in with the address the invitation names. |
| **Verify your email first** | Follow the link in the verification email, then open the invitation link again. |
| **You cannot join ... yet** | The organisation's plan is full. Ask an admin to make room, then open the link again. |

## How to join with a sign-up link

An organisation can hand out a **sign-up link** (`…/portal/join?code=…`), for a demo for example. Anyone who has it
and meets its rules joins as a member, until it expires or is used up.

1. Open the link. The page says **Join** followed by the organisation's name, and any rule (such as "For email
   addresses at acme.example").
2. Click **Create an account**, **Continue with Google** or **Continue with GitHub** (when offered), or **I already
   have an account**.
3. A new account confirms its email address first: open the **Verify email** message and follow its link.

**You should see** the organisation's portal with **Your apps**. You are a member, with the roles the link names. If
it names none, the portal says **No apps yet** until an admin gives you access.

| Problem | Fix |
|---|---|
| **This sign-up link is no longer open** | It expired, was used up or was ended. Ask the person who gave it to you. |
| **Confirm your email address first** | Follow the link in the email, then come back. **Send the confirmation again** sends a new one. |
| **This link is for other email addresses** | Click **Sign in as someone else** and use an address the link takes. |
| **… has no free seats** | The organisation's plan is full. Tell the person who gave you the link. |
| **An admin removed you from …** | A removed person cannot come back with a link. Ask for an invitation. |

## How to create an account without an invitation

1. On the sign-in page, click **Register**.
2. Type your email and name. Submit.
3. Follow the link in the verification email within 5 minutes.
4. Choose a password.

**You should see** **You are not in any organisation yet**. Ask an admin to invite you, or create an organisation
(if the **Create an organisation** button is shown).

## How to sign in

1. Open your app, or the portal address your admin gave you.
2. Type your email and password and click **Sign In**.
3. If asked, type the six-digit code from your authenticator app.

| Problem | Fix |
|---|---|
| **Invalid username or password** | Check both, or [reset your password](#how-to-reset-a-forgotten-password). |
| **Invalid authenticator code** | Wait for the next code. A code works only once. Check your phone's clock is set automatically. |
| **This sign-in needs a second factor, and ... Ask your administrator to fix this.** | Nothing you can do. Send the message to your administrator. |
| "Your organisation requires single sign-on" | Use your company's own sign-in button or link. Ask your admin which. |

## How to sign in with Google or GitHub

When the installation offers them, the sign-in and sign-up pages show **Continue with Google** and **Continue with
GitHub** above the form.

1. Click the button and sign in at Google or GitHub.
2. The first time, with no account yet for that email address, Matura makes one. A GitHub account confirms its address
   by email first; a Google one does not need to.
3. If an account with that address exists already, you are asked whether to add Google or GitHub to it, and to prove
   that account is yours: by the link in an email, or by signing in to it with its password (and second factor).

**You should see** the portal or app you started from, signed in. A second factor you or your organisation set up is
still asked for after Google or GitHub.

**Connect it to your account later:** **My account** → **Sign-in methods** → **Connect**
([how](#how-to-connect-google-or-github-to-your-account)).

| Problem | Fix |
|---|---|
| **An account with this address exists and its address was never confirmed** | Sign in to that account with its password (**Forgot Password?** if you do not know it), confirm the address, then [connect Google or GitHub](#how-to-connect-google-or-github-to-your-account). |
| **Your GitHub account shows no email address** | Make an address public in GitHub, or sign in another way. |
| **This installation does not take new accounts** | Ask for an invitation, then use its link. |
| Refused, and your organisation requires single sign-on | Use your company's own sign-in. |

## How to connect Google or GitHub to your account

Once connected, you can sign in to your account with Google or GitHub as well as your password. The installation
must offer them, and Matura must use real sign-in.

1. Open **My account** (under your name). Find **Sign-in methods**. It lists **Password**, then **Google** and
   **GitHub** (only those the installation offers), your organisation's single sign-on if you have one (**Managed by**
   followed by its name) and **Passkeys**.
2. Click **Connect** next to Google or GitHub.
3. If you signed in more than five minutes ago, sign in again. If your account has a second factor, give it too.
4. At Google or GitHub, choose the account to connect and allow it.

**You should see** **Google connected** (or GitHub), and the row says **Connected as** followed by that account and
the date. An email tells you it was connected.

**To disconnect:** click **Disconnect** on the row and confirm. If you signed in more than five minutes ago, you sign in
again first (with your second factor, if you have one), and the portal then finishes disconnecting. **You should see**
**Google disconnected**, and an email says so.

- **Disconnect** is greyed out when that account is your only way to sign in: **This is your only way to sign in. Set
  a password first.** Click **Set a password** on the **Password** row, then disconnect.
- Each connection and disconnection is emailed to you and recorded in the audit log of the installation and of each
  organisation you belong to. A connection made elsewhere (on the sign-in server's own account page) is recorded and
  emailed when **My account** next shows it. **If this was not you**, change your password and sign out everywhere.
- **Turned off** on a connected row: the operator turned that sign-in off. It cannot be used; you can still disconnect
  it.
- A company sign-in (single sign-on) is managed by its organisation, not here.
- **Sign-in methods** does not show when the installation runs in developer mode.

| Problem | Fix |
|---|---|
| **Connecting was cancelled** | You left Google or GitHub without allowing it. Click **Connect** again. |
| **Google was not connected** (or GitHub) | That Google or GitHub account may already be connected to another Matura account. Try again, or choose another account. |
| **Not connected: your organisation allows its single sign-on only** | Your address belongs to an organisation that requires its own sign-in. Use that. |
| No **Connect** button | The installation does not offer that provider, or your organisation requires single sign-on. |
| **Set a password first** when disconnecting | It is your only way in. Set a password, or connect the other provider, first. |

## How to reset a forgotten password

1. On the sign-in page, click **Forgot Password?**
2. Type your email and submit.
3. Follow the link in the email within 5 minutes.
4. If your account needs a second factor, give it (or set one up).
5. Choose a new password. Save any recovery codes you are shown.

**You should see** the portal or app you started from, signed in.

## How to set up a second factor

A **second factor** is a second proof that it is you, such as a code from your phone. Your organisation may require it.
If so, you are led through setting it up at sign-in.

![Second-factor setup page with a barcode to scan](images/second-factor-setup.png)

To set one up yourself:

1. Open the portal, click **My account**, then **Edit profile and security**.
2. Open **Account security**, then **Signing in**.
3. Click **Set up Authenticator application**. Type your password again if asked.
4. Scan the picture with an authenticator app. Type the code, name the device and click **Submit**.
5. On the same page, click **Set up Recovery authentication codes**. Save the codes somewhere safe.

**Lost your phone?** On the code page click **Try Another Way**, then **Recovery Authentication Code**, and type the
code it asks for. No codes either? Ask your organisation's admin or the operator to reset your second factors.

## How to remove your second factor

**My account** shows **Second factor: on** or **off**.

1. Click **Manage or remove**. It opens **Account security** → **Signing in** at the sign-in server.
2. Delete the authenticator application and any security keys. Recovery codes you keep are not asked for, and do not
   make you set an authenticator up again; delete them too if you like.

**You should see** **Second factor: off** in **My account**, and no code asked for at your next sign-in.

If an organisation of yours requires a second factor, **My account** says so: removing it only leads to setting one
up again at your next sign-in. Operators may be asked for one by the installation as well.

## How to use a passkey

A **passkey** lets you sign in with your fingerprint, face or security key.

1. Go to **My account** → **Edit profile and security** → **Account security** → **Signing in**.
2. Under **Passwordless**, click **Set up Passkey**. Click **Register** and follow your browser. Name the passkey.
3. Next time, click **Sign in with Passkey** on the sign-in page.

You may be asked to save recovery codes after your first passkey sign-in.

## How to open your apps

Each organisation has a portal for its members: **Your apps**, one tile for each app you have a role in, with the
organisation's logo, colour and welcome line. Its address is `/portal/o/<organisation's address name>`, for example
`http://localhost:6001/portal/o/acme`; `/o/acme` is a short form an admin can hand out.

1. Open the portal (`/portal/`) and sign in. As a member you land on your organisation's portal; with several
   organisations you choose one first (the one you used last opens by itself later).
2. Click an app's tile. With more than eight apps, type part of a name in **Search apps**.

**You should see** the app, signed in to that organisation, without being asked which one.

- A tile marked **being set up** cannot be opened yet: the app's storage for this organisation is not ready.
- **Open … in …?** at the top of the page: the link of a tile you used had expired or was used already. Click the
  button to open the app. If the page says you cannot open the app here now, your access changed in the meantime.
- **No apps yet** with **You have no access to an app in …. Ask one of its admins.**: you hold no role in any app
  there. Access comes only from roles an admin gives you, or that your invitation, sign-up link or directory group
  gives. **Contact support** appears when the organisation set a support link.
- The top bar has **Organisations** (each of yours opens its portal; one with an external-link mark has a portal of
  its own) and your name: **Your apps**, **My account**, the theme, **Organisation details** (the organisation's
  pages you may read, such as Members) and **Sign out**. Owners and admins see **Manage organisation** instead.
- The footer has **Support** when the organisation set a support link.
- Some organisations use a portal they built. Matura then sends you there when you open `/portal/`.

Owners and admins land on the organisation's **Overview** instead, and open the portal with **Open the portal**.

## How to find your way in the portal

These are the organisation's own pages, which members reach from **Organisation details** in their portal. The
sidebar groups the pages: **Overview**; **People** (Members, Invitations); **Access** (App access, Roles, Role
collections, Workspaces, Agents); **Security** (Single sign-on, Directory sync, Audit log); **Settings**. You see only
the pages your role may use. **My account** is at the bottom, above your name.

**Search or jump to** (`Ctrl K`, or `⌘K` on a Mac, or `/`): type part of a page, an action (**Invite people**), an
app (**Open** Notes), a member's name, or another organisation, and press Enter.

| Keys | Go to |
|---|---|
| `g` then `o` | Overview |
| `g` then `m` | Members |
| `g` then `i` | Invitations |
| `g` then `a` | App access |
| `g` then `r` | Roles |
| `g` then `c` | Role collections (owners and admins) |
| `g` then `w` | Workspaces |
| `g` then `s` | Settings |
| `?` | the list of shortcuts |

Shortcuts without `Ctrl` or `⌘` do nothing while you type. Turn them off under your name → **Single-key shortcuts**,
or in **My account** → **Appearance**.

## How to ask the assistant

If your organisation uses it, the top bar of the organisation's pages has an **Assistant** button (`Ctrl J`, or
`⌘J`). It is not in the organisation's portal of apps: open **Organisation details** there first.

1. Click **Assistant**. A new conversation says what it can do here, with questions to ask (**Ask**) and, for owners
   and admins, tasks to do (**Do**).
2. Type a question ("How do I invite someone?") or what you need ("Give Ben the editor role in Notes"), or click a
   suggestion.
3. It answers from Matura's documentation and links the sections it read (**Checked 3 things** lists what it looked
   at). When it needs a detail, it asks with a list to choose from, such as the members called Ben; **Something
   else…** lets you type instead. A long list shows the first 50: type a name to find another. **Stop** ends an answer.
4. For a change, it shows a card that says exactly what will happen. **Nothing changes until you click the card's
   button**, which names the act (**Send invitation**, **Give access**, **Create link**…), or **Confirm**. For some
   changes, such as a sign-up link, you type the word the card asks for first. **Cancel** drops it. A card expires
   after ten minutes.

**Forms for common tasks** (owners and admins). **Invite someone**, **Give access to an app**, **Give a role
collection**, **Set up self sign-up** and **Create a workspace** open a form in the panel, from the **Do** cards, from
**Next** after an answer, or when you ask in your own words (`invite ben@acme.example as admin`). The form's fields come
from Matura, not from the model. A value the assistant filled in is tagged **Suggested**: check it. Fill in each step
and click **Continue**; **Back** keeps what you typed. The last step is the card: still nothing has changed. **Edit**
returns to the form; **Cancel** closes it ("Nothing was changed"). Forms use no model, so they also work when today's
messages are used up. No form ever asks for a password, key or secret: such things are done on their page, which the
assistant offers to open.

It can do only what you may do yourself, in the organisation that is open. Under the message box is the name of the
model it uses and **What is sent?**: what you type, and what it reads to answer (names, email addresses and roles can
be among it), goes to that model; a message that seems to hold a secret is refused, and secrets in what it reads are removed. Never type a password or secret. Your conversations are
visible to you only and are deleted after 30 days by default; delete them sooner under **History**. Changes you
confirmed show in the audit log marked **via assistant**.

## How to choose or switch organisation

If you belong to more than one organisation, you are asked which one to use.

![Sign-in page asking which organisation to use, listing two organisations](images/choose-organisation.png)

**In an app:** click the app's switch button, if it has one. Otherwise sign out and sign in again.

**In the organisation's portal of apps:** click **Organisations** at the top right, then another organisation, or
**All organisations**.

**In the organisation's pages:**

1. Click the organisation name at the top left.
2. Click another organisation, or **All organisations**.

![Organisation menu at the top left with All organisations and Create organisation](images/organisation-switcher.png)

**You should see** the same page, for the organisation you chose.

| Problem | Fix |
|---|---|
| **Not a member of this organisation** | Check which account the page names. Click **Sign in as someone else**, or ask an admin to invite this address. |
| **Organisation suspended** | Contact whoever runs the installation. |
| An organisation says it is pending deletion | An owner can restore it until the date shown. |

## How to create or leave an organisation

**Create one** (only if your installation allows it):

1. Click the organisation name at the top left, then **Create organisation**.
2. Type a name and click **Create**. You become its owner.

**Leave one:**

1. Open the organisation, then **Members**.
2. On your own line, click **Leave** and confirm.

The last owner cannot leave. Make someone else an owner first.

## How to answer a request for approval

An app can ask you before an agent does something, such as sending a report. You see "1 request is waiting for your
answer" when you open Matura, and may get a message by email.

1. Click **Answer**, or open the link in the message and sign in.
2. Read who wants to do what. What stands after "says:" is the app's own text.
3. Click **Approve** to let it happen once, or **Refuse**. If you did not expect the request, refuse it.

Nobody can answer for you. A request you do not answer runs out, often after ten minutes, and nothing happens. Your
answer is in your organisation's audit log.

## How to look after your account

**My account** in the portal shows your email, name, **Sign-in methods** and organisations.

![My account page showing email, display name, status and the person's organisations](images/my-account.png)

| To | Go to **Edit profile and security**, then |
|---|---|
| Change your name | **Personal info**, edit, **Save** |
| Change your password | **Account security** → **Signing in** → **Update** next to your password (or **Change** on the **Password** row of **Sign-in methods**) |
| See where you are signed in, or sign out elsewhere | **Account security** → **Device activity** |
| Add or remove a second factor or passkey | **Account security** → **Signing in** |
| Connect or disconnect Google or GitHub | Use **Sign-in methods** on **My account** instead ([how](#how-to-connect-google-or-github-to-your-account)) |

To sign out of the portal, click your name at the bottom left, then **Sign out**.

## How to change the language

Where your installation offers Japanese, the sign-in pages and the portal follow your browser's language. To choose another,
open **My account**, go to **Appearance** and pick a **Language**. It applies to this browser. Some pages are in English only.

## How to download your data, or delete your account

1. Open **My account** and go to **Your data**.
2. **Download my data** saves a file with your profile, organisations, roles and history in Matura. What an app holds
   about you is not in it: ask the app's maker.
3. **Delete my account** asks you to type your email address. It happens at once and cannot be undone.

If you are the last owner of an organisation, you are told which. Make someone else an owner first, or delete the
organisation.

## What deleting your account erases

When your account is deleted (by you, by an operator, or by your organisation's directory), Matura removes you from
every organisation, clears your email address and name, and tells every app you used. What each app then erases depends
on what the app declared:

- Apps that marked the records that name a person erase, in each organisation you belonged to, your own records (for
  example your tokens and private conversations) and remove your name from records other people keep using (a project
  you made stays, without your name). Records of other people and of other organisations are not touched. Your own
  entry in an app's list of people (your name and address there) is cleared too, also when every organisation you
  used the app in is itself being deleted.
- Other apps erase you with their own code when Matura tells them.
- Text that mentions you by name, such as a comment someone typed, cannot be found this way and stays. Ask the
  organisation's owner or the app maker if you need it removed.

The operator can see, per app, whether the erasure finished.
