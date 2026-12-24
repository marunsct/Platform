// SPDX-License-Identifier: Apache-2.0

package api

import (
	"strings"
	"testing"
)

// A problem type is "urn:matura:problem:<name>": the pages compare the name, not the end of an address.
func TestPagesReadProblemNames(t *testing.T) {
	for name, page := range map[string]string{"accept.html": acceptHTML, "consent.html": consentHTML} {
		if strings.Contains(page, `endsWith("/`) {
			t.Errorf(`%s compares a problem type with endsWith("/…`, name)
		}
	}
}
