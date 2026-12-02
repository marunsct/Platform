// SPDX-License-Identifier: Apache-2.0

package config

import (
	"log/slog"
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

// TestDatabaseLimitAndSelfServiceSettings: the control plane's statement and lock limits, the default plan and the
// organisations one account may own.
func TestDatabaseLimitAndSelfServiceSettings(t *testing.T) {
	names := []string{"MATURA_DB_STATEMENT_TIMEOUT", "MATURA_DB_LOCK_TIMEOUT", "MATURA_DEFAULT_PLAN",
		"MATURA_MAX_TENANTS_PER_USER"}
	for _, k := range names {
		t.Setenv(k, "")
	}
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	t.Setenv("MATURA_DATABASE_URL", "postgres://app@db/matura")
	c, err := FromEnv()
	if err != nil || c.DBStatementTimeout != 30*time.Second || c.DBLockTimeout != 5*time.Second || c.DefaultPlan != "" ||
		c.MaxTenantsPerUser != 10 {
		t.Fatalf("defaults: %s %s %q %d, %v", c.DBStatementTimeout, c.DBLockTimeout, c.DefaultPlan, c.MaxTenantsPerUser, err)
	}
	for i, v := range []string{"0", "1m", " free ", "0"} {
		t.Setenv(names[i], v)
	}
	c, err = FromEnv()
	if err != nil || c.DBStatementTimeout != 0 || c.DBLockTimeout != time.Minute || c.DefaultPlan != "free" ||
		c.MaxTenantsPerUser != 0 {
		t.Fatalf("set: %s %s %q %d, %v", c.DBStatementTimeout, c.DBLockTimeout, c.DefaultPlan, c.MaxTenantsPerUser, err)
	}
	for name, bad := range map[string][]string{
		"MATURA_DB_STATEMENT_TIMEOUT": {"-1s", "30", "500us", "48h"},
		"MATURA_DB_LOCK_TIMEOUT":      {"-1s", "off", "1ns", "25h"},
		"MATURA_MAX_TENANTS_PER_USER": {"-1", "ten", "1.5"},
	} {
		for _, v := range bad {
			t.Run(name+"="+v, func(t *testing.T) {
				t.Setenv(name, v)
				if _, err := FromEnv(); err == nil {
					t.Error("accepted")
				}
			})
		}
	}
}

// TestSMTPSecurity: STARTTLS is the default outside development, and mail goes without TLS only there or to this
// machine.
func TestSMTPSecurity(t *testing.T) {
	for k, v := range map[string]string{"MATURA_ENV": "production", "MATURA_AUTH": "oidc",
		"MATURA_DATABASE_URL": "postgres://app@db/matura", "MATURA_ISSUER": "https://login.example.com/realms/matura",
		"MATURA_PUBLIC_URL": "https://id.example.com", "MATURA_KEK": "k", "MATURA_SMTP_ADDR": "relay.example.com:25",
		"MATURA_SMTP_FROM": "no-reply@example.com", "MATURA_SMTP_SECURITY": "", "MATURA_INVITE_ACCEPT_URL": ""} {
		t.Setenv(k, v)
	}
	for _, x := range []struct{ env, setting, addr, want string }{ // want "": refused
		{"production", "", "relay.example.com:25", "starttls"},
		{"staging", "", "relay.example.com:25", "starttls"},
		{"development", "", "mailpit:1025", "none"},
		{"development", "STARTTLS", "mailpit:1025", "starttls"},
		{"production", "tls", "relay.example.com:465", "tls"},
		{"production", "none", "relay.example.com:25", ""},
		{"staging", "none", "10.0.0.5:25", ""},
		{"production", "none", "127.0.0.1:25", "none"},
		{"production", "none", "[::1]:25", "none"},
		{"production", "none", "localhost:25", "none"},
		{"production", "none", "", "none"}, // nothing is sent
		{"production", "ssl", "relay.example.com:25", ""},
	} {
		t.Setenv("MATURA_ENV", x.env)
		t.Setenv("MATURA_SMTP_SECURITY", x.setting)
		t.Setenv("MATURA_SMTP_ADDR", x.addr)
		c, err := FromEnv()
		if x.want == "" && err == nil || x.want != "" && (err != nil || c.SMTPSecurity != x.want) {
			t.Errorf("%+v: %q, %v", x, c.SMTPSecurity, err)
		}
	}
}

// TestLogLevel: MATURA_LOG_LEVEL, info unless set.
func TestLogLevel(t *testing.T) {
	for v, want := range map[string]slog.Level{"": slog.LevelInfo, "debug": slog.LevelDebug, "INFO": slog.LevelInfo,
		"warn": slog.LevelWarn, "Error": slog.LevelError} {
		t.Setenv("MATURA_LOG_LEVEL", v)
		if got, err := LogLevel(); err != nil || got != want {
			t.Errorf("%q: %v, %v", v, got, err)
		}
	}
	for _, bad := range []string{"trace", "warning", "4", "info+2"} {
		t.Setenv("MATURA_LOG_LEVEL", bad)
		if _, err := LogLevel(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// TestIsolationCheckEvery: a day by default, off, or from an hour to 27 days (so that the spread of up to a tenth
// stays within the 30 days a passing check counts for).
func TestIsolationCheckEvery(t *testing.T) {
	for k, v := range map[string]string{"MATURA_ENV": "development", "MATURA_AUTH": "dev",
		"MATURA_DATABASE_URL": "postgres://app@db/matura", "MATURA_ISOLATION_CHECK_EVERY": ""} {
		t.Setenv(k, v)
	}
	for in, want := range map[string]time.Duration{"": 24 * time.Hour, "off": -1, "OFF": -1, "1h": time.Hour,
		"48h": 48 * time.Hour, "648h": 648 * time.Hour} {
		t.Setenv("MATURA_ISOLATION_CHECK_EVERY", in)
		c, err := FromEnv()
		if err != nil || c.IsolationCheckEvery != want {
			t.Errorf("%q: %v %v", in, c.IsolationCheckEvery, err)
		}
	}
	for _, bad := range []string{"30m", "0", "649h", "720h", "-1h", "daily", "24"} {
		t.Setenv("MATURA_ISOLATION_CHECK_EVERY", bad)
		if _, err := FromEnv(); err == nil {
			t.Errorf("MATURA_ISOLATION_CHECK_EVERY=%s accepted", bad)
		}
	}
}

// TestCheckBudgets: a minute for a count and two for an isolation check by default, from 10 seconds to 30 minutes.
func TestCheckBudgets(t *testing.T) {
	for k, v := range map[string]string{"MATURA_ENV": "development", "MATURA_AUTH": "dev",
		"MATURA_DATABASE_URL": "postgres://app@db/matura", "MATURA_DATA_CHECK_BUDGET": "",
		"MATURA_ISOLATION_CHECK_BUDGET": ""} {
		t.Setenv(k, v)
	}
	c, err := FromEnv()
	if err != nil || c.DataCheckBudget != time.Minute || c.IsolationCheckBudget != 2*time.Minute {
		t.Fatalf("defaults: %v %v %v", c.DataCheckBudget, c.IsolationCheckBudget, err)
	}
	t.Setenv("MATURA_DATA_CHECK_BUDGET", "10m")
	if c, err := FromEnv(); err != nil || c.DataCheckBudget != 10*time.Minute {
		t.Fatalf("10m: %v %v", c.DataCheckBudget, err)
	}
	for _, bad := range []string{"5s", "31m", "1h", "fast"} {
		t.Setenv("MATURA_ISOLATION_CHECK_BUDGET", bad)
		if _, err := FromEnv(); err == nil {
			t.Errorf("MATURA_ISOLATION_CHECK_BUDGET=%s accepted", bad)
		}
	}
}

// TestAppReadyGrace: how long a legacy binding waits for its app before Matura assumes it ready.
func TestAppReadyGrace(t *testing.T) {
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	t.Setenv("MATURA_DATABASE_URL", "postgres://app@db/matura")
	for v, want := range map[string]time.Duration{"": time.Hour, "30s": 30 * time.Second, "2h": 2 * time.Hour, "0": 0,
		"off": 0, "OFF": 0} {
		t.Setenv("MATURA_APP_READY_GRACE", v)
		if c, err := FromEnv(); err != nil || c.AppReadyGrace != want {
			t.Errorf("%q: %s, %v, want %s", v, c.AppReadyGrace, err, want)
		}
	}
	for _, bad := range []string{"-1h", "5s", "1000h", "soon", "30"} {
		t.Setenv("MATURA_APP_READY_GRACE", bad)
		if _, err := FromEnv(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
