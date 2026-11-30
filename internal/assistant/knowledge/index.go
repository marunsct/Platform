// SPDX-License-Identifier: Apache-2.0

package knowledge

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// BM25 parameters: the usual ones.
const (
	bm25K1 = 1.2
	bm25B  = 0.75
	// titleBoost repeats the heading trail's terms, so that a section about a thing ranks above one that mentions it
	titleBoost = 3
	// audienceBoost multiplies the score of sections written for the asked audience (or for everyone)
	audienceBoost = 1.3
	// titleCoverage raises a section by up to this share when its own heading has the query's terms: a question
	// "how do I test my app" belongs to "How to test your app" more than to a section that mentions testing
	titleCoverage = 0.5
)

// Index is the search index over the corpus's sections. It is read-only once built and safe for concurrent use.
type Index struct {
	corpus   *Corpus
	sections []Section
	byID     map[string]int
	postings map[string][]posting // term → sections that contain it
	lengths  []float64
	avgLen   float64
}

type posting struct {
	section int
	freq    float64
}

// NewIndex splits every document of c into sections and indexes them.
func NewIndex(c *Corpus) *Index {
	ix := &Index{corpus: c, byID: map[string]int{}, postings: map[string][]posting{}}
	for _, p := range c.Paths() {
		for _, s := range split(c.Docs[p]) {
			if _, dup := ix.byID[s.ID]; dup {
				continue
			}
			ix.byID[s.ID] = len(ix.sections)
			ix.sections = append(ix.sections, s)
		}
	}
	total := 0.0
	for i, s := range ix.sections {
		freq := map[string]float64{}
		n := 0.0
		for _, t := range terms(s.Text) {
			freq[t]++
			n++
		}
		for _, t := range terms(strings.Join(s.Trail, " ")) {
			freq[t] += titleBoost
			n += titleBoost
		}
		for t, f := range freq {
			ix.postings[t] = append(ix.postings[t], posting{section: i, freq: f})
		}
		ix.lengths = append(ix.lengths, n)
		total += n
	}
	if len(ix.sections) > 0 {
		ix.avgLen = total / float64(len(ix.sections))
	}
	return ix
}

// titleShare is the share of the query's terms that the section's own heading has.
func (ix *Index) titleShare(i int, q []string) float64 {
	tt := terms(ix.sections[i].Title)
	n := 0
	for _, t := range q {
		if slices.Contains(tt, t) {
			n++
		}
	}
	return float64(n) / float64(len(q))
}

// Corpus is the corpus the index was built from.
func (ix *Index) Corpus() *Corpus { return ix.corpus }

// Sections returns every section, in corpus order.
func (ix *Index) Sections() []Section { return slices.Clone(ix.sections) }

// Read returns one section by its ID.
func (ix *Index) Read(id string) (Section, bool) {
	i, ok := ix.byID[id]
	if !ok {
		return Section{}, false
	}
	return ix.sections[i], true
}

// Hit is one search result.
type Hit struct {
	ID      string
	Title   string
	Path    string
	Trail   []string
	Extract string // at most two lines of the section, those that match the query best
	Score   float64
}

// Search returns at most n sections for query, best first. audience may be empty; when set, sections written for it
// or for everyone rank higher, and the others are still returned.
func (ix *Index) Search(query string, audience Audience, n int) []Hit {
	q := uniq(terms(query))
	if len(q) == 0 || n <= 0 {
		return nil
	}
	scores := map[int]float64{}
	N := float64(len(ix.sections))
	for _, t := range q {
		ps := ix.postings[t]
		if len(ps) == 0 {
			continue
		}
		idf := math.Log(1 + (N-float64(len(ps))+0.5)/(float64(len(ps))+0.5))
		for _, p := range ps {
			l := ix.lengths[p.section]
			scores[p.section] += idf * p.freq * (bm25K1 + 1) / (p.freq + bm25K1*(1-bm25B+bm25B*l/ix.avgLen))
		}
	}
	type scored struct {
		i int
		s float64
	}
	var all []scored
	for i, s := range scores {
		sec := ix.sections[i]
		s *= sec.Weight * (1 + titleCoverage*ix.titleShare(i, q))
		if audience != "" && (sec.Audience == audience || sec.Audience == All) {
			s *= audienceBoost
		}
		all = append(all, scored{i, s})
	}
	slices.SortFunc(all, func(a, b scored) int {
		if a.s != b.s {
			if a.s > b.s {
				return -1
			}
			return 1
		}
		return strings.Compare(ix.sections[a.i].ID, ix.sections[b.i].ID)
	})
	if len(all) > n {
		all = all[:n]
	}
	out := make([]Hit, len(all))
	for k, a := range all {
		s := ix.sections[a.i]
		out[k] = Hit{ID: s.ID, Title: s.Title, Path: s.Path, Trail: s.Trail, Extract: extract(s.Text, q), Score: a.s}
	}
	return out
}

// extract picks the line of text that shares most terms with the query, and the line after it.
func extract(text string, q []string) string {
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "<!--") || strings.Trim(l, "|-: ") == "" {
			continue
		}
		lines = append(lines, l)
	}
	if len(lines) == 0 {
		return ""
	}
	best, bestN := 0, -1
	for i, l := range lines {
		n := 0
		lt := terms(l)
		for _, t := range q {
			if slices.Contains(lt, t) {
				n++
			}
		}
		if n > bestN {
			best, bestN = i, n
		}
	}
	out := clip(lines[best], 200)
	if best+1 < len(lines) {
		out += "\n" + clip(lines[best+1], 200)
	}
	return out
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

