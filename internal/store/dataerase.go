// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
)

// Erasing a person inside apps by the data map (ADR 0012 §23, package W11). Erasing a person (DeleteUser) makes, in
// its own transaction, one run of kind erase per binding of an organisation the person ever belonged to, for every
// Postgres service whose data map marks a person column: Matura's provisioner runs those of delete.by: matura,
// `matura data agent` those of delete.by: agent, and those of delete.by: app are a record that the app was told (the
// change feed's user.deleted and membership.removed) with the app's own counts if it sends them. A run names the
// person by data_run.subject_id only; what organisations, apps and logs are shown is the pseudonym.

// Results of an erase run that the store sets.
const (
	// ResultNotified: the app erases with its own code, on the change feed's events (delete.by: app).
	ResultNotified = "notified"
	// ResultClaimed: such an app said what it erased (POST /v1/apps/{app}/users/{uid}:erased).
	ResultClaimed = "claimed"
	// ResultSuperseded: the organisation, or the binding, is being deleted whole, which removes the person's rows too.
	ResultSuperseded = "superseded"
	// ResultVouched: an operator gave their word for a held erasure.
	ResultVouched = "vouched"
	// ResultNothingToErase: a run of the shared rows only (ADR 0012 §23.7) found no storage of the app left that
	// Matura reaches: every binding of the app's service on that server is deleted, and its logins with it.
	ResultNothingToErase = "nothing_to_erase"
)

// EraseMapInvalid is the code of a turn that could not run because the stored map is one this build's rules refuse (a
// map applied by an older build that erases a shared table's rows by deleting them): no turn can ever pass until the
// app's manifest is corrected and its map approved again, so the run is held with a long back-off and says so.
const EraseMapInvalid = "map-invalid"

// eraseStale is how long an erase run may wait for its first turn before the operator's list of held runs shows it:
// nobody took it (no agent runs beside the app, or the provisioner does not reach it).
const eraseStale = 24 * time.Hour

// queueErasures makes the erase runs of an erased person, in DeleteUser's transaction (operator scope): one per
// binding, not retiring or deleted, of an organisation that is neither deleting nor deleted and of which the person
// has a membership of any status (rows of an organisation they had left are theirs too), for each Postgres service
// whose map marks a person column. Then, for each app database in which the person may hold a row of a shared table of
// people (a binding of any state of any organisation of theirs) and that no such run reaches, one run of the shared
// rows only (ADR 0012 §23.7): an organisation's deletion removes its own rows, never the shared ones.
func queueErasures(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	type target struct {
		binding, tenant, app uuid.UUID
		slug, service        string
		raw                  []byte
	}
	rows, err := tx.Query(ctx, `SELECT b.id, b.tenant_id, b.app_id, a.slug, b.service,
			a.manifest #> ARRAY['data', 'services', b.service]
		FROM binding b JOIN app a ON a.id = b.app_id JOIN tenant t ON t.id = b.tenant_id
		WHERE b.kind = 'postgres' AND b.state NOT IN ('retiring', 'deleted') AND t.status NOT IN ('deleting', 'deleted')
			-- the map describes shared tables: an organisation's own schema or database has no map (ADR 0012 §3.6)
			AND b.mode = 'shared'
			AND b.tenant_id IN (SELECT m.tenant_id FROM membership m WHERE m.user_id = $1)
			AND jsonb_typeof(a.manifest #> ARRAY['data', 'services', b.service]) = 'object'
		ORDER BY b.tenant_id, a.slug, b.service`, userID)
	if err != nil {
		return err
	}
	var targets []target
	var tg target
	if _, err := pgx.ForEachRow(rows, []any{&tg.binding, &tg.tenant, &tg.app, &tg.slug, &tg.service, &tg.raw},
		func() error {
			targets = append(targets, tg)
			return nil
		}); err != nil {
		return err
	}
	person := Pseudonym(userID)
	// who asked: the person themselves (DELETE /v1/me) is named by pseudonym, as everywhere else in the runs
	actor := runActor(ctx)
	if a := ActorFrom(ctx); a.ID == userID || a.OnBehalfOf == userID {
		actor, _ = json.Marshal(map[string]any{"kind": a.Kind, "id": person})
	}
	for _, tg := range targets {
		var m datamap.Map
		if json.Unmarshal(tg.raw, &m) != nil || !m.HasPerson() {
			continue
		}
		if err := queueErasure(ctx, tx, userID, actor, &tg.tenant, tg.app, tg.slug, tg.service, tg.binding,
			m); err != nil {
			return err
		}
	}
	return queueSharedErasures(ctx, tx, userID, actor, uuid.Nil, uuid.Nil, "")
}

