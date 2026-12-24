// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// An app that declares only create and list does not hold "Verified by probes", and declaring exactly what the app's page
// then tells its maker to declare earns it: the kit's own runs, recorded and judged as maturad does.
func TestTheLevelIsEarnedByWhatThePageSays(t *testing.T) {
	ctx, op := context.Background(), store.Scope{Operator: true}
	st := store.New(testdb.New(t))
	manifest := strings.Replace(createAndList, `"slug": "notes",`,
		`"slug": "notes", "name": "Notes", "auth": {"redirect_uris": ["https://notes.example.test/cb"]},
		"tenancy": {"modes": ["shared"], "managers": ["app"]},`, 1)
	level := func(manifest string) store.IsolationLevel {
		t.Helper()
		var sm store.Manifest
		if err := json.Unmarshal([]byte(manifest), &sm); err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.ApplyApp(ctx, op, sm); err != nil {
			t.Fatal(err)
		}
		rep, _ := runAgainst(t, leaks{}, manifest)
		m, err := ParseManifest([]byte(manifest))
		if err != nil {
			t.Fatal(err)
		}
		ev := rep.Evidence(m, "v1", time.Now())
		raw, _ := json.Marshal(ev.Details)
		if _, err := st.RecordKitEvidence(ctx, op, ev.Details, ev.Passed, raw, "ci"); err != nil {
			t.Fatal(err)
		}
		iso, err := st.AppIsolation(ctx, op, "notes")
		if err != nil || iso.Level == nil {
			t.Fatalf("%v %+v", err, iso)
		}
		return *iso.Level
	}

	l := level(manifest)
	if l.Level != store.LevelDoorOnly || l.Probes.Status != store.MarkIncomplete {
		t.Fatalf("create and list only: %s, %+v", l.Level, l.Probes)
	}
	read := regexp.MustCompile(`"read": \{[^{}]*\{id\}[^{}]*\}`).FindString(l.Probes.Fix)
	if read == "" {
		t.Fatalf("no endpoint to copy in %q", l.Probes.Fix)
	}
	l = level(strings.Replace(manifest, `"list":   {`, read+`, "list": {`, 1))
	if l.Level != store.LevelProbes || !l.Probes.Held || l.Probes.Fix != "" {
		t.Fatalf("with %s: %s, %+v", read, l.Level, l.Probes)
	}
	if all := strings.Join(l.NotCovered, "\n"); !strings.Contains(all, "change another organisation's records (notes)") ||
		!strings.Contains(all, "delete another organisation's records (notes)") {
		t.Errorf("not covered: %s", all)
	}
}
