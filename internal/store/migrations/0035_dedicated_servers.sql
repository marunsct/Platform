-- SPDX-License-Identifier: Apache-2.0
-- Dedicated database servers (docs/spec/02-technical-specification.md §7.1). A dedicated plan asks for a server of
-- the tenant's own; a placement keeps what its plan said when it was requested, and waits for an operator to assign
-- the server.
ALTER TABLE plan ADD COLUMN dedicated boolean NOT NULL DEFAULT false;
ALTER TABLE placement ADD COLUMN dedicated boolean NOT NULL DEFAULT false;
