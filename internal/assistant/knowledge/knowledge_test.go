// SPDX-License-Identifier: Apache-2.0

package knowledge

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"How to invite people":                      "how-to-invite-people",
		"How to change roles, or remove someone":    "how-to-change-roles-or-remove-someone",
		"6. Require single sign-on":                 "6-require-single-sign-on",
		"9.5 Requests to tenant-supplied URLs":      "95-requests-to-tenant-supplied-urls",
		"The manifest's `conformance` section":      "the-manifests-conformance-section",
		"4. Authentication of callers to `maturad`": "4-authentication-of-callers-to-maturad",
		"1.0.0 (unreleased)":                        "100-unreleased",
		"[Linked](x.md) title":                      "linked-title",
		"snake_case stays":                          "snake_case-stays",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func testCorpus(t *testing.T, files map[string]string) *Corpus {
	t.Helper()
	fsys := fstest.MapFS{"assistant/screens.json": {Data: []byte(`{"version":1,"screens":[{"path":"/","title":"Home",
		"area":"account","who":["anyone signed in"],"can":["see things"],"doc":"user-guide/a.md"}]}`)}}
	for p, s := range files {
		fsys[p] = &fstest.MapFile{Data: []byte(s)}
	}
	c, err := LoadCorpus(fsys, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSplitHeadingsAndCode(t *testing.T) {
	c := testCorpus(t, map[string]string{"user-guide/a.md": "# Title\n\nIntro.\n\n## Same\n\none\n\n```sh\n# not a heading\n```\n\n" +
		"## Same\n\ntwo\n\n### Deeper\n<!-- audience: operator -->\nthree\n"})
	ix := NewIndex(c)
	var ids []string
	for _, s := range ix.Sections() {
		ids = append(ids, s.ID)
	}
	want := "user-guide/a.md#title user-guide/a.md#same user-guide/a.md#same-1 user-guide/a.md#deeper"
	if got := strings.Join(ids, " "); got != want {
		t.Fatalf("sections = %s\nwant       %s", got, want)
	}
	s, _ := ix.Read("user-guide/a.md#deeper")
	if strings.Join(s.Trail, " › ") != "Title › Same › Deeper" || s.Audience != Operator {
		t.Errorf("trail %v audience %s", s.Trail, s.Audience)
	}
	if s, _ := ix.Read("user-guide/a.md#same"); !strings.Contains(s.Text, "# not a heading") {
		t.Errorf("code block lost from its section: %q", s.Text)
	}
	if !c.HasAnchor("user-guide/a.md#same-1") || c.HasAnchor("user-guide/a.md#not-a-heading") || !c.HasAnchor("user-guide/a.md") {
		t.Error("HasAnchor")
	}
}

func TestSplitLongSection(t *testing.T) {
	para := strings.Repeat("word ", 150) + "\n\n"
	c := testCorpus(t, map[string]string{"guide/long.md": "# Long\n\n" + strings.Repeat(para, 12)})
	ix := NewIndex(c)
	secs := ix.Sections()
	if len(secs) < 3 {
		t.Fatalf("%d sections, want the long one split", len(secs))
	}
	for i, s := range secs {
		if len(s.Text) > MaxSectionChars+100 {
			t.Errorf("part %d is %d characters", i, len(s.Text))
		}
		if i > 0 && (s.ID != "guide/long.md#long~"+string(rune('1'+i)) || s.Ref() != "guide/long.md#long") {
			t.Errorf("part %d: id %s ref %s", i, s.ID, s.Ref())
		}
		// each part says how many there are and which one follows
		next := ""
		if i+1 < len(secs) {
			next = secs[i+1].ID
		}
		if s.Parts != len(secs) || s.Next != next {
			t.Errorf("part %d: parts %d next %q, want %d %q", i, s.Parts, s.Next, len(secs), next)
		}
	}
}

func TestTermsAndSynonyms(t *testing.T) {
	same := [][2]string{
		{"tenant", "organisation"}, {"organizations", "organisation"}, {"second factor", "MFA"}, {"2FA", "two-factor"},
		{"single sign-on", "SSO"}, {"invite", "invitations"}, {"members", "member"}, {"log in", "sign-in"},
		{"keys", "key"}, {"policies", "policy"}, {"service account", "agents"},
	}
	for _, p := range same {
		a, b := terms(p[0]), terms(p[1])
		if strings.Join(a, " ") != strings.Join(b, " ") {
			t.Errorf("terms(%q) = %v, terms(%q) = %v", p[0], a, p[1], b)
		}
	}
	if got := terms("design in the portal"); strings.Contains(strings.Join(got, " "), "signin") {
		t.Errorf("a phrase matched inside a word: %v", got)
	}
	if got := terms("set MATURA_SMTP_ADDR"); !strings.Contains(strings.Join(got, " "), "matura_smtp_addr") {
		t.Errorf("a setting is not kept whole: %v", got)
	}
}

func TestSearchRanksAndAudience(t *testing.T) {
	c := testCorpus(t, map[string]string{
		"user-guide/organisation-admins.md": "# Admins\n\n## How to invite people\n\nOpen Invitations and invite by email.\n",
		"user-guide/operators.md":           "# Operators\n\n## Plans\n\nAn invitation counts against the plan.\n",
		"spec/x.md":                         "# Spec\n\n## Invitations\n\nInvitations are stored with a hash of the link.\n",
	})
	ix := NewIndex(c)
	hits := ix.Search("how do I invite someone", "", 5)
	if len(hits) == 0 || hits[0].ID != "user-guide/organisation-admins.md#how-to-invite-people" {
		t.Fatalf("hits = %+v", hits)
	}
	if !strings.Contains(hits[0].Extract, "invite by email") {
		t.Errorf("extract = %q", hits[0].Extract)
	}
	if ix.Search("", "", 5) != nil || ix.Search("the and of", "", 5) != nil {
		t.Error("an empty query found something")
	}
	op := ix.Search("invitation plan", Operator, 1)
	if len(op) != 1 || op[0].Path != "user-guide/operators.md" {
		t.Errorf("operator search = %+v", op)
	}
}

func TestGlossaryAndProductMap(t *testing.T) {
	c := testCorpus(t, map[string]string{"user-guide/glossary.md": "# Glossary\n\n| Word | Meaning |\n|---|---|\n" +
		"| Organisation | A customer. Also called a **tenant**. |\n| Owner | Full control. |\n"})
	if len(c.Glossary) != 2 || c.Glossary[0].Meaning != "A customer. Also called a tenant." {
		t.Fatalf("glossary = %+v", c.Glossary)
	}
	m := c.ProductMap()
	for _, want := range []string{"Organisation: A customer.", "Home (/; anyone signed in): see things."} {
		if !strings.Contains(m, want) {
			t.Errorf("product map lacks %q:\n%s", want, m)
		}
	}
}

func TestParseScreensRefusesBadEntries(t *testing.T) {
	for _, bad := range []string{
		`{"screens":[{"path":"/x/","title":"X","area":"account","who":["a"],"can":["b"],"doc":"d"}]}`,
		`{"screens":[{"path":"/x","title":"X","area":"elsewhere","who":["a"],"can":["b"],"doc":"d"}]}`,
		`{"screens":[{"path":"/x","title":"X","area":"account","who":[],"can":["b"],"doc":"d"}]}`,
		`{"screens":[{"path":"/x","title":"X","area":"account","who":["a"],"can":["b"],"doc":"d"},` +
			`{"path":"/x","title":"X","area":"account","who":["a"],"can":["b"],"doc":"d"}]}`,
		`{"screens":[],"unknown":1}`,
	} {
		if _, err := ParseScreens([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
