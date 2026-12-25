// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/portal"
)

// TestPortalServed checks maturad serves the embedded portal: index, hashed assets, SPA fallback for client routes,
// the runtime configuration, and a strict Content-Security-Policy on all of it.
func TestPortalServed(t *testing.T) {
	server := api.New(nil, nil, nil, nil)
	server.SetPortal(portal.Config{Auth: "oidc", Issuer: "https://id.example.com/realms/matura", ClientID: "matura-console", Mail: true})
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()

	get := func(path string) (*http.Response, string) {
		t.Helper()
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := c.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, string(b)
	}
	strictCSP := func(path string, res *http.Response) {
		t.Helper()
		csp := res.Header.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'self';", "style-src 'self';",
			"connect-src 'self' https://id.example.com;", "frame-ancestors 'none'", "base-uri 'none'", "object-src 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP %q lacks %q", path, csp, want)
			}
		}
		if strings.Contains(csp, "unsafe-") {
			t.Errorf("%s: CSP allows unsafe sources: %q", path, csp)
		}
		if res.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", path)
		}
	}

	res, index := get("/portal/")
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("/portal/: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	strictCSP("/portal/", res)
	if res.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("index Cache-Control = %q", res.Header.Get("Cache-Control"))
	}
	if strings.Contains(index, "<script>") || strings.Contains(index, "<style") {
		t.Error("index.html has inline script or style, which the CSP would block")
	}
	asset := regexp.MustCompile(`/portal/assets/[A-Za-z0-9_-]+\.js`).FindString(index)
	if asset == "" {
		t.Fatalf("index.html references no script: %s", index)
	}

	res, body := get(asset)
	if res.StatusCode != http.StatusOK || !strings.Contains(res.Header.Get("Content-Type"), "javascript") || len(body) == 0 {
		t.Fatalf("%s: %d %s", asset, res.StatusCode, res.Header.Get("Content-Type"))
	}
	if !strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("asset Cache-Control = %q", res.Header.Get("Cache-Control"))
	}
	strictCSP(asset, res)

	for _, path := range []string{"/portal/t/0b9e3b8e-8f5c-4a43-9a32-6c1d2c55d0a1/members", "/portal/account", "/portal/callback?code=x&state=y"} {
		res, body := get(path)
		if res.StatusCode != http.StatusOK || body != index {
			t.Errorf("%s: want the SPA index, got %d", path, res.StatusCode)
		}
		strictCSP(path, res)
	}
	for _, path := range []string{"/portal/assets/missing.js", "/portal/nope.css"} {
		if res, _ := get(path); res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d, want 404 rather than the index", path, res.StatusCode)
		}
	}
	if res, _ := get("/portal"); res.StatusCode != http.StatusTemporaryRedirect || res.Header.Get("Location") != "/portal/" {
		t.Errorf("/portal: %d to %q, want a redirect to /portal/", res.StatusCode, res.Header.Get("Location"))
	}
	if res, _ := get("/portal/../v1/me"); res.StatusCode == http.StatusOK {
		t.Error("path traversal reached outside the portal")
	}

	res, body = get("/portal/config.json")
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("config.json: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("config.json Cache-Control = %q", res.Header.Get("Cache-Control"))
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(body), &cfg); err != nil {
		t.Fatal(err)
	}
	if s, ok := cfg["social"].([]any); !ok || len(s) != 0 {
		t.Errorf("config.json social = %v, want [] (no provider is on)", cfg["social"])
	}
	if cfg["mail"] != true {
		t.Errorf("config.json mail = %v, want true", cfg["mail"])
	}
	want := map[string]string{"auth": "oidc", "issuer": "https://id.example.com/realms/matura", "client_id": "matura-console", "product": "Matura"}
	for k, v := range want {
		if cfg[k] != v {
			t.Errorf("config.json %s = %v, want %q", k, cfg[k], v)
		}
	}
	if _, there := cfg["languages"]; there {
		t.Errorf("config.json names languages %v where there is only English", cfg["languages"])
	}
	server.SetPortal(portal.Config{Languages: []string{"ja", "en"}})
	two := httptest.NewServer(server.Handler())
	defer two.Close()
	res, err := http.Get(two.URL + "/portal/config.json")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); !strings.Contains(string(b), `"languages":["ja","en"]`) {
		t.Errorf("config.json does not name the languages offered: %s", b)
	}
}

