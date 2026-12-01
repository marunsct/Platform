// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"

	"github.com/marunsct/Platform/internal/config"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/reconcile"
	"github.com/marunsct/Platform/internal/store"
)

// differences is the status of `maturad reconcile` when something differs and was not repaired, or could not be
// compared.
const differences exitStatus = 2

// reconcileCommand runs `maturad reconcile`: it compares the database with Keycloak and the data servers, from the
// settings maturad serves with, and prints what it found on out. Logs go to standard error.
func reconcileCommand(ctx context.Context, out io.Writer, args []string) error {
	var opt reconcile.Options
	var asJSON bool
	flags := flag.NewFlagSet("maturad reconcile", flag.ContinueOnError)
	flags.BoolVar(&opt.Repair, "repair", false, "repair what can be repaired without losing anything")
	flags.BoolVar(&opt.AfterRestore, "after-restore", false,
		"the databases were restored and no maturad is serving: look for what a restore leaves behind too")
	flags.BoolVar(&asJSON, "json", false, "print the report as JSON")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("maturad reconcile takes no argument, got %q", flags.Args())
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: &logLevel}))
	slog.SetDefault(log)
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := checkRuntimeRole(ctx, cfg, pool, "MATURA_DATABASE_URL", log); err != nil {
		return err
	}
	st := store.New(pool)
	st.SetDatabaseLimits(cfg.DBStatementTimeout, cfg.DBLockTimeout)
	if err := st.CheckSchema(ctx); err != nil {
		return fmt.Errorf("%w (after a restore, run `maturad migrate` first)", err)
	}
	if cfg.KEK == "" && (cfg.KEKProvider == "" || cfg.KEKProvider == "local") {
		return fmt.Errorf("MATURA_KEK is not set: stored passwords cannot be opened")
	}
	keys, err := keyRing(cfg, cfg.KEK)
	if err != nil {
		return err
	}
	tenantKeys := st.EnableTenantKeys(keys, customerWrapper(customerKeys(cfg)), 0)
	tenantKeys.SetLogger(log)
	if !tenantKeysOn() {
		tenantKeys.OpenOnly()
	}
	r := &reconcile.Reconciler{Store: st, Keys: keys}
	if cfg.KeycloakSecret != "" {
		if r.Keycloak, err = keycloakClient(cfg); err != nil {
			return err
		}
	}
	report, err := r.Run(store.WithActor(store.LongWork(ctx), store.Actor{Kind: "system"}), opt)
	if err != nil {
		return err
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		err = enc.Encode(report)
	} else {
		err = printReport(out, report, opt)
	}
	if err != nil {
		return err
	}
	if !report.Clean() {
		return differences
	}
	return nil
}

// keycloakClient is maturad's client for Keycloak's admin API.
func keycloakClient(cfg config.Config) (*keycloak.Client, error) {
	base, realm, err := keycloak.SplitIssuer(cfg.Issuer)
	if err != nil {
		return nil, err
	}
	if cfg.KeycloakURL != "" {
		base = cfg.KeycloakURL
	}
	return keycloak.New(keycloak.Config{BaseURL: base, Realm: realm, ClientID: cfg.KeycloakClientID,
		ClientSecret: cfg.KeycloakSecret, HTTP: countedClient(stats.Keycloak)})
}

func printReport(out io.Writer, r reconcile.Report, opt reconcile.Options) error {
	var err error
	say := func(format string, a ...any) {
		if err == nil {
			_, err = fmt.Fprintf(out, format+"\n", a...)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(r.Checked)) {
		say("compared  %d %s", r.Checked[k], k)
	}
	repaired, left, repairable := 0, 0, 0
	for _, f := range r.Findings {
		state := "FOUND"
		if f.Repaired {
			state, repaired = "REPAIRED", repaired+1
		} else {
			left++
		}
		say("%s  %s  %s: %s", state, f.Kind, f.Subject, f.Detail)
		if f.Repair != "" && !f.Repaired {
			if !opt.Repair {
				repairable++
			}
			say("    --repair would %s", f.Repair)
		}
		if f.Error != "" {
			say("    the repair failed: %s", f.Error)
		}
	}
	for _, u := range r.Unchecked {
		say("NOT CHECKED  %s", u)
	}
	if r.FullSyncRequested {
		say("OpenFGA: maturad writes every permission again, and removes what it does not hold, when it next runs.")
	}
	say("%d differences left, %d repaired, %d things not checked.", left, repaired, len(r.Unchecked))
	if repairable > 0 {
		say("Run again with --repair to repair %d of them.", repairable)
	}
	return err
}
