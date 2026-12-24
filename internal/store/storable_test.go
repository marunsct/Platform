// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

var operator = store.Scope{Operator: true}

// TestForeignErrorTextIsStored: error text from another server (not UTF-8, holding a NUL, or cut inside a character)
// is stored with what failed. Refused by Postgres, it would leave a placement due for ever, ahead of the others, and
// a billing export's cursor where it was.
func TestForeignErrorTextIsStored(t *testing.T) {
	st, _ := setup(t)
	owner := user(t, st, "a@acme.test")
	tn := tenant(t, st, owner, "acme")
	app, _, err := st.ApplyApp(ctx, operator, devflow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnableApp(ctx, operator, tn.ID, app.Slug); err != nil {
		t.Fatal(err)
	}
	p, err := st.AppPlacement(ctx, app, tn.ID)
	if err != nil {
		t.Fatal(err)
	}
	bad := "refus\xe9\x00 " + strings.Repeat("é", 600) // byte 500 falls inside a character
	job := store.PlacementJob{Placement: p, AppSlug: app.Slug}
	if err := st.PlacementFailed(ctx, job, errors.New(bad)); err != nil {
		t.Fatalf("recording a placement failure: %v", err)
	}
	p, err = st.AppPlacement(ctx, app, tn.ID)
	if err != nil || p.State != "failed" || p.Error == nil || !strings.HasPrefix(*p.Error, "refus? é") ||
		len(*p.Error) > 500 || !utf8.ValidString(*p.Error) {
		t.Fatalf("placement: %+v %v", p, err)
	}

	if _, err := st.StartBillingExport(ctx, "stripe"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordUsage(ctx, app, tn.ID, []store.UsageEvent{{ID: ids.New().String(), Meter: "runs", Quantity: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetBillingCustomer(ctx, operator, tn.ID, "stripe", "cus_1", ""); err != nil {
		t.Fatal(err)
	}
	items, _, err := st.PendingUsage(ctx, "stripe", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("pending: %v %v", items, err)
	}
	rejected := []store.RejectedUsage{{Seq: items[0].Seq, Status: 400, Error: bad}}
	if err := st.UsageExported(ctx, "stripe", items[0].Seq, 0, 0, rejected, nil, errors.New(bad)); err != nil {
		t.Fatalf("recording a refusal: %v", err)
	}
	letters, err := st.DeadLetters(ctx, 0, 10)
	if err != nil || len(letters) != 1 || !strings.HasPrefix(letters[0].Error, "refus? é") || len(letters[0].Error) > 1000 {
		t.Fatalf("dead letters: %+v %v", letters, err)
	}
	status, err := st.BillingExports(ctx)
	if err != nil || len(status) != 1 || status[0].Cursor != items[0].Seq || status[0].LastError == nil ||
		!strings.HasPrefix(*status[0].LastError, "refus? é") {
		t.Fatalf("export status: %+v %v", status, err)
	}
}
