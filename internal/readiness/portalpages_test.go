// SPDX-License-Identifier: Apache-2.0

package readiness

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestFixesNamePortalPagesThatExist: a fix that sends someone to the portal names a page of the organisation's menu,
// and the part of it, as the portal's own source writes them.
func TestFixesNamePortalPagesThatExist(t *testing.T) {
	source := func(path string) string {
		t.Helper()
		b, err := os.ReadFile("../../web/portal/src/" + path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	menu := source("app/nav.ts") // the labels of both navigations
	// the files that make up each page a fix may send someone to
	files := map[string][]string{
		"Settings":  {"pages/Settings.tsx", "pages/Security.tsx"},
		"Audit log": {"pages/Audit.tsx", "pages/AuditSinks.tsx"},
	}
	reference := regexp.MustCompile(`the portal's ([A-Z][A-Za-z ]*?) page \(([^)]+)\)`)
	named := 0
	for _, c := range Catalogue {
		if !strings.Contains(c.Fix, "portal") {
			continue
		}
		m := reference.FindStringSubmatch(c.Fix)
		if m == nil {
			t.Errorf(`%s: write a portal page as "the portal's <menu label> page (<heading or tab>)": %s`, c.ID, c.Fix)
			continue
		}
		named++
		page, part := m[1], m[2]
		if !regexp.MustCompile(`to: "/t/\$tid/[a-z]+", label: "` + regexp.QuoteMeta(page) + `"`).MatchString(menu) {
			t.Errorf("%s: the organisation's menu has no page %q", c.ID, page)
		}
		found := false
		for _, f := range files[page] {
			s := source(f)
			found = found || strings.Contains(s, ">"+part+"<") || strings.Contains(s, `"`+part+`"`)
		}
		if !found {
			t.Errorf("%s: the page %q shows no %q (looked in %v)", c.ID, page, part, files[page])
		}
	}
	if named == 0 {
		t.Error("no fix names a portal page: this test checks nothing")
	}
}
