// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
)

// Runs and the hold (ADR 0012 §5, §6, package W6). A run is a plan, a check, an app's claim or an operator's vouch,
// with the report it made. When an app claims that it deleted an organisation's data and a check login is registered,
// Matura counts before it believes the app: a binding whose count is not zero stays retiring, held, until it is.

// Runs expire 90 days after they end, except the evidence of a deletion (ADR 0012 §7.1, retention).
const dataRunRetention = 90 * 24 * time.Hour

// Hold back-off: the first repeat comes after a minute and the interval doubles up to an hour, for as long as the
// binding is retiring.
const (
	holdFirst = time.Minute
	holdMax   = time.Hour
	// a check that did not report in this long was interrupted; the next job takes the binding again
	dataJobLease = 15 * time.Minute
	// the claim of a binding is checked again at the latest after this long when a job does not come back
	dataJobRetry = 5 * time.Minute
	// the operator's vouch accepts a check no older than this
	vouchFreshness = time.Hour
)

// heldRows and heldCheck start the binding's error while its deletion is held. The first says that the app must act
// (rows remain), the second that the check could not be made, which an operator must look at.
const (
	heldRows  = "data held (rows): "
	heldCheck = "data held (check): "
)

// heldDetail is what a held binding's error says after its mark, and who must act; "" when it is not held.
func heldDetail(e *string) (detail, who string) {
	if e == nil {
		return "", ""
	}
	if d, ok := strings.CutPrefix(*e, heldRows); ok {
		return d, WaitApp
	}
	if d, ok := strings.CutPrefix(*e, heldCheck); ok {
		return d, WaitOperator
	}
	return "", ""
}

// DataRun is one plan, check, claim, vouch, deletion turn, isolation check, export or erasure.
type DataRun struct {
	ID        uuid.UUID  `json:"id"`
	TenantID  *uuid.UUID `json:"tenant_id"`
	App       string     `json:"app"`
	Service   string     `json:"service"`
	BindingID *uuid.UUID `json:"binding_id"`
	Kind      string     `json:"kind"`
	State     string     `json:"state"`
	Result    *string    `json:"result"`
	Runner    string     `json:"runner"`
	// Actor is who started it, as the audit log names them (a kind and an id); installation only.
	Actor         json.RawMessage `json:"actor,omitempty"`
	MapHash       *string         `json:"map_hash"`
	EngineVersion *string         `json:"engine_version"`
	Tables        int             `json:"tables"`
	Counted       int64           `json:"counted"`
	Deleted       int64           `json:"deleted"`
	Kept          int64           `json:"kept"`
	Remaining     int64           `json:"remaining"`
	// Report is the report of ADR 0012 §6.1: names from the map, counts and codes, no row value and no host.
	Report json.RawMessage `json:"report,omitempty"`
	// OperatorDetail names what the installation's servers said; the organisation never sees it.
	OperatorDetail json.RawMessage `json:"operator_detail,omitempty"`
	Final          bool            `json:"final"`
	Attempts       int             `json:"attempts"`
	CreatedAt      time.Time       `json:"created_at"`
	StartedAt      *time.Time      `json:"started_at"`
	FinishedAt     *time.Time      `json:"finished_at"`

	// Person is the pseudonym of the person an erase run erases (ADR 0012 §23); their id is never shown.
	Person string `json:"person,omitempty"`
	// NextAttemptAt is when an erase run that has not ended takes its next turn.
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	subjectID     *uuid.UUID
}

// HideInstallation takes off a run what only the installation's operators see.
func (r *DataRun) HideInstallation() { r.OperatorDetail, r.Actor = nil, nil }

const dataRunBase = `r.id, r.tenant_id, a.slug, r.service, r.binding_id, r.kind, r.state, r.result, r.runner, r.actor,
	r.map_hash, r.engine_version, r.tables, r.counted, r.deleted, r.kept, r.remaining, r.final, r.attempts,
	r.created_at, r.started_at, r.finished_at, r.subject_id, r.next_attempt_at`

const dataRunFrom = ` FROM data_run r JOIN app a ON a.id = r.app_id`

func dataRunDests(r *DataRun) []any {
	return []any{&r.ID, &r.TenantID, &r.App, &r.Service, &r.BindingID, &r.Kind, &r.State, &r.Result, &r.Runner,
		&r.Actor, &r.MapHash, &r.EngineVersion, &r.Tables, &r.Counted, &r.Deleted, &r.Kept, &r.Remaining, &r.Final,
		&r.Attempts, &r.CreatedAt, &r.StartedAt, &r.FinishedAt, &r.subjectID, &r.NextAttemptAt}
}

func scanDataRun(row pgx.Row, withReport bool) (DataRun, error) {
	var r DataRun
	d := dataRunDests(&r)
	if withReport {
		d = append(d, &r.Report, &r.OperatorDetail)
	}
	err := row.Scan(d...)
	if r.subjectID != nil {
		r.Person = Pseudonym(*r.subjectID)
	}
	return r, mapErr(err)
}

func dataRunSelect(withReport bool) string {
	if withReport {
		return `SELECT ` + dataRunBase + `, r.report, r.operator_detail` + dataRunFrom
	}
	return `SELECT ` + dataRunBase + dataRunFrom
}

func runActor(ctx context.Context) []byte {
	a := ActorFrom(ctx)
	b, _ := json.Marshal(map[string]any{"kind": a.Kind, "id": a.ID})
	return b
}

// DataCheck is the latest count of a binding, as the lists show it next to the binding.
type DataCheck struct {
	RunID          uuid.UUID  `json:"run_id"`
	Kind           string     `json:"kind"` // plan, check or vouch
	Result         string     `json:"result"`
	Runner         string     `json:"runner"`
	FinishedAt     *time.Time `json:"finished_at"`
	Counted        int64      `json:"counted"`
	Kept           int64      `json:"kept"`
	Remaining      int64      `json:"remaining"`
	TablesWithRows int        `json:"tables_with_rows"`
	MapHash        *string    `json:"map_hash"`
	// Overridden is true when an operator confirmed the deletion while rows were still counted.
	Overridden bool `json:"overridden,omitempty"`
}

