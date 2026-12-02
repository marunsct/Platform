// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	matura "github.com/marunsct/Platform/sdk/go"
)

// The app's own account of what it deleted goes with :deleted, in the body, and nothing else changes in the call.
func TestDeletedWithReport(t *testing.T) {
	var path string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, body = r.URL.Path, nil
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"state": "retiring"})
	}))
	defer srv.Close()
	c := matura.NewClient(srv.URL, "notes", "secret")
	ctx := context.Background()
	report := matura.DeletionReport{Counts: map[string]int64{"conversations": 12}}

	if _, err := c.BindingDeletedWithReport(ctx, "notes", "t1", "queue", report); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"tenant": "t1", "report": map[string]any{"counts": map[string]any{"conversations": 12.0}}}
	if path != "/v1/apps/notes/bindings/queue:deleted" || !reflect.DeepEqual(body, want) {
		t.Fatalf("binding: %s %v", path, body)
	}
	if _, err := c.PlacementDeletedWithReport(ctx, "notes", "t1", report); err != nil {
		t.Fatal(err)
	}
	want = map[string]any{"report": map[string]any{"counts": map[string]any{"conversations": 12.0}}}
	if path != "/v1/apps/notes/placements/t1:deleted" || !reflect.DeepEqual(body, want) {
		t.Fatalf("placement: %s %v", path, body)
	}
	if _, err := c.BindingDeleted(ctx, "notes", "t1", "queue"); err != nil || !reflect.DeepEqual(body, map[string]any{"tenant": "t1"}) {
		t.Fatalf("without a report: %v %v", err, body)
	}
}
