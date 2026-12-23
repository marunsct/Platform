// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/datamap"
)

// matura data isolation: the isolation check of ADR 0012 section 8. With --manifest and a database URL it reads an app's
// database with a check login (nothing is written) and prints the report. With --app it asks maturad for the latest
// result of each service, and with --run for a new check.

func dataIsolation(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	f := newDataFlags("isolation", stderr, true)
	app := f.fs.String("app", "", "the app's slug: ask maturad (MATURA_URL, MATURA_TOKEN) instead of reading a database")
	run := f.fs.Bool("run", false, "with --app: queue a new check")
	wait := f.fs.Bool("wait", false, "with --app --run: wait for the check to finish and print it")
	var sample []string
	f.fs.Func("tenant", "an organisation's id for the function check (repeatable; up to 10 are used)", func(s string) error {
		sample = append(sample, s)
		return nil
	})
	if err := f.fs.Parse(args); err != nil {
		return dataParseStatus(err)
	}
	if f.fs.NArg() > 0 {
		return dataFail(stderr, "isolation", 2, fmt.Errorf("unexpected argument %q", f.fs.Arg(0)))
	}
	if *app != "" {
		if *f.manifest != "" || len(sample) > 0 {
			return dataFail(stderr, "isolation", 2, errors.New("--app asks maturad, which has the manifest and chooses the "+
				"organisations: do not give --manifest or --tenant"))
		}
		return dataIsolationRemote(*app, *f.service, *run, *wait, *f.asJSON, stdout, stderr)
	}
	if *run || *wait {
		return dataFail(stderr, "isolation", 2, errors.New("--run and --wait need --app"))
	}
	var ids []uuid.UUID
	for _, s := range sample {
		id, err := uuid.Parse(s)
		if err != nil {
			return dataFail(stderr, "isolation", 2, errors.New("--tenant must be an organisation's id (a UUID)"))
		}
		ids = append(ids, id)
	}
	m, err := loadManifest(*f.manifest, stdin)
	if err != nil {
		return dataFail(stderr, "isolation", manifestStatus(err), err)
	}
	service, mp, err := pickMap(m, *f.service)
	if err != nil {
		return dataFail(stderr, "isolation", manifestStatus(err), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *f.timeout)
	defer cancel()
	conn, err := connectData(ctx, f)
	if err != nil {
		return dataFail(stderr, "isolation", 2, fmt.Errorf("cannot connect: %w", err))
	}
	defer conn.Close(context.WithoutCancel(ctx))
	plan, err := datamap.Compile(ctx, conn, mp, datamap.Login(*f.login))
	if err != nil {
		return dataFail(stderr, "isolation", 2, err)
	}
	plan.App, plan.Service = m.Slug, service
	rep, err := plan.Isolation(ctx, conn, ids, datamap.Options{Runner: "cli", StatementTimeout: *f.statement})
	if *f.asJSON {
		writeIndented(stdout, rep)
	} else {
		printIsolation(stdout, rep)
	}
	if err != nil || rep.Result != datamap.ResultPassed {
		return 1
	}
	return 0
}

// printIsolation prints an isolation report: the result, what each code found, and each finding.
func printIsolation(w io.Writer, r datamap.Report) {
	iso := r.Isolation
	fmt.Fprintf(w, "isolation check of %s, service %s, map %s\n", r.App, r.Service, r.Map.Hash)
	if iso == nil {
		fmt.Fprintf(w, "result: %s", r.Result)
		if r.Error != nil {
			fmt.Fprintf(w, " (%s)", r.Error.Code)
		}
		fmt.Fprintln(w)
		return
	}
	fmt.Fprintf(w, "the map says: %s; %d tables protected by the database, %d by the app's own code\n", iso.Protection,
		iso.RLSTables, iso.AppTables)
	if iso.RuntimeRole != "" {
		fmt.Fprintf(w, "the app's runtime role: %s\n", iso.RuntimeRole)
	}
	fmt.Fprintf(w, "organisations used for the function check: %d\n\n", iso.Sampled)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TABLE\tPROTECTION\tSECURITY\tPOLICIES\tFUNCTION CHECK")
	for _, t := range iso.Tables {
		sec := "off"
		switch {
		case t.Forced:
			sec = "forced"
		case t.RLS:
			sec = "on"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", t.Table, t.Protection, sec, t.Policies, t.Function)
	}
	_ = tw.Flush()
	fmt.Fprintln(w)
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RESULT\tCODE\tFINDINGS")
	for _, c := range iso.Checks {
		fmt.Fprintf(tw, "%s\t%s\t%d\n", c.Result, c.Code, c.Findings)
	}
	_ = tw.Flush()
	if len(iso.Findings) > 0 {
		fmt.Fprintln(w)
		tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "SEVERITY\tFINDING\tWHERE\tROWS\tDETAIL")
		for _, f := range iso.Findings {
			where := f.Table
			if f.Column != "" {
				where += "." + f.Column
			}
			rows := ""
			if f.Count > 0 {
				rows = fmt.Sprint(f.Count)
				if f.AtLeast {
					rows = ">=" + rows
				}
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", f.Severity, f.Code, where, rows, f.Detail)
		}
		_ = tw.Flush()
	}
	if len(iso.NotCounted) > 0 {
		fmt.Fprintf(w, "\nrow-level security hides the rows of %d tables from this login: null, unknown and orphaned "+
			"organisation ids were not counted there\n", len(iso.NotCounted))
	}
	fmt.Fprintf(w, "\nresult: %s\n", r.Result)
	switch r.Result {
	case datamap.ResultPassed:
		fmt.Fprintln(w, "what this shows: the database, as this login meets it, keeps the sampled organisations apart where "+
			"the map says it protects them. It does not show that the app sets the organisation on each request.")
	case datamap.ResultUnproven:
		fmt.Fprintln(w, "nothing wrong was found, and nothing could be shown: see the unproven findings and the tables "+
			"whose function check says not-shown (it needs two organisations that hold rows)")
	case datamap.ResultFindings:
		fmt.Fprintln(w, "the separation is missing or broken somewhere: see the findings marked fails")
	}
}

type isolationView struct {
	Service          string `json:"service"`
	HasLogin         bool   `json:"has_login"`
	Current          bool   `json:"current"`
	Fresh            bool   `json:"fresh"`
	DatabaseEnforced bool   `json:"database_enforced"`
	Latest           *struct {
		ID         string          `json:"id"`
		Result     *string         `json:"result"`
		FinishedAt *time.Time      `json:"finished_at"`
		Report     json.RawMessage `json:"report"`
	} `json:"latest"`
	Running *struct {
		ID    string `json:"id"`
		State string `json:"state"`
	} `json:"running"`
}

func dataIsolationRemote(app, service string, run, wait, asJSON bool, stdout, stderr io.Writer) int {
	r := newRemote("isolation", stderr)
	*r.app, *r.asJSON = app, asJSON
	if service == "" && run {
		service = "main"
	}
	*r.service = service
	ctx, cancel := context.WithTimeout(context.Background(), *r.timeout)
	defer cancel()
	if run {
		_, raw, err := r.call(ctx, http.MethodPost, r.appBase()+"/isolation-runs", nil)
		if err != nil {
			return r.fail(stderr, "isolation", err)
		}
		var queued struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &queued)
		if !wait {
			if asJSON {
				writeIndented(stdout, raw)
			} else {
				fmt.Fprintf(stdout, "queued isolation check %s; read the result with: matura data isolation --app %s\n",
					queued.ID, app)
			}
			return 0
		}
		return waitForIsolation(ctx, r, queued.ID, stdout, stderr)
	}
	_, raw, err := r.call(ctx, http.MethodGet, "/admin/v1/apps/"+url.PathEscape(app)+"/isolation", nil)
	if err != nil {
		return r.fail(stderr, "isolation", err)
	}
	if asJSON {
		writeIndented(stdout, raw)
	}
	var out struct {
		Declared bool            `json:"declared"`
		Services []isolationView `json:"services"`
	}
	_ = json.Unmarshal(raw, &out)
	status := 0
	shown := false
	for _, s := range out.Services {
		if service != "" && s.Service != service {
			continue
		}
		shown = true
		if s.Latest == nil || s.Latest.Result == nil || *s.Latest.Result != datamap.ResultPassed {
			status = 1
		}
		if asJSON {
			continue
		}
		printIsolationView(stdout, app, s)
	}
	if !out.Declared || !shown {
		return dataFail(stderr, "isolation", 1, fmt.Errorf("%s has no data map%s", app, map[bool]string{true: " for the service " + service,
			false: ""}[service != ""]))
	}
	return status
}

func printIsolationView(w io.Writer, app string, s isolationView) {
	switch {
	case !s.HasLogin:
		fmt.Fprintf(w, "%s, service %s: no check login is registered, so Matura does not check it\n", app, s.Service)
	case s.Latest == nil:
		fmt.Fprintf(w, "%s, service %s: not checked yet\n", app, s.Service)
	default:
		var rep datamap.Report
		if json.Unmarshal(s.Latest.Report, &rep) == nil && rep.Isolation != nil {
			printIsolation(w, rep)
		} else if s.Latest.Result != nil {
			fmt.Fprintf(w, "%s, service %s: %s\n", app, s.Service, *s.Latest.Result)
		}
		when := ""
		if s.Latest.FinishedAt != nil {
			when = s.Latest.FinishedAt.Format(time.RFC3339)
		}
		fmt.Fprintf(w, "checked %s; with the map as it is now: %s; at most 30 days old: %s; database-enforced: %s\n", when,
			yesNo(s.Current), yesNo(s.Fresh), yesNo(s.DatabaseEnforced))
	}
	if s.Running != nil {
		fmt.Fprintf(w, "a check is %s (run %s)\n", s.Running.State, s.Running.ID)
	}
}

func waitForIsolation(ctx context.Context, r *remote, id string, stdout, stderr io.Writer) int {
	for {
		_, raw, err := r.call(ctx, http.MethodGet, "/admin/v1/data-runs/"+url.PathEscape(id), nil)
		if err != nil {
			return r.fail(stderr, "isolation", err)
		}
		var run runView
		_ = json.Unmarshal(raw, &run)
		if run.State == "succeeded" || run.State == "failed" {
			if *r.asJSON {
				writeIndented(stdout, raw)
			} else {
				var rep datamap.Report
				if json.Unmarshal(run.Report, &rep) == nil && rep.Format == datamap.ReportFormat {
					printIsolation(stdout, rep)
				}
			}
			if run.Result == nil || *run.Result != datamap.ResultPassed {
				return 1
			}
			return 0
		}
		select {
		case <-ctx.Done():
			return dataFail(stderr, "isolation", 2, errors.New("the check has not finished: read it later with "+
				"matura data isolation --app"))
		case <-time.After(2 * time.Second):
		}
	}
}
