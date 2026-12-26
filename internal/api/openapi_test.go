// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
)

// openAPIAliases maps operations the document lists as their own paths to the router pattern that serves them:
// colon actions inside a path segment are dispatched by one handler on the wildcard.
var openAPIAliases = map[string]string{
	"GET /": "GET /{$}",
	"POST /v1/apps/{app}/placements/{tid}:ready":                              "POST /v1/apps/{app}/placements/{tid}",
	"POST /v1/apps/{app}/placements/{tid}:deleted":                            "POST /v1/apps/{app}/placements/{tid}",
	"POST /v1/apps/{app}/bindings/{service}:ready":                            "POST /v1/apps/{app}/bindings/{service}",
	"POST /v1/apps/{app}/bindings/{service}:deleted":                          "POST /v1/apps/{app}/bindings/{service}",
	"POST /v1/tenants/{tid}/invitations/{id}:resend":                          "POST /v1/tenants/{tid}/invitations/{id}",
	"POST /v1/tenants/{tid}/agents/{id}:rotate-secret":                        "POST /v1/tenants/{tid}/agents/{id}",
	"POST /v1/tenants/{tid}:restore":                                          "POST /v1/tenants/{tid}",
	"POST /v1/tenants/{tid}/support-access/{id}:approve":                      "POST /v1/tenants/{tid}/support-access/{id}",
	"POST /v1/tenants/{tid}/support-access/{id}:deny":                         "POST /v1/tenants/{tid}/support-access/{id}",
	"POST /v1/tenants/{tid}/support-access/{id}:revoke":                       "POST /v1/tenants/{tid}/support-access/{id}",
	"POST /admin/v1/tenants/{tid}:suspend":                                    "POST /admin/v1/tenants/{tid}",
	"POST /admin/v1/tenants/{tid}:resume":                                     "POST /admin/v1/tenants/{tid}",
	"POST /admin/v1/tenants/{tid}:restore":                                    "POST /admin/v1/tenants/{tid}",
	"POST /admin/v1/tenants/{tid}/support-access/{id}:end":                    "POST /admin/v1/tenants/{tid}/support-access/{id}",
	"POST /v1/apps/{app}/tenants/{tid}:check":                                 "POST /v1/apps/{app}/tenants/{tid}",
	"POST /v1/apps/{app}/tenants/{tid}:batch-check":                           "POST /v1/apps/{app}/tenants/{tid}",
	"POST /v1/apps/{app}/tenants/{tid}:list-objects":                          "POST /v1/apps/{app}/tenants/{tid}",
	"POST /v1/apps/{app}/tenants/{tid}:list-users":                            "POST /v1/apps/{app}/tenants/{tid}",
	"POST /v1/tenants/{tid}/members/{uid}:sign-out":                           "POST /v1/tenants/{tid}/members/{uid}",
	"POST /v1/tenants/{tid}/members/{uid}:reset-mfa":                          "POST /v1/tenants/{tid}/members/{uid}",
	"POST /v1/tenants/{tid}/members/{uid}:revoke-tokens":                      "POST /v1/tenants/{tid}/members/{uid}",
	"POST /admin/v1/users/{uid}:revoke-tokens":                                "POST /admin/v1/users/{uid}",
	"POST /v1/tenants/{tid}/access-reviews/{id}:complete":                     "POST /v1/tenants/{tid}/access-reviews/{id}",
	"POST /v1/tenants/{tid}/access-reviews/{id}:cancel":                       "POST /v1/tenants/{tid}/access-reviews/{id}",
	"POST /v1/tenants/{tid}/domains/{domain}:verify":                          "POST /v1/tenants/{tid}/domains/{domain}",
	"POST /admin/v1/billing/exports/{provider}:rewind":                        "POST /admin/v1/billing/exports/{provider}",
	"POST /admin/v1/billing/dead-letters/{id}:replay":                         "POST /admin/v1/billing/dead-letters/{id}",
	"POST /admin/v1/apps/{slug}/webhooks/{id}:restart":                        "POST /admin/v1/apps/{slug}/webhooks/{id}",
	"POST /admin/v1/apps/{slug}/webhooks/{id}:rotate-secret":                  "POST /admin/v1/apps/{slug}/webhooks/{id}",
	"POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}:data-deleted": "POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}",
	"POST /v1/tenants/{tid}/assistant/actions/{id}:confirm":                   "POST /v1/tenants/{tid}/assistant/actions/{id}",
	"POST /v1/tenants/{tid}/assistant/actions/{id}:cancel":                    "POST /v1/tenants/{tid}/assistant/actions/{id}",
	// a task form's submit and cancel
	"POST /v1/tenants/{tid}/assistant/conversations/{id}/tasks/{form_id}:submit": "POST /v1/tenants/{tid}/assistant/conversations/{id}/tasks/{form_id}",
	"POST /v1/tenants/{tid}/assistant/conversations/{id}/tasks/{form_id}:cancel": "POST /v1/tenants/{tid}/assistant/conversations/{id}/tasks/{form_id}",
	"POST /admin/v1/apps/{slug}/data/{service}:approve":                          "POST /admin/v1/apps/{slug}/data/{service}",
	"POST /admin/v1/data-runs/{id}:vouch":                                        "POST /admin/v1/data-runs/{id}",
	"POST /v1/apps/{app}/data/erasures/{run}:report":                             "POST /v1/apps/{app}/data/erasures/{run}",
	"POST /v1/apps/{app}/users/{uid}:erased":                                     "POST /v1/apps/{app}/users/{uid}",
	"POST /v1/apps/{app}/tenants/{tid}/approvals/{id}:use":                       "POST /v1/apps/{app}/tenants/{tid}/approvals/{id}",
	"POST /v1/me/approvals/{id}:approve":                                         "POST /v1/me/approvals/{id}",
	"POST /v1/me/approvals/{id}:refuse":                                          "POST /v1/me/approvals/{id}",
	// the Portal API's CORS preflight is one route for every path under it, outside authentication (cors.go)
	"OPTIONS /v1/portal/{org}":      "OPTIONS /v1/portal/",
	"OPTIONS /v1/portal/{org}/apps": "OPTIONS /v1/portal/",
}

