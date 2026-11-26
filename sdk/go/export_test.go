// SPDX-License-Identifier: Apache-2.0

package matura

import "time"

// SetRevocationsClock sets the clock of a revocation set, for the shared vectors, which are dated.
func SetRevocationsClock(s *Revocations, now func() time.Time) { s.now = now }
