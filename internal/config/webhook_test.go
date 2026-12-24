// SPDX-License-Identifier: Apache-2.0

package config

import (
	"testing"
	"time"
)

// TestWebhookGiveUp: how long an event is retried at a webhook has a default and bounds.
func TestWebhookGiveUp(t *testing.T) {
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	t.Setenv("MATURA_DATABASE_URL", "postgres://app@db/matura")
	for in, want := range map[string]time.Duration{"": 24 * time.Hour, "1h": time.Hour, "72h": 72 * time.Hour,
		"720h": 720 * time.Hour, "59m": 0, "721h": 0, "3d": 0, "off": 0} {
		t.Setenv("MATURA_WEBHOOK_GIVE_UP", in)
		c, err := FromEnv()
		if (err == nil) != (want != 0) || (err == nil && c.WebhookGiveUp != want) {
			t.Errorf("%q: %s %v, want %s", in, c.WebhookGiveUp, err, want)
		}
	}
}
