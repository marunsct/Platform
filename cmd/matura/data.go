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
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/store"
)

// matura data: the app data map of ADR 0012 (docs/guide/data-map.md). lint and grants need nothing but the manifest;
// plan, count, check and delete --dry-run read the app's database with a login the caller gives, and change nothing.
// delete --confirm-org deletes an organisation's rows by the map (package W5).

const dataUsage = `usage: matura data <command> --manifest FILE [flags]

commands:
  lint     check the manifest and its data block offline; print each map's hash
  plan     compile a map against the database: order, findings, coverage (exit 1 when it cannot count)
  count    count an organisation's rows, table by table (--tenant ID)
  check    count, and say whether the organisation's data is gone (--tenant ID; exit 0 only for verified)
  isolation  check that the app's database keeps organisations apart (read only; --app asks maturad for the result)
  grants   print the statements that make a least-privilege login (--purpose check|delete|export --role NAME)
  rls      print the row-level security statements of the map, for the app's own migration (--check: lint a database)
  export   write one organisation's rows of the mapped tables to a folder, a file per table (--tenant ID --out DIR)
           (exit 3 when it could not show that the login reads the organisation's rows; nothing is kept)
  delete   delete an organisation's rows by the map (--tenant ID --confirm-org ID, the same id again), or
           --dry-run: the counts, in the order the deletion takes, and nothing written

commands that ask maturad (MATURA_URL, MATURA_TOKEN):
  login    register, test or remove the login Matura counts with (matura data login set|test|remove)
  approve  approve an app's data map by its hash: a person's decision, never a token's
  run      queue a plan or a check of one organisation's rows (--app, --tenant, --kind plan|check, --wait)
  runs     list the runs of a binding (--app, --tenant), or every held deletion (--held)
  report   print one run and its report (--run ID)

command that runs beside the app (delete.by: agent):
  agent    follow the app's change feed and delete a retiring organisation's folders and rows by the approved map,
           then confirm with Matura (MATURA_URL, MATURA_APP, MATURA_CLIENT_SECRET; --root NAME=PATH; --dry-run, --once)

The database address is never an argument (arguments show in process lists): give the name of an environment
variable that holds it (--database-url-env, default DATABASE_URL) or a file (--database-url-file). Use the check
login of 'matura data grants --purpose check'; 'delete' uses the delete login of 'grants --purpose delete'. Only
'delete --confirm-org' writes to the database.

Exit status: 0 done (check: verified; delete: deleted), 1 the map, the plan, the verdict or maturad says no, 2
anything else.

Run 'matura data <command> -h' for its flags.
`

// dataFlags are the flags every data command shares.
type dataFlags struct {
	fs        *flag.FlagSet
	manifest  *string
	service   *string
	asJSON    *bool
	urlEnv    *string
	urlFile   *string
	login     *string
	timeout   *time.Duration
	statement *time.Duration
}

func newDataFlags(cmd string, stderr io.Writer, db bool) *dataFlags {
	login, timeout := "check", 5*time.Minute
	if cmd == "delete" {
		login, timeout = "delete", 6*time.Hour
	}
	fs := flag.NewFlagSet("matura data "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	f := &dataFlags{fs: fs,
		manifest: fs.String("manifest", "", "the app's manifest, YAML or JSON (\"-\" reads standard input)"),
		service:  fs.String("service", "", "the service whose map to use (default: main, or the only one)"),
		asJSON:   fs.Bool("json", false, "print JSON (the report of ADR 0012 §6.1 for count and check)"),
	}
	if db {
		f.urlEnv = fs.String("database-url-env", "DATABASE_URL", "the environment variable that holds the database URL")
		f.urlFile = fs.String("database-url-file", "", "a file that holds the database URL (instead of the variable)")
		f.login = fs.String("login", login, "what the login is for: check, delete or owner")
		f.timeout = fs.Duration("timeout", timeout, "how long the whole command may take")
		f.statement = fs.Duration("statement-timeout", datamap.DefaultStatementTimeout, "how long one count may take")
	}
	return f
}

func dataCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, dataUsage)
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, dataUsage)
		return 0
	case "lint":
		return dataLint(args[1:], stdin, stdout, stderr)
	case "plan", "count", "check", "delete":
		return dataRun(args[0], args[1:], stdin, stdout, stderr)
	case "isolation":
		return dataIsolation(args[1:], stdin, stdout, stderr)
	case "rls":
		return dataRLS(args[1:], stdin, stdout, stderr)
	case "export":
		return dataExport(args[1:], stdin, stdout, stderr)
	case "grants":
		return dataGrants(args[1:], stdin, stdout, stderr)
	case "agent":
		return dataAgent(args[1:], stdin, stdout, stderr)
	case "login", "approve", "run", "runs", "report":
		return dataRemoteCmd(args[0], args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "matura data: unknown command %q\n\n%s", args[0], dataUsage)
	return 2
}

