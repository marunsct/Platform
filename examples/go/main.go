// SPDX-License-Identifier: Apache-2.0

// Notes is a small net/http app whose people sign in with Matura.
//
//	/             start page
//	/notes        the organisation's notes; adding one takes the permission note.write
//	/admin        deletes them all: note.write, and a second factor in this sign-in
//	/api/notes    the same as JSON, for the app's own pages and, with a bearer token, for agents and scripts
//	/auth/...     the sign-in kit's routes: sign-in, callback, switch, sign-out, me, organisations
//	/healthz      200 while the app runs
//
// Notes live in this process's memory: a sample. Settings: README.md.
package main

import (
	"cmp"
	"embed"
	"encoding/json"
	"html/template"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/marunsct/Platform/sdk/go/maturasignin"
)

//go:embed pages.html
var files embed.FS

var pages = template.Must(template.ParseFS(files, "pages.html"))

// notes are kept by organisation id, which comes from the verified token and from nowhere else.
type notes struct {
	mu   sync.Mutex
	byID map[string][]string
}

func (n *notes) of(organisation string) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string{}, n.byID[organisation]...)
}

func (n *notes) add(organisation, text string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	kept := append(n.byID[organisation], text)
	n.byID[organisation] = kept[max(0, len(kept)-100):]
}

func (n *notes) deleteAll(organisation string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.byID, organisation)
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	o, err := maturasignin.OptionsFromEnv() // an error when a setting is missing or unsafe
	if err != nil {
		return err
	}
	app, err := newApp(o)
	if err != nil {
		return err
	}
	address := cmp.Or(os.Getenv("ADDR"), "localhost:6011")
	log.Printf("Notes listens on %s; open %s", address, o.AppURL)
	return (&http.Server{Addr: address, Handler: app, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe()
}

func newApp(o maturasignin.Options) (http.Handler, error) {
	o.AfterSignIn = "/notes"
	o.OnError = func(r *http.Request, err error) { log.Printf("sign-in: %s: %v", r.URL.Path, err) } // never holds a token
	kit, err := maturasignin.New(o)
	if err != nil {
		return nil, err
	}
	kept := &notes{byID: map[string][]string{}}
	read, write := maturasignin.WithPermission("note.read"), maturasignin.WithPermission("note.write")
	mux := http.NewServeMux()
	mux.Handle(kit.Prefix()+"/", kit.Handler())

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) { show(w, "home", nil) })

	mux.Handle("GET /notes", kit.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := maturasignin.SessionFrom(r.Context())
		organisations, err := s.Organisations(r.Context())
		if err != nil { // the page works without the list
			log.Printf("the list of organisations: %v", err)
		}
		name := s.Principal.TenantSlug
		for _, organisation := range organisations {
			if organisation.Current {
				name = organisation.Name
			}
		}
		show(w, "notes", map[string]any{"Organisation": name, "Organisations": organisations, "Email": cmp.Or(s.Principal.Email, s.Principal.UserID),
			"Notes": kept.of(s.Principal.TenantID), "MayWrite": s.Principal.Has("note.write")})
	}), read))

	mux.Handle("POST /notes", kit.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 10_000)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "the note is too long, or not a form", http.StatusRequestEntityTooLarge)
			return
		}
		if text := []rune(strings.TrimSpace(r.PostForm.Get("text"))); len(text) > 0 {
			kept.add(maturasignin.SessionFrom(r.Context()).Principal.TenantID, string(text[:min(len(text), 500)]))
		}
		http.Redirect(w, r, "/notes", http.StatusSeeOther)
	}), write))

	mux.Handle("GET /admin", kit.Require(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		show(w, "admin", nil)
	}), write, maturasignin.WithStepUp()))

	mux.Handle("POST /admin", kit.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kept.deleteAll(maturasignin.SessionFrom(r.Context()).Principal.TenantID)
		http.Redirect(w, r, "/notes", http.StatusSeeOther)
	}), write, maturasignin.WithStepUp()))

	mux.Handle("GET /api/notes", kit.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		organisation := maturasignin.SessionFrom(r.Context()).Principal.TenantID
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"organisation": organisation, "items": kept.of(organisation)})
	}), read, maturasignin.WithBearer()))

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	return mux, nil
}

func show(w http.ResponseWriter, page string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := pages.ExecuteTemplate(w, page, data); err != nil {
		log.Printf("page %s: %v", page, err)
	}
}