// latestChecks reads the latest finished plan, check or vouch of each binding.
func latestChecks(ctx context.Context, tx pgx.Tx, bindings []uuid.UUID) (map[uuid.UUID]*DataCheck, error) {
	out := map[uuid.UUID]*DataCheck{}
	if len(bindings) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (binding_id) binding_id, id, kind, coalesce(result, ''), runner,
			finished_at, counted, kept, remaining, map_hash,
			(SELECT count(*) FROM jsonb_array_elements(CASE WHEN jsonb_typeof(report->'tables') = 'array'
				THEN report->'tables' ELSE '[]'::jsonb END) t WHERE (t->>'remaining')::bigint > 0),
			coalesce((report->>'held')::boolean, false)
		FROM data_run WHERE binding_id = ANY ($1) AND kind IN ('plan', 'check', 'vouch')
			AND state IN ('succeeded', 'failed')
		ORDER BY binding_id, finished_at DESC, id DESC`, bindings)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var bid uuid.UUID
		var c DataCheck
		if err := rows.Scan(&bid, &c.RunID, &c.Kind, &c.Result, &c.Runner, &c.FinishedAt, &c.Counted, &c.Kept,
			&c.Remaining, &c.MapHash, &c.TablesWithRows, &c.Overridden); err != nil {
			rows.Close()
			return nil, err
		}
		out[bid] = &c
	}
	return out, rows.Err()
}

// WithChecks adds each binding's latest count (operators and the organisation's admins read them with the bindings).
func (s *Store) WithChecks(ctx context.Context, sc Scope, tenantID uuid.UUID, bs []Binding) error {
	if len(bs) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(bs))
	for i, b := range bs {
		ids[i] = b.ID
	}
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		m, err := latestChecks(ctx, tx, ids)
		if err != nil {
			return err
		}
		for i := range bs {
			bs[i].DataCheck = m[bs[i].ID]
		}
		return nil
	})
}

// --- the app's claim -----------------------------------------------------------------------------------------------

// AppDataReport is the app's own words about what it deleted, sent with :deleted (ADR 0012 §5.1). It is shown as the
// app's, never as Matura's count.
type AppDataReport struct {
	Counts map[string]int64 `json:"counts"`
	// MapHash and Runner are sent by `matura data agent` (W8): the hash of the map it ran and who ran. Both are
	// optional; Runner is agent or app. They are kept with the claim as the app's words.
	MapHash string `json:"map_hash,omitempty"`
	Runner  string `json:"runner,omitempty"`
}

var mapHashRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ParseAppDataReport reads the report an app sends with :deleted: a null or absent report is none, and anything that is
// not {"counts": {name: whole number}} is 422.
func ParseAppDataReport(raw json.RawMessage) (*AppDataReport, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var r AppDataReport
	if err := dec.Decode(&r); err != nil {
		return nil, invalid("report must be {\"counts\": {name: whole number, ...}}")
	}
	return &r, r.Validate()
}

var reportKeyRE = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

// Validate refuses a report with more than 200 entries, a key outside the rule, or a negative value.
func (r *AppDataReport) Validate() error {
	if r == nil {
		return nil
	}
	if r.MapHash != "" && !mapHashRE.MatchString(r.MapHash) {
		return invalid("report.map_hash must be sha256: and 64 hexadecimal characters")
	}
	if r.Runner != "" && r.Runner != "app" && r.Runner != "agent" {
		return invalid("report.runner must be app or agent")
	}
	if len(r.Counts) > 200 {
		return invalid("report.counts may hold at most 200 entries")
	}
	for k, v := range r.Counts {
		if !reportKeyRE.MatchString(k) {
			return invalid("report.counts keys are 1 to 64 characters of a-z, 0-9, _, . and -")
		}
		if v < 0 {
			return invalid("report.counts values are whole numbers of zero or more")
		}
	}
	return nil
}

// checksService says whether Matura counts after a claim of this service: its manifest has a data map and an
// operator registered a check login. Without both, the app's word stands as before.
func checksService(ctx context.Context, tx pgx.Tx, appID uuid.UUID, service string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app a JOIN app_data_login l ON l.app_id = a.id
			AND l.service = $2 AND l.purpose = 'check'
		WHERE a.id = $1 AND jsonb_typeof(a.manifest #> ARRAY['data', 'services', $2]) = 'object')`,
		appID, service).Scan(&ok)
	return ok, err
}

