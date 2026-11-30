// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestSCIMFilterParsing(t *testing.T) {
	ok := map[string][]scimCond{
		`userName eq "a@b.test"`: {{Attr: "userName", Op: "eq", Value: "a@b.test"}},
		`emails[type eq "work"].value eq "x\"y"`: {{Attr: "emails", Bracket: []scimCond{{Attr: "type", Op: "eq",
			Value: "work"}}, Sub: "value", Op: "eq", Value: `x"y`}},
		`members[value eq "u1"]`: {{Attr: "members", Bracket: []scimCond{{Attr: "value", Op: "eq", Value: "u1"}}}},
		`id eq "g" AND members[value eq "u"]`: {{Attr: "id", Op: "eq", Value: "g"},
			{Attr: "members", Bracket: []scimCond{{Attr: "value", Op: "eq", Value: "u"}}}},
		`urn:ietf:params:scim:schemas:core:2.0:User:userName eq "z"`: {{Attr: "userName", Op: "eq", Value: "z"}},
		`active eq false`: {{Attr: "active", Op: "eq", Value: false}},
	}
	for in, want := range ok {
		got, err := parseSCIMFilter(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v %v", in, got, err)
		}
	}
	for _, bad := range []string{`userName sw "a"`, `a eq "x" or b eq "y"`, `(a eq "x")`, `userName eq`,
		`userName eq "open`, `emails[type eq "work"`, `userName`} {
		if _, err := parseSCIMFilter(bad); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
}