// queueErasure makes one erase run of the person for a binding: of the organisation tenant, or, with tenant nil, of
// the shared rows only (ADR 0012 §23.7). The runner is the map's, recorded now: a map that later names another one
// holds the run.
func queueErasure(ctx context.Context, tx pgx.Tx, userID uuid.UUID, actor []byte, tenant *uuid.UUID, appID uuid.UUID,
	slug, service string, binding uuid.UUID, m datamap.Map) error {
	runner := m.Delete.By
	if runner == "" {
		runner = datamap.ByApp
	}
	id := ids.New()
	hash := m.Hash()
	logTenant, subject := uuid.Nil, sharedSubject(slug, service)
	reportTenant := ""
	if tenant != nil {
		logTenant, subject, reportTenant = *tenant, bindingSubject(*tenant, slug, service), tenant.String()
	}
	if runner == datamap.ByApp {
		// the app's own code acts on the change feed's events; this run records that it was told
		raw, _ := json.Marshal(map[string]any{"format": datamap.ReportFormat, "kind": datamap.KindErase,
			"result": ResultNotified, "app": slug, "service": service, "tenant_id": reportTenant,
			"map":    datamap.MapInfo{Hash: hash, Version: 1, Tables: len(m.Tables), By: runner},
			"runner": map[string]any{"by": "app"}, "tables": []any{}, "findings": []any{}, "error": nil})
		if _, err := tx.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, state,
				result, runner, actor, map_hash, report, final, subject_id, started_at, finished_at)
			VALUES ($1, $2, $3, $4, $5, 'erase', 'succeeded', $6, 'app', $7, $8, $9, true, $10, now(), now())`,
			id, tenant, appID, service, binding, ResultNotified, actor, hash, raw, userID); err != nil {
			return err
		}
	} else if _, err := tx.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, state,
			runner, actor, map_hash, subject_id, next_attempt_at)
		VALUES ($1, $2, $3, $4, $5, 'erase', 'queued', $6, $7, $8, $9, now())`,
		id, tenant, appID, service, binding, runner, actor, hash, userID); err != nil {
		return err
	}
	data := map[string]any{"app": slug, "service": service, "run_id": id, "runner": runner, "person": Pseudonym(userID),
		"map_hash": hash}
	if tenant == nil {
		data["scope"] = "shared"
	}
	return audit(ctx, tx, logTenant, "app.person_erasure_requested", subject, data)
}

// sharedSubject is the audit subject of an erase run of the shared rows only: the app's service, no organisation.
func sharedSubject(slug, service string) string { return "apps/" + slug + "/data/" + service }

