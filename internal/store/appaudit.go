// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// What apps write into an organisation's audit log of their own actions (technical specification §13.5).

// AppActionPrefix starts the action of every event an app wrote, app.event.<slug>.<name>, and of no other: whatever an
// app and its events are called, they cannot be taken for what Matura records itself.
const AppActionPrefix = "app.event."

const (
	maxAppEvents      = 50
	maxAppEventText   = 200     // characters of an id and of a summary
	maxAppEventData   = 4 << 10 // bytes, as stored
	appEventPast      = 30 * 24 * time.Hour
	appEventAhead     = 5 * time.Minute
	appEventNameWords = `[a-z][a-z0-9_]{0,39}`
)

var appEventName = regexp.MustCompile(`\A` + appEventNameWords + `(\.` + appEventNameWords + `){0,3}\z`)

// AppEvent is one action of an app, as the app reports it.
type AppEvent struct {
	ID      string          `json:"id"`      // the app's own id for what happened
	Name    string          `json:"name"`    // what happened: workflow.exported
	Summary string          `json:"summary"` // the same in a sentence (optional)
	For     string          `json:"for"`     // the person who did it, or for whom the agent did (optional)
	Agent   string          `json:"agent"`   // the agent or service account that did it (optional)
	Outcome string          `json:"outcome"` // ok (default), or refused: the app refused it
	Time    string          `json:"time"`    // RFC 3339 (default now)
	Data    json.RawMessage `json:"data"`    // an object with whatever else the app keeps (optional)
}

// AppEventError refuses a request because of one event of it, which Index names.
type AppEventError struct {
	Index int
	Msg   string
}

func (e *AppEventError) Error() string { return e.Msg }

// appEventRow is an AppEvent that was checked, as it is stored.
type appEventRow struct {
	name       string
	person     uuid.UUID
	agent      uuid.UUID
	id         string
	at         time.Time
	recordData map[string]any
}

// oneLine says whether s has no control character and no line separator.
func oneLine(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Zl, unicode.Zp) })
}

// check returns the event as it is stored, but for whom it names, or the field that is wrong and why.
func (e AppEvent) check(app App, now time.Time) (row appEventRow, field, msg string) {
	fail := func(field, msg string) (appEventRow, string, string) { return appEventRow{}, field, msg }
	if strings.TrimSpace(e.ID) == "" || utf8.RuneCountInString(e.ID) > maxAppEventText || !oneLine(e.ID) {
		return fail("id", "is required (at most 200 characters on one line)")
	}
	if !appEventName.MatchString(e.Name) {
		return fail("name", `must be one to four words joined by dots, each of a-z, 0-9 and _, starting with a letter `+
			`and at most 40 characters long, as in "workflow.exported"`)
	}
	if utf8.RuneCountInString(e.Summary) > maxAppEventText || !oneLine(e.Summary) {
		return fail("summary", "must be at most 200 characters on one line")
	}
	at := now
	if e.Time != "" {
		var err error
		if at, err = time.Parse(time.RFC3339, e.Time); err != nil {
			return fail("time", "must be a time like 2026-12-25T10:00:00Z")
		}
	}
	if at.After(now.Add(appEventAhead)) || at.Before(now.Add(-appEventPast)) {
		return fail("time", "must be within the last 30 days")
	}
	row = appEventRow{id: e.ID, name: e.Name, at: at, recordData: map[string]any{"app": app.Slug, "id": e.ID,
		"outcome": "ok", "occurred_at": at.UTC().Truncate(time.Microsecond)}}
	switch e.Outcome {
	case "", "ok":
	case "refused":
		row.recordData["outcome"] = "refused"
	default:
		return fail("outcome", "must be ok or refused")
	}
	if e.Summary != "" {
		row.recordData["summary"] = e.Summary
	}
	var err error
	if e.For != "" {
		if row.person, err = uuid.Parse(e.For); err != nil {
			return fail("for", notAPerson)
		}
	}
	if e.Agent != "" {
		if row.agent, err = uuid.Parse(e.Agent); err != nil {
			return fail("agent", notAnAgent)
		}
		row.recordData["agent"] = row.agent
	}
	if len(e.Data) > 0 && string(e.Data) != "null" {
		details, err := appEventDetails(e.Data)
		if err != nil {
			return fail("data", err.Error())
		}
		row.recordData["details"] = details
	}
	return row, "", ""
}

