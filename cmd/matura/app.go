// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// matura app apply: register apps, or update them, from their manifests (RL-1), for scripts and pipelines. It sends
// each manifest to PUT /admin/v1/apps/{slug}, which does the checking; applying the same one again changes nothing.

const appUsage = `usage: matura app apply [flags] FILE...

Registers each app from its manifest (YAML or JSON; "-" reads standard input), or updates the one already registered
under its slug, and says what changed. Applying the same manifest again changes nothing. Every file is read before the
first is applied.

It also creates and updates the app's client in Keycloak, when maturad has admin access to it. A client it did not
create is left as it is. The secret of a confidential client is printed once, by the apply that makes it: keep it.

Exit status: 0 applied (or nothing to change), 1 Matura refused a manifest or its client, 2 anything else (usage, a
file that cannot be read, Matura or Keycloak unreachable, not signed in as an operator).

flags:
`

type appManifest struct {
	file, slug string
	body       []byte // JSON
}

// readManifest reads one manifest, YAML or JSON, as the JSON to send.
func readManifest(file string, stdin io.Reader) (appManifest, error) {
	m := appManifest{file: file}
	var raw []byte
	var err error
	if file == "-" {
		m.file = "standard input"
		raw, err = io.ReadAll(io.LimitReader(stdin, maxManifest+1))
	} else {
		raw, err = os.ReadFile(file)
	}
	if err != nil {
		return m, err
	}
	if len(raw) > maxManifest {
		return m, fmt.Errorf("%s: larger than a manifest may be (1 MB)", m.file)
	}
	raw = bytes.TrimPrefix(raw, []byte("\ufeff"))
	var v any
	if json.Valid(raw) {
		m.body = raw // as written: numbers keep their digits
		if err := json.Unmarshal(raw, &v); err != nil {
			return m, fmt.Errorf("%s: %w", m.file, err)
		}
	} else {
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		if err := dec.Decode(&v); err != nil {
			if errors.Is(err, io.EOF) {
				return m, fmt.Errorf("%s: the file is empty", m.file)
			}
			return m, fmt.Errorf("%s: %w", m.file, err)
		}
		if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
			return m, fmt.Errorf("%s: holds more than one YAML document; give each app a file of its own", m.file)
		}
		if m.body, err = json.Marshal(v); err != nil {
			return m, fmt.Errorf("%s: not a manifest: %w", m.file, err)
		}
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return m, fmt.Errorf("%s: a manifest is an object", m.file)
	}
	if m.slug, _ = obj["slug"].(string); m.slug == "" || m.slug == "." || m.slug == ".." {
		return m, fmt.Errorf("%s: the manifest has no slug, the app's address name", m.file)
	}
	return m, nil
}

const maxManifest = 1 << 20

// applied is what PUT /admin/v1/apps/{slug} answers.
type applied struct {
	Changed bool     `json:"changed"`
	Created bool     `json:"created"`
	DryRun  bool     `json:"dry_run"`
	Changes []change `json:"changes"`
	// Warnings are what the manifest's author should know and maturad does not refuse; older ones send none.
	Warnings []string `json:"warnings"`
	Roles    []struct {
		Name        string   `json:"name"`
		Action      string   `json:"action"`
		Permissions []string `json:"permissions"`
	} `json:"roles"`
	// Client is what happened to the app's Keycloak client; maturad before it kept clients sends none.
	Client struct {
		ClientID string   `json:"client_id"`
		State    string   `json:"state"`
		Detail   string   `json:"detail"`
		Changes  []change `json:"changes"`
		Secret   string   `json:"secret"`
	} `json:"client"`
	// Webhook is what happened to the app's webhook endpoint (events.webhook_url); absent when the manifest names none.
	Webhook *struct {
		ID          string `json:"id"`
		State       string `json:"state"`
		URL         string `json:"url"`
		PreviousURL string `json:"previous_url"`
		Detail      string `json:"detail"`
		Secret      string `json:"secret"`
	} `json:"webhook"`
}

