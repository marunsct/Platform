// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/marunsct/Platform/internal/readiness"
)

type setFlags map[string]string

func (s setFlags) String() string { return "" }

func (s setFlags) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || strings.TrimSpace(k) == "" {
		return errors.New("want key=value")
	}
	s[strings.TrimSpace(k)] = val
	return nil
}

func check(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := fs.String("url", envOr("MATURA_URL", "http://localhost:6001"), "maturad's address")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	asOSCAL := fs.Bool("oscal", false, "print the report as OSCAL assessment results (JSON)")
	minScore := fs.Float64("min-score", 0, "exit with status 1 when the score (percent) is below this")
	policies := fs.String("policies", "", "directory of policy templates to fill from the report (e.g. docs/templates)")
	out := fs.String("out", "policies", "where --policies writes the filled documents")
	sets := setFlags{}
	fs.Var(sets, "set", "a value for a policy placeholder the report cannot know, key=value (repeatable), e.g. organisation=\"Acme Ltd\"")
	timeout := fs.Duration("timeout", 2*time.Minute, "how long to wait for maturad")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *asJSON && *asOSCAL {
		fmt.Fprintln(stderr, "matura check: choose one of --json and --oscal")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	rep, err := fetchReport(ctx, *base, os.Getenv("MATURA_TOKEN"))
	if err != nil {
		fmt.Fprintln(stderr, "matura check:", err)
		return 2
	}

	switch {
	case *asJSON:
		writeIndented(stdout, rep)
	case *asOSCAL:
		writeIndented(stdout, readiness.OSCAL(rep))
	default:
		printTable(stdout, rep)
	}
	if *policies != "" {
		info := stdout
		if *asJSON || *asOSCAL {
			info = stderr
		}
		if err := fillPolicies(*policies, *out, rep, sets, info); err != nil {
			fmt.Fprintln(stderr, "matura check:", err)
			return 2
		}
	}
	if rep.Score < *minScore {
		fmt.Fprintf(stderr, "matura check: score %.1f%% is below --min-score %.1f%%\n", rep.Score, *minScore)
		return 1
	}
	return 0
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func fetchReport(ctx context.Context, base, token string) (readiness.Report, error) {
	var rep readiness.Report
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/admin/v1/readiness", nil)
	if err != nil {
		return rep, err
	}
	req.Header.Set("Accept", "application/json")
	authorize(req, token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return rep, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		var p struct {
			Detail string `json:"detail"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&p)
		hint := ""
		if res.StatusCode == http.StatusUnauthorized && token == "" {
			hint = " (set MATURA_TOKEN to an operator's access token)"
		}
		return rep, fmt.Errorf("GET /admin/v1/readiness: %s: %s%s", res.Status, p.Detail, hint)
	}
	if err := json.NewDecoder(res.Body).Decode(&rep); err != nil {
		return rep, fmt.Errorf("reading the report: %w", err)
	}
	return rep, nil
}

// authorize signs req as the operator: with MATURA_TOKEN, or on a development install as MATURA_DEV_USER.
func authorize(req *http.Request, token string) {
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else if u := os.Getenv("MATURA_DEV_USER"); u != "" {
		// development installs (MATURA_AUTH=dev) only
		req.Header.Set("X-Matura-Dev-User", u)
		req.Header.Set("X-Matura-Dev-Operator", "true")
	}
}

func writeIndented(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

var statusLabel = map[readiness.Status]string{readiness.Pass: "pass", readiness.Fail: "FAIL", readiness.NotApplicable: "n/a"}

// statusCell is a control's status in the table: the share for a choice only some organisations made, and in brackets
// for a control that does not count.
func statusCell(c readiness.Result) string {
	cell := statusLabel[c.Status]
	if c.Status == readiness.ByChoice && c.Passing != nil && c.Total != nil {
		cell = fmt.Sprintf("%d/%d", *c.Passing, *c.Total)
	}
	if c.Kind == readiness.Informational {
		return "(" + cell + ")"
	}
	return cell
}

func printTable(w io.Writer, rep readiness.Report) {
	fmt.Fprintf(w, "%s readiness: %.1f%%\n%d pass, %d fail, %d left to each organisation and counted by share, "+
		"%d not applicable, %d for information and not counted (in brackets)\n\n", rep.Product, rep.Score, rep.Passed,
		rep.Failed, rep.ByChoice, rep.NotApplicable, rep.Informational)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STATUS\tCONTROL\tEVIDENCE")
	for _, c := range rep.Controls {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", statusCell(c), c.ID, c.Evidence)
	}
	_ = tw.Flush()
	informational := func(c readiness.Result) bool { return c.Kind == readiness.Informational }
	printGaps(w, "Gaps:", rep, func(c readiness.Result) bool { return c.Status == readiness.Fail && !informational(c) })
	printGaps(w, "Left to each organisation, and not chosen by all:", rep,
		func(c readiness.Result) bool { return c.Status == readiness.ByChoice })
	printGaps(w, "Worth a look (not counted):", rep,
		func(c readiness.Result) bool { return c.Status == readiness.Fail && informational(c) })
	if rep.AccessChangesPending > 0 {
		fmt.Fprintf(w, "\nAccess only through roles: %d %s not had the one-time change yet. maturad's role "+
			"collections worker runs it within seconds of an upgrade; if this stays, check that maturad is running and "+
			"its log (\"access only through roles\"). Until then their admins hold every app's owner role implicitly.\n",
			rep.AccessChangesPending, map[bool]string{true: "organisation has", false: "organisations have"}[rep.AccessChangesPending == 1])
	}
	fmt.Fprintf(w, "\n%s\n", readiness.Notice)
}

// printGaps lists the controls that want names, with what to do about each, under a heading; nothing when none does.
func printGaps(w io.Writer, heading string, rep readiness.Report, want func(readiness.Result) bool) {
	n := 0
	for _, c := range rep.Controls {
		if !want(c) {
			continue
		}
		if n == 0 {
			fmt.Fprintln(w, "\n"+heading)
		}
		n++
		fmt.Fprintf(w, "\n%d. %s (%s)\n   %s\n   fix:  %s\n   docs: %s\n", n, c.Title, c.ID, c.Evidence, c.Fix, c.Docs)
		if len(c.Refs) > 0 {
			var r []string
			for _, ref := range c.Refs {
				r = append(r, ref.Framework+" "+ref.ID)
			}
			fmt.Fprintf(w, "   maps to: %s\n", strings.Join(r, "; "))
		}
	}
}
