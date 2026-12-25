-- SPDX-License-Identifier: Apache-2.0
-- What an agent did, for its organisation's admins (technical specification §20.7).
--
-- last_token_at is when the agent last got a token, its own or one for a person, to within five minutes: it is written
-- no more often. It is no change of the agent, whose version and updated_at stay.
ALTER TABLE agent ADD COLUMN last_token_at timestamptz;

-- at_matura: the person answered at Matura, signed in; otherwise the record is an app's word. A maturad without the
-- column leaves it false.
ALTER TABLE agent_oversight ADD COLUMN at_matura boolean NOT NULL DEFAULT false;
CREATE INDEX agent_oversight_agent ON agent_oversight (tenant_id, agent_id, occurred_at);
