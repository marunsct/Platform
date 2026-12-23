// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/secrets"
)

// Export of an organisation's rows in an app's own database (ADR 0012 §4.9, package W10). The export login is
// registered like the check login (datalifecycle.go), with the purpose export.

// ExportTarget is what an export needs: the app, the service's map and the opened export login.
type ExportTarget struct {
	App    App
	Map    datamap.Map
	Access DataLoginAccess
}

// ErrNoExportLogin says that no tested export login is registered for the service: the operator has not set up
// exporting this app's data.
var ErrNoExportLogin = errors.New("exporting this app's data is not set up")

// DataExportTarget finds what an export of the organisation's rows of an app service needs. The organisation must use
// the app (a binding of the service exists), so that a member of one organisation can never name another's. When the
// map links to the app's own export it needs no login: the target carries the map and no access. Otherwise it needs a
// tested export login (ErrNoExportLogin).
func (s *Store) DataExportTarget(ctx context.Context, sc Scope, km secrets.KeyManager, tenantID uuid.UUID, appSlug,
	service string) (ExportTarget, error) {
	var out ExportTarget
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1`, appSlug))
		if err != nil {
			return err
		}
		var uses bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM binding WHERE tenant_id = $1 AND app_id = $2
			AND service = $3)`, tenantID, app.ID, service).Scan(&uses); err != nil {
			return err
		}
		if !uses {
			return ErrNotFound
		}
		if app.Manifest.Data == nil || app.Manifest.Data.Services[service] == nil {
			return ErrNoExportLogin
		}
		out.App, out.Map = app, *app.Manifest.Data.Services[service]
		return nil
	})
	if err != nil || out.Map.ExportLink() != "" {
		return out, err
	}
	// the login is the installation's, not the organisation's: read it as the installation, after the organisation's
	// right to ask was settled above
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var id uuid.UUID
		var host, db, user, sslmode, status string
		var port int
		var sealed []byte
		err := tx.QueryRow(ctx, `SELECT id, host, port, database_name, username, sslmode, secret, status
			FROM app_data_login WHERE app_id = $1 AND service = $2 AND purpose = 'export'`, out.App.ID, service).
			Scan(&id, &host, &port, &db, &user, &sslmode, &sealed, &status)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && status != "ok") {
			return ErrNoExportLogin
		}
		if err != nil {
			return err
		}
		out.Access, err = openDataLogin(km, id, service, DataLoginExport, host, port, db, user, sslmode, sealed, nil)
		return err
	})
	return out, err
}

// ExportDone is what an export wrote to the organisation's log: names and counts, never a row.
type ExportDone struct {
	App     string `json:"app"`
	Service string `json:"service"`
	MapHash string `json:"map_hash"`
	Tables  int    `json:"tables"`
	Rows    int64  `json:"rows"`
	Bytes   int64  `json:"bytes"`
	// Link is the app's own export when the map sent the person there instead.
	Link string `json:"link,omitempty"`
}

// RecordDataExport writes an export to the organisation's audit log.
func (s *Store) RecordDataExport(ctx context.Context, sc Scope, tenantID uuid.UUID, done ExportDone) error {
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		return audit(ctx, tx, tenantID, "app.data.exported", "tenants/"+tenantID.String()+"/apps/"+done.App+"/data/"+
			done.Service, done)
	})
}
