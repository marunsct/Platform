-- SPDX-License-Identifier: Apache-2.0
-- SSO-only (TS13): the tenant's connection can require that addresses in its verified domains sign in through its
-- identity provider. Its owners keep their own sign-in, with a second factor (break-glass).
ALTER TABLE tenant_sso ADD COLUMN sso_only boolean NOT NULL DEFAULT false;
