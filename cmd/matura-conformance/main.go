// SPDX-License-Identifier: Apache-2.0

// Command matura-conformance checks a running app against the Matura app integration contract (contract §10.4).
// "matura-conformance signin" checks its sign-in (contract §13). See docs/guide/conformance.md.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/marunsct/Platform/internal/conformance"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "signin" {
		return runSignIn(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("matura-conformance", flag.ContinueOnError)
	fs.SetOutput(stderr)
	app := fs.String("app", "", "base URL of the running app, e.g. http://localhost:8000 (required)")
	manifest := fs.String("manifest", "", "path to the app's manifest with a conformance section (required)")
	issuerAddr := fs.String("issuer-addr", "127.0.0.1:8099", "address the test issuer listens on")
	secret := fs.String("webhook-secret", "", "webhook signing secret the app uses (generated when empty)")
	audience := fs.String("audience", "", "token audience (defaults to the manifest's client_id, else its slug)")
	wait := fs.Duration("wait", 30*time.Second, "how long to wait for the app to answer before checking")
	valkey := fs.String("valkey", "", "redis:// URL of an administrator of a throw-away Valkey or Redis 7+ server, for "+
		"the checks of cache keys and tasks (level 3); empty skips them")
	valkeyListen := fs.String("valkey-listen", "127.0.0.1:8098", "address the app is given as its Valkey instance: the "+
		"checker forwards it to --valkey and watches")
	taskWait := fs.Duration("task-wait", 30*time.Second, "how long a queued task may take to show its work")
	deletion := fs.Bool("deletion", false, "also run the deletion probe: make a fresh organisation, fill it, send a signed "+
		"tenant.deleting for it and expect its records gone and :deleted called. It deletes that organisation's data in "+
		"the app, so it is off unless asked for; it only ever deletes an organisation the kit made itself in this run")
	deletionWait := fs.Duration("deletion-wait", 10*time.Second, "with --deletion: how long the records and :deleted may take")
	asJSON := fs.Bool("json", false, "print a machine-readable JSON report on stdout")
	reportTo := fs.String("report-to", "", "base URL of maturad: post the result there as app-conformance evidence "+
		"(POST /admin/v1/evidence), with an operator token of the scope app-conformance:<app slug> in MATURA_TOKEN; "+
		"Matura records it only for the manifest it holds, and says that the operator reported it")
	build := fs.String("build", "", "with --report-to: the app version or image digest tested, as the operator names it")
	strict := fs.Bool("strict", false, "exit 3 when no check failed and one the manifest asks for was not made (a cache "+
		"or tasks section and no --valkey, say); on by default with --report-to")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	strictSet := false
	fs.Visit(func(f *flag.Flag) { strictSet = strictSet || f.Name == "strict" })
	if !strictSet {
		*strict = *reportTo != ""
	}
	if *app == "" || *manifest == "" {
		fmt.Fprintln(stderr, "matura-conformance: --app and --manifest are required")
		fs.Usage()
		return 2
	}
	token := os.Getenv("MATURA_TOKEN")
	if *reportTo != "" && token == "" {
		fmt.Fprintln(stderr, "matura-conformance: --report-to needs an operator token (scope app-conformance:<app slug>) in MATURA_TOKEN")
		return 2
	}
	m, err := conformance.LoadManifest(*manifest)
	if err != nil {
		fmt.Fprintln(stderr, "matura-conformance:", err)
		return 2
	}
	if *secret == "" {
		*secret = conformance.GenerateSecret()
	}
	if *audience == "" {
		*audience = m.Audience()
	}
	iss, err := conformance.StartIssuer(*issuerAddr)
	if err != nil {
		fmt.Fprintln(stderr, "matura-conformance: start issuer:", err)
		return 2
	}
	defer iss.Close()

	// made before the app starts: with linked services the checker answers the app's calls to Matura from here on
	c, err := conformance.New(conformance.Config{
		App: *app, Manifest: m, Issuer: iss, Audience: *audience, WebhookSecret: *secret,
		Valkey: *valkey, ValkeyListen: *valkeyListen, TaskWait: *taskWait,
		Deletion: *deletion, DeletionWait: *deletionWait,
	})
	if err != nil {
		fmt.Fprintln(stderr, "matura-conformance:", err)
		return 2
	}
	defer func() {
		if err := c.Close(); err != nil {
			fmt.Fprintln(stderr, "matura-conformance:", err)
		}
	}()

	info := stdout
	if *asJSON {
		info = stderr
	}
	env := fmt.Sprintf("MATURA_ISSUER=%s MATURA_AUDIENCE=%s MATURA_WEBHOOK_SECRET=%s", iss.URL(), *audience, *secret)
	if *valkey != "" || *deletion {
		id, clientSecret := c.ClientCredentials()
		env += fmt.Sprintf(" MATURA_URL=%s MATURA_APP=%s MATURA_CLIENT_ID=%s MATURA_APP_SECRET=%[4]s MATURA_CLIENT_SECRET=%[4]s",
			iss.Base(), m.Slug, id, clientSecret)
	}
	fmt.Fprintf(info, "Test issuer running. Start the app with:\n\n  %s\n\n", env)
	fmt.Fprintf(info, "Waiting up to %s for %s ...\n", *wait, *app)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := conformance.WaitForApp(ctx, *app, *wait); err != nil {
		fmt.Fprintln(stderr, "matura-conformance:", err)
		return 1
	}
	rep := c.Run(ctx)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	} else {
		fmt.Fprintln(stdout)
		rep.WriteText(stdout)
	}
	code := rep.ExitCode(*strict)
	if code == 3 {
		fmt.Fprintln(stderr, "matura-conformance: checks the manifest asks for were not made (see \"Not tested\", or "+
			"\"wanted\" with --json); --strict=false accepts that")
	}
	if *reportTo != "" {
		id, err := conformance.PostEvidence(ctx, nil, *reportTo, token, rep.Evidence(m, *build, time.Now()))
		if err != nil {
			fmt.Fprintln(stderr, "matura-conformance: could not record the result:", err)
			return 1
		}
		fmt.Fprintf(info, "Result recorded as evidence %d (app-conformance) at %s.\n", id, *reportTo)
	}
	return code
}
