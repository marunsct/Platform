// SPDX-License-Identifier: Apache-2.0

package matura

import "time"

// SetRevocationsClock sets the clock of a revocation set, for the shared vectors, which are dated.
func SetRevocationsClock(s *Revocations, now func() time.Time) { s.now = now }

// SetClock sets the clock a tenant pool dates its credentials with.
func (t *TenantPool) SetClock(now func() time.Time) { t.now = now }

// Pools is how many pools a tenant pool keeps.
func (t *TenantPool) Pools() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pools)
}
