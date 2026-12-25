// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Actor is who caused a change, as the audit log records it. The API puts it in the request context; work with no
// actor in its context (the provisioner, the relay) is recorded as "system".
type Actor struct {
	// user, operator, app, system, agent, service, directory (a SCIM connection) or operator-token (an operator API
	// token, whose id is ID)
	Kind  string
	ID    uuid.UUID
	Email string
	// OnBehalfOf is the person an agent acts for in a delegated call (token act claim): ID is then the agent.
	OnBehalfOf uuid.UUID
	// Via says the change was made through the in-product assistant (docs/review/2026-11-29-assistant.md §9). Only
	// package api sets it, from a context value the assistant's dispatcher puts on its own requests.
	Via       *Via
	RequestID string
	IP        string
	UserAgent string
}

// Via is how a change was made when not directly: through the assistant, in a conversation, confirming an action.
type Via struct {
	Kind         string `json:"kind"` // "assistant"
	Conversation string `json:"conversation,omitempty"`
	Action       string `json:"action,omitempty"`
}

// ViaAssistant is Via.Kind for changes made through the in-product assistant.
const ViaAssistant = "assistant"

type actorKey struct{}

func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

func ActorFrom(ctx context.Context) Actor {
	a, _ := ctx.Value(actorKey{}).(Actor)
	if a.Kind == "" {
		a.Kind = "system"
	}
	return a
}

// AuditEvent is one record of the audit log. Hash covers every field but ID (see Canonical).
type AuditEvent struct {
	ID        int64           `json:"id"`
	TenantID  *uuid.UUID      `json:"tenant_id"`
	Seq       int64           `json:"seq"`
	Time      time.Time       `json:"time"`
	Actor     AuditActor      `json:"actor"`
	Action    string          `json:"action"`
	Target    string          `json:"target"`
	RequestID string          `json:"request_id"`
	IP        string          `json:"ip"`
	UserAgent string          `json:"user_agent"`
	Data      json.RawMessage `json:"data"`
	PrevHash  string          `json:"prev_hash"` // hex
	Hash      string          `json:"hash"`      // hex
	// Redacted marks an event shown with an erased user's email or name replaced by their pseudonym (§14.3): its
	// Hash is the stored event's, so it no longer recomputes from the fields shown, but the next event still links
	// to it.
	Redacted bool `json:"redacted,omitempty"`
}

type AuditActor struct {
	Kind       string     `json:"kind"`
	ID         *uuid.UUID `json:"id"`
	Email      string     `json:"email"`
	OnBehalfOf *uuid.UUID `json:"on_behalf_of,omitempty"` // delegated agent calls (TS15)
	Via        *Via       `json:"via,omitempty"`          // made through the assistant (§9)
}

var genesis = make([]byte, sha256.Size)

