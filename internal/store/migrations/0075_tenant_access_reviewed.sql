-- SPDX-License-Identifier: Apache-2.0
-- "Keep all" on the review after the change to access only through roles (docs/review/2026-11-30-portals-roles-
-- linking.md §2.5, screen R4): when an owner or admin decided to keep the grants the earlier rules probably made.
-- From then on the organisation has nothing left to review (tenant access.to_review is 0) and the notice goes.
--
-- Numbered 0075, below 0090, like 0072 to 0074: Migrate applies every file schema_migrations does not list. A nullable
-- column with no default: nothing is rewritten, and the previous maturad never names it.
ALTER TABLE tenant ADD COLUMN access_reviewed_at timestamptz;
