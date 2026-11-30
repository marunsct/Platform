// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"

	"github.com/marunsct/Platform/internal/store"
)

// The installation's rule for operators' second factor, told to Keycloak (access features §1.4). maturad already
// refuses operator access to a sign-in without one unless MATURA_OPERATOR_SECOND_FACTOR=off; with these answers
// Keycloak stops asking operators for one when it is off, so that both sides agree. Keycloak treats a missing or
// unknown value, and maturad being unreachable, as required.

// signInPolicyAnswer is the answer to POST /internal/v1/sign-in-policy: the store's decision, and whether the
// installation's operators need a second factor (operator_second_factor: required or off).
func (s *Server) signInPolicyAnswer(p store.SignInPolicy) any {
	return struct {
		store.SignInPolicy
		OperatorSecondFactor string `json:"operator_second_factor"`
	}{p, s.operatorSecondFactor()}
}

// operatorSecondFactorAnswer is POST /internal/v1/operator-second-factor, asked by the condition
// matura-operator-second-factor of a sign-in through an organisation's identity provider, which has no sign-in
// policy step to ask. It takes an empty object.
func (s *Server) operatorSecondFactorAnswer(w http.ResponseWriter, r *http.Request) {
	var in struct{}
	if !decodeOptional(w, r, &in) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"operator_second_factor": s.operatorSecondFactor()})
}