type change struct {
	Path   string          `json:"path"`
	Action string          `json:"action"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
	Effect string          `json:"effect"` // "deletion": a data map's change (ADR 0012)
}

// refusal is maturad saying no to a manifest, as opposed to not being able to ask.
type refusal struct{ msg string }

func (r refusal) Error() string { return r.msg }

func appCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura app apply", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := fs.String("url", envOr("MATURA_URL", "http://localhost:6001"), "maturad's address")
	dryRun := fs.Bool("dry-run", false, "say what would change and store nothing")
	asJSON := fs.Bool("json", false, "print maturad's answers as a JSON array")
	timeout := fs.Duration("timeout", 2*time.Minute, "how long to wait for maturad")
	fs.Usage = func() {
		fmt.Fprint(stderr, appUsage)
		fs.PrintDefaults()
	}
	if len(args) == 0 || args[0] != "apply" {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
			fs.Usage()
			return 0
		}
		fs.Usage()
		return 2
	}
	// flags may come before, between and after the files
	var files []string
	for rest := args[1:]; ; {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		files = append(files, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if len(files) == 0 {
		fs.Usage()
		return 2
	}
	manifests := make([]appManifest, 0, len(files))
	seen := map[string]string{}
	for _, f := range files {
		m, err := readManifest(f, stdin)
		if err != nil {
			fmt.Fprintln(stderr, "matura app apply:", err)
			return 2
		}
		if other, ok := seen[m.slug]; ok {
			fmt.Fprintf(stderr, "matura app apply: %s and %s both describe the app %q\n", other, m.file, m.slug)
			return 2
		}
		seen[m.slug] = m.file
		manifests = append(manifests, m)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	token := os.Getenv("MATURA_TOKEN")
	answers := []json.RawMessage{}
	status := 0
	for _, m := range manifests {
		raw, res, err := putManifest(ctx, *base, token, m, *dryRun)
		if err != nil {
			fmt.Fprintf(stderr, "matura app apply: %s: %v\n", m.file, err)
			if errors.As(err, new(refusal)) {
				status = 1
				continue
			}
			status = 2
			break
		}
		answers = append(answers, raw)
		if !*asJSON {
			printApplied(stdout, m.slug, res)
		}
		if res.Webhook != nil && res.Webhook.State == "failed" {
			fmt.Fprintf(stderr, "matura app apply: %s: the manifest is stored, the webhook endpoint is not in step: %s\n",
				m.file, res.Webhook.Detail)
			status = 2
		}
		switch res.Client.State {
		case "refused":
			fmt.Fprintf(stderr, "matura app apply: %s: no client: %s\n", m.file, res.Client.Detail)
			status = max(status, 1)
		case "failed":
			fmt.Fprintf(stderr, "matura app apply: %s: the manifest is stored, the client is not in step: %s\n",
				m.file, res.Client.Detail)
			status = 2
		}
	}
	if *asJSON {
		writeIndented(stdout, answers)
	}
	return status
}

func putManifest(ctx context.Context, base, token string, m appManifest, dryRun bool) (json.RawMessage, applied, error) {
	var res applied
	target := strings.TrimRight(base, "/") + "/admin/v1/apps/" + url.PathEscape(m.slug)
	if dryRun {
		target += "?dry_run=true"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(m.body))
	if err != nil {
		return nil, res, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	authorize(req, token)
	// a redirect would turn the PUT into something else, or carry the token elsewhere: it is reported instead
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := client.Do(req)
	if err != nil {
		return nil, res, err
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		return nil, res, err
	}
	if r.StatusCode != http.StatusOK {
		var p struct {
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(raw, &p)
		msg := fmt.Sprintf("maturad answered %s: %s", r.Status, p.Detail)
		switch r.StatusCode {
		case http.StatusBadRequest, http.StatusConflict, http.StatusUnprocessableEntity:
			return nil, res, refusal{msg}
		case http.StatusUnauthorized:
			if token == "" {
				msg += " (set MATURA_TOKEN to an operator's access token)"
			}
		}
		return nil, res, errors.New(msg)
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, res, fmt.Errorf("reading the answer: %w", err)
	}
	if dryRun && !res.DryRun {
		return nil, res, errors.New("maturad does not know dry runs and APPLIED the manifest: upgrade it")
	}
	return raw, res, nil
}

func printApplied(w io.Writer, slug string, res applied) {
	var what string
	switch {
	case !res.Changed:
		what = "no changes"
	case res.Created && res.DryRun:
		what = "would be registered"
	case res.Created:
		what = "registered"
	case res.DryRun:
		what = "would be updated"
	default:
		what = "updated"
	}
	fmt.Fprintf(w, "%s: %s\n", slug, what)
	printChanges(w, "  ", res.Changes)
	for _, r := range res.Roles {
		note := strings.Join(r.Permissions, ", ")
		if r.Action == "kept" {
			note = "edited in Matura, so the manifest leaves it as it is"
		}
		fmt.Fprintf(w, "  role %s %s: %s\n", r.Name, r.Action, note)
	}
	printClient(w, res)
	printWebhook(w, res)
	for _, x := range res.Warnings {
		fmt.Fprintf(w, "  warning: %s\n", x)
	}
}

// printWebhook says what happened to the app's webhook endpoint; nothing when it already was as the manifest asks.
func printWebhook(w io.Writer, res applied) {
	h := res.Webhook
	if h == nil || h.State == "unchanged" {
		return
	}
	what := h.State
	if res.DryRun && (h.State == "created" || h.State == "updated") {
		what = "would be " + h.State
	}
	fmt.Fprintf(w, "  webhook %s %s\n", h.URL, what)
	if h.PreviousURL != "" {
		fmt.Fprintf(w, "    it was %s\n", h.PreviousURL)
	}
	if h.Detail != "" {
		fmt.Fprintf(w, "    %s\n", h.Detail)
	}
	if h.Secret != "" {
		fmt.Fprintf(w, "  webhook signing secret (shown once, store it now): %s\n", h.Secret)
	}
}

func printChanges(w io.Writer, indent string, changes []change) {
	for _, c := range changes {
		switch c.Action {
		case "added":
			fmt.Fprintf(w, "%sadded    %s: %s\n", indent, c.Path, c.After)
		case "removed":
			fmt.Fprintf(w, "%sremoved  %s: %s\n", indent, c.Path, c.Before)
		default:
			fmt.Fprintf(w, "%s%-8s %s: %s -> %s\n", indent, c.Action, c.Path, c.Before, c.After)
		}
		switch c.Effect {
		case "deletion":
			fmt.Fprintf(w, "%s         this changes what Matura deletes or checks for the app's organisations\n", indent)
		case "integration":
			fmt.Fprintf(w, "%s         this changes what Matura tells people about how the app is protected\n", indent)
		case "webhook":
			fmt.Fprintf(w, "%s         applying makes or changes the app's webhook endpoint; leaving it out deletes nothing\n", indent)
		}
	}
}

// printClient says what happened to the app's client; nothing when it already was as the manifest asks.
func printClient(w io.Writer, res applied) {
	c := res.Client
	var what string
	switch c.State {
	case "", "unchanged":
		return
	case "created", "updated":
		what = c.State
		if res.DryRun {
			what = "would be " + c.State
		}
	case "unmanaged":
		what = "left as it is"
	case "not-configured":
		what = "not managed by this installation"
	default:
		what = c.State
	}
	if c.Detail != "" {
		what += ": " + c.Detail
	}
	fmt.Fprintf(w, "  client %s %s\n", c.ClientID, what)
	printChanges(w, "    ", c.Changes)
	if c.Secret != "" {
		fmt.Fprintf(w, "  client secret (shown once, store it now): %s\n", c.Secret)
	}
}
