// SPDX-License-Identifier: Apache-2.0

// Package knowledge is what the in-product assistant knows about the product: the documentation embedded in the
// binary (package docs and the changelog), split at headings into sections, indexed for lexical search (BM25 with
// the glossary's synonyms), and a short product map built from the glossary and docs/assistant/screens.json
// (docs/review/2026-11-29-assistant.md §4).
//
// Nothing here holds tenant data: the index is built once from the binary's own files and is the same for everyone.
package knowledge

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	platform "github.com/marunsct/Platform"
	"github.com/marunsct/Platform/docs"
)

// Audience is who a section is written for. Search ranks sections for the asked audience higher; it never hides
// the others.
type Audience string

const (
	All       Audience = "all"
	Member    Audience = "member"
	Admin     Audience = "admin"
	Operator  Audience = "operator"
	Developer Audience = "developer"
)

// Audiences lists the valid audiences.
var Audiences = []Audience{All, Member, Admin, Operator, Developer}

// ChangelogPath is the path the changelog has in the corpus, beside the files of docs/.
const ChangelogPath = "CHANGELOG.md"

// excluded are guides that are about developing Matura itself, not about the product. docs/corpus.go does not embed them.
var excluded = map[string]bool{
	"guide/releasing.md":        true,
	"guide/end-to-end-tests.md": true,
}

// audienceByFile tags whole files; files not listed get the audience of their directory.
var audienceByFile = map[string]Audience{
	"user-guide/members.md":              Member,
	"user-guide/organisation-admins.md":  Admin,
	"user-guide/operators.md":            Operator,
	"user-guide/production.md":           Operator,
	"user-guide/developers.md":           Developer,
	"guide/portal.md":                    Admin,
	"guide/sso.md":                       Admin,
	"guide/scim.md":                      Admin,
	"guide/agents.md":                    Developer,
	"guide/conformance.md":               Developer,
	"guide/designing-apps-for-matura.md": Developer,
	"guide/migrating.md":                 Developer,
}

// weightByDir ranks the guides above the specification and contract (owner decision A7).
func weightFor(p string) float64 {
	switch {
	case strings.HasPrefix(p, "spec/"), strings.HasPrefix(p, "contract/"):
		return 0.8
	case p == ChangelogPath:
		return 0.9
	default:
		return 1
	}
}

func audienceFor(p string) Audience {
	if a, ok := audienceByFile[p]; ok {
		return a
	}
	switch {
	case strings.HasPrefix(p, "guide/"):
		return Operator
	case strings.HasPrefix(p, "spec/"), strings.HasPrefix(p, "contract/"):
		return Developer
	default:
		return All
	}
}

// Document is one file of the corpus.
type Document struct {
	Path     string // relative to docs/, or ChangelogPath
	Text     string
	Audience Audience
	Weight   float64
	headings []heading
	ids      []string // explicit HTML anchors: <a id="…"></a>
}

// Anchors returns the heading anchors of the document, in order.
func (d *Document) Anchors() []string {
	out := make([]string, len(d.headings))
	for i, h := range d.headings {
		out[i] = h.anchor
	}
	return out
}

// Corpus is the set of documents the assistant answers from.
type Corpus struct {
	Docs     map[string]*Document
	Screens  Screens
	Glossary []Term
}

// LoadCorpus reads every indexed file from fsys (laid out as docs/) plus the changelog.
func LoadCorpus(fsys fs.FS, changelog []byte) (*Corpus, error) {
	c := &Corpus{Docs: map[string]*Document{}}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || excluded[p] {
			return err
		}
		ext := path.Ext(p)
		if ext != ".md" && ext != ".sql" {
			return nil
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		c.add(p, string(raw))
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(changelog) > 0 {
		c.add(ChangelogPath, string(changelog))
	}
	raw, err := fs.ReadFile(fsys, "assistant/screens.json")
	if err != nil {
		return nil, fmt.Errorf("assistant/screens.json: %w", err)
	}
	if c.Screens, err = ParseScreens(raw); err != nil {
		return nil, err
	}
	if g, ok := c.Docs["user-guide/glossary.md"]; ok {
		c.Glossary = parseGlossary(g.Text)
	}
	if len(c.Docs) == 0 {
		return nil, errors.New("the documentation corpus is empty")
	}
	return c, nil
}

func (c *Corpus) add(p, text string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	d := &Document{Path: p, Text: text, Audience: audienceFor(p), Weight: weightFor(p)}
	if path.Ext(p) == ".md" {
		d.headings = scanHeadings(strings.Split(text, "\n"))
		for _, m := range htmlAnchorRE.FindAllStringSubmatch(text, -1) {
			d.ids = append(d.ids, m[1])
		}
	}
	c.Docs[p] = d
}

// Paths returns the documents' paths, sorted.
func (c *Corpus) Paths() []string {
	out := make([]string, 0, len(c.Docs))
	for p := range c.Docs {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// HasAnchor says whether ref ("guide/sso.md#6-require-single-sign-on", or a path alone) names a document of the
// corpus and, when it has a fragment, one of its headings.
func (c *Corpus) HasAnchor(ref string) bool {
	p, anchor, _ := strings.Cut(ref, "#")
	d, ok := c.Docs[p]
	if !ok {
		return false
	}
	return anchor == "" || slices.ContainsFunc(d.headings, func(h heading) bool { return h.anchor == anchor }) ||
		slices.Contains(d.ids, anchor)
}

var (
	defaultOnce  sync.Once
	defaultIndex *Index
	defaultErr   error
)

// Default is the index of the documentation built into this binary, built on first use.
func Default() (*Index, error) {
	defaultOnce.Do(func() {
		c, err := LoadCorpus(docs.Corpus, platform.Changelog)
		if err != nil {
			defaultErr = err
			return
		}
		defaultIndex = NewIndex(c)
	})
	return defaultIndex, defaultErr
}
