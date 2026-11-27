-- SPDX-License-Identifier: Apache-2.0
-- Who records a database is asked by the drift pass of every database-mode binding, hourly, and when such storage is
-- dropped (docs/spec/02-technical-specification.md §7.1). The index is built under a lock that blocks writes to binding:
-- about a second per million rows.
CREATE INDEX binding_database ON binding (database_name)
    WHERE manager = 'platform' AND database_name IS NOT NULL;