// Canonical is the byte string an event's hash is computed over: a JSON object of every field except id, hash and
// the event's own position in the response, with keys sorted, no insignificant whitespace, HTML characters not
// escaped, null strings written as "", the time in UTC with microseconds, and numbers in data written as integers
// when they are integers and in Go's shortest float form otherwise.
func (e AuditEvent) Canonical() ([]byte, error) {
	var data any
	if len(e.Data) > 0 {
		dec := json.NewDecoder(bytes.NewReader(e.Data))
		dec.UseNumber()
		if err := dec.Decode(&data); err != nil {
			return nil, err
		}
	}
	str := func(id *uuid.UUID) string {
		if id == nil {
			return ""
		}
		return id.String()
	}
	actor := map[string]any{"kind": e.Actor.Kind, "id": str(e.Actor.ID), "email": e.Actor.Email}
	if e.Actor.OnBehalfOf != nil { // only delegated events carry it, so older events hash as before
		actor["on_behalf_of"] = str(e.Actor.OnBehalfOf)
	}
	if v := e.Actor.Via; v != nil { // likewise only events made through the assistant
		via := map[string]any{"kind": v.Kind}
		if v.Conversation != "" {
			via["conversation"] = v.Conversation
		}
		if v.Action != "" {
			via["action"] = v.Action
		}
		actor["via"] = via
	}
	rec := map[string]any{
		"tenant_id":  str(e.TenantID),
		"seq":        json.Number(strconv.FormatInt(e.Seq, 10)),
		"time":       e.Time.UTC().Format("2006-01-02T15:04:05.000000Z"),
		"actor":      actor,
		"action":     e.Action,
		"target":     e.Target,
		"request_id": e.RequestID,
		"ip":         e.IP,
		"user_agent": e.UserAgent,
		"data":       data,
		"prev_hash":  e.PrevHash,
	}
	var b bytes.Buffer
	if err := writeCanonical(&b, rec); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// ComputeHash returns the hex SHA-256 of the canonical form.
func (e AuditEvent) ComputeHash() (string, error) {
	c, err := e.Canonical()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(c)
	return hex.EncodeToString(sum[:]), nil
}

func writeCanonical(b *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case string:
		var s bytes.Buffer
		enc := json.NewEncoder(&s)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(x); err != nil {
			return err
		}
		b.Write(bytes.TrimSuffix(s.Bytes(), []byte("\n")))
	case json.Number:
		if i, err := strconv.ParseInt(string(x), 10, 64); err == nil {
			b.WriteString(strconv.FormatInt(i, 10))
			return nil
		}
		f, err := strconv.ParseFloat(string(x), 64)
		if err != nil {
			return err
		}
		// 1e6, 1000000.0 and -0.0 are integers too: PostgreSQL's jsonb gives them back as 1000000 and 0, so hashed as
		// floats they would not verify. What it gives back never has that form, so no stored event hashes otherwise.
		if f == math.Trunc(f) && f >= -1<<63 && f < 1<<63 {
			b.WriteString(strconv.FormatInt(int64(f), 10))
			return nil
		}
		b.WriteString(strconv.FormatFloat(f, 'g', -1, 64))
	case []any:
		b.WriteByte('[')
		for i, el := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeCanonical(b, el); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeCanonical(b, k); err != nil {
				return err
			}
			b.WriteByte(':')
			if err := writeCanonical(b, x[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("canonical json: unexpected %T", v)
	}
	return nil
}

// What one event may hold. Callers choose targets and data, and the installation chain is never pruned, so no event
// can be made to store megabytes, whoever writes it.
const (
	maxAuditTarget = 512      // bytes
	maxAuditData   = 64 << 10 // bytes of the encoded data
	// what is kept of data over the cap: its short fields, up to this much
	maxAuditKeptField = 1 << 10
	maxAuditKept      = 16 << 10
)

// capAuditData returns data as it is stored. Data over the cap is replaced by an object that keeps its short fields,
// names the others and gives the size and SHA-256 of what was cut, so that it can be matched with a copy held
// elsewhere. No part of a long value is kept: readers hide an erased user's email only where it is a whole value
// (§14.3), which a cut one would no longer be.
func capAuditData(raw []byte) ([]byte, error) {
	if len(raw) <= maxAuditData {
		return raw, nil
	}
	sum := sha256.Sum256(raw)
	out := map[string]any{"_truncated": true, "_bytes": len(raw), "_sha256": hex.EncodeToString(sum[:])}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil {
		names := make([]string, 0, len(fields))
		for name := range fields {
			names = append(names, name)
		}
		sort.Strings(names)
		kept, dropped := 0, 0
		var omitted []string
		for _, name := range names {
			if n := len(name) + len(fields[name]); n <= maxAuditKeptField && kept+n <= maxAuditKept {
				out[name], kept = fields[name], kept+n
				continue
			}
			if dropped++; len(omitted) < 20 {
				omitted = append(omitted, truncate(name, 64))
			}
		}
		out["_omitted"], out["_omitted_count"] = omitted, dropped
	}
	return json.Marshal(out)
}

// audit appends an event to the tenant's chain (uuid.Nil: the installation chain) in the caller's transaction, so
// the record commits or rolls back with the change. Locking the chain's head row orders writers.
func audit(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, action, target string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if string(raw) == "null" {
		raw = []byte("{}")
	}
	if raw, err = capAuditData(raw); err != nil {
		return err
	}
	target = truncate(target, maxAuditTarget)
	a := ActorFrom(ctx)
	var prevSeq int64
	var prev []byte
	if err := tx.QueryRow(ctx, `INSERT INTO audit_chain (chain, seq, hash) VALUES ($1, 0, $2)
		ON CONFLICT (chain) DO UPDATE SET chain = EXCLUDED.chain RETURNING seq, hash`, tenantID, genesis).
		Scan(&prevSeq, &prev); err != nil {
		return err
	}
	e := AuditEvent{Seq: prevSeq + 1, Time: time.Now().UTC().Truncate(time.Microsecond),
		Actor: AuditActor{Kind: a.Kind, Email: a.Email}, Action: action, Target: target, RequestID: a.RequestID,
		IP: a.IP, UserAgent: truncate(a.UserAgent, 512), Data: raw, PrevHash: hex.EncodeToString(prev)}
	if tenantID != uuid.Nil {
		e.TenantID = &tenantID
	}
	if a.ID != uuid.Nil {
		e.Actor.ID = &a.ID
	}
	if a.OnBehalfOf != uuid.Nil {
		e.Actor.OnBehalfOf = &a.OnBehalfOf
	}
	var via []byte
	if a.Via != nil && a.Via.Kind != "" {
		v := *a.Via
		e.Actor.Via = &v
		if via, err = json.Marshal(v); err != nil {
			return err
		}
	}
	canon, err := e.Canonical()
	if err != nil {
		return err
	}
	sum := sha256.Sum256(canon)
	// data is stored as written into the hash, so a reader recomputes the same bytes
	var dataCanon bytes.Buffer
	var parsed any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		return err
	}
	if err := writeCanonical(&dataCanon, parsed); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_event (tenant_id, seq, time, actor_kind, actor_id, actor_email,
		action, target, request_id, ip, user_agent, data, prev_hash, hash, actor_on_behalf_of, via)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
		e.TenantID, e.Seq, e.Time, e.Actor.Kind, e.Actor.ID, nullable(e.Actor.Email), action, target,
		nullable(e.RequestID), nullable(e.IP), nullable(e.UserAgent), dataCanon.Bytes(), prev, sum[:],
		e.Actor.OnBehalfOf, via); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE audit_chain SET seq = $2, hash = $3 WHERE chain = $1`, tenantID, e.Seq, sum[:])
	return err
}

// auditOperator repeats in the installation chain what an operator did to a tenant with operator powers, so that
// operators' actions can be reviewed without reading any tenant's log (technical specification §13.1). data holds
// what the operator set, never what the tenant keeps. It does nothing for anyone else. Call it after the change's
// other records: the installation chain's head is then held for the shortest time, and taken last. An operator
// token's work is an operator's.
func auditOperator(ctx context.Context, tx pgx.Tx, sc Scope, tenantID uuid.UUID, action string, data map[string]any) error {
	if kind := ActorFrom(ctx).Kind; !sc.Operator || (kind != "operator" && kind != OperatorActorKind) {
		return nil
	}
	return audit(ctx, tx, uuid.Nil, "operator."+action, "tenants/"+tenantID.String(), data)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// RecordAudit writes an event that goes with no change of its own: a refused request, an export. tenantID
// uuid.Nil records it in the installation chain.
func (s *Store) RecordAudit(ctx context.Context, sc Scope, tenantID uuid.UUID, action, target string, data any) error {
	if tenantID != uuid.Nil {
		sc = sc.InTenant(tenantID)
	}
	return s.tx(ctx, sc, func(tx pgx.Tx) error { return audit(ctx, tx, tenantID, action, target, data) })
}

const auditCols = `id, tenant_id, seq, time, actor_kind, actor_id, coalesce(actor_email, ''), action, target,
	coalesce(request_id, ''), coalesce(ip, ''), coalesce(user_agent, ''), data, prev_hash, hash, actor_on_behalf_of, via`

func scanAudit(row pgx.Row) (AuditEvent, error) {
	var e AuditEvent
	var prev, hash, via []byte
	err := row.Scan(&e.ID, &e.TenantID, &e.Seq, &e.Time, &e.Actor.Kind, &e.Actor.ID, &e.Actor.Email, &e.Action,
		&e.Target, &e.RequestID, &e.IP, &e.UserAgent, &e.Data, &prev, &hash, &e.Actor.OnBehalfOf, &via)
	if err == nil && len(via) > 0 && string(via) != "null" {
		var v Via
		if err = json.Unmarshal(via, &v); err == nil {
			e.Actor.Via = &v
		}
	}
	e.Time = e.Time.UTC()
	e.PrevHash, e.Hash = hex.EncodeToString(prev), hex.EncodeToString(hash)
	return e, mapErr(err)
}

// AuditQuery filters the audit log. Tenant nil with Installation false means every event the scope can see.
type AuditQuery struct {
	Tenant       *uuid.UUID
	Installation bool     // only installation events (tenant_id NULL); operators only
	Actor        string   // user or app id, or an email address
	Action       string   // prefix, e.g. "membership." or "invitation.created"
	Actions      []string // prefixes, any of them
	Via          string   // only events made this way, e.g. ViaAssistant
	Refused      bool     // only refused requests and tokens, and what an app says it refused
	From, To     *time.Time
	Before       int64 // cursor: events with a smaller id
	Limit        int   // rowLimit
}

// ListAudit returns events newest first. The caller pages on with Before set to the last id it got.
func (s *Store) ListAudit(ctx context.Context, sc Scope, q AuditQuery) ([]AuditEvent, error) {
	where, args := q.where()
	args = append(args, rowLimit(q.Limit))
	var out []AuditEvent
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		if erased, err := erasedEmail(ctx, tx, q.Actor); err != nil || erased {
			return err // an erased user cannot be found by their old address
		}
		rows, err := tx.Query(ctx, `SELECT `+auditCols+` FROM audit_event WHERE `+where+
			` ORDER BY id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AuditEvent, error) { return scanAudit(r) })
		if err != nil {
			return err
		}
		return redactEvents(ctx, tx, out)
	})
	return out, err
}

