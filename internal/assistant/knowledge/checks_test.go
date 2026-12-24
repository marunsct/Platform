// SPDX-License-Identifier: Apache-2.0

package knowledge

// The checks of docs/review/2026-11-29-assistant.md §4.3 that keep the assistant's knowledge in step with the
// product. They read the embedded corpus and, where they compare it with code, the source tree. `make docs-check`
// runs them with the catalogue's checks and the settings table's; the portal's screens test runs with the portal's.

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	platform "github.com/marunsct/Platform"
	apispec "github.com/marunsct/Platform/api"
	"github.com/marunsct/Platform/docs"
)

// repo is the repository root, from this package's directory.
const repo = "../../.."

func builtIndex(t *testing.T) *Index {
	t.Helper()
	ix, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

// TestDocsLinks fails when a relative link or heading anchor does not resolve: in the corpus, in the documents under
// docs/ that are not embedded (plans, decisions, reviews, handover notes, templates) and in the documents at the
// repository's root.
func TestDocsLinks(t *testing.T) {
	c := builtIndex(t).Corpus()
	docsDir := filepath.Join(repo, "docs")
	// on disk, by the path links resolve to: relative to docs/, starting with ../ outside it
	loaded := map[string]*Document{}
	load := func(p string) (*Document, error) {
		if d := c.Docs[p]; d != nil {
			return d, nil
		}
		if d := loaded[p]; d != nil {
			return d, nil
		}
		raw, err := os.ReadFile(filepath.Join(docsDir, filepath.FromSlash(p)))
		if err != nil {
			return nil, err
		}
		d := &Document{Path: p, Text: string(raw)}
		d.headings = scanHeadings(strings.Split(d.Text, "\n"))
		for _, m := range htmlAnchorRE.FindAllStringSubmatch(d.Text, -1) {
			d.ids = append(d.ids, m[1])
		}
		loaded[p] = d
		return d, nil
	}
	paths := c.Paths()
	err := filepath.WalkDir(docsDir, func(f string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(f, ".md") {
			return err
		}
		p, err := filepath.Rel(docsDir, f)
		if p = filepath.ToSlash(p); err == nil && c.Docs[p] == nil {
			paths = append(paths, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Glob(filepath.Join(repo, "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range root {
		if b := filepath.Base(f); b != ChangelogPath {
			paths = append(paths, "../"+b)
		}
	}
	checked := 0
	for _, p := range paths {
		doc, err := load(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range doc.Links() {
			checked++
			target := l.Path
			if target == "" {
				target = p
			}
			if !strings.HasSuffix(target, ".md") {
				// an image, a directory or another part of the repository: it must exist
				if _, err := os.Stat(filepath.Join(docsDir, filepath.FromSlash(target))); err != nil {
					t.Errorf("%s:%d: %s: %v", l.Doc, l.Line, l.Target, err)
				}
				continue
			}
			other, err := load(target)
			if err != nil {
				t.Errorf("%s:%d: %s: %v", l.Doc, l.Line, l.Target, err)
				continue
			}
			if l.Anchor != "" && !slices.Contains(other.Anchors(), l.Anchor) && !slices.Contains(other.ids, l.Anchor) {
				t.Errorf("%s:%d: %s: no heading #%s in %s", l.Doc, l.Line, l.Target, l.Anchor, target)
			}
		}
	}
	t.Logf("%d links in %d documents checked", checked, len(paths))
}

// TestDocsScreensReferences fails when a screen of screens.json points at a guide section that does not exist.
func TestDocsScreensReferences(t *testing.T) {
	c := builtIndex(t).Corpus()
	for _, sc := range c.Screens.Screens {
		if !c.HasAnchor(sc.Doc) {
			t.Errorf("screens.json: %s: doc %q is not a heading of the corpus", sc.Path, sc.Doc)
		}
	}
}

var settingRE = regexp.MustCompile(`MATURA_[A-Z0-9_]*[A-Z0-9]`)

// undocumentedSettings may be read without the documentation naming them: settings for Matura's own tests.
var undocumentedSettings = map[string]bool{
	"MATURA_TEST_DATABASE_URL": true,
	"MATURA_TEST_KEYCLOAK_URL": true,
}

// TestDocsSettings fails when internal/config or cmd/maturad reads a MATURA_ setting that the embedded
// documentation does not name, so the assistant could not answer about it. testdata/undocumented-settings.txt lists
// the gaps found when this check was added: document a setting and take it off that list, which the test also
// enforces, so that the list only shrinks.
func TestDocsSettings(t *testing.T) {
	var code []string
	for _, dir := range []string{"internal/config", "cmd/maturad"} {
		files, err := filepath.Glob(filepath.Join(repo, dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			code = append(code, settingRE.FindAllString(string(raw), -1)...)
		}
	}
	c := builtIndex(t).Corpus()
	documented := map[string]bool{}
	for _, d := range c.Docs {
		for _, s := range settingRE.FindAllString(d.Text, -1) {
			documented[s] = true
		}
	}
	gaps := map[string]bool{}
	raw, err := os.ReadFile("testdata/undocumented-settings.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			gaps[l] = true
		}
	}
	seen := map[string]bool{}
	for _, s := range code {
		if seen[s] || undocumentedSettings[s] || strings.HasSuffix(s, "_") {
			continue
		}
		seen[s] = true
		switch {
		case documented[s] && gaps[s]:
			t.Errorf("%s is documented now: remove it from testdata/undocumented-settings.txt", s)
		case !documented[s] && !gaps[s]:
			t.Errorf("%s is read by maturad but named nowhere in the documentation the assistant answers from", s)
		}
	}
	for g := range gaps {
		if !seen[g] {
			t.Errorf("testdata/undocumented-settings.txt lists %s, which maturad no longer reads", g)
		}
	}
	t.Logf("%d settings checked, %d known gaps", len(seen), len(gaps))
}

type question struct {
	Q        string   `yaml:"q"`
	Audience Audience `yaml:"audience"`
	Expect   []string `yaml:"expect"`
}

// TestDocsRetrieval fails when lexical search no longer finds an expected section in its top five for at least
// 95 % of docs/assistant/eval/questions.yaml.
func TestDocsRetrieval(t *testing.T) {
	ix := builtIndex(t)
	raw, err := os.ReadFile("../../../docs/assistant/eval/questions.yaml") // not embedded: only this test reads it
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Questions []question `yaml:"questions"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Questions) < 80 {
		t.Errorf("%d questions; keep at least 80", len(file.Questions))
	}
	found := 0
	for _, q := range file.Questions {
		if len(q.Expect) == 0 {
			t.Errorf("%q expects nothing", q.Q)
			continue
		}
		for _, e := range q.Expect {
			if !ix.Corpus().HasAnchor(e) {
				t.Errorf("%q expects %s, which is not a heading of the corpus", q.Q, e)
			}
		}
		hits := ix.Search(q.Q, q.Audience, 5)
		ok := slices.ContainsFunc(hits, func(h Hit) bool {
			s, _ := ix.Read(h.ID)
			return slices.Contains(q.Expect, s.Ref())
		})
		if ok {
			found++
			continue
		}
		var got []string
		for _, h := range hits {
			got = append(got, h.ID)
		}
		t.Logf("miss: %q\n  want %v\n  got  %v", q.Q, q.Expect, got)
	}
	rate := float64(found) / float64(len(file.Questions))
	t.Logf("%d of %d questions (%.1f %%) find an expected section in the top five", found, len(file.Questions), 100*rate)
	if rate < 0.95 {
		t.Errorf("retrieval %.1f %% is below 95 %%", 100*rate)
	}
}

// TestDocsCorpusSize keeps an eye on what the documentation adds to the binary, a third of it the API description:
// under 2.5 MB. Before raising it, look for a document the assistant does not need.
func TestDocsCorpusSize(t *testing.T) {
	total := len(platform.Changelog) + len(apispec.OpenAPI)
	var walk func(dir string)
	walk = func(dir string) {
		entries, err := docs.Corpus.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			p := dir + "/" + e.Name()
			if dir == "." {
				p = e.Name()
			}
			if e.IsDir() {
				walk(p)
				continue
			}
			raw, _ := docs.Corpus.ReadFile(p)
			total += len(raw)
		}
	}
	walk(".")
	t.Logf("embedded documentation: %d bytes", total)
	if total > 5<<19 {
		t.Errorf("the embedded documentation is %d bytes, more than 2.5 MB", total)
	}
}

// TestDocsProductMap keeps the product map, which is in every request, short.
func TestDocsProductMap(t *testing.T) {
	c := builtIndex(t).Corpus()
	m := c.ProductMap()
	t.Logf("product map: %d characters, about %d tokens", len(m), len(m)/4)
	if len(m) > 12000 {
		t.Errorf("the product map is %d characters; keep it under 12000 (about 3000 tokens)", len(m))
	}
	for _, sc := range c.Screens.Screens {
		if !strings.Contains(m, sc.Path) {
			t.Errorf("product map lacks %s", sc.Path)
		}
	}
	if len(c.Glossary) < 10 {
		t.Errorf("glossary has %d terms", len(c.Glossary))
	}
}

// TestDocsExcluded checks that guides about developing Matura itself are not in the index, and that every other one is.
func TestDocsExcluded(t *testing.T) {
	c := builtIndex(t).Corpus()
	for p := range excluded {
		if _, ok := c.Docs[p]; ok {
			t.Errorf("%s is indexed", p)
		}
	}
	guides, err := filepath.Glob(filepath.Join(repo, "docs", "guide", "*.md"))
	if err != nil || len(guides) == 0 {
		t.Fatalf("%d guides, %v", len(guides), err)
	}
	for _, g := range guides {
		if p := "guide/" + filepath.Base(g); !excluded[p] && c.Docs[p] == nil {
			t.Errorf("%s is not embedded: add it to the patterns of docs/corpus.go", p)
		}
	}
	for _, want := range []string{"user-guide/glossary.md", "guide/sso.md", "spec/02-technical-specification.md",
		"contract/sql/README.md", "assistant/recipes.md", ChangelogPath} {
		if _, ok := c.Docs[want]; !ok {
			t.Errorf("%s is not indexed", want)
		}
	}
}

// TestDocsPageLists: the list of links at the top of a user guide page is how a reader finds a task, so it names every
// section of the page. A page without such a list is left alone.
func TestDocsPageLists(t *testing.T) {
	c := builtIndex(t).Corpus()
	lists := 0
	for _, p := range c.Paths() {
		if !strings.HasPrefix(p, "user-guide/") {
			continue
		}
		d := c.Docs[p]
		first := slices.IndexFunc(d.headings, func(h heading) bool { return h.level == 2 })
		if first < 0 {
			continue
		}
		listed := map[string]bool{}
		for _, l := range d.Links() {
			if l.Path == "" && l.Line <= d.headings[first].line {
				listed[l.Anchor] = true
			}
		}
		if len(listed) == 0 {
			continue
		}
		lists++
		for _, h := range d.headings {
			if h.level == 2 && !listed[h.anchor] {
				t.Errorf("%s: %q is not in the list at the top of the page", p, h.text)
			}
		}
	}
	if lists < 3 {
		t.Errorf("%d pages have a list at the top; the members', owners' and operators' pages do", lists)
	}
}
