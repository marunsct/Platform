// SPDX-License-Identifier: Apache-2.0

package api

import (
	_ "embed"
	"encoding/json"
	"html/template"
)

// The texts of the invitation page by language: the English text, then what is shown for it. English is in the page.
//
//go:embed accept.ja.json
var acceptJapanese []byte

var acceptTexts = map[string]json.RawMessage{"ja": acceptJapanese}

// textsFor returns the page's texts in the languages offered, as a script value; "{}" where there is only English.
func textsFor(languages []string) template.JS {
	offered := map[string]json.RawMessage{}
	for _, l := range languages {
		if texts, ok := acceptTexts[l]; ok {
			offered[l] = texts
		}
	}
	b, err := json.Marshal(offered) // escapes <, > and &, so that no text can end the script
	if err != nil {
		return "{}"
	}
	return template.JS(b)
}
