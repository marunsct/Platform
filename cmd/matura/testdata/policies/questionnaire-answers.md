# Security questionnaire answer bank — [organisation]

> **TEMPLATE.** Generated from a Matura template on 2026-10-17. These are draft answers to copy into a
> customer's security questionnaire after review. They describe what the software does and how this installation is
> configured; they are not a statement that any control is effective or that any framework's requirements are met.
> The questionnaires themselves are not reproduced here: answers are grouped by the CSA CAIQ v4 domains and by the
> topics SIG Lite covers, so you can find the answer for a question in front of you. Answers marked
> **organisational** depend on how [organisation] works and must be written by you.

## Part A — CSA CAIQ v4, by CCM v4 domain

| Domain | Draft answer |
|---|---|
| A&A Audit and assurance | Readiness checks run against the live installation (73.9% on 2026-10-17); results can be exported as OSCAL assessment results. Independent audits: [independent_audits] (**organisational**). |
| AIS Application and interface security | Calls to Matura's API, other than health checks and a few public look-ups (such as an invitation's preview), need an access token or a credential of an application, directory or script, and are authorised per organisation and role. Webhooks are signed. Matura's source is public. Penetration testing: [pen_test] (**organisational**). |
| BCR Business continuity and resilience | Backups run [backup_frequency]; the record of restore tests on 2026-10-17: restore test passed on 2026-10-09 (2 recorded in the last 90 days). RPO [rpo], RTO [rto] (**organisational**). |
| CCC Change control | Matura has a changelog, and its database migrations are applied in order. Change approval: [change_process] (**organisational**). |
| CEK Cryptography, encryption and key management | Address https://id.acme.example; check that it uses HTTPS: pass. Between the parts of the installation: [internal_encryption] (**organisational**). Stored secrets are sealed with AES-256-GCM under a key-encryption key held [kek_location] (pass). Matura seals the secrets it keeps for an organisation, and its export bundles, under keys of that organisation's own, which its owners can rotate. When the organisation's deletion finishes, its keys are destroyed and the running installation can no longer open what they sealed; a backup taken earlier still can, until it expires. Customer-managed keys (AWS KMS, Google Cloud KMS, Azure Key Vault, Vault Transit) are a preview: off by default and not verified against live cloud accounts. |
| DCS Datacenter security | Hosted on [hosting_provider] in [hosting_region]; physical security is the provider's (**organisational**). |
| DSP Data security and privacy | An organisation's owners and people themselves can export what Matura holds about them. After a grace period, deleting an organisation tells each application to delete its data (or deletes it, where the application is set up for that) and deletes the organisation's records in Matura, except its audit log until its retention ends, its usage records and its own entry. Copies in backups expire after [backup_retention]. One installation is one region: Matura does not move or copy an organisation's records between regions; an application's own data is where that application's database is. Data location [data_location]; sub-processors [subprocessors] (**organisational**). |
| GRC Governance, risk and compliance | Policies: [policy_set], owned by [policy_owner] (**organisational**). |
| HRS Human resources | Background checks, training and confidentiality agreements: [hr_controls] (**organisational**). |
| IAM Identity and access management | Sign-in with OpenID Connect through the installation's identity provider (Keycloak). MFA is required by the security policy of 1 of 2 organisations. Operator access to Matura takes a person's own sign-in with a second factor; a client's service account is refused. Scripts use operator tokens, which an operator makes, which reach only what their scopes name and which expire within 90 days. Available to organisations: SSO (OIDC, SAML) after domain verification and SCIM 2.0 provisioning (companies), session limits, role-based permissions, access reviews (completed in the last 92 days: 1 of 2 organisations). A removed person's tokens are refused by Matura within seconds and by applications within minutes. Operators open an organisation's members and role assignments only with read-only support access of at most eight hours, approved by an owner unless the organisation allowed it without approval; without it they can read its audit log, change its status, plan and security policy, manage accounts, and export an application's rows where that export is set up. |
| IPY Interoperability and portability | Export of what Matura holds about an organisation as a single bundle; standard protocols (OpenID Connect, SAML, SCIM 2.0, signed webhooks); Matura is open source. |
| IVS Infrastructure and virtualisation security | Runs on Kubernetes or containers on [hosting_provider]; network segmentation: [network_controls] (**organisational**). |
| LOG Logging and monitoring | Hash-chained audit logs for the installation and each organisation; on 2026-10-17, 3 of 3 had passed a check in the 24 hours before. Organisations can stream their log to their own systems (1 of 2 do). Check that metrics are exported: pass. |
| SEF Security incident management | Incident response policy; customers told within [customer_notification_window] (**organisational**). Audit log exports serve as evidence. |
| STA Supply chain and transparency | Matura is under the Apache License 2.0. The record of vulnerability scans on 2026-10-17: vulnerability scan passed on 2026-10-15 (1 recorded in the last 90 days). Sub-processors [subprocessors]. |
| TVM Threat and vulnerability management | The record of vulnerability scans on 2026-10-17: vulnerability scan passed on 2026-10-15 (1 recorded in the last 90 days). Security patches applied within [patch_sla] (**organisational**). |
| UEM Universal endpoint management | Staff endpoints: [endpoint_controls] (**organisational**). |

## Part B — SIG Lite topics

| Topic | Draft answer |
|---|---|
| Access control | See CAIQ IAM above. Shared accounts are not allowed (**organisational**). An admin cannot make, change or remove an owner. A person removed by an admin or over SCIM is refused by Matura within seconds and by applications within minutes. |
| Application security | See CAIQ AIS. In Matura's own database, row-level security is forced on the tables that hold organisations' records (check: pass). An application's rows are the application's to protect; check of the applications registered for it: fail. |
| Business resiliency | See CAIQ BCR. |
| Cloud hosting | [hosting_provider], [hosting_region]. |
| Compliance management | Readiness report and OSCAL export; independent audits: [independent_audits]. |
| Data and information management | Encryption as in CAIQ CEK; export and deletion as in DSP; the audit log of an organisation is kept from 90 to 730 days, as each organisation sets, then purged; 1 organisation is under legal hold, and nothing is purged from its log meanwhile. While an organisation has AI agents, its log is kept at least six months. |
| AI and automated agents | Agents have their own identity, the permissions they were granted and optional per-person consent. Checks: every agent has an accountable person (not-applicable); human oversight was recorded in the last 90 days (not-applicable). |
| Incident management | See CAIQ SEF. |
| Network security | HTTPS on the public address (pass); optional IP allow-lists per organisation for Matura's portal and API (1 of 2 set one). Other controls: [network_controls]. |
| Privacy | See CAIQ DSP. |
| Threat management | See CAIQ TVM. |
| Third-party management | Sub-processors [subprocessors]; vendor review: [vendor_review] (**organisational**). |
| Human resources and physical security | See CAIQ HRS and DCS. |
| Policies and procedures | [policy_set]. |
