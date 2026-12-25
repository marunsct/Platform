// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/marunsct/Platform/docs"
	"github.com/marunsct/Platform/internal/ids"
)

// matura app init and matura app schema: a first manifest, and the schema an editor checks it by. Neither asks a
// question or talks to a server; matura app apply --dry-run is the check of what a manifest means.

const appInitUsage = `usage: matura app init [flags]

Writes a first manifest, matura.yaml, with two permissions and three roles to edit, and beside it matura.schema.json,
by which an editor completes and checks it. It asks nothing and needs no Matura; matura app apply --dry-run then says
what registering the app would do.

Exit status: 0 written, 2 anything else (a file that exists, a setting Matura would refuse); then nothing is written.

flags:
`

const appSchemaUsage = `usage: matura app schema [--out FILE]

Prints the JSON Schema of an app manifest (2020-12), or writes it to FILE, replacing what is there.

flags:
`

const schemaFile = "matura.schema.json"

func appInit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura app init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	slug := fs.String("slug", "", "the app's address name (default: from the name of this directory)")
	name := fs.String("name", "", "the app's name as people see it (default: from the slug)")
	var redirects []string
	fs.Func("redirect", "where sign-in returns to; may be given several times (default http://localhost:8000/auth/callback)",
		func(v string) error {
			if u, err := url.Parse(v); err != nil || !u.IsAbs() {
				return errors.New("must be a whole address, such as https://app.example.com/auth/callback")
			}
			redirects = append(redirects, v)
			return nil
		})
	confidential := fs.Bool("confidential", false, "a server-side app that can keep a client secret")
	out := fs.String("out", "matura.yaml", "the file to write")
	noSchema := fs.Bool("no-schema", false, "do not write "+schemaFile)
	force := fs.Bool("force", false, "replace files that exist")
	fs.Usage = func() {
		fmt.Fprint(stderr, appInitUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return parseStatus(err)
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "matura app init:", err)
		return 2
	}
	if *slug == "" {
		dir, err := os.Getwd()
		if err != nil {
			return fail(err)
		}
		*slug = slugOf(filepath.Base(dir))
	}
	if !ids.ValidSlug(*slug) {
		return fail(fmt.Errorf("slug %q must be 3-40 lower-case letters, digits or inner hyphens, and not reserved", *slug))
	}
	if *name == "" {
		*name = strings.ToUpper((*slug)[:1]) + strings.ReplaceAll((*slug)[1:], "-", " ")
	}
	if strings.ContainsFunc(*name+*out, unicode.IsControl) {
		return fail(errors.New("the name and the file's name must each be one line of plain text"))
	}
	if len(redirects) == 0 {
		redirects = []string{"http://localhost:8000/auth/callback"}
	}
	files := []newFile{{*out, firstManifest(*slug, *name, redirects, *confidential, filepath.Base(*out), !*noSchema)}}
	if _, err := loadManifest("-", bytes.NewReader(files[0].content)); err != nil { // as maturad reads it
		return fail(fmt.Errorf("this manifest would be refused: %w", err))
	}
	if !*noSchema {
		schema := newFile{filepath.Join(filepath.Dir(*out), schemaFile), docs.ManifestSchema}
		if schema.path == filepath.Clean(*out) {
			return fail(fmt.Errorf("%s is the schema's name: give the manifest another, or --no-schema", *out))
		}
		if old, err := os.ReadFile(schema.path); err != nil || !bytes.Equal(old, schema.content) {
			files = append(files, schema)
		}
	}
	if !*force {
		for _, f := range files {
			if _, err := os.Lstat(f.path); err == nil {
				return fail(fmt.Errorf("%s exists; --force replaces it. Nothing was written", f.path))
			}
		}
	}
	for _, f := range files {
		if err := f.write(*force); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "wrote", f.path)
	}
	fmt.Fprintf(stdout, "Next: name the permissions your code checks, then: matura app apply --dry-run %s\n", *out)
	return 0
}

func appSchema(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura app schema", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "the file to write (default: print it)")
	fs.Usage = func() {
		fmt.Fprint(stderr, appSchemaUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return parseStatus(err)
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	var err error
	if *out == "" {
		_, err = stdout.Write(docs.ManifestSchema)
	} else {
		err = newFile{*out, docs.ManifestSchema}.write(true)
	}
	if err != nil {
		fmt.Fprintln(stderr, "matura app schema:", err)
		return 2
	}
	return 0
}

type newFile struct {
	path    string
	content []byte
}

// write writes the file; without replace, one that exists (a link too) is an error.
func (n newFile) write(replace bool) error {
	how := os.O_EXCL
	if replace {
		how = os.O_TRUNC
	}
	f, err := os.OpenFile(n.path, os.O_WRONLY|os.O_CREATE|how, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(n.content)
	return errors.Join(err, f.Close())
}

var notSlugRE = regexp.MustCompile(`[^a-z0-9]+`)

// slugOf makes a slug of any name: one that is too short or reserved gets "-app".
func slugOf(name string) string {
	s := strings.Trim(notSlugRE.ReplaceAllString(strings.ToLower(name), "-"), "-")
	s = strings.TrimRight(s[:min(len(s), 40)], "-")
	switch {
	case s == "":
		return "my-app"
	case !ids.ValidSlug(s):
		return s + "-app"
	}
	return s
}

// firstManifest is the manifest matura app init writes. What people choose is written so that YAML reads it as text.
func firstManifest(slug, name string, redirects []string, confidential bool, file string, schema bool) []byte {
	plain, _ := yaml.Marshal(slug) // quoted only where it would be read as something else, such as 2024
	uris := make([]string, len(redirects))
	for i, r := range redirects {
		uris[i] = quoted(r)
	}
	signedOut := ""
	if origins := startPages(redirects); len(origins) > 0 {
		signedOut = "\n  post_logout_redirect_uris: [" + strings.Join(origins, ", ") + "] # where sign-out may return to"
	}
	client := "a server-side app that can keep a secret: false"
	if confidential {
		client = "an app in the browser or on a phone, which cannot keep a secret: true"
	}
	var b bytes.Buffer
	if schema {
		b.WriteString("# yaml-language-server: $schema=./" + schemaFile + "\n")
	}
	fmt.Fprintf(&b, `# Matura app manifest. Register it with: matura app apply %s   (try --dry-run first)
slug: %sname: %s
auth:
  redirect_uris: [%s]%s
  public_client: %-5t       # %s
permissions:
  - name: note.read
  - name: note.write
roles:
  - name: admin
    permissions: ["*"]
  - name: editor
    permissions: [note.read, note.write]
  - name: reader
    permissions: [note.read]
default_role: reader         # offered for everyone when an organisation enables the app
owner_role: admin            # what an organisation's owners hold
`, file, plain, quoted(name), strings.Join(uris, ", "), signedOut, !confidential, client)
	return b.Bytes()
}

// startPages are the start pages of the web apps that sign-in returns to, quoted: each origin once, in order.
func startPages(redirects []string) []string {
	var pages []string
	for _, r := range redirects {
		u, err := url.Parse(r)
		if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
			continue // an app on a phone has no page of its own to return to
		}
		if page := quoted(u.Scheme + "://" + u.Host + "/"); !slices.Contains(pages, page) {
			pages = append(pages, page)
		}
	}
	return pages
}

// quoted is s in double quotes: a JSON string is one in YAML too.
func quoted(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}
