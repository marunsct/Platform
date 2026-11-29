// SPDX-License-Identifier: Apache-2.0

package config

import (
	"testing"
	"time"
)

// TestTimeoutSettings: the lock timeout of migrations and the statement timeout of the provisioner, their defaults and
// what is refused.
func TestTimeoutSettings(t *testing.T) {
	for k, v := range map[string]string{"MATURA_ENV": "development", "MATURA_AUTH": "dev",
		"MATURA_DATABASE_URL": "postgres://app@db/matura", "MATURA_MIGRATE_DATABASE_URL": "postgres://owner@db/matura",
		"MATURA_MIGRATE_LOCK_TIMEOUT": "", "MATURA_PROVISIONER_STATEMENT_TIMEOUT": ""} {
		t.Setenv(k, v)
	}
	both := func() (Config, MigrationSettings) {
		t.Helper()
		c, err := FromEnv()
		if err != nil {
			t.Fatal(err)
		}
		m, err := Migration()
		if err != nil {
			t.Fatal(err)
		}
		return c, m
	}
	c, m := both()
	if c.MigrateLockTimeout != 10*time.Second || m.LockTimeout != 10*time.Second ||
		c.ProvisionerStatementTimeout != 2*time.Minute {
		t.Errorf("defaults: %s %s %s", c.MigrateLockTimeout, m.LockTimeout, c.ProvisionerStatementTimeout)
	}
	t.Setenv("MATURA_MIGRATE_LOCK_TIMEOUT", "0")
	t.Setenv("MATURA_PROVISIONER_STATEMENT_TIMEOUT", "10m")
	c, m = both()
	if c.MigrateLockTimeout != 0 || m.LockTimeout != 0 || c.ProvisionerStatementTimeout != 10*time.Minute {
		t.Errorf("set: %s %s %s", c.MigrateLockTimeout, m.LockTimeout, c.ProvisionerStatementTimeout)
	}
	for _, bad := range []string{"-1s", "10", "500us", "48h"} {
		t.Setenv("MATURA_MIGRATE_LOCK_TIMEOUT", bad)
		if _, err := Migration(); err == nil {
			t.Errorf("MATURA_MIGRATE_LOCK_TIMEOUT=%s accepted by migrate", bad)
		}
		if _, err := FromEnv(); err == nil {
			t.Errorf("MATURA_MIGRATE_LOCK_TIMEOUT=%s accepted", bad)
		}
	}
	t.Setenv("MATURA_MIGRATE_LOCK_TIMEOUT", "")
	for _, bad := range []string{"0", "off", "10ms", "-1m"} {
		t.Setenv("MATURA_PROVISIONER_STATEMENT_TIMEOUT", bad)
		if _, err := FromEnv(); err == nil {
			t.Errorf("MATURA_PROVISIONER_STATEMENT_TIMEOUT=%s accepted", bad)
		}
	}
}
