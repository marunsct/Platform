// SPDX-License-Identifier: Apache-2.0

package api

import "time"

// SetSCIMBulkBudget sets how long a bulk request may keep starting operations, until the returned function is called.
func SetSCIMBulkBudget(d time.Duration) (restore func()) {
	old := scimBulkBudget
	scimBulkBudget = d
	return func() { scimBulkBudget = old }
}
