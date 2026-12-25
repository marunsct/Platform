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
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// matura app apply: register apps, or update them, from their manifests (RL-1), for scripts and pipelines. It sends
// each manifest to PUT /admin/v1/apps/{slug}, which does the checking; applying the same one again changes nothing.

const appCommands = `usage: matura app <command> [flags]

commands:
  init     write a first manifest, matura.yaml, and the schema an editor checks it by
  apply    register apps from their manifests, or update them (--dry-run: say what would change)
  schema   print the JSON Schema of a manifest

matura app <command> -h says more.
`

const appUsage = `usage: matura app apply [flags] FILE...

Registers each app from its manifest (YAML or JSON; "-" reads standard input), or updates the one already registered
under its slug, and says what changed. Applying the same manifest again changes nothing. Every file is read before the
first is applied.

It also creates and updates the app's client in Keycloak, when maturad has admin access to it. A client it did not
create is left as it is.

The secret of a confidential client and the signing secret of a webhook are shown once, by the apply that makes them. In
a terminal they are printed. Elsewhere, such as in a pipeline whose log others read, nothing is applied when a secret
would be made, unless --secrets-file says where to keep it (or --show-secrets that the output may hold it).

Exit status: 0 applied (or nothing to change), 1 Matura refused a manifest or its client, 2 anything else (usage, a
file that cannot be read, a secret with nowhere to go, Matura or Keycloak unreachable, not signed in as an operator).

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

func appCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, appCommands)
		return 2
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, appCommands)
		return 0
	case "apply":
		return appApply(args[1:], stdin, stdout, stderr)
	case "init":
		return appInit(args[1:], stdout, stderr)
	case "schema":
		return appSchema(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "matura app: unknown command %q\n\n%s", args[0], appCommands)
	return 2
}

func appApply(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura app apply", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := urlFlag(fs)
	dryRun := fs.Bool("dry-run", false, "say what would change and store nothing")
	asJSON := fs.Bool("json", false, "print maturad's answers as a JSON array, without the secrets")
	secretsFile := fs.String("secrets-file", "", "keep new secrets in this file, which only you can read: "+
		"{\"<slug>\": {\"client_secret\": ..., \"webhook_secret\": ...}}; other apps' secrets in it stay")
	showSecrets := fs.Bool("show-secrets", false, "print new secrets wherever the output goes, --json included")
	timeout := fs.Duration("timeout", 2*time.Minute, "how long to wait for maturad")
	fs.Usage = func() {
		fmt.Fprint(stderr, appUsage)
		fs.PrintDefaults()
	}
	// flags may come before, between and after the files
	var files []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return parseStatus(err)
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
	api, err := newAPIClient(*base)
	if err != nil {
		fmt.Fprintln(stderr, "matura app apply:", err)
		return 2
	}
	var kept secretsKept
	if *secretsFile != "" && !*dryRun {
		if kept, err = openSecrets(*secretsFile); err != nil {
			fmt.Fprintln(stderr, "matura app apply:", err)
			return 2
		}
	}
	printed := *showSecrets || !*asJSON && isTerminal(stdout)
	if !printed && *secretsFile == "" && !*dryRun {
		// asked before the first is applied: a secret is told once, and here it would go to a log or nowhere
		for _, m := range manifests {
			_, res, err := putManifest(ctx, api, m, true)
			if errors.Is(err, errNoDryRun) {
				fmt.Fprintf(stderr, "matura app apply: %s: %v\n", m.file, err)
				return 2
			}
			if err == nil && res.makesSecret() {
				fmt.Fprintf(stderr, "matura app apply: %s: a secret would be made and output is not a terminal (or is JSON): "+
					"run with --secrets-file FILE. Nothing was applied\n", m.file)
				return 2
			}
			// a manifest that is refused, or a maturad that does not answer, is reported by the apply itself
		}
	}
	answers := []json.RawMessage{}
	status := 0
	for _, m := range manifests {
		raw, res, err := putManifest(ctx, api, m, *dryRun)
		if err != nil {
			fmt.Fprintf(stderr, "matura app apply: %s: %v\n", m.file, err)
			if errors.As(err, new(refusal)) {
				status = 1
				continue
			}
			status = 2
			break
		}
		made := res.secrets()
		if *secretsFile != "" && made != (appSecrets{}) {
			if err := kept.add(m.slug, made); err != nil {
				fmt.Fprintf(stderr, "matura app apply: %s: the manifest is applied, and its new secrets could not be "+
					"written: %v. %s\n", m.file, err, newSecretHint)
				status = 2
			}
		} else if made != (appSecrets{}) && !printed { // the dry run did not say so
			fmt.Fprintf(stderr, "matura app apply: %s: a secret was made and is not printed here. %s\n", m.file, newSecretHint)
			status = 2
		}
		if !*showSecrets {
			raw = withoutSecrets(raw)
		}
		if !printed {
			res.hideSecrets(*secretsFile)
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

func putManifest(ctx context.Context, api *apiClient, m appManifest, dryRun bool) (json.RawMessage, applied, error) {
	var res applied
	path := "/admin/v1/apps/" + url.PathEscape(m.slug)
	if dryRun {
		path += "?dry_run=true"
	}
	_, raw, err := api.do(ctx, http.MethodPut, path, m.body)
	if err != nil {
		return nil, res, refused(err)
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, res, fmt.Errorf("reading the answer: %w", err)
	}
	if dryRun && !res.DryRun {
		return nil, res, errNoDryRun
	}
	return raw, res, nil
}

// errNoDryRun is a maturad from before dry runs.
var errNoDryRun = errors.New("maturad does not know dry runs and APPLIED the manifest: upgrade it")

// ---- the secrets an apply makes ----

// newSecretHint is what to do about a secret that was told once and is lost.
const newSecretHint = "Make new ones: a client's in Keycloak (the client, Credentials, Regenerate), a webhook's on " +
	"the app's page (Rotate secret)"

// appSecrets are the secrets one apply made.
type appSecrets struct {
	Client  string `json:"client_secret,omitempty"`
	Webhook string `json:"webhook_secret,omitempty"`
}

func (a applied) secrets() appSecrets {
	out := appSecrets{Client: a.Client.Secret}
	if a.Webhook != nil {
		out.Webhook = a.Webhook.Secret
	}
	return out
}

// makesSecret says whether the apply this dry run stands for would make a secret: a new webhook endpoint has one, and a
// client that is made, or becomes, confidential.
func (a applied) makesSecret() bool {
	if a.Webhook != nil && a.Webhook.State == "created" {
		return true
	}
	if a.Client.State != "created" && a.Client.State != "updated" {
		return false
	}
	return slices.ContainsFunc(a.Client.Changes, func(c change) bool {
		return c.Path == "public_client" && string(bytes.TrimSpace(c.After)) == "false"
	})
}

// hideSecrets replaces the secrets in what is printed by where they are, if they are anywhere.
func (a *applied) hideSecrets(file string) {
	where := "not printed"
	if file != "" {
		where = "in " + file
	}
	if a.Client.Secret != "" {
		a.Client.Secret = where
	}
	if a.Webhook != nil && a.Webhook.Secret != "" {
		a.Webhook.Secret = where
	}
}

// withoutSecrets takes the secrets out of maturad's answer.
func withoutSecrets(raw json.RawMessage) json.RawMessage {
	var answer map[string]json.RawMessage
	if json.Unmarshal(raw, &answer) != nil {
		return raw
	}
	found := false
	for _, part := range []string{"client", "webhook"} {
		var fields map[string]json.RawMessage
		if json.Unmarshal(answer[part], &fields) != nil || fields["secret"] == nil {
			continue
		}
		found = true
		delete(fields, "secret")
		answer[part], _ = json.Marshal(fields)
	}
	if !found {
		return raw
	}
	out, _ := json.Marshal(answer) // of valid JSON
	return out
}

// secretsKept is the file of --secrets-file.
type secretsKept struct {
	path string
	apps map[string]appSecrets
}

// openSecrets reads the file, if there is one, and shows that it can be written before anything is applied.
func openSecrets(path string) (secretsKept, error) {
	k := secretsKept{path: path, apps: map[string]appSecrets{}}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
		if err != nil {
			return k, fmt.Errorf("--secrets-file: %w", err)
		}
		return k, errors.Join(f.Close(), os.Remove(f.Name()))
	case err != nil:
		return k, fmt.Errorf("--secrets-file: %w", err)
	case !info.Mode().IsRegular():
		return k, fmt.Errorf("--secrets-file: %s is not a file", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return k, fmt.Errorf("--secrets-file: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(bytes.TrimSpace(raw)) > 0 && (dec.Decode(&k.apps) != nil || k.apps == nil) {
		return k, fmt.Errorf("--secrets-file: %s holds something else, and is left as it is", path)
	}
	return k, k.write()
}

// add keeps the new secrets of an app beside those it already has there.
func (k secretsKept) add(slug string, made appSecrets) error {
	have := k.apps[slug]
	if made.Client != "" {
		have.Client = made.Client
	}
	if made.Webhook != "" {
		have.Webhook = made.Webhook
	}
	k.apps[slug] = have
	return k.write()
}

func (k secretsKept) write() error {
	raw, err := json.MarshalIndent(k.apps, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(k.path, append(raw, '\n'))
}

// isTerminal says whether what is written to w is read by a person at a terminal, and not kept in a file or a log.
var isTerminal = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(info, null)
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