// queueSharedErasures makes, for the erased person, a run of the shared rows only (tenant_id NULL, ADR 0012 §23.7) for
// every app database in which they may hold a row of a shared table of people and that no erase run of theirs reaches:
// none is queued or running, and none ended in any way but superseded or nothing_to_erase. An app database is the
// app's own (manager app: the one the registered login reaches) or the app's shared database on one server (manager
// platform). The person may hold rows there when an organisation of which they had a membership of any status has, or
// had, a binding of the app's service of mode shared, in any state, whatever the organisation's status: the binding
// rows of a deleted organisation stay. Only maps that mark a person column of a shared entry count. except is a run
// that is ending and is left out (uuid.Nil: none); appID and service, when appID is not nil, limit it to that app's
// service.
func queueSharedErasures(ctx context.Context, tx pgx.Tx, userID uuid.UUID, actor []byte, except, appID uuid.UUID,
	service string) error {
	type target struct {
		binding, app  uuid.UUID
		slug, service string
		raw           []byte
	}
	// one binding per app database: a live one of a live organisation first, whose storage stays
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (b.app_id, b.service, b.manager, b.instance_id)
			b.id, b.app_id, a.slug, b.service, a.manifest #> ARRAY['data', 'services', b.service]
		FROM binding b JOIN app a ON a.id = b.app_id JOIN tenant t ON t.id = b.tenant_id
		WHERE b.kind = 'postgres' AND b.mode = 'shared'
			AND b.tenant_id IN (SELECT m.tenant_id FROM membership m WHERE m.user_id = $1)
			AND jsonb_typeof(a.manifest #> ARRAY['data', 'services', b.service]) = 'object'
			AND ($3 = '00000000-0000-0000-0000-000000000000'::uuid OR (b.app_id = $3 AND b.service = $4))
			AND NOT EXISTS (SELECT 1 FROM data_run r LEFT JOIN binding rb ON rb.id = r.binding_id
				WHERE r.kind = 'erase' AND r.subject_id = $1 AND r.id <> $2 AND r.app_id = b.app_id
					AND r.service = b.service
					AND rb.manager IS NOT DISTINCT FROM b.manager AND rb.instance_id IS NOT DISTINCT FROM b.instance_id
					AND (r.state IN ('queued', 'running') OR r.result NOT IN ('superseded', 'nothing_to_erase')))
		ORDER BY b.app_id, b.service, b.manager, b.instance_id, (b.state NOT IN ('retiring', 'deleted')) DESC,
			(t.status NOT IN ('deleting', 'deleted')) DESC, b.updated_at DESC, b.id`, userID, except, appID, service)
	if err != nil {
		return err
	}
	var targets []target
	var tg target
	if _, err := pgx.ForEachRow(rows, []any{&tg.binding, &tg.app, &tg.slug, &tg.service, &tg.raw}, func() error {
		targets = append(targets, tg)
		return nil
	}); err != nil {
		return err
	}
	for _, tg := range targets {
		var m datamap.Map
		if json.Unmarshal(tg.raw, &m) != nil || !m.HasSharedPerson() {
			continue
		}
		if err := queueErasure(ctx, tx, userID, actor, nil, tg.app, tg.slug, tg.service, tg.binding, m); err != nil {
			return err
		}
	}
	return nil
}

// EraseJob is one turn of erasing a person in an app's database by Matura (delete.by: matura). What it says about the
// person, the organisation and the binding was read, with the run locked, in the transaction that took the job: the
// caller confirms the erasure to the engine only from it (datamap.ConfirmErasing).
type EraseJob struct {
	RunID uuid.UUID
	// TenantID is the organisation whose rows the run erases; uuid.Nil when Shared.
	TenantID uuid.UUID
	// Shared: the run clears the person's rows of the app's shared tables of people only, and names no organisation
	// (ADR 0012 §23.7). The binding is one through which the person used the app, and may be deleted.
	Shared    bool
	AppID     uuid.UUID
	AppSlug   string
	Service   string
	BindingID uuid.UUID
	// PersonID is the erased person's Matura user id; it goes to the engine and nowhere else.
	PersonID uuid.UUID
	Manager  string
	Mode     string
	// PersonStatus, TenantStatus and BindingState were read when the job was taken: the person's account must be
	// deleted, the organisation neither deleting nor deleted, the binding not retiring or deleted.
	PersonStatus string
	TenantStatus string
	BindingState string
	Map          datamap.Map
	// ApprovedHash is the map hash a person approved for the service, "" when none.
	ApprovedHash string
	Owner        bool
	Login        DataLoginAccess
	LoginID      string
	// Problem is a reason the turn cannot run: it is finished without connecting. "superseded" ends the run (the
	// organisation or the binding is being deleted whole); any other holds it.
	Problem string
	// Before are the tables an earlier turn of this run saw the person's rows in, with the same map and login: what
	// shows, table by table, that the login sees the rows. Sample are other live organisations of the app.
	Before   map[string]datamap.TableReport
	Sample   []uuid.UUID
	Attempts int
}

// Superseded says whether the organisation or the binding is being deleted whole, so that the erasure has nothing of
// its own left to do.
func (j EraseJob) Superseded() bool {
	if j.Shared {
		return false // no organisation's deletion clears the shared rows
	}
	return j.TenantStatus == "deleting" || j.TenantStatus == "deleted" || j.BindingState == "retiring" ||
		j.BindingState == "deleted"
}

// NextEraseJob takes the next turn of an erasure by Matura that is due and marks it running, or answers ErrNotFound.
// A turn that has not reported for lease was interrupted: its run is queued again, due at once.
func (s *Store) NextEraseJob(ctx context.Context, km secrets.KeyManager, lease time.Duration) (EraseJob, error) {
	var j EraseJob
	var instance *uuid.UUID
	var ownerRole *string
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE data_run SET state = 'queued', result = 'failed', next_attempt_at = now(),
				report = coalesce(report, jsonb_build_object('format', $2::text, 'kind', kind))
					|| jsonb_build_object('result', 'failed', 'error', jsonb_build_object('code', 'interrupted'))
			WHERE kind = 'erase' AND state = 'running' AND heartbeat_at < now() - make_interval(secs => $1)`,
			lease.Seconds(), datamap.ReportFormat); err != nil {
			return err
		}
		// this build never ends an erase run as failed: one in that state was closed by an older replica's sweep of
		// stale runs during a rolling upgrade, which also gave it an expiry. It is queued again, held, and kept
		if _, err := tx.Exec(ctx, `UPDATE data_run SET state = 'queued', result = 'failed', final = false,
				finished_at = NULL, expires_at = NULL, next_attempt_at = now()
			WHERE kind = 'erase' AND state = 'failed' AND subject_id IS NOT NULL`); err != nil {
			return err
		}
		// nor does it end a run of the shared rows only as superseded (no organisation's deletion clears them): an older
		// replica that read its missing organisation as deleted did. It is queued again
		if _, err := tx.Exec(ctx, `UPDATE data_run SET state = 'queued', result = NULL, final = false,
				finished_at = NULL, expires_at = NULL, next_attempt_at = now()
			WHERE kind = 'erase' AND tenant_id IS NULL AND result = 'superseded' AND subject_id IS NOT NULL`); err != nil {
			return err
		}
		var prev []byte
		var tenant *uuid.UUID
		err := tx.QueryRow(ctx, `SELECT r.id, r.tenant_id, r.app_id, a.slug, r.service, r.binding_id, r.subject_id,
				r.attempts, coalesce(b.manager, ''), coalesce(b.mode, ''), coalesce(b.state, 'deleted'),
				coalesce(t.status, 'deleted'), coalesce(u.status, ''), b.instance_id, b.owner_role_name, r.report
			FROM data_run r JOIN app a ON a.id = r.app_id
				LEFT JOIN binding b ON b.id = r.binding_id
				LEFT JOIN tenant t ON t.id = r.tenant_id
				LEFT JOIN app_user u ON u.id = r.subject_id
			WHERE r.kind = 'erase' AND r.runner = 'matura' AND r.state = 'queued' AND r.next_attempt_at <= now()
			ORDER BY r.next_attempt_at, r.id LIMIT 1 FOR UPDATE OF r SKIP LOCKED`).
			Scan(&j.RunID, &tenant, &j.AppID, &j.AppSlug, &j.Service, &j.BindingID, &j.PersonID, &j.Attempts,
				&j.Manager, &j.Mode, &j.BindingState, &j.TenantStatus, &j.PersonStatus, &instance, &ownerRole,
				&prev)
		if err != nil {
			return mapErr(err)
		}
		if tenant != nil {
			j.TenantID = *tenant
		} else {
			j.Shared = true
		}
		if _, err := tx.Exec(ctx, `UPDATE data_run SET state = 'running', started_at = coalesce(started_at, now()),
			heartbeat_at = now(), attempts = attempts + 1, next_attempt_at = now() + make_interval(secs => $2)
			WHERE id = $1`, j.RunID, lease.Seconds()); err != nil {
			return err
		}
		j.Attempts++
		switch {
		case j.Superseded():
			j.Problem = ResultSuperseded
			return nil
		case j.PersonStatus != "deleted":
			j.Problem = "confirmation" // never expected: a run is made only by an erasure
			return nil
		}
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE id = $1`, j.AppID))
		if err != nil {
			return err
		}
		if app.Manifest.Data == nil || app.Manifest.Data.Services[j.Service] == nil {
			j.Problem = "no-map"
			return nil
		}
		j.Map = *app.Manifest.Data.Services[j.Service]
		switch {
		case !j.Map.HasPerson() || (j.Shared && !j.Map.HasSharedPerson()):
			j.Problem = "no-person-mark"
			return nil
		case j.Map.Delete.By != datamap.ByMatura:
			j.Problem = "runner-changed" // the map now names another runner: nobody takes the run over by itself
			return nil
		}
		err = tx.QueryRow(ctx, `SELECT map_hash FROM app_data_map_approval WHERE app_id = $1 AND service = $2`,
			j.AppID, j.Service).Scan(&j.ApprovedHash)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if j.Manager == "app" {
			var id uuid.UUID
			var host, db, user, sslmode, status string
			var port int
			var sealed []byte
			err := tx.QueryRow(ctx, `SELECT id, host, port, database_name, username, sslmode, secret, status
				FROM app_data_login WHERE app_id = $1 AND service = $2 AND purpose = 'delete'`, j.AppID, j.Service).
				Scan(&id, &host, &port, &db, &user, &sslmode, &sealed, &status)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				j.Problem = "no-delete-login"
				return nil
			case err != nil:
				return err
			}
			switch status {
			case "ok":
			case "untested":
				j.Problem = "login-not-tested"
				return nil
			default:
				j.Problem = "login-refused-by-test"
				return nil
			}
			if j.Login, err = openDataLogin(km, id, j.Service, DataLoginDelete, host, port, db, user, sslmode, sealed,
				nil); err != nil {
				j.Problem = "login-unreadable"
				return nil
			}
			j.LoginID = id.String()
		} else {
			if j.Shared && j.Manager == "platform" && j.Mode == "shared" && instance != nil {
				// the app's shared database on this server, through a binding that still holds it: the run's own may be
				// deleted. None left: Matura holds no storage of the app there, and no login to it
				var live uuid.UUID
				err := tx.QueryRow(ctx, `SELECT id, owner_role_name FROM binding WHERE app_id = $1 AND service = $2
						AND instance_id = $3 AND mode = 'shared' AND manager = 'platform' AND state <> 'deleted'
					ORDER BY (state = 'retiring'), updated_at DESC, id LIMIT 1`, j.AppID, j.Service, *instance).
					Scan(&live, &ownerRole)
				switch {
				case errors.Is(err, pgx.ErrNoRows):
					j.Problem = ResultNothingToErase
					return nil
				case err != nil:
					return err
				}
				j.BindingID = live
			} else if j.Shared && (j.Manager == "" || j.Mode == "") {
				j.Problem = ResultNothingToErase // the binding is gone
				return nil
			}
			if j.Mode != "shared" || instance == nil || ownerRole == nil {
				j.Problem = "owner-login"
				return nil
			}
			j.Owner = true
			j.LoginID = "owner:" + *ownerRole
			var host, sslmode string
			var port int
			var db *string
			if err := tx.QueryRow(ctx, `SELECT s.host, s.port, s.sslmode, b.database_name FROM service_instance s, binding b
				WHERE s.id = $1 AND b.id = $2`, *instance, j.BindingID).Scan(&host, &port, &sslmode, &db); err != nil {
				return mapErr(err)
			}
			if db == nil {
				j.Problem = "owner-login"
				return nil
			}
			j.Login = DataLoginAccess{Service: j.Service, Purpose: "owner", Host: host, Port: port, Database: *db,
				Username: *ownerRole, SSLMode: sslmode}
		}
		j.Before = eraseEvidence(prev, j.Map.Hash(), j.LoginID)
		if j.Shared {
			return nil // the shared rows' zeros are judged without other organisations (datamap.ErasePersonShared)
		}
		rows, err := tx.Query(ctx, `SELECT t.id FROM tenant_app ta JOIN tenant t ON t.id = ta.tenant_id
			WHERE ta.app_id = $1 AND ta.status = 'enabled' AND t.status IN ('active', 'suspended') AND t.id <> $2
			ORDER BY t.created_at LIMIT $3`, j.AppID, j.TenantID, checkSample)
		if err != nil {
			return err
		}
		j.Sample, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	if err != nil {
		return j, err
	}
	if j.Owner && j.Problem == "" {
		// opened outside the transaction, as it may call a key service
		_, owner, found, err := s.SharedRolePasswords(ctx, km, j.AppID, *instance, j.Service)
		if err != nil || !found || owner == "" {
			j.Problem = "owner-login"
		} else {
			j.Login.Password = owner
		}
	}
	return j, nil
}

// eraseProofDoc is what the turns of an erase run have shown so far of what the login sees: the tables in which a turn
// counted the person's rows, each with the fingerprint of its policies then, for one map hash and one login. It is
// kept in the run's report under "evidence" from turn to turn, because an erase run is one row over all its turns: a
// table a turn emptied counts nothing in every later one, and a turn that never reached the database (unreachable,
// busy) writes a report without tables.
type eraseProofDoc struct {
	MapHash string            `json:"map_hash"`
	LoginID string            `json:"login_id"`
	Tables  map[string]string `json:"tables"` // table: policies
}

// readEraseProof reads the evidence a run's stored report holds: its own tables with a count of the person's rows (or
// proven by an earlier turn), and the evidence carried from the turns before when it is of the same map and login. A
// report that names no map or login (a turn that could not start) passes on what it carried.
func readEraseProof(prev []byte) *eraseProofDoc {
	if len(prev) == 0 {
		return nil
	}
	var r struct {
		datamap.Report
		Evidence *eraseProofDoc `json:"evidence"`
	}
	if json.Unmarshal(prev, &r) != nil {
		return nil
	}
	if r.Kind != datamap.KindErase || r.Map.Hash == "" || r.Runner.LoginID == "" {
		return r.Evidence
	}
	return mergeEraseProof(r.Evidence, r.Report)
}

// mergeEraseProof adds a turn's report to the evidence carried so far. Evidence of another map or login is dropped:
// it shows nothing about this one.
func mergeEraseProof(old *eraseProofDoc, rep datamap.Report) *eraseProofDoc {
	if rep.Map.Hash == "" || rep.Runner.LoginID == "" {
		return old
	}
	doc := &eraseProofDoc{MapHash: rep.Map.Hash, LoginID: rep.Runner.LoginID, Tables: map[string]string{}}
	if old != nil && old.MapHash == doc.MapHash && old.LoginID == doc.LoginID {
		for t, p := range old.Tables {
			doc.Tables[t] = p
		}
	}
	for _, t := range rep.Tables {
		if t.Counted > 0 {
			doc.Tables[t.Table] = t.Policies // the newest count's policies
		} else if _, had := doc.Tables[t.Table]; !had && t.Proof == datamap.ProofBefore {
			doc.Tables[t.Table] = t.Policies
		}
	}
	return doc
}

// eraseEvidence are the tables the run's earlier turns showed the login sees, with the same map and login: those
// where a turn counted the person's rows. A table a turn emptied counts nothing in the next one, and that earlier
// count, under the same policies (the engine compares them), is what shows that the login sees its rows (as
// deleteEvidence does for a deletion).
func eraseEvidence(prev []byte, hash, login string) map[string]datamap.TableReport {
	out := map[string]datamap.TableReport{}
	doc := readEraseProof(prev)
	if doc == nil || hash == "" || login == "" || doc.MapHash != hash || doc.LoginID != login {
		return out
	}
	for t, p := range doc.Tables {
		out[t] = datamap.TableReport{Table: t, Counted: 1, Policies: p}
	}
	return out
}

// withEraseProof writes a turn's report with the evidence of the run's turns so far.
func withEraseProof(prev []byte, rep datamap.Report) ([]byte, error) {
	raw, err := capReport(rep)
	if err != nil {
		return nil, err
	}
	doc := mergeEraseProof(readEraseProof(prev), rep)
	if doc == nil || len(doc.Tables) == 0 {
		return raw, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if m["evidence"], err = json.Marshal(doc); err != nil {
		return nil, err
	}
	return json.Marshal(m)
}

// EraseProgress records how far a turn of an erasure has come (the report after a batch) and that it is alive, keeping
// the evidence of the turns before. It changes nothing once the turn was closed, and leaves the run's totals to the
// turn's end (they add up over the turns).
func (s *Store) EraseProgress(ctx context.Context, runID uuid.UUID, rep datamap.Report) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var prev []byte
		err := tx.QueryRow(ctx, `SELECT report FROM data_run WHERE id = $1 AND kind = 'erase' AND state = 'running'
			FOR UPDATE`, runID).Scan(&prev)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		raw, err := withEraseProof(prev, rep)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE data_run SET heartbeat_at = now(), report = $2 WHERE id = $1`, runID, raw)
		return err
	})
}

