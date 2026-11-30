// SPDX-License-Identifier: Apache-2.0

package api

// SetSCIMReadHook has f run between a SCIM PATCH's read of a resource and its save, until the returned function is
// called.
func SetSCIMReadHook(f func()) (restore func()) {
	scimReadHook = f
	return func() { scimReadHook = nil }
}
