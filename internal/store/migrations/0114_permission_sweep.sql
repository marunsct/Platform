-- SPDX-License-Identifier: Apache-2.0
-- When the permission sync next looks through the OpenFGA store for what apps wrote about deleted organisations.
--
-- sweep_due is set when an organisation is deleted and cleared by the pass that follows; swept_at is when the last pass
-- ended. One pass serves every organisation deleted before it. An older maturad ignores the columns: it looks through
-- the store for each deleted organisation at once.
ALTER TABLE fga_state
    ADD COLUMN IF NOT EXISTS sweep_due timestamptz,
    ADD COLUMN IF NOT EXISTS swept_at  timestamptz;
