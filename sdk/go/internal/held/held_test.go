// SPDX-License-Identifier: Apache-2.0

package held

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var (
	errAway    = errors.New("away")
	errRefused = errors.New("refused")
)

// source is a maturad that takes as long and answers as told.
type source struct {
	asked, takes atomic.Int64
	refuses      atomic.Bool
}

func cacheOf(s *source, refused *atomic.Int64) *Cache[int] {
	return &Cache[int]{MaxAge: time.Minute, Now: time.Now,
		Fetch: func(ctx context.Context, _ string) (int, time.Time, error) {
			n := int(s.asked.Add(1))
			select {
			case <-time.After(time.Duration(s.takes.Load())):
			case <-ctx.Done():
				return 0, time.Time{}, errAway
			}
			if s.refuses.Load() {
				return 0, time.Time{}, errRefused
			}
			return n, time.Now().Add(24 * time.Hour), nil
		},
		Judge: func(_ string, err error) (bool, time.Duration, error) {
			return errors.Is(err, errAway), 0, err
		},
		Changing: func(string) error { return errors.New("changing") },
		Refused:  func(string) { refused.Add(1) },
		Kept:     func(string, error) {}}
}

func TestCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &source{}
		var refused atomic.Int64
		c := cacheOf(s, &refused)
		want := func(value int, err error, within time.Duration) {
			t.Helper()
			started := time.Now()
			got, gotErr := c.Get(t.Context(), "a")
			if got != value || !errors.Is(gotErr, err) || time.Since(started) > within {
				t.Fatalf("%d %v after %s, want %d %v within %s", got, gotErr, time.Since(started), value, err, within)
			}
		}
		want(1, nil, 0)
		time.Sleep(44 * time.Second)
		want(1, nil, 0)
		if int(s.asked.Load()) != 1 {
			t.Fatal("asked before it was due")
		}
		// from three quarters of MaxAge on, beside the callers
		s.takes.Store(int64(3 * time.Second))
		time.Sleep(2 * time.Second)
		want(1, nil, 0)
		want(1, nil, 0)
		time.Sleep(4 * time.Second)
		want(2, nil, 0)
		// older than MaxAge: waited for, though not for long
		s.takes.Store(int64(500 * time.Millisecond))
		time.Sleep(2 * time.Minute)
		want(3, nil, 500*time.Millisecond)
		s.takes.Store(int64(time.Hour))
		time.Sleep(2 * time.Minute)
		want(3, nil, patience)
		want(3, nil, 0)
		// maturad stays away: no caller waits again, until the value is an hour old
		time.Sleep(20 * time.Second)
		asked := int(s.asked.Load())
		for range 170 {
			want(3, nil, 0)
			time.Sleep(20 * time.Second)
		}
		if int(s.asked.Load()) == asked {
			t.Fatal("never asked again")
		}
		time.Sleep(10 * time.Minute)
		want(0, errAway, fetchTime)
		// a refusal takes the value away and is remembered for 5 seconds
		s.takes.Store(int64(0))
		want(int(s.asked.Load())+1, nil, fetchTime)
		s.refuses.Store(true)
		time.Sleep(2 * time.Minute)
		want(0, errRefused, 0)
		asked = int(s.asked.Load())
		s.refuses.Store(false)
		time.Sleep(4 * time.Second)
		want(0, errRefused, 0)
		if int(s.asked.Load()) != asked || refused.Load() != 1 {
			t.Fatalf("asked %d times, told %d times", int(s.asked.Load())-asked, refused.Load())
		}
		time.Sleep(time.Second)
		want(asked+1, nil, 0)
		// an answer that predates Forget is not used
		s.takes.Store(int64(time.Second))
		c.Forget("a")
		time.AfterFunc(500*time.Millisecond, func() { c.Forget("a") })
		want(asked+3, nil, 2*time.Second)
		c.Expire("a", func(int) bool { return false })
		want(asked+3, nil, 0)
		s.takes.Store(int64(0))
		c.Expire("a", func(int) bool { return true })
		want(asked+4, nil, 0)
	})
}
