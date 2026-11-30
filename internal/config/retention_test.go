// SPDX-License-Identifier: Apache-2.0

package config

import (
	"testing"
	"time"
)

// TestRetentionSettings: how long usage events and the installation's audit events are kept, their defaults, the
// two spellings and what is refused.
func TestRetentionSettings(t *testing.T) {
	for k, v := range map[string]string{"MATURA_ENV": "development", "MATURA_AUTH": "dev",
		"MATURA_DATABASE_URL": "postgres://app@db/matura", "MATURA_USAGE_RETENTION": "",
		"MATURA_INSTALLATION_AUDIT_RETENTION": ""} {
		t.Setenv(k, v)
	}
	const day = 24 * time.Hour
	get := func() Config {
		t.Helper()
		c, err := FromEnv()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := get(); c.UsageRetention != 400*day || c.InstallationAuditRetention != 0 {
		t.Errorf("defaults: %s %s", c.UsageRetention, c.InstallationAuditRetention)
	}
	t.Setenv("MATURA_USAGE_RETENTION", "35d")
	t.Setenv("MATURA_INSTALLATION_AUDIT_RETENTION", "730d")
	if c := get(); c.UsageRetention != 35*day || c.InstallationAuditRetention != 730*day {
		t.Errorf("days: %s %s", c.UsageRetention, c.InstallationAuditRetention)
	}
	t.Setenv("MATURA_USAGE_RETENTION", "9600h")
	t.Setenv("MATURA_INSTALLATION_AUDIT_RETENTION", "keep")
	if c := get(); c.UsageRetention != 400*day || c.InstallationAuditRetention != 0 {
		t.Errorf("hours and keep: %s %s", c.UsageRetention, c.InstallationAuditRetention)
	}
	t.Setenv("MATURA_INSTALLATION_AUDIT_RETENTION", "0")
	if c := get(); c.InstallationAuditRetention != 0 {
		t.Errorf("0 keeps: %s", c.InstallationAuditRetention)
	}
	for _, bad := range []string{"34d", "0", "keep", "-1d", "100h", "400", "forever"} {
		t.Setenv("MATURA_USAGE_RETENTION", bad)
		if _, err := FromEnv(); err == nil {
			t.Errorf("MATURA_USAGE_RETENTION=%s accepted", bad)
		}
	}
	t.Setenv("MATURA_USAGE_RETENTION", "")
	for _, bad := range []string{"399d", "30d", "1y", "9500h"} {
		t.Setenv("MATURA_INSTALLATION_AUDIT_RETENTION", bad)
		if _, err := FromEnv(); err == nil {
			t.Errorf("MATURA_INSTALLATION_AUDIT_RETENTION=%s accepted", bad)
		}
	}
}
