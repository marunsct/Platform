# Acme Cloud security overview — [organisation]

> **TEMPLATE.** Generated from a Matura template on 2026-10-17. Review, adapt and approve it before sharing.
> It describes how the software is built and how this installation is configured; it is not a statement that any
> control is effective or that any framework's requirements are met. Readiness score at generation:
> 73.9% (a measure of configuration gaps, not an audit result).

| | |
|---|---|
| Service | Acme Cloud at https://id.acme.example |
| Operated by | [organisation] |
| Hosting | [hosting_provider], region [hosting_region] |
| Security contact | [security_contact] |
| Document owner | [policy_owner] |

## 1. Architecture

Acme Cloud runs on Matura, an open-source identity and tenancy control plane. Sign-in is handled by Keycloak;
the Matura control plane (`maturad`) keeps organisations, members, roles, policies and the audit log in PostgreSQL;
fine-grained permissions, where used, are kept in OpenFGA. People give their password to Keycloak or to their
organisation's identity provider; applications receive signed tokens and signed webhooks.

One installation is one region: Matura does not move or copy an organisation's records between regions. An application's
own data is where that application's database is.

## 2. Identity and sign-in

- People sign in with OpenID Connect through the installation's identity provider (Keycloak).
- Multi-factor authentication (authenticator app, security key or passkey) is required by the security policy of 1 of 2 organisations. Where it is
  required, Matura's sign-in flows ask for the second factor and have people without one set one up; for people who sign
  in through their organisation's own identity provider, that provider is responsible for it. (Check `tenant-mfa`,
  which does not count personal organisations: 1 of 2 organisations.)
- Operator access to Matura takes a person's own sign-in with a second factor; a client's service account is refused. Scripts use operator tokens, which an operator makes, which reach only what their scopes name and which expire within 90 days.
- Company organisations can connect their own identity provider over OpenID Connect or SAML after verifying an email
  domain, and provision people with SCIM 2.0. When their directory deactivates or removes a person over SCIM,
  Matura does the same with the membership, except for an organisation's last owner.
- Organisations can limit session length and idle time (1 of 2 set both).
- Removing a person, deactivating them or signing them out revokes their tokens. Matura itself refuses those within
  seconds, applications within minutes: one that keeps Matura's list of revocations refreshes it every few seconds, and
  one that does not, or that missed the change, accepts a token until it expires (five minutes after it was issued, with
  the settings Matura ships).
- Invitations can be restricted to email domains an organisation lists (1 of 2
  do), and its members' use of Matura's portal and API to network ranges (1 of 2 do).

## 3. Authorisation and isolation

- In Matura's own database, organisations' records carry the organisation's id, and PostgreSQL row-level security is
  forced on the tables that hold them (check `install-database-role`: pass).
- An application's rows are the application's to protect. Matura can check the databases of applications registered for
  it (check `install-app-isolation`: fail); it does not stand between an application and
  its database.
- Roles are assigned per organisation and per application; an admin cannot make, change or remove an owner.
- Installation operators open an organisation's own administration (members, workspaces, role assignments) only with
  read-only support access lasting at most eight hours, which an owner approves unless the organisation allowed it
  without approval or turned it off. The organisation's audit log records each request and decision, and its owners and
  admins see how often the access was used. Without it, operators can read and change the organisation's own record (such
  as its name, status, plan and security policy), read its audit log, manage people's accounts and see which
  organisations an account belongs to, and export an application's rows for the organisation where that export is set up.
- Owners and admins can run access reviews. For the installation as a whole, the record on 2026-10-17 said:
  no access review recorded.

## 4. AI agents

Agents act under their own identity, with the permissions they were granted and, where it is asked for, each person's
consent; an organisation can name an accountable owner for each. The changes agents make in Matura, and the oversight
decisions applications report, are recorded in the audit log and kept for at least six months while the organisation has
agents. What an agent does inside an application is the application's to record. (Checks `tenant-agent-accountability`:
not-applicable, `tenant-agent-oversight`: not-applicable.)

## 5. Encryption

- In transit: the service's address is https://id.acme.example (check `install-tls`, that this address uses HTTPS:
  pass). Connections between the parts of the installation: [internal_encryption].
- At rest: secrets kept by the control plane (identity-provider credentials, webhook and audit-sink secrets) are
  sealed with AES-256-GCM under a key-encryption key held [kek_location] (check `install-kek`: pass).
- Matura seals the secrets it keeps for an organisation, and its export bundles, under keys of that organisation's own, which its owners can rotate. When the organisation's deletion finishes, its keys are destroyed and the running installation can no longer open what they sealed; a backup taken earlier still can, until it expires. (Check `install-tenant-keys`: pass.)
- Bringing an organisation's own key from a cloud key service or Vault is a preview: it is off by default and has not
  been verified against live cloud accounts.
- Database storage and backups are encrypted by [storage_encryption].

## 6. Audit logging

Matura writes changes to members, roles, policies and keys, support access, exports, and requests refused for lack of
permission (repeats by one caller are limited) to hash-chained audit logs: one for the installation and one per
organisation. Sign-ins are added as Keycloak reports them. On 2026-10-17, 3 of
3 logs had passed a check in the 24 hours before. A check finds events changed or removed in place; it
does not protect against someone who controls the database and rebuilds a log in full. Exports and streamed events
carry the hashes, so that `matura audit verify` can compare them, without asking the server, with an older copy or with
positions of the log noted elsewhere, which shows such a change.

The audit log of an organisation is kept from 90 to 730 days, as each organisation sets, then purged; 1 organisation is under legal hold, and nothing is purged from its log meanwhile. The installation's own log is kept at least 400 days.
Organisations can export their log and stream it to their own systems (1 of 2 do).

## 7. Data protection and privacy

- An organisation's owners can export what Matura holds about it, without secrets, as one bundle with a SHA-256
  checksum. An application's own data is exported separately, where the application supports it.
- Owners can delete their organisation. After a grace period Matura tells each application to delete the organisation's
  data, or deletes it itself where the application is set up for that, and waits for those whose storage it keeps track
  of; an operator can confirm in place of an application that is gone. Matura then deletes the organisation's invitations,
  directory records, domains and settings. Its audit log (until its retention ends), its usage records and the
  organisation's own entry stay, and so do people's accounts.
- Copies in backups expire after [backup_retention].
- People can export the data Matura holds about them and delete their account, unless they are the only owner of an
  organisation. In audit logs a deleted person is shown under a pseudonym; the stored record keeps their address and name
  until the log's retention ends.
- Data location: [data_location].
- Sub-processors: [subprocessors].

## 8. Resilience

Backups run [backup_frequency] and are kept for [backup_retention]. On 2026-10-17 the installation's record of
restore tests said: restore test passed on 2026-10-09 (2 recorded in the last 90 days). Recovery objectives: RPO [rpo], RTO [rto].

## 9. Vulnerability management and development

- On 2026-10-17 the installation's record of vulnerability scans said: vulnerability scan passed on 2026-10-15 (1 recorded in the last 90 days).
- Matura's source is public. [organisation] applies security releases within [patch_sla].
- Penetration testing: [pen_test].

## 10. Incidents

Incidents are handled under [organisation]'s incident response policy. Affected customers are told within
[customer_notification_window] of confirmation. Report a vulnerability to [security_contact].
