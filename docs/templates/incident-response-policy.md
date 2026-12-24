# Incident response policy — {{organisation}}

> **TEMPLATE.** Generated from a Matura template on {{generated_at}}. Review, adapt and approve it before use; it is
> not a statement that any control is effective or that any framework's requirements are met.

| | |
|---|---|
| Owner | {{policy_owner}} |
| Approved by | {{approver}} |
| Effective from | {{effective_date}} |
| Review | {{review_cycle}} |
| Applies to | {{product_name}} at {{public_url}} |

## 1. Reporting

Anyone who suspects a security incident reports it at once to {{incident_contact}}. Customers and researchers
report to the same address.

## 2. Severities

| Severity | Meaning | First response |
|---|---|---|
| 1 | personal or customer data exposed, or the service down for everyone | {{sev1_response}} |
| 2 | a security control failing, or one organisation affected | {{sev2_response}} |
| 3 | a weakness with no sign of use | next working day |

## 3. Roles

- **Incident lead** ({{incident_lead}}): runs the response and decides severity.
- **Communications** ({{communications_lead}}): customers, regulators and staff.
- **Scribe**: keeps the timeline.

## 4. Steps

1. **Contain**: deactivate affected accounts (`PATCH /admin/v1/users/{uid}`), revoke application secrets
   (`DELETE /admin/v1/apps/{slug}/secrets/{id}`), have an organisation's owner narrow its IP allow-list, rotate keys. An
   application may accept a deactivated person's token until it expires, minutes later.
2. **Investigate**: export the affected audit logs (an organisation's owner or admin:
   `GET /v1/tenants/{tid}/audit/export`; the installation's: `GET /admin/v1/audit/export`) and verify them
   (`audit:verify?full=true`) before relying on them. A check finds events changed or removed in place, not a log that
   someone in control of the database rebuilt in full: compare with a streamed or exported copy. On {{generated_at}},
   {{audit_chains_verified}} of {{audit_chains}} logs had passed a check in the 24 hours before.
3. **Recover**: restore from backup if data was changed. On {{generated_at}} the installation's record said:
   {{restore_test}}.
4. **Notify**: after a personal data breach the controller notifies the supervisory authority without undue delay and,
   where feasible, within 72 hours of becoming aware, unless a risk to people is unlikely (GDPR Art. 33), and tells the
   people affected when the risk to them is high (Art. 34). Processors tell their controllers without undue delay.
5. **Review**: a blameless review within {{review_window}}, with actions tracked to closure.

## 5. Records

Every incident is recorded with its timeline, impact, decisions and actions, and kept for {{record_retention}}.
