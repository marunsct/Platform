// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// TestAuditExportFailureIsNotAWholeFile: an export that cannot read the chain answers an error, never a 200 whose
// body (empty or cut short) reads as the complete log.
func TestAuditExportFailureIsNotAWholeFile(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	export := func() (int, string, error) {
		req, _ := http.NewRequest("GET", srv.URL+"/v1/tenants/"+tid+"/audit/export", nil)
		req.Header.Set("X-Matura-Dev-User", alice.user.String())
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return res.StatusCode, string(body), err
	}
	if code, body, err := export(); err != nil || code != http.StatusOK || body == "" {
		t.Fatalf("export: %d %q %v", code, body, err)
	}

	// reading the chain now fails: exporting is still recorded, but the redactions it needs cannot be loaded
	admin, err := url.Parse(os.Getenv("MATURA_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	admin.Path = "/" + pool.Config().ConnConfig.Database
	conn, err := pgx.Connect(context.Background(), admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `REVOKE SELECT ON audit_redaction FROM matura_test_app`); err != nil {
		t.Fatal(err)
	}
	if code, body, err := export(); err == nil && code == http.StatusOK {
		t.Fatalf("a failed export answered 200 with %q", body)
	}
}
