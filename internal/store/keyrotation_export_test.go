// SPDX-License-Identifier: Apache-2.0

package store

// SealedColumnNames are the columns rewrapping and the key status cover.
func SealedColumnNames() (out []string) {
	for _, c := range sealedColumns {
		out = append(out, c.table+"."+c.column)
	}
	return out
}
