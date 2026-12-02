// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
)

// The isolation check's runs (ADR 0012 §8, packages V4 and V5). A run is a data_run of kind isolation with no
// organisation and no binding: one per app and service, made with the registered check login, read-only. The
// provisioner makes one for every app and service that has a map and a login, once in a period that an operator sets,
// never two at a time for one service, and again at once when the map's hash changes.

const (
	// DefaultIsolationEvery is how often the isolation check runs for each app and service.
	DefaultIsolationEvery = 24 * time.Hour
	// isolationRetention is how long a finished isolation run is kept; the latest of each service is kept longer.
	isolationRetention = 400 * 24 * time.Hour
	// isolationRetry is the longest wait before a check that could not be made is tried again.
	isolationRetry = time.Hour
	// IsolationFreshness is how old a passing run may be and still count as the evidence of "database-enforced".
	IsolationFreshness = 30 * 24 * time.Hour
	// isolationSample is how many live organisations the function check may use.
	isolationSample = 20
)

// isolationJitter spreads the services over the period: each one's next run is due between 90 and 110 per cent of the
// period after its last, by a fixed share of its own name, so that a restart or a change of the period does not start
// them all in the same minute.
func isolationJitter(appID uuid.UUID, service string) float64 {
	h := fnv.New32a()
	h.Write(appID[:])
	h.Write([]byte(service))
	return 0.9 + 0.2*float64(h.Sum32()%1000)/1000
}

// isolationDue says whether a service's check is due: it never ran, the map changed, or the period has passed. A check
// that could not be made is tried again after an hour at the latest.
func isolationDue(appID uuid.UUID, service string, last *time.Time, lastResult, lastHash, hash string, now time.Time,
	every time.Duration) bool {
	if last == nil || lastHash != hash {
		return true
	}
	wait := time.Duration(float64(every) * isolationJitter(appID, service))
	if lastResult == datamap.ResultFailed {
		wait = min(wait, isolationRetry)
	}
	return !last.Add(wait).After(now)
}

// NextIsolationJob takes the next isolation check that is due and marks it running, or answers ErrNotFound. First an
// operator's queued run, then the services whose period has passed or whose map changed (every <= 0: only queued
// runs). A service with a queued or running check is never taken again.
func (s *Store) NextIsolationJob(ctx context.Context, km secrets.KeyManager, every time.Duration) (DataJob, error) {
	var j DataJob
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var runID, appID uuid.UUID
		var service string
		err := tx.QueryRow(ctx, `SELECT id, app_id, service FROM data_run
			WHERE state = 'queued' AND kind = 'isolation' ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED`).
			Scan(&runID, &appID, &service)
		switch {
		case err == nil:
		case errors.Is(err, pgx.ErrNoRows):
			if every <= 0 {
				return ErrNotFound
			}
			appID, service, err = dueIsolation(ctx, tx, every)
			if err != nil {
				return err
			}
			runID = ids.New()
			if _, err := tx.Exec(ctx, `INSERT INTO data_run (id, app_id, service, kind, state, runner, actor, started_at,
					heartbeat_at, attempts)
				VALUES ($1, $2, $3, 'isolation', 'running', 'matura',
					'{"kind":"system","id":"00000000-0000-0000-0000-000000000000"}', now(), now(), 1)`,
				runID, appID, service); err != nil {
				return err
			}
		default:
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE data_run SET state = 'running', started_at = coalesce(started_at, now()),
			heartbeat_at = now(), attempts = attempts + (CASE WHEN started_at IS NULL THEN 1 ELSE 0 END)
			WHERE id = $1`, runID); err != nil {
			return err
		}
		j = DataJob{RunID: runID, Kind: datamap.KindIsolation, AppID: appID, Service: service}
		if err := fillDataJob(ctx, tx, km, &j); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT t.id FROM tenant_app ta JOIN tenant t ON t.id = ta.tenant_id
			WHERE ta.app_id = $1 AND ta.status = 'enabled' AND t.status IN ('active', 'suspended')
			ORDER BY t.created_at LIMIT $2`, appID, isolationSample)
		if err != nil {
			return err
		}
		j.Sample, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	return j, err
}

