// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
)

// Matura deletes (ADR 0012 §5.1 and §5.3, package W7). A service whose data map says `delete.by: matura` is not
// waited for: once its organisation is deleting and the binding retiring, the provisioner takes the binding and runs
// the engine's deletion in turns, with the registered delete login (`manager: app`) or the owner login Matura already
// holds for the app's shared database (`shared` + `platform`), against the map an operator approved. The binding is
// finished only after a deletion whose count afterwards is zero and proven; anything else holds it, with codes, and
// is tried again with a back-off. The app's own :deleted is recorded as a claim and changes nothing.

// DeleteJob is one turn of a deletion by Matura. What it says about the organisation and the binding was read, with
// the binding locked, in the transaction that took the job: the caller confirms the deletion to the engine only from
// it (datamap.ConfirmDeleting).
type DeleteJob struct {
	RunID     uuid.UUID
	TenantID  uuid.UUID
	AppID     uuid.UUID
	AppSlug   string
	Service   string
	BindingID uuid.UUID
	Manager   string // app or platform
	Mode      string
	// TenantStatus and BindingState are the organisation's status and the binding's state when the job was taken.
	TenantStatus string
	BindingState string
	Map          datamap.Map
	// ApprovedHash is the map hash a person approved for the service, "" when none: the deletion runs only when it is
	// the hash of the map (Map) and of the plan compiled from it.
	ApprovedHash string
	// Owner is true when Login is the owner login of the app's shared database (shared + platform), false for a
	// registered delete login.
	Owner bool
	Login DataLoginAccess
	// LoginID names the login in reports: the registered login's id, or "owner:<role>". Earlier turns' counts are
	// evidence for this one only when made with the same login since it last changed.
	LoginID string
	// Problem is a reason the turn cannot run (no approval, no login, ...): it is finished as failed without
	// connecting.
	Problem string
	// Before are the tables of this deletion's earlier turns that counted rows (same login and map), and Sample other
	// live organisations of the app: what shows, table by table, that the login sees the rows (datamap.Options).
	Before map[string]datamap.TableReport
	Sample []uuid.UUID
}

// deletesItself is the SQL condition that Matura deletes the binding row b's data itself: what the service's data map
// said (delete.by) when the organisation's deletion began (binding.data_delete_by, migration 0103), and for a binding
// that has no such record yet what the app row a's map says now. A manifest that changes delete.by in the middle of a
// deletion does not move it from one runner to another (review of W7, finding 2).
const deletesItself = `coalesce(b.data_delete_by, a.manifest #>> ARRAY['data', 'services', b.service, 'delete', 'by'],
	'') = 'matura'`

// deleteByNow is, for a row of binding (named binding), what its service's data map says now about who deletes: app
// without a map.
const deleteByNow = `(SELECT coalesce(a.manifest #>> ARRAY['data', 'services', binding.service, 'delete', 'by'], 'app')
	FROM app a WHERE a.id = binding.app_id)`

// recordDeleteBy writes who deletes on the retiring bindings of deleting organisations that have no record of it: the
// ones an older replica retired during a rolling upgrade.
func recordDeleteBy(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `UPDATE binding SET data_delete_by = `+deleteByNow+`
		-- organisation by organisation (OFFSET 0 keeps the inner query one), not by reading every binding
		WHERE id = ANY (ARRAY(SELECT old.id FROM tenant t CROSS JOIN LATERAL (SELECT b.id FROM binding b
				WHERE b.tenant_id = t.id AND b.state = 'retiring' AND b.data_delete_by IS NULL OFFSET 0) old
			WHERE t.status = 'deleting')) AND state = 'retiring' AND data_delete_by IS NULL`)
	return err
}

// heldWhere starts the end of a held deletion's line that names a table and a constraint of the app's database. An
// operator reads the whole line (binding.error); what an organisation's people and the app are told (Binding.Waiting)
// stops before it.
const heldWhere = "; where: "

// deletedByMatura is the SQL condition that Matura finished deleting the binding row b's data, or an operator gave
// their word for it: a final delete or vouch run.
const deletedByMatura = `EXISTS (SELECT 1 FROM data_run r WHERE r.binding_id = b.id AND r.final
	AND r.kind IN ('delete', 'vouch'))`

