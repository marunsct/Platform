-- SPDX-License-Identifier: Apache-2.0
-- What was in force when an organisation's deletion began (ADR 0012 §18, review H4): the hash of the service's data
-- map and the check login registered at that moment. While these are set, an app's claim that it deleted the data
-- finishes the binding only after a check with a tested login against a map a person approved; removing the login or
-- the map later holds the deletion instead of finishing it unchecked.
--
-- Two nullable columns: an older maturad never names them and works beside them during a rolling upgrade (it
-- finishes an app's claim at once, unchecked, as it always did).

ALTER TABLE binding ADD COLUMN data_map_hash text;
ALTER TABLE binding ADD COLUMN data_check_login uuid; -- no reference: the login may be removed, the record stays
