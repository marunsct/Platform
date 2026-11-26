// SPDX-License-Identifier: Apache-2.0

package store

import "testing"

func TestServerProblem(t *testing.T) {
	for version, ok := range map[int]bool{140011: false, 150000: true, 160004: true, 180000: true} {
		if got := serverProblem(version, true); (got == "") != ok {
			t.Errorf("version %d: %q", version, got)
		}
	}
	if serverProblem(160000, false) == "" {
		t.Error("an admin without CREATEDB and CREATEROLE is accepted")
	}
}
