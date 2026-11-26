// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	matura "github.com/marunsct/Platform/sdk/go"
)

// TestBindingVectors runs the bindings section of the shared vectors.
func TestBindingVectors(t *testing.T) {
	var v struct {
		Bindings struct {
			App   string `json:"app"`
			Calls []struct {
				Operation string            `json:"operation"`
				Args      map[string]string `json:"args"`
				Request   struct {
					Method string            `json:"method"`
					Path   string            `json:"path"`
					Query  map[string]string `json:"query"`
					Body   any               `json:"body"`
				} `json:"request"`
				Status   int            `json:"status"`
				Response map[string]any `json:"response"`
			} `json:"calls"`
		} `json:"bindings"`
	}
	if err := json.Unmarshal(repoFile(t, "docs/contract/test-vectors.json"), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Bindings.Calls) == 0 {
		t.Fatal("no calls")
	}
	app, ctx := v.Bindings.App, context.Background()
	for _, call := range v.Bindings.Calls {
		t.Run(call.Operation, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := map[string]string{}
				for k := range r.URL.Query() {
					query[k] = r.URL.Query().Get(k)
				}
				var body any
				if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
					_ = json.Unmarshal(raw, &body)
				}
				want := call.Request
				if r.Method != want.Method || r.URL.Path != want.Path || !reflect.DeepEqual(query, want.Query) ||
					!reflect.DeepEqual(body, want.Body) {
					t.Errorf("request %s %s %v %v, want %+v", r.Method, r.URL.Path, query, body, want)
				}
				w.WriteHeader(call.Status)
				_ = json.NewEncoder(w).Encode(call.Response)
			}))
			defer srv.Close()
			c := matura.NewClient(srv.URL, app, "secret")
			a := call.Args
			var out any
			var err error
			switch call.Operation {
			case "bindings":
				var items []matura.Binding
				items, err = c.Bindings(ctx, app, a["tenant"])
				out = map[string]any{"items": items}
			case "binding":
				out, err = c.Binding(ctx, app, a["tenant"], a["service"])
			case "register_binding":
				out, err = c.RegisterBinding(ctx, app, a["tenant"], a["service"], matura.StorageRegistration{
					LocationLabel: a["location_label"], DatabaseName: a["database_name"], SchemaName: a["schema_name"]})
			case "binding_ready":
				out, err = c.BindingReady(ctx, app, a["tenant"], a["service"])
			case "binding_deleted":
				out, err = c.BindingDeleted(ctx, app, a["tenant"], a["service"])
			case "binding_credentials":
				out, err = c.BindingCredentials(ctx, app, a["tenant"], a["service"], a["purpose"])
			case "app_binding_credentials":
				out, err = c.AppBindingCredentials(ctx, app, a["service"], a["purpose"])
			default:
				t.Fatalf("unknown operation %q", call.Operation)
			}
			if call.Status >= 400 {
				var api *matura.APIError
				if !errors.As(err, &api) || api.Status != call.Status {
					t.Fatalf("err = %v, want status %d", err, call.Status)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(out)
			var got any
			_ = json.Unmarshal(raw, &got)
			if missing := notHeld(call.Response, got); missing != "" {
				t.Errorf("the result lacks %s: %s", missing, raw)
			}
		})
	}
	// without a tenant nothing is asked
	c := matura.NewClient("http://127.0.0.1:1", app, "secret")
	if _, err := c.BindingCredentials(ctx, app, "", "main", ""); err == nil || errors.As(err, new(*matura.APIError)) {
		t.Fatalf("credentials without a tenant: %v", err)
	}
}

// notHeld names the first value of want (nulls aside) that got does not hold.
func notHeld(want, got any) string {
	switch w := want.(type) {
	case nil:
		return ""
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return "an object"
		}
		for k, v := range w {
			if m := notHeld(v, g[k]); m != "" {
				return k + ": " + m
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return "the items"
		}
		for i := range w {
			if m := notHeld(w[i], g[i]); m != "" {
				return m
			}
		}
	default:
		if !reflect.DeepEqual(want, got) {
			b, _ := json.Marshal(want)
			return string(b)
		}
	}
	return ""
}