var openAPIMethods = []string{"get", "put", "post", "delete", "patch", "head", "options", "trace"}

func loadOpenAPI(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("api/openapi.yaml: %v", err)
	}
	return doc
}

// TestOpenAPIMatchesRoutes fails when a route is served but not documented, or documented but not served.
func TestOpenAPIMatchesRoutes(t *testing.T) {
	doc := loadOpenAPI(t)
	paths, _ := doc["paths"].(map[string]any)
	if len(paths) == 0 {
		t.Fatal("api/openapi.yaml has no paths")
	}

	documented := map[string]bool{}
	ops := 0
	for path, item := range paths {
		pi, _ := item.(map[string]any)
		for _, m := range openAPIMethods {
			if _, ok := pi[m]; !ok {
				continue
			}
			ops++
			op := strings.ToUpper(m) + " " + path
			if target, ok := openAPIAliases[op]; ok {
				op = target
			}
			documented[op] = true
		}
	}
	for alias := range openAPIAliases {
		path := alias[strings.Index(alias, " ")+1:]
		if _, ok := paths[path]; !ok {
			t.Errorf("alias %q names a path the document does not have", alias)
		}
	}

	server := api.New(nil, nil, nil, nil)
	served := map[string]bool{}
	for _, r := range server.Routes() {
		if served[r] {
			t.Errorf("route %q registered twice", r)
		}
		served[r] = true
	}
	if !served["POST /internal/v1/token-context"] {
		t.Error("Routes() should list the internal routes even when they are not enabled")
	}

	for r := range served {
		if !documented[r] {
			t.Errorf("route %q is served but not in api/openapi.yaml", r)
		}
	}
	for r := range documented {
		if !served[r] {
			t.Errorf("api/openapi.yaml documents %q, which is not served", r)
		}
	}
	t.Logf("%d routes served, %d operations documented", len(served), ops)
}

