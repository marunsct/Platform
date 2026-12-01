-- SPDX-License-Identifier: Apache-2.0
-- Validates the checks 0091 added NOT VALID, in a transaction of its own (CONTRIBUTING.md, migrations): the scan takes
-- a lock that lets writes go on. Every row passes: the checks they replace were narrower and validated.
ALTER TABLE assistant_message VALIDATE CONSTRAINT assistant_message_role_check;
ALTER TABLE assistant_message VALIDATE CONSTRAINT assistant_message_origin_check;
