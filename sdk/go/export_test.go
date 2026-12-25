// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"testing"
	"time"
)

// SetRevocationsClock sets the clock of a revocation set, for the shared vectors, which are dated.
func SetRevocationsClock(s *Revocations, now func() time.Time) { s.now = now }

// SetKeyClock sets the clock a field cipher dates its data keys with.
func (f *FieldCipher) SetKeyClock(now func() time.Time) { f.now = now }

// HeldKeys is how many data keys a field cipher keeps: those opened, and those for new values.
func (f *FieldCipher) HeldKeys() (opened, current int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.unwrapped), len(f.current)
}

// DefaultClientTimeout is the time limit of the HTTP client a Client made without one uses.
func DefaultClientTimeout() time.Duration { return defaultHTTPClient.Timeout }

// SetTimings makes an audit queue wait less.
func (q *AuditQueue) SetTimings(interval, closing time.Duration, pauses ...time.Duration) {
	q.interval, q.closing, q.pauses = interval, closing, pauses
}

// SetApprovalPoll changes how often Approved asks, for one test.
func SetApprovalPoll(t *testing.T, d time.Duration) {
	was := approvalPoll
	approvalPoll = d
	t.Cleanup(func() { approvalPoll = was })
}
