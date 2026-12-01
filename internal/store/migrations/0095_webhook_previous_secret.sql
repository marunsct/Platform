-- SPDX-License-Identifier: Apache-2.0
-- Rotating a webhook endpoint's signing secret (docs/review/2026-11-29-backend.md D7): the secret it replaced keeps
-- signing beside the new one until previous_secret_expires_at, so receivers can change over without a gap. Sealed by
-- the installation's key ring under the same associated data as secret, so it is moved, never re-sealed.
--
-- New nullable columns only: the previous maturad ignores them and signs with the new secret alone.
ALTER TABLE webhook_endpoint ADD COLUMN previous_secret bytea,
    ADD COLUMN previous_secret_expires_at timestamptz;
