// SPDX-License-Identifier: Apache-2.0

package maturapg_test

import (
	"context"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/sdk/go/maturapg"
)

// The shared vectors (docs/contract/test-vectors.json) that need a database.

func TestApplyVectors(t *testing.T) {
	v := loadVectors(t).Apply
	pool, _ := contractDB(t)
	ctx := context.Background()
	c := maturapg.NewContract()
	var applied []bool
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for _, e := range v.Events {
			ok, err := c.Apply(ctx, tx, e)
			if err != nil {
				return err
			}
			applied = append(applied, ok)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(applied, v.Applied) {
		t.Fatalf("applied = %v, want %v", applied, v.Applied)
	}
	tables := make([]string, 0, len(v.Rows))
	for table := range v.Rows {
		tables = append(tables, table)
	}
	sort.Strings(tables)
	for _, table := range tables {
		want := v.Rows[table]
		cols := columns(t, want)
		got := rowsJSON(t, pool, "SELECT "+strings.Join(cols, ", ")+" FROM "+table+" ORDER BY "+strings.Join(cols[:orderBy(table)], ", "))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", table, got, want)
		}
	}
}

// columns returns the expected rows' columns in the order the generator selected them (ids first).
func columns(t *testing.T, rows []map[string]any) []string {
	t.Helper()
	order := []string{"id", "name", "tenant_id", "user_id", "slug", "email", "display_name", "workspace_id",
		"subject_id", "kind", "tenant_role", "role", "permissions", "is_default", "status", "plan", "data_mode",
		"version", "placement_version"}
	var cols []string
	for _, c := range order {
		if _, ok := rows[0][c]; ok {
			cols = append(cols, c)
		}
	}
	if len(cols) != len(rows[0]) {
		t.Fatalf("unknown columns in %v", rows[0])
	}
	return cols
}

func orderBy(table string) int {
	if table == "matura_membership" {
		return 2 // tenant_id, user_id
	}
	return 1
}
