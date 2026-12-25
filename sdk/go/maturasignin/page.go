// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"crypto/sha256"
	"encoding/base64"
	"html"
	"strings"
)

// The kit's own page for a refusal, the same in every SDK (contract §13.2; error_page in the vectors).

const errorStyle = ":root{color-scheme:light dark}" +
	"body{margin:0;font:1rem/1.5 system-ui,sans-serif;color:#1b1d21;background:#fff}" +
	"main{max-width:30rem;margin:0 auto;padding:15vh 1.25rem 2rem}" +
	"h1{margin:0 0 .5rem;font-size:1.5rem;line-height:1.25}" +
	"p{margin:0 0 1rem}" +
	"ul{margin:0;padding:0;list-style:none}" +
	"a{display:inline-block;padding:.625rem 0;color:#0b57d0}" +
	"@media(prefers-color-scheme:dark){body{color:#e6e8eb;background:#17181b}a{color:#a8c7fa}}"

var errorHeaders = func() map[string]string {
	hash := sha256.Sum256([]byte(errorStyle))
	return map[string]string{
		"Content-Type": "text/html; charset=utf-8",
		"Content-Security-Policy": "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(hash[:]) +
			"'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		"X-Frame-Options": "DENY",
		"Referrer-Policy": "no-referrer", // the address of a callback holds a code
	}
}()

type errorLink struct{ to, text string }

var (
	linkSignIn = errorLink{"/sign-in", "Sign in again"}
	linkChoose = errorLink{"/sign-in?organisation=%40choose", "Choose another organisation"}
)

// errorLinks are what may help, by code; the others have linkSignIn. Every page also leads back to the app.
var errorLinks = map[string][]errorLink{
	"not_a_member": {linkChoose}, "app_not_enabled": {linkChoose}, "tenant_suspended": {linkChoose},
	"tenant_pending_deletion": {linkChoose}, tooLarge: {linkChoose}, "access_denied": {linkSignIn, linkChoose},
	"forbidden": {linkChoose, linkSignIn},
}

func errorHTML(code, prefix, portalURL string) string {
	e, heading := errorTexts[code], "Sign-in failed"
	if e.status == 403 {
		heading = "No access"
	}
	var links strings.Builder
	link := func(to, text string) {
		links.WriteString(`<li><a href="` + html.EscapeString(to) + `">` + text + "</a></li>\n")
	}
	if code == "no_organisation" && portalURL != "" {
		link(portalURL, "Open the portal")
	}
	helps, ok := errorLinks[code]
	if !ok {
		helps = []errorLink{linkSignIn}
	}
	for _, l := range helps {
		link(prefix+l.to, l.text)
	}
	link("/", "Back to the app")
	return "<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n" +
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n" +
		"<title>" + heading + "</title>\n<style>" + errorStyle + "</style>\n</head>\n<body>\n<main>\n<h1>" + heading + "</h1>\n" +
		"<p>" + html.EscapeString(e.text) + "</p>\n<ul>\n" + links.String() + "</ul>\n</main>\n</body>\n</html>\n"
}
