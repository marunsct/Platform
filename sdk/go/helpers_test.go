// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	mrand "math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturapg"
)

func repoFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", path))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type vectors struct {
	Secret     string `json:"secret"`
	Signatures []struct {
		Name   string `json:"name"`
		Body   string `json:"body"`
		Header string `json:"header"`
		Now    int64  `json:"now"`
		Valid  bool   `json:"valid"`
	} `json:"signatures"`
	Tokens struct {
		Issuer   string      `json:"issuer"`
		Audience string      `json:"audience"`
		Now      int64       `json:"now"`
		JWKS     matura.JWKS `json:"jwks"`
		Cases    []struct {
			Name      string `json:"name"`
			Token     string `json:"token"`
			Valid     bool   `json:"valid"`
			Principal struct {
				UserID        string   `json:"user_id"`
				TenantID      *string  `json:"tenant_id"`
				TenantSlug    *string  `json:"tenant_slug"`
				WorkspaceID   *string  `json:"workspace_id"`
				TenantRoles   []string `json:"tenant_roles"`
				Roles         []string `json:"roles"`
				Permissions   []string `json:"permissions"`
				Email         string   `json:"email"`
				PlacementMode *string  `json:"placement_mode"`
				Kind          string   `json:"kind"`
				Actor         *struct {
					Sub      string `json:"sub"`
					Kind     string `json:"kind"`
					ClientID string `json:"client_id"`
				} `json:"actor"`
				Has map[string]bool `json:"has"`
			} `json:"principal"`
		} `json:"cases"`
	} `json:"tokens"`
	Apply struct {
		Events  []*matura.Event             `json:"events"`
		Applied []bool                      `json:"applied"`
		Rows    map[string][]map[string]any `json:"rows"`
	} `json:"apply"`
	Revocation struct {
		Token   string          `json:"token"` // name of a token case
		Changes []*matura.Event `json:"changes"`
	} `json:"revocation"`
}

func loadVectors(t *testing.T) *vectors {
	t.Helper()
	var v vectors
	if err := json.Unmarshal(repoFile(t, "docs/contract/test-vectors.json"), &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

func randomName(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// testDB returns a pool on a fresh database (owned by the test server's user) and its URL. Set
// MATURA_TEST_DATABASE_URL to a superuser connection; without it the test is skipped.
func testDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	admin := os.Getenv("MATURA_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set; run: eval \"$(scripts/test-postgres.sh)\" in the repository root")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect to test server: %v", err)
	}
	defer conn.Close(ctx)
	db := randomName("matura_sdk_")
	if _, err := conn.Exec(ctx, `CREATE DATABASE `+db); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		_, _ = c.Exec(context.Background(), `DROP DATABASE IF EXISTS `+db+` WITH (FORCE)`)
	})
	u, _ := url.Parse(admin)
	u.Path = "/" + db
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, u.String()
}

// contractDB is testDB with the contract tables (and shared-mode RLS) created.
func contractDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	pool, u := testDB(t)
	if err := maturapg.NewContract().Create(context.Background(), pool, true); err != nil {
		t.Fatal(err)
	}
	return pool, u
}

const (
	T1 = "0192b7a4-6000-7000-8000-000000000001"
	T2 = "0192b7a4-6000-7000-8000-000000000002"
	U1 = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d11"
)

func newUUID() string {
	return fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x", mrand.Uint32(), mrand.Uint32()&0xffff, mrand.Uint32()&0xfff,
		mrand.Uint32()&0xfff, mrand.Uint64()&0xffffffffffff)
}
