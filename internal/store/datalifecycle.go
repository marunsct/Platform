// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
)

// The data lifecycle of an app (ADR 0012 §5 to §7, package W6): the read-only login an operator registers so that
// Matura can count an organisation's rows in the app's own database, an operator's approval of a data map, and the
// organisation-facing view of what an app holds. Runs and the hold are in datarun.go.

// Purposes of a registered login.
const (
	DataLoginCheck  = "check"  // plan, check: SELECT on key columns only
	DataLoginDelete = "delete" // the above and DELETE (W5, W7)
	// DataLoginExport reads every column of the mapped tables but the secret ones, and writes nothing (W10).
	DataLoginExport = "export"
)

// DataLogin is a registered login as the API shows it: the address is the operator's, the password is never returned.
type DataLogin struct {
	ID          uuid.UUID       `json:"id"`
	Service     string          `json:"service"`
	Purpose     string          `json:"purpose"`
	Host        string          `json:"host"`
	Port        int             `json:"port"`
	Database    string          `json:"database"`
	Username    string          `json:"username"`
	Fingerprint string          `json:"secret_fingerprint"`
	SSLMode     string          `json:"sslmode"`
	Status      string          `json:"status"` // untested, ok or failing
	TestedAt    *time.Time      `json:"tested_at"`
	TestResult  json.RawMessage `json:"test_result"`
	// ProvenAt is when a run with this login last counted a row where row-level security applies to it, for the map
	// with ProvenHash (ADR 0012 §4.5): the proof that a zero count means zero.
	ProvenAt   *time.Time `json:"proven_at"`
	ProvenHash *string    `json:"proven_hash"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

const dataLoginCols = `id, service, purpose, host, port, database_name, username, secret_fingerprint, sslmode, status,
	tested_at, test_result, proven_at, proven_hash, created_at, updated_at`

func scanDataLogin(row pgx.Row) (DataLogin, error) {
	var l DataLogin
	err := row.Scan(&l.ID, &l.Service, &l.Purpose, &l.Host, &l.Port, &l.Database, &l.Username, &l.Fingerprint,
		&l.SSLMode, &l.Status, &l.TestedAt, &l.TestResult, &l.ProvenAt, &l.ProvenHash, &l.CreatedAt, &l.UpdatedAt)
	return l, mapErr(err)
}

// NewDataLogin is a login to register.
type NewDataLogin struct {
	Host     string
	Port     int
	Database string
	Username string
	Password string
	SSLMode  string
}

var dataSSLModes = []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"}

func (in *NewDataLogin) validate() error {
	if !hostRE.MatchString(in.Host) {
		return invalid("host must be a host name or IP address")
	}
	if err := CheckDataAddress(in.Host); err != nil {
		return err
	}
	if in.Port == 0 {
		in.Port = 5432
	}
	if in.Port < 1 || in.Port > 65535 {
		return invalid("port must be between 1 and 65535")
	}
	for _, f := range []struct{ name, v string }{{"database", in.Database}, {"username", in.Username}} {
		if f.v == "" || len(f.v) > 63 || strings.ContainsFunc(f.v, unicode.IsControl) {
			return invalid("%s must be 1 to 63 characters, with no control character", f.name)
		}
	}
	if in.Password == "" || len(in.Password) > 256 {
		return invalid("password is required (at most 256 characters)")
	}
	if in.SSLMode == "" {
		in.SSLMode = "require"
	}
	for _, m := range dataSSLModes {
		if in.SSLMode == m {
			return nil
		}
	}
	return invalid("sslmode must be one of %s", strings.Join(dataSSLModes, ", "))
}

// A registered address is an operator's entry, like a service instance's, and is usually on a private network beside
// the app: it is not put through the rules for addresses a tenant supplies (technical specification §9.5), which would
// refuse it. Addresses that only a cloud's metadata service or a link-local neighbour answers on are refused always.
var dataRefusedNets = []netip.Prefix{
	netip.MustParsePrefix("169.254.0.0/16"),   // link-local, and AWS, GCP, Azure and Oracle metadata at 169.254.169.254
	netip.MustParsePrefix("fe80::/10"),        // IPv6 link-local
	netip.MustParsePrefix("fd00:ec2::/32"),    // AWS's IPv6 metadata and DNS
	netip.MustParsePrefix("100.100.100.0/24"), // Alibaba's metadata
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("224.0.0.0/4"), // multicast
	netip.MustParsePrefix("ff00::/8"),
}

// CheckDataAddress refuses a host that is an address of the kinds above, or a well-known metadata name. A host name
// is looked at again, by the address it resolves to, when a connection is made (CheckDataIP).
func CheckDataAddress(host string) error {
	h := strings.Trim(host, "[]")
	if ip, err := netip.ParseAddr(h); err == nil {
		return CheckDataIP(ip)
	}
	switch strings.ToLower(strings.TrimSuffix(h, ".")) {
	case "metadata.google.internal", "metadata", "instance-data":
		return invalid("host %q is a cloud metadata address, which a data login may not use", host)
	}
	return nil
}

// CheckDataIP refuses an address that no data login may use.
func CheckDataIP(ip netip.Addr) error {
	ip = ip.Unmap()
	if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
		return invalid("address %s is a link-local, metadata, multicast or unspecified address, which a data login may not use", ip)
	}
	for _, p := range dataRefusedNets {
		if p.Contains(ip) {
			return invalid("address %s is a link-local, metadata, multicast or unspecified address, which a data login may not use", ip)
		}
	}
	return nil
}

// CheckDataNetIP is CheckDataIP for a net.IP.
func CheckDataNetIP(ip net.IP) error {
	a, ok := netip.AddrFromSlice(ip)
	if !ok {
		return invalid("address is not an IP address")
	}
	return CheckDataIP(a)
}

func dataLoginAAD(id uuid.UUID) string { return "app_data_login:" + id.String() }

var dataPurposes = map[string]bool{DataLoginCheck: true, DataLoginDelete: true, DataLoginExport: true}

// appWithMap is the app and the service's map in its manifest; the service must have one (422 otherwise).
func appWithMap(ctx context.Context, tx pgx.Tx, slug, service string) (App, *datamap.Map, error) {
	app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1`, slug))
	if err != nil {
		return app, nil, err
	}
	if app.Manifest.Data == nil || app.Manifest.Data.Services[service] == nil {
		return app, nil, invalid("the manifest of %s has no data map for the service %q (ADR 0012): declare one first",
			slug, service)
	}
	return app, app.Manifest.Data.Services[service], nil
}

