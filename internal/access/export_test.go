// SPDX-License-Identifier: Apache-2.0

package access

// SetScan changes how many tuples a pass looks up at a time and gathers before it deletes them, and returns a function
// that puts them back.
func SetScan(looksUp, holds int) func() {
	l, h := scanLooksUp, scanHolds
	scanLooksUp, scanHolds = looksUp, holds
	return func() { scanLooksUp, scanHolds = l, h }
}
