// SPDX-License-Identifier: Apache-2.0

// Package portal serves the customer portal (web/portal, built into dist/) at /portal/ with its runtime
// configuration and a strict Content-Security-Policy. The build output is committed so `go build` needs no Node.
package portal

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/json"
	"html"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed all:dist
var dist embed.FS

// Prefix is where the portal is mounted.
const Prefix = "/portal/"

// compressAbove is the size in bytes above which a file is also kept compressed with gzip.
const compressAbove = 1024

// Config is what the portal's browser code needs at run time. It is written into index.html (the meta element
// matura-portal-config) and served as /portal/config.json.
type Config struct {
	Auth     string `json:"auth"`      // oidc, or dev when maturad trusts X-Matura-Dev-* headers
	Issuer   string `json:"issuer"`    // OIDC issuer (Keycloak realm URL) the browser signs in with
	ClientID string `json:"client_id"` // public client, authorization code with PKCE
	Product  string `json:"product"`   // name shown in the portal
	// Mail says whether maturad sends mail itself; without it, invitation links are passed on by hand.
	Mail bool `json:"mail"`
	// Languages are those the portal offers, its default first; nil: English only.
	Languages []string `json:"languages,omitempty"`
	// Social gives the social sign-in providers that are on (google, github), given as "social"; nil: none.
	Social func() []string `json:"-"`
}

// runtimeConfig is Config as the browser gets it.
type runtimeConfig struct {
	Config
	Social []string `json:"social"`
}

// Portal serves the embedded portal. Everything but the configuration is fixed once New returns.
type Portal struct {
	cfg   Config
	files map[string]content // the built files by name, read and compressed once
	index []byte
	csp   string
	pages sync.Map // the configuration as JSON → content: index.html with it written in
}

// content is what one address serves: the bytes, and the same compressed with gzip when that is worth it (else nil).
type content struct{ plain, gz []byte }

// New prepares the portal. A missing build (dist without index.html) still serves a short page saying so.
func New(cfg Config) *Portal {
	if cfg.Auth == "" {
		cfg.Auth = "oidc"
	}
	if cfg.Product == "" {
		cfg.Product = "Matura"
	}
	files, _ := fs.Sub(dist, "dist")
	index, err := fs.ReadFile(files, "index.html")
	if err != nil {
		index = []byte("<!doctype html><title>Matura</title><p>The portal is not built. Run <code>make portal</code>.</p>")
	}
	return &Portal{cfg: cfg, files: load(files), index: index, csp: csp(cfg.Issuer)}
}

// load reads every built file and compresses those over compressAbove, once, so that no request pays for it. Files
// that are already compressed (fonts, images) do not get smaller and are served as they are. index.html is left out:
// it is served with its configuration in it.
func load(files fs.FS) map[string]content {
	out := map[string]content{}
	_ = fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || name == "index.html" {
			return err
		}
		b, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		out[name] = content{plain: b, gz: compress(b)}
		return nil
	})
	return out
}

// compress returns b compressed with gzip, or nil when b is small or does not get smaller.
func compress(b []byte) []byte {
	if len(b) <= compressAbove {
		return nil
	}
	var buf bytes.Buffer
	w, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression) // fails only for an unknown level
	_, _ = w.Write(b)                                       // a bytes.Buffer takes every write
	if w.Close() != nil || buf.Len() >= len(b) {
		return nil
	}
	return buf.Bytes()
}

// acceptsGzip reports whether the request's Accept-Encoding allows gzip: named, or covered by "*", with a quality
// above zero.
func acceptsGzip(r *http.Request) bool {
	star := false
	for _, header := range r.Header.Values("Accept-Encoding") {
		for _, item := range strings.Split(header, ",") {
			coding, params, _ := strings.Cut(item, ";")
			allowed := true
			if k, v, ok := strings.Cut(strings.TrimSpace(params), "="); ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				allowed = err == nil && q > 0
			}
			switch strings.ToLower(strings.TrimSpace(coding)) {
			case "gzip", "x-gzip":
				return allowed
			case "*":
				star = allowed
			}
		}
	}
	return star
}

// csp allows only the portal's own files, and network calls to maturad and the identity provider.
func csp(issuer string) string {
	connect := "'self'"
	if o := originOf(issuer); o != "" {
		connect += " " + o
	}
	return "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; " +
		"connect-src " + connect + "; manifest-src 'self'; base-uri 'none'; form-action 'none'; " +
		"frame-ancestors 'none'; object-src 'none'"
}

func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func (p *Portal) secure(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", p.csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer") // the sign-in callback URL carries a one-time code
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
}

// config is the configuration as JSON. The social providers that are on change while maturad runs (the reconciler
// finds them), so it is made at each request.
func (p *Portal) config() []byte {
	social := []string{}
	if p.cfg.Social != nil {
		social = append(social, p.cfg.Social()...)
	}
	b, _ := json.Marshal(runtimeConfig{Config: p.cfg, Social: social}) // strings only: cannot fail
	return b
}

// page returns index.html with the configuration in a meta element, which is not script, so the
// Content-Security-Policy holds. The portal reads it there and need not ask for config.json. It is made once for each
// configuration: there are only as many as there are sets of social providers.
func (p *Portal) page() content {
	conf := string(p.config())
	if v, ok := p.pages.Load(conf); ok {
		return v.(content)
	}
	plain := p.index
	if at := bytes.Index(p.index, []byte("</head>")); at >= 0 {
		meta := `<meta name="matura-portal-config" content="` + html.EscapeString(conf) + `">`
		plain = bytes.Join([][]byte{p.index[:at], []byte(meta), p.index[at:]}, nil)
	}
	v, _ := p.pages.LoadOrStore(conf, content{plain: plain, gz: compress(plain)})
	return v.(content)
}

// ConfigJSON serves GET /portal/config.json.
func (p *Portal) ConfigJSON(w http.ResponseWriter, r *http.Request) {
	p.secure(w)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(append(p.config(), '\n'))
}

// send writes c, compressed when there is a compressed form and the request accepts it. A request for a range gets it
// from the plain bytes: ranges count in the bytes of the file.
func send(w http.ResponseWriter, r *http.Request, name string, c content) {
	h := w.Header()
	ctype := mime.TypeByExtension(path.Ext(name))
	if ctype == "" {
		ctype = http.DetectContentType(c.plain)
	}
	h.Set("Content-Type", ctype)
	if c.gz != nil {
		h.Set("Vary", "Accept-Encoding") // on both answers: a cache must not give one to who asked for the other
		if r.Header.Get("Range") == "" && acceptsGzip(r) {
			h.Set("Content-Encoding", "gzip")
			h.Set("Content-Length", strconv.Itoa(len(c.gz)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(c.gz)
			}
			return
		}
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(c.plain))
}

// Files serves GET /portal/…: built files, and index.html for any other path so the browser router can take it.
func (p *Portal) Files(w http.ResponseWriter, r *http.Request) {
	p.secure(w)
	name := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(r.URL.Path, Prefix)), "/")
	if name != "" && name != "index.html" {
		if c, ok := p.files[name]; ok {
			if strings.HasPrefix(name, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable") // names carry a content hash
			} else {
				w.Header().Set("Cache-Control", "public, max-age=3600")
			}
			send(w, r, name, c)
			return
		}
		// a missing script or stylesheet is a 404, not the app's HTML
		if strings.HasPrefix(name, "assets/") || path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
	}
	w.Header().Set("Cache-Control", "no-cache")
	send(w, r, "index.html", p.page())
}
