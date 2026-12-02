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
	"text/tabwriter"
	"time"

	"github.com/marunsct/Platform/internal/datamap"
)

// The commands of matura data that talk to maturad (ADR 0012 §7.3, W6): register and test the read-only login of an app's
// database, approve a map, ask for a count and read the reports. They need MATURA_URL and a token (MATURA_TOKEN) or, on
// a development installation, MATURA_DEV_USER. Approving a map and registering a login that can delete are a person's
// own decisions: maturad refuses them to a token, and says so.

// remote is what every command that asks maturad shares.
type remote struct {
	fs      *flag.FlagSet
	base    *string
	app     *string
	service *string
	asJSON  *bool
	timeout *time.Duration
}

func newRemote(cmd string, stderr io.Writer) *remote {
	fs := flag.NewFlagSet("matura data "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return &remote{fs: fs,
		base:    fs.String("url", envOr("MATURA_URL", "http://localhost:6001"), "maturad's address"),
		app:     fs.String("app", "", "the app's slug"),
		service: fs.String("service", "main", "the service of the app"),
		asJSON:  fs.Bool("json", false, "print maturad's answer as JSON"),
		timeout: fs.Duration("timeout", 2*time.Minute, "how long to wait for maturad")}
}

// call sends one request. A status of 400, 409 or 422 is maturad's no: exit status 1; anything else that is not 2xx is
// a failure to do it: exit status 2.
func (r *remote) call(ctx context.Context, method, path string, body any) (int, json.RawMessage, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(*r.base, "/")+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	token := os.Getenv("MATURA_TOKEN")
	authorize(req, token)
	// a redirect would carry the token elsewhere: it is reported instead
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return res.StatusCode, nil, err
	}
	if res.StatusCode/100 != 2 {
		var p struct {
			Detail string `json:"detail"`
			Type   string `json:"type"`
		}
		_ = json.Unmarshal(raw, &p)
		msg := fmt.Sprintf("maturad answered %s: %s", res.Status, p.Detail)
		switch {
		case strings.HasSuffix(p.Type, ":operator-token-scope"):
			msg += " (this is a person's decision: sign in as an operator instead of using a token)"
		case res.StatusCode == http.StatusUnauthorized && token == "":
			msg += " (set MATURA_TOKEN to an operator's access token)"
		}
		switch res.StatusCode {
		case http.StatusBadRequest, http.StatusConflict, http.StatusUnprocessableEntity:
			return res.StatusCode, raw, refusal{msg}
		}
		return res.StatusCode, raw, errors.New(msg)
	}
	return res.StatusCode, raw, nil
}

func (r *remote) appBase() string {
	return "/admin/v1/apps/" + url.PathEscape(*r.app) + "/data/" + url.PathEscape(*r.service)
}

func (r *remote) binding(tenant string) string {
	return "/admin/v1/tenants/" + url.PathEscape(tenant) + "/apps/" + url.PathEscape(*r.app) + "/bindings/" +
		url.PathEscape(*r.service)
}

// finish turns an error into the command's exit status.
func (r *remote) fail(stderr io.Writer, cmd string, err error) int {
	fmt.Fprintf(stderr, "matura data %s: %v\n", cmd, err)
	if errors.As(err, new(refusal)) {
		return 1
	}
	return 2
}

func (r *remote) parse(args []string) (int, bool) {
	if err := r.fs.Parse(args); err != nil {
		return dataParseStatus(err), false
	}
	if r.fs.NArg() > 0 {
		fmt.Fprintf(r.fs.Output(), "unexpected argument %q\n", r.fs.Arg(0))
		return 2, false
	}
	return 0, true
}

func dataRemoteCmd(cmd string, args []string, stdout, stderr io.Writer) int {
	switch cmd {
	case "login":
		return dataLogin(args, stdout, stderr)
	case "approve":
		return dataApprove(args, stdout, stderr)
	case "run":
		return dataQueue(args, stdout, stderr)
	case "runs":
		return dataRuns(args, stdout, stderr)
	case "report":
		return dataReport(args, stdout, stderr)
	}
	return 2
}

