// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// A sign-in account deleted in the identity provider and made again has a new id and the old address.
func TestEmailOfAnotherAccount(t *testing.T) {
	srv := setup(t)
	old := client{t: t, srv: srv, user: ids.New(), email: "ana@acme.test"}
	old.must(http.StatusOK, "GET", "/v1/me", nil)

	again := client{t: t, srv: srv, user: ids.New(), email: "ana@acme.test"}
	body := again.must(http.StatusConflict, "GET", "/v1/me", nil)
	detail, _ := body["detail"].(string)
	if typ, _ := body["type"].(string); !strings.HasSuffix(typ, "email-in-use") {
		t.Errorf("type = %q, want email-in-use", typ)
	}
	if !strings.Contains(detail, "delete the old account") || strings.Contains(detail, "app_user") ||
		strings.Contains(detail, old.user.String()) {
		t.Errorf("detail = %q: want the way out, no table names and not the other account's id", detail)
	}

	// the way out the message names
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusNoContent, "DELETE", "/admin/v1/users/"+old.user.String(), nil)
	again.must(http.StatusOK, "GET", "/v1/me", nil)
}