// PutDataLogin registers a login for an app's database, or replaces the one of this purpose (an operator). The
// password is sealed with the key manager; only its fingerprint is ever shown. The login is untested: nothing uses it
// as a proof until a test saw rows.
func (s *Store) PutDataLogin(ctx context.Context, sc Scope, km secrets.KeyManager, appSlug, service, purpose string,
	createdBy uuid.UUID, in NewDataLogin) (DataLogin, error) {
	if !dataPurposes[purpose] {
		return DataLogin{}, invalid("purpose must be check, delete or export")
	}
	if err := in.validate(); err != nil {
		return DataLogin{}, err
	}
	var out DataLogin
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		app, _, err := appWithMap(ctx, tx, appSlug, service)
		if err != nil {
			return err
		}
		var id uuid.UUID
		existed := true
		err = tx.QueryRow(ctx, `SELECT id FROM app_data_login WHERE app_id = $1 AND service = $2 AND purpose = $3
			FOR UPDATE`, app.ID, service, purpose).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			id, existed = ids.New(), false
		} else if err != nil {
			return err
		}
		sealed, err := km.Seal([]byte(in.Password), dataLoginAAD(id))
		if err != nil {
			return err
		}
		fp := km.Fingerprint([]byte(in.Password))
		// a new password, address or database is a different login: nothing proven for the old one carries over
		out, err = scanDataLogin(tx.QueryRow(ctx, `INSERT INTO app_data_login (id, app_id, service, purpose, host, port,
				database_name, username, secret, secret_fingerprint, sslmode, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			ON CONFLICT (app_id, service, purpose) DO UPDATE SET host = EXCLUDED.host, port = EXCLUDED.port,
				database_name = EXCLUDED.database_name, username = EXCLUDED.username, secret = EXCLUDED.secret,
				secret_fingerprint = EXCLUDED.secret_fingerprint, sslmode = EXCLUDED.sslmode, status = 'untested',
				tested_at = NULL, test_result = NULL, proven_at = NULL, proven_hash = NULL, updated_at = now()
			RETURNING `+dataLoginCols, id, app.ID, service, purpose, in.Host, in.Port, in.Database, in.Username, sealed,
			fp, in.SSLMode, createdBy))
		if err != nil {
			return err
		}
		action := "registered"
		if existed {
			action = "updated"
		}
		// the fingerprint of a password a person chose stays out of the logs and their sinks: a reader could test
		// guesses against it (review L6); the API shows it to operators
		return audit(ctx, tx, uuid.Nil, "app.data_login."+action, dataLoginTarget(appSlug, service, purpose),
			map[string]any{"app": appSlug, "service": service, "purpose": purpose})
	})
	return out, err
}

