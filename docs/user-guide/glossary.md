# Glossary

| Word | Meaning |
|---|---|
| Admin | A member who manages people and access in one organisation. |
| App secret | A password the app's server uses to call Matura. |
| App | A program that signs its users in through Matura. |
| Audit log | A record of who changed what, built so that changes to it can be detected. |
| Binding (service) | The database, cache or queue Matura set aside for one organisation in one app. |
| Identity provider | A company's own account system, such as Okta or Microsoft Entra ID. |
| Installation | One running copy of Matura. |
| Keycloak | The sign-in server Matura uses. |
| Manifest | A file that describes an app: addresses, permissions and roles. |
| Member | A person who belongs to an organisation. |
| Operator | A person who runs the whole installation. |
| Organisation | A customer or team, with its own members and data. Also called a **tenant**. |
| Owner | A member with full control of one organisation. |
| Passkey | Sign-in with a fingerprint, face or security key instead of a password. |
| Permission | One thing a person may do in an app, such as `note.write`. |
| Plan | A set of limits for organisations. |
| Realm | Keycloak's name for one set of users. Matura's is called `matura`. |
| Recovery codes | One-time codes for when you lose your second factor. |
| Role | A named set of permissions. |
| SCIM | A standard way for an identity provider to add and remove people. |
| Second factor | A second proof of who you are, such as a code from your phone. |
| SSO (single sign-on) | Signing in with your company account. |
| Token | A short-lived, signed pass that tells an app who you are, your organisation and your permissions. |
| Webhook | A message Matura sends to an app's address when something changes. |
| Workspace | A part of an organisation, such as a team. |

## Words in the pages for owners, operators and app developers

- **Agent:** An account for an AI agent or a program, with roles of its own and a person responsible for it.
- **Data map:** The part of an app's manifest that says which tables hold an organisation's data and who deletes it.
- **Grace period:** The days between deleting an organisation and its data being removed, in which it can be restored.
- **Isolation level:** What is shown to keep organisations' data apart in an app, and on what evidence.
- **Organisation's portal:** The page where an organisation's members open their apps, Matura's or one of its own.
- **Plan limit:** The most members, workspaces, apps or invitations an organisation's plan allows.
- **Purge:** Removing a deleted organisation's data for good, after the grace period.
- **Role collection:** Roles of one or more apps that are given to people together.
- **Service account:** An account for a program, not a person. It is made on the **Agents** page.
- **Sign-up link:** A link that lets people join an organisation without an invitation.
- **Support access:** An operator's read-only view of one organisation, for a few hours, which the organisation allows.
