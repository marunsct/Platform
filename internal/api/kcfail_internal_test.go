// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/keycloak"
)

// TestKeycloakRefusalShownToOperatorsOnly: the identity service's own answer is in a 502's detail for operators only;
// a tenant's admin learns that it refused, not how it is set up (docs/review/2026-11-29-backend.md A12 item 5).
func TestKeycloakRefusalShownToOperatorsOnly(t *testing.T) {
	s := New(nil, nil, nil, nil)
	refusal := &keycloak.Error{Op: "PUT users/{id}", Status: 400, Body: "realm policy passwordHistory(3) refused"}
	for _, operator := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodGet, "/v1/tenants/x/members/y/sessions", nil)
		r = r.WithContext(withPrincipal(r.Context(), Principal{Operator: operator}))
		w := httptest.NewRecorder()
		s.kcFail(w, r, refusal)
		var p map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		shown := strings.Contains(p["detail"].(string), "passwordHistory")
		if w.Code != http.StatusBadGateway || p["type"] != problemTypePrefix+"keycloak-error" || shown != operator {
			t.Errorf("operator %v: %d %v", operator, w.Code, p)
		}
	}
}