// dueIsolation finds a service whose check is due and locks its app, or answers ErrNotFound.
func dueIsolation(ctx context.Context, tx pgx.Tx, every time.Duration) (uuid.UUID, string, error) {
	rows, err := tx.Query(ctx, `SELECT a.id, l.service, a.manifest #> ARRAY['data', 'services', l.service],
			lr.finished_at, coalesce(lr.result, ''), coalesce(lr.map_hash, '')
		FROM app a JOIN app_data_login l ON l.app_id = a.id AND l.purpose = 'check' AND l.status = 'ok'
		LEFT JOIN LATERAL (SELECT r.finished_at, r.result, r.map_hash FROM data_run r
			WHERE r.app_id = a.id AND r.service = l.service AND r.kind = 'isolation'
				AND r.state IN ('succeeded', 'failed') ORDER BY r.finished_at DESC, r.id DESC LIMIT 1) lr ON true
		WHERE a.status = 'active' AND jsonb_typeof(a.manifest #> ARRAY['data', 'services', l.service]) = 'object'
			AND NOT EXISTS (SELECT 1 FROM data_run r WHERE r.app_id = a.id AND r.service = l.service
				AND r.kind = 'isolation' AND r.state IN ('queued', 'running'))
		ORDER BY lr.finished_at NULLS FIRST, a.slug, l.service LIMIT 200`)
	if err != nil {
		return uuid.Nil, "", err
	}
	type cand struct {
		app     uuid.UUID
		service string
		doc     json.RawMessage
		last    *time.Time
		result  string
		hash    string
	}
	cands, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (cand, error) {
		var c cand
		return c, r.Scan(&c.app, &c.service, &c.doc, &c.last, &c.result, &c.hash)
	})
	if err != nil {
		return uuid.Nil, "", err
	}
	now := time.Now()
	for _, c := range cands {
		var m datamap.Map
		if json.Unmarshal(c.doc, &m) != nil {
			continue
		}
		if !isolationDue(c.app, c.service, c.last, c.result, c.hash, m.Hash(), now, every) {
			continue
		}
		// the app's row serialises the takers of one service's check: another replica sees the run we are about to add
		if _, err := tx.Exec(ctx, `SELECT 1 FROM app WHERE id = $1 FOR UPDATE`, c.app); err != nil {
			return uuid.Nil, "", err
		}
		var busy bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM data_run WHERE app_id = $1 AND service = $2
			AND kind = 'isolation' AND state IN ('queued', 'running'))`, c.app, c.service).Scan(&busy); err != nil {
			return uuid.Nil, "", err
		}
		if !busy {
			return c.app, c.service, nil
		}
	}
	return uuid.Nil, "", ErrNotFound
}

// QueueIsolationRun queues an isolation check of an app's service for the provisioner (operators). The service needs
// a data map and a registered check login. A check that is already waiting or running is returned instead of a second.
func (s *Store) QueueIsolationRun(ctx context.Context, sc Scope, appSlug, service string) (DataRun, error) {
	var out DataRun
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		var appID uuid.UUID
		if err := mapErr(tx.QueryRow(ctx, `SELECT id FROM app WHERE slug = $1 FOR UPDATE`, appSlug).Scan(&appID)); err != nil {
			return err
		}
		ok, err := checksService(ctx, tx, appID, service)
		if err != nil {
			return err
		}
		if !ok {
			return conflictf("the service %q has no data map or no registered check login: register one first "+
				"(PUT /admin/v1/apps/%s/data/%s/logins/check)", service, appSlug, service)
		}
		r, err := scanDataRun(tx.QueryRow(ctx, dataRunSelect(false)+` WHERE r.app_id = $1 AND r.service = $2
			AND r.kind = 'isolation' AND r.state IN ('queued', 'running') ORDER BY r.created_at DESC LIMIT 1`,
			appID, service), false)
		if err == nil {
			out = r
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO data_run (id, app_id, service, kind, runner, actor)
			VALUES ($1, $2, $3, 'isolation', 'matura', $4)`, id, appID, service, runActor(ctx)); err != nil {
			return err
		}
		out, err = scanDataRun(tx.QueryRow(ctx, dataRunSelect(false)+` WHERE r.id = $1`, id), false)
		return err
	})
	return out, err
}

// auditIsolation writes the installation's log entry of a finished isolation run: the app, the service, the result and
// how many findings each code has. Never a row, a count of rows or a name from the app's database beyond the tables.
func auditIsolation(ctx context.Context, tx pgx.Tx, j DataJob, rep datamap.Report) error {
	counts := map[string]int{}
	var failed []string
	if rep.Isolation != nil {
		for _, c := range rep.Isolation.Checks {
			if c.Findings > 0 {
				counts[c.Code] = c.Findings
			}
			if c.Result == datamap.CheckFail {
				failed = append(failed, c.Code)
			}
		}
	}
	data := map[string]any{"app": j.AppSlug, "service": j.Service, "run_id": j.RunID, "result": rep.Result,
		"map_hash": rep.Map.Hash, "findings": counts}
	if len(failed) > 0 {
		data["failed"] = failed
	}
	if rep.Error != nil {
		data["error"] = rep.Error.Code
	}
	return audit(ctx, tx, uuid.Nil, "app.isolation_checked", "apps/"+j.AppSlug+"/data/"+j.Service+"/isolation", data)
}