// hasMap says whether the app's manifest has a data map for the service.
func hasMap(ctx context.Context, tx pgx.Tx, appID uuid.UUID, service string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT coalesce(jsonb_typeof(manifest #> ARRAY['data', 'services', $2]) = 'object', false)
		FROM app WHERE id = $1`, appID, service).Scan(&ok)
	return ok, err
}

// checkInForce is what decides, while an organisation's deletion lasts, how an app's claim is weighed: the hash of the
// service's data map and the check login registered when the binding retires (migration 0101). Both or neither: a
// service with a map and no login is not checked, as before. Only bindings the app manages are checked.
func checkInForce(ctx context.Context, tx pgx.Tx, b Binding) (*string, *uuid.UUID, error) {
	if b.Manager != "app" {
		return nil, nil, nil
	}
	var doc json.RawMessage
	var login *uuid.UUID
	err := tx.QueryRow(ctx, `SELECT a.manifest #> ARRAY['data', 'services', $2],
			(SELECT l.id FROM app_data_login l WHERE l.app_id = a.id AND l.service = $2 AND l.purpose = 'check')
		FROM app a WHERE a.id = $1`, b.AppID, b.Service).Scan(&doc, &login)
	if err != nil {
		return nil, nil, mapErr(err)
	}
	var m datamap.Map
	if login == nil || len(doc) == 0 || string(doc) == "null" || json.Unmarshal(doc, &m) != nil {
		return nil, nil, nil
	}
	h := m.Hash()
	return &h, login, nil
}

// bindingInForce says whether a check was in force when the binding's deletion began.
func bindingInForce(ctx context.Context, tx pgx.Tx, bindingID uuid.UUID) (bool, error) {
	var set bool
	err := tx.QueryRow(ctx, `SELECT data_check_login IS NOT NULL FROM binding WHERE id = $1`, bindingID).Scan(&set)
	return set, mapErr(err)
}

// claimBinding records the app's claim that it deleted a retiring binding's data and leaves the binding retiring: the
// provisioner counts next (ADR 0012 §5.1).
func claimBinding(ctx context.Context, tx pgx.Tx, app App, b Binding, report *AppDataReport) error {
	var repeat bool
	// an app that calls again at once (a retry) does not write a second claim
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM data_run WHERE binding_id = $1 AND kind = 'claim'
		AND created_at > now() - interval '1 minute')`, b.ID).Scan(&repeat); err != nil {
		return err
	}
	// only the first claim makes the check due at once and starts the back-off; an app that calls again (a retry loop)
	// changes neither, so that it cannot make Matura count its database at every turn (review M8)
	if _, err := tx.Exec(ctx, `UPDATE binding SET
			next_attempt_at = CASE WHEN data_deleted_at IS NULL THEN now() ELSE next_attempt_at END,
			attempts = CASE WHEN data_deleted_at IS NULL THEN 0 ELSE attempts END,
			data_deleted_at = coalesce(data_deleted_at, now())
		WHERE id = $1`, b.ID); err != nil {
		return err
	}
	if repeat {
		return nil
	}
	runner := "app" // the agent beside the app (W8) says so in its report; the claim is the app's side either way
	if report != nil && report.Runner == "agent" {
		runner = "agent"
	}
	body := map[string]any{"format": datamap.ReportFormat, "kind": datamap.KindClaim, "result": "claimed",
		"app": app.Slug, "service": b.Service, "tenant_id": b.TenantID,
		"runner": map[string]any{"by": runner}, "app_report": report}
	raw, _ := json.Marshal(body)
	var counted int64
	if report != nil {
		for _, v := range report.Counts {
			counted += v
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, state, result,
			runner, actor, counted, report, started_at, finished_at)
		VALUES ($1, $2, $3, $4, $5, 'claim', 'succeeded', 'claimed', $9, $6, $7, $8, now(), now())`,
		ids.New(), b.TenantID, app.ID, b.Service, b.ID, runActor(ctx), counted, raw, runner); err != nil {
		return err
	}
	return audit(ctx, tx, b.TenantID, "binding.data_claimed", bindingSubject(b.TenantID, app.Slug, b.Service),
		map[string]any{"app": app.Slug, "service": b.Service, "runner": runner, "counts": report})
}

// --- jobs ----------------------------------------------------------------------------------------------------------

// DataJob is one count the provisioner makes: an operator's queued plan or check, the check of a binding whose app
// claimed, or the "before" count of an organisation being deleted.
type DataJob struct {
	RunID     uuid.UUID
	Kind      string // plan, check or isolation
	TenantID  uuid.UUID
	AppID     uuid.UUID
	AppSlug   string
	Service   string
	BindingID *uuid.UUID
	Map       datamap.Map
	Login     DataLoginAccess
	// Problem is a reason the job cannot run (no login, no map): it is finished as failed without connecting.
	Problem string
	// Hold is true when the result decides the binding (a check after a claim).
	Hold bool
	// Sample are the organisations an isolation check uses to tell one organisation's rows from another's; for a
	// check, other live organisations of the app, whose rows show that the login sees a table's rows.
	Sample []uuid.UUID
	// Before are the tables of the organisation's count before its deletion, made with the same login and map; Resume
	// those of an earlier check of the binding that ran out of its time budget (datamap.Options).
	Before map[string]datamap.TableReport
	Resume map[string]datamap.TableReport
	// Approved is true when a person approved the map as it is now: a check against a map nobody approved does not
	// finish a deletion (review H4).
	Approved bool
}

// NextDataJob takes the next count that is due and marks it running, or answers ErrNotFound. Order: an operator's
// queued run, then a claimed binding whose check is due, then the "before" count of an organisation being deleted.
// A run that has not reported for a lease is finished as failed (interrupted) first.
func (s *Store) NextDataJob(ctx context.Context, km secrets.KeyManager) (DataJob, error) {
	var j DataJob
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE data_run SET state = 'failed', result = 'failed', finished_at = now(),
				expires_at = CASE WHEN kind = 'check' THEN NULL ELSE now() + make_interval(secs => $2) END,
				report = jsonb_build_object('format', $3::text, 'kind', kind, 'result', 'failed',
					'error', jsonb_build_object('code', 'interrupted'))
			WHERE state = 'running' AND kind NOT IN ('delete', 'erase')
				AND heartbeat_at < now() - make_interval(secs => $1)`,
			dataJobLease.Seconds(), dataRunRetention.Seconds(), datamap.ReportFormat); err != nil {
			return err
		}
		var runID, tenantID, appID uuid.UUID
		var bindingID *uuid.UUID
		var service, kind string
		var hold bool
		err := tx.QueryRow(ctx, `SELECT id, coalesce(tenant_id, '00000000-0000-0000-0000-000000000000'::uuid),
				app_id, service, binding_id, kind FROM data_run
			WHERE state = 'queued' AND kind IN ('plan', 'check') ORDER BY created_at LIMIT 1
			FOR UPDATE SKIP LOCKED`).Scan(&runID, &tenantID, &appID, &service, &bindingID, &kind)
		switch {
		case err == nil:
			// a check an operator asked for decides the binding too, when its app claimed
			hold = kind == datamap.KindCheck
		case errors.Is(err, pgx.ErrNoRows):
			// a claimed binding whose check is due
			// also one whose login or map went away after the deletion began with them: it is held, never forgotten
			err = tx.QueryRow(ctx, `SELECT b.id, b.tenant_id, b.app_id, b.service FROM binding b
				WHERE b.manager = 'app' AND b.state = 'retiring' AND b.data_deleted_at IS NOT NULL
					AND b.next_attempt_at <= now()
					-- a service Matura deletes itself is decided by its deletion (datadelete.go), not by a check of a
					-- claim (an older replica may have recorded one)
					AND NOT EXISTS (SELECT 1 FROM app a WHERE a.id = b.app_id AND `+deletesItself+`)
					AND (b.data_check_login IS NOT NULL
						OR (jsonb_typeof((SELECT a.manifest #> ARRAY['data', 'services', b.service]
							FROM app a WHERE a.id = b.app_id)) = 'object'
						AND EXISTS (SELECT 1 FROM app_data_login l WHERE l.app_id = b.app_id AND l.service = b.service
							AND l.purpose = 'check')))
				ORDER BY b.next_attempt_at LIMIT 1 FOR UPDATE OF b SKIP LOCKED`).
				Scan(&bindingID, &tenantID, &appID, &service)
			if err == nil {
				kind, hold = datamap.KindCheck, true
				runID = ids.New()
				if _, err := tx.Exec(ctx, `UPDATE binding SET next_attempt_at = now() + make_interval(secs => $2)
					WHERE id = $1`, bindingID, dataJobRetry.Seconds()); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind,
						state, runner, actor, started_at, heartbeat_at, attempts)
					VALUES ($1, $2, $3, $4, $5, 'check', 'running', 'matura',
						'{"kind":"system","id":"00000000-0000-0000-0000-000000000000"}', now(), now(), 1)`,
					runID, tenantID, appID, service, bindingID); err != nil {
					return err
				}
			} else if errors.Is(err, pgx.ErrNoRows) {
				// the "before" count: once for an organisation that is pending deletion or deleting
				err = tx.QueryRow(ctx, `SELECT b.id, b.tenant_id, b.app_id, b.service FROM binding b
					JOIN tenant t ON t.id = b.tenant_id
					WHERE b.manager = 'app' AND b.state IN ('provisioned', 'migrating', 'ready', 'retiring')
						AND t.status IN ('pending_deletion', 'deleting')
						AND jsonb_typeof((SELECT a.manifest #> ARRAY['data', 'services', b.service]
							FROM app a WHERE a.id = b.app_id)) = 'object'
						AND EXISTS (SELECT 1 FROM app_data_login l WHERE l.app_id = b.app_id
							AND l.service = b.service AND l.purpose = 'check')
						AND NOT EXISTS (SELECT 1 FROM data_run r WHERE r.binding_id = b.id AND r.kind = 'plan'
							AND r.runner = 'matura' AND r.created_at >= t.updated_at)
					ORDER BY t.updated_at LIMIT 1 FOR UPDATE OF b SKIP LOCKED`).
					Scan(&bindingID, &tenantID, &appID, &service)
				if err != nil {
					return mapErr(err)
				}
				kind = datamap.KindPlan
				runID = ids.New()
				if _, err := tx.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind,
						state, runner, actor, started_at, heartbeat_at, attempts)
					VALUES ($1, $2, $3, $4, $5, 'plan', 'running', 'matura',
						'{"kind":"system","id":"00000000-0000-0000-0000-000000000000"}', now(), now(), 1)`,
					runID, tenantID, appID, service, bindingID); err != nil {
					return err
				}
			} else {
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
		j = DataJob{RunID: runID, Kind: kind, TenantID: tenantID, AppID: appID, Service: service, BindingID: bindingID,
			Hold: hold}
		return fillDataJob(ctx, tx, km, &j)
	})
	return j, err
}

