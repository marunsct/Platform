// SPDX-License-Identifier: Apache-2.0

package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTokenSettings(t *testing.T) {
	const current, old = "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	t.Setenv("MATURA_DATABASE_URL", "postgres://x@db/matura")
	c, err := FromEnv()
	if err != nil || c.MaxTokenLifetime != 10*time.Minute || len(c.InternalTokenPrevious) != 0 {
		t.Fatalf("defaults: %s %v %v", c.MaxTokenLifetime, c.InternalTokenPrevious, err)
	}
	t.Setenv("MATURA_INTERNAL_TOKEN", current)
	t.Setenv("MATURA_INTERNAL_TOKEN_PREVIOUS", " "+old+" , ,"+current)
	t.Setenv("MATURA_MAX_TOKEN_LIFETIME", "1h")
	c, err = FromEnv()
	if err != nil || c.MaxTokenLifetime != time.Hour || !slices.Equal(c.InternalTokenPrevious, []string{old, current}) {
		t.Fatalf("set: %s %v %v", c.MaxTokenLifetime, c.InternalTokenPrevious, err)
	}
	for _, v := range []string{"0", "30s", "25h", "ten minutes", "-5m"} {
		t.Setenv("MATURA_MAX_TOKEN_LIFETIME", v)
		if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "MATURA_MAX_TOKEN_LIFETIME") {
			t.Errorf("lifetime %q: %v", v, err)
		}
	}
	t.Setenv("MATURA_MAX_TOKEN_LIFETIME", "")
	t.Setenv("MATURA_INTERNAL_TOKEN_PREVIOUS", old+",short")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "at least 32") || strings.Contains(err.Error(), "short") {
		t.Errorf("a short earlier token: %v", err)
	}
	t.Setenv("MATURA_INTERNAL_TOKEN_PREVIOUS", old)
	t.Setenv("MATURA_INTERNAL_TOKEN", "")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "needs MATURA_INTERNAL_TOKEN") {
		t.Errorf("earlier tokens alone: %v", err)
	}
}
