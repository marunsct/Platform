// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/datamap"
)

// matura data rls prints the row-level security statements of a map, for the app's own migration (ADR 0012 §8,
// decision D9: Matura prints, it never installs). With --check it runs the isolation check instead: the lint that
// reports tables without forced row-level security and a login that bypasses it.
//
// matura data export writes one organisation's rows of the mapped tables to a folder (ADR 0012 §4.9, package W10).

func dataRLS(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if rest := slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--check" || a == "-check" }); len(rest) != len(args) {
		return dataIsolation(rest, stdin, stdout, stderr)
	}
	f := newDataFlags("rls", stderr, false)
	f.fs.Bool("check", false, "check a database instead (the same as 'matura data isolation': a check login, read only)")
	if err := f.fs.Parse(args); err != nil {
		return dataParseStatus(err)
	}
	if f.fs.NArg() > 0 {
		return dataFail(stderr, "rls", 2, fmt.Errorf("unexpected argument %q", f.fs.Arg(0)))
	}
	m, err := loadManifest(*f.manifest, stdin)
	if err != nil {
		return dataFail(stderr, "rls", manifestStatus(err), err)
	}
	_, mp, err := pickMap(m, *f.service)
	if err != nil {
		return dataFail(stderr, "rls", manifestStatus(err), err)
	}
	out, err := datamap.RLS(mp)
	if err != nil {
		status := 2
		if errors.As(err, new(*datamap.InvalidError)) {
			status = 1
		}
		return dataFail(stderr, "rls", status, err)
	}
	fmt.Fprint(stdout, out)
	return 0
}

func dataExport(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	f := newDataFlags("export", stderr, true)
	*f.login = "export"
	tenantArg := f.fs.String("tenant", "", "the organisation's id")
	out := f.fs.String("out", "", "the folder to write the files to (made if missing; it must be empty)")
	maxBytes := f.fs.Int64("max-bytes", datamap.DefaultExportMaxBytes, "the most the files may hold together")
	even := f.fs.Bool("even-if-linked", false, "export the tables although the map links to the app's own export")
	var sample []uuid.UUID
	f.fs.Func("sample-org", "another organisation of the app that has rows, to show that the login reads a table where "+
		"--tenant has none (repeatable); an export in which nothing is shown exits with 3", func(s string) error {
		id, err := uuid.Parse(s)
		if err != nil {
			return errors.New("it must be an organisation's id (a UUID)")
		}
		sample = append(sample, id)
		return nil
	})
	if err := f.fs.Parse(args); err != nil {
		return dataParseStatus(err)
	}
	if f.fs.NArg() > 0 {
		return dataFail(stderr, "export", 2, fmt.Errorf("unexpected argument %q", f.fs.Arg(0)))
	}
	tenant, err := uuid.Parse(*tenantArg)
	if err != nil {
		return dataFail(stderr, "export", 2, errors.New("--tenant must be an organisation's id (a UUID)"))
	}
	m, err := loadManifest(*f.manifest, stdin)
	if err != nil {
		return dataFail(stderr, "export", manifestStatus(err), err)
	}
	service, mp, err := pickMap(m, *f.service)
	if err != nil {
		return dataFail(stderr, "export", manifestStatus(err), err)
	}
	if link := mp.ExportLink(); link != "" && !*even {
		fmt.Fprintf(stdout, "%s deletes its own data and has an export of its own: %s\n(--even-if-linked exports the "+
			"mapped tables here as well)\n", m.Slug, link)
		return 0
	}
	if *out == "" {
		return dataFail(stderr, "export", 2, errors.New("--out is required"))
	}
	if entries, err := os.ReadDir(*out); err == nil && len(entries) > 0 {
		return dataFail(stderr, "export", 2, fmt.Errorf("%s is not empty: nothing was written", *out))
	}
	if err := os.MkdirAll(*out, 0o700); err != nil {
		return dataFail(stderr, "export", 2, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *f.timeout)
	defer cancel()
	ctx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	conn, err := connectData(ctx, f)
	if err != nil {
		return dataFail(stderr, "export", 2, fmt.Errorf("cannot connect: %w", err))
	}
	defer conn.Close(context.WithoutCancel(ctx))
	plan, err := datamap.Compile(ctx, conn, mp, datamap.Login(*f.login))
	if err != nil {
		return dataFail(stderr, "export", 2, err)
	}
	plan.App, plan.Service = m.Slug, service
	if !plan.CanCount() {
		printFindings(stderr, plan.Findings)
		return dataFail(stderr, "export", 1, errors.New("the map does not compile against this database"))
	}
	var written []string
	sink := func(name string) (io.WriteCloser, error) {
		file, err := os.OpenFile(filepath.Join(*out, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			written = append(written, file.Name())
		}
		return file, err
	}
	man, err := plan.Export(ctx, conn, tenant, datamap.ExportOptions{
		Options: datamap.Options{Runner: "cli", StatementTimeout: *f.statement, Sample: sample}, MaxBytes: *maxBytes, Even: *even}, sink)
	if err != nil {
		// a half export looks like a whole one: take it away
		for _, name := range written {
			_ = os.Remove(name)
		}
		var big *datamap.ExportTooLargeError
		var login *datamap.ExportLoginError
		var unproven *datamap.ExportUnprovenError
		switch {
		case errors.As(err, &unproven):
			fmt.Fprintf(stderr, "NOT PROVEN: %s\nno row was seen there, of this organisation or of a --sample-org: "+
				"nothing was kept; test the export login, or name an organisation that has rows with --sample-org\n",
				strings.Join(unproven.Tables, ", "))
			return 3
		case errors.As(err, &big):
			return dataFail(stderr, "export", 1, fmt.Errorf("%v: nothing was kept; raise --max-bytes or export by hand", err))
		case errors.As(err, &login):
			return dataFail(stderr, "export", 1, err)
		}
		return dataFail(stderr, "export", 2, err)
	}
	// the manifest is a file on this computer: only maturad knows which map an operator approved
	fmt.Fprintf(stderr, "this command does not know which map an operator approved: before you hand the files on, compare "+
		"%s with the approved hash (the app's page in the operator area)\n", man.MapHash)
	if *f.asJSON {
		writeIndented(stdout, man)
		return 0
	}
	printExport(stdout, man, *out)
	return 0
}

func printExport(w io.Writer, man datamap.ExportManifest, dir string) {
	fmt.Fprintf(w, "export of organisation %s, map %s, to %s\n\n", man.TenantID, man.MapHash, dir)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TABLE\tFILE\tROWS\tBYTES\tLEFT OUT")
	for _, t := range man.Tables {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%v\n", t.Table, t.File, t.Rows, t.Bytes, t.LeftOut)
	}
	_ = tw.Flush()
	for _, s := range man.Skipped {
		fmt.Fprintf(w, "not exported: %s (%s)\n", s.Table, s.Reason)
	}
	if len(man.UnprovenTables) > 0 {
		fmt.Fprintf(w, "NOT PROVEN: %s (no row was seen there; name an organisation that has some with --sample-org)\n",
			strings.Join(man.UnprovenTables, ", "))
	}
	if man.Empty {
		fmt.Fprintln(w, "empty: the organisation has no row in these tables")
	}
	fmt.Fprintf(w, "\n%d rows in %d files; %s holds each file's SHA-256\n", man.Totals.Rows, man.Totals.Tables,
		datamap.ExportManifestFile)
}