// bindingDeletesItself says whether Matura deletes the binding's data itself (deletesItself).
func bindingDeletesItself(ctx context.Context, tx pgx.Tx, bindingID uuid.UUID) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT `+deletesItself+` FROM binding b JOIN app a ON a.id = b.app_id WHERE b.id = $1`,
		bindingID).Scan(&ok)
	return ok, mapErr(err)
}

// recordMaturaClaim records an app's :deleted for a service Matura deletes itself as a claim run and an audit entry,
// and changes nothing of the binding: neither data_deleted_at (which would let the placement step drop a shared
// binding, or a check finish it) nor its back-off. A call repeated within a minute writes nothing.
func recordMaturaClaim(ctx context.Context, tx pgx.Tx, app App, b Binding, report *AppDataReport) error {
	var repeat bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM data_run WHERE binding_id = $1 AND kind = 'claim'
		AND created_at > now() - interval '1 minute')`, b.ID).Scan(&repeat); err != nil || repeat {
		return err
	}
	body := map[string]any{"format": datamap.ReportFormat, "kind": datamap.KindClaim, "result": "claimed",
		"app": app.Slug, "service": b.Service, "tenant_id": b.TenantID, "runner": map[string]any{"by": "app"},
		"app_report": report, "decides": false}
	raw, _ := json.Marshal(body)
	var counted int64
	if report != nil {
		for _, v := range report.Counts {
			counted += v
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, state, result,
			runner, actor, counted, report, started_at, finished_at)
		VALUES ($1, $2, $3, $4, $5, 'claim', 'succeeded', 'claimed', 'app', $6, $7, $8, now(), now())`,
		ids.New(), b.TenantID, app.ID, b.Service, b.ID, runActor(ctx), counted, raw); err != nil {
		return err
	}
	return audit(ctx, tx, b.TenantID, "binding.data_claimed", bindingSubject(b.TenantID, app.Slug, b.Service),
		map[string]any{"app": app.Slug, "service": b.Service, "runner": "app", "counts": report,
			"deleted_by": datamap.ByMatura})
}

// NextDeleteJob takes the next turn of a deletion by Matura that is due and marks it running, or answers ErrNotFound.
// A binding is due when its organisation is deleting, it is retiring, its service's map said delete.by: matura when
// the deletion began, it is app-managed or platform-managed shared Postgres, and its next attempt is due. A map that
// no longer says matura stops the turn before it connects (runner-changed): nobody else took the deletion over. A turn whose run has not reported for
// lease (the whole turn's time limit and more) was interrupted: it is closed as failed with what it had reported, and
// the binding is taken again lease after its turn began.
func (s *Store) NextDeleteJob(ctx context.Context, km secrets.KeyManager, lease time.Duration) (DeleteJob, error) {
	var j DeleteJob
	var instance *uuid.UUID
	var ownerRole *string
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE data_run SET state = 'failed', result = 'failed', finished_at = now(),
				expires_at = now() + make_interval(secs => $2),
				report = coalesce(report, jsonb_build_object('format', $3::text, 'kind', kind))
					|| jsonb_build_object('result', 'failed', 'error', jsonb_build_object('code', 'interrupted'))
			WHERE kind = 'delete' AND state = 'running' AND heartbeat_at < now() - make_interval(secs => $1)`,
			lease.Seconds(), dataRunRetention.Seconds(), datamap.ReportFormat); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT b.id, b.tenant_id, b.app_id, a.slug, b.service, b.manager, b.mode, b.state,
				t.status, b.instance_id, b.owner_role_name
			FROM binding b JOIN tenant t ON t.id = b.tenant_id JOIN app a ON a.id = b.app_id
			WHERE b.state = 'retiring' AND t.status = 'deleting' AND b.kind = 'postgres' AND b.next_attempt_at <= now()
				AND (b.manager = 'app' OR (b.manager = 'platform' AND b.mode = 'shared'))
				AND `+deletesItself+` AND NOT `+deletedByMatura+`
				AND NOT EXISTS (SELECT 1 FROM data_run r WHERE r.binding_id = b.id AND r.kind = 'delete'
					AND r.state IN ('queued', 'running'))
			ORDER BY b.next_attempt_at, b.id LIMIT 1 FOR UPDATE OF b SKIP LOCKED`).
			Scan(&j.BindingID, &j.TenantID, &j.AppID, &j.AppSlug, &j.Service, &j.Manager, &j.Mode, &j.BindingState,
				&j.TenantStatus, &instance, &ownerRole)
		if err != nil {
			return mapErr(err)
		}
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE id = $1`, j.AppID))
		if err != nil {
			return err
		}
		var hash string
		if app.Manifest.Data != nil && app.Manifest.Data.Services[j.Service] != nil { // as the condition above found
			j.Map = *app.Manifest.Data.Services[j.Service]
			hash = j.Map.Hash()
			if j.Map.Delete.By != datamap.ByMatura {
				// the deletion began as Matura's and the manifest now names another runner: neither goes on by itself
				j.Problem = "runner-changed"
			}
		} else {
			j.Problem = "no-map"
		}
		err = tx.QueryRow(ctx, `SELECT map_hash FROM app_data_map_approval WHERE app_id = $1 AND service = $2`,
			j.AppID, j.Service).Scan(&j.ApprovedHash)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// the binding waits its lease before it is taken again: a turn that ends records its outcome and sets when the
		// next is due; one that never ends is closed above
		if _, err := tx.Exec(ctx, `UPDATE binding SET next_attempt_at = now() + make_interval(secs => $2)
			WHERE id = $1`, j.BindingID, lease.Seconds()); err != nil {
			return err
		}
		j.RunID = ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, state, runner,
				actor, map_hash, started_at, heartbeat_at, attempts)
			VALUES ($1, $2, $3, $4, $5, 'delete', 'running', 'matura',
				'{"kind":"system","id":"00000000-0000-0000-0000-000000000000"}', $6, now(), now(), 1)`,
			j.RunID, j.TenantID, j.AppID, j.Service, j.BindingID, nullable(hash)); err != nil {
			return err
		}
		if j.Problem != "" {
			return nil
		}
		var since time.Time // the login's last change: earlier turns count as evidence only after it
		if j.Manager == "app" {
			var id uuid.UUID
			var host, db, user, sslmode, status string
			var port int
			var sealed []byte
			err := tx.QueryRow(ctx, `SELECT id, host, port, database_name, username, sslmode, secret, status, updated_at
				FROM app_data_login WHERE app_id = $1 AND service = $2 AND purpose = 'delete'`, j.AppID, j.Service).
				Scan(&id, &host, &port, &db, &user, &sslmode, &sealed, &status, &since)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				j.Problem = "no-delete-login"
				return nil
			case err != nil:
				return err
			}
			// a login is used only once its test passed (review M2)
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
			if instance == nil || ownerRole == nil {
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
		if j.Before, err = deleteEvidence(ctx, tx, j.BindingID, hash, j.LoginID, since); err != nil {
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
	})
	if err != nil {
		return j, err
	}
	if j.Owner && j.Problem == "" {
		// the shared roles' passwords are common to the app's shared bindings on the server; opened outside the
		// transaction, as it may call a key service
		_, owner, found, err := s.SharedRolePasswords(ctx, km, j.AppID, *instance, j.Service)
		if err != nil || !found || owner == "" {
			j.Problem = "owner-login"
		} else {
			j.Login.Password = owner
		}
	}
	return j, nil
}

// deleteEvidence are the tables earlier turns of this binding's deletion counted rows in, with the same map and
// login, made since the login last changed: the newest count of each table. A table an earlier turn emptied counts
// nothing in a later one, and its earlier count, under the same policies, is what shows that the login sees its rows
// (W5 review, finding 4).
func deleteEvidence(ctx context.Context, tx pgx.Tx, binding uuid.UUID, hash, login string,
	since time.Time) (map[string]datamap.TableReport, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (t->>'table') t FROM data_run r
			CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(r.report->'tables') = 'array'
				THEN r.report->'tables' ELSE '[]'::jsonb END) t
		WHERE r.binding_id = $1 AND r.kind = 'delete' AND r.runner = 'matura' AND r.map_hash = $2
			AND r.report #>> '{runner,login_id}' = $3 AND r.started_at >= $4
			AND jsonb_typeof(t->'counted') = 'number' AND (t->>'counted')::numeric > 0
		ORDER BY t->>'table', r.started_at DESC, r.id DESC`, binding, hash, login, since)
	if err != nil {
		return nil, err
	}
	out := map[string]datamap.TableReport{}
	var raw []byte
	_, err = pgx.ForEachRow(rows, []any{&raw}, func() error {
		var t datamap.TableReport
		if json.Unmarshal(raw, &t) == nil && t.Table != "" {
			out[t.Table] = t
		}
		return nil
	})
	return out, err
}