const (
	notAPerson = "must be the id of a person"
	notAnAgent = "must be the id of an agent or service account of this organisation"
)

// appEventDetails is an app's data as the audit log can keep it: an object, of a limited size, that reads back from the
// database as it was hashed.
func appEventDetails(raw json.RawMessage) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("must be a JSON object")
	}
	object, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("must be a JSON object")
	}
	if err := keepable(object); err != nil {
		return nil, err
	}
	b, err := json.Marshal(object)
	if err != nil {
		return nil, err
	}
	var kept any
	var canon bytes.Buffer
	dec = json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&kept); err != nil {
		return nil, err
	}
	if err := writeCanonical(&canon, kept); err != nil {
		return nil, err
	}
	if canon.Len() > maxAppEventData {
		return nil, fmt.Errorf("must be at most %d bytes", maxAppEventData)
	}
	return object, nil
}

// keepable refuses what PostgreSQL's jsonb cannot hold, and writes numbers the way it gives them back: 1e6 is kept as
// 1000000 and -0.0 as 0, and an event hashed with the app's spelling would not verify.
func keepable(v any) error {
	number := func(n json.Number) (any, error) {
		if i, err := strconv.ParseInt(string(n), 10, 64); err == nil {
			return i, nil
		}
		f, err := strconv.ParseFloat(string(n), 64)
		if err != nil {
			return nil, fmt.Errorf("has a number that is too large")
		}
		return f, nil
	}
	one := func(v any) (any, error) {
		switch x := v.(type) {
		case json.Number:
			return number(x)
		case string:
			if strings.ContainsRune(x, 0) {
				return nil, fmt.Errorf("has a null character")
			}
		}
		return v, keepable(v)
	}
	var err error
	switch x := v.(type) {
	case []any:
		for i := range x {
			if x[i], err = one(x[i]); err != nil {
				return err
			}
		}
	case map[string]any:
		for k := range x {
			if strings.ContainsRune(k, 0) {
				return fmt.Errorf("has a null character")
			}
			if x[k], err = one(x[k]); err != nil {
				return err
			}
		}
	}
	return nil
}

