// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/marunsct/Platform/internal/store"
)

// defaultUsageMonths is how many months GET …/usage answers when it is not told.
const defaultUsageMonths = 12

// SetUsageRetention says how long usage counted per day is kept (MATURA_USAGE_RETENTION), so that a month of which
// days are gone is not shown as if it were whole.
func (s *Server) SetUsageRetention(d time.Duration) { s.usageRetention = d }

// getUsageHistory is GET /v1/tenants/{tid}/usage?months=: what the organisation used this month and in those before.
func (s *Server) getUsageHistory(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	months := defaultUsageMonths
	if m := r.URL.Query().Get("months"); m != "" {
		if months, err = strconv.Atoi(m); err != nil || months < 1 || months > store.MaxUsageMonths {
			problem(w, http.StatusBadRequest, "bad-request", "months must be a whole number from 1 to "+
				strconv.Itoa(store.MaxUsageMonths))
			return
		}
	}
	out, err := s.store.UsageHistoryOf(r.Context(), sc, tid, months, s.usageRetention)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
