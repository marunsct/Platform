# Matura user guide

Matura adds sign-in, organisations, roles and security features to your apps. You run it on your own machines.

## Start here

| You are | Read |
|---|---|
| Trying Matura on your own computer | [Try Matura](getting-started.md) |
| Someone who was invited, or who signs in to use an app | [For members](members.md) |
| An owner or admin of an organisation | [For owners and admins](organisation-admins.md) |
| The person who runs the whole installation (the operator) | [For operators](operators.md) |
| Doing what has no portal page yet | [Doing it through the API](api-tasks.md) |
| A developer connecting an app | [For app developers](developers.md) |
| Installing Matura for real, backing it up or upgrading it | [Install and run in production](production.md) |

Stuck? See [Common problems](troubleshooting.md). A word you do not know? See the [Glossary](glossary.md).

## How the pieces fit

| Piece | What it does | Address on a test machine |
|---|---|---|
| Portal | The web pages where you manage people and apps | http://localhost:6001/portal/ |
| Sign-in pages (Keycloak) | Passwords, second factors, passkeys | http://localhost:6002 |
| Test mailbox (Mailpit) | Shows every email. Only on a test machine | http://localhost:6003 |

An **installation** is one running copy of Matura. It holds **organisations** (your customers or teams).
An organisation has **members**. Members use **apps**, and each member holds a **role** in each app.

> Matura 1.0 is not released yet. You build it from source. See the [project status](../../README.md).

For deeper detail, each page links to the [technical guides](../guide/README.md). You do not need them to follow this guide.
