// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

func TestRuntimeRoleProblem(t *testing.T) {
	ctx := context.Background()
	db := testdb.NewURLs(t, true)
	admin, err := pgx.Connect(ctx, db.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(ctx) })
	// a throwaway role per case: BYPASSRLS itself, and membership of a role that has it or owns the tables
	suffix := strings.ReplaceAll(ids.New().String(), "-", "")[12:]
	role := func(name, attrs string) (string, string) {
		name += suffix
		if _, err := admin.Exec(ctx, `CREATE ROLE `+name+` LOGIN PASSWORD 'x' `+attrs); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = admin.Exec(ctx, `DROP ROLE `+name) })
		u, _ := url.Parse(db.Super)
		u.User = url.UserPassword(name, "x")
		return name, u.String()
	}
	bypassName, bypass := role("rt_bypass_", "BYPASSRLS")
	_, viaBypass := role("rt_via_bypass_", "IN ROLE "+bypassName)
	_, viaOwner := role("rt_via_owner_", "IN ROLE matura_test_owner")
	_, plain := role("rt_plain_", "")
	for url, want := range map[string]string{
		db.Runtime: "", plain: "", db.Super: "is a superuser", db.Owner: "owns", bypass: "has BYPASSRLS",
		viaBypass: "member of a role with BYPASSRLS", viaOwner: "member of the owner",
	} {
		conn, err := pgx.Connect(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.RuntimeRoleProblem(ctx, conn)
		conn.Close(ctx)
		if err != nil || (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: got %q, %v; want %q", url, got, err, want)
		}
	}
}
