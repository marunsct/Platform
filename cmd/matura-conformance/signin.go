// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/marunsct/Platform/internal/conformance"
)

// runSignIn is "matura-conformance signin": it plays the realm for a running app and drives its sign-in.
func runSignIn(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("matura-conformance signin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg conformance.SignInConfig
	fs.StringVar(&cfg.App, "app", "", "the running app's own origin, e.g. http://localhost:8000 (required)")
	fs.StringVar(&cfg.ClientID, "client-id", "app", "the client id the app is started with")
	fs.StringVar(&cfg.Prefix, "prefix", "/auth", "where the app mounts the sign-in kit")
	fs.StringVar(&cfg.Page, "page", "/notes", "a protected page that shows the signed-in address")
	fs.StringVar(&cfg.Forbidden, "forbidden", "", "a page that needs a permission (S18; not tested without it)")
	fs.StringVar(&cfg.StepUp, "step-up", "", "a page that needs a second factor (S13 then opens it too)")
	fs.StringVar(&cfg.API, "api", "", "an address that accepts a bearer token (S19; not tested without it)")
	fs.StringVar(&cfg.SessionSecrets, "session-secrets", "", "two session secrets for the app, base64 of 32 bytes or more, "+
		"separated by a comma (generated when empty). Test values only")
	issuerAddr := fs.String("issuer-addr", "127.0.0.1:8099", "address the test issuer listens on")
	wait := fs.Duration("wait", 30*time.Second, "how long to wait for the app to answer before checking")
	asJSON := fs.Bool("json", false, "print a machine-readable JSON report on stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if cfg.App == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "matura-conformance signin: --app is required, and there are no other arguments")
		fs.Usage()
		return 2
	}
	iss, err := conformance.StartIssuer(*issuerAddr)
	if err != nil {
		fmt.Fprintln(stderr, "matura-conformance: start issuer:", err)
		return 2
	}
	defer iss.Close()
	cfg.Issuer = iss
	c, err := conformance.NewSignInChecker(cfg)
	if err != nil {
		fmt.Fprintln(stderr, "matura-conformance:", err)
		return 2
	}
	info := stdout
	if *asJSON {
		info = stderr
	}
	fmt.Fprintf(info, "Test issuer running. Start the app with:\n\n  %s\n\n", strings.Join(c.Env(), " "))
	fmt.Fprintf(info, "Waiting up to %s for %s ...\n\n", *wait, cfg.App)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := conformance.WaitForApp(ctx, cfg.App, *wait); err != nil {
		fmt.Fprintln(stderr, "matura-conformance:", err)
		return 1
	}
	rep := c.Run(ctx)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	} else {
		rep.WriteText(stdout)
	}
	if !rep.OK {
		return 1
	}
	return 0
}
