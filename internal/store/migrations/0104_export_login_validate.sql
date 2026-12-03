-- SPDX-License-Identifier: Apache-2.0
-- The second half of 0104: validating takes a lock that lets reads and writes carry on during the scan, in a
-- transaction of its own after the one that made the constraint has committed.
ALTER TABLE app_data_login VALIDATE CONSTRAINT app_data_login_purpose_check;