func TestSCIMPatchEngine(t *testing.T) {
	res := func() map[string]any {
		var m map[string]any
		_ = json.Unmarshal([]byte(`{"userName":"a","active":true,"name":{"givenName":"A"},
			"emails":[{"value":"a@x.test","type":"work","primary":true},{"value":"a@home.test","type":"home"}],
			"members":[{"value":"u1"},{"value":"u2"}]}`), &m)
		return m
	}
	cases := []struct {
		name  string
		ops   string
		check func(map[string]any) bool
	}{
		{"no path merges", `[{"op":"replace","value":{"active":false,"name":{"familyName":"B"}}}]`,
			func(m map[string]any) bool {
				n := m["name"].(map[string]any)
				return m["active"] == false && n["givenName"] == "A" && n["familyName"] == "B"
			}},
		{"filtered sub-attribute", `[{"op":"Replace","path":"emails[type eq \"work\"].value","value":"new@x.test"}]`,
			func(m map[string]any) bool { return m["emails"].([]any)[0].(map[string]any)["value"] == "new@x.test" }},
		{"filter without match adds", `[{"op":"add","path":"emails[type eq \"other\"].value","value":"o@x.test"}]`,
			func(m map[string]any) bool { return len(m["emails"].([]any)) == 3 }},
		{"remove by filter", `[{"op":"remove","path":"members[value eq \"u1\"]"}]`,
			func(m map[string]any) bool { return len(m["members"].([]any)) == 1 }},
		{"remove by value list", `[{"op":"Remove","path":"members","value":[{"value":"U2"}]}]`,
			func(m map[string]any) bool { return len(m["members"].([]any)) == 1 }},
		{"add de-duplicates", `[{"op":"add","path":"members","value":[{"value":"u2"},{"value":"u3"}]}]`,
			func(m map[string]any) bool { return len(m["members"].([]any)) == 3 }},
		{"extension attribute", `[{"op":"add","path":"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:manager.value","value":"m"}]`,
			func(m map[string]any) bool {
				return m[scimEnterprise].(map[string]any)["manager"].(map[string]any)["value"] == "m"
			}},
		{"case-insensitive names", `[{"op":"replace","path":"NAME.GIVENNAME","value":"Z"}]`,
			func(m map[string]any) bool { return m["name"].(map[string]any)["givenName"] == "Z" }},
		{"remove sub-attribute", `[{"op":"remove","path":"name.givenName"}]`,
			func(m map[string]any) bool { return len(m["name"].(map[string]any)) == 0 }},
	}
	for _, c := range cases {
		var ops []scimPatchOperation
		if err := json.Unmarshal([]byte(c.ops), &ops); err != nil {
			t.Fatal(err)
		}
		m := res()
		if err := applySCIMPatch(m, ops); err != nil || !c.check(m) {
			t.Errorf("%s: %v %v", c.name, m, err)
		}
	}
	for _, bad := range []string{`[]`, `[{"op":"move","path":"a"}]`, `[{"op":"remove"}]`, `[{"op":"add","value":3}]`} {
		var ops []scimPatchOperation
		_ = json.Unmarshal([]byte(bad), &ops)
		if err := applySCIMPatch(res(), ops); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
}

// TestSCIMBulkReferences (B13): bulkId references are resolved where they stand for a resource, never inside other
// text, so a display name that contains "bulkId:x" is kept as it is.
func TestSCIMBulkReferences(t *testing.T) {
	created := map[string]string{"u1": "id-1", "g.1": "id-2"}
	res := bulkResolver{created: created}
	if got := res.path("/Users/bulkId:u1"); got != "/Users/id-1" || res.missing != "" {
		t.Fatalf("path: %s %q", got, res.missing)
	}
	if got := res.path("/Groups/xbulkId:u1"); got != "/Groups/xbulkId:u1" {
		t.Fatalf("a segment that only contains a reference was changed: %s", got)
	}
	in := `{"displayName":"Team bulkId:u1","externalId":"bulkId:u1","members":[{"value":"bulkId:u1","display":"bulkId:u1"},
		{"$ref":"bulkId:g.1"}],"n":12345678901234567890,
		"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User":{"manager":"bulkId:u1"},
		"Operations":[{"op":"remove","path":"members[value eq \"bulkId:u1\"]"},
			{"op":"add","path":"members","value":[{"value":"bulkId:g.1"}]},
			{"op":"replace","path":"manager","value":"bulkId:u1"},
			{"op":"replace","path":"title","value":"see bulkId:u1"}]}`
	var got map[string]any
	if err := json.Unmarshal(res.data(json.RawMessage(in)), &got); err != nil || res.missing != "" {
		t.Fatalf("%v %q", err, res.missing)
	}
	var want map[string]any
	_ = json.Unmarshal([]byte(`{"displayName":"Team bulkId:u1","externalId":"bulkId:u1","members":[{"value":"id-1","display":"bulkId:u1"},
		{"$ref":"id-2"}],"n":12345678901234567890,
		"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User":{"manager":"id-1"},
		"Operations":[{"op":"remove","path":"members[value eq \"id-1\"]"},
			{"op":"add","path":"members","value":[{"value":"id-2"}]},
			{"op":"replace","path":"manager","value":"id-1"},
			{"op":"replace","path":"title","value":"see bulkId:u1"}]}`), &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resolved:\n%v\nwant:\n%v", got, want)
	}
	// data without a reference is passed on byte for byte
	plain := json.RawMessage(`{"displayName":"bulkId:u1 and friends",  "n":1.0}`)
	if got := res.data(plain); string(got) != string(plain) {
		t.Fatalf("data without references was rewritten: %s", got)
	}
	// a reference to nothing created earlier is reported, in data and in a PATCH filter alike
	for _, in := range []string{`{"members":[{"value":"bulkId:nope"}]}`, `{"Operations":[{"op":"remove","path":"members[value eq \"bulkId:nope\"]"}]}`} {
		r := bulkResolver{created: created}
		r.data(json.RawMessage(in))
		if r.missing != "nope" {
			t.Fatalf("%s: missing %q", in, r.missing)
		}
	}
	r := bulkResolver{created: created}
	if r.path("/Users/bulkId:nope"); r.missing != "nope" {
		t.Fatalf("path: missing %q", r.missing)
	}
}

// TestSCIMFailDatabaseLimit: a statement or lock limit answers 503 with Retry-After, so that the identity provider
// tries again, instead of 500.
func TestSCIMFailDatabaseLimit(t *testing.T) {
	s := New(nil, DevAuthenticator{}, nil, nil)
	for _, code := range []string{"57014", "55P03"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/scim/v2/tenants/t/Users/u", nil)
		s.scimFail(w, r, fmt.Errorf("replace user: %w", &pgconn.PgError{Code: code}))
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "5" || body["status"] != "503" ||
			body["detail"] != "the database was busy; retry" || w.Header().Get("Content-Type") != scimContentType {
			t.Fatalf("%s: %d %v %s", code, w.Code, w.Header(), w.Body)
		}
	}
	// any other database error is still a 500
	w := httptest.NewRecorder()
	s.scimFail(w, httptest.NewRequest("GET", "/scim/v2/tenants/t/Users", nil), &pgconn.PgError{Code: "23502"})
	if w.Code != http.StatusInternalServerError || w.Header().Get("Retry-After") != "" {
		t.Fatalf("other error: %d %v", w.Code, w.Header())
	}
}