const loginUsage = `usage: matura data login set|test|remove --app SLUG [--service main] [--purpose check]

set     register the login (or replace it): --host, --port, --database, --username, and the password from the
        variable named by --password-env (default MATURA_DATA_PASSWORD) or from --password-file. A password is never an
        argument. Matura does not run the statements 'matura data grants' prints: make the role first.
test    connect with it and say whether Matura may use it: the codes of what is wrong, whether row-level security hides
        rows from it, and whether it was seen to read one. Exit 0 when it can be used.
remove  stop counting this service. While organisations that use the app are being deleted, their deletions depend on
        the check login: only an operator's own sign-in removes it then, with --reason (the portal's app page does it).

A check login needs a token with the scope data-logins:write; a delete login, a person's own sign-in. A login is
used for counting only after its test passed.
`

func dataLogin(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stderr, loginUsage)
		return 2
	}
	action := args[0]
	r := newRemote("login "+action, stderr)
	purpose := r.fs.String("purpose", "check", "check or delete")
	host := r.fs.String("host", "", "the database's host name or address")
	port := r.fs.Int("port", 5432, "the database's port")
	database := r.fs.String("database", "", "the app's database")
	username := r.fs.String("username", "", "the login's role")
	sslmode := r.fs.String("sslmode", "require", "disable, allow, prefer, require, verify-ca or verify-full")
	pwEnv := r.fs.String("password-env", "MATURA_DATA_PASSWORD", "the environment variable that holds the password")
	pwFile := r.fs.String("password-file", "", "a file that holds the password (instead of the variable)")
	reason := r.fs.String("reason", "", "remove: why, when organisations' deletions depend on the login (10 to 500 characters)")
	if action != "set" && action != "test" && action != "remove" {
		fmt.Fprint(stderr, loginUsage)
		return 2
	}
	if status, ok := r.parse(args[1:]); !ok {
		return status
	}
	if *r.app == "" {
		return dataFail(stderr, "login", 2, errors.New("--app is required"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), *r.timeout)
	defer cancel()
	path := r.appBase() + "/logins/" + url.PathEscape(*purpose)
	switch action {
	case "set":
		pw := os.Getenv(*pwEnv)
		if *pwFile != "" {
			b, err := os.ReadFile(*pwFile)
			if err != nil {
				return dataFail(stderr, "login", 2, err)
			}
			pw = strings.TrimRight(string(b), "\r\n")
		}
		if pw == "" {
			return dataFail(stderr, "login", 2, fmt.Errorf("no password: set %s or give --password-file", *pwEnv))
		}
		_, raw, err := r.call(ctx, http.MethodPut, path, map[string]any{"host": *host, "port": *port,
			"database": *database, "username": *username, "password": pw, "sslmode": *sslmode})
		if err != nil {
			return r.fail(stderr, "login", err)
		}
		if *r.asJSON {
			writeIndented(stdout, raw)
			return 0
		}
		var l struct {
			Fingerprint string `json:"secret_fingerprint"`
		}
		_ = json.Unmarshal(raw, &l)
		fmt.Fprintf(stdout, "registered the %s login of %s, service %s (password fingerprint %s); test it before relying on it:\n"+
			"  matura data login test --app %s --service %s --purpose %s\n", *purpose, *r.app, *r.service, l.Fingerprint,
			*r.app, *r.service, *purpose)
	case "remove":
		var body any
		if *reason != "" {
			body = map[string]any{"reason": *reason}
		}
		if _, _, err := r.call(ctx, http.MethodDelete, path, body); err != nil {
			return r.fail(stderr, "login", err)
		}
		fmt.Fprintf(stdout, "removed the %s login of %s, service %s\n", *purpose, *r.app, *r.service)
	case "test":
		_, raw, err := r.call(ctx, http.MethodPost, path+"/test", nil)
		if err != nil {
			return r.fail(stderr, "login", err)
		}
		var res struct {
			Result struct {
				OK          bool              `json:"ok"`
				Connected   bool              `json:"connected"`
				Codes       []string          `json:"codes"`
				ProofNeeded bool              `json:"proof_needed"`
				Proven      bool              `json:"proven"`
				Sampled     int               `json:"organisations_sampled"`
				Findings    []datamap.Finding `json:"findings"`
				Tables      int               `json:"tables"`
			} `json:"result"`
		}
		_ = json.Unmarshal(raw, &res)
		if *r.asJSON {
			writeIndented(stdout, raw)
		} else {
			t := res.Result
			fmt.Fprintf(stdout, "login %s: %s; %d tables; codes: %s\n", *purpose, map[bool]string{true: "can be used", false: "cannot be used"}[t.OK],
				t.Tables, strings.Join(append([]string{}, t.Codes...), ", "))
			if t.ProofNeeded {
				fmt.Fprintf(stdout, "row-level security applies to it: seen to read a row: %s (%d live organisations looked at)\n",
					yesNo(t.Proven), t.Sampled)
			}
			if len(t.Findings) > 0 {
				printFindings(stdout, t.Findings)
			}
		}
		if !res.Result.OK {
			return 1
		}
	}
	return 0
}