// FinishEraseRun records a turn of an erasure by Matura: erased (or superseded) ends the run for good, running makes
// the next turn due at once, and anything else keeps it queued, held, with a back-off. detail is what a server said
// while connecting, for operators only.
func (s *Store) FinishEraseRun(ctx context.Context, j EraseJob, rep datamap.Report, detail string) error {
	return s.tx(ctx, Scope{Operator: true, TenantID: j.TenantID}, func(tx pgx.Tx) error {
		return finishErase(ctx, tx, j.RunID, "running", rep, detail)
	})
}

// finishErase records a turn's report on an erase run that is in the state want (running for Matura's turns, queued
// for an agent's report), and changes nothing when it is not (closed meanwhile).
func finishErase(ctx context.Context, tx pgx.Tx, runID uuid.UUID, want string, rep datamap.Report,
	detail string) error {
	var tenant *uuid.UUID
	var slug, service, runner string
	var subject uuid.UUID
	var prevResult *string
	var attempts int
	var prev, actor []byte
	err := tx.QueryRow(ctx, `SELECT r.tenant_id, a.slug, r.service, r.runner, r.subject_id, r.result, r.attempts,
			r.report, r.actor
		FROM data_run r JOIN app a ON a.id = r.app_id WHERE r.id = $1 AND r.kind = 'erase' AND r.state = $2
		FOR UPDATE OF r`, runID, want).Scan(&tenant, &slug, &service, &runner, &subject, &prevResult, &attempts,
		&prev, &actor)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	shared := tenant == nil
	if shared && rep.Result == ResultSuperseded {
		// no organisation's deletion clears the shared rows: never expected, and never recorded as the end
		rep.Result, rep.Error = datamap.ResultFailed, &datamap.RunError{Code: "superseded-shared"}
	}
	// a run that goes on keeps, in its report, what its turns have shown of what the login sees
	raw, err := withEraseProof(prev, rep)
	final := rep.Result == datamap.ResultErased || rep.Result == ResultSuperseded || rep.Result == ResultNothingToErase
	if final {
		raw, err = capReport(rep)
	}
	if err != nil {
		return err
	}
	var op []byte
	if detail != "" {
		op, _ = json.Marshal(map[string]string{"error": truncate(detail, 500)})
	}
	changed := rep.Totals.Deleted + rep.Totals.Cleared
	tenantID, subjectLine := uuid.Nil, sharedSubject(slug, service) // a run of the shared rows: the installation's log
	if !shared {
		tenantID, subjectLine = *tenant, bindingSubject(*tenant, slug, service)
	}
	data := map[string]any{"app": slug, "service": service, "run_id": runID, "runner": runner,
		"person": Pseudonym(subject), "result": rep.Result, "totals": rep.Totals, "map_hash": rep.Map.Hash}
	if shared {
		data["scope"] = "shared"
	}
	switch rep.Result {
	case datamap.ResultErased, ResultSuperseded, ResultNothingToErase:
		if _, err := tx.Exec(ctx, `UPDATE data_run SET state = 'succeeded', result = $2, map_hash = coalesce($3, map_hash),
				engine_version = $4, tables = $5, counted = $6, deleted = deleted + $7, kept = $8, remaining = $9, report = $10,
				operator_detail = $11, final = true, finished_at = now(), heartbeat_at = now(), next_attempt_at = NULL
			WHERE id = $1`, runID, rep.Result, nullable(rep.Map.Hash), nullable(rep.Runner.Engine), rep.Totals.Tables,
			rep.Totals.Counted, changed, rep.Totals.Kept, rep.Totals.Remaining, raw, op); err != nil {
			return err
		}
		action := "app.person_erased"
		switch rep.Result {
		case ResultSuperseded:
			action = "app.person_erasure_superseded"
		case ResultNothingToErase:
			action = "app.person_erasure_nothing_to_erase"
		}
		if err := audit(ctx, tx, tenantID, action, subjectLine, data); err != nil {
			return err
		}
		if rep.Result == ResultSuperseded {
			// the organisation's deletion removes its rows, not the person's row of a shared table of people: when no
			// other run of the person reaches that app database any more, one of the shared rows takes it over
			var appID uuid.UUID
			if err := tx.QueryRow(ctx, `SELECT app_id FROM data_run WHERE id = $1`, runID).Scan(&appID); err != nil {
				return err
			}
			return queueSharedErasures(ctx, tx, subject, actor, runID, appID, service)
		}
		return nil
	case datamap.ResultRunning:
		_, err := tx.Exec(ctx, `UPDATE data_run SET state = 'queued', result = $2, map_hash = coalesce($3, map_hash),
				engine_version = $4, tables = $5, counted = $6, deleted = deleted + $7, kept = $8, remaining = $9,
				report = $10, heartbeat_at = now(), next_attempt_at = now()
			WHERE id = $1`, runID, rep.Result, nullable(rep.Map.Hash), nullable(rep.Runner.Engine), rep.Totals.Tables,
			rep.Totals.Counted, changed, rep.Totals.Kept, rep.Totals.Remaining, raw)
		return err
	}
	// held: queued again after a back-off; told once
	result := rep.Result
	if result == "" {
		result = datamap.ResultFailed
	}
	wait := holdBackoff(attempts)
	if rep.Error != nil && (rep.Error.Code == "too-slow" || rep.Error.Code == EraseMapInvalid) {
		// neither passes by itself: an hour, doubling to a day, until a person changes the budget or the map
		wait = budgetBackoff(attempts)
	}
	if _, err := tx.Exec(ctx, `UPDATE data_run SET state = 'queued', result = $2, map_hash = coalesce($3, map_hash),
			engine_version = $4, tables = $5, counted = $6, kept = $7, remaining = $8, report = $9,
			operator_detail = $10, heartbeat_at = now(), next_attempt_at = now() + make_interval(secs => $11),
			deleted = deleted + $12
		WHERE id = $1`, runID, result, nullable(rep.Map.Hash), nullable(rep.Runner.Engine), rep.Totals.Tables,
		rep.Totals.Counted, rep.Totals.Kept, rep.Totals.Remaining, raw, op, wait.Seconds(), changed); err != nil {
		return err
	}
	if prevResult != nil && *prevResult != datamap.ResultRunning {
		return nil // held before: said once
	}
	if rep.Error != nil {
		data["code"] = rep.Error.Code
	}
	if !shared { // a run of the shared rows has the installation's log only
		if err := audit(ctx, tx, tenantID, "app.person_erasure_held", subjectLine, data); err != nil {
			return err
		}
	}
	return audit(ctx, tx, uuid.Nil, "app.person_erasure_held", subjectLine, data)
}

