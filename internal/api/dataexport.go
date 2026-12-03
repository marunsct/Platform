// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/store"
)

// Export of an organisation's rows in an app's own database (ADR 0012 §4.9, package W10), beside the tenant export
// (technical specification §14.1, which says where an app keeps data). One call, one zip: a file per mapped table, one
// JSON object a line, and a manifest.json with each file's rows and SHA-256. Nothing is stored; the answer is the zip.
// Columns the app's map marks secret are never read. The organisation is told nothing of the installation's servers.

// dataExportSlots limits the exports under way: each holds up to the size cap in memory.
var dataExportSlots = make(chan struct{}, 2)

// tenantDataExport is the organisation's own route: its owners (and operators with a way in, as for the tenant export).
func (s *Server) tenantDataExport(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.dataExport(w, r, sc, tid)
}

// adminDataExport is the operator's route: a person, never a token, because it hands out an organisation's rows.
func (s *Server) adminDataExport(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	if !personalOperator(w, r) {
		return
	}
	s.dataExport(w, r, operatorScope(r), tid)
}

func (s *Server) dataExport(w http.ResponseWriter, r *http.Request, sc store.Scope, tid uuid.UUID) {
	var in struct {
		Service string `json:"service"`
	}
	if r.ContentLength != 0 && r.Body != http.NoBody {
		if !decode(w, r, &in) {
			return
		}
	}
	if in.Service == "" {
		in.Service = store.MainService
	}
	app := r.PathValue("app")
	target, err := s.store.DataExportTarget(r.Context(), sc, s.keys, tid, app, in.Service)
	if errors.Is(err, store.ErrNoExportLogin) {
		problem(w, http.StatusConflict, "export-unavailable", "Exporting this app's data is not set up. Ask the "+
			"installation's operator.")
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	done := store.ExportDone{App: app, Service: in.Service, MapHash: target.Map.Hash()}
	if link := target.Map.ExportLink(); link != "" {
		// the app exports its own data: send the person there
		done.Link = link
		s.recordExport(w, r, sc, tid, done)
		writeJSON(w, http.StatusOK, map[string]any{"format": datamap.ExportFormat, "link": link,
			"detail": "This app has an export of its own. Use the address in link."})
		return
	}
	select {
	case dataExportSlots <- struct{}{}:
		defer func() { <-dataExportSlots }()
	default:
		w.Header().Set("Retry-After", "30")
		problem(w, http.StatusTooManyRequests, "export-busy", "Other exports are running. Try again in a minute.")
		return
	}
	var buf bytes.Buffer
	man, err := placement.ExportToZip(r.Context(), target, tid, 0, &buf)
	if err != nil {
		var big *datamap.ExportTooLargeError
		switch {
		case errors.As(err, &big):
			problem(w, http.StatusRequestEntityTooLarge, "export-too-large", "The app's data is larger than "+
				strconv.FormatInt(big.MaxBytes>>20, 10)+" MiB, the most one download holds. Ask the installation's "+
				"operator to export it with the command line.")
		default:
			// what the database said can name servers and tables: it goes to the log, and the person gets a plain line
			s.log.WarnContext(r.Context(), "an app data export failed", "app", app, "service", in.Service, "err", err)
			problem(w, http.StatusBadGateway, "export-failed", "The app's data could not be read just now. Try again, "+
				"or ask the installation's operator.")
		}
		return
	}
	done.Tables, done.Rows, done.Bytes = man.Totals.Tables, man.Totals.Rows, man.Totals.Bytes
	if !s.recordExport(w, r, sc, tid, done) {
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+app+`-`+tid.String()+`-data-export.zip"`)
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, &buf)
}

// recordExport writes the export to the organisation's log before anything is handed out: an export nobody can see in
// the log does not leave.
func (s *Server) recordExport(w http.ResponseWriter, r *http.Request, sc store.Scope, tid uuid.UUID,
	done store.ExportDone) bool {
	if err := s.store.RecordDataExport(r.Context(), sc, tid, done); err != nil {
		s.fail(w, r, err)
		return false
	}
	return true
}
