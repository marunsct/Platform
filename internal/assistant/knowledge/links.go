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

// Links returns the relative links of a document, outside code blocks and inline code, also those whose text runs over
// a line end. Links with a scheme (https:, mailto:) are left out.
func (d *Document) Links() []Link {
	lines := strings.Split(d.Text, "\n")
	fence := false
	for i, line := range lines {
		if fenceRE.MatchString(line) {
			fence = !fence
			line = ""
		}
		if fence {
			line = ""
		}
		lines[i] = inlineCodeRE.ReplaceAllString(line, "")
	}
	text := strings.Join(lines, "\n")
	var out []Link
	for _, m := range mdLinkRE.FindAllStringSubmatchIndex(text, -1) {
		t := text[m[2]:m[3]]
		if strings.Contains(t, "://") || strings.HasPrefix(t, "mailto:") || strings.HasPrefix(t, "<") {
			continue
		}
		l := Link{Doc: d.Path, Line: 1 + strings.Count(text[:m[2]], "\n"), Target: t}
		p, anchor, _ := strings.Cut(t, "#")
		l.Anchor = anchor
		if p != "" {
			l.Path = resolve(d.Path, p)
		}
		out = append(out, l)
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
