// SPDX-License-Identifier: Apache-2.0

package readiness

import (
	"strings"
	"testing"
	"time"
)

// TestSSOIdentityProviderControl (B5, B13): a SAML signing certificate that expires within 30 days, or has expired,
// fails the control, as does a verified domain whose record was not found at its last check; a tenant with neither a
// certificate nor a failing check is not counted.
func TestSSOIdentityProviderControl(t *testing.T) {
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	for _, tc := range []struct {
		name    string
		expires *time.Time
		domains []string
		want    Status
		says    string
	}{
		{"nothing to watch", nil, nil, NotApplicable, "no SAML signing certificate"},
		{"valid for long", at(90 * 24 * time.Hour), nil, Pass, "valid until 2027-01-15"},
		{"expires soon", at(10 * 24 * time.Hour), nil, Fail, "expires on 2026-10-27"},
		{"expired", at(-24 * time.Hour), nil, Fail, "expired on 2026-10-16"},
		{"domain record gone", nil, []string{"acme.test"}, Fail, "acme.test was not found"},
	} {
		f := prodFacts()
		f.Tenants[0].SSOCertificateExpiresAt, f.Tenants[0].DomainsFailingCheck = tc.expires, tc.domains
		got := byID(Evaluate(f))["tenant-sso-identity-provider"]
		if len(got.Tenants) != 1 || got.Tenants[0].Status != tc.want || !strings.Contains(got.Tenants[0].Evidence, tc.says) {
			t.Errorf("%s: %+v", tc.name, got.Tenants)
		}
	}
}
