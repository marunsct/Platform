-- SPDX-License-Identifier: Apache-2.0
-- A person's consent to an agent names permissions app by app (technical specification §20.5).
--
-- app_permissions is {"<app slug>": ["permission", …]}: in each app the agent may do only what its entry says, and
-- nothing in an app without one. NULL, as in every row from before, keeps the meaning a row has had: permissions
-- applies in every app, and NULL there allows everything both may do. A row with app_permissions has an empty
-- permissions, so that a maturad that does not read the new column allows nothing under it rather than too much.
--
-- A nullable column without a default: no table is rewritten.
ALTER TABLE agent_consent ADD COLUMN app_permissions jsonb;

-- The purger removes from Keycloak the clients of deleted organisations' agents, and empties client_uuid when one is
-- gone. The index holds deleted agents only. Where very many agents were deleted, create it before the upgrade under
-- the same name with CREATE INDEX CONCURRENTLY.
CREATE INDEX IF NOT EXISTS agent_client_left ON agent (tenant_id) WHERE status = 'deleted' AND client_uuid <> '';