// --- what the checks say -------------------------------------------------------------------------------------------

// IsolationState is the latest word on one app's service, for the metrics and the readiness control.
type IsolationState struct {
	App     string `json:"app"`
	Service string `json:"service"`
	// Result is the latest finished run's: passed, findings, unproven or failed; "" when none has finished yet.
	Result     string     `json:"result"`
	FinishedAt *time.Time `json:"finished_at"`
	// RunHash is the map hash the latest run used; MapHash the hash of the map as the manifest has it now.
	RunHash string `json:"run_hash"`
	MapHash string `json:"map_hash"`
	// LastPassedAt is when a run last passed; since is when the login was registered, for a service that never did.
	LastPassedAt *time.Time `json:"last_passed_at"`
	Since        time.Time  `json:"since"`
}

// Current says whether the latest run used the map as it is now.
func (s IsolationState) Current() bool { return s.Result != "" && s.RunHash == s.MapHash }

func isolationStates(ctx context.Context, tx pgx.Tx) ([]IsolationState, error) {
	rows, err := tx.Query(ctx, `SELECT a.slug, l.service, coalesce(lr.result, ''), lr.finished_at,
			coalesce(lr.map_hash, ''), a.manifest #> ARRAY['data', 'services', l.service], lp.finished_at, l.created_at
		FROM app a JOIN app_data_login l ON l.app_id = a.id AND l.purpose = 'check'
		LEFT JOIN LATERAL (SELECT r.finished_at, r.result, r.map_hash FROM data_run r
			WHERE r.app_id = a.id AND r.service = l.service AND r.kind = 'isolation'
				AND r.state IN ('succeeded', 'failed') ORDER BY r.finished_at DESC, r.id DESC LIMIT 1) lr ON true
		LEFT JOIN LATERAL (SELECT r.finished_at FROM data_run r WHERE r.app_id = a.id AND r.service = l.service
			AND r.kind = 'isolation' AND r.result = 'passed' ORDER BY r.finished_at DESC LIMIT 1) lp ON true
		WHERE a.status = 'active' AND jsonb_typeof(a.manifest #> ARRAY['data', 'services', l.service]) = 'object'
		ORDER BY a.slug, l.service LIMIT 500`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (IsolationState, error) {
		var st IsolationState
		var doc json.RawMessage
		if err := r.Scan(&st.App, &st.Service, &st.Result, &st.FinishedAt, &st.RunHash, &doc, &st.LastPassedAt,
			&st.Since); err != nil {
			return st, err
		}
		var m datamap.Map
		if json.Unmarshal(doc, &m) == nil {
			st.MapHash = m.Hash()
		}
		return st, nil
	})
}

// IsolationStates is the latest isolation result of every active app's service that has a map and a check login.
func (s *Store) IsolationStates(ctx context.Context) ([]IsolationState, error) {
	var out []IsolationState
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var err error
		out, err = isolationStates(ctx, tx)
		return err
	})
	return out, err
}

// mapHasDatabaseTables says whether a map names a table the database is to protect.
func mapHasDatabaseTables(m *datamap.Map) bool {
	for _, t := range m.Tables {
		if t.Protection == datamap.ProtectionRLS || (t.Protection == "" && m.Protection == datamap.ProtectionRLS) {
			return true
		}
	}
	return false
}

// IsolationException is a table the map says the app's code protects, not the database.
type IsolationException struct {
	Table  string `json:"table"`
	Reason string `json:"reason,omitempty"`
}

// IsolationService is one service's isolation evidence as operators read it (ADR 0012 §8).
type IsolationService struct {
	Service     string `json:"service"`
	MapHash     string `json:"map_hash"`
	Protection  string `json:"protection"`
	RuntimeRole string `json:"runtime_role,omitempty"`
	HasLogin    bool   `json:"has_login"`
	// Latest is the latest finished run with its report; Running the one that is queued or running, without one.
	Latest  *DataRun `json:"latest"`
	Running *DataRun `json:"running"`
	// LastVerdict is the latest run that could be made (its result is not failed), without its report: when the
	// latest could not be made, this one stands for a day.
	LastVerdict *DataRun `json:"last_verdict,omitempty"`
	// LastPassedAt is when a run last passed.
	LastPassedAt *time.Time `json:"last_passed_at"`
	// Current is true when the latest run used the map as it is now; Fresh when it is at most 30 days old.
	Current bool `json:"current"`
	Fresh   bool `json:"fresh"`
	// DatabaseEnforced is the database half of the level of the same name: the latest run passed, with the map as it is
	// now, at most 30 days ago, and the map says the database protects the service. Whether the app's requests set the
	// organisation is shown by the conformance kit, not by this check.
	DatabaseEnforced bool `json:"database_enforced"`
	// Exceptions are the tables the map says the app's code protects, which this check does not look into.
	Exceptions []IsolationException `json:"exceptions"`
}