func (q AuditQuery) where() (string, []any) {
	conds := []string{"true"}
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(cond, "$?", "$"+strconv.Itoa(len(args))))
	}
	if q.Tenant != nil {
		add("tenant_id = $?", *q.Tenant)
	} else if q.Installation {
		conds = append(conds, "tenant_id IS NULL")
	}
	if q.Actor != "" {
		if id, err := uuid.Parse(q.Actor); err == nil {
			add("(actor_id = $? OR actor_on_behalf_of = $?)", id)
		} else {
			add("lower(actor_email) = lower($?)", q.Actor)
		}
	}
	if q.Via != "" {
		add("via ->> 'kind' = $?", q.Via)
	}
	if q.Refused {
		conds = append(conds, `(action IN ('authz.denied', 'agent.token_refused')
			OR (action LIKE 'app.event.%' AND data ->> 'outcome' = 'refused'))`)
	}
	prefix := func(s string) string {
		return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s) + "%"
	}
	if q.Action != "" {
		add("action LIKE $?", prefix(q.Action))
	}
	if len(q.Actions) > 0 {
		prefixes := make([]string, len(q.Actions))
		for i, a := range q.Actions {
			prefixes[i] = prefix(a)
		}
		add("action LIKE ANY ($?::text[])", prefixes)
	}
	if q.From != nil {
		add("time >= $?", *q.From)
	}
	if q.To != nil {
		add("time < $?", *q.To)
	}
	if q.Before > 0 {
		add("id < $?", q.Before)
	}
	return strings.Join(conds, " AND "), args
}