func dataApprove(args []string, stdout, stderr io.Writer) int {
	r := newRemote("approve", stderr)
	hash := r.fs.String("map-hash", "", "the hash of the map you read (matura data lint prints it)")
	manifest := r.fs.String("manifest", "", "or the manifest the map is in, to take the hash from")
	if status, ok := r.parse(args); !ok {
		return status
	}
	if *r.app == "" {
		return dataFail(stderr, "approve", 2, errors.New("--app is required"))
	}
	if *hash == "" && *manifest != "" {
		m, err := loadManifest(*manifest, os.Stdin)
		if err != nil {
			return dataFail(stderr, "approve", manifestStatus(err), err)
		}
		_, mp, err := pickMap(m, *r.service)
		if err != nil {
			return dataFail(stderr, "approve", manifestStatus(err), err)
		}
		*hash = mp.Hash()
	}
	if *hash == "" {
		return dataFail(stderr, "approve", 2, errors.New("--map-hash or --manifest is required"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), *r.timeout)
	defer cancel()
	_, raw, err := r.call(ctx, http.MethodPost, r.appBase()+":approve", map[string]string{"map_hash": *hash})
	if err != nil {
		return r.fail(stderr, "approve", err)
	}
	if *r.asJSON {
		writeIndented(stdout, raw)
	} else {
		fmt.Fprintf(stdout, "approved the map %s of %s, service %s\n", *hash, *r.app, *r.service)
	}
	return 0
}

func dataQueue(args []string, stdout, stderr io.Writer) int {
	r := newRemote("run", stderr)
	tenant := r.fs.String("tenant", "", "the organisation's id")
	kind := r.fs.String("kind", "check", "plan (the counts) or check (the counts and the verdict)")
	wait := r.fs.Bool("wait", false, "wait for the run to finish and print its report")
	if status, ok := r.parse(args); !ok {
		return status
	}
	if *r.app == "" || *tenant == "" {
		return dataFail(stderr, "run", 2, errors.New("--app and --tenant are required"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), *r.timeout)
	defer cancel()
	_, raw, err := r.call(ctx, http.MethodPost, r.binding(*tenant)+"/data-runs", map[string]string{"kind": *kind})
	if err != nil {
		return r.fail(stderr, "run", err)
	}
	var run struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &run)
	if !*wait {
		if *r.asJSON {
			writeIndented(stdout, raw)
		} else {
			fmt.Fprintf(stdout, "queued run %s; read it with: matura data report --run %s\n", run.ID, run.ID)
		}
		return 0
	}
	return waitForRun(ctx, r, run.ID, stdout, stderr)
}

// waitForRun polls the run until it has finished, prints it and says by its status whether it verified.
func waitForRun(ctx context.Context, r *remote, id string, stdout, stderr io.Writer) int {
	for {
		_, raw, err := r.call(ctx, http.MethodGet, "/admin/v1/data-runs/"+url.PathEscape(id), nil)
		if err != nil {
			return r.fail(stderr, "run", err)
		}
		var run runView
		_ = json.Unmarshal(raw, &run)
		if run.State == "succeeded" || run.State == "failed" {
			return printRun(stdout, r, raw, run)
		}
		select {
		case <-ctx.Done():
			return dataFail(stderr, "run", 2, errors.New("the run has not finished: ask again with matura data report"))
		case <-time.After(2 * time.Second):
		}
	}
}

type runView struct {
	ID         string          `json:"id"`
	App        string          `json:"app"`
	Service    string          `json:"service"`
	Kind       string          `json:"kind"`
	State      string          `json:"state"`
	Result     *string         `json:"result"`
	Runner     string          `json:"runner"`
	Counted    int64           `json:"counted"`
	Remaining  int64           `json:"remaining"`
	CreatedAt  time.Time       `json:"created_at"`
	FinishedAt *time.Time      `json:"finished_at"`
	Report     json.RawMessage `json:"report"`
}

// printRun prints a run: its table report when it has one of the engine's, else a line. Exit 0 for a check that verified
// and for a plan; 1 for anything else a check found.
func printRun(stdout io.Writer, r *remote, raw json.RawMessage, run runView) int {
	if *r.asJSON {
		writeIndented(stdout, raw)
	} else {
		var rep datamap.Report
		if json.Unmarshal(run.Report, &rep) == nil && rep.Format == datamap.ReportFormat && len(rep.Tables) > 0 {
			printReport(stdout, rep)
		} else {
			res := ""
			if run.Result != nil {
				res = *run.Result
			}
			fmt.Fprintf(stdout, "%s run %s of %s: %s, result %s\n", run.Kind, run.ID, run.App, run.State, res)
		}
	}
	if run.Kind == datamap.KindCheck && (run.Result == nil || *run.Result != datamap.ResultVerified) {
		return 1
	}
	if run.State == "failed" {
		return 1
	}
	return 0
}

func dataRuns(args []string, stdout, stderr io.Writer) int {
	r := newRemote("runs", stderr)
	tenant := r.fs.String("tenant", "", "the organisation's id")
	held := r.fs.Bool("held", false, "every binding whose deletion is held (no --tenant, no --app)")
	if status, ok := r.parse(args); !ok {
		return status
	}
	path := "/admin/v1/data-runs?held=true"
	switch {
	case *held:
	case *r.app == "" || *tenant == "":
		return dataFail(stderr, "runs", 2, errors.New("--app and --tenant are required, or --held"))
	default:
		path = r.binding(*tenant) + "/data-runs"
	}
	ctx, cancel := context.WithTimeout(context.Background(), *r.timeout)
	defer cancel()
	_, raw, err := r.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return r.fail(stderr, "runs", err)
	}
	if *r.asJSON {
		writeIndented(stdout, raw)
		return 0
	}
	var list struct {
		Items []runView `json:"items"`
	}
	_ = json.Unmarshal(raw, &list)
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "WHEN\tKIND\tRESULT\tCOUNTED\tREMAINING\tRUN")
	for _, run := range list.Items {
		res := "-"
		if run.Result != nil {
			res = *run.Result
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\n", run.CreatedAt.Format(time.RFC3339), run.Kind, res, run.Counted,
			run.Remaining, run.ID)
	}
	_ = tw.Flush()
	return 0
}

func dataReport(args []string, stdout, stderr io.Writer) int {
	r := newRemote("report", stderr)
	id := r.fs.String("run", "", "the run's id")
	if status, ok := r.parse(args); !ok {
		return status
	}
	if *id == "" {
		return dataFail(stderr, "report", 2, errors.New("--run is required"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), *r.timeout)
	defer cancel()
	_, raw, err := r.call(ctx, http.MethodGet, "/admin/v1/data-runs/"+url.PathEscape(*id), nil)
	if err != nil {
		return r.fail(stderr, "report", err)
	}
	var run runView
	_ = json.Unmarshal(raw, &run)
	return printRun(stdout, r, raw, run)
}
