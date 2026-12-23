// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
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
	if !decodeOptional(w, r, &in) {
		return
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
	if errors.Is(err, store.ErrExportUnapproved) || errors.Is(err, store.ErrExportMapChanged) {
		s.exportRefused(w, r, sc, tid, app, in.Service, err)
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
		if !s.recordExport(w, r, sc, tid, done) {
			return
		}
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
	// other live organisations of the app, to show that the login reads the tables where this one has no row; only
	// whether a row was seen is kept
	sample, err := s.store.LiveOrganisations(r.Context(), store.Scope{Operator: true}, target.App.ID, 20)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var buf bytes.Buffer
	man, err := placement.ExportToZip(r.Context(), target, tid, sample, 0, &buf)
	if err != nil {
		s.exportRefused(w, r, sc, tid, app, in.Service, err)
		return
	}
	done.Tables, done.Rows, done.Bytes = man.Totals.Tables, man.Totals.Rows, man.Totals.Bytes
	if !s.recordExport(w, r, sc, tid, done) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if n := len(man.UnprovenTables); n > 0 {
		w.Header().Set("Matura-Export-Unproven-Tables", strconv.Itoa(n))
	}
	if man.Empty {
		// said in words: a zip of empty files reads like an export that went wrong
		detail := "This app holds no rows for your organisation in the tables it exports."
		if len(man.UnprovenTables) > 0 {
			detail = "No rows of your organisation were found, but some tables could not be shown to be readable: " +
				"manifest.unproven_tables names them. Ask the installation's operator to test the export login."
		}
		writeJSON(w, http.StatusOK, map[string]any{"format": datamap.ExportFormat, "empty": true, "detail": detail,
			"manifest": man})
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+app+`-`+tid.String()+`-data-export.zip"`)
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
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

// exportRefused answers an export that is not handed out, after writing it to the organisation's log.
func (s *Server) exportRefused(w http.ResponseWriter, r *http.Request, sc store.Scope, tid uuid.UUID, app,
	service string, err error) {
	// the person who left in the meantime does not keep it out of the log
	recorded := func(code string) bool {
		if err := s.store.RecordDataExportRefused(context.WithoutCancel(r.Context()), sc, tid,
			store.ExportRefused{App: app, Service: service, Code: code}); err != nil {
			s.fail(w, r, err)
			return false
		}
		return true
	}
	var big *datamap.ExportTooLargeError
	var unproven *datamap.ExportUnprovenError
	switch {
	case errors.Is(err, store.ErrExportUnapproved), errors.Is(err, store.ErrExportMapChanged):
		if recorded("export-unapproved") {
			problem(w, http.StatusConflict, "export-unapproved", "No operator has approved this app's data map as it "+
				"is now. Ask the installation's operator to approve it, then export again.")
		}
	case errors.As(err, &big):
		if recorded("export-too-large") {
			problem(w, http.StatusRequestEntityTooLarge, "export-too-large", "The app's data is larger than "+
				strconv.FormatInt(big.MaxBytes>>20, 10)+" MiB, the most one download holds. Ask the installation's "+
				"operator to export it with the command line.")
		}
	case errors.As(err, &unproven):
		s.log.WarnContext(r.Context(), "an app data export could not be shown to read the app's rows", "app", app,
			"service", service, "tables", unproven.Tables)
		if recorded("export-unproven") {
			problem(w, http.StatusBadGateway, "export-unproven", "The app's data could not be shown to be readable "+
				"for your organisation, so nothing was exported. Ask the installation's operator to test the export login.")
		}
	default:
		// what the database said can name servers and tables: it goes to the log, and the person gets a plain line
		s.log.WarnContext(r.Context(), "an app data export failed", "app", app, "service", service, "err", err)
		if recorded("export-failed") {
			problem(w, http.StatusBadGateway, "export-failed", "The app's data could not be read just now. Try again, "+
				"or ask the installation's operator.")
		}
	}
}
