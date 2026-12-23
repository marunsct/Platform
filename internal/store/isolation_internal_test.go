// SPDX-License-Identifier: Apache-2.0

package store

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/datamap"
)

// TestIsolationJitterAndDue: each service's period is spread between 90 and 110 per cent by a fixed share of its own
// name, and a check is due when it never ran, when the map changed, or when the period has passed; one that could not
// be made is tried again within the hour.
func TestIsolationJitterAndDue(t *testing.T) {
	seen := map[float64]bool{}
	for i := 0; i < 200; i++ {
		id := uuid.New()
		j := isolationJitter(id, "main")
		if j < 0.9 || j >= 1.1 {
			t.Fatalf("jitter %v", j)
		}
		if j != isolationJitter(id, "main") {
			t.Fatal("the jitter of one service changes")
		}
		seen[j] = true
	}
	if len(seen) < 100 {
		t.Fatalf("the services are not spread: %d different shares of 200", len(seen))
	}
	id := uuid.New()
	now := time.Now()
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	every := 24 * time.Hour
	for _, c := range []struct {
		name         string
		last         *time.Time
		result, hash string
		due          bool
	}{
		{"never ran", nil, "", "", true},
		{"the map changed", ago(time.Minute), datamap.ResultPassed, "old", true},
		{"just ran", ago(time.Minute), datamap.ResultPassed, "h", false},
		{"half a period ago", ago(12 * time.Hour), datamap.ResultFindings, "h", false},
		{"a period and a tenth ago", ago(27 * time.Hour), datamap.ResultPassed, "h", true},
		{"could not be made, ten minutes ago", ago(10 * time.Minute), datamap.ResultFailed, "h", false},
		{"could not be made, an hour ago", ago(61 * time.Minute), datamap.ResultFailed, "h", true},
	} {
		if got := isolationDue(id, "main", c.last, c.result, c.hash, "h", now, every); got != c.due {
			t.Errorf("%s: due %v, want %v", c.name, got, c.due)
		}
	}
}
