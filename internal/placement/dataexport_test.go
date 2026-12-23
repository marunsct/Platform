// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"os"
	"strconv"
	"testing"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/store"
)

// TestExportToZipLooksAtTheApprovalAgain: the function that reads the rows does not rely on its caller for the
// approval, and writes nothing without it.
func TestExportToZipLooksAtTheApprovalAgain(t *testing.T) {
	raw := os.Getenv("MATURA_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set")
	}
	u, _ := url.Parse(raw)
	port, _ := strconv.Atoi(u.Port())
	pw, _ := u.User.Password()
	target := store.ExportTarget{App: store.App{Slug: "notes"},
		Map: datamap.Map{Tenant: datamap.Tenant{Type: "uuid"}, Schema: "public",
			Tables: []datamap.Table{{Name: "public.notebook", Column: "org_id"}}},
		Access: store.DataLoginAccess{Service: "main", Host: u.Hostname(), Port: port, Database: u.Path[1:],
			Username: u.User.Username(), Password: pw, SSLMode: "disable"}}
	for approved, want := range map[string]error{"": store.ErrExportUnapproved, "sha256:other": store.ErrExportMapChanged} {
		target.ApprovedHash = approved
		var buf bytes.Buffer
		if _, err := placement.ExportToZip(context.Background(), target, ids.New(), nil, 0, &buf); !errors.Is(err, want) ||
			buf.Len() != 0 {
			t.Errorf("approved %q: %v (%d bytes), want %v", approved, err, buf.Len(), want)
		}
	}
}
