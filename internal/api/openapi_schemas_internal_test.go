// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	apispec "github.com/marunsct/Platform/api"
	"github.com/marunsct/Platform/internal/assistant"
	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/readiness"
	"github.com/marunsct/Platform/internal/store"
)

// schemaTypes says which Go type the server encodes, or decodes, as each schema of api/openapi.yaml. The types these
// hold are compared too, where the schema describes them. A new resource belongs here.
var schemaTypes = map[string]any{
	"AccessReview":             store.AccessReview{},
	"AccessReviewItem":         store.AccessReviewItem{},
	"Agent":                    store.Agent{},
	"App":                      store.App{},
	"AppApproval":              appApproval{},
	"AppClientResult":          ClientResult{},
	"AppDataOverview":          store.AppData{},
	"AppIsolation":             store.AppIsolation{},
	"AppRole":                  store.Role{},
	"AppSecret":                store.AppSecret{},
	"AppStorage":               store.AppStorage{},
	"AppTenantChoice":          appTenantChoice{},
	"AppWebhookResult":         store.WebhookResult{},
	"Approval":                 store.Approval{},
	"AssistantAction":          store.AssistantAction{},
	"AssistantAskWidget":       assistant.AskWidget{},
	"AssistantCard":            assistant.Card{},
	"AssistantConversation":    store.AssistantConversation{},
	"AssistantFormWidget":      assistant.FormWidget{},
	"AssistantMessage":         store.AssistantMessage{},
	"AssistantNextWidget":      assistant.NextWidget{},
	"AssistantOutcome":         assistantOutcome{},
	"AssistantTestResult":      provider.TestResult{},
	"AssistantThread":          store.AssistantThread{},
	"AssistantUsage":           store.AssistantUsage{},
	"AuditEvent":               store.AuditEvent{},
	"AuditSink":                store.AuditSink{},
	"AuditVerification":        store.AuditVerification{},
	"BillingCustomer":          store.BillingCustomer{},
	"Binding":                  store.Binding{},
	"BindingCredentials":       store.ServiceCredentials{},
	"Consent":                  store.Consent{},
	"ConsentRequest":           store.ConsentRequest{},
	"Credentials":              store.Credentials{},
	"DBServer":                 store.DBServer{},
	"DBServerCheck":            store.ServerCheck{},
	"DataCheck":                store.DataCheck{},
	"DataKey":                  store.DataKey{},
	"DataLogin":                store.DataLogin{},
	"DataRun":                  store.DataRun{},
	"Domain":                   domainOut{},
	"Entitlements":             store.Entitlements{},
	"Evidence":                 store.EvidenceRecord{},
	"Grant":                    store.Grant{},
	"Invitation":               store.Invitation{},
	"InvitationPreview":        store.InvitationPreview{},
	"IsolationLevel":           store.IsolationLevel{},
	"Job":                      store.Job{},
	"LauncherItem":             store.LauncherItem{},
	"Limits":                   store.Limits{},
	"Manifest":                 store.Manifest{},
	"MemberAccess":             store.MemberAccess{},
	"Membership":               store.Membership{},
	"MeterUse":                 store.MeterUse{},
	"MyIdentities":             myIdentitiesOut{},
	"OperatorToken":            store.OperatorToken{},
	"Placement":                store.Placement{},
	"Plan":                     store.Plan{},
	"PortalApp":                portalApp{},
	"PortalConnection":         portalConnection{},
	"PortalInfo":               portalInfo{},
	"PublicIsolationLevel":     store.PublicLevel{},
	"PublicManifest":           store.PublicManifest{},
	"ReadinessReport":          readiness.Report{},
	"ReadinessTenant":          readiness.TenantResult{},
	"Retention":                store.Retention{},
	"Revocation":               store.Revocation{},
	"RoleCollection":           store.RoleCollection{},
	"RoleCollectionAssigned":   store.CollectionAssigned{},
	"RoleCollectionAssignment": store.RoleCollectionAssignment{},
	"SSOConnection":            ssoOut{},
	"SecurityPolicy":           store.SecurityPolicy{},
	"ServiceInstanceCheck":     instanceCheck{},
	"Session":                  sessionOut{},
	"SignupLink":               signupLinkOut{},
	"SupportAccess":            store.SupportAccess{},
	"Tenant": struct {
		tenantOut
		Portal *store.PortalPlace `json:"portal,omitempty"`
	}{},
	"TenantAccess":  store.TenantAccess{},
	"TenantApp":     store.TenantApp{},
	"TenantAppData": store.OrgData{},
	"TenantBundle":  store.TenantBundle{},
	"TenantExport":  store.TenantExport{},
	"TenantLeft":    store.TenantLeft{},
	"TenantKeyInfo": store.TenantKeyInfo{},
	"TenantPortal":  store.TenantPortal{},
	"TokenContext":  store.TokenContext{},
	"Trust":         readiness.Trust{},
	"UsageEvent":    store.UsageEvent{},
	"UsageHistory":  store.UsageHistory{},
	"User":          store.User{},
	"UserData":      store.UserData{},
	"Webhook":       store.Webhook{},
	"Workspace":     store.Workspace{},
}

