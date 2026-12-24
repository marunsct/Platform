// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/store"
)

// TestLeaderConnsCountsTheLoops: each background loop that stands for election holds a connection of its own, so
// LeaderConns is the number of places that call TryLeader.
func TestLeaderConnsCountsTheLoops(t *testing.T) {
	call := regexp.MustCompile(`\.TryLeader\(`)
	var callers []string
	for _, dir := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			raw, err := os.ReadFile(p)
			for range call.FindAll(raw, -1) {
				callers = append(callers, p)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(callers) != store.LeaderConns {
		t.Errorf("LeaderConns is %d, but %d loops call TryLeader: %s\nchange it, and the number in technical "+
			"specification §8.1 and docs/guide/sizing.md", store.LeaderConns, len(callers), strings.Join(callers, ", "))
	}
}