// TestPortalCompression checks that the portal's files and its page are sent compressed to who accepts gzip, plain to
// everyone else, and that a range is a range of the file itself.
func TestPortalCompression(t *testing.T) {
	server := api.New(nil, nil, nil, nil)
	// a long product name, so that the page itself is over the size from which it is compressed
	server.SetPortal(portal.Config{Issuer: "https://id.example.com/realms/matura", Product: strings.Repeat("Matura ", 200)})
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()

	// a client that neither asks for gzip by itself nor unpacks it
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	do := func(method, path string, headers ...string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res, b
	}
	unpack := func(b []byte) []byte {
		t.Helper()
		r, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	_, index := do("GET", "/portal/")
	script := regexp.MustCompile(`/portal/assets/[A-Za-z0-9_-]+\.js`).FindString(string(index))
	style := regexp.MustCompile(`/portal/assets/[A-Za-z0-9_-]+\.css`).FindString(string(index))
	if script == "" || style == "" {
		t.Fatalf("index.html references no script or no stylesheet: %s", index)
	}

	for path, ctype := range map[string]string{script: "javascript", style: "text/css", "/portal/account": "text/html"} {
		res, plain := do("GET", path)
		if res.StatusCode != http.StatusOK || res.Header.Get("Content-Encoding") != "" {
			t.Fatalf("%s without Accept-Encoding: %d, encoding %q", path, res.StatusCode, res.Header.Get("Content-Encoding"))
		}
		if !strings.Contains(res.Header.Get("Content-Type"), ctype) || res.ContentLength != int64(len(plain)) {
			t.Errorf("%s: type %q, length %d for %d bytes", path, res.Header.Get("Content-Type"), res.ContentLength, len(plain))
		}
		if res.Header.Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s plain: Vary = %q", path, res.Header.Get("Vary"))
		}
		for _, accept := range []string{"gzip", "br, gzip;q=0.5", "*"} {
			res, packed := do("GET", path, "Accept-Encoding", accept)
			if res.Header.Get("Content-Encoding") != "gzip" || res.Header.Get("Vary") != "Accept-Encoding" {
				t.Fatalf("%s with %q: encoding %q, Vary %q", path, accept, res.Header.Get("Content-Encoding"), res.Header.Get("Vary"))
			}
			if res.ContentLength != int64(len(packed)) || len(packed) >= len(plain) {
				t.Errorf("%s with %q: Content-Length %d for %d bytes, %d plain", path, accept, res.ContentLength, len(packed), len(plain))
			}
			if !strings.Contains(res.Header.Get("Content-Type"), ctype) || !bytes.Equal(unpack(packed), plain) {
				t.Errorf("%s with %q: type %q, or the content differs", path, accept, res.Header.Get("Content-Type"))
			}
			if res.Header.Get("Content-Security-Policy") == "" {
				t.Errorf("%s with %q: no CSP", path, accept)
			}
		}
		for _, refuse := range []string{"identity", "gzip;q=0", "gzip; q=0, *", "br"} {
			if res, got := do("GET", path, "Accept-Encoding", refuse); res.Header.Get("Content-Encoding") != "" || !bytes.Equal(got, plain) {
				t.Errorf("%s with %q: encoding %q", path, refuse, res.Header.Get("Content-Encoding"))
			}
		}
		res, got := do("HEAD", path, "Accept-Encoding", "gzip")
		if res.Header.Get("Content-Encoding") != "gzip" || res.ContentLength <= 0 || len(got) != 0 {
			t.Errorf("HEAD %s: encoding %q, length %d, %d bytes", path, res.Header.Get("Content-Encoding"), res.ContentLength, len(got))
		}
		res, got = do("GET", path, "Accept-Encoding", "gzip", "Range", "bytes=10-19")
		if res.StatusCode != http.StatusPartialContent || res.Header.Get("Content-Encoding") != "" || !bytes.Equal(got, plain[10:20]) {
			t.Errorf("%s ranged: %d, encoding %q, %q", path, res.StatusCode, res.Header.Get("Content-Encoding"), got)
		}
	}
}

// TestPortalPageConfig checks the configuration written into index.html: escaped, the same as config.json, and read at
// each request, so that a social provider turned on while maturad runs shows at once.
func TestPortalPageConfig(t *testing.T) {
	var social atomic.Value
	social.Store([]string{})
	const product = `"<>&' </head><script>alert(1)</script>`
	server := api.New(nil, nil, nil, nil)
	server.SetPortal(portal.Config{Issuer: "https://id.example.com/realms/matura", ClientID: "matura-console", Product: product,
		Social: func() []string { return social.Load().([]string) }})
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()
	get := func(path string) string {
		t.Helper()
		res, err := http.Get(ts.URL + path) // asks for gzip and unpacks it
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	meta := regexp.MustCompile(`<meta name="matura-portal-config" content="([^"<>]*)">`)
	for _, on := range [][]string{{}, {"google"}, {"google", "github"}, {}} {
		social.Store(on)
		index := get("/portal/")
		if strings.Contains(index, "<script>") || strings.Contains(index, "<style") {
			t.Fatalf("the configuration opened an element: %s", index)
		}
		found := meta.FindAllStringSubmatch(index, -1)
		if len(found) != 1 || strings.Index(index, found[0][0]) > strings.Index(index, "</head>") {
			t.Fatalf("want one configuration element in the head, got %d: %s", len(found), index)
		}
		var written, served map[string]any
		if err := json.Unmarshal([]byte(html.UnescapeString(found[0][1])), &written); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(get("/portal/config.json")), &served); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(written, served) {
			t.Errorf("the page has %v, config.json %v", written, served)
		}
		want := make([]any, len(on))
		for i, s := range on {
			want[i] = s
		}
		if written["product"] != product || written["auth"] != "oidc" || written["client_id"] != "matura-console" ||
			!reflect.DeepEqual(written["social"], want) {
			t.Errorf("with %v on, the page has %v", on, written)
		}
		if deep := get("/portal/t/x/members"); deep != index {
			t.Error("a client route does not get the same page as /portal/")
		}
	}
}