// AuditChain returns a tenant's events (uuid.Nil: installation events) with seq after `after`, oldest first, for
// export and streaming, with erased users pseudonymised. From and To narrow it by time.
func (s *Store) AuditChain(ctx context.Context, sc Scope, tenantID uuid.UUID, after int64, limit int, from, to *time.Time) ([]AuditEvent, error) {
	return s.auditChain(ctx, sc, tenantID, after, limit, from, to, true)
}

func (s *Store) auditChain(ctx context.Context, sc Scope, tenantID uuid.UUID, after int64, limit int, from, to *time.Time, redact bool) ([]AuditEvent, error) {
	var out []AuditEvent
	if tenantID != uuid.Nil {
		sc = sc.InTenant(tenantID)
	}
	err := s.tx(ctx, sc, func(tx pgx.Tx) (err error) {
		out, err = chainPage(ctx, tx, tenantID, after, limit, from, to)
		if err != nil || !redact {
			return err
		}
		return redactEvents(ctx, tx, out)
	})
	return out, err
}

// redactEvents pseudonymises the erased users the events mention.
func redactEvents(ctx context.Context, tx pgx.Tx, events []AuditEvent) error {
	red, err := redactorFor(ctx, tx, events)
	if err != nil {
		return err
	}
	for i := range events {
		red.event(&events[i])
	}
	return nil
}

// chainPage reads up to limit events of a chain after the one at the position; fewer only at the chain's end. A chain's
// events have ids in the order of their seq, since the writer holds the chain's head row when it takes both (audit), so
// they are read by id, on the index audit_event_tenant. The index on the chain and seq cannot serve this: under
// row-level security Postgres takes coalesce() in a condition for one that may leak.
func chainPage(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, after int64, limit int, from, to *time.Time) ([]AuditEvent, error) {
	first, err := chainEventID(ctx, tx, tenantID, after)
	if err != nil {
		return nil, err
	}
	read := func(events string, last int64, limit int) ([]AuditEvent, error) {
		rows, err := tx.Query(ctx, `SELECT `+auditCols+` FROM audit_event WHERE `+events+` AND id <= $4 AND seq > $2
			AND ($6::timestamptz IS NULL OR time >= $6) AND ($7::timestamptz IS NULL OR time < $7)
			ORDER BY tenant_id, id LIMIT $5`, tenantID, after, first, last, limit, from, to)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AuditEvent, error) { return scanAudit(r) })
	}
	if from != nil || to != nil { // how far such a page reaches is not known
		return read(chainAfter(tenantID, "$3"), math.MaxInt64, limit)
	}
	// Where the page ends is looked up too: with the limit alone, Postgres may read and sort the rest of the chain. One
	// turn fills the page unless events are missing from the chain.
	between := `tenant_id = $1 AND id > $3`
	if tenantID == uuid.Nil {
		between = chainAfter(tenantID, "$3")
	}
	var out []AuditEvent
	for len(out) < limit {
		var id, seq int64
		err := tx.QueryRow(ctx, `SELECT id, seq FROM audit_event WHERE `+chainAfter(tenantID, "$2")+`
			ORDER BY tenant_id, id LIMIT 1`, tenantID, first).Scan(&id, &seq)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return nil, err
		}
		last, err := chainEventID(ctx, tx, tenantID, max(seq-1, after)+int64(limit-len(out)))
		if err != nil {
			return nil, err
		}
		first, last = id-1, max(last, id)
		page, err := read(between, last, limit-len(out))
		if err != nil {
			return nil, err
		}
		out, first = append(out, page...), last
	}
	return out, nil
}

