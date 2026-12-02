// SPDX-License-Identifier: Apache-2.0

package ratelimit

import (
	"strconv"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := New(Limit{Rate: 2, Burst: 3})
	l.now = func() time.Time { return now }
	take := func(key string, want bool) time.Duration {
		t.Helper()
		ok, retry := l.Take(key)
		if ok != want {
			t.Fatalf("Take(%s) = %v, want %v", key, ok, want)
		}
		return retry
	}
	for range 3 {
		take("a", true)
	}
	if retry := take("a", false); retry != 500*time.Millisecond {
		t.Fatalf("retry after %v", retry)
	}
	take("b", true) // keys are separate
	now = now.Add(500 * time.Millisecond)
	take("a", true)
	take("a", false)
	l.Return("a")
	take("a", true)
	now = now.Add(time.Hour)
	for range 3 { // never more than the burst
		take("a", true)
	}
	take("a", false)

	// idle keys are forgotten, and busy ones cannot grow the map past its bound
	for i := range 2 * maxKeys {
		take(strconv.Itoa(i), true)
	}
	if len(l.buckets) > maxKeys {
		t.Fatalf("%d buckets", len(l.buckets))
	}
	now = now.Add(time.Hour)
	take("c", true)
	if len(l.buckets) != 1 {
		t.Fatalf("%d buckets after an idle hour", len(l.buckets))
	}

	var off *Limiter = New(Limit{})
	if ok, _ := off.Take("a"); !ok || off != nil {
		t.Fatal("no limit refused")
	}
	off.Return("a")
}

func TestParse(t *testing.T) {
	if l, err := Parse("0.5:20"); err != nil || l != (Limit{Rate: 0.5, Burst: 20}) {
		t.Fatal(l, err)
	}
	if l, err := Parse("OFF"); err != nil || l != (Limit{}) {
		t.Fatal(l, err)
	}
	for _, bad := range []string{"", "10", "10:", ":5", "0:5", "-1:5", "1:0", "NaN:5", "Inf:5", "1:2:3", "fast"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