func dataLoginTarget(app, service, purpose string) string {
	return "apps/" + app + "/data/" + service + "/logins/" + purpose
}

// RemoveDataLogin removes a registered login: Matura stops checking this service. It is RemoveDataLoginWith without a
// person's override: it refuses while an organisation's deletion depends on the check login.
func (s *Store) RemoveDataLogin(ctx context.Context, sc Scope, appSlug, service, purpose string) error {
	return s.RemoveDataLoginWith(ctx, sc, appSlug, service, purpose, DataLoginRemoval{})
}

// DataLoginRemoval is what a person adds to the removal of a check login that deletions depend on.
type DataLoginRemoval struct {
	// Person is true when an operator removes it from their own sign-in, not a token.
	Person bool
	Reason string
}

// LoginInUseError refuses the removal of a check login while deletions depend on it.
type LoginInUseError struct{ Deletions int }

func (e *LoginInUseError) Error() string {
	return fmt.Sprintf("%d organisations' deletions depend on this check login (they are pending, held or waiting "+
		"for a check): an operator removes it from their own sign-in, with a reason of 10 to 500 characters", e.Deletions)
}

// RemoveDataLoginWith removes a registered login. While organisations that use the app are being deleted (pending
// deletion, or retiring with this check in force), removing the check login would let their deletions finish
// unchecked: it needs a person and a reason, both written to the installation's log and to each organisation's, with
// held: true (review H4, M7). A binding whose check was in force stays held afterwards: the provisioner's next turn
// holds it with "the check login was removed", and only an operator's override with a reason finishes it.
func (s *Store) RemoveDataLoginWith(ctx context.Context, sc Scope, appSlug, service, purpose string,
	why DataLoginRemoval) error {
	if !dataPurposes[purpose] {
		return invalid("purpose must be check, delete or export")
	}
	return s.tx(ctx, sc, func(tx pgx.Tx) error {
		var appID uuid.UUID
		if err := mapErr(tx.QueryRow(ctx, `SELECT id FROM app WHERE slug = $1`, appSlug).Scan(&appID)); err != nil {
			return err
		}
		var tenants []uuid.UUID
		if purpose == DataLoginCheck {
			rows, err := tx.Query(ctx, `SELECT DISTINCT b.tenant_id FROM binding b JOIN tenant t ON t.id = b.tenant_id
				WHERE b.app_id = $1 AND b.service = $2 AND b.manager = 'app' AND b.state <> 'deleted'
					AND (t.status IN ('pending_deletion', 'deleting')
						OR (b.state = 'retiring' AND b.data_check_login IS NOT NULL))
				ORDER BY b.tenant_id`, appID, service)
			if err != nil {
				return err
			}
			if tenants, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err != nil {
				return err
			}
		}
		reason := strings.TrimSpace(why.Reason)
		if len(tenants) > 0 {
			if n := len([]rune(reason)); !why.Person || n < 10 || n > 500 {
				return &LoginInUseError{Deletions: len(tenants)}
			}
		}
		var fp string
		err := tx.QueryRow(ctx, `DELETE FROM app_data_login WHERE app_id = $1 AND service = $2 AND purpose = $3
			RETURNING secret_fingerprint`, appID, service, purpose).Scan(&fp)
		if err != nil {
			return mapErr(err)
		}
		data := map[string]any{"app": appSlug, "service": service, "purpose": purpose}
		if len(tenants) > 0 {
			data["held"], data["deletions"], data["reason"] = true, len(tenants), reason
			for _, tid := range tenants {
				if err := audit(ctx, tx, tid, "binding.data_check_removed", bindingSubject(tid, appSlug, service),
					map[string]any{"app": appSlug, "service": service, "held": true, "reason": reason}); err != nil {
					return err
				}
			}
		}
		return audit(ctx, tx, uuid.Nil, "app.data_login.removed", dataLoginTarget(appSlug, service, purpose), data)
	})
}