// AgentErasure is an erase run `matura data agent` is to run: which organisation, which service, and whom.
type AgentErasure struct {
	RunID uuid.UUID `json:"run_id"`
	// TenantID is the organisation whose rows to erase; the nil id when Shared.
	TenantID uuid.UUID `json:"tenant_id"`
	// Shared: clear the person's rows of the shared tables of people only, naming no organisation
	// (datamap.Plan.ErasePersonShared, ADR 0012 §23.7).
	Shared  bool   `json:"shared"`
	Service string `json:"service"`
	// PersonID is the erased person's Matura user id (the token claim sub): the app's own data names them by it, or
	// by its own id found through the map's people table.
	PersonID uuid.UUID `json:"person_id"`
	MapHash  *string   `json:"map_hash"`
	Attempts int       `json:"attempts"`
}

// AgentErasures lists the app's erase runs of delete.by: agent that are due, oldest first, at most limit. Runs whose
// organisation or binding is being deleted whole meanwhile are ended as superseded first.
func (s *Store) AgentErasures(ctx context.Context, app App, limit int) ([]AgentErasure, error) {
	out := []AgentErasure{}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT r.id FROM data_run r
				LEFT JOIN binding b ON b.id = r.binding_id LEFT JOIN tenant t ON t.id = r.tenant_id
			WHERE r.app_id = $1 AND r.kind = 'erase' AND r.runner = 'agent' AND r.state = 'queued'
				-- a run of the shared rows only is no organisation's, and no deletion supersedes it
				AND r.tenant_id IS NOT NULL
				AND (b.id IS NULL OR b.state IN ('retiring', 'deleted') OR t.status IN ('deleting', 'deleted'))
			FOR UPDATE OF r`, app.ID)
		if err != nil {
			return err
		}
		gone, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, id := range gone {
			rep := datamap.Report{Format: datamap.ReportFormat, Kind: datamap.KindErase, Result: ResultSuperseded,
				App: app.Slug, Runner: datamap.RunnerInfo{By: datamap.ByAgent}, Tables: []datamap.TableReport{},
				Findings: []datamap.Finding{}}
			if err := finishErase(ctx, tx, id, "queued", rep, ""); err != nil {
				return err
			}
		}
		rows, err = tx.Query(ctx, `SELECT r.id, coalesce(r.tenant_id, '00000000-0000-0000-0000-000000000000'::uuid),
				r.tenant_id IS NULL, r.service, r.subject_id, r.map_hash, r.attempts
			FROM data_run r JOIN app_user u ON u.id = r.subject_id
			WHERE r.app_id = $1 AND r.kind = 'erase' AND r.runner = 'agent' AND r.state = 'queued'
				AND r.next_attempt_at <= now() AND u.status = 'deleted'
			ORDER BY r.next_attempt_at, r.id LIMIT $2`, app.ID, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AgentErasure, error) {
			var e AgentErasure
			err := r.Scan(&e.RunID, &e.TenantID, &e.Shared, &e.Service, &e.PersonID, &e.MapHash, &e.Attempts)
			return e, err
		})
		return err
	})
	return out, err
}

// ErrErasureReport is an agent's report that does not fit the run it names (422).
var ErrErasureReport = errors.New("the report is not an erasure report of this run's organisation")

// AgentErasureReport records the report `matura data agent` sends for one of the app's erase runs: erased ends it,
// running makes it due again at once, anything else holds it with a back-off, as Matura's own turns. The report is the
// agent's word; Matura cannot count in a database it holds no login for.
func (s *Store) AgentErasureReport(ctx context.Context, app App, runID uuid.UUID, rep datamap.Report) (DataRun,
	error) {
	var out DataRun
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var tenant *uuid.UUID
		var state, service string
		err := tx.QueryRow(ctx, `SELECT tenant_id, state, service FROM data_run WHERE id = $1 AND app_id = $2
			AND kind = 'erase' AND runner = 'agent' FOR UPDATE`, runID, app.ID).Scan(&tenant, &state, &service)
		if err != nil {
			return mapErr(err)
		}
		if state != "queued" {
			return fmt.Errorf("%w: the run has ended", ErrConflict)
		}
		// a run of the shared rows names no organisation: its report has none (an older agent's, the nil id)
		sameTenant := rep.TenantID == "" || rep.TenantID == uuid.Nil.String()
		if tenant != nil {
			sameTenant = rep.TenantID == tenant.String()
		}
		switch {
		case rep.Format != datamap.ReportFormat || rep.Kind != datamap.KindErase || !sameTenant:
			return &InvalidError{Msg: ErrErasureReport.Error()}
		case rep.Result != datamap.ResultErased && rep.Result != datamap.ResultRunning &&
			rep.Result != datamap.ResultRowsRemain && rep.Result != datamap.ResultUnproven &&
			rep.Result != datamap.ResultFailed:
			return &InvalidError{Msg: "result must be erased, running, rows_remain, unproven or failed"}
		}
		rep.Runner.By = datamap.ByAgent
		// the agent's word counts only for the map as it is now and as a person approved it: a report by another map
		// (an agent that still runs with an older one, a map changed since) is recorded as a held turn
		if rep.Result == datamap.ResultErased || rep.Result == datamap.ResultRunning {
			if code, err := agentEraseRefusal(ctx, tx, app.ID, service, rep.Map.Hash, tenant == nil); err != nil {
				return err
			} else if code != "" {
				rep.Result, rep.Error = datamap.ResultFailed, &datamap.RunError{Code: code}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE data_run SET attempts = attempts + 1, started_at = coalesce(started_at, now())
			WHERE id = $1`, runID); err != nil {
			return err
		}
		if err := finishErase(ctx, tx, runID, "queued", rep, ""); err != nil {
			return err
		}
		out, err = scanDataRun(tx.QueryRow(ctx, dataRunSelect(false)+` WHERE r.id = $1`, runID), false)
		return err
	})
	return out, err
}