// AppIsolation is the isolation evidence of an app.
type AppIsolation struct {
	App      string             `json:"app"`
	Declared bool               `json:"declared"`
	Services []IsolationService `json:"services"`
	// Level is the isolation level the evidence supports, with its marks and what it does not cover.
	Level *IsolationLevel `json:"level,omitempty"`
}

// AppIsolation reads the isolation evidence of every service with a map (operators), and the level the evidence
// supports (isolationlevel.go).
func (s *Store) AppIsolation(ctx context.Context, sc Scope, appSlug string) (AppIsolation, error) {
	var out AppIsolation
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1`, appSlug))
		if err != nil {
			return err
		}
		if out, err = appIsolation(ctx, tx, app); err != nil {
			return err
		}
		lv, err := levelOf(ctx, tx, app, out, nil, time.Now())
		out.Level = &lv
		return err
	})
	return out, err
}

func appIsolation(ctx context.Context, tx pgx.Tx, app App) (AppIsolation, error) {
	out := AppIsolation{App: app.Slug, Services: []IsolationService{}}
	d := app.Manifest.Data
	if d == nil {
		return out, nil
	}
	out.Declared = true
	for _, name := range sortedKeys(d.Services) {
		m := d.Services[name]
		svc := IsolationService{Service: name, MapHash: m.Hash(), Protection: m.Protection, RuntimeRole: m.RuntimeRole,
			Exceptions: []IsolationException{}}
		if m.Protection == datamap.ProtectionRLS {
			for _, t := range m.Tables {
				if t.Protection == datamap.ProtectionApp {
					svc.Exceptions = append(svc.Exceptions, IsolationException{Table: t.Name, Reason: t.Reason})
				}
			}
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_data_login WHERE app_id = $1 AND service = $2
			AND purpose = 'check')`, app.ID, name).Scan(&svc.HasLogin); err != nil {
			return out, err
		}
		if r, err := scanDataRun(tx.QueryRow(ctx, dataRunSelect(true)+` WHERE r.app_id = $1 AND r.service = $2
			AND r.kind = 'isolation' AND r.state IN ('succeeded', 'failed')
			ORDER BY r.finished_at DESC, r.id DESC LIMIT 1`, app.ID, name), true); err == nil {
			svc.Latest = &r
		} else if !errors.Is(err, ErrNotFound) {
			return out, err
		}
		if r, err := scanDataRun(tx.QueryRow(ctx, dataRunSelect(false)+` WHERE r.app_id = $1 AND r.service = $2
			AND r.kind = 'isolation' AND r.state IN ('queued', 'running') ORDER BY r.created_at DESC LIMIT 1`,
			app.ID, name), false); err == nil {
			svc.Running = &r
		} else if !errors.Is(err, ErrNotFound) {
			return out, err
		}
		if r, err := scanDataRun(tx.QueryRow(ctx, dataRunSelect(false)+` WHERE r.app_id = $1 AND r.service = $2
			AND r.kind = 'isolation' AND r.state IN ('succeeded', 'failed') AND r.result <> 'failed'
			ORDER BY r.finished_at DESC, r.id DESC LIMIT 1`, app.ID, name), false); err == nil {
			svc.LastVerdict = &r
		} else if !errors.Is(err, ErrNotFound) {
			return out, err
		}
		if err := tx.QueryRow(ctx, `SELECT max(finished_at) FROM data_run WHERE app_id = $1 AND service = $2
			AND kind = 'isolation' AND result = 'passed'`, app.ID, name).Scan(&svc.LastPassedAt); err != nil {
			return out, err
		}
		if l := svc.Latest; l != nil {
			svc.Current = l.MapHash != nil && *l.MapHash == svc.MapHash
			svc.Fresh = l.FinishedAt != nil && time.Since(*l.FinishedAt) <= IsolationFreshness
			svc.DatabaseEnforced = svc.Current && svc.Fresh && l.Result != nil && *l.Result == datamap.ResultPassed &&
				m.Protection == datamap.ProtectionRLS && mapHasDatabaseTables(m)
		}
		out.Services = append(out.Services, svc)
	}
	return out, nil
}