// DeleteProgress records how far a turn has come (the report after a batch) and that it is alive. It changes nothing
// once the turn was closed.
func (s *Store) DeleteProgress(ctx context.Context, runID uuid.UUID, rep datamap.Report) error {
	raw, err := capReport(rep)
	if err != nil {
		return err
	}
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE data_run SET heartbeat_at = now(), report = $2, counted = $3, deleted = $4,
			kept = $5, remaining = $6 WHERE id = $1 AND state = 'running'`, runID, raw, rep.Totals.Counted,
			rep.Totals.Deleted, rep.Totals.Kept, rep.Totals.Remaining)
		return err
	})
}

// FinishDeleteRun records a turn's report and lets it decide the binding, which must still be retiring: deleted
// finishes it (an app-managed binding is deleted at once; a platform-managed shared one is handed to the placement
// step, which marks it deleted), running (the budget ended between two batches) makes the next turn due at once, and
// anything else holds it with a line of codes and a back-off. detail is what a server said while connecting, for
// operators only; nothing the database said during the deletion is stored.
func (s *Store) FinishDeleteRun(ctx context.Context, j DeleteJob, rep datamap.Report, detail string) error {
	raw, err := capReport(rep)
	if err != nil {
		return err
	}
	var op []byte
	if detail != "" {
		op, _ = json.Marshal(map[string]string{"error": truncate(detail, 500)})
	}
	state := "succeeded"
	if rep.Result == datamap.ResultFailed {
		state = "failed"
	}
	final := rep.Result == datamap.ResultDeleted
	return s.tx(ctx, Scope{Operator: true, TenantID: j.TenantID}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE data_run SET state = $2, result = $3, map_hash = coalesce($4, map_hash),
				engine_version = $5, tables = $6, counted = $7, deleted = $8, kept = $9, remaining = $10, report = $11,
				operator_detail = $12, final = $13, finished_at = now(), heartbeat_at = now(),
				expires_at = CASE WHEN $13 THEN NULL ELSE now() + make_interval(secs => $14) END
			WHERE id = $1 AND state = 'running'`, j.RunID, state, rep.Result, nullable(rep.Map.Hash),
			nullable(rep.Runner.Engine), rep.Totals.Tables, rep.Totals.Counted, rep.Totals.Deleted, rep.Totals.Kept,
			rep.Totals.Remaining, raw, op, final, dataRunRetention.Seconds())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 { // closed meanwhile as interrupted
			return nil
		}
		b, err := scanBinding(tx.QueryRow(ctx, `SELECT `+bindingCols+` FROM binding WHERE id = $1 FOR UPDATE`, j.BindingID))
		if err != nil {
			return err
		}
		if b.State != "retiring" {
			return nil // finished some other way meanwhile (an operator's word): the run is a record only
		}
		subject := bindingSubject(b.TenantID, j.AppSlug, b.Service)
		switch rep.Result {
		case datamap.ResultDeleted:
			var deleted int64
			var turns int
			if err := tx.QueryRow(ctx, `SELECT coalesce(sum(deleted), 0), count(*) FROM data_run WHERE binding_id = $1
				AND kind = 'delete' AND runner = 'matura'`, b.ID).Scan(&deleted, &turns); err != nil {
				return err
			}
			if err := audit(ctx, tx, b.TenantID, "binding.data_deleted", subject, map[string]any{"app": j.AppSlug,
				"service": b.Service, "run_id": j.RunID, "runner": "matura", "totals": rep.Totals, "deleted": deleted,
				"turns": turns, "map_hash": rep.Map.Hash, "map_version": rep.Map.Version}); err != nil {
				return err
			}
			if b.Manager == "app" {
				v, err := nextVersion(ctx, tx)
				if err != nil {
					return err
				}
				out, err := scanBinding(tx.QueryRow(ctx, `UPDATE binding SET state = 'deleted', error = NULL, version = $2,
					data_deleted_at = coalesce(data_deleted_at, now()), data_held_at = NULL, attempts = 0,
					updated_at = now() WHERE id = $1 RETURNING `+bindingCols, b.ID, v))
				if err != nil {
					return err
				}
				return emitBinding(ctx, tx, "deleted", j.AppSlug, out)
			}
			// the shared database stays: the placement step marks the binding deleted (Postgres.Drop has nothing to
			// drop in shared mode), with its events, at its next turn
			_, err := tx.Exec(ctx, `UPDATE binding SET data_deleted_at = coalesce(data_deleted_at, now()), error = NULL,
				data_held_at = NULL, attempts = 0, next_attempt_at = now() WHERE id = $1`, b.ID)
			return err
		case datamap.ResultRunning:
			// the budget ended between two batches: the next turn goes on, after the loop's other work
			_, err := tx.Exec(ctx, `UPDATE binding SET attempts = 0, next_attempt_at = now(), data_held_at = NULL,
				error = CASE WHEN error LIKE 'data held%' THEN NULL ELSE error END WHERE id = $1`, b.ID)
			return err
		}
		return holdDeletion(ctx, tx, j, b, rep)
	})
}

