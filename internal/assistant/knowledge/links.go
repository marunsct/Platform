// SPDX-License-Identifier: Apache-2.0

package knowledge

import (
	"path"
	"regexp"
	"strings"
)

// Link is one relative link in a Markdown document of the corpus.
type Link struct {
	Doc    string // the document it is in
	Line   int    // 1-based
	Target string // as written
	// Path is the target resolved against the document, relative to docs/ (it may start with ../ when it leaves
	// docs/); empty for a link to a heading of the same document.
	Path   string
	Anchor string
}

var mdLinkRE = regexp.MustCompile(`!?\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)

// Links returns the relative links of a document, outside code blocks and inline code. Links with a scheme
// (https:, mailto:) are left out.
func (d *Document) Links() []Link {
	var out []Link
	fence := false
	for i, line := range strings.Split(d.Text, "\n") {
		if fenceRE.MatchString(line) {
			fence = !fence
			continue
		}
		if fence {
			continue
		}
		line = inlineCodeRE.ReplaceAllString(line, "")
		for _, m := range mdLinkRE.FindAllStringSubmatch(line, -1) {
			t := m[1]
			if strings.Contains(t, "://") || strings.HasPrefix(t, "mailto:") || strings.HasPrefix(t, "<") {
				continue
			}
			l := Link{Doc: d.Path, Line: i + 1, Target: t}
			p, anchor, _ := strings.Cut(t, "#")
			l.Anchor = anchor
			if p != "" {
				l.Path = resolve(d.Path, p)
			}
			out = append(out, l)
		}
	}
	return out
}

var inlineCodeRE = regexp.MustCompile("`[^`]*`")

// resolve turns a link target in doc into a corpus path: relative to docs/, starting with ../ when it leaves docs/.
// The changelog sits at the repository's root, so its links are relative to that.
func resolve(doc, target string) string {
	if doc == ChangelogPath {
		p := path.Clean(target)
		if rest, ok := strings.CutPrefix(p, "docs/"); ok {
			return rest
		}
		return "../" + p
	}
	p := path.Clean(path.Join(path.Dir(doc), target))
	if p == "../"+ChangelogPath {
		return ChangelogPath
	}
	return p
}