// fillDataJob names the app, its map and its opened check login in a job, or says in Problem why it cannot run.
func fillDataJob(ctx context.Context, tx pgx.Tx, km secrets.KeyManager, j *DataJob) error {
	appID, service := j.AppID, j.Service
	app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE id = $1`, appID))
	if err != nil {
		return err
	}
	j.AppSlug = app.Slug
	if app.Manifest.Data == nil || app.Manifest.Data.Services[service] == nil {
		j.Problem = "no-map"
		return nil
	}
	j.Map = *app.Manifest.Data.Services[service]
	var id uuid.UUID
	var host, db, user, sslmode, status string
	var port int
	var sealed []byte
	var proven *string
	err = tx.QueryRow(ctx, `SELECT id, host, port, database_name, username, sslmode, secret, proven_hash, status
			FROM app_data_login WHERE app_id = $1 AND service = $2 AND purpose = 'check'`, appID, service).
		Scan(&id, &host, &port, &db, &user, &sslmode, &sealed, &proven, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		j.Problem = "no-login"
		return nil
	}
	if err != nil {
		return err
	}
	// a login is used only once its test passed: one that was never tested, or that the test refused (a superuser,
	// an owner, one that can write), is never opened by a job (review M2)
	switch status {
	case "ok":
	case "untested":
		j.Problem = "login-not-tested"
		return nil
	default:
		j.Problem = "login-refused-by-test"
		return nil
	}
	j.Login, err = openDataLogin(km, id, service, DataLoginCheck, host, port, db, user, sslmode, sealed, proven)
	if err != nil {
		j.Problem = "login-unreadable"
		return nil
	}
	if j.Kind != datamap.KindCheck || j.BindingID == nil {
		return nil
	}
	return fillCheckEvidence(ctx, tx, j)
}

// checkSample is how many other live organisations a check may look at to show that the login sees a table's rows.
const checkSample = 10

// fillCheckEvidence gives a check what shows, table by table, that its login sees the rows (review H5): the count
// before the deletion with the same login and map, other live organisations of the app, the tables an earlier check
// that ran out of time found empty (review M6), and whether a person approved the map (review H4).
func fillCheckEvidence(ctx context.Context, tx pgx.Tx, j *DataJob) error {
	hash := j.Map.Hash()
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_data_map_approval WHERE app_id = $1 AND service = $2
		AND map_hash = $3)`, j.AppID, j.Service, hash).Scan(&j.Approved); err != nil {
		return err
	}
	tables := func(raw []byte, keep func(datamap.TableReport) bool) map[string]datamap.TableReport {
		var r datamap.Report
		if json.Unmarshal(raw, &r) != nil || r.Runner.LoginID != j.Login.ID.String() || r.Map.Hash != hash {
			return nil
		}
		out := map[string]datamap.TableReport{}
		for _, t := range r.Tables {
			if keep(t) {
				out[t.Table] = t
			}
		}
		return out
	}
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT report FROM data_run WHERE binding_id = $1 AND kind = 'plan' AND runner = 'matura'
		AND state = 'succeeded' AND map_hash = $2 ORDER BY finished_at DESC, id DESC LIMIT 1`, *j.BindingID, hash).
		Scan(&raw)
	switch {
	case err == nil:
		j.Before = tables(raw, func(t datamap.TableReport) bool { return t.Counted > 0 })
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	err = tx.QueryRow(ctx, `SELECT report FROM data_run WHERE binding_id = $1 AND kind = 'check' AND state = 'succeeded'
		AND result = 'unproven' AND map_hash = $2 AND report #>> '{error,code}' = 'budget'
		AND finished_at > now() - interval '1 day' ORDER BY finished_at DESC, id DESC LIMIT 1`, *j.BindingID, hash).
		Scan(&raw)
	switch {
	case err == nil:
		j.Resume = tables(raw, func(t datamap.TableReport) bool { return t.Remaining == 0 && !t.NotCounted })
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	rows, err := tx.Query(ctx, `SELECT t.id FROM tenant_app ta JOIN tenant t ON t.id = ta.tenant_id
		WHERE ta.app_id = $1 AND ta.status = 'enabled' AND t.status IN ('active', 'suspended') AND t.id <> $2
		ORDER BY t.created_at LIMIT $3`, j.AppID, j.TenantID, checkSample)
	if err != nil {
		return err
	}
	j.Sample, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	return err
}

// holdBackoff is how long a held binding waits for its next check, after this many tries.
func holdBackoff(attempts int) time.Duration {
	d := holdFirst
	for i := 1; i < attempts && d < holdMax; i++ {
		d *= 2
	}
	return min(d, holdMax)
}

// budgetBackoff is how long a binding waits after a check that ran out of its time budget: an hour, doubling to a day,
// so that a database too large for the budget is not scanned again every hour (review M6). The next check takes over
// what this one found empty.
const budgetMax = 24 * time.Hour

func budgetBackoff(attempts int) time.Duration {
	d := time.Hour
	for i := 1; i < attempts && d < budgetMax; i++ {
		d *= 2
	}
	return min(d, budgetMax)
}

// reportTablesWithRows counts the tables a report says still hold rows.
func reportTablesWithRows(r datamap.Report) int {
	n := 0
	for _, t := range r.Tables {
		if t.Remaining > 0 {
			n++
		}
	}
	for _, t := range r.Shared {
		if t.Remaining > 0 {
			n++
		}
	}
	for _, t := range r.Contract {
		if t.Remaining > 0 {
			n++
		}
	}
	return n
}

// holdLine is what a held binding's error says for a check's result: counts and codes, never a name of a server.
func holdLine(r datamap.Report) string {
	switch r.Result {
	case datamap.ResultRowsRemain:
		n := reportTablesWithRows(r)
		return fmt.Sprintf("%sMatura counted %d rows still held in %d tables after the app's claim; see the report",
			heldRows, r.Totals.Remaining, n)
	case datamap.ResultIncomplete:
		return heldCheck + "the data map does not cover every table of the database, so a zero count proves nothing; " +
			"see the report"
	case datamap.ResultUnapproved:
		return heldCheck + "Matura counted nothing left, against a data map no operator has approved; an operator " +
			"approves the map (or overrides the hold)"
	case datamap.ResultUnproven:
		if r.Error != nil && r.Error.Code == "budget" {
			return heldCheck + "the app's database is too large to count within the check's time budget; the next " +
				"check goes on where this one stopped; see the report"
		}
		if len(r.Runner.Unproven) > 0 {
			return fmt.Sprintf("%snothing showed that the check login sees the rows of %d tables, so a zero count "+
				"there proves nothing; see the report", heldCheck, len(r.Runner.Unproven))
		}
		return heldCheck + "the check login was not seen to read any live organisation's rows, so a zero count proves " +
			"nothing; see the report"
	}
	code := "unknown"
	if r.Error != nil {
		code = r.Error.Code
	}
	switch code {
	case "unreachable":
		return heldCheck + "the app's database could not be reached by the check login"
	case "login-refused":
		return heldCheck + "the app's database refused the check login"
	case "plan":
		return heldCheck + "the data map does not fit the app's database; see the report"
	case "no-login":
		return heldCheck + "the check login registered when the deletion began was removed; an operator registers " +
			"one again (or overrides the hold)"
	case "no-map":
		return heldCheck + "the app's data map was removed after the deletion began; an operator overrides the hold " +
			"once the data is known to be gone"
	case "login-not-tested":
		return heldCheck + "the check login has not been tested; an operator tests it"
	case "login-refused-by-test":
		return heldCheck + "the check login failed its test (it may be a superuser, own a table or be able to write); " +
			"an operator registers one that passes"
	}
	return heldCheck + "the check failed (" + code + "); see the report"
}

// capReport marshals a report, leaving out tables that count nothing when it would pass 256 KB.
func capReport(r datamap.Report) ([]byte, error) {
	raw, err := json.Marshal(r)
	if err != nil || len(raw) <= 256<<10 {
		return raw, err
	}
	keep := r.Tables[:0:0]
	for _, t := range r.Tables {
		if t.Counted != 0 || t.Deleted != 0 || t.Remaining != 0 {
			keep = append(keep, t)
		}
	}
	r.Tables = keep
	return json.Marshal(r)
}

// FinishDataRun records what a count found. For a check that decides a binding (an app's claim): verified finishes
// the binding; anything else holds it and schedules the next check. detail names what the installation's servers said,
// for operators only.
func (s *Store) FinishDataRun(ctx context.Context, j DataJob, rep datamap.Report, detail string) error {
	raw, err := capReport(rep)
	if err != nil {
		return err
	}
	var op []byte
	if detail != "" {
		op, _ = json.Marshal(map[string]string{"error": truncate(detail, 500)})
	}
	retention := dataRunRetention
	if j.Kind == datamap.KindIsolation {
		retention = isolationRetention
	}
	// a check of a binding finds nothing left against a map no person approved: it does not finish a deletion (H4)
	if j.Kind == datamap.KindCheck && j.BindingID != nil && rep.Result == datamap.ResultVerified && !j.Approved {
		rep.Result = datamap.ResultUnapproved
		if raw, err = capReport(rep); err != nil {
			return err
		}
	}
	return s.tx(ctx, Scope{Operator: true, TenantID: j.TenantID}, func(tx pgx.Tx) error {
		state := "succeeded"
		if rep.Result == datamap.ResultFailed {
			state = "failed"
		}
		tag, err := tx.Exec(ctx, `UPDATE data_run SET state = $2, result = $3, map_hash = $4, engine_version = $5,
				tables = $6, counted = $7, deleted = $8, kept = $9, remaining = $10, report = $11, operator_detail = $12,
				finished_at = now(), heartbeat_at = now(),
				expires_at = now() + make_interval(secs => $13)
			WHERE id = $1 AND state = 'running'`, j.RunID, state, rep.Result, nullable(rep.Map.Hash),
			nullable(rep.Runner.Engine), rep.Totals.Tables, rep.Totals.Counted, rep.Totals.Deleted, rep.Totals.Kept,
			rep.Totals.Remaining, raw, op, retention.Seconds())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 { // finished meanwhile (taken over as interrupted)
			return nil
		}
		if j.Kind == datamap.KindIsolation {
			return auditIsolation(ctx, tx, j, rep)
		}
		// the login that ran, by its id: one registered in its place meanwhile is not proven by it (review L1)
		if rep.Runner.SawRows && rep.Map.Hash != "" && j.Login.ID != uuid.Nil {
			if _, err := tx.Exec(ctx, `UPDATE app_data_login SET proven_at = now(), proven_hash = $2
				WHERE id = $1`, j.Login.ID, rep.Map.Hash); err != nil {
				return err
			}
		}
		if j.BindingID == nil || j.Kind != datamap.KindCheck || !j.Hold {
			return nil
		}
		return s.applyCheck(ctx, tx, j, rep)
	})
}

// applyCheck lets a finished check decide a claimed binding.
func (s *Store) applyCheck(ctx context.Context, tx pgx.Tx, j DataJob, rep datamap.Report) error {
	b, err := scanBinding(tx.QueryRow(ctx, `SELECT `+bindingCols+` FROM binding WHERE id = $1 FOR UPDATE`, *j.BindingID))
	if err != nil {
		return err
	}
	var claimed bool
	if err := tx.QueryRow(ctx, `SELECT data_deleted_at IS NOT NULL FROM binding WHERE id = $1`, b.ID).
		Scan(&claimed); err != nil {
		return err
	}
	if b.State != "retiring" || b.Manager != "app" || !claimed {
		return nil // the app did not claim, or it was finished some other way: the run is a record only
	}
	subject := bindingSubject(b.TenantID, j.AppSlug, b.Service)
	data := map[string]any{"app": j.AppSlug, "service": b.Service, "run_id": j.RunID, "result": rep.Result,
		"totals": rep.Totals, "map_hash": rep.Map.Hash}
	if err := audit(ctx, tx, b.TenantID, "binding.data_checked", subject, data); err != nil {
		return err
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return err
	}
	if rep.Result == datamap.ResultVerified {
		out, err := scanBinding(tx.QueryRow(ctx, `UPDATE binding SET state = 'deleted', error = NULL, version = $2,
			updated_at = now() WHERE id = $1 RETURNING `+bindingCols, b.ID, v))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE data_run SET final = true, expires_at = NULL WHERE id = $1`, j.RunID); err != nil {
			return err
		}
		return emitBinding(ctx, tx, "deleted", j.AppSlug, out)
	}
	var attempts int
	line := holdLine(rep)
	wasHeld := false
	if d, _ := heldDetail(b.Error); d != "" {
		wasHeld = true
	}
	if err := tx.QueryRow(ctx, `UPDATE binding SET error = $2, attempts = attempts + 1,
			next_attempt_at = now() WHERE id = $1 RETURNING attempts`, b.ID, line).Scan(&attempts); err != nil {
		return err
	}
	// updated_at stays: it is how long the binding has waited, which the alerts and the lists show
	wait := holdBackoff(attempts)
	if rep.Error != nil && rep.Error.Code == "budget" {
		wait = budgetBackoff(attempts)
	}
	if _, err := tx.Exec(ctx, `UPDATE binding SET next_attempt_at = now() + make_interval(secs => $2)
		WHERE id = $1`, b.ID, wait.Seconds()); err != nil {
		return err
	}
	if wasHeld {
		return nil
	}
	// the first hold: the app is told once, the binding's version rises and its state does not
	held := map[string]any{"app": j.AppSlug, "service": b.Service, "run_id": j.RunID, "result": rep.Result,
		"totals": rep.Totals, "tables_with_rows": reportTablesWithRows(rep), "map_hash": rep.Map.Hash}
	b.Version = v
	b.Error = &line
	if _, err := tx.Exec(ctx, `UPDATE binding SET version = $2 WHERE id = $1`, b.ID, v); err != nil {
		return err
	}
	payload := map[string]any{"binding": heldPayload(b), "run_id": j.RunID, "result": rep.Result, "totals": rep.Totals}
	if _, err := queueEvent(ctx, tx, v, b.TenantID, "binding.data_held", subject, payload); err != nil {
		return err
	}
	if err := audit(ctx, tx, b.TenantID, "binding.data_held", subject, held); err != nil {
		return err
	}
	return audit(ctx, tx, uuid.Nil, "binding.data_held", subject, held)
}

