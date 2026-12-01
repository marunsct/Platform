// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestCheckDefaultPlan: the default plan must exist when maturad starts.
func TestCheckDefaultPlan(t *testing.T) {
	st := store.New(testdb.New(t))
	ctx := context.Background()
	if err := st.CheckDefaultPlan(ctx); err != nil {
		t.Fatalf("no default plan: %v", err)
	}
	st.SetSelfServiceTenants("free", 10)
	var invalid *store.InvalidError
	if err := st.CheckDefaultPlan(ctx); !errors.As(err, &invalid) || !strings.Contains(err.Error(), `plan "free" does not exist`) {
		t.Fatalf("a missing plan: %v", err)
	}
	if _, err := st.PutPlan(ctx, store.Scope{Operator: true}, store.Plan{ID: "free"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CheckDefaultPlan(ctx); err != nil {
		t.Fatalf("an existing plan: %v", err)
	}
}