// chainAfter is the condition of the events of the chain $1 with an id after one. With an ORDER BY tenant_id, id only
// audit_event_tenant fits it: given tenant_id = and an id with no upper end, Postgres may walk the primary key instead,
// over the events of every other chain (as migration 0109 says).
func chainAfter(tenantID uuid.UUID, after string) string {
	if tenantID == uuid.Nil {
		return `$1 = '00000000-0000-0000-0000-000000000000'::uuid AND tenant_id IS NULL AND id > ` + after
	}
	return `(tenant_id, id) > ($1::uuid, ` + after + `) AND (tenant_id, id) <= ($1::uuid, 9223372036854775807)`
}

// chainEventID is the id of the last event of a chain up to the position, or 0 when there is none. No index lists a
// chain by seq, so it halves the range of ids until one is left; each step looks at one event.
func chainEventID(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, seq int64) (id int64, err error) {
	if seq <= 0 {
		return 0, nil
	}
	// low is such an event's id, and every event after high is past the position. below is a column of the step before:
	// computed where it is used, it would keep the index from serving the condition
	err = tx.QueryRow(ctx, `WITH RECURSIVE r (low, high, below) AS (
			SELECT 0::bigint, h.id, h.id / 2 FROM (SELECT coalesce((SELECT id FROM audit_event WHERE `+
		chainAfter(tenantID, "0")+` ORDER BY tenant_id DESC, id DESC LIMIT 1), 0) AS id) h
		UNION ALL
			SELECT n.low, n.high, n.low + (n.high - n.low) / 2 FROM (
				SELECT CASE WHEN e.seq <= $2 THEN e.id ELSE r.low END AS low, CASE WHEN e.seq <= $2 THEN r.high ELSE r.below END AS high
				FROM r LEFT JOIN LATERAL (SELECT id, seq FROM audit_event WHERE `+chainAfter(tenantID, "r.below")+`
					ORDER BY tenant_id, id LIMIT 1) e ON true
				WHERE r.low < r.high) n
		) SELECT low FROM r WHERE low >= high`, tenantID, seq).Scan(&id)
	return id, err
}

// AuditVerification is the result of recomputing a chain.
type AuditVerification struct {
	OK         bool        `json:"ok"`         // everything up to HeadSeq was checked, or was at CheckedAt, and holds
	Events     int64       `json:"events"`     // events from the anchor to VerifiedSeq
	AnchorSeq  int64       `json:"anchor_seq"` // events up to here were purged by retention; checking starts after
	AnchorHash string      `json:"anchor_hash"`
	HeadSeq    int64       `json:"head_seq"`
	HeadHash   string      `json:"head_hash"`
	FirstBreak *AuditBreak `json:"first_break"`
	// Complete: the check reached the chain's head or a break. When it is false OK is false too, though no break is
	// known: the check ran out of time at VerifiedSeq.
	Complete     bool   `json:"complete"`
	VerifiedSeq  int64  `json:"verified_seq"`
	VerifiedHash string `json:"-"`
	// CheckedAt is when the stored result was made; nil in the answer of a check that ran for this call.
	CheckedAt *time.Time `json:"checked_at"`
}

type AuditBreak struct {
	Seq    int64  `json:"seq"`
	ID     int64  `json:"id,omitempty"`
	Reason string `json:"reason"`
}

// auditHead is what a chain records about itself.
type auditHead struct {
	headSeq, anchorSeq   int64
	headHash, anchorHash string
}

