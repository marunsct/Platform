// SPDX-License-Identifier: Apache-2.0

package knowledge

import (
	"path"
	"strconv"
	"strings"
)

// MaxSectionChars is the longest section, about 800 tokens at four characters a token. Longer ones are split at
// paragraph boundaries into parts.
const MaxSectionChars = 3200

// Section is one searchable piece of a document: the text under one heading, down to the next heading, or one part
// of it when it is long.
type Section struct {
	// ID is the document path, the heading's anchor and, for the second and later parts of a long section, "~n":
	// "guide/sso.md#6-require-single-sign-on", "spec/02-technical-specification.md#9-security~3".
	ID       string
	Path     string
	Anchor   string
	Title    string   // the section's own heading
	Trail    []string // the headings above it, outermost first, ending with Title
	Audience Audience
	Weight   float64
	Text     string // the Markdown of the section, its heading line included
	Parts    int    // how many parts a long section was cut into; 0 for one in one piece
	Next     string // the ID of the part after this one, if any
}

// Ref is the section's document and anchor without the part, the form doc: references use.
func (s Section) Ref() string {
	if s.Anchor == "" {
		return s.Path
	}
	return s.Path + "#" + s.Anchor
}

// split cuts a document into sections at its headings. Text before the first heading belongs to a section with no
// anchor. SQL files are one section each, split by length only.
func split(d *Document) []Section {
	lines := strings.Split(d.Text, "\n")
	if path.Ext(d.Path) != ".md" {
		return parts(Section{ID: d.Path, Path: d.Path, Title: path.Base(d.Path), Trail: []string{path.Base(d.Path)},
			Audience: d.Audience, Weight: d.Weight}, lines)
	}
	var out []Section
	var trail []heading
	start, cur := 0, heading{level: 0}
	emit := func(end int) {
		body := lines[start:end]
		if strings.TrimSpace(strings.Join(body, "\n")) == "" {
			return
		}
		s := Section{Path: d.Path, Anchor: cur.anchor, Title: cur.text, Audience: d.Audience, Weight: d.Weight}
		for _, h := range trail {
			s.Trail = append(s.Trail, h.text)
		}
		if s.Title == "" {
			s.Title = path.Base(d.Path)
		}
		s.ID = s.Ref()
		// a comment line <!-- audience: admin --> right under the heading overrides the file's audience
		for _, l := range body[min(1, len(body)):min(3, len(body))] {
			if m := audienceRE.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
				s.Audience = Audience(m[1])
			}
		}
		out = append(out, parts(s, body)...)
	}
	for _, h := range d.headings {
		emit(h.line)
		for len(trail) > 0 && trail[len(trail)-1].level >= h.level {
			trail = trail[:len(trail)-1]
		}
		trail = append(trail, h)
		start, cur = h.line, h
	}
	emit(len(lines))
	return out
}

// parts returns s with body as its text, cut into parts of at most MaxSectionChars at blank lines outside code
// blocks (or at any line, for one paragraph longer than that).
func parts(s Section, body []string) []Section {
	text := strings.TrimRight(strings.Join(body, "\n"), "\n ")
	if len(text) <= MaxSectionChars {
		s.Text = text
		return []Section{s}
	}
	var chunks []string
	var cur []string
	size, fence := 0, false
	flush := func() {
		if t := strings.TrimSpace(strings.Join(cur, "\n")); t != "" {
			chunks = append(chunks, t)
		}
		cur, size = nil, 0
	}
	for _, l := range body {
		if size > 0 && size+len(l)+1 > MaxSectionChars {
			flush() // hard limit, inside a long paragraph or code block
		}
		cur = append(cur, l)
		size += len(l) + 1
		if fenceRE.MatchString(l) {
			fence = !fence
		}
		if !fence && strings.TrimSpace(l) == "" && size >= MaxSectionChars*3/4 {
			flush() // a paragraph ended and the part is long enough
		}
	}
	flush()
	out := make([]Section, len(chunks))
	for i, c := range chunks {
		p := s
		p.Text = c
		if i > 0 {
			p.ID = s.ID + "~" + strconv.Itoa(i+1)
			// later parts repeat the heading trail so that they read on their own
			p.Text = "(" + strings.Join(s.Trail, " › ") + ", continued)\n\n" + c
		}
		if p.Parts = len(chunks); i+1 < len(chunks) {
			p.Next = s.ID + "~" + strconv.Itoa(i+2)
		}
		out[i] = p
	}
	return out
}