// DataLoginAccess is a registered login opened for use: only the provisioner and the connection test hold one.
type DataLoginAccess struct {
	ID         uuid.UUID
	Service    string
	Purpose    string
	Host       string
	Port       int
	Database   string
	Username   string
	Password   string
	SSLMode    string
	ProvenHash string // the map hash this login was last seen to read rows with, or ""
}

func openDataLogin(km secrets.KeyManager, id uuid.UUID, service, purpose, host string, port int, database, username,
	sslmode string, sealed []byte, provenHash *string) (DataLoginAccess, error) {
	pw, err := km.Open(sealed, dataLoginAAD(id))
	if err != nil {
		return DataLoginAccess{}, err
	}
	a := DataLoginAccess{ID: id, Service: service, Purpose: purpose, Host: host, Port: port, Database: database,
		Username: username, Password: string(pw), SSLMode: sslmode}
	if provenHash != nil {
		a.ProvenHash = *provenHash
	}
	return a, nil
}

// OpenDataLogin returns a registered login with its password opened, and the app's map for the service, for the
// connection test (the only caller besides the provisioner's jobs). It is never sent to a client.
func (s *Store) OpenDataLogin(ctx context.Context, sc Scope, km secrets.KeyManager, appSlug, service,
	purpose string) (DataLoginAccess, App, datamap.Map, error) {
	var out DataLoginAccess
	var app App
	var m datamap.Map
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		a, mp, err := appWithMap(ctx, tx, appSlug, service)
		if err != nil {
			return err
		}
		app, m = a, *mp
		var id uuid.UUID
		var host, db, user, sslmode string
		var port int
		var sealed []byte
		var proven *string
		err = tx.QueryRow(ctx, `SELECT id, host, port, database_name, username, sslmode, secret, proven_hash
			FROM app_data_login WHERE app_id = $1 AND service = $2 AND purpose = $3`, a.ID, service, purpose).
			Scan(&id, &host, &port, &db, &user, &sslmode, &sealed, &proven)
		if err != nil {
			return mapErr(err)
		}
		out, err = openDataLogin(km, id, service, purpose, host, port, db, user, sslmode, sealed, proven)
		return err
	})
	return out, app, m, err
}

