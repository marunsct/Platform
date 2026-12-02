// SPDX-License-Identifier: Apache-2.0

package knowledge

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// heading is one Markdown heading outside code blocks.
type heading struct {
	level  int
	text   string // as written, without the leading #s
	anchor string // GitHub's anchor for it, made unique within the file
	line   int    // 0-based line index
}

var (
	headingRE  = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)
	fenceRE    = regexp.MustCompile("^\\s{0,3}(```+|~~~+)")
	linkTextRE = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	audienceRE = regexp.MustCompile(`^<!--\s*audience:\s*([a-z]+)\s*-->$`)
	// htmlAnchorRE finds explicit anchors, which some guides use for a target that is not a heading
	htmlAnchorRE = regexp.MustCompile(`<a\s+(?:id|name)="([^"]+)"`)
)

// scanHeadings returns the headings of a Markdown file, skipping fenced code blocks, with GitHub-style anchors.
func scanHeadings(lines []string) []heading {
	var out []heading
	seen := map[string]int{}
	fence := ""
	for i, line := range lines {
		if m := fenceRE.FindStringSubmatch(line); m != nil {
			marker := m[1][:3]
			switch {
			case fence == "":
				fence = marker
			case fence == marker:
				fence = ""
			}
			continue
		}
		if fence != "" {
			continue
		}
		m := headingRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		base := Slug(m[2])
		anchor := base
		if n := seen[base]; n > 0 {
			anchor = base + "-" + strconv.Itoa(n)
		}
		seen[base]++
		out = append(out, heading{level: len(m[1]), text: plainHeading(m[2]), anchor: anchor, line: i})
	}
	return out
}

// plainHeading removes inline Markdown from a heading: links keep their text, code and emphasis marks go.
func plainHeading(s string) string {
	s = linkTextRE.ReplaceAllString(s, "$1")
	return strings.NewReplacer("`", "", "**", "", "__", "").Replace(strings.TrimSpace(s))
}

// Slug is GitHub's anchor for a heading: lower case, inline markup removed, punctuation other than hyphens and
// underscores dropped, spaces turned into hyphens. Duplicate headings in one file get -1, -2… (scanHeadings).
func Slug(heading string) string {
	s := strings.ToLower(linkTextRE.ReplaceAllString(heading, "$1"))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_':
			b.WriteRune(r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}