// heldPayload is the binding as the app's event shows it: the state is unchanged, and no server is named.
func heldPayload(b Binding) Binding {
	b.HideInstallation()
	return b
}

// --- an operator's runs and vouch -----------------------------------------------------------------------------------

// QueueDataRun queues a plan or a check of a binding for the provisioner (operators). The check login must be
// registered. An identical run that is already waiting is returned instead of a second.
func (s *Store) QueueDataRun(ctx context.Context, sc Scope, tenantID uuid.UUID, appSlug, service,
	kind string) (DataRun, error) {
	if kind != datamap.KindPlan && kind != datamap.KindCheck {
		return DataRun{}, invalid("kind must be plan or check: only the provisioner deletes")
	}
	var out DataRun
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1`, appSlug))
		if err != nil {
			return err
		}
		b, err := serviceBinding(ctx, tx, tenantID, app.ID, service, "FOR UPDATE")
		if err != nil {
			return err
		}
		ok, err := checksService(ctx, tx, app.ID, service)
		if err != nil {
			return err
		}
		if !ok {
			return conflictf("the service %q has no data map or no registered check login: register one first "+
				"(PUT /admin/v1/apps/%s/data/%s/logins/check)", service, appSlug, service)
		}
		out, err = queueRun(ctx, tx, app, b, kind)
		return err
	})
	return out, err
}

func queueRun(ctx context.Context, tx pgx.Tx, app App, b Binding, kind string) (DataRun, error) {
	r, err := scanDataRun(tx.QueryRow(ctx, dataRunSelect(false)+` WHERE r.binding_id = $1 AND r.kind = $2
		AND r.state IN ('queued', 'running') ORDER BY r.created_at DESC LIMIT 1`, b.ID, kind), false)
	if err == nil {
		return r, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return r, err
	}
	id := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, runner, actor)
		VALUES ($1, $2, $3, $4, $5, $6, 'matura', $7)`, id, b.TenantID, app.ID, b.Service, b.ID, kind, runActor(ctx)); err != nil {
		return r, err
	}
	return scanDataRun(tx.QueryRow(ctx, dataRunSelect(false)+` WHERE r.id = $1`, id), false)
}