// LiveOrganisations are up to n organisations that use the app and are not being deleted, for the registration
// test's search for a row the login can see.
func (s *Store) LiveOrganisations(ctx context.Context, sc Scope, appID uuid.UUID, n int) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT t.id FROM tenant_app ta JOIN tenant t ON t.id = ta.tenant_id
			WHERE ta.app_id = $1 AND ta.status = 'enabled' AND t.status IN ('active', 'suspended')
			ORDER BY t.created_at LIMIT $2`, appID, n)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	return out, err
}

// RecordDataLoginTest records what the connection test found: its status, its codes (never a server's own text) and,
// when the test saw rows, the map hash it was proven for.
func (s *Store) RecordDataLoginTest(ctx context.Context, sc Scope, loginID uuid.UUID, status string, result any,
	provenHash string) (DataLogin, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return DataLogin{}, err
	}
	var out DataLogin
	err = s.tx(ctx, sc, func(tx pgx.Tx) error {
		var app string
		if err := tx.QueryRow(ctx, `SELECT a.slug FROM app_data_login l JOIN app a ON a.id = l.app_id WHERE l.id = $1`,
			loginID).Scan(&app); err != nil {
			return mapErr(err)
		}
		out, err = scanDataLogin(tx.QueryRow(ctx, `UPDATE app_data_login SET status = $2, tested_at = now(),
			test_result = $3, proven_at = CASE WHEN $4 <> '' THEN now() ELSE proven_at END,
			proven_hash = CASE WHEN $4 <> '' THEN $4 ELSE proven_hash END
			WHERE id = $1 RETURNING `+dataLoginCols, loginID, status, raw, provenHash))
		if err != nil {
			return err
		}
		return audit(ctx, tx, uuid.Nil, "app.data_login.tested", dataLoginTarget(app, out.Service, out.Purpose),
			map[string]any{"app": app, "service": out.Service, "purpose": out.Purpose,
				"secret_fingerprint": out.Fingerprint, "status": status, "result": json.RawMessage(raw)})
	})
	return out, err
}

// --- approval ------------------------------------------------------------------------------------------------------

// DataApproval is an operator's approval of one service's map, by its hash.
type DataApproval struct {
	Service    string    `json:"service"`
	MapHash    string    `json:"map_hash"`
	ApprovedBy uuid.UUID `json:"approved_by"`
	ApprovedAt time.Time `json:"approved_at"`
}

// ApproveDataMap records that a person approved the map with this hash for what Matura deletes by it. The hash must be
// the current one (409 otherwise: the manifest changed since the page was shown). A change of the map removes the
// approval (applying a manifest does that).
func (s *Store) ApproveDataMap(ctx context.Context, sc Scope, appSlug, service, hash string,
	by uuid.UUID) (DataApproval, error) {
	var out DataApproval
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		app, m, err := appWithMap(ctx, tx, appSlug, service)
		if err != nil {
			return err
		}
		if now := m.Hash(); hash != now {
			return conflictf("the data map of %s changed since you saw it (its hash is now %s); read it again and "+
				"approve what is there", service, now)
		}
		err = tx.QueryRow(ctx, `INSERT INTO app_data_map_approval (app_id, service, map_hash, approved_by)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (app_id, service) DO UPDATE SET map_hash = EXCLUDED.map_hash,
				approved_by = EXCLUDED.approved_by, approved_at = now()
			RETURNING service, map_hash, approved_by, approved_at`, app.ID, service, hash, by).
			Scan(&out.Service, &out.MapHash, &out.ApprovedBy, &out.ApprovedAt)
		if err != nil {
			return err
		}
		return audit(ctx, tx, uuid.Nil, "app.data_map.approved", "apps/"+appSlug+"/data/"+service,
			map[string]any{"app": appSlug, "service": service, "hash": hash})
	})
	return out, err
}

// dropApprovalsOnChange removes the approval of every service whose map an apply changes or removes.
func dropApprovalsOnChange(ctx context.Context, tx pgx.Tx, appID uuid.UUID, changes []DataMapChange) error {
	for _, c := range changes {
		if _, err := tx.Exec(ctx, `DELETE FROM app_data_map_approval WHERE app_id = $1 AND service = $2`,
			appID, c.Service); err != nil {
			return err
		}
	}
	return nil
}

// auditMapChangeDuringDeletions writes binding.data_map_changed to the log of each organisation whose deletion of this
// app's data is under way (pending, or retiring and not finished) when an apply changes or removes the map of a
// service.
func auditMapChangeDuringDeletions(ctx context.Context, tx pgx.Tx, appID uuid.UUID, slug string,
	changes []DataMapChange) error {
	for _, c := range changes {
		if c.Action == "added" {
			continue
		}
		rows, err := tx.Query(ctx, `SELECT DISTINCT b.tenant_id FROM binding b JOIN tenant t ON t.id = b.tenant_id
			WHERE b.app_id = $1 AND b.service = $2 AND b.manager = 'app' AND b.state <> 'deleted'
				AND t.status IN ('pending_deletion', 'deleting') ORDER BY b.tenant_id`, appID, c.Service)
		if err != nil {
			return err
		}
		tenants, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, tid := range tenants {
			if err := audit(ctx, tx, tid, "binding.data_map_changed", bindingSubject(tid, slug, c.Service),
				map[string]any{"app": slug, "service": c.Service, "action": c.Action, "old_hash": c.OldHash,
					"new_hash": c.NewHash, "tables_removed": c.TablesRemoved}); err != nil {
				return err
			}
		}
	}
	return nil
}

// --- what an app holds, for operators ---------------------------------------------------------------------------

// DataService is one service's map with what operators decide about it.
type DataService struct {
	Service  string        `json:"service"`
	Hash     string        `json:"hash"`
	By       string        `json:"delete_by"`
	Tables   int           `json:"tables"`
	Map      *datamap.Map  `json:"map"`
	Approval *DataApproval `json:"approval"`
	// Approved is true when the approval is for the map as it is now.
	Approved bool        `json:"approved"`
	Logins   []DataLogin `json:"logins"`
}

// AppData is what an app declared it holds (ADR 0012 §3) and what operators did about it.
type AppData struct {
	App      string            `json:"app"`
	Declared bool              `json:"declared"`
	Services []DataService     `json:"services"`
	Outside  []datamap.Outside `json:"outside"`
}

// AppDataInfo is the app's data maps, approvals and logins (operators). Passwords are never part of it.
func (s *Store) AppDataInfo(ctx context.Context, sc Scope, appSlug string) (AppData, error) {
	out := AppData{App: appSlug, Services: []DataService{}, Outside: []datamap.Outside{}}
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1`, appSlug))
		if err != nil {
			return err
		}
		d := app.Manifest.Data
		if d == nil {
			return nil
		}
		out.Declared = true
		out.Outside = append(out.Outside, d.Outside...)
		approvals := map[string]DataApproval{}
		rows, err := tx.Query(ctx, `SELECT service, map_hash, approved_by, approved_at FROM app_data_map_approval
			WHERE app_id = $1`, app.ID)
		if err != nil {
			return err
		}
		as, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (DataApproval, error) {
			var a DataApproval
			return a, r.Scan(&a.Service, &a.MapHash, &a.ApprovedBy, &a.ApprovedAt)
		})
		if err != nil {
			return err
		}
		for _, a := range as {
			approvals[a.Service] = a
		}
		rows, err = tx.Query(ctx, `SELECT `+dataLoginCols+` FROM app_data_login WHERE app_id = $1
			ORDER BY service, purpose`, app.ID)
		if err != nil {
			return err
		}
		logins, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (DataLogin, error) { return scanDataLogin(r) })
		if err != nil {
			return err
		}
		for _, name := range sortedKeys(d.Services) {
			m := d.Services[name]
			svc := DataService{Service: name, Hash: m.Hash(), By: m.Delete.By, Tables: len(m.Tables), Map: m,
				Logins: []DataLogin{}}
			if a, ok := approvals[name]; ok {
				a := a
				svc.Approval, svc.Approved = &a, a.MapHash == svc.Hash
			}
			for _, l := range logins {
				if l.Service == name {
					svc.Logins = append(svc.Logins, l)
				}
			}
			out.Services = append(out.Services, svc)
		}
		return nil
	})
	return out, err
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// a small set: insertion sort keeps the file's imports short
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// AppMapView is the map of the calling app's service, its hash and whether an operator approved it: what the agent
// beside the app runs (ADR 0012 §7.2).
type AppMapView struct {
	Service  string       `json:"service"`
	Hash     string       `json:"hash"`
	By       string       `json:"delete_by"`
	Approved bool         `json:"approved"`
	Map      *datamap.Map `json:"map"`
}

