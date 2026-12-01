// SPDX-License-Identifier: Apache-2.0

package readiness

import (
	"strings"
	"testing"
	"time"
)

// TestOperatorTokensControl: not applicable without tokens; passes while every live token is used; fails, naming
// them, for tokens nothing has used for 30 days, made long ago and never used included.
func TestOperatorTokensControl(t *testing.T) {
	f := prodFacts()
	if c := byID(Evaluate(f))["install-operator-tokens"]; c.Status != NotApplicable {
		t.Errorf("without tokens: %s", c.Status)
	}
	recent, old := now.Add(-2*24*time.Hour), now.Add(-40*24*time.Hour)
	f.OperatorTokens = []OperatorToken{
		{Name: "release", CreatedAt: old, LastUsedAt: &recent, ExpiresAt: now.Add(50 * 24 * time.Hour)},
		{Name: "new", CreatedAt: recent, ExpiresAt: now.Add(88 * 24 * time.Hour)},
	}
	if c := byID(Evaluate(f))["install-operator-tokens"]; c.Status != Pass || !strings.Contains(c.Evidence, "2 live") {
		t.Errorf("in use: %s %s", c.Status, c.Evidence)
	}
	f.OperatorTokens = append(f.OperatorTokens,
		OperatorToken{Name: "backups", CreatedAt: old, LastUsedAt: &old, ExpiresAt: now.Add(50 * 24 * time.Hour)},
		OperatorToken{Name: "forgotten", CreatedAt: old, ExpiresAt: now.Add(50 * 24 * time.Hour)})
	c := byID(Evaluate(f))["install-operator-tokens"]
	if c.Status != Fail || !strings.Contains(c.Evidence, `"backups" (last used`) ||
		!strings.Contains(c.Evidence, `"forgotten" (made`) || strings.Contains(c.Evidence, `"release"`) {
		t.Errorf("idle: %s %s", c.Status, c.Evidence)
	}
}