// DataRunQuery filters runs.
type DataRunQuery struct {
	TenantID uuid.UUID // set with App and Service: one binding's runs
	App      string
	Service  string
	Kind     string
	State    string
	// Held lists the latest check or deletion turn of each binding whose deletion is held.
	Held bool
}

// ListDataRuns pages through runs, newest first, without their reports.
func (s *Store) ListDataRuns(ctx context.Context, sc Scope, q DataRunQuery, p Page) ([]DataRun, string, error) {
	keys, err := p.after("datarun", "tu")
	if err != nil {
		return nil, "", err
	}
	var out []DataRun
	err = s.tx(ctx, sc, func(tx pgx.Tx) error {
		sql := dataRunSelect(false) + ` WHERE ($1 = '' OR a.slug = $1) AND ($2 = '' OR r.service = $2)
			AND ($3 = '' OR r.kind = $3) AND ($4 = '' OR r.state = $4)
			AND ($5::uuid IS NULL OR r.tenant_id = $5)
			AND (NOT $6 OR EXISTS (SELECT 1 FROM binding b WHERE b.id = r.binding_id AND b.state = 'retiring'
				AND b.error LIKE 'data held%' AND r.kind IN ('check', 'delete')
				AND r.id = (SELECT x.id FROM data_run x WHERE x.binding_id = b.id AND x.kind IN ('check', 'delete')
					AND x.state IN ('succeeded', 'failed') ORDER BY x.finished_at DESC, x.id DESC LIMIT 1))
				-- an erasure is held while it waits for its next turn after one that did not end erased (W11)
				OR (r.kind = 'erase' AND r.state = 'queued' AND r.result IS NOT NULL AND r.result <> 'running')
				-- or while nobody has taken it for a day: no agent runs beside the app, or the provisioner is stuck
				OR (r.kind = 'erase' AND r.state = 'queued' AND r.result IS NULL
					AND r.created_at < now() - make_interval(secs => $10)))
			AND ($7 = '' OR (r.created_at, r.id) < ($7::timestamptz, $8::uuid))
			ORDER BY r.created_at DESC, r.id DESC LIMIT $9`
		var tid *uuid.UUID
		if q.TenantID != uuid.Nil {
			tid = &q.TenantID
		}
		rows, err := tx.Query(ctx, sql, q.App, q.Service, q.Kind, q.State, tid, q.Held, keyAt(keys, 0),
			uuidOr(keyAt(keys, 1)), p.Size()+1, eraseStale.Seconds())
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (DataRun, error) { return scanDataRun(r, false) })
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next := cut(out, p, "datarun", func(r DataRun) []string { return []string{timeKey(r.CreatedAt), r.ID.String()} })
	return out, next, nil
}

// GetDataRun reads one run with its report (the caller hides what the organisation may not see).
func (s *Store) GetDataRun(ctx context.Context, sc Scope, id uuid.UUID) (DataRun, error) {
	var out DataRun
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		var err error
		out, err = scanDataRun(tx.QueryRow(ctx, dataRunSelect(true)+` WHERE r.id = $1`, id), true)
		return err
	})
	return out, err
}