// holdDeletion keeps a binding whose deletion turn did not end deleted retiring, says why in its error, and tries
// again after 1, 2, 4 … 60 minutes; after a turn whose statements took too long (too-slow) after an hour, doubling to
// a day, as a check that ran out of its budget, so that a database too slow for a turn is not scanned every few
// minutes. The first hold tells the app once and is audited, as a check's hold is, and is when the hold began
// (data_held_at).
func holdDeletion(ctx context.Context, tx pgx.Tx, j DeleteJob, b Binding, rep datamap.Report) error {
	line := deleteHoldLine(j.Service, rep)
	wasHeld := false
	if d, _ := heldDetail(b.Error); d != "" {
		wasHeld = true
	}
	var attempts int
	if err := tx.QueryRow(ctx, `UPDATE binding SET error = $2, attempts = attempts + 1,
		data_held_at = CASE WHEN $3 THEN coalesce(data_held_at, now()) ELSE now() END WHERE id = $1
		RETURNING attempts`, b.ID, line, wasHeld).Scan(&attempts); err != nil {
		return err
	}
	wait := holdBackoff(attempts)
	if rep.Error != nil && rep.Error.Code == "too-slow" {
		wait = budgetBackoff(attempts)
	}
	if _, err := tx.Exec(ctx, `UPDATE binding SET next_attempt_at = now() + make_interval(secs => $2) WHERE id = $1`,
		b.ID, wait.Seconds()); err != nil {
		return err
	}
	if wasHeld {
		return nil
	}
	subject := bindingSubject(b.TenantID, j.AppSlug, b.Service)
	held := map[string]any{"app": j.AppSlug, "service": b.Service, "run_id": j.RunID, "runner": "matura",
		"result": rep.Result, "totals": rep.Totals, "tables_with_rows": reportTablesWithRows(rep), "map_hash": rep.Map.Hash}
	if rep.Error != nil {
		held["code"] = rep.Error.Code
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return err
	}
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

// deleteHoldLine is what a held deletion's binding error says: counts and codes, never a server's name or a
// database's message. The names of a table and a constraint, which help an operator, come last, after heldWhere: what
// an organisation's people and the app are told stops before them (Binding.fillWaiting).
func deleteHoldLine(service string, r datamap.Report) string {
	switch r.Result {
	case datamap.ResultRowsRemain:
		return fmt.Sprintf("%sMatura's deletion left %d rows in %d tables (the app may still be writing for the "+
			"organisation, or a trigger kept them); see the report", heldCheck, r.Totals.Remaining,
			reportTablesWithRows(r))
	case datamap.ResultIncomplete:
		return heldCheck + "the data map does not cover every table of the database, so Matura's zero count proves " +
			"nothing; see the report"
	case datamap.ResultUnproven:
		return fmt.Sprintf("%sMatura deleted, but nothing showed that its login sees the rows of %d tables, so the "+
			"zero count there proves nothing; see the report", heldCheck, len(r.Runner.Unproven))
	}
	e := r.Error
	if e == nil {
		e = &datamap.RunError{Code: "unknown"}
	}
	where := ""
	if e.Table != "" {
		where = heldWhere + e.Table
		if e.Constraint != "" {
			where += " (constraint " + e.Constraint + ")"
		}
	}
	switch e.Code {
	case "unapproved":
		return heldCheck + "the data map of " + service + " awaits an operator's approval; Matura deletes only by a " +
			"map a person approved"
	case "map-changed":
		return heldCheck + "the data map of " + service + " changed since an operator approved it; an operator " +
			"approves it again"
	case "runner-changed":
		return heldCheck + "the data map of " + service + " said that Matura deletes when this deletion began, and " +
			"now names the app or its agent; Matura does not go on and nobody took over: an operator puts the map " +
			"back, or confirms the deletion once the data is known to be gone"
	case "no-map":
		return heldCheck + "the data map of " + service + " was removed after the deletion began; an operator puts " +
			"it back, or confirms the deletion once the data is known to be gone"
	case "no-delete-login":
		return heldCheck + "no delete login is registered for " + service + "; an operator registers and tests one, " +
			"or confirms the deletion"
	case "login-not-tested":
		return heldCheck + "the delete login has not been tested; an operator tests it"
	case "login-refused-by-test":
		return heldCheck + "the delete login failed its test (it may be a superuser, bypass row-level security, own " +
			"a table, or be able to truncate, insert or create); an operator registers one that passes"
	case "login-unreadable", "owner-login":
		return heldCheck + "Matura could not open the login it deletes with; an operator looks at the server's log"
	case "unreachable":
		return heldCheck + "the app's database could not be reached by the login Matura deletes with"
	case "login-refused":
		return heldCheck + "the app's database refused the login Matura deletes with"
	case "pooler":
		return heldCheck + "the address registered for the login Matura deletes with answers through a connection " +
			"pooler, where the lock that keeps two deletions apart is not safe; an operator registers the " +
			"database's own address"
	case "plan":
		return heldCheck + "the data map does not fit the app's database, or a finding stops deleting; nothing was " +
			"deleted; see the report"
	case "busy":
		return heldCheck + "another deletion of this organisation is running in the app's database (an agent or an " +
			"operator's command); Matura tries again"
	case "count-guard":
		return heldCheck + "a batch would have deleted more rows than were counted; the app may still be writing " +
			"for this organisation; see the report" + where
	case "cross-reference":
		return heldCheck + "a row that is not the organisation's points at its rows; nothing was deleted; see the " +
			"report" + where
	case "lock-timeout":
		return heldCheck + "the deletion waited too long for a lock; Matura tries again" + where
	case "too-slow":
		return heldCheck + "counting or deleting the organisation's rows takes longer than a turn of the deletion " +
			"allows, so this turn changed nothing and the deletion cannot finish this way; an operator gives the " +
			"database an index on the organisation's column or raises MATURA_DATA_CHECK_BUDGET, or deletes with " +
			"`matura data delete` and confirms the deletion; Matura tries again after an hour or more" + where
	case "sqlstate":
		return heldCheck + "the database refused a statement of the deletion (SQLSTATE " + e.SQLState + "); see the " +
			"report" + where
	case "interrupted":
		return heldCheck + "the deletion's turn ran out of time or was stopped; Matura goes on at the next turn" + where
	}
	return heldCheck + "the deletion stopped (" + e.Code + "); see the report" + where
}