// AppMaps are the app's own data maps with their hashes and approvals (the app's credentials).
func (s *Store) AppMaps(ctx context.Context, app App) ([]AppMapView, error) {
	out := []AppMapView{}
	if app.Manifest.Data == nil {
		return out, nil
	}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		approved := map[string]string{}
		rows, err := tx.Query(ctx, `SELECT service, map_hash FROM app_data_map_approval WHERE app_id = $1`, app.ID)
		if err != nil {
			return err
		}
		var svc, hash string
		if _, err := pgx.ForEachRow(rows, []any{&svc, &hash}, func() error { approved[svc] = hash; return nil }); err != nil {
			return err
		}
		for _, name := range sortedKeys(app.Manifest.Data.Services) {
			m := app.Manifest.Data.Services[name]
			h := m.Hash()
			out = append(out, AppMapView{Service: name, Hash: h, By: m.Delete.By, Approved: approved[name] == h, Map: m})
		}
		return nil
	})
	return out, err
}

// --- what an organisation is shown ---------------------------------------------------------------------------------

// OrgDataLine is one service's lines for an organisation (ADR 0012 §9): who deletes, whether Matura counts, what is
// kept, what is deleted outside the database. No host, no login, no error text.
type OrgDataLine struct {
	Service string `json:"service"`
	// DeleteBy is app, matura or agent.
	DeleteBy string `json:"delete_by"`
	Tables   int    `json:"tables"`
	// Checked is true when a check login is registered and passed its test: Matura counts the rows afterwards.
	Checked bool `json:"checked"`
	// Files, Objects and Keys say what else the app holds, by the names the app gave.
	Files   []string `json:"files,omitempty"`
	Objects []string `json:"objects,omitempty"`
	Keys    []string `json:"keys,omitempty"`
	// Kept are the tables whose rows stay, and why.
	Kept      []OrgDataKept `json:"kept,omitempty"`
	LastCheck *DataCheck    `json:"last_check"`
}

// OrgDataKept is something the deletion leaves, as the app says.
type OrgDataKept struct {
	Table  string `json:"table"`
	Reason string `json:"reason"`
}