// requestTypes are the types the server decodes only: a pointer there says whether a member was sent, not that it may
// be null.
var requestTypes = map[string]any{
	"AssistantSettingsUpdate": assistantUpdate{},
	"PermissionQueryOptions":  permissionQuery{},
	"RelationTuple":           tupleIn{},
	"SSOSettings":             ssoIn{},
	"SignInReport":            signInReport{},
	"TenantPortalUpdate":      portalIn{},
	"AppDeletionReport":       store.AppDataReport{},
}

// onlySometimes are members of a schema that the Go type of some answers does not have, by that type: the document
// has one schema for the resource, and these are optional in it.
var onlySometimes = map[reflect.Type][]string{
	reflect.TypeFor[store.Tenant]():     {"access", "portal"},      // tenantOut, tenantWithPortal
	reflect.TypeFor[store.SignupLink](): {"joins_per_hour", "url"}, // signupLinkOut
}

// neverSent are members of a type shared with another answer that an answer does not fill.
var neverSent = []string{"AppClientResult.changes[].effect"}

// jsonField is a member encoding/json writes for a struct.
type jsonField struct {
	typ      reflect.Type
	optional bool // omitempty or omitzero
}

// jsonFields are the members of t's JSON form, those of embedded structs among them.
func jsonFields(t reflect.Type) map[string]jsonField {
	out := map[string]jsonField{}
	for i := range t.NumField() {
		f := t.Field(i)
		tag, has := f.Tag.Lookup("json")
		name, opts, _ := strings.Cut(tag, ",")
		inner := f.Type
		if inner.Kind() == reflect.Pointer {
			inner = inner.Elem()
		}
		switch {
		case tag == "-":
		case f.Anonymous && name == "" && inner.Kind() == reflect.Struct:
			for k, v := range jsonFields(inner) {
				if _, ok := out[k]; !ok {
					out[k] = v
				}
			}
		case !f.IsExported():
		case !has:
			out[f.Name] = jsonField{typ: f.Type}
		default:
			out[name] = jsonField{typ: f.Type, optional: strings.Contains(opts, "omit")}
		}
	}
	return out
}

// schemaSet compares schemas with types.
type schemaSet struct {
	t    *testing.T
	doc  map[string]any
	seen map[reflect.Type]bool
	n    int
	// request: these are types the server decodes
	request bool
}

func (c *schemaSet) resolve(v any) map[string]any {
	s, _ := v.(map[string]any)
	for {
		ref, ok := s["$ref"].(string)
		if !ok {
			return s
		}
		var cur any = c.doc
		for _, k := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			cur = cur.(map[string]any)[k]
		}
		s = cur.(map[string]any)
	}
}

// object merges the properties and the required members a schema has, those of its parts included; of alternatives
// (oneOf, anyOf) nothing is required.
func (c *schemaSet) object(v any) (props map[string]any, required []string) {
	s := c.resolve(v)
	props = map[string]any{}
	for k, p := range asObject(s["properties"]) {
		props[k] = p
	}
	for _, r := range asSlice(s["required"]) {
		required = append(required, r.(string))
	}
	for _, k := range []string{"allOf", "oneOf", "anyOf"} {
		for _, part := range asSlice(s[k]) {
			p, r := c.object(part)
			for name, x := range p {
				if _, ok := props[name]; !ok {
					props[name] = x
				}
			}
			if k == "allOf" {
				required = append(required, r...)
			}
		}
	}
	return props, required
}

