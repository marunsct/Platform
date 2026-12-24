# Access control policy — {{organisation}}

> **TEMPLATE.** Generated from a Matura template on {{generated_at}}. Review, adapt and approve it before use; it is
> not a statement that any control is effective or that any framework's requirements are met.

| | |
|---|---|
| Owner | {{policy_owner}} |
| Approved by | {{approver}} |
| Effective from | {{effective_date}} |
| Review | {{review_cycle}} |
| Applies to | {{product_name}} at {{public_url}} and the people who use or operate it |

## 1. Purpose

Access to {{product_name}} and the data in it is given only to people who need it, at the least privilege their work
needs, and taken away when they no longer do.

## 2. Sign-in

- People sign in with {{sign_in_method}}. Shared accounts are not allowed.
- Multi-factor authentication is {{mfa_requirement}} (installation check `tenant-mfa`: {{control_tenant_mfa}}).
- An organisation can limit how long a session lasts and how long it may be idle; {{tenants_session_limits}} of
  {{tenants}} organisations set both limits. Where one is not set, the installation's default applies.
- {{operator_sign_in}}

## 3. Granting access

- Organisations add people by invitation, by a sign-up link, or through their own identity provider or directory where
  they connected one. {{tenants_domain_restricted}} of {{tenants}} organisations accept invitations only to email
  domains they listed.
- Each person gets the lowest role that lets them do their work. Owner and admin roles are given only to people
  responsible for the organisation's account.
- {{tenants_ip_allowlist}} of {{tenants}} organisations limit the network addresses from which their members may use
  Matura's portal and API. The limit does not cover the applications.
- Installation operator access is approved by {{policy_owner}} and recorded.

## 4. Changes and removal

- Matura refuses a removed or deactivated member within seconds, applications within minutes: one that keeps Matura's list
  of revocations refreshes it every few seconds, and one that does not, or that missed the change, accepts a token until
  it expires (five minutes after it was issued, with the settings Matura ships).
- An application sees a changed role at the latest with the person's next token.
- Role changes and removals are recorded in the organisation's hash-chained audit log.
- When someone leaves, their access is removed within {{leaver_sla}}.

## 5. Reviews

- Operators, organisation owners and admins are reviewed at least {{access_review_cycle}}. On {{generated_at}} the
  installation's record said: {{access_review}}.
- Reviews are recorded as evidence (`POST /admin/v1/evidence`, kind `access-review`).

## 6. Logging

Matura writes changes to members, roles, policies and keys, what operators change, and requests refused for lack of
permission (repeats by one caller are limited) to hash-chained audit logs, one per organisation and one for the
installation; sign-ins are added as Keycloak reports them. On {{generated_at}}, {{audit_chains_verified}} of
{{audit_chains}} logs had passed a check in the 24 hours before. The audit log of an organisation is
{{audit_retention}}. The installation's own log is kept at least 400 days. {{tenants_audit_streaming}} of {{tenants}}
organisations stream their audit log to their own systems.

## 7. Exceptions

Exceptions are approved in writing by {{policy_owner}}, time-limited and reviewed with this policy.
