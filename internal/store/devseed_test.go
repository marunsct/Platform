// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestWhenEmpty: one filling at a time, only while there is nothing, and a failed one may be tried again.
func TestWhenEmpty(t *testing.T) {
	ctx, st := context.Background(), store.New(testdb.New(t))
	broken := errors.New("broken")
	never := func(context.Context) error { t.Error("filled"); return nil }
	ran, err := st.WhenEmpty(ctx, func(ctx context.Context) error {
		if ran, err := st.WhenEmpty(ctx, never); ran || err != nil { // another replica, meanwhile
			t.Errorf("ran twice at once: %v, %v", ran, err)
		}
		return broken
	})
	if !ran || !errors.Is(err, broken) {
		t.Fatalf("%v, %v", ran, err)
	}
	if ran, err = st.WhenEmpty(ctx, func(ctx context.Context) error {
		_, err := st.UpsertUser(ctx, store.UserProfile{ID: ids.New(), Email: "ana@example.test"})
		return err
	}); !ran || err != nil {
		t.Fatalf("again: %v, %v", ran, err)
	}
	if ran, err = st.WhenEmpty(ctx, never); ran || err != nil {
		t.Fatalf("with a person: %v, %v", ran, err)
	}
}