// TestOpenAPIOperations checks every operation is complete enough for generated clients.
func TestOpenAPIOperations(t *testing.T) {
	doc := loadOpenAPI(t)
	if v, _ := doc["openapi"].(string); !strings.HasPrefix(v, "3.1") {
		t.Errorf("openapi = %q, want 3.1.x", v)
	}
	paths, _ := doc["paths"].(map[string]any)
	ids := map[string]string{}
	wildcard := regexp.MustCompile(`\{([^}]+)\}`)
	for path, item := range paths {
		pi, _ := item.(map[string]any)
		for _, m := range openAPIMethods {
			raw, ok := pi[m]
			if !ok {
				continue
			}
			name := strings.ToUpper(m) + " " + path
			op, _ := raw.(map[string]any)
			id, _ := op["operationId"].(string)
			switch {
			case id == "":
				t.Errorf("%s has no operationId", name)
			case ids[id] != "":
				t.Errorf("operationId %q is used by %s and %s", id, ids[id], name)
			default:
				ids[id] = name
			}
			if s, _ := op["summary"].(string); strings.TrimSpace(s) == "" {
				t.Errorf("%s has no summary", name)
			}
			if rs, _ := op["responses"].(map[string]any); len(rs) == 0 {
				t.Errorf("%s has no responses", name)
			}

			// every path wildcard is declared as a path parameter, on the path or the operation
			declared := map[string]bool{}
			for _, list := range []any{pi["parameters"], op["parameters"]} {
				ps, _ := list.([]any)
				for _, p := range ps {
					pm, _ := p.(map[string]any)
					if ref, ok := pm["$ref"].(string); ok {
						pm, _ = resolveRef(doc, ref).(map[string]any)
					}
					if pm["in"] == "path" {
						declared[fmt.Sprint(pm["name"])] = true
					}
				}
			}
			for _, w := range wildcard.FindAllStringSubmatch(path, -1) {
				if !declared[w[1]] {
					t.Errorf("%s does not declare path parameter %q", name, w[1])
				}
			}
		}
	}
}

// TestOpenAPIRefsResolve checks every $ref points at something in the document.
func TestOpenAPIRefsResolve(t *testing.T) {
	doc := loadOpenAPI(t)
	var walk func(at string, v any)
	walk = func(at string, v any) {
		switch v := v.(type) {
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				if !strings.HasPrefix(ref, "#/") {
					t.Errorf("%s: $ref %q is not local", at, ref)
				} else if resolveRef(doc, ref) == nil {
					t.Errorf("%s: $ref %q does not resolve", at, ref)
				}
			}
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				walk(at+"/"+k, v[k])
			}
		case []any:
			for i, e := range v {
				walk(fmt.Sprintf("%s/%d", at, i), e)
			}
		}
	}
	walk("#", doc)
}

// resolveRef follows a local JSON pointer ("#/components/schemas/Tenant"); nil when it leads nowhere.
func resolveRef(doc map[string]any, ref string) any {
	var cur any = doc
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		part = strings.NewReplacer("~1", "/", "~0", "~").Replace(part)
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		if cur, ok = m[part]; !ok {
			return nil
		}
	}
	return cur
}

