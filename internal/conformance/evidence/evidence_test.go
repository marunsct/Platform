// SPDX-License-Identifier: Apache-2.0

package evidence

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

func valid() Details {
	return Details{App: "agentcanvas", ManifestHash: "sha256:" + strings.Repeat("a", 64), KitVersion: "1.1.0",
		Build: "sha256:abc123", Time: now.Add(-time.Minute),
		Checks: []Check{{"auth/projects/valid-token", "pass"}, {"probe/projects/swapped-tenant-list", "fail"},
			{"revocation/refused", "skipped"}},
		Passed: 1, Failed: 1, Skipped: 1}
}

func parse(t *testing.T, d Details, passed bool) error {
	t.Helper()
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Parse(raw, passed, now)
	return err
}

func TestParse(t *testing.T) {
	if err := parse(t, valid(), false); err != nil {
		t.Fatalf("a valid record: %v", err)
	}
	cases := []struct {
		name   string
		edit   func(*Details)
		passed bool
		want   string
	}{
		{"no app", func(d *Details) { d.App = "" }, false, "app"},
		{"app is not a slug", func(d *Details) { d.App = "Agent Canvas" }, false, "app"},
		{"bad hash", func(d *Details) { d.ManifestHash = "abc" }, false, "manifest_hash"},
		{"bad registered hash", func(d *Details) { d.RegisteredHash = "sha256:xyz" }, false, "registered_hash"},
		{"no kit version", func(d *Details) { d.KitVersion = "" }, false, "kit_version"},
		{"build with spaces", func(d *Details) { d.Build = "my build" }, false, "build"},
		{"no time", func(d *Details) { d.Time = time.Time{} }, false, "time"},
		{"time in the future", func(d *Details) { d.Time = now.Add(time.Hour) }, false, "time"},
		{"no checks", func(d *Details) { d.Checks, d.Passed, d.Failed, d.Skipped = nil, 0, 0, 0 }, true, "checks"},
		{"odd status", func(d *Details) { d.Checks[0].Status = "ok" }, false, "status"},
		{"odd id", func(d *Details) { d.Checks[0].ID = "has space" }, false, "check id"},
		{"duplicate id", func(d *Details) { d.Checks[2].ID = d.Checks[0].ID }, false, "twice"},
		{"counts do not match", func(d *Details) { d.Passed = 5 }, false, "count"},
		{"coverage does not add up", func(d *Details) { d.Coverage = map[string]Count{"probes": {Passed: 1}} }, false, "coverage"},
		{"odd coverage group", func(d *Details) { d.Coverage = map[string]Count{"has space": {Passed: 1, Failed: 1, Skipped: 1}} }, false, "coverage"},
		{"negative coverage", func(d *Details) {
			d.Coverage = map[string]Count{"a": {Passed: 2, Failed: 1, Skipped: 1}, "b": {Passed: -1}}
		}, false, "coverage"},
		{"passed flag disagrees", func(d *Details) {}, true, "passed must be"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := valid()
			tc.edit(&d)
			if err := parse(t, d, tc.passed); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
	// a run with no failed check passes; a flag that says otherwise is refused
	d := valid()
	d.Checks, d.Passed, d.Failed, d.Skipped = d.Checks[:1], 1, 0, 0
	if err := parse(t, d, true); err != nil {
		t.Fatal(err)
	}
	if err := parse(t, d, false); err == nil {
		t.Fatal("passed false with no failed check was accepted")
	}
}

func TestParseRefusesWhatIsNotTheRecord(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":         ``,
		"extra field":   `{"app":"a","manifest_hash":"sha256:` + strings.Repeat("a", 64) + `","kit_version":"1","time":"2026-12-02T11:00:00Z","checks":[{"id":"x","status":"pass","reason":"got 200 and some data"}],"passed":1,"failed":0,"skipped":0}`,
		"extra top":     `{"app":"a","data":{"rows":[1]}}`,
		"not an object": `[]`,
	} {
		if _, err := Parse(json.RawMessage(raw), true, now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCurrent(t *testing.T) {
	for _, tc := range []struct {
		age  time.Duration
		want bool
	}{{0, true}, {29 * 24 * time.Hour, true}, {30 * 24 * time.Hour, true}, {30*24*time.Hour + time.Second, false},
		{-30 * time.Second, true}, {-time.Hour, false}} {
		at := now.Add(-tc.age)
		if got := Current(at, now); got != tc.want || Stale(at, now) == tc.want {
			t.Errorf("age %v: Current = %v, want %v", tc.age, got, tc.want)
		}
	}
	if MaxAge != 30*24*time.Hour {
		t.Errorf("MaxAge = %v", MaxAge)
	}
}

func TestCoverageIsAccepted(t *testing.T) {
	d := valid()
	d.Coverage = map[string]Count{"authentication": {Passed: 1}, "probes": {Failed: 1}, "revocation": {Skipped: 1}}
	if err := parse(t, d, false); err != nil {
		t.Fatal(err)
	}
}

func TestVersionAtLeast(t *testing.T) {
	for _, c := range []struct {
		v, min string
		want   bool
	}{{"1.3.0", "1.3.0", true}, {"1.10.0", "1.3.0", true}, {"2.0.0", "1.3.0", true}, {"1.2.9", "1.3.0", false}, {"1", "1.3.0", false},
		{"1.3.0-rc1", "1.3.0", false}, {"", "1.3.0", false}, {"dev", "1.3.0", false}} {
		if got := VersionAtLeast(c.v, c.min); got != c.want {
			t.Errorf("VersionAtLeast(%q, %q) = %v", c.v, c.min, got)
		}
	}
}
