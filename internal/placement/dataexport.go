// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/store"
)

// DefaultExportTimeout bounds one export of an organisation's rows in an app's own database.
const DefaultExportTimeout = 8 * time.Minute

// ErrExportLogin says that the registered export login cannot be used: it could not be opened, it can write or bypass
// row-level security, or the map no longer fits the database. The operator's detail is the wrapped error; a tenant is
// told only that exporting is not available.
var ErrExportLogin = errors.New("the export login cannot be used")

type zipEntry struct{ io.Writer }

func (zipEntry) Close() error { return nil }

// ExportToZip writes the organisation's rows of the mapped tables, with the registered export login, as a zip of one
// file per table and a manifest.json (ADR 0012 §4.9). Nothing is stored: the caller sends w's content to the person
// who asked, and drops it when an error comes back. maxBytes zero means datamap.DefaultExportMaxBytes.
//
// The statements are written by internal/datamap; this function only connects (as the registered login, with every
// address checked as for a count) and looks at the login's powers again, as every job does.
func ExportToZip(ctx context.Context, t store.ExportTarget, tenant uuid.UUID, maxBytes int64, w io.Writer) (
	datamap.ExportManifest, error) {
	ctx, cancel := context.WithTimeout(ctx, DefaultExportTimeout)
	defer cancel()
	conn, err := connectDataAs(ctx, t.Access, "matura export")
	if err != nil {
		return datamap.ExportManifest{}, errors.Join(ErrExportLogin, err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	plan, err := datamap.Compile(ctx, conn, t.Map, datamap.LoginExport)
	if err != nil {
		return datamap.ExportManifest{}, errors.Join(ErrExportLogin, err)
	}
	plan.App, plan.Service = t.App.Slug, t.Access.Service
	if plan.Who.Superuser || plan.Who.BypassRLS || len(loginPowers(ctx, conn, plan, store.DataLoginExport)) > 0 {
		return datamap.ExportManifest{}, errors.Join(ErrExportLogin,
			errors.New("the export login can bypass row-level security, owns a mapped table or can write: test it again"))
	}
	if !plan.CanCount() {
		return datamap.ExportManifest{}, errors.Join(ErrExportLogin, errors.New("the map does not fit the database"))
	}
	zw := zip.NewWriter(w)
	sink := func(name string) (io.WriteCloser, error) {
		f, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now().UTC()})
		return zipEntry{f}, err
	}
	man, err := plan.Export(ctx, conn, tenant, datamap.ExportOptions{Options: datamap.Options{Runner: "matura"},
		MaxBytes: maxBytes}, sink)
	if err != nil {
		return man, err
	}
	return man, zw.Close()
}
