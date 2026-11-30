// SPDX-License-Identifier: Apache-2.0

package knowledge

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Screen is one page of the portal, from docs/assistant/screens.json.
type Screen struct {
	Path        string   `json:"path"` // the route's full path without a trailing slash: "/t/$tid/members"
	Title       string   `json:"title"`
	Area        string   `json:"area"` // account, organisation or installation
	Who         []string `json:"who"`
	Can         []string `json:"can"`
	Doc         string   `json:"doc"`
	Suggestions []string `json:"suggestions"`
}

// Screens is docs/assistant/screens.json.
type Screens struct {
	About   string   `json:"about"`
	Version int      `json:"version"`
	Screens []Screen `json:"screens"`
}

// Find returns the screen of a route path.
func (s Screens) Find(path string) (Screen, bool) {
	path = strings.TrimSuffix(path, "/")
	if path == "" {
		path = "/"
	}
	for _, sc := range s.Screens {
		if sc.Path == path {
			return sc, true
		}
	}
	return Screen{}, false
}

var screenAreas = map[string]bool{"account": true, "organisation": true, "installation": true}

// ParseScreens reads screens.json and checks that every entry is complete.
func ParseScreens(raw []byte) (Screens, error) {
	var s Screens
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Screens{}, fmt.Errorf("assistant/screens.json: %w", err)
	}
	seen := map[string]bool{}
	for i, sc := range s.Screens {
		switch {
		case sc.Path == "" || sc.Path != "/" && strings.HasSuffix(sc.Path, "/") || !strings.HasPrefix(sc.Path, "/"):
			return Screens{}, fmt.Errorf("assistant/screens.json: screen %d: path %q must start with / and not end with one", i, sc.Path)
		case seen[sc.Path]:
			return Screens{}, fmt.Errorf("assistant/screens.json: %s is listed twice", sc.Path)
		case sc.Title == "" || len(sc.Who) == 0 || len(sc.Can) == 0 || sc.Doc == "":
			return Screens{}, fmt.Errorf("assistant/screens.json: %s needs a title, who, can and doc", sc.Path)
		case !screenAreas[sc.Area]:
			return Screens{}, fmt.Errorf("assistant/screens.json: %s: area %q is not account, organisation or installation", sc.Path, sc.Area)
		}
		seen[sc.Path] = true
	}
	return s, nil
}

// Term is one entry of the glossary.
type Term struct{ Word, Meaning string }

// parseGlossary reads the table of user-guide/glossary.md.
func parseGlossary(text string) []Term {
	var out []Term
	for _, l := range strings.Split(text, "\n") {
		cells := strings.Split(strings.Trim(strings.TrimSpace(l), "|"), "|")
		if len(cells) != 2 {
			continue
		}
		w, m := strings.TrimSpace(cells[0]), strings.TrimSpace(cells[1])
		if w == "" || w == "Word" || strings.Trim(w, "-: ") == "" {
			continue
		}
		out = append(out, Term{Word: w, Meaning: strings.ReplaceAll(m, "**", "")})
	}
	return out
}

// ProductMap is the short description of the product that is always in the assistant's instructions: the concepts
// from the glossary and the portal's pages with who may do what. It is the same for everyone and has no tenant data,
// so providers may cache it with the rest of the fixed prefix.
func (c *Corpus) ProductMap() string {
	var b strings.Builder
	b.WriteString("# Matura in brief\n\n")
	b.WriteString("Matura is a self-hosted platform that signs people in to apps and manages organisations (tenants), " +
		"their members, invitations, app access, workspaces, single sign-on, directory sync, agents and the audit log. " +
		"Operators run the installation; owners and admins manage one organisation; members use apps.\n\n")
	b.WriteString("## Words\n\n")
	for _, t := range c.Glossary {
		fmt.Fprintf(&b, "- %s: %s\n", t.Word, t.Meaning)
	}
	areas := []struct{ key, title string }{
		{"account", "Your own pages"}, {"organisation", "An organisation's pages (/t/<organisation>/…)"},
		{"installation", "The operator area (Installation)"},
	}
	for _, a := range areas {
		fmt.Fprintf(&b, "\n## %s\n\n", a.title)
		for _, sc := range c.Screens.Screens {
			if sc.Area != a.key {
				continue
			}
			fmt.Fprintf(&b, "- %s (%s; %s): %s.\n", sc.Title, sc.Path, strings.Join(sc.Who, ", "), strings.Join(sc.Can, "; "))
		}
	}
	return b.String()
}
