// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/marunsct/Platform/internal/config"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

const keysUsage = `usage: maturad keys rewrap             seal every stored secret under the current key-encryption key
       maturad keys status [--json]    which keys the stored secrets need`

// keysCommand runs `maturad keys`: what GET /admin/v1/keys and POST /admin/v1/keys:rewrap do, from the settings maturad
// serves with, for whoever has no operator token or no maturad that serves. Status 1: a stored secret could not be
// opened. Results go to out; logs and what went wrong to errOut.
func keysCommand(ctx context.Context, out, errOut io.Writer, args []string) error {
	log := slog.New(slog.NewJSONHandler(errOut, &slog.HandlerOptions{Level: &logLevel}))
	slog.SetDefault(log)
	ok, err := manageKeys(ctx, out, log, args)
	var r refusal
	switch {
	case errors.As(err, &r):
		fmt.Fprintln(errOut, "maturad keys:", err)
		return exitStatus(2)
	case err != nil:
		fmt.Fprintln(errOut, "maturad keys:", err)
		return exitStatus(1)
	case !ok:
		return exitStatus(1)
	}
	return nil
}

// manageKeys does what args ask; ok says whether every stored secret opens.
func manageKeys(ctx context.Context, out io.Writer, log *slog.Logger, args []string) (ok bool, err error) {
	var asJSON bool
	flags := flag.NewFlagSet("maturad keys", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if len(args) == 0 || (args[0] != "rewrap" && args[0] != "status") {
		return false, refusal("say rewrap or status\n" + keysUsage)
	}
	if args[0] == "status" {
		flags.BoolVar(&asJSON, "json", false, "print the result as JSON")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return false, refusef("%v\n%s", err, keysUsage)
	} else if flags.NArg() > 0 {
		return false, refusef("%q is not understood\n%s", flags.Arg(0), keysUsage)
	}

	cfg, err := config.FromEnv()
	if err != nil {
		return false, err
	}
	if cfg.KEK == "" && (cfg.KEKProvider == "" || cfg.KEKProvider == "local") {
		return false, errors.New("MATURA_KEK is not set: no stored secret can be opened")
	}
	ring, err := keyRing(cfg, cfg.KEK)
	if err != nil {
		return false, err
	}
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return false, err
	}
	defer pool.Close()
	if err := checkRuntimeRole(ctx, cfg, pool, "MATURA_DATABASE_URL", log); err != nil {
		return false, err
	}
	st := store.New(pool)
	st.SetDatabaseLimits(cfg.DBStatementTimeout, cfg.DBLockTimeout)
	if err := st.CheckSchema(ctx); err != nil {
		return false, fmt.Errorf("%w (run `maturad migrate` first)", err)
	}
	if args[0] == "rewrap" {
		if err := probeKey(ctx, log, ring.Primary(), cfg.Env); err != nil {
			return false, err
		}
		return rewrapKeys(ctx, out, log, st, ring)
	}
	return keysStatus(ctx, out, st, ring, asJSON)
}

func rewrapKeys(ctx context.Context, out io.Writer, log *slog.Logger, st *store.Store, ring *secrets.Ring) (bool, error) {
	res, err := st.RewrapSecrets(store.WithActor(ctx, store.Actor{Kind: "system"}), ring)
	for _, e := range res.Errors {
		log.Warn("secret not rewrapped", "err", e)
	}
	if err != nil {
		return false, fmt.Errorf("%w; %d were rewrapped and stay so: run it again", err, res.Rewrapped)
	}
	failed := "none"
	if len(res.Failed) > 0 {
		failed = columnCounts(res.Failed)
	}
	_, err = fmt.Fprintf(out, "rewrapped %d, unchanged %d, failed %s\n", res.Rewrapped, res.Unchanged, failed)
	return len(res.Failed) == 0, err
}

func keysStatus(ctx context.Context, out io.Writer, st *store.Store, ring *secrets.Ring, asJSON bool) (bool, error) {
	res, err := st.KeyStatus(ctx, ring)
	if err != nil {
		return false, err
	}
	ok := res.UnopenableItems == 0
	var text strings.Builder
	for _, k := range res.Keys {
		role := k.Role
		if role == store.KeyNotConfigured {
			role = "not configured"
		}
		fmt.Fprintf(&text, "%s  %s  %d item", k.KeyID, role, k.Items)
		if k.Items != 1 {
			text.WriteString("s")
		}
		if k.Items > 0 {
			text.WriteString(" (" + columnCounts(k.Columns) + ")")
		}
		if k.Removable {
			text.WriteString("  can be removed")
		}
		if k.Error != "" {
			ok = false
			text.WriteString("  DOES NOT OPEN " + k.Error)
		}
		text.WriteString("\n")
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		err = enc.Encode(res)
	} else {
		_, err = io.WriteString(out, text.String())
	}
	return ok, err
}

// columnCounts is counts by table and column, in one order: "app.secret: 2, webhook_endpoint.secret: 1".
func columnCounts(m map[string]int) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, fmt.Sprintf("%s: %d", k, m[k]))
	}
	return strings.Join(out, ", ")
}