// OrgData is what an organisation is shown about an app's data.
type OrgData struct {
	App      string            `json:"app"`
	Declared bool              `json:"declared"`
	Services []OrgDataLine     `json:"services"`
	Outside  []datamap.Outside `json:"outside"`
	// Isolation is how the app keeps organisations apart, with its evidence and date (isolationlevel.go); filled by the
	// API, which reads the installation's evidence.
	Isolation *PublicLevel `json:"isolation,omitempty"`
	// Integration is the profile the app declares (ADR 0011), in words; absent when it declares none. It is the app's
	// own statement and does not change Isolation.
	Integration *IntegrationView `json:"integration,omitempty"`
}

// TenantAppData builds the lines an organisation's admins are shown about one app (sc is the tenant's).
func (s *Store) TenantAppData(ctx context.Context, sc Scope, tenantID uuid.UUID, appSlug string) (OrgData, error) {
	out := OrgData{App: appSlug, Services: []OrgDataLine{}, Outside: []datamap.Outside{}}
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1`, appSlug))
		if err != nil {
			return err
		}
		var uses bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM binding WHERE tenant_id = $1 AND app_id = $2)`,
			tenantID, app.ID).Scan(&uses); err != nil {
			return err
		}
		if !uses { // an organisation that never used the app is shown nothing of it
			return ErrNotFound
		}
		out.Integration = app.Manifest.IntegrationView()
		d := app.Manifest.Data
		if d == nil {
			return nil
		}
		out.Declared = true
		out.Outside = append(out.Outside, d.Outside...)
		for _, name := range sortedKeys(d.Services) {
			m := d.Services[name]
			line := OrgDataLine{Service: name, DeleteBy: m.Delete.By, Tables: len(m.Tables)}
			for _, f := range m.Files {
				line.Files = append(line.Files, f.Root)
			}
			for _, o := range m.Objects {
				line.Objects = append(line.Objects, o.Store)
			}
			for _, k := range m.Keys {
				line.Keys = append(line.Keys, k.Store)
			}
			for _, sh := range m.Shared {
				if sh.Column != "" {
					line.Kept = append(line.Kept, OrgDataKept{Table: sh.Name, Reason: sh.Reason})
				}
			}
			for _, t := range m.Tables {
				if t.Keep != nil {
					line.Kept = append(line.Kept, OrgDataKept{Table: t.Name,
						Reason: fmt.Sprintf("rows where %s is one of %s", t.Keep.Column, strings.Join(t.Keep.In, ", "))})
				}
			}
			var b Binding
			b, err = scanBinding(tx.QueryRow(ctx, `SELECT `+bindingCols+` FROM binding
				WHERE tenant_id = $1 AND app_id = $2 AND service = $3`, tenantID, app.ID, name))
			if err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
			if err == nil {
				checks, err := latestChecks(ctx, tx, []uuid.UUID{b.ID})
				if err != nil {
					return err
				}
				line.LastCheck = checks[b.ID]
			}
			out.Services = append(out.Services, line)
		}
		return nil
	})
	if err != nil || !out.Declared {
		return out, err
	}
	// whether a tested check login is registered: the logins are the operators' (row-level security), so this is
	// read in an operator's scope, after the organisation's own read above has shown that it uses the app; only the
	// service names come back, never an address (review M3)
	var checked []string
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT l.service FROM app_data_login l JOIN app a ON a.id = l.app_id
			WHERE a.slug = $1 AND l.purpose = 'check' AND l.status = 'ok'`, appSlug)
		if err != nil {
			return err
		}
		checked, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	for i := range out.Services {
		out.Services[i].Checked = slices.Contains(checked, out.Services[i].Service)
	}
	return out, err
}

// validDataRole is the rule for the role name in printed grants: one identifier, no quote.
var validDataRole = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// ValidDataRole says whether name may be the role of printed grants.
func ValidDataRole(name string) bool { return validDataRole.MatchString(name) }

// DataMapOf is the map of an app's service (422 when the manifest declares none).
func (s *Store) DataMapOf(ctx context.Context, sc Scope, appSlug, service string) (datamap.Map, error) {
	var out datamap.Map
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		_, m, err := appWithMap(ctx, tx, appSlug, service)
		if err == nil {
			out = *m
		}
		return err
	})
	return out, err
}
