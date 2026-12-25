// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/testdb"
)

const quickstartSeed = "../../deploy/compose/quickstart-seed.json"

// TestQuickstartFillsAnEmptyInstallation: maturad with the quick start's settings seeds itself beside serving, and the
// next start finds an installation in use.
func TestQuickstartFillsAnEmptyInstallation(t *testing.T) {
	db := testdb.NewURLs(t, true)
	productionEnv(t, db.Runtime)
	f := keycloaktest.New(t)
	for k, v := range map[string]string{"MATURA_ENV": "development", "MATURA_PUBLIC_URL": "http://localhost:6001",
		"MATURA_ISSUER": f.Issuer(), "MATURA_KEYCLOAK_CLIENT_SECRET": keycloaktest.ClientSecret,
		"MATURA_OPERATOR_SECOND_FACTOR": "off", "MATURA_DEV_SEED": quickstartSeed} {
		t.Setenv(k, v)
	}
	until := func(message string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		err := run(ctx, slog.New(onMessage{slog.NewTextHandler(io.Discard, nil), message, cancel}))
		if err != nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("no %q within a minute: %v", message, err)
		}
	}
	until("the quick start is ready")
	olga := accountID(t, f, "olga@quickstart.test")
	if len(f.Accounts) != 3 || strings.Join(f.RealmRoles[olga], " ") != operatorRole {
		t.Fatalf("%d accounts, Olga's roles %v", len(f.Accounts), f.RealmRoles[olga])
	}
	until("not seeding: this installation already has people, organisations or apps, or another maturad is seeding it")
	if len(f.Accounts) != 3 {
		t.Fatalf("%d accounts after a restart", len(f.Accounts))
	}
}

// TestQuickstartNeverStartsInProduction: with the seed setting, maturad does not start at all, and leaves Keycloak alone.
func TestQuickstartNeverStartsInProduction(t *testing.T) {
	db := testdb.NewURLs(t, true)
	productionEnv(t, db.Runtime)
	f := keycloaktest.New(t)
	t.Setenv("MATURA_KEYCLOAK_URL", f.URL)
	t.Setenv("MATURA_KEYCLOAK_CLIENT_SECRET", keycloaktest.ClientSecret)
	t.Setenv("MATURA_DEV_SEED", quickstartSeed)
	if err := start(); err == nil || !strings.Contains(err.Error(), "MATURA_DEV_SEED") || f.TokenCalls != 0 {
		t.Fatalf("started: %v; Keycloak asked %d times", err, f.TokenCalls)
	}
}
