// SPDX-License-Identifier: Apache-2.0

package readiness

import (
	"strings"
	"testing"
	"time"
)

func TestTrustedProxiesControl(t *testing.T) {
	for _, c := range []struct {
		ranges int
		seen   int64
		want   Status
		says   string
	}{
		{0, 0, NotApplicable, "nothing shows a proxy"},
		{0, 7, Fail, "7 requests"},
		{2, 0, Pass, "2 trusted"},
		{1, 3, Pass, "3 requests"},
	} {
		f := Facts{Install: Install{TrustedProxies: c.ranges}, UntrustedForwarded: c.seen}
		got := byID(Evaluate(f))["install-trusted-proxies"]
		if got.Status != c.want || !strings.Contains(got.Evidence, c.says) {
			t.Errorf("%d ranges, %d requests: %s %q", c.ranges, c.seen, got.Status, got.Evidence)
		}
	}
}

func TestTokenLifetimeControl(t *testing.T) {
	for _, c := range []struct {
		name           string
		limit, longest time.Duration
		refused        int64
		want           Status
		says           string
	}{
		{"development sign-in", 0, 0, 0, NotApplicable, "not verified"},
		{"nothing seen", 10 * time.Minute, 0, 0, NotApplicable, "no access token"},
		{"short tokens", 10 * time.Minute, 5 * time.Minute, 0, Pass, "5m0s"},
		{"some refused", 10 * time.Minute, time.Hour, 4, Fail, "refused 4 tokens"},
		{"a long limit", time.Hour, 5 * time.Minute, 0, Fail, "SDKs"},
	} {
		in := Install{MaxTokenLifetime: c.limit,
			TokenLifetimes: func() (time.Duration, int64) { return c.longest, c.refused }}
		got := byID(Evaluate(Facts{Install: in}))["install-token-lifetime"]
		if got.Status != c.want || !strings.Contains(got.Evidence, c.says) {
			t.Errorf("%s: %s %q", c.name, got.Status, got.Evidence)
		}
	}
}