func uniq(ts []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range ts {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// phrases are rewritten to one canonical term before tokenising, both in the corpus and in queries, so that a
// question in one wording finds text in another (the glossary's synonyms, and spellings). Longer phrases first.
var phrases = []struct{ from, to string }{
	{"second factors", "mfa"}, {"second factor", "mfa"}, {"two-factor", "mfa"}, {"two factor", "mfa"},
	{"multi-factor", "mfa"}, {"multifactor", "mfa"}, {"2fa", "mfa"},
	{"single sign-on", "sso"}, {"single sign on", "sso"}, {"single-sign-on", "sso"},
	{"directory sync", "scim"}, {"directory-sync", "scim"},
	{"signing in", "signin"}, {"signed in", "signin"}, {"sign-in", "signin"}, {"sign in", "signin"},
	{"logging in", "signin"}, {"log in", "signin"}, {"login", "signin"}, {"logins", "signin"},
	{"signing out", "signout"}, {"sign-out", "signout"}, {"sign out", "signout"}, {"log out", "signout"},
	{"logout", "signout"},
	{"service accounts", "agent"}, {"service account", "agent"},
	{"client secrets", "appsecret"}, {"client secret", "appsecret"}, {"app secrets", "appsecret"}, {"app secret", "appsecret"},
	{"identity providers", "idp"}, {"identity provider", "idp"},
	{"audit logs", "auditlog"}, {"audit log", "auditlog"}, {"audit trail", "auditlog"},
	{"ip allow-list", "allowlist"}, {"ip allowlist", "allowlist"}, {"allow-list", "allowlist"},
	{"on behalf of", "delegation"}, {"act for", "delegation"},
	{"organizations", "organisation"}, {"organization", "organisation"},
	{"authorization", "authorisation"}, {"authorize", "authorise"},
}

var phraseRE, phraseTo = func() (*regexp.Regexp, map[string]string) {
	alt := make([]string, len(phrases))
	to := map[string]string{}
	for i, p := range phrases {
		alt[i] = regexp.QuoteMeta(p.from)
		to[p.from] = p.to
	}
	return regexp.MustCompile(`\b(` + strings.Join(alt, "|") + `)\b`), to
}()

// canonical maps single words to the term they are indexed as.
var canonical = map[string]string{
	"tenant": "organisation", "tenants": "organisation", "org": "organisation", "orgs": "organisation",
	"organisations": "organisation", "company": "organisation",
	"mfa": "mfa", "otp": "mfa", "totp": "mfa", "authenticator": "mfa",
	"saml": "saml", "oidc": "oidc", "openid": "oidc",
	"webauthn": "passkey", "passkeys": "passkey",
	"provisioning": "scim", "deprovision": "scim", "deprovisioning": "scim",
	"kek": "key", "agents": "agent", "bot": "agent", "bots": "agent",
	"signin": "signin", "signon": "signin",
	"helm": "kubernetes", "k8s": "kubernetes",
	"remove": "remove", "delete": "delete", "kick": "remove",
	"teammate": "member", "colleague": "member", "colleagues": "member", "user": "user",
	"force": "require", "enforce": "require", "mandatory": "require", "compulsory": "require",
	"laptop": "computer", "locally": "computer", "machine": "computer", "desktop": "computer",
	"kicked": "remove", "offboard": "remove", "offboarding": "remove",
}

var stopwords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an and are as at be but by can do does for from has have how i if in into is it
		its me my no not of on or our so that the their them then there these they this to was we what when where which
		who why will with you your yours i'm can't cannot should would could may might must also just than only any
		some each every all one about after before up out over under again more most other such own same too very s t
		get got make made use used using want need`) {
		stopwords[w] = true
	}
}

// terms tokenises text for the index: lower case, the phrases above made canonical, words split at anything that is
// not a letter or digit (a setting like MATURA_SMTP_ADDR also stays whole), stop words dropped, and the rest
// stemmed lightly.
func terms(text string) []string {
	text = phraseRE.ReplaceAllStringFunc(strings.ToLower(text), func(m string) string { return " " + phraseTo[m] + " " })
	var out []string
	for _, w := range strings.FieldsFunc(text, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_')
	}) {
		if strings.Contains(w, "_") {
			if whole := strings.Trim(w, "_"); len(whole) > 2 {
				out = append(out, whole)
			}
			for _, part := range strings.Split(w, "_") {
				out = appendTerm(out, part)
			}
			continue
		}
		out = appendTerm(out, w)
	}
	return out
}

func appendTerm(out []string, w string) []string {
	if w == "" || stopwords[w] {
		return out
	}
	if c, ok := canonical[w]; ok {
		return append(out, stem(c))
	}
	if len(w) == 1 && !unicode.IsDigit(rune(w[0])) {
		return out
	}
	return append(out, stem(w))
}

// suffixes are removed longest first, keeping a stem of at least three letters, so that invite, invited,
// invitation and invitations index alike. A final e or y goes too (policy, policies; verify, verified).
var suffixes = []string{"isations", "isation", "izations", "ization", "ations", "ation", "ings", "ing", "ers", "er",
	"ied", "ies", "ed", "es", "s"}

func stem(w string) string {
	if len(w) <= 3 || strings.ContainsFunc(w, unicode.IsDigit) {
		return w
	}
	for _, s := range suffixes {
		if strings.HasSuffix(w, s) && len(w)-len(s) >= 3 && !(s == "s" && strings.HasSuffix(w, "ss")) {
			w = w[:len(w)-len(s)]
			break
		}
	}
	if len(w) > 3 && (strings.HasSuffix(w, "e") || strings.HasSuffix(w, "y")) {
		w = w[:len(w)-1]
	}
	return w
}
