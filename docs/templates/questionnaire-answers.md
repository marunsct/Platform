# Security questionnaire answer bank — {{organisation}}

> **TEMPLATE.** Generated from a Matura template on {{generated_at}}. These are draft answers to copy into a
> customer's security questionnaire after review. They describe what the software does and how this installation is
> configured; they are not a statement that any control is effective or that any framework's requirements are met.
> The questionnaires themselves are not reproduced here: answers are grouped by the CSA CAIQ v4 domains and by the
> topics SIG Lite covers, so you can find the answer for a question in front of you. Answers marked
> **organisational** depend on how {{organisation}} works and must be written by you.

## Part A — CSA CAIQ v4, by CCM v4 domain

| Domain | Draft answer |
|---|---|
| A&A Audit and assurance | Readiness checks run against the live installation ({{readiness_score}} on {{generated_at}}); results can be exported as OSCAL assessment results. Independent audits: {{independent_audits}} (**organisational**). |
| AIS Application and interface security | Calls to Matura's API, other than health checks and a few public look-ups (such as an invitation's preview), need an access token or a credential of an application, directory or script, and are authorised per organisation and role. Webhooks are signed. Matura's source is public. Penetration testing: {{pen_test}} (**organisational**). |
| BCR Business continuity and resilience | Backups run {{backup_frequency}}; the record of restore tests on {{generated_at}}: {{restore_test}}. RPO {{rpo}}, RTO {{rto}} (**organisational**). |
| CCC Change control | Matura has a changelog, and its database migrations are applied in order. Change approval: {{change_process}} (**organisational**). |
| CEK Cryptography, encryption and key management | Address {{public_url}}; check that it uses HTTPS: {{control_install_tls}}. Between the parts of the installation: {{internal_encryption}} (**organisational**). Stored secrets are sealed with AES-256-GCM under a key-encryption key held {{kek_location}} ({{control_install_kek}}). {{tenant_keys}} Customer-managed keys (AWS KMS, Google Cloud KMS, Azure Key Vault, Vault Transit) are a preview: off by default and not verified against live cloud accounts. |
| DCS Datacenter security | Hosted on {{hosting_provider}} in {{hosting_region}}; physical security is the provider's (**organisational**). |
| DSP Data security and privacy | An organisation's owners and people themselves can export what Matura holds about them. After a grace period, deleting an organisation tells each application to delete its data (or deletes it, where the application is set up for that) and deletes the organisation's records in Matura, except its audit log until its retention ends, its usage records and its own entry. Copies in backups expire after {{backup_retention}}. One installation is one region: Matura does not move or copy an organisation's records between regions; an application's own data is where that application's database is. Data location {{data_location}}; sub-processors {{subprocessors}} (**organisational**). |
| GRC Governance, risk and compliance | Policies: {{policy_set}}, owned by {{policy_owner}} (**organisational**). |
| HRS Human resources | Background checks, training and confidentiality agreements: {{hr_controls}} (**organisational**). |
| IAM Identity and access management | Sign-in with {{sign_in_method}}. MFA is {{mfa_requirement}}. {{operator_sign_in}} Available to organisations: SSO (OIDC, SAML) after domain verification and SCIM 2.0 provisioning (companies), session limits, role-based permissions, access reviews (completed in the last 92 days: {{control_tenant_access_review}}). A removed person's tokens are refused by Matura within seconds and by applications within minutes. Operators open an organisation's members and role assignments only with read-only support access of at most eight hours, approved by an owner unless the organisation allowed it without approval; without it they can read its audit log, change its status, plan and security policy, manage accounts, and export an application's rows where that export is set up. |
| IPY Interoperability and portability | Export of what Matura holds about an organisation as a single bundle; standard protocols (OpenID Connect, SAML, SCIM 2.0, signed webhooks); Matura is open source. |
| IVS Infrastructure and virtualisation security | Runs on Kubernetes or containers on {{hosting_provider}}; network segmentation: {{network_controls}} (**organisational**). |
| LOG Logging and monitoring | Hash-chained audit logs for the installation and each organisation; on {{generated_at}}, {{audit_chains_verified}} of {{audit_chains}} had passed a check in the 24 hours before. Organisations can stream their log to their own systems ({{tenants_audit_streaming}} of {{tenants}} do). Check that metrics are exported: {{control_install_metrics}}. |
| SEF Security incident management | Incident response policy; customers told within {{customer_notification_window}} (**organisational**). Audit log exports serve as evidence. |
| STA Supply chain and transparency | Matura is under the Apache License 2.0. The record of vulnerability scans on {{generated_at}}: {{vulnerability_scan}}. Sub-processors {{subprocessors}}. |
| TVM Threat and vulnerability management | The record of vulnerability scans on {{generated_at}}: {{vulnerability_scan}}. Security patches applied within {{patch_sla}} (**organisational**). |
| UEM Universal endpoint management | Staff endpoints: {{endpoint_controls}} (**organisational**). |

## Part B — SIG Lite topics

| Topic | Draft answer |
|---|---|
| Access control | See CAIQ IAM above. Shared accounts are not allowed (**organisational**). An admin cannot make, change or remove an owner. A person removed by an admin or over SCIM is refused by Matura within seconds and by applications within minutes. |
| Application security | See CAIQ AIS. In Matura's own database, row-level security is forced on the tables that hold organisations' records (check: {{control_install_database_role}}). An application's rows are the application's to protect; check of the applications registered for it: {{control_install_app_isolation}}. |
| Business resiliency | See CAIQ BCR. |
| Cloud hosting | {{hosting_provider}}, {{hosting_region}}. |
| Compliance management | Readiness report and OSCAL export; independent audits: {{independent_audits}}. |
| Data and information management | Encryption as in CAIQ CEK; export and deletion as in DSP; the audit log of an organisation is {{audit_retention}}. While an organisation has AI agents, its log is kept at least six months. |
| AI and automated agents | Agents have their own identity, the permissions they were granted and optional per-person consent. Checks: every agent has an accountable person ({{control_tenant_agent_accountability}}); human oversight was recorded in the last 90 days ({{control_tenant_agent_oversight}}). |
| Incident management | See CAIQ SEF. |
| Network security | HTTPS on the public address ({{control_install_tls}}); optional IP allow-lists per organisation for Matura's portal and API ({{tenants_ip_allowlist}} of {{tenants}} set one). Other controls: {{network_controls}}. |
| Privacy | See CAIQ DSP. |
| Threat management | See CAIQ TVM. |
| Third-party management | Sub-processors {{subprocessors}}; vendor review: {{vendor_review}} (**organisational**). |
| Human resources and physical security | See CAIQ HRS and DCS. |
| Policies and procedures | {{policy_set}}. |
