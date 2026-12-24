// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/provider"
)

// busyRetry is how long a person is asked to wait when no turn may start for want of a place.
const busyRetry = 5 * time.Second

// places are the turns that may run at the same time on this replica.
type places struct {
	mu   sync.Mutex
	max  int
	used int
	of   map[uuid.UUID]int // by organisation; none at zero
}

func newPlaces(n int) *places { return &places{max: n, of: map[uuid.UUID]int{}} }

// take takes a place for a turn of tenant. shared: other organisations use the installation, so one has at most a
// quarter of the places (and at least one).
func (p *places) take(tenant uuid.UUID, shared bool) bool {
	most := p.max
	if shared {
		most = max(1, p.max/4)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.used >= p.max || p.of[tenant] >= most {
		return false
	}
	p.used++
	p.of[tenant]++
	return true
}

// give gives a place back.
func (p *places) give(tenant uuid.UUID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.used--
	if p.of[tenant]--; p.of[tenant] <= 0 {
		delete(p.of, tenant)
	}
}

// budget is a limit that a turn's own use counts against: the tokens left when the turn started, and what the person
// is told when the turn has used them.
type budget struct {
	left int64
	text string
}

// share is an organisation's part of the installation's daily budget.
func (l Limits) share() int64 {
	pct := int64(min(l.TenantShare, 100))
	return l.DailyTokenBudget/100*pct + l.DailyTokenBudget%100*pct/100
}

// spent says why a turn that has used res makes no other model request, in the person's words; empty when it may. next
// is the estimated input of that request.
func (t *Turn) spent(res TurnResult, next int) string {
	for _, b := range t.budgets {
		if int64(res.InputTokens)+int64(res.OutputTokens) >= b.left {
			return b.text
		}
	}
	if res.InputTokens+next > t.s.limits.MaxInputTokens {
		return inputLimitText
	}
	return ""
}

// When a failed model request is sent again: after retryWait, or as long as the provider asks if that is at most
// retryWaitMax, and only with retryTime left of the turn for the answer.
const (
	retryWait    = 500 * time.Millisecond
	retryWaitMax = 10 * time.Second
	retryTime    = 10 * time.Second
)

// retryAfter says whether a model request that failed with err, before anything of its answer was shown, is worth
// sending once more in this turn, and after how long. One that got no answer in time is not: the person has waited.
func retryAfter(ctx context.Context, err error) (time.Duration, bool) {
	var pe *provider.Error
	if ctx.Err() != nil || !errors.As(err, &pe) || !pe.Retryable() || pe.Code == provider.CodeTimeout {
		return 0, false
	}
	wait := max(retryWait, pe.RetryAfter)
	end, ok := ctx.Deadline()
	return wait, wait <= retryWaitMax && (!ok || time.Until(end)-wait >= retryTime)
}

// pause waits for d, or until ctx ends.
func pause(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
