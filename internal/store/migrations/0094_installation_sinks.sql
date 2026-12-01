-- SPDX-License-Identifier: Apache-2.0
-- Streaming the installation's own audit log (docs/review/2026-11-29-backend.md E6): a destination with no tenant
-- takes the installation chain. The row-level security policy, tenant_id = matura_current_tenant() OR
-- matura_is_operator(), already admits such rows in operator scope only: a NULL tenant_id never equals a tenant.
--
-- The previous maturad never sees these rows during a rolling upgrade: it looks destinations up by tenant, and its
-- streamer only takes a destination whose tenant's chain has news, which a NULL tenant never has.
ALTER TABLE audit_sink ALTER COLUMN tenant_id DROP NOT NULL;