func (s *Store) auditHead(ctx context.Context, sc Scope, tenantID uuid.UUID) (auditHead, error) {
	var out auditHead
	var head, anchor []byte
	if tenantID != uuid.Nil {
		sc = sc.InTenant(tenantID)
	}
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT seq, hash, anchor_seq, anchor_hash FROM audit_chain WHERE chain = $1`, tenantID).
			Scan(&out.headSeq, &head, &out.anchorSeq, &anchor)
		if errors.Is(err, pgx.ErrNoRows) {
			head = genesis
			return nil
		}
		return err
	})
	if err != nil {
		return out, err
	}
	if out.anchorSeq == 0 || len(anchor) == 0 {
		out.anchorSeq, anchor = 0, genesis
	}
	out.headHash, out.anchorHash = hex.EncodeToString(head), hex.EncodeToString(anchor)
	return out, nil
}

// VerifyAudit recomputes every hash in the chain from its anchor (the genesis, or the last event retention purged),
// checks each event links to the one before, that no position is missing, and that the chain ends at the recorded
// head. It reports the first break. It reads the stored events, never the pseudonymised ones. It takes as long as the
// chain is long: a request uses VerifyAuditFrom.
func (s *Store) VerifyAudit(ctx context.Context, sc Scope, tenantID uuid.UUID) (AuditVerification, error) {
	return s.VerifyAuditFrom(ctx, sc, tenantID, 0, "", 0)
}

// auditVerifyPage is how many events are read at a time.
const auditVerifyPage = 1000

// VerifyAuditFrom is VerifyAudit going on after the event at fromSeq, whose hash is fromHash; with fromHash empty, or
// a position retention has purged since, it starts at the anchor. With a budget it stops after the page during which
// the budget ran out (so every call checks at least one page) or when ctx reaches its deadline, and answers
// Complete false with the position reached.
func (s *Store) VerifyAuditFrom(ctx context.Context, sc Scope, tenantID uuid.UUID, fromSeq int64, fromHash string,
	budget time.Duration) (AuditVerification, error) {
	start := time.Now()
	var out AuditVerification
	h, err := s.auditHead(ctx, sc, tenantID)
	if err != nil {
		return out, err
	}
	out.HeadSeq, out.HeadHash, out.AnchorSeq, out.AnchorHash = h.headSeq, h.headHash, h.anchorSeq, h.anchorHash
	prev, last := fromHash, fromSeq
	if fromHash == "" || fromSeq < out.AnchorSeq {
		prev, last = out.AnchorHash, out.AnchorSeq
	}
	brk := func(seq, id int64, reason string) {
		out.FirstBreak = &AuditBreak{Seq: seq, ID: id, Reason: reason}
	}
	finish := func(complete bool) AuditVerification {
		out.Complete, out.OK = complete, complete && out.FirstBreak == nil
		out.VerifiedSeq, out.VerifiedHash, out.Events = last, prev, last-out.AnchorSeq
		return out
	}
	if last > out.HeadSeq {
		brk(out.HeadSeq+1, 0, "events verified earlier are missing: the chain head is behind them")
	}
	for out.FirstBreak == nil && last < out.HeadSeq {
		page, err := s.auditChain(ctx, sc, tenantID, last, auditVerifyPage, nil, nil, false)
		if err != nil {
			if budget > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return finish(false), nil
			}
			return finish(false), err
		}
		before := last
		for _, e := range page {
			if e.Seq > out.HeadSeq {
				break
			}
			switch h, err := e.ComputeHash(); {
			case e.Seq != last+1:
				brk(last+1, 0, fmt.Sprintf("event %d is missing", last+1))
			case e.PrevHash != prev:
				brk(e.Seq, e.ID, "prev_hash does not match the previous event's hash")
			case err != nil || h != e.Hash:
				brk(e.Seq, e.ID, "hash does not match the event's contents")
			}
			if out.FirstBreak != nil {
				break
			}
			prev, last = e.Hash, e.Seq
		}
		if out.FirstBreak == nil && last == before {
			brk(last+1, 0, "events up to the chain head are missing")
		}
		if budget > 0 && out.FirstBreak == nil && last < out.HeadSeq && time.Since(start) >= budget {
			return finish(false), nil
		}
	}
	if out.FirstBreak == nil && prev != out.HeadHash {
		brk(last, 0, "the last event does not match the chain head")
	}
	return finish(true), nil
}

// --- stored verification results ------------------------------------------------------------------------------------

// ChainVerification is what the background check has stored about one chain.
type ChainVerification struct {
	Chain      uuid.UUID // the nil uuid: the installation chain
	OK         bool      // no break is known
	Events     int64     // events from the anchor to VerifiedSeq
	FirstBreak *AuditBreak
	CheckedAt  *time.Time // when the check last reached the head or a break; nil: it never has
}

// AuditVerifications is the stored result of every chain the scope sees, by chain, in one query.
func (s *Store) AuditVerifications(ctx context.Context, sc Scope) (map[uuid.UUID]ChainVerification, error) {
	out := map[uuid.UUID]ChainVerification{}
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT chain, coalesce(verified_ok, true),
			greatest(coalesce(verified_seq, 0) - anchor_seq, 0), verified_break, verified_at FROM audit_chain`)
		if err != nil {
			return err
		}
		all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ChainVerification, error) {
			var c ChainVerification
			var brk []byte
			if err := r.Scan(&c.Chain, &c.OK, &c.Events, &brk, &c.CheckedAt); err != nil {
				return c, err
			}
			if len(brk) > 0 {
				return c, json.Unmarshal(brk, &c.FirstBreak)
			}
			return c, nil
		})
		for _, c := range all {
			out[c.Chain] = c
		}
		return err
	})
	return out, err
}

