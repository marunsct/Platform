-- SPDX-License-Identifier: Apache-2.0
-- Stop in the assistant's panel ends the running answer, whichever replica runs it: the request marks the turn's lease,
-- and the replica that holds it ends its request to the model and stores what there is.
--
-- A constant default: no table rewrite. A maturad from before this migration never writes the column and does not read
-- it: during a rolling upgrade an answer that it runs goes on to its end, as before.
ALTER TABLE assistant_turn_lease ADD COLUMN stop_requested boolean NOT NULL DEFAULT false;
