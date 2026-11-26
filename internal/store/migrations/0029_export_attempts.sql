-- SPDX-License-Identifier: Apache-2.0
-- How often the privacy worker has started an export. One whose worker keeps dying is given up on after a few
-- attempts instead of being retried every 15 minutes for ever.
ALTER TABLE tenant_export ADD COLUMN attempts integer NOT NULL DEFAULT 0;
