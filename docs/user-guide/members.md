# For members

You use apps that sign you in through Matura. This page covers joining, signing in and looking after your account.

- [How to accept an invitation](#how-to-accept-an-invitation)
- [How to join with a sign-up link](#how-to-join-with-a-sign-up-link)
- [How to create an account without an invitation](#how-to-create-an-account-without-an-invitation)
- [How to sign in](#how-to-sign-in)
- [How to sign in with Google or GitHub](#how-to-sign-in-with-google-or-github)
- [How to reset a forgotten password](#how-to-reset-a-forgotten-password)
- [How to set up a second factor](#how-to-set-up-a-second-factor)
- [How to remove your second factor](#how-to-remove-your-second-factor)
- [How to use a passkey](#how-to-use-a-passkey)
- [How to open your apps](#how-to-open-your-apps)
- [How to find your way in the portal](#how-to-find-your-way-in-the-portal)
- [How to ask the assistant](#how-to-ask-the-assistant)
- [How to choose or switch organisation](#how-to-choose-or-switch-organisation)
- [How to create or leave an organisation](#how-to-create-or-leave-an-organisation)
- [How to look after your account](#how-to-look-after-your-account)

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

**You should see** the organisation's home with **Your apps**. You are a member, with the roles the link gives.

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

**Connect it to your account later:** **My account** → **Edit profile and security** → **Account security** →
**Linked accounts**, then **Link account** next to Google or GitHub. Remove it the same way.

| Problem | Fix |
|---|---|
| **An account with this address exists and its address was never confirmed** | Sign in to that account with its password (**Forgot Password?** if you do not know it), confirm the address, then link Google or GitHub as above. |
| **Your GitHub account shows no email address** | Make an address public in GitHub, or sign in another way. |
| **This installation does not take new accounts** | Ask for an invitation, then use its link. |
| Refused, and your organisation requires single sign-on | Use your company's own sign-in. |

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

Your organisation's home in the portal (**Overview**, `/portal/t/<organisation>`) starts with **Your apps**: one tile
for each app you have a role in.

1. Open the portal and the organisation (the one you used last opens by itself).
2. Click an app's tile (or **Apps** in the top bar, from any page).

**You should see** the app, signed in to that organisation, without being asked which one.

- A tile marked **being set up** cannot be opened yet: the app's storage for this organisation is not ready.
- **You have no role in any app here**: ask an admin of the organisation to give you one.
- **No apps yet**: the organisation has not enabled any app.

## How to find your way in the portal

The sidebar groups the pages: **Overview**; **People** (Members, Invitations); **Access** (App access, Roles,
Workspaces, Agents); **Security** (Single sign-on, Directory sync, Audit log); **Settings**. You see only the pages
your role may use. **My account** is at the bottom, above your name.

**Search or jump to** (`Ctrl K`, or `⌘K` on a Mac, or `/`): type part of a page, an action (**Invite people**), an
app (**Open** Notes), a member's name, or another organisation, and press Enter.

| Keys | Go to |
|---|---|
| `g` then `o` | Overview |
| `g` then `m` | Members |
| `g` then `i` | Invitations |
| `g` then `a` | App access |
| `g` then `r` | Roles |
| `g` then `w` | Workspaces |
| `g` then `s` | Settings |
| `?` | the list of shortcuts |

Shortcuts without `Ctrl` or `⌘` do nothing while you type. Turn them off under your name → **Single-key shortcuts**,
or in **My account** → **Appearance**.

## How to ask the assistant

If your organisation uses it, the top bar has an **Assistant** button (`Ctrl J`, or `⌘J`).

1. Click **Assistant** and type a question ("How do I invite someone?") or what you need ("Give Ben the editor role
   in Notes").
2. It answers from Matura's documentation, and links the sections it read. It may ask you which person, role or app.
3. For a change, it shows a card saying exactly what will happen. Nothing changes until you click **Confirm**. For
   some changes you type a word shown on the card first. **Cancel** drops it.

It can do only what you may do yourself, in the organisation that is open. What you type, and what it reads to
answer, goes to the model named under **About the model**; never type a password or secret. Your conversations are
visible to you only and are deleted after 30 days by default; delete them sooner in the panel's history. Changes you confirmed
show in the audit log marked **via assistant**.

## How to choose or switch organisation

If you belong to more than one organisation, you are asked which one to use.

![Sign-in page asking which organisation to use, listing two organisations](images/choose-organisation.png)

**In an app:** click the app's switch button, if it has one. Otherwise sign out and sign in again.

**In the portal:**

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

## How to look after your account

**My account** in the portal shows your email, name and organisations.

![My account page showing email, display name, status and the person's organisations](images/my-account.png)

| To | Go to **Edit profile and security**, then |
|---|---|
| Change your name | **Personal info**, edit, **Save** |
| Change your password | **Account security** → **Signing in** → **Update** next to your password |
| See where you are signed in, or sign out elsewhere | **Account security** → **Device activity** |
| Add or remove a second factor or passkey | **Account security** → **Signing in** |
| Connect or disconnect Google or GitHub | **Account security** → **Linked accounts** |

To sign out of the portal, click your name at the bottom left, then **Sign out**.
