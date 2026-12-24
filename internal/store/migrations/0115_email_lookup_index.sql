-- SPDX-License-Identifier: Apache-2.0
-- Mail by address. Until this commits no mail can be queued. The table keeps 30 days; on a large installation, create
-- the index beforehand with CREATE INDEX CONCURRENTLY and the same name and column (docs/guide/upgrade.md): this file
-- then finds it and does nothing.
CREATE INDEX IF NOT EXISTS email_outbox_to_lower ON email_outbox (to_lower);
