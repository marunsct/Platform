// SPDX-License-Identifier: Apache-2.0

package maturapg

import (
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

// SetClock sets the clock a tenant pool dates its credentials with.
func (t *TenantPool) SetClock(now func() time.Time) { t.now = now }

// Pools is how many pools a tenant pool keeps.
func (t *TenantPool) Pools() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pools)
}

// SetPruneClock sets the clock that says when a Sync prunes next.
func (s *Sync) SetPruneClock(now func() time.Time) { s.pruned.now = now }

// ForgetPruning makes the next catch-up prune again.
func (s *TenantSync) ForgetPruning() {
	s.pruned.mu.Lock()
	defer s.pruned.mu.Unlock()
	s.pruned.last = time.Time{}
}

// RolePermissionsAt is RolePermissions with a clock.
func RolePermissionsAt(db Executor, now func() time.Time) matura.RolePermissions {
	return rolePermissions(db, now)
}
