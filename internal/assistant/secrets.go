// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"math"
	"regexp"
	"strings"
)

// What a person should not paste into a conversation (§8.1): the portal checks before sending, and the server checks
// again and refuses the turn. This reduces accidents; it cannot stop someone determined.
var secretPatterns = []struct {
	re   *regexp.Regexp
	what string
}{
	{regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`), "a token (JWT)"},
	{regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*(PRIVATE KEY|CERTIFICATE|KEY)-----`), "a key or certificate (PEM)"},
	// Matura's own SCIM tokens, and the usual shapes of API keys
	{regexp.MustCompile(`\bscim_[A-Za-z0-9_-]{20,}`), "a SCIM token"},
	{regexp.MustCompile(`\bsk-(ant-|proj-)?[A-Za-z0-9_-]{16,}`), "an API key"},
	{regexp.MustCompile(`\b(ghp|gho|ghs|github_pat|xox[abpr]|AKIA)[A-Za-z0-9_-]{12,}`), "an access key"},
}

// assigned is "password: <value>" and the like; the value must look like one (a digit or a symbol in it), so that
// "password: how do I reset it?" is a question, not a secret.
var assigned = regexp.MustCompile(`(?i)\b(password|passwd|client[_ ]secret|api[_ ]key|secret)\s*[:=]\s*(\S{8,})`)

// longRun finds long unbroken strings, which are checked for entropy.
var longRun = regexp.MustCompile(`[A-Za-z0-9+/=_\-]{32,}`)

// LooksSecret says whether text seems to hold a secret, and what kind. The portal's composer runs the same rules.
func LooksSecret(text string) (string, bool) {
	for _, p := range secretPatterns {
		if p.re.MatchString(text) {
			return p.what, true
		}
	}
	for _, m := range assigned.FindAllStringSubmatch(text, -1) {
		if strings.ContainsFunc(m[2], func(r rune) bool { return r >= '0' && r <= '9' || strings.ContainsRune("!@#$%^&*_-+=~", r) }) {
			return "a password or secret", true
		}
	}
	for _, run := range longRun.FindAllString(text, -1) {
		if isUUIDish(run) {
			continue
		}
		if entropy(run) >= 4.0 && mixed(run) {
			return "a long random string (a key or token)", true
		}
	}
	return "", false
}

// isUUIDish: ids are not secrets, and people paste them when they ask about a record.
func isUUIDish(s string) bool {
	h := strings.ReplaceAll(s, "-", "")
	if len(h)%32 != 0 {
		return false
	}
	for _, r := range h {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

// entropy is the Shannon entropy of s in bits per character.
func entropy(s string) float64 {
	counts := map[rune]int{}
	for _, r := range s {
		counts[r]++
	}
	n := float64(len(s))
	e := 0.0
	for _, c := range counts {
		p := float64(c) / n
		e -= p * math.Log2(p)
	}
	return e
}

// mixed: letters of both cases and digits, as random keys have and words do not.
func mixed(s string) bool {
	var lower, upper, digit bool
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= '0' && r <= '9':
			digit = true
		}
	}
	return lower && upper && digit
}