func asObject(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asSlice(v any) []any           { l, _ := v.([]any); return l }

var (
	jsonMarshaler   = reflect.TypeFor[json.Marshaler]()
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textMarshaler   = reflect.TypeFor[encoding.TextMarshaler]()
)

// jsonKind is the JSON type a Go type is encoded as; "" when only its value says.
func jsonKind(t reflect.Type) string {
	switch {
	case t == reflect.TypeFor[time.Time]():
		return "string"
	case t.Implements(jsonMarshaler), reflect.PointerTo(t).Implements(jsonUnmarshaler), t.Kind() == reflect.Interface:
		return ""
	case t.Implements(textMarshaler):
		return "string"
	}
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return "string" // base64
		}
		return "array"
	case reflect.Map, reflect.Struct:
		return "object"
	case reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Pointer:
		return jsonKind(t.Elem())
	}
	return "integer"
}

// kinds are the JSON types a schema allows; none when it does not say.
func (c *schemaSet) kinds(v any) (out []string) {
	s := c.resolve(v)
	switch t := s["type"].(type) {
	case string:
		out = append(out, t)
	case []any:
		for _, x := range t {
			out = append(out, x.(string))
		}
	}
	for _, k := range []string{"allOf", "oneOf", "anyOf"} {
		for _, part := range asSlice(s[k]) {
			out = append(out, c.kinds(part)...)
		}
	}
	return out
}

func (c *schemaSet) compare(at string, schema any, t reflect.Type) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	s := c.resolve(schema)
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		if s["items"] != nil {
			c.compare(at+"[]", s["items"], t.Elem())
		}
		return
	case reflect.Map:
		if more := asObject(s["additionalProperties"]); more != nil {
			c.compare(at+".*", more, t.Elem())
		}
		return
	case reflect.Struct:
	default:
		return
	}
	if t.Implements(jsonMarshaler) || reflect.PointerTo(t).Implements(jsonMarshaler) || c.seen[t] {
		return
	}
	props, required := c.object(schema)
	if len(props) == 0 {
		return // the document says no more than that it is an object
	}
	c.seen[t] = true
	c.n++
	fields := jsonFields(t)
	for name, f := range fields {
		p, ok := props[name]
		if !ok && slices.Contains(neverSent, at+"."+name) {
			continue
		}
		if !ok {
			c.t.Errorf("%s: the server has %q (%s), the schema does not", at, name, t)
			continue
		}
		kinds := c.kinds(p)
		if want := jsonKind(f.typ); want != "" && len(kinds) > 0 && !slices.Contains(kinds, want) {
			c.t.Errorf("%s.%s: the server's is %s (%s), the schema's %v", at, name, want, f.typ, kinds)
		}
		if !c.request && f.typ.Kind() == reflect.Pointer && !f.optional && len(kinds) > 0 && !slices.Contains(kinds, "null") {
			c.t.Errorf("%s.%s: the server's may be null, the schema's not", at, name)
		}
		c.compare(at+"."+name, p, f.typ)
	}
	for name := range props {
		if _, ok := fields[name]; !ok && !slices.Contains(onlySometimes[t], name) {
			c.t.Errorf("%s: the schema has %q, the server's %s does not", at, name, t)
		}
	}
	for _, name := range required {
		if fields[name].optional {
			c.t.Errorf("%s: %q is required, and the server's %s leaves it out when it is empty", at, name, t)
		}
	}
}

// TestOpenAPISchemasMatchTypes: the schemas of the document have the members of the Go types the server encodes and
// decodes as them, and require none that may be left out.
func TestOpenAPISchemasMatchTypes(t *testing.T) {
	var doc map[string]any
	if err := yaml.Unmarshal(apispec.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	c := &schemaSet{t: t, doc: doc, seen: map[reflect.Type]bool{}}
	schemas := asObject(asObject(doc["components"])["schemas"])
	for _, types := range []map[string]any{schemaTypes, requestTypes} {
		for _, name := range slices.Sorted(maps.Keys(types)) {
			if schemas[name] == nil {
				t.Errorf("no schema %s", name)
				continue
			}
			clear(c.seen) // a type may have two schemas, and a schema two types
			c.compare(name, schemas[name], reflect.TypeOf(types[name]))
		}
		c.request = true
	}
	if c.n < 200 {
		t.Errorf("only %d types compared", c.n)
	}
}