// RecordAppEvents writes an app's events into the organisation's audit log, all or none. An event that names an agent
// has the agent as its actor, on behalf of the person it names; one that names only a person has the person; any
// other has the app. That is the app's word, as an oversight record is: the action and the app in the data say so.
//
// A person who was not a member with an active account at the time of the event, as far as is known, is not its actor:
// their id is kept in the data as unconfirmed_for. The answer does not say so, or an app could ask whom the
// organisation knows.
func (s *Store) RecordAppEvents(ctx context.Context, app App, tenantID uuid.UUID, events []AppEvent) error {
	if len(events) == 0 || len(events) > maxAppEvents {
		return invalid("events must hold 1 to %d events", maxAppEvents)
	}
	refuse := func(i int, field, msg string) error {
		return &AppEventError{Index: i, Msg: fmt.Sprintf("events[%d].%s %s", i, field, msg)}
	}
	rows, now := make([]appEventRow, len(events)), time.Now()
	for i, e := range events {
		var field, msg string
		if rows[i], field, msg = e.check(app, now); field != "" {
			return refuse(i, field, msg)
		}
	}
	return s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		if err := tenantUsesApp(ctx, tx, tenantID, app.ID); err != nil {
			return err
		}
		if err := tenantOpenToApps(ctx, tx, tenantID); err != nil {
			return err
		}
		// whom the events name, each looked up once, before the first event takes the chain's head
		people, agents := map[uuid.UUID]appEventPerson{}, map[uuid.UUID]string{}
		for i, r := range rows {
			p, known := people[r.person]
			if r.person != uuid.Nil && !known {
				var err error
				if p, err = readAppEventPerson(ctx, tx, tenantID, r.person); err != nil {
					return err
				}
				people[r.person] = p
			}
			if r.person != uuid.Nil {
				if p.memberAt(r.at) {
					r.recordData["for"] = r.person
				} else {
					r.recordData["unconfirmed_for"] = r.person
					rows[i].person = uuid.Nil
				}
			}
			if _, known := agents[r.agent]; r.agent != uuid.Nil && !known {
				var kind string
				err := tx.QueryRow(ctx, `SELECT kind FROM agent WHERE id = $1 AND tenant_id = $2 AND status <> 'deleted'`,
					r.agent, tenantID).Scan(&kind)
				if err == pgx.ErrNoRows {
					return refuse(i, "agent", notAnAgent)
				}
				if err != nil {
					return err
				}
				agents[r.agent] = kind
			}
		}
		base := ActorFrom(ctx) // the app
		for _, r := range rows {
			actor := base
			switch {
			case r.agent != uuid.Nil:
				actor.Kind, actor.ID, actor.Email, actor.OnBehalfOf = agents[r.agent], r.agent, "", r.person
			case r.person != uuid.Nil:
				actor.Kind, actor.ID, actor.Email = "user", r.person, people[r.person].email
			}
			// escaped, so that an id with slashes does not read as another resource
			target := "tenants/" + tenantID.String() + "/apps/" + app.Slug + "/events/" + url.PathEscape(r.id)
			if err := audit(WithActor(ctx, actor), tx, tenantID, AppActionPrefix+app.Slug+"."+r.name, target, r.recordData); err != nil {
				return err
			}
		}
		return nil
	})
}

// tenantOpenToApps refuses what an app sends about an organisation that is suspended or being deleted.
func tenantOpenToApps(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM tenant WHERE id = $1`, tenantID).Scan(&status); err != nil {
		return mapErr(err)
	}
	switch status {
	case "suspended", "pending_deletion", "deleting":
		return ErrTenantSuspended
	case "deleted":
		return ErrNotFound
	}
	return nil
}

// appEventPerson is when somebody was a member of the organisation with an active account. The zero value never was.
type appEventPerson struct {
	email        string
	from         time.Time
	until        *time.Time // when the membership ended or was deactivated; nil: it is active
	accountUntil *time.Time // when the account was deactivated or erased; nil: it is active
}

// memberAt says whether they were a member at that time. Of someone who is one now it does not ask since when.
func (p appEventPerson) memberAt(at time.Time) bool {
	switch {
	case p.from.IsZero(), p.accountUntil != nil && at.After(*p.accountUntil):
		return false
	case p.until != nil:
		return !at.Before(p.from) && !at.After(*p.until)
	}
	return true
}

// readAppEventPerson reads the rows of a membership and its account, which stay after both have ended. The row's last
// change stands for the end: it can be later (a deactivated member who is removed), which gives an app nothing, as the
// time of an event is its word too. The address of someone who left is left out once their account has changed since.
func readAppEventPerson(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) (appEventPerson, error) {
	var p appEventPerson
	err := tx.QueryRow(ctx, `SELECT CASE WHEN m.status = 'active' OR u.updated_at <= m.updated_at THEN coalesce(u.email, '')
			ELSE '' END, m.joined_at, CASE WHEN m.status <> 'active' THEN m.updated_at END,
			CASE WHEN u.status <> 'active' THEN u.updated_at END
		FROM membership m JOIN app_user u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.user_id = $2 AND u.kind = 'human'`, tenantID, userID).
		Scan(&p.email, &p.from, &p.until, &p.accountUntil)
	if err == pgx.ErrNoRows {
		return appEventPerson{}, nil
	}
	return p, err
}
