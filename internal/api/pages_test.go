// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A problem type is "urn:matura:problem:<name>": the pages compare the name, not the end of an address.
func TestPagesReadProblemNames(t *testing.T) {
	for name, page := range map[string]string{"accept.html": acceptHTML, "consent.html": consentHTML} {
		if strings.Contains(page, `endsWith("/`) {
			t.Errorf(`%s compares a problem type with endsWith("/…`, name)
		}
	}
}

// Every text of the invitation page has a Japanese one with the same places, and none is left over.
func TestAcceptPageCatalogue(t *testing.T) {
	var ja map[string]string
	if err := json.Unmarshal(acceptJapanese, &ja); err != nil {
		t.Fatal(err)
	}
	texts := map[string]bool{}
	for _, re := range []string{`\bt\("([^"]+)"`, `data-t>([^<]+)<`} {
		for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(acceptHTML, -1) {
			texts[m[1]] = true
		}
	}
	if len(texts) < 30 {
		t.Fatalf("only %d texts found: is the page still written this way?", len(texts))
	}
	places := func(s string) []string {
		found := regexp.MustCompile(`{\w+}`).FindAllString(s, -1)
		slices.Sort(found)
		return found
	}
	for _, text := range slices.Sorted(maps.Keys(texts)) {
		if ja[text] == "" || !slices.Equal(places(text), places(ja[text])) {
			t.Errorf("%q: %q", text, ja[text])
		}
	}
	for text := range ja {
		if !texts[text] {
			t.Errorf("the page does not say %q", text)
		}
	}
	// a sentence shown without t() would stay English
	if m := regexp.MustCompile(`(?:show\(|textContent = )"[^"]`).FindString(acceptHTML); m != "" {
		t.Errorf("a text is not in t(): %s", m)
	}
}

func TestAcceptPageLanguages(t *testing.T) {
	page := func(languages []string) string {
		t.Helper()
		s := New(nil, nil, nil, nil)
		s.SetInvitations(Invitations{PublicURL: "http://matura.test", Issuer: "http://id.test/realms/matura", ClientID: "matura-console",
			Languages: languages})
		ts := httptest.NewServer(s.Handler())
		defer ts.Close()
		res, err := http.Get(ts.URL + "/invitations/accept")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%d", res.StatusCode)
		}
		return string(b)
	}
	if p := page(nil); !strings.Contains(p, "const TEXTS = {};") || strings.Contains(p, `"languages"`) || strings.Contains(p, "招待") {
		t.Error("the page of an installation with English only names another language")
	}
	p := page([]string{"en", "ja"})
	if !strings.Contains(p, `"languages":["en","ja"]`) || !strings.Contains(p, "招待を確認しています…") {
		t.Error("the page has no Japanese texts, or does not say that they are offered")
	}
	if got := string(textsFor([]string{"en"})); got != "{}" {
		t.Errorf("English has texts: %s", got)
	}
}
