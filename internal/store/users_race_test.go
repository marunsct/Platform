// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"sync"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// TestUpsertUserConcurrentFirstRequests: a new person's first requests arrive together (the portal sends several at
// once). Each succeeds, and one account is created, with one user.created event.
func TestUpsertUserConcurrentFirstRequests(t *testing.T) {
	st, pool := setup(t)
	for range 20 {
		p := store.UserProfile{ID: ids.New(), Email: ids.New().String() + "@acme.test", EmailVerified: true}
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make([]error, 4)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				u, err := st.UpsertUser(ctx, p)
				if err == nil && u.ID != p.ID {
					t.Errorf("user %s, want %s", u.ID, p.ID)
				}
				errs[i] = err
			}()
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatalf("a first request failed: %v", err)
			}
		}
		var events int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE subject = $1`,
			"users/"+p.ID.String()).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if events != 1 {
			t.Fatalf("%d events for one new user", events)
		}
	}
}
