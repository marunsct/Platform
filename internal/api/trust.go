// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"sync"
	"time"

	"github.com/marunsct/Platform/internal/readiness"
)

// Trust page (TS25, technical specification §14.4): the installation's public security posture, from the readiness
// controls marked public. Off unless MATURA_TRUST_PAGE=on; rendered on request and kept for five minutes.

const (
	trustTTL = 5 * time.Minute
	// a rendering that failed is tried again after this long, however many visitors ask meanwhile
	trustRetry = time.Minute
	// how long one rendering may take; the visitor who caused it may leave, the next ones want the result
	trustTimeout = 20 * time.Second
)

const trustCSS = `:root{color-scheme:light dark;--bg:light-dark(oklch(0.975 0.004 200),oklch(0.16 0.008 210));--surface:light-dark(oklch(1 0 0),oklch(0.2 0.009 210));
--fg:light-dark(oklch(0.21 0.015 220),oklch(0.95 0.005 200));--muted:light-dark(oklch(0.45 0.015 220),oklch(0.74 0.01 200));--line:light-dark(oklch(0.9 0.006 210),oklch(0.28 0.01 210));
--edge:light-dark(var(--line),oklch(0.37 0.012 210));--link:light-dark(oklch(0.42 0.1 172),oklch(0.8 0.11 172));
--ok:light-dark(oklch(0.5 0.12 150),oklch(0.74 0.13 150));--no:light-dark(oklch(0.53 0.19 27),oklch(0.68 0.17 27))}
*{box-sizing:border-box}body{margin:0;padding:2rem 1rem;background:var(--bg);color:var(--fg);font:0.875rem/1.25rem ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;-webkit-font-smoothing:antialiased}
main{max-width:45rem;margin:0 auto;padding:2rem;background:var(--surface);border-radius:14px;overflow-wrap:anywhere;
box-shadow:0 0 0 1px var(--edge),0 24px 60px -16px light-dark(oklch(0.2 0.02 220/0.3),transparent)}
@media (max-width:30rem){body{padding:1rem}main{padding:1.5rem 1.25rem}}
h1{font-size:1.625rem;line-height:2rem;letter-spacing:-0.015em;font-weight:600;margin:0 0 .75rem}.lead{font-size:1rem;line-height:1.5rem;margin:0 0 .25rem}
.muted{color:var(--muted);font-size:.8125rem;line-height:1.125rem}a{color:var(--link)}a:focus-visible{outline:2px solid var(--link);outline-offset:2px}
.controls{list-style:none;padding:0;margin:1.5rem 0;border-top:1px solid var(--line)}
.controls li{display:flex;gap:1rem;align-items:flex-start;padding:.75rem 0;border-bottom:1px solid var(--line)}
.controls small{display:block;color:var(--muted);font-size:.75rem;line-height:1rem;margin-top:.125rem}
.badge{flex:0 0 7rem;font-size:.75rem;line-height:1.25rem;font-weight:600}.in-place .badge{color:var(--ok)}.not-in-place .badge{color:var(--no)}.not-applicable .badge{color:var(--muted)}
.notice{margin-top:1.5rem}`

var (
	//go:embed trust.html
	trustHTML string
	trustTmpl = template.Must(template.New("trust").Funcs(template.FuncMap{"statusText": func(s string) string {
		switch s {
		case "in-place":
			return "In place"
		case "not-in-place":
			return "Not in place"
		case "available":
			return "Available"
		}
		return "Not applicable"
	}}).Parse(trustHTML))
	trustCSP = func() string {
		sum := sha256.Sum256([]byte(trustCSS))
		return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; " +
			"img-src 'none'; script-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	}()
)

type trustCache struct {
	mu   sync.Mutex
	at   time.Time
	html []byte
	json []byte
	err  error // why the last rendering failed, when there is no earlier page to serve
	// rendering is closed when the rendering under way has ended; nil: none is
	rendering chan struct{}
	resets    int // reset calls so far
}

func (c *trustCache) reset() {
	c.mu.Lock()
	c.at = time.Time{}
	c.resets++
	c.mu.Unlock()
}

// renderTrust returns the page and its JSON, rendering them again when older than trustTTL. One request renders, and
// waits for the result; others get the previous page meanwhile, or wait too while there is none. When rendering fails,
// the previous page is served, and the next attempt waits for trustRetry.
func (s *Server) renderTrust(r *http.Request) (page, doc []byte, err error) {
	c := &s.trust
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.at.IsZero() || time.Since(c.at) >= trustTTL {
		done := c.rendering
		if done == nil {
			s.renderTrustAgain(r, c)
			break
		}
		if c.html != nil {
			break
		}
		c.mu.Unlock()
		select {
		case <-done:
			c.mu.Lock()
		case <-r.Context().Done():
			c.mu.Lock()
			return nil, nil, r.Context().Err()
		}
	}
	if c.html == nil {
		return nil, nil, c.err
	}
	return c.html, c.json, nil
}

// renderTrustAgain renders the page into c. The caller holds c.mu, which is free during the rendering.
func (s *Server) renderTrustAgain(r *http.Request, c *trustCache) {
	done, resets := make(chan struct{}), c.resets
	c.rendering = done
	c.mu.Unlock()
	var page, doc []byte
	err := errors.New("the rendering did not end")
	defer func() { // also after a panic: others may be waiting
		c.mu.Lock()
		c.rendering = nil
		if c.err = err; err == nil {
			c.html, c.json = page, doc
		} else if c.html != nil {
			s.log.ErrorContext(r.Context(), "trust page not rendered again; serving the previous one", "err", err)
		}
		if c.resets == resets { // else the page may lack what changed, and the next visitor renders it again
			if c.at = time.Now(); err != nil {
				c.at = c.at.Add(trustRetry - trustTTL)
			}
		}
		close(done)
	}()
	page, doc, err = s.trustDocuments(r)
}

// trustDocuments makes the page and its JSON from the installation's state now.
func (s *Server) trustDocuments(r *http.Request) (page, doc []byte, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), trustTimeout)
	defer cancel()
	rep, err := s.report(ctx)
	if err != nil {
		return nil, nil, err
	}
	t := readiness.Public(rep, s.install.SecurityContact)
	var b bytes.Buffer
	if err := trustTmpl.Execute(&b, map[string]any{"T": t, "CSS": template.CSS(trustCSS),
		"Checked": t.GeneratedAt.Format("2006-01-02 15:04")}); err != nil {
		return nil, nil, err
	}
	j, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return b.Bytes(), append(j, '\n'), nil
}

func (s *Server) trustPage(asJSON bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.install.TrustPage {
			problem(w, http.StatusNotFound, "not-found", "the trust page is turned off on this installation")
			return
		}
		page, doc, err := s.renderTrust(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		h := w.Header()
		h.Set("Cache-Control", "public, max-age=300")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if asJSON {
			h.Set("Content-Type", "application/json")
			h.Set("Access-Control-Allow-Origin", "*")
			_, _ = w.Write(doc)
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", trustCSP)
		_, _ = w.Write(page)
	}
}