// TenantDataRun reads one run of the organisation's app, without what only operators see.
func (s *Store) TenantDataRun(ctx context.Context, sc Scope, tenantID uuid.UUID, appSlug string,
	id uuid.UUID) (DataRun, error) {
	var out DataRun
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var err error
		out, err = scanDataRun(tx.QueryRow(ctx, dataRunSelect(true)+` WHERE r.id = $1 AND r.tenant_id = $2
			AND a.slug = $3`, id, tenantID, appSlug), true)
		return err
	})
	out.HideInstallation()
	out.Report = withoutConstraint(out.Report)
	return out, err
}

// withoutConstraint takes the name of a constraint off a report's error. A constraint is no part of the app's data
// map, which the organisation may read, but a name inside the app's database, for the installation's operators.
func withoutConstraint(report json.RawMessage) json.RawMessage {
	var doc map[string]json.RawMessage
	if len(report) == 0 || json.Unmarshal(report, &doc) != nil {
		return report
	}
	var e map[string]json.RawMessage
	if json.Unmarshal(doc["error"], &e) != nil || e["constraint"] == nil {
		return report
	}
	delete(e, "constraint")
	var err error
	if doc["error"], err = json.Marshal(e); err != nil {
		return report
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return report
	}
	return out
}

// PruneDataRuns deletes runs past their expiry, keeping the evidence of a deletion: a final run, and the latest claim,
// vouch and check of each binding.
func (s *Store) PruneDataRuns(ctx context.Context) (int64, error) {
	var n int64
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		// an erase run is the record of an erasure and is never pruned (an older replica's sweep may have given one an
		// expiry during a rolling upgrade)
		tag, err := tx.Exec(ctx, `DELETE FROM data_run r WHERE r.expires_at < now() AND NOT r.final AND r.kind <> 'erase'
			AND NOT (r.kind IN ('claim', 'vouch', 'check') AND r.binding_id IS NOT NULL AND r.id = (
				SELECT x.id FROM data_run x WHERE x.binding_id = r.binding_id AND x.kind = r.kind
				ORDER BY x.created_at DESC, x.id DESC LIMIT 1))
			AND NOT (r.kind = 'isolation' AND r.id = (
				SELECT x.id FROM data_run x WHERE x.app_id = r.app_id AND x.service = r.service AND x.kind = 'isolation'
				ORDER BY x.created_at DESC, x.id DESC LIMIT 1))`)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// DataVouch is what an operator adds to the word that an app's data is gone when a check disagrees.
type DataVouch struct {
	OverrideHold bool
	Reason       string
}

// ResultNoCheck is a DataHeldError's result when the check that was in force when the deletion began cannot be made:
// its login or the map was removed since.
const ResultNoCheck = "no-check"

// DataHeldError is the answer to a vouch while the latest check found something other than zero: the operator
// overrides the hold on purpose or waits.
type DataHeldError struct {
	RunID          uuid.UUID
	Result         string
	Totals         datamap.Totals
	TablesWithRows int
	// Deletion: the run is the latest turn of Matura's own deletion (delete.by: matura), not a check of a claim.
	Deletion bool
}

func (e *DataHeldError) Error() string {
	if e.Result == ResultNoCheck {
		return "the deletion is held: the check login or the data map in force when the deletion began was removed, " +
			"so Matura cannot count; override the hold with a reason, or register the login again"
	}
	if e.Deletion {
		return fmt.Sprintf("the deletion is held: Matura's own deletion has not finished (its latest turn: %s, %d rows "+
			"in %d tables left); override the hold with a reason, or let Matura go on", e.Result, e.Totals.Remaining,
			e.TablesWithRows)
	}
	return fmt.Sprintf("the deletion is held: the latest check (%s) counted %d rows in %d tables; override the hold "+
		"with a reason, or wait for the app to finish", e.Result, e.Totals.Remaining, e.TablesWithRows)
}

// finishAppBinding marks an app-managed retiring binding deleted, as the app's own :deleted would have.
func finishAppBinding(ctx context.Context, tx pgx.Tx, b Binding, appSlug string) (Binding, error) {
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return b, err
	}
	out, err := scanBinding(tx.QueryRow(ctx, `UPDATE binding SET state = 'deleted', error = NULL, version = $2,
		updated_at = now() WHERE id = $1 RETURNING `+bindingCols, b.ID, v))
	if err != nil {
		return b, err
	}
	return out, emitBinding(ctx, tx, "deleted", appSlug, out)
}

