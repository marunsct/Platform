-- SPDX-License-Identifier: Apache-2.0
-- SSO connections that change in place (docs/spec/02-technical-specification.md §17).

-- jit: signing in through the identity provider makes the person a member (just-in-time). Off, only people who are
-- already active members get in.
ALTER TABLE tenant_sso ADD COLUMN jit boolean NOT NULL DEFAULT true;

-- SAML: when the identity provider's signing certificate (the last of them to expire) stops being valid, read at
-- import, and when the owners were told it is about to.
ALTER TABLE tenant_sso ADD COLUMN certificate_expires_at timestamptz;
ALTER TABLE tenant_sso ADD COLUMN certificate_warned_at timestamptz;
CREATE INDEX tenant_sso_certificate ON tenant_sso (certificate_expires_at)
    WHERE certificate_expires_at IS NOT NULL AND certificate_warned_at IS NULL;

-- Verified domains are checked again every 30 days, oldest check first.
CREATE INDEX tenant_domain_recheck ON tenant_domain (last_checked_at) WHERE verified_at IS NOT NULL;
