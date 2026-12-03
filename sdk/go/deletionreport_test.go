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

// The agent's words carry the map's hash and the runner; the data maps and the retiring bindings are read as sent.
func TestDataMapsAndRetiringBindings(t *testing.T) {
	var gotPath, gotQuery string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, body = r.URL.Path, r.URL.RawQuery, nil
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		switch r.URL.Path {
		case "/v1/apps/notes/data":
			_, _ = io.WriteString(w, `{"services":[{"service":"main","hash":"sha256:ab","delete_by":"agent","approved":true,"map":{"x":1}}]}`)
		case "/v1/apps/notes/bindings":
			_, _ = io.WriteString(w, `{"items":[{"tenant_id":"t1","service":"main","state":"retiring"}]}`)
		default:
			_, _ = io.WriteString(w, `{"state":"retiring"}`)
		}
	}))
	defer srv.Close()
	c := matura.NewClient(srv.URL, "notes", "secret")
	ctx := context.Background()
	maps, err := c.DataMaps(ctx, "notes")
	if err != nil || len(maps) != 1 || maps[0].DeleteBy != "agent" || !maps[0].Approved || string(maps[0].Map) != `{"x":1}` {
		t.Fatalf("data maps: %+v %v", maps, err)
	}
	bs, err := c.RetiringBindings(ctx, "notes")
	if err != nil || len(bs) != 1 || bs[0].TenantID != "t1" || gotQuery != "state=retiring" {
		t.Fatalf("retiring: %+v %v %q", bs, err, gotQuery)
	}
	rep := matura.DeletionReport{Counts: map[string]int64{"notes": 2}, MapHash: "sha256:ab", Runner: "agent"}
	if _, err := c.BindingDeletedWithReport(ctx, "notes", "t1", "main", rep); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"tenant": "t1", "report": map[string]any{"counts": map[string]any{"notes": 2.0},
		"map_hash": "sha256:ab", "runner": "agent"}}
	if gotPath != "/v1/apps/notes/bindings/main:deleted" || !reflect.DeepEqual(body, want) {
		t.Fatalf("deleted: %s %v", gotPath, body)
	}
}
