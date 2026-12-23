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
	// ApprovedHash is the map an operator approved; an export reads by no other. Empty for a link to the app's own
	// export, for which Matura reads nothing.
	ApprovedHash string
	// OwnStorage is true when the organisation's rows are kept apart from the other organisations' (a schema, database
	// or instance of its own), where the registered login may not reach: finding none then says nothing.
	OwnStorage bool
}

// ErrNoExportLogin says that no tested export login is registered for the service: the operator has not set up
// exporting this app's data.
var ErrNoExportLogin = errors.New("exporting this app's data is not set up")

// ErrExportUnapproved says that no operator approved the service's data map.
var ErrExportUnapproved = errors.New("no operator approved this app's data map")

// ErrExportMapChanged says that the data map is not the one an operator approved.
var ErrExportMapChanged = errors.New("this app's data map changed since an operator approved it")

// DataExportTarget finds what an export of the organisation's rows of an app service needs. The organisation must use
// the app (a binding of the service exists), so that a member of one organisation can never name another's. When the
// map links to the app's own export it needs no login: the target carries the map and no access. Otherwise the map must
// be the one an operator approved, as for a deletion (ErrExportUnapproved, ErrExportMapChanged), because the map alone
// says which rows are the organisation's; and it needs a tested export login (ErrNoExportLogin).
func (s *Store) DataExportTarget(ctx context.Context, sc Scope, km secrets.KeyManager, tenantID uuid.UUID, appSlug,
	service string) (ExportTarget, error) {
	var out ExportTarget
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1`, appSlug))
		if err != nil {
			return err
		}
		var uses bool
		if err := tx.QueryRow(ctx, `SELECT count(*) > 0, coalesce(bool_or(mode <> 'shared' OR dedicated), false)
			FROM binding WHERE tenant_id = $1 AND app_id = $2 AND service = $3`, tenantID, app.ID, service).
			Scan(&uses, &out.OwnStorage); err != nil {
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
	// the approval and the login are the installation's, not the organisation's: read them as the installation, after
	// the organisation's right to ask was settled above
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT map_hash FROM app_data_map_approval WHERE app_id = $1 AND service = $2`,
			out.App.ID, service).Scan(&out.ApprovedHash)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrExportUnapproved
		case err != nil:
			return err
		case out.ApprovedHash != out.Map.Hash():
			return ErrExportMapChanged
		}
		var id uuid.UUID
		var host, db, user, sslmode, status string
		var port int
		var sealed []byte
		err = tx.QueryRow(ctx, `SELECT id, host, port, database_name, username, sslmode, secret, status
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

// ExportRefused is an export that was asked for and not handed out: a code, never what a server said.
type ExportRefused struct {
	App     string `json:"app"`
	Service string `json:"service"`
	Code    string `json:"code"`
}

// RecordDataExportRefused writes an export that was refused or failed to the organisation's audit log.
func (s *Store) RecordDataExportRefused(ctx context.Context, sc Scope, tenantID uuid.UUID, no ExportRefused) error {
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		return audit(ctx, tx, tenantID, "app.data.export_refused", "tenants/"+tenantID.String()+"/apps/"+no.App+
			"/data/"+no.Service, no)
	})
}