// dataFail prints an error of a data command and returns its exit status.
func dataFail(stderr io.Writer, cmd string, status int, err error) int {
	fmt.Fprintf(stderr, "matura data %s: %v\n", cmd, err)
	return status
}

// errManifest is a manifest Matura would refuse: exit status 1.
type errManifest struct{ error }

// loadManifest reads and normalises a manifest as maturad does when it is applied (strict JSON, then Normalize).
func loadManifest(file string, stdin io.Reader) (store.Manifest, error) {
	var m store.Manifest
	if file == "" {
		return m, errors.New("--manifest is required")
	}
	am, err := readManifest(file, stdin)
	if err != nil {
		return m, err
	}
	dec := json.NewDecoder(bytes.NewReader(am.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, errManifest{fmt.Errorf("%s: %w", am.file, err)}
	}
	if err := m.Normalize(); err != nil {
		return m, errManifest{fmt.Errorf("%s: %w", am.file, err)}
	}
	return m, nil
}

// pickMap is the map of the service asked for, or of main, or of the only service.
func pickMap(m store.Manifest, service string) (string, datamap.Map, error) {
	if m.Data == nil {
		return "", datamap.Map{}, errManifest{errors.New("the manifest has no data block (ADR 0012): nothing to " +
			"compile")}
	}
	names := slices.Sorted(maps.Keys(m.Data.Services))
	if service == "" {
		service = store.MainService
		if _, ok := m.Data.Services[service]; !ok && len(names) == 1 {
			service = names[0]
		}
	}
	mp, ok := m.Data.Services[service]
	if !ok {
		return "", datamap.Map{}, fmt.Errorf("the data block has no service %q (it has %s)", service,
			strings.Join(names, ", "))
	}
	return service, *mp, nil
}

func dataLint(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	f := newDataFlags("lint", stderr, false)
	if err := f.fs.Parse(args); err != nil {
		return dataParseStatus(err)
	}
	m, err := loadManifest(*f.manifest, stdin)
	if err != nil {
		return dataFail(stderr, "lint", manifestStatus(err), err)
	}
	if *f.asJSON {
		writeIndented(stdout, struct {
			Slug   string            `json:"slug"`
			Data   *datamap.Data     `json:"data"`
			Hashes map[string]string `json:"hashes"`
		}{m.Slug, m.Data, m.Data.Hashes()})
		return 0
	}
	if m.Data == nil {
		fmt.Fprintf(stdout, "%s: the manifest is valid and has no data block: Matura can neither delete nor check "+
			"the app's data\n", m.Slug)
		return 0
	}
	fmt.Fprintf(stdout, "%s: the manifest and its data block are valid\n", m.Slug)
	hashes := m.Data.Hashes()
	for _, name := range slices.Sorted(maps.Keys(hashes)) {
		mp := m.Data.Services[name]
		fmt.Fprintf(stdout, "  %s  %s  %d tables, %d shared, deleted by %s\n", name, hashes[name], len(mp.Tables),
			len(mp.Shared), mp.Delete.By)
	}
	return 0
}

func manifestStatus(err error) int {
	if errors.As(err, new(errManifest)) {
		return 1
	}
	return 2
}

func dataParseStatus(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

// connectData opens the connection the engine uses: the URL from an environment variable or a file, and the
// extended protocol whatever the URL asks for.
func connectData(ctx context.Context, f *dataFlags) (*pgx.Conn, error) {
	var raw string
	if *f.urlFile != "" {
		b, err := os.ReadFile(*f.urlFile)
		if err != nil {
			return nil, err
		}
		raw = strings.TrimSpace(string(b))
	} else {
		raw = os.Getenv(*f.urlEnv)
	}
	if raw == "" {
		return nil, fmt.Errorf("no database URL: set %s or give --database-url-file", *f.urlEnv)
	}
	cfg, err := pgx.ParseConfig(raw)
	if err != nil {
		return nil, errors.New("the database URL cannot be read") // the parser's message may quote the password
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	cfg.RuntimeParams["application_name"] = "matura data"
	return pgx.ConnectConfig(ctx, cfg)
}

func dataRun(cmd string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	f := newDataFlags(cmd, stderr, true)
	tenantArg := ""
	var proveWith []string
	proven := new(bool)
	dryRun := new(bool)
	if cmd != "plan" {
		f.fs.StringVar(&tenantArg, "tenant", "", "the organisation's id")
	}
	if cmd == "check" || cmd == "delete" {
		f.fs.Func("prove-with", "the id of another live organisation: a row of it the login sees in a table shows "+
			"that the login sees that table's rows (repeatable)", func(s string) error {
			proveWith = append(proveWith, s)
			return nil
		})
		proven = f.fs.Bool("proven", false, "your own word that the login sees the rows of every mapped table "+
			"(maturad never assumes it)")
	}
	var confirmOrg, progressFile string
	var batch int
	var pause, budget time.Duration
	if cmd == "delete" {
		dryRun = f.fs.Bool("dry-run", false, "count, in the order a deletion would take, and delete nothing")
		f.fs.StringVar(&confirmOrg, "confirm-org", "", "the organisation's id again: your statement that it is being "+
			"deleted (required to delete)")
		f.fs.IntVar(&batch, "batch", 0, "rows per transaction, 1 to 10000 (default: the map's delete.batch)")
		f.fs.DurationVar(&pause, "pause", datamap.DefaultPause, "the wait between two batches")
		f.fs.DurationVar(&budget, "budget", 0, "stop between two batches after this long, to go on with another run "+
			"(default: no limit but --timeout)")
		f.fs.StringVar(&progressFile, "progress", "", "a file to write the report to after every batch")
	}
	if err := f.fs.Parse(args); err != nil {
		return dataParseStatus(err)
	}
	if f.fs.NArg() > 0 {
		return dataFail(stderr, cmd, 2, fmt.Errorf("unexpected argument %q", f.fs.Arg(0)))
	}
	var tenant uuid.UUID
	if cmd != "plan" {
		var err error
		if tenant, err = uuid.Parse(tenantArg); err != nil {
			return dataFail(stderr, cmd, 2, errors.New("--tenant must be an organisation's id (a UUID)"))
		}
	}
	var confirmed uuid.UUID
	if cmd == "delete" && !*dryRun {
		var err error
		switch confirmed, err = uuid.Parse(confirmOrg); {
		case confirmOrg == "":
			return dataFail(stderr, cmd, 2, errors.New("deleting needs --confirm-org with the organisation's id "+
				"again (or --dry-run to count only)"))
		case err != nil || confirmed != tenant:
			return dataFail(stderr, cmd, 2, errors.New("--confirm-org is not the organisation of --tenant: nothing "+
				"was deleted"))
		}
	}
	if cmd == "delete" && *dryRun && confirmOrg != "" {
		return dataFail(stderr, cmd, 2, errors.New("give --dry-run or --confirm-org, not both"))
	}
	var sample []uuid.UUID
	for _, s := range proveWith {
		id, err := uuid.Parse(s)
		if err != nil {
			return dataFail(stderr, cmd, 2, errors.New("--prove-with must be an organisation's id (a UUID)"))
		}
		sample = append(sample, id)
	}
	m, err := loadManifest(*f.manifest, stdin)
	if err != nil {
		return dataFail(stderr, cmd, manifestStatus(err), err)
	}
	service, mp, err := pickMap(m, *f.service)
	if err != nil {
		return dataFail(stderr, cmd, manifestStatus(err), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *f.timeout)
	defer cancel()
	// an interrupt stops a deletion between two batches; what was deleted stays deleted, and the next run goes on
	ctx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	conn, err := connectData(ctx, f)
	if err != nil {
		return dataFail(stderr, cmd, 2, fmt.Errorf("cannot connect: %w", err))
	}
	defer conn.Close(context.WithoutCancel(ctx))
	plan, err := datamap.Compile(ctx, conn, mp, datamap.Login(*f.login))
	if err != nil {
		return dataFail(stderr, cmd, 2, err)
	}
	plan.App, plan.Service = m.Slug, service
	if cmd == "plan" {
		if *f.asJSON {
			writeIndented(stdout, plan)
		} else {
			printPlan(stdout, plan)
		}
		if !plan.CanCount() {
			return 1
		}
		return 0
	}
	// each table is shown in the run, as maturad's checks do (ADR 0012 §18): the organisations given are the sample
	o := datamap.Options{Runner: "cli", StatementTimeout: *f.statement, Proven: *proven, Sample: sample}
	var rep datamap.Report
	switch {
	case cmd == "check":
		rep, err = plan.Check(ctx, conn, tenant, o)
	case cmd == "delete" && *dryRun:
		rep, err = plan.DryRun(ctx, conn, tenant, o)
	case cmd == "delete":
		o.Batch, o.Pause, o.Budget = batch, pause, budget
		if pause == 0 {
			o.Pause = -1 // --pause 0: none
		}
		if progressFile != "" {
			o.Progress = func(r datamap.Report) error { return writeReportFile(progressFile, r) }
		}
		fmt.Fprintf(stderr, "matura data delete: deleting the rows of organisation %s by the map %s; this command "+
			"does not ask maturad whether the organisation is being deleted: --confirm-org is your word\n", tenant,
			plan.Hash)
		rep, err = plan.Delete(ctx, conn, tenant, datamap.ConfirmDeleting(confirmed), o)
		if progressFile != "" {
			if werr := writeReportFile(progressFile, rep); werr != nil {
				fmt.Fprintf(stderr, "matura data delete: the report could not be written to %s: %v\n", progressFile, werr)
			}
		}
	default:
		rep, err = plan.Count(ctx, conn, tenant, o)
	}
	if *f.asJSON {
		writeIndented(stdout, rep)
	} else {
		printReport(stdout, rep)
	}
	switch {
	case err != nil:
		if cmd == "delete" {
			fmt.Fprintf(stderr, "matura data delete: %v\n", err)
		}
		return 1
	case cmd == "check" && rep.Result != datamap.ResultVerified:
		return 1
	}
	return 0
}

// writeReportFile writes a report to a file through a temporary one beside it, so that a reader never sees half.
func writeReportFile(path string, r datamap.Report) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func dataGrants(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	f := newDataFlags("grants", stderr, true)
	purpose := f.fs.String("purpose", "check", "what the login is for: check, delete or export (export needs --from-database)")
	role := f.fs.String("role", "", "the name of the role to make")
	fromDB := f.fs.Bool("from-database", false, "read the database (as its owner, or a login that sees the "+
		"catalogue) to add primary keys, the contract tables and the columns the app's policies read")
	if err := f.fs.Parse(args); err != nil {
		return dataParseStatus(err)
	}
	if *role == "" {
		return dataFail(stderr, "grants", 2, errors.New("--role is required"))
	}
	m, err := loadManifest(*f.manifest, stdin)
	if err != nil {
		return dataFail(stderr, "grants", manifestStatus(err), err)
	}
	_, mp, err := pickMap(m, *f.service)
	if err != nil {
		return dataFail(stderr, "grants", manifestStatus(err), err)
	}
	var out string
	if *fromDB {
		ctx, cancel := context.WithTimeout(context.Background(), *f.timeout)
		defer cancel()
		conn, err := connectData(ctx, f)
		if err != nil {
			return dataFail(stderr, "grants", 2, fmt.Errorf("cannot connect: %w", err))
		}
		defer conn.Close(context.WithoutCancel(ctx))
		plan, err := datamap.Compile(ctx, conn, mp, datamap.LoginOwner)
		if err != nil {
			return dataFail(stderr, "grants", 2, err)
		}
		if !plan.CanCount() {
			printFindings(stderr, plan.Findings)
			return dataFail(stderr, "grants", 1, errors.New("the map does not compile against this database"))
		}
		out, err = plan.Grants(*purpose, *role)
		if err != nil {
			return dataFail(stderr, "grants", 2, err)
		}
	} else if out, err = datamap.Grants(mp, *purpose, *role); err != nil {
		return dataFail(stderr, "grants", 2, err)
	}
	fmt.Fprint(stdout, out)
	return 0
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func printPlan(w io.Writer, p *datamap.Plan) {
	fmt.Fprintf(w, "map %s of %s, service %s\n", p.Hash, p.App, p.Service)
	fmt.Fprintf(w, "login %q (%s); row-level security applies to it: %s\n\n", p.Who.Name, p.Login,
		yesNo(p.RLSSubject()))
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ORDER\tTABLE\tFORM\tTHROUGH\tKEY\tRLS\tINDEX")
	for _, t := range p.Tables {
		rls := "off"
		switch {
		case t.ForceRLS:
			rls = "forced"
		case t.RLS:
			rls = "on"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", t.Order, t.Name, t.Form, strings.Join(t.Chain, " > "),
			strings.Join(t.Key, ","), rls, yesNo(t.Indexed))
	}
	_ = tw.Flush()
	for _, c := range p.Contract {
		fmt.Fprintf(w, "contract table %s: counted by Matura's own rules\n", c.Name)
	}
	fmt.Fprintln(w)
	printFindings(w, p.Findings)
	if p.CanCount() {
		fmt.Fprintln(w, "the plan can count")
	} else {
		fmt.Fprintln(w, "the plan cannot count: fix the findings marked fails")
	}
}

func printFindings(w io.Writer, fs []datamap.Finding) {
	if len(fs) == 0 {
		fmt.Fprintln(w, "no findings")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "COUNTING\tDELETING\tFINDING\tWHERE\tDETAIL")
	for _, f := range fs {
		where := f.Table
		if f.Column != "" {
			where += "." + f.Column
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", f.Counting, f.Deleting, f.Code, where, f.Detail)
	}
	_ = tw.Flush()
}

func printReport(w io.Writer, r datamap.Report) {
	kind := r.Kind
	if r.DryRun {
		kind = "dry run of a delete"
	}
	fmt.Fprintf(w, "%s of organisation %s, map %s\n\n", kind, r.TenantID, r.Map.Hash)
	if r.Kind == datamap.KindDelete && !r.DryRun {
		printDeleteReport(w, r)
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "ORDER\tTABLE\tCOUNTED\tKEPT\tREMAINING\tMS\t")
	for _, t := range r.Tables {
		fmt.Fprintf(tw, "%d\t%s\t%d\t%d\t%d\t%d\t\n", t.Order, t.Table, t.Counted, t.Kept, t.Remaining, t.MS)
	}
	for _, t := range r.Shared {
		fmt.Fprintf(tw, "shared\t%s\t%d\t%d\t%d\t\t\n", t.Table, t.Counted, t.Kept, t.Remaining)
	}
	for _, t := range r.Contract {
		fmt.Fprintf(tw, "contract\t%s\t%d\t%d\t%d\t\t\n", t.Table, t.Counted, t.Kept, t.Remaining)
	}
	fmt.Fprintf(tw, "\ttotal\t%d\t%d\t%d\t%d\t\n", r.Totals.Counted, r.Totals.Kept, r.Totals.Remaining, r.DurationMS)
	_ = tw.Flush()
	printVerdict(w, r)
}

// printDeleteReport is the table of a deletion: the count before, what was deleted, and the count after.
func printDeleteReport(w io.Writer, r datamap.Report) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "ORDER\tTABLE\tBEFORE\tDELETED\tKEPT\tREMAINING\tBATCHES\tMS\t")
	for _, t := range r.Tables {
		fmt.Fprintf(tw, "%d\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t\n", t.Order, t.Table, t.Counted, t.Deleted, t.Kept,
			t.Remaining, t.Batches, t.MS)
	}
	for _, t := range r.Shared {
		fmt.Fprintf(tw, "shared\t%s\t%d\t\t%d\t%d\t\t\t\n", t.Table, t.Counted, t.Kept, t.Remaining)
	}
	for _, t := range r.Contract {
		fmt.Fprintf(tw, "contract\t%s\t%d\t%d\t%d\t%d\t\t\t\n", t.Table, t.Counted, t.Deleted, t.Kept, t.Remaining)
	}
	fmt.Fprintf(tw, "\ttotal\t%d\t%d\t%d\t%d\t\t%d\t\n", r.Totals.Counted, r.Totals.Deleted, r.Totals.Kept,
		r.Totals.Remaining, r.DurationMS)
	_ = tw.Flush()
	printVerdict(w, r)
}

func printVerdict(w io.Writer, r datamap.Report) {
	fmt.Fprintln(w)
	if len(r.Findings) > 0 {
		printFindings(w, r.Findings)
	}
	fmt.Fprintf(w, "result: %s", r.Result)
	if r.Error != nil {
		fmt.Fprintf(w, " (%s", r.Error.Code)
		if r.Error.SQLState != "" {
			fmt.Fprintf(w, " %s", r.Error.SQLState)
		}
		if r.Error.Table != "" {
			fmt.Fprintf(w, " at %s", r.Error.Table)
		}
		if r.Error.Constraint != "" {
			fmt.Fprintf(w, ", constraint %s", r.Error.Constraint)
		}
		fmt.Fprint(w, ")")
	}
	fmt.Fprintln(w)
	switch r.Result {
	case datamap.ResultUnproven:
		if len(r.Runner.Unproven) > 0 {
			fmt.Fprintf(w, "nothing showed that the login sees the rows of %s: give --prove-with ID of another live "+
				"organisation that holds rows there\n", strings.Join(r.Runner.Unproven, ", "))
		} else {
			fmt.Fprintln(w, "the login was not seen to read any live organisation's rows: give --prove-with ID of "+
				"another live organisation")
		}
		if r.Error != nil && r.Error.Code == "budget" {
			fmt.Fprintln(w, "the time budget ended before every table was counted")
		}
	case datamap.ResultIncomplete:
		fmt.Fprintln(w, "the map does not name every table of its schemas: see the unmapped-table findings")
	case datamap.ResultRunning:
		fmt.Fprintln(w, "the budget ended between two batches: run the command again to go on")
	case datamap.ResultRowsRemain:
		if r.Kind == datamap.KindDelete {
			fmt.Fprintln(w, "rows remain after the deletion: the app may still be writing for this organisation; "+
				"run it again, or look at the tables named")
		}
	case datamap.ResultFailed:
		if r.Kind == datamap.KindDelete && !r.DryRun && r.Totals.Deleted > 0 {
			fmt.Fprintln(w, "what was deleted stays deleted; run the command again to go on")
		}
	}
}
