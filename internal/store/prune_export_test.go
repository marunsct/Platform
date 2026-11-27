// SPDX-License-Identifier: Apache-2.0

package store

// SetPruneBatch makes PruneOutbox delete n rows a transaction, until the returned function is called.
func SetPruneBatch(n int) (restore func()) {
	old := pruneBatch
	pruneBatch = n
	return func() { pruneBatch = old }
}
