// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestDocsConfigurationTable: every MATURA_ name that maturad's configuration reads (here, in cmd/maturad and in the
// assistant's limits) is in the settings table of the technical specification §10. A row may shorten the names that follow the first: `MATURA_SMTP_FROM`, `_USER`.
func TestDocsConfigurationTable(t *testing.T) {
	raw, err := os.ReadFile("../../docs/spec/02-technical-specification.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(raw), "\n## 10. Configuration\n")
	if !ok {
		t.Fatal("the technical specification has no section 10, Configuration")
	}
	table, _, _ = strings.Cut(table, "\n### ")
	documented := map[string]bool{}
	name := regexp.MustCompile("`(MATURA_[A-Z0-9_]*[A-Z0-9]|_[A-Z0-9_]*[A-Z0-9])`")
	for _, row := range strings.Split(table, "\n") {
		if !strings.HasPrefix(row, "| `MATURA_") {
			continue
		}
		first := ""
		for _, m := range name.FindAllStringSubmatch(strings.Split(row, " | ")[0], -1) {
			if !strings.HasPrefix(m[1], "_") {
				first = m[1]
				documented[first] = true
				continue
			}
			for p := first; p != ""; { // _AUTH_FAILURES after MATURA_RATE_LIMIT_PUBLIC: any prefix of the first name
				documented[p+m[1]] = true
				i := strings.LastIndex(p, "_")
				if i < 0 {
					break
				}
				p = p[:i]
			}
		}
	}
	files := []string{"../assistant/assistant.go"}
	for _, dir := range []string{".", "../../cmd/maturad"} {
		found, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(found) == 0 {
			t.Fatalf("%s: %d files, %v", dir, len(found), err)
		}
		files = append(files, found...)
	}
	missing := map[string]bool{}
	setting := regexp.MustCompile(`MATURA_[A-Z0-9_]*[A-Z0-9_]\b\*?`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		code, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range setting.FindAllString(string(code), -1) {
			if !strings.HasSuffix(s, "_") && !strings.HasSuffix(s, "*") && !documented[s] {
				missing[s] = true
			}
		}
	}
	for s := range missing {
		t.Errorf("%s has no row in the table of technical specification §10", s)
	}
}
