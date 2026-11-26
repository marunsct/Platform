// SPDX-License-Identifier: Apache-2.0

package store

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// TestMigrationsAddConstraintsWithoutScanning checks the locking rule in CONTRIBUTING.md from migration 0016 on: a
// constraint added to an existing table is NOT VALID, and is validated in another file (each file is one transaction,
// so validating in the same one would keep the exclusive lock for the whole scan).
func TestMigrationsAddConstraintsWithoutScanning(t *testing.T) {
	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	comment := regexp.MustCompile(`--[^\n]*`)
	for _, name := range names {
		if name < "migrations/0016" {
			continue
		}
		raw, err := migrationFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		sql := strings.ToUpper(comment.ReplaceAllString(string(raw), ""))
		added := false
		for _, stmt := range strings.Split(sql, ";") {
			if !strings.Contains(stmt, "ALTER TABLE") || !strings.Contains(stmt, "ADD CONSTRAINT") {
				continue
			}
			added = true
			if !strings.Contains(stmt, "NOT VALID") {
				t.Errorf("%s adds a constraint without NOT VALID:%s", name, stmt)
			}
		}
		if added && strings.Contains(sql, "VALIDATE CONSTRAINT") {
			t.Errorf("%s validates a constraint in the transaction that adds it", name)
		}
	}
}
