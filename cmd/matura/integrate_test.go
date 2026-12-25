// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The files of docs/integrate are copied into other repositories and followed by coding agents, so what they say is
// checked here: their form, and that the command-line tools take every command in them. That the code in them signs
// people in is proved by docs/integrate/check.sh, which runs it.

var integrateStacks = []string{"fastapi", "nextjs", "express", "go"}

var integrateHeadings = []string{"What you get", "Before you start", "1. The manifest", "2. Environment",
	"3. Add these files", "4. Prove it", "5. Check a permission", "6. Next", "Mistakes to avoid"}

// goEnv is the environment before TestMain hides the home directory, with the build cache in it.
var goEnv = os.Environ()

func integrateFile(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "integrate", name+".md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

var fenceRE = regexp.MustCompile("(?ms)^```(\\w*)\n(.*?)^```$")

// blocks are the contents of the fenced blocks in language lang.
func blocks(text, lang string) (found []string) {
	for _, m := range fenceRE.FindAllStringSubmatch(text, -1) {
		if m[1] == lang {
			found = append(found, m[2])
		}
	}
	return found
}

func TestIntegrateFilesForm(t *testing.T) {
	prove := ""
	for _, stack := range integrateStacks {
		text := integrateFile(t, stack)
		if n := strings.Count(text, "\n"); n > 150 {
			t.Errorf("%s.md has %d lines; it is read whole by an agent: keep it to 150", stack, n)
		}
		var headings []string
		for _, line := range strings.Split(fenceRE.ReplaceAllString(text, ""), "\n") {
			if h, ok := strings.CutPrefix(line, "## "); ok {
				headings = append(headings, h)
			}
		}
		if !slices.Equal(headings, integrateHeadings) {
			t.Errorf("%s.md: headings %q, want %q", stack, headings, integrateHeadings)
		}
		if !strings.Contains(text, "`20 of 20 checks passed`") {
			t.Errorf("%s.md does not say what the proof ends with", stack)
		}
		for _, c := range toolCommands(text) {
			if c[0] == "matura-conformance" {
				if line := strings.Join(c, " "); prove == "" {
					prove = line
				} else if line != prove {
					t.Errorf("%s.md proves sign-in with %q, the others with %q", stack, line, prove)
				}
			}
		}
	}
}

// secretRE finds a secret setting with a value that is neither a command's output, a reference nor a placeholder.
var secretRE = regexp.MustCompile(`(?m)\bMATURA_\w*SECRET=["']?[^\s"'$<|]`)

func TestIntegrateFilesHoldNoSecret(t *testing.T) {
	for _, stack := range append(slices.Clone(integrateStacks), "README") {
		if found := secretRE.FindString(integrateFile(t, stack)); found != "" {
			t.Errorf("%s.md sets a secret: %q", stack, found)
		}
	}
}

// toolCommands are the matura and matura-conformance commands in the sh blocks of text, as words.
func toolCommands(text string) (found [][]string) {
	word := regexp.MustCompile(`"[^"]*"|'[^']*'|[^\s"']+`)
	for _, b := range blocks(text, "sh") {
		for _, line := range strings.Split(strings.ReplaceAll(b, "\\\n", " "), "\n") {
			words := word.FindAllString(strings.TrimSpace(line), -1)
			if len(words) == 0 || words[0] != "matura" && words[0] != "matura-conformance" {
				continue
			}
			if end := slices.IndexFunc(words, func(w string) bool { return strings.ContainsAny(w[:1], "#>|&;") || strings.HasPrefix(w, "2>") }); end > 0 {
				words = words[:end]
			}
			for i := range words {
				words[i] = strings.Trim(words[i], `"'`)
			}
			found = append(found, words)
		}
	}
	return found
}

var flagRE = regexp.MustCompile(`(?m)^  -(\S+)( \S+)?`)

// TestIntegrateCommands holds each command to the flags its own -h lists: nothing is run with them.
func TestIntegrateCommands(t *testing.T) {
	conformance := filepath.Join(t.TempDir(), "matura-conformance")
	build := exec.Command("go", "build", "-o", conformance, "../matura-conformance")
	build.Env = goEnv
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	help := func(tool string, sub []string) string {
		args := append(slices.Clone(sub), "-h")
		if tool == "matura-conformance" {
			out, _ := exec.Command(conformance, args...).CombinedOutput()
			return string(out)
		}
		var out bytes.Buffer
		if status := run(args, &out, &out); status != 0 {
			t.Errorf("matura %s: exit %d: %s", strings.Join(args, " "), status, out.String())
		}
		return out.String()
	}
	checked := 0
	for _, stack := range append(slices.Clone(integrateStacks), "README") {
		for _, words := range toolCommands(integrateFile(t, stack)) {
			checked++
			line := strings.Join(words, " ")
			sub := words[1:]
			if i := slices.IndexFunc(sub, func(w string) bool { return strings.HasPrefix(w, "-") || strings.Contains(w, ".") }); i >= 0 {
				sub = sub[:i]
			}
			takes := map[string]bool{} // flag: whether it takes a value
			for _, m := range flagRE.FindAllStringSubmatch(help(words[0], sub), -1) {
				takes[m[1]] = m[2] != ""
			}
			for rest := words[1+len(sub):]; len(rest) > 0; rest = rest[1:] {
				if !strings.HasPrefix(rest[0], "-") {
					continue // a file
				}
				value, known := takes[strings.TrimLeft(rest[0], "-")]
				if !known {
					t.Errorf("%s.md: %q: there is no flag %s", stack, line, rest[0])
				} else if value {
					if len(rest) == 1 {
						t.Errorf("%s.md: %q: %s needs a value", stack, line, rest[0])
						break
					}
					rest = rest[1:]
				}
			}
		}
	}
	if checked < 4*len(integrateStacks) {
		t.Errorf("%d commands found", checked)
	}
}

// TestIntegrateManifest runs the matura app init of each file and adds what the file says to add: Matura reads the result.
func TestIntegrateManifest(t *testing.T) {
	for _, stack := range integrateStacks {
		text := integrateFile(t, stack)
		var init []string
		for _, c := range toolCommands(text) {
			if len(c) > 2 && c[1] == "app" && c[2] == "init" {
				init = c[1:]
			}
		}
		t.Run(stack, func(t *testing.T) {
			t.Chdir(t.TempDir())
			var out bytes.Buffer
			if status := run(init, &out, &out); init == nil || status != 0 {
				t.Fatalf("%q: exit %d: %s", init, status, out.String())
			}
			raw, err := os.ReadFile("matura.yaml")
			if err != nil {
				t.Fatal(err)
			}
			manifest := map[string]any{}
			if err := yaml.Unmarshal(raw, &manifest); err != nil {
				t.Fatal(err)
			}
			auth := manifest["auth"].(map[string]any)
			added := map[string]any{}
			for _, b := range blocks(text, "yaml") {
				if err := yaml.Unmarshal([]byte(b), &added); err != nil {
					t.Fatal(err)
				}
			}
			for k, v := range added {
				if m, ok := v.(map[string]any); ok && k == "auth" {
					for name, value := range m {
						if have, ok := auth[name]; ok {
							t.Errorf("auth.%s is there already: %v", name, have)
						}
						auth[name] = value
					}
				} else if manifest[k] != nil {
					t.Errorf("%s is there already", k)
				} else {
					manifest[k] = v
				}
			}
			if raw, err = yaml.Marshal(manifest); err != nil {
				t.Fatal(err)
			}
			if _, err := loadManifest("-", bytes.NewReader(raw)); err != nil {
				t.Errorf("Matura refuses the manifest: %v\n%s", err, raw)
			}
			if auth["post_logout_redirect_uris"] == nil || manifest["launch"] == nil {
				t.Errorf("the file does not add post_logout_redirect_uris and launch: %v", added)
			}
		})
	}
}
