-- SPDX-License-Identifier: Apache-2.0
-- What a deleted tenant leaves behind (docs/spec/02-technical-specification.md §5.3). When the purger finishes a
-- tenant it deletes the rows that identify its people or claim a shared name (its domains, SCIM directory,
-- invitations, access reviews…) in the same transaction. Its SSO connection is different: the identity provider in
-- Keycloak goes first, which a transaction cannot do, so the row is marked here and the purger removes both.
ALTER TABLE tenant_sso ADD COLUMN remove_idp_at timestamptz;
CREATE INDEX tenant_sso_remove_idp ON tenant_sso (remove_idp_at) WHERE remove_idp_at IS NOT NULL;

-- Usage events are deleted once they are older than MATURA_USAGE_RETENTION (§22.2), oldest first. The index is
-- built under a lock that holds back usage reporting for as long as the build takes.
CREATE INDEX usage_event_occurred ON usage_event (occurred_at);
