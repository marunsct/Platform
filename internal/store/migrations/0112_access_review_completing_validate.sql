-- SPDX-License-Identifier: Apache-2.0
-- The second half of 0112: validating takes a lock that lets reads and writes carry on during the scan, in a
-- transaction of its own after the one that made the constraint has committed.
ALTER TABLE access_review VALIDATE CONSTRAINT access_review_status_check;
