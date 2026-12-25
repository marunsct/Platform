// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/marunsct/Platform/internal/store"
)

// How many requests of one app may add to one organisation's audit log: a burst, and then twelve a minute (per
// replica). With 50 events a request, that is 600 events a minute: the log is one chain, written one event at a time,
// and everything that is audited in the organisation waits for it.
const (
	appAuditRate  = 12.0 / 60
	appAuditBurst = 24
)

// POST /v1/apps/{app}/tenants/{tid}/audit {events: [{id, name, summary, for, agent, outcome, time, data}]}: write the
// app's own actions into the organisation's audit log, all or none. A refusal because of one event names it (event).
func (s *Server) recordAppEvents(w http.ResponseWriter, r *http.Request) {
	app, tid, ok := s.appTenant(w, r)
	if !ok {
		return
	}
	if ok, retry := s.appAudit.Take(app.ID.String() + " " + tid.String()); !ok {
		rateLimited(w, "app", retry)
		return
	}
	var in struct {
		Events []json.RawMessage `json:"events"`
	}
	if !decode(w, r, &in) {
		return
	}
	events := make([]store.AppEvent, len(in.Events))
	var err error
	for i, raw := range in.Events {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if e := dec.Decode(&events[i]); e != nil {
			err = &store.AppEventError{Index: i, Msg: fmt.Sprintf("events[%d] is not an event: %v", i, e)}
			break
		}
	}
	if err == nil {
		err = s.store.RecordAppEvents(r.Context(), app, tid, events)
	}
	var one *store.AppEventError
	if errors.As(err, &one) {
		problemWith(w, http.StatusUnprocessableEntity, "invalid", one.Msg, map[string]any{"event": one.Index})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"recorded": len(events)})
}
