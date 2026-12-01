// SPDX-License-Identifier: Apache-2.0

package catalogue

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	apispec "github.com/marunsct/Platform/api"
	"github.com/marunsct/Platform/internal/assistant/knowledge"
)

func load(t *testing.T) *Catalogue {
	t.Helper()
	c, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestCatalogueCoversOpenAPI fails when an operation is added to api/openapi.yaml without deciding what the
// assistant may do with it, or the catalogue names an operation the API no longer has.
func TestCatalogueCoversOpenAPI(t *testing.T) {
	c := load(t)
	for _, id := range c.Unclassified() {
		e := c.spec.ops[id]
		t.Errorf("%s (%s %s) is not classified in internal/assistant/catalogue/catalogue.yaml", id, e.method, e.path)
	}
	for _, id := range c.Unknown() {
		t.Errorf("catalogue.yaml classifies %s, which api/openapi.yaml does not have", id)
	}
	t.Logf("%d operations classified", len(c.Entries()))
}

// TestCatalogueRules checks each entry against what its operation is.
func TestCatalogueRules(t *testing.T) {
	c := load(t)
	ix, err := knowledge.Default()
	if err != nil {
		t.Fatal(err)
	}
	corpus := ix.Corpus()
	counts := map[Class]int{}
	for _, e := range c.Entries() {
		counts[e.Class]++
		op := e.op
		name := e.ID + " (" + e.Method + " " + e.Path + ")"
		backend := slices.Contains(op.security, "appBasic") || slices.Contains(op.security, "internalToken") ||
			slices.Contains(op.security, "scimToken")
		outsideAPI := !strings.HasPrefix(e.Path, "/v1/") && !strings.HasPrefix(e.Path, "/admin/v1/")
		switch {
		case (backend || outsideAPI || op.public) && e.Class != Never:
			t.Errorf("%s: app-backend, internal, SCIM, public and non-API routes must be never, not %s", name, e.Class)
		case e.Class == Read && e.Method != "GET":
			t.Errorf("%s: only a GET can be read", name)
		case e.Method == "GET" && e.Class.Proposable():
			t.Errorf("%s: a GET changes nothing and cannot be %s", name, e.Class)
		}
		if e.Class.Visible() && !corpus.HasAnchor(e.Doc) {
			t.Errorf("%s: doc %q is not a heading of the embedded documentation", name, e.Doc)
		}
		if e.Class.Proposable() || slices.ContainsFunc(e.When, func(r Rule) bool { return r.Class.Proposable() }) {
			if e.Card == "" {
				t.Errorf("%s: a proposable operation needs a card", name)
			}
		}
		needsConfirm := e.Class == Sensitive || slices.ContainsFunc(e.When, func(r Rule) bool { return r.Class == Sensitive })
		if needsConfirm && !slices.Contains([]string{ConfirmEmail, ConfirmOrganisation, ConfirmWord}, e.Confirm) {
			t.Errorf("%s: a sensitive operation needs confirm: email, organisation or confirm", name)
		}
		if e.Page != "" {
			if _, ok := corpus.Screens.Find(e.Page); !ok {
				t.Errorf("%s: page %s is not in docs/assistant/screens.json", name, e.Page)
			}
		}
		if e.Page != "" && e.Class != Handoff && !slices.ContainsFunc(e.When, func(r Rule) bool { return r.Class == Handoff }) {
			t.Errorf("%s: only a handoff has a page", name)
		}
		// card placeholders and resolve keys are path parameters or body fields
		fields := append(e.PathParams(), e.BodyFields()...)
		for _, p := range e.Placeholders() {
			if !slices.Contains(fields, p) {
				t.Errorf("%s: card placeholder {%s} is neither a path parameter nor a body field (%v)", name, p, fields)
			}
		}
		for k, kind := range e.Resolve {
			if !slices.Contains(fields, k) {
				t.Errorf("%s: resolve %s is neither a path parameter nor a body field", name, k)
			}
			if !slices.Contains(ResolveKinds, kind) {
				t.Errorf("%s: resolve %s: kind %q is not one of %v", name, k, kind, ResolveKinds)
			}
		}
		for _, r := range e.When {
			if r.Class == Read {
				t.Errorf("%s: a when rule cannot make a call read", name)
			}
			for _, f := range r.Only {
				if !slices.Contains(e.BodyFields(), f) {
					t.Errorf("%s: when rule names %s, which the body does not have", name, f)
				}
			}
			for f, vals := range r.In {
				enum := e.BodyEnum(f)
				for _, v := range vals {
					if enum != nil && !slices.Contains(enum, v) {
						t.Errorf("%s: when rule: %s is not a value of %s (%v)", name, v, f, enum)
					}
				}
				if enum == nil && !slices.Contains(e.BodyFields(), f) {
					t.Errorf("%s: when rule names %s, which the body does not have", name, f)
				}
			}
		}
		for _, p := range append(slices.Clone(e.Safe), e.Redact...) {
			if e.response.Lookup(p) == nil {
				t.Errorf("%s: %s is not a field of its response", name, p)
			}
		}
		if len(e.Safe) > 0 && !e.Once {
			t.Errorf("%s: safe is for once operations", name)
		}
	}
	t.Logf("classes: %v", counts)
}

var onceTextRE = regexp.MustCompile(`(?i)no-store|shown once|is shown once|in this response only`)

// TestCatalogueOnce catches an operation whose documentation says it answers with a one-time value but that the
// catalogue does not mark once, so that its body would reach the model. The dispatcher (A5) also withholds every
// no-store response at run time; this keeps the catalogue honest.
func TestCatalogueOnce(t *testing.T) {
	c := load(t)
	notOnce := map[string]string{
		"getMe":              "describes the sign-in, holds no secret",
		"previewInvitation":  "never: unauthenticated",
		"discoverSSO":        "never: public",
		"listAgents":         "mentions that the secret was shown once; the list has none",
		"listSCIMTokens":     "mentions that the token was shown once; the list has prefixes only",
		"listAppSecrets":     "mentions that the secret was shown once; the list has none",
		"listWebhooks":       "mentions that the secret was shown once; the list has none",
		"listAuditSinks":     "mentions that the secret was shown once; the list has none",
		"listInvitations":    "mentions that the link was shown once; the list has none",
		"getOwnerInvitation": "mentions that the link was shown once; the record has none",
		"acceptInvitation":   "never",
		"addMember":          "handoff",
		"portalConfig":       "never: the portal's own configuration",
		"previewSignup":      "never: unauthenticated",
		// the assistant's own routes: never called through it
		"confirmAssistantAction":  "never: the person's own confirmation, for their screen only",
		"confirmAssistantActions": "never: the person's own confirmation, for their screen only",
	}
	for _, e := range c.Entries() {
		if onceTextRE.MatchString(e.op.description) && !e.Once {
			if _, ok := notOnce[e.ID]; !ok {
				t.Errorf("%s: its description mentions a one-time value; mark it once in catalogue.yaml or explain why not here", e.ID)
			}
		}
	}
}

// TestCatalogueSecretFields checks secret-fields.yaml against the document, and that every field of the response of
// an operation the model may see, when that response carries a one-time value, is either marked secret or listed as
// safe: a new field of such a response cannot reach the model unclassified.
func TestCatalogueSecretFields(t *testing.T) {
	c := load(t)
	var sf SecretFields
	if err := yamlStrict(secretFieldsYAML, &sf); err != nil {
		t.Fatal(err)
	}
	for comp, props := range sf.Schemas {
		if _, ok := c.spec.schemas[comp]; !ok {
			t.Errorf("secret-fields.yaml: schema %s does not exist", comp)
			continue
		}
		b := &shapes{s: c.spec, marks: sf.Schemas, byComp: map[string]*Shape{}}
		sh := b.build(map[string]any{"$ref": "#/components/schemas/" + comp})
		for _, p := range props {
			if f := sh.Lookup(p); f == nil || !f.Secret {
				t.Errorf("secret-fields.yaml: %s has no property %s", comp, p)
			}
		}
	}
	for id, paths := range sf.Operations {
		e, ok := c.Get(id)
		if !ok {
			t.Errorf("secret-fields.yaml: operation %s does not exist", id)
			continue
		}
		for _, p := range paths {
			if f := e.response.Lookup(p); f == nil || !f.Secret {
				t.Errorf("secret-fields.yaml: %s's response has no field %s", id, p)
			}
		}
	}
	for _, e := range c.Entries() {
		if !e.Once || !(e.Class == Read || e.Class.Proposable()) {
			continue // a handoff or never operation is not executed through the assistant: nothing of it reaches a model
		}
		for _, l := range e.response.Leaves(8) {
			safe := slices.Contains(e.Safe, l.Path)
			switch {
			case l.Secret && safe:
				t.Errorf("%s: %s is marked secret and listed as safe", e.ID, l.Path)
			case !l.Secret && !safe:
				t.Errorf("%s answers with a one-time value: mark %s secret (secret-fields.yaml or x-matura-secret) or list it as safe", e.ID, l.Path)
			}
		}
	}
}

func yamlStrict(raw []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	return dec.Decode(v)
}

func TestMatch(t *testing.T) {
	c := load(t)
	for _, tc := range []struct{ method, path, id string }{
		{"GET", "/v1/tenants/0f0e6c1c-0000-4000-8000-000000000001/members", "listMembers"},
		{"PATCH", "/v1/tenants/t1/members/u1", "updateMember"},
		{"POST", "/v1/tenants/t1/invitations/i1:resend", "resendInvitation"},
		{"POST", "/v1/tenants/t1:restore", "restoreTenant"},
		{"GET", "/v1/tenants/t1/audit:verify", "verifyAudit"},
		{"GET", "/v1/tenants/t1/audit", "listAudit"},
		{"POST", "/v1/me/tokens:revoke", "revokeMyTokens"},
	} {
		e, params, ok := c.Match(tc.method, tc.path)
		if !ok || e.ID != tc.id {
			t.Errorf("Match(%s %s) = %v, want %s", tc.method, tc.path, e, tc.id)
			continue
		}
		if strings.Contains(tc.path, "/t1") && params["tid"] != "t1" {
			t.Errorf("Match(%s %s) params %v", tc.method, tc.path, params)
		}
	}
	if _, _, ok := c.Match("DELETE", "/v1/tenants/t1/members"); ok {
		t.Error("matched a method the path does not have")
	}
	if _, _, ok := c.Match("GET", "/v1/tenants/t1/members/u1/extra"); ok {
		t.Error("matched a longer path")
	}
}

func TestClassFor(t *testing.T) {
	c := load(t)
	um, _ := c.Get("updateMember")
	for _, tc := range []struct {
		body map[string]any
		want Class
	}{
		{map[string]any{"tenant_role": "admin"}, Change},
		{map[string]any{"tenant_role": "member"}, Change},
		{map[string]any{"tenant_role": "owner"}, Sensitive},
		{map[string]any{"status": "deactivated"}, Sensitive},
		{map[string]any{"tenant_role": "admin", "status": "removed"}, Sensitive},
		{nil, Sensitive},
	} {
		if got := um.ClassFor(tc.body); got != tc.want {
			t.Errorf("updateMember %v: %s, want %s", tc.body, got, tc.want)
		}
	}
	inv, _ := c.Get("createInvitation")
	if inv.ClassFor(map[string]any{"email": "a@b.example", "tenant_role": "member"}) != Change ||
		inv.ClassFor(map[string]any{"email": "a@b.example", "tenant_role": "owner"}) != Sensitive ||
		inv.ClassFor(map[string]any{"email": "a@b.example", "delivery": "temp_password"}) != Handoff {
		t.Error("createInvitation classes")
	}
}

func TestFindAndDescribe(t *testing.T) {
	c := load(t)
	found := c.Find("invite someone", 5)
	if len(found) == 0 || !slices.ContainsFunc(found, func(e *Entry) bool { return e.ID == "createInvitation" }) {
		t.Fatalf("Find = %v", found)
	}
	for _, e := range c.Find("scim provision user", 20) {
		if !e.Class.Visible() {
			t.Errorf("Find returned the never operation %s", e.ID)
		}
	}
	inv, _ := c.Get("createInvitation")
	d := inv.Describe()
	if d.Body == nil || d.Method != "POST" {
		t.Fatalf("describe = %+v", d)
	}
	for _, p := range d.Parameters {
		if p.Name == TenantParam || p.Name == "Idempotency-Key" {
			t.Errorf("describe shows %s, which the server sets", p.Name)
		}
	}
}

// TestActionAndNext: a card's verb and the operations offered next belong to proposals only, and next names only
// operations that can be proposed (docs/review/2026-11-30-assistant-ux.md §5.4).
func TestActionAndNext(t *testing.T) {
	c := load(t)
	if e, _ := c.Get("createInvitation"); e.Action != "Send invitation" || !slices.Equal(e.Next, []string{"createInvitation", "createGrant"}) {
		t.Fatalf("createInvitation: action %q next %v", e.Action, e.Next)
	}
	for _, bad := range []string{
		"operations:\n  listMembers: {class: read, action: \"Look\"}\n",
		"operations:\n  createWorkspace: {class: change, next: [listMembers]}\n  listMembers: {class: read}\n",
		"operations:\n  createWorkspace: {class: change, next: [noSuchOperation]}\n",
	} {
		if _, err := Load([]byte(bad), apispec.OpenAPI, nil); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}