// recordVouch writes the operator's vouch as a final run of the binding.
func recordVouch(ctx context.Context, tx pgx.Tx, app App, b Binding, held bool, checkRun *uuid.UUID,
	totals datamap.Totals, tables int, checked bool) error {
	body := map[string]any{"format": datamap.ReportFormat, "kind": datamap.KindVouch, "result": "vouched",
		"app": app.Slug, "service": b.Service, "tenant_id": b.TenantID, "runner": map[string]any{"by": "operator"},
		"held": held, "checked": checked, "check_run_id": checkRun, "totals": totals, "tables_with_rows": tables}
	raw, _ := json.Marshal(body)
	_, err := tx.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, state, result, runner,
			actor, counted, kept, remaining, report, started_at, finished_at, final)
		VALUES ($1, $2, $3, $4, $5, 'vouch', 'succeeded', 'vouched', 'operator', $6, $7, $8, $9, $10, now(), now(), true)`,
		ids.New(), b.TenantID, app.ID, b.Service, b.ID, runActor(ctx), totals.Counted, totals.Kept, totals.Remaining, raw)
	return err
}

// VouchBindingDataDeleted is an operator's word that an app deleted a deleting tenant's data in one service, for an
// app that cannot say so itself (ADR 0012 §5.2). Without a registered check login it is the operator's word, as it
// always was. With one, the word is weighed against Matura's own count: no check in the last hour queues one (the
// returned run, nothing else changes); a verified one finishes the binding; anything else is refused with
// *DataHeldError unless the operator overrides the hold with a reason, which is recorded with what was still counted.
func (s *Store) VouchBindingDataDeleted(ctx context.Context, sc Scope, tenantID uuid.UUID, appSlug, service string,
	v DataVouch) (Binding, *DataRun, error) {
	var out Binding
	var queued *DataRun
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM tenant WHERE id = $1 FOR UPDATE`, tenantID).Scan(&status); err != nil {
			return mapErr(err)
		}
		if status != "deleting" {
			return conflictf("the tenant is %s; an operator confirms an app's deletion only while the tenant is deleting",
				status)
		}
		// a disabled app too: it is the app that is gone that needs this
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1`, appSlug))
		if err != nil {
			return err
		}
		b, err := serviceBinding(ctx, tx, tenantID, app.ID, service, "FOR UPDATE")
		if err != nil {
			return err
		}
		out = b
		switch {
		case b.State == "deleted":
			return nil
		case b.State != "retiring":
			return stateErr(b.State, "retiring (the tenant is being deleted)")
		}
		mapped, err := hasMap(ctx, tx, app.ID, service)
		if err != nil {
			return err
		}
		checks, inForce := false, false
		if b.Manager == "app" {
			if checks, err = checksService(ctx, tx, app.ID, service); err != nil {
				return err
			}
			if inForce, err = bindingInForce(ctx, tx, b.ID); err != nil {
				return err
			}
		}
		// Matura deletes this service's data itself (delete.by: matura when the deletion began, W7)
		mine := false
		if b.Kind == "postgres" && (b.Manager == "app" || b.Mode == "shared") {
			if mine, err = bindingDeletesItself(ctx, tx, b.ID); err != nil {
				return err
			}
		}
		data := map[string]any{"app": appSlug, "service": service, "manager": b.Manager}
		var totals datamap.Totals
		var tablesWithRows int
		var checkRun *uuid.UUID
		held := false
		ownTurn := false
		override := func(result string, id uuid.UUID) error {
			if !v.OverrideHold {
				return &DataHeldError{RunID: id, Result: result, Totals: totals, TablesWithRows: tablesWithRows,
					Deletion: ownTurn}
			}
			reason := strings.TrimSpace(v.Reason)
			if n := len([]rune(reason)); n < 10 || n > 500 {
				return invalid("reason is required to override a hold: 10 to 500 characters")
			}
			held = true
			data["reason"] = reason
			return nil
		}
		switch {
		case inForce && !checks:
			// the login or the map in force when the deletion began is gone: nothing can be counted, and the word of
			// an operator who overrides on purpose is the only way out (review H4)
			if err := override(ResultNoCheck, uuid.Nil); err != nil {
				return err
			}
			data["held"], data["checked"] = true, false
		case checks:
			var id uuid.UUID
			var result string
			var finished time.Time
			var rep []byte
			// the latest check with the map as it is now: one from before a change of the map says nothing (review L2)
			cur := app.Manifest.Data.Services[service].Hash()
			err := tx.QueryRow(ctx, `SELECT id, coalesce(result, ''), finished_at, report FROM data_run
				WHERE binding_id = $1 AND kind = 'check' AND state IN ('succeeded', 'failed') AND map_hash = $2
				ORDER BY finished_at DESC, id DESC LIMIT 1`, b.ID, cur).Scan(&id, &result, &finished, &rep)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if errors.Is(err, pgx.ErrNoRows) || time.Since(finished) > vouchFreshness {
				r, err := queueRun(ctx, tx, app, b, datamap.KindCheck)
				queued = &r
				return err
			}
			var report datamap.Report
			_ = json.Unmarshal(rep, &report)
			totals, tablesWithRows, checkRun = report.Totals, reportTablesWithRows(report), &id
			if result != datamap.ResultVerified {
				if err := override(result, id); err != nil {
					return err
				}
			}
			data["held"], data["run_id"] = held, id
			data["remaining"], data["tables"] = totals.Remaining, tablesWithRows
		case mine:
			// no check login, and Matura's own deletion: its latest turn that ended says what was left. Unless that
			// turn ended deleted, the operator's word goes against what Matura itself found, and needs the override
			// and its reason, as against a check (review of W7)
			var id uuid.UUID
			var result string
			var rep []byte
			err := tx.QueryRow(ctx, `SELECT id, coalesce(result, ''), report FROM data_run
				WHERE binding_id = $1 AND kind = 'delete' AND state IN ('succeeded', 'failed')
				ORDER BY finished_at DESC, id DESC LIMIT 1`, b.ID).Scan(&id, &result, &rep)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				var report datamap.Report
				_ = json.Unmarshal(rep, &report)
				totals, tablesWithRows, checkRun, ownTurn = report.Totals, reportTablesWithRows(report), &id, true
				if result != datamap.ResultDeleted {
					if err := override(result, id); err != nil {
						return err
					}
				}
				data["held"], data["run_id"], data["deleted_by"] = held, id, datamap.ByMatura
				data["remaining"], data["tables"] = totals.Remaining, tablesWithRows
			}
		}
		// the binding is finished
		if b.Manager == "app" {
			if out, err = finishAppBinding(ctx, tx, b, appSlug); err != nil {
				return err
			}
		} else if out, err = scanBinding(tx.QueryRow(ctx, `UPDATE binding SET data_deleted_at = coalesce(data_deleted_at, now()),
			data_held_at = NULL, next_attempt_at = now() WHERE id = $1 RETURNING `+bindingCols, b.ID)); err != nil {
			return err
		}
		switch {
		case checks && !held:
			if _, err := tx.Exec(ctx, `UPDATE data_run SET final = true, expires_at = NULL WHERE id = $1`,
				*checkRun); err != nil {
				return err
			}
		case mapped || inForce || mine:
			// for shared storage Matura deletes itself, this run is what lets the placement step drop the binding
			if err := recordVouch(ctx, tx, app, b, held, checkRun, totals, tablesWithRows, checks); err != nil {
				return err
			}
		}
		if err := audit(ctx, tx, tenantID, "binding.data_deleted_confirmed", bindingSubject(tenantID, appSlug, service),
			data); err != nil {
			return err
		}
		return auditOperator(ctx, tx, sc, tenantID, "binding.data_deleted_confirmed", data)
	})
	return out, queued, err
}

// ConfirmBindingDataDeleted is VouchBindingDataDeleted without an override, for callers that have none: where no check
// login is registered it is the operator's word, as it always was.
func (s *Store) ConfirmBindingDataDeleted(ctx context.Context, sc Scope, tenantID uuid.UUID, appSlug,
	service string) (Binding, error) {
	b, _, err := s.VouchBindingDataDeleted(ctx, sc, tenantID, appSlug, service, DataVouch{})
	return b, err
}