// StoredAuditVerification is the stored result for one chain as audit:verify answers it: HeadSeq and HeadHash are the
// chain's head now, and VerifiedSeq how far it was checked. found is false when nothing usable is stored: the chain
// was never taken by the worker, or retention has since purged past the position it reached.
func (s *Store) StoredAuditVerification(ctx context.Context, sc Scope, tenantID uuid.UUID) (out AuditVerification,
	found bool, err error) {
	if tenantID != uuid.Nil {
		sc = sc.InTenant(tenantID)
	}
	err = s.tx(ctx, sc, func(tx pgx.Tx) error {
		var head, anchor, brk []byte
		var seq *int64
		var hash *string
		var ok *bool
		err := tx.QueryRow(ctx, `SELECT seq, hash, anchor_seq, anchor_hash, verified_seq, verified_hash, verified_ok,
			verified_break, verified_at FROM audit_chain WHERE chain = $1`, tenantID).
			Scan(&out.HeadSeq, &head, &out.AnchorSeq, &anchor, &seq, &hash, &ok, &brk, &out.CheckedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || seq == nil || hash == nil || *seq < out.AnchorSeq {
			return err
		}
		if out.AnchorSeq == 0 || len(anchor) == 0 {
			out.AnchorSeq, anchor = 0, genesis
		}
		out.HeadHash, out.AnchorHash = hex.EncodeToString(head), hex.EncodeToString(anchor)
		out.VerifiedSeq, out.VerifiedHash, out.Events = *seq, *hash, *seq-out.AnchorSeq
		if len(brk) > 0 {
			if err := json.Unmarshal(brk, &out.FirstBreak); err != nil {
				return err
			}
		}
		out.Complete = out.CheckedAt != nil
		out.OK = out.Complete && out.FirstBreak == nil && (ok == nil || *ok)
		found = true
		return nil
	})
	return out, found, err
}

// RecordAuditBreak stores a break that a check found, so that the readiness report shows it at once. The background
// check goes on from the event before it and finds it again for as long as it is there. It records nothing, and says
// so, when retention moved the anchor while the check ran: the events it missed were purged.
func (s *Store) RecordAuditBreak(ctx context.Context, tenantID uuid.UUID, v AuditVerification) (bool, error) {
	if v.FirstBreak == nil {
		return false, nil
	}
	brk, err := json.Marshal(v.FirstBreak)
	if err != nil {
		return false, err
	}
	recorded := false
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE audit_chain SET verified_seq = $2, verified_hash = $3, verified_ok = false,
			verified_break = $4, verified_at = now(), full_seq = NULL, full_hash = NULL
			WHERE chain = $1 AND anchor_seq = $5`, tenantID, v.VerifiedSeq, v.VerifiedHash, brk, v.AnchorSeq)
		recorded = tag.RowsAffected() == 1
		return err
	})
	return recorded, err
}

// AuditCheck says how much one round of the background verification does.
type AuditCheck struct {
	Budget time.Duration // how long a round may take; each chain it takes gets at least one page
	Every  time.Duration // how long a chain checked up to its head is left alone
	Full   time.Duration // how often a chain is checked again from its anchor
}

// VerifyAuditChains goes on with the verification of the audit chains, the one waiting longest first, until none is
// due or the budget is used, and returns the broken ones it came across. A chain that was not checked to its end stays
// due, and takes its turn with the others.
func (s *Store) VerifyAuditChains(ctx context.Context, c AuditCheck) ([]ChainVerification, error) {
	start := time.Now()
	var began time.Time // by the database's clock, which the rows are stamped with
	if err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&began)
	}); err != nil {
		return nil, err
	}
	var broken []ChainVerification
	taken := map[uuid.UUID]bool{}
	for {
		left := c.Budget - time.Since(start)
		if left <= 0 && len(taken) > 0 {
			return broken, ctx.Err()
		}
		w, ok, err := s.takeAuditChain(ctx, began.Add(-c.Every))
		if err != nil || !ok || taken[w.chain] { // each chain once a round
			return broken, err
		}
		taken[w.chain] = true
		found, err := s.verifyAuditChain(ctx, w, c, max(left, time.Nanosecond))
		if err != nil {
			return broken, fmt.Errorf("audit chain %s: %w", w.chain, err)
		}
		if found != nil {
			broken = append(broken, *found)
		}
	}
}

// chainWork is where the verification of a chain stands.
type chainWork struct {
	chain              uuid.UUID
	seq, fullSeq       *int64
	hash, fullHash     *string
	ok                 *bool
	checked, fullCheck *time.Time
	now                time.Time
}

// takeAuditChain stamps the chain that has waited longest among those due, before anything is read of it: one that
// cannot be checked goes to the back of the queue like any other.
func (s *Store) takeAuditChain(ctx context.Context, before time.Time) (chainWork, bool, error) {
	var w chainWork
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `UPDATE audit_chain SET verify_attempted_at = clock_timestamp() WHERE chain = (
				SELECT chain FROM audit_chain WHERE verify_attempted_at IS NULL OR verify_attempted_at < $1
					OR verified_at IS NULL OR full_seq IS NOT NULL
				ORDER BY verify_attempted_at NULLS FIRST, chain LIMIT 1 FOR UPDATE SKIP LOCKED)
			RETURNING chain, verified_seq, verified_hash, verified_ok, verified_at, full_verified_at, full_seq, full_hash,
				clock_timestamp()`, before).
			Scan(&w.chain, &w.seq, &w.hash, &w.ok, &w.checked, &w.fullCheck, &w.fullSeq, &w.fullHash, &w.now)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return w, false, nil
	}
	return w, err == nil, err
}

// verifyAuditChain checks what is new in the chain since the stored position and then, when one is due, goes on with
// the pass from the anchor, which finds a later change to events already checked.
func (s *Store) verifyAuditChain(ctx context.Context, w chainWork, c AuditCheck, budget time.Duration) (*ChainVerification, error) {
	start := time.Now()
	op := Scope{Operator: true}
	var seq int64
	var hash string
	if w.seq != nil && w.hash != nil {
		seq, hash = *w.seq, *w.hash
	}
	v, err := s.VerifyAuditFrom(ctx, op, w.chain, seq, hash, budget)
	if err != nil {
		return nil, err
	}
	broken := func(v AuditVerification) *ChainVerification {
		return &ChainVerification{Chain: w.chain, Events: v.Events, FirstBreak: v.FirstBreak, CheckedAt: &w.now}
	}
	if v.FirstBreak != nil {
		if recorded, err := s.RecordAuditBreak(ctx, w.chain, v); !recorded {
			return nil, err
		}
		return broken(v), nil
	}
	// reaching the head for the first time is a pass from the anchor
	first := v.Complete && w.checked == nil
	if err := s.tx(ctx, op, func(tx pgx.Tx) error {
		// an unfinished check says nothing about a break found before; a finished one from before it clears it
		_, err := tx.Exec(ctx, `UPDATE audit_chain SET verified_seq = $2, verified_hash = $3,
			verified_ok = CASE WHEN $4 THEN true ELSE coalesce(verified_ok, true) END,
			verified_break = CASE WHEN $4 THEN NULL ELSE verified_break END,
			verified_at = CASE WHEN $4 THEN now() ELSE verified_at END,
			full_verified_at = CASE WHEN $5 THEN now() ELSE full_verified_at END
			WHERE chain = $1`, w.chain, v.VerifiedSeq, v.VerifiedHash, v.Complete, first)
		return err
	}); err != nil {
		return nil, err
	}
	due := w.fullSeq != nil || w.fullCheck == nil || w.now.Sub(*w.fullCheck) >= c.Full
	if !v.Complete || first || !due {
		return nil, nil
	}
	// at least a page, however little of the budget is left: otherwise the pass could wait for ever
	left := max(budget-time.Since(start), time.Nanosecond)
	var fullSeq int64
	var fullHash string
	if w.fullSeq != nil && w.fullHash != nil {
		fullSeq, fullHash = *w.fullSeq, *w.fullHash
	}
	full, err := s.VerifyAuditFrom(ctx, op, w.chain, fullSeq, fullHash, left)
	if err != nil {
		return nil, err
	}
	if full.FirstBreak != nil {
		if recorded, err := s.RecordAuditBreak(ctx, w.chain, full); !recorded {
			return nil, err
		}
		return broken(full), s.tx(ctx, op, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE audit_chain SET full_verified_at = now() WHERE chain = $1`, w.chain)
			return err
		})
	}
	return nil, s.tx(ctx, op, func(tx pgx.Tx) error {
		if full.Complete {
			_, err := tx.Exec(ctx, `UPDATE audit_chain SET full_verified_at = now(), full_seq = NULL, full_hash = NULL
				WHERE chain = $1`, w.chain)
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE audit_chain SET full_seq = $2, full_hash = $3 WHERE chain = $1`,
			w.chain, full.VerifiedSeq, full.VerifiedHash)
		return err
	})
}