// agentEraseRefusal says why an agent's report of an erasure by the map of hash cannot count as erased, or "": the
// service's map as it is now must mark a person, name the agent as who deletes, be approved by a person, and be the
// map the report was made by.
func agentEraseRefusal(ctx context.Context, tx pgx.Tx, appID uuid.UUID, service, hash string, shared bool) (string,
	error) {
	app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE id = $1`, appID))
	if err != nil {
		return "", err
	}
	if app.Manifest.Data == nil || app.Manifest.Data.Services[service] == nil {
		return "no-map", nil
	}
	m := *app.Manifest.Data.Services[service]
	switch {
	case !m.HasPerson() || (shared && !m.HasSharedPerson()):
		return "no-person-mark", nil
	case m.Delete.By != datamap.ByAgent:
		return "runner-changed", nil
	}
	var approved string
	err = tx.QueryRow(ctx, `SELECT map_hash FROM app_data_map_approval WHERE app_id = $1 AND service = $2`, appID,
		service).Scan(&approved)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "unapproved", nil
	case err != nil:
		return "", err
	case approved != m.Hash() || hash != approved:
		return "map-changed", nil
	}
	return "", nil
}

// AppErasureClaim records an app's own counts for the erasure of a person it was told about (delete.by: app): every
// such run of the app for the person becomes claimed, with the counts as the app's words. A run claimed less than a
// minute ago stays as it is, without another audit entry, as a repeated :deleted (claimBinding); it is counted in the
// answer all the same. ErrNotFound when the app has no erase run for the person.
func (s *Store) AppErasureClaim(ctx context.Context, app App, userID uuid.UUID, report *AppDataReport) (int, error) {
	n := 0
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		extra, _ := json.Marshal(map[string]any{"result": ResultClaimed, "app_report": report})
		var counted int64
		if report != nil {
			for _, v := range report.Counts {
				counted += v
			}
		}
		// locked first, so that of two calls at once the second sees the first one's claim
		rows, err := tx.Query(ctx, `SELECT id FROM data_run WHERE app_id = $1 AND subject_id = $2 AND kind = 'erase'
			AND runner = 'app' ORDER BY id FOR UPDATE`, app.ID, userID)
		if err != nil {
			return err
		}
		runs, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		if n = len(runs); n == 0 {
			return ErrNotFound
		}
		// heartbeat_at, which nothing else sets on a run of the app's, is when it was claimed. clock_timestamp: a call
		// that waited for the lock began before the claim it waited for
		rows, err = tx.Query(ctx, `UPDATE data_run SET result = $2, report = coalesce(report, '{}'::jsonb) || $3::jsonb,
				counted = $4, heartbeat_at = clock_timestamp()
			WHERE id = ANY ($1) AND (result IS DISTINCT FROM $2 OR heartbeat_at IS NULL
				OR heartbeat_at < clock_timestamp() - interval '1 minute')
			RETURNING id, tenant_id, service`, runs, ResultClaimed, extra, counted)
		// tenant_id is NULL for a run of the shared rows only: the installation's log
		if err != nil {
			return err
		}
		type claimed struct {
			id      uuid.UUID
			tenant  *uuid.UUID
			service string
		}
		var done []claimed
		var c claimed
		if _, err := pgx.ForEachRow(rows, []any{&c.id, &c.tenant, &c.service}, func() error {
			done = append(done, c)
			return nil
		}); err != nil {
			return err
		}
		for _, c := range done {
			logTenant, subject := uuid.Nil, sharedSubject(app.Slug, c.service)
			if c.tenant != nil {
				logTenant, subject = *c.tenant, bindingSubject(*c.tenant, app.Slug, c.service)
			}
			if err := audit(ctx, tx, logTenant, "app.person_erasure_claimed", subject, map[string]any{"app": app.Slug,
				"service": c.service, "run_id": c.id, "runner": "app", "person": Pseudonym(userID),
				"counts": report}); err != nil {
				return err
			}
		}
		return nil
	})
	return n, err
}

// UserDataErasures lists the erase runs of an erased person, oldest first, with their reports: the report per app
// that is kept with the erasure.
func (s *Store) UserDataErasures(ctx context.Context, userID uuid.UUID) ([]DataRun, error) {
	out := []DataRun{}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, dataRunSelect(true)+` WHERE r.kind = 'erase' AND r.subject_id = $1
			ORDER BY r.created_at, r.id`, userID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (DataRun, error) { return scanDataRun(r, true) })
		return err
	})
	return out, err
}

// VouchErasure is an operator's word for a held erase run (one that has not ended): it ends vouched, with the reason
// and what the last turn left in both audit logs. It stands in for an erasure that was tried and did not finish, or
// that nobody took for a day (eraseStale); ErrConflict for one that still has its turn to come.
func (s *Store) VouchErasure(ctx context.Context, sc Scope, runID uuid.UUID, reason string) (DataRun, error) {
	reason = strings.TrimSpace(reason)
	if n := len([]rune(reason)); n < 10 || n > 500 {
		return DataRun{}, &InvalidError{Msg: "reason must be 10 to 500 characters"}
	}
	var out DataRun
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		var tenant *uuid.UUID
		var subject uuid.UUID
		var slug, service, runner, state string
		var remaining int64
		var tried bool
		err := tx.QueryRow(ctx, `SELECT r.tenant_id, r.subject_id, a.slug, r.service, r.runner, r.state, r.remaining,
				coalesce(r.result, 'running') <> 'running' OR r.created_at < now() - make_interval(secs => $2)
			FROM data_run r JOIN app a ON a.id = r.app_id WHERE r.id = $1 AND r.kind = 'erase' FOR UPDATE OF r`, runID,
			eraseStale.Seconds()).
			Scan(&tenant, &subject, &slug, &service, &runner, &state, &remaining, &tried)
		if err != nil {
			return mapErr(err)
		}
		if state != "queued" {
			return fmt.Errorf("%w: the erasure has ended or is running; try again when it is not running", ErrConflict)
		}
		if !tried {
			return fmt.Errorf("%w: the erasure is under way or waits for its first turn; it can be vouched for once a turn "+
				"has stopped, or after a day", ErrConflict)
		}
		extra, _ := json.Marshal(map[string]any{"result": ResultVouched, "vouched": true})
		if _, err := tx.Exec(ctx, `UPDATE data_run SET state = 'succeeded', result = $2, final = true,
				report = coalesce(report, '{}'::jsonb) || $3::jsonb, finished_at = now(), next_attempt_at = NULL
			WHERE id = $1`, runID, ResultVouched, extra); err != nil {
			return err
		}
		subjectLine := sharedSubject(slug, service)
		data := map[string]any{"app": slug, "service": service, "run_id": runID, "runner": runner,
			"person": Pseudonym(subject), "remaining": remaining, "reason": reason}
		if tenant != nil { // a run of the shared rows only has the installation's log alone
			subjectLine = bindingSubject(*tenant, slug, service)
			if err := audit(ctx, tx, *tenant, "app.person_erasure_vouched", subjectLine, data); err != nil {
				return err
			}
		} else {
			data["scope"] = "shared"
		}
		if err := audit(ctx, tx, uuid.Nil, "app.person_erasure_vouched", subjectLine, data); err != nil {
			return err
		}
		out, err = scanDataRun(tx.QueryRow(ctx, dataRunSelect(true)+` WHERE r.id = $1`, runID), true)
		return err
	})
	return out, err
}
