// SPDX-License-Identifier: Apache-2.0

package store

import (
	"testing"
	"time"
)

// TestPeriodStart: periods are calendar months and days in UTC, whatever zone a time is given in.
func TestPeriodStart(t *testing.T) {
	// 1 March 00:30 in UTC+1 is still February in UTC
	at := time.Date(2026, 3, 1, 0, 30, 0, 0, time.FixedZone("CET", 3600))
	for period, want := range map[string]time.Time{
		"month": time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
		"":      time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
		"day":   time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC),
		"total": time.Unix(0, 0).UTC(),
	} {
		if got := periodStart(period, at); !got.Equal(want) {
			t.Errorf("%q: %s, want %s", period, got, want)
		}
	}
}
