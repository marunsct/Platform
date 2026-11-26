-- SPDX-License-Identifier: Apache-2.0
-- Why a tenant was suspended before it was deleted: status_reason shows the deletion's reason while the deletion is
-- pending, and a restore that returns the tenant to suspended brings this one back. NULL for tenants already pending
-- deletion when this ran, which keep the reason they show.
ALTER TABLE tenant ADD COLUMN restore_reason text;