// TestOpenAPIStatusChanges: the statuses the document lists for a change of a workspace or a member are those the
// server takes; the others of the resource's own schema are answers only.
func TestOpenAPIStatusChanges(t *testing.T) {
	doc := loadOpenAPI(t)
	statuses := func(ref string) []string {
		t.Helper()
		schema, _ := resolveRef(doc, ref).(map[string]any)
		values, _ := schema["enum"].([]any)
		if len(values) == 0 {
			t.Fatalf("%s lists no values", ref)
		}
		out := make([]string, 0, len(values))
		for _, v := range values {
			out = append(out, fmt.Sprint(v))
		}
		return out
	}

	srv := setup(t)
	owner := client{t: t, srv: srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	ws := owner.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/workspaces", map[string]any{"name": "Research"})
	member := client{t: t, srv: srv, user: ids.New()}
	member.must(http.StatusOK, "GET", "/v1/me", nil)
	owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members", map[string]any{"user_id": member.user})

	for _, c := range []struct{ at, schema, path string }{
		{"~1v1~1tenants~1{tid}~1workspaces~1{wid}", "Workspace", "/v1/tenants/" + tid + "/workspaces/" + ws["id"].(string)},
		{"~1v1~1tenants~1{tid}~1members~1{uid}", "Membership", "/v1/tenants/" + tid + "/members/" + member.user.String()},
	} {
		taken := statuses("#/paths/" + c.at + "/patch/requestBody/content/application~1json/schema/properties/status")
		for _, status := range statuses("#/components/schemas/" + c.schema + "/properties/status") {
			if slices.Contains(taken, status) {
				owner.must(http.StatusOK, "PATCH", c.path, map[string]any{"status": status})
			} else {
				owner.problem(http.StatusUnprocessableEntity, "invalid", "PATCH", c.path, map[string]any{"status": status})
			}
		}
	}
}

// TestOpenAPIIdempotencyKey: the operations that take an Idempotency-Key say so. Server.idempotent honours it on every
// POST of the two APIs but the assistant's turn, which streams, and on no other method.
func TestOpenAPIIdempotencyKey(t *testing.T) {
	doc := loadOpenAPI(t)
	for path, item := range doc["paths"].(map[string]any) {
		pi, _ := item.(map[string]any)
		for _, m := range openAPIMethods {
			op, ok := pi[m].(map[string]any)
			if !ok || strings.HasPrefix(path, "/scim/") { // honoured there too, but SCIM knows no such header
				continue
			}
			list, _ := op["parameters"].([]any)
			listed := slices.ContainsFunc(list, func(p any) bool {
				pm, _ := p.(map[string]any)
				return pm["$ref"] == "#/components/parameters/IdempotencyKey"
			})
			want := m == "post" && (strings.HasPrefix(path, "/v1/") || strings.HasPrefix(path, "/admin/v1/")) &&
				!strings.HasSuffix(path, "/turns")
			if listed != want {
				t.Errorf("%s %s lists IdempotencyKey: %v, want %v", strings.ToUpper(m), path, listed, want)
			}
		}
	}
}

// TestOpenAPIRequestsAreClosed: the server refuses a field it does not know (decode), so every object of a JSON
// request body says that it takes no others. A closed schema cannot be extended by allOf, which would refuse the
// fields of the other parts; such a composition is closed as a whole (unevaluatedProperties).
func TestOpenAPIRequestsAreClosed(t *testing.T) {
	doc := loadOpenAPI(t)
	// what the server passes on or reads by itself: an authorization model's JSON form, evidence of the other kinds,
	// and a plan's meters, where a key it does not know is ignored
	free := []string{"authorization.model", "details", "meters.*"}
	var walk func(at string, v any, part bool, seen []string)
	walk = func(at string, v any, part bool, seen []string) {
		s, _ := v.(map[string]any)
		if s == nil {
			return
		}
		if ref, ok := s["$ref"].(string); ok {
			if slices.Contains(seen, ref) {
				return
			}
			walk(at, resolveRef(doc, ref), part, append(slices.Clone(seen), ref))
			return
		}
		for _, f := range free {
			if strings.HasSuffix(at, f) {
				return
			}
		}
		props, _ := s["properties"].(map[string]any)
		all, _ := s["allOf"].([]any)
		_, maps := s["additionalProperties"].(map[string]any)
		_, said := s["additionalProperties"]
		closed := s["additionalProperties"] == false
		switch {
		case part && closed:
			t.Errorf("%s: a part of allOf is closed, which refuses the fields of the others", at)
		case len(all) > 0 && !part && s["unevaluatedProperties"] != false:
			t.Errorf("%s: allOf without unevaluatedProperties: false", at)
		case s["type"] == "object" && !part && !said && len(all) == 0:
			t.Errorf("%s: an object that does not say whether it takes other fields", at)
		}
		for name, p := range props {
			walk(at+"."+name, p, false, seen)
		}
		walk(at+"[]", s["items"], false, seen)
		if maps {
			walk(at+".*", s["additionalProperties"], false, seen)
		}
		for _, k := range []string{"allOf", "oneOf", "anyOf"} {
			parts, _ := s[k].([]any)
			for _, p := range parts {
				walk(at, p, k == "allOf" && len(parts) > 1, seen)
			}
		}
	}
	bodies := 0
	for path, item := range doc["paths"].(map[string]any) {
		if strings.HasPrefix(path, "/scim/") { // RFC 7644: unknown attributes are ignored
			continue
		}
		for _, m := range openAPIMethods {
			op, _ := item.(map[string]any)[m].(map[string]any)
			body, _ := op["requestBody"].(map[string]any)
			content, _ := body["content"].(map[string]any)
			js, _ := content["application/json"].(map[string]any)
			if js == nil {
				continue
			}
			bodies++
			walk(strings.ToUpper(m)+" "+path+" ", js["schema"], false, nil)
		}
	}
	if bodies < 80 {
		t.Fatalf("only %d request bodies found", bodies)
	}
}
