// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

func TestIsolationLevelsAreReadOnceAMinute(t *testing.T) {
	ctx := context.Background()
	acme, globex := uuid.New(), uuid.New()
	now := time.Now()
	c := levelCache{now: func() time.Time { return now }}
	var asked [][]string
	var fail error
	load := func(_ context.Context, tid uuid.UUID, slugs []string) (map[string]store.PublicLevel, error) {
		asked = append(asked, slices.Clone(slugs))
		if fail != nil {
			return nil, fail
		}
		out := map[string]store.PublicLevel{}
		for _, s := range slugs {
			if s != "gone" {
				out[s] = store.PublicLevel{Level: s + " for " + tid.String()}
			}
		}
		return out, nil
	}
	get := func(tid uuid.UUID, reads int, slugs ...string) {
		t.Helper()
		before := len(asked)
		got, err := c.get(ctx, tid, slugs, load)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range slugs {
			if s != "gone" && got[s].Level != s+" for "+tid.String() {
				t.Errorf("%s: %q", s, got[s].Level)
			}
		}
		if len(asked)-before != reads {
			t.Errorf("%v: %d reads, want %d", slugs, len(asked)-before, reads)
		}
	}
	get(acme, 1, "notes", "wiki")
	get(acme, 0, "wiki", "notes")
	// the level depends on where the organisation's own data is kept: another one never gets this one's
	get(globex, 1, "notes")
	// only what is missing is read
	get(acme, 1, "notes", "crm")
	if last := asked[len(asked)-1]; !slices.Equal(last, []string{"crm"}) {
		t.Errorf("read %v", last)
	}
	now = now.Add(levelTTL)
	get(acme, 1, "notes")
	// a newly recorded test is shown at once by the replica that recorded it
	c.reset()
	get(acme, 1, "notes")
	// one read before the reset and finished after it is not kept
	if _, err := c.get(ctx, acme, []string{"late"}, func(ctx context.Context, tid uuid.UUID, slugs []string) (map[string]store.PublicLevel, error) {
		c.reset()
		return load(ctx, tid, slugs)
	}); err != nil {
		t.Fatal(err)
	}
	get(acme, 1, "late")
	// an error and an app that is not there are not remembered
	fail = errors.New("down")
	if _, err := c.get(ctx, acme, []string{"new"}, load); err == nil {
		t.Error("no error")
	}
	fail = nil
	get(acme, 1, "new")
	get(acme, 1, "gone")
	get(acme, 1, "gone")
	// it stays bounded
	c.max = 3
	for range 10 {
		get(uuid.New(), 1, "notes")
	}
	if len(c.levels) > 3 {
		t.Errorf("%d levels kept", len(c.levels))
	}
}
