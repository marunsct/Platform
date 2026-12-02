// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Pseudonymising erased users in the audit log (technical specification §14.3). Hashed events are never edited;
// audit_redaction keeps, per erased user, a pseudonym and hashes of their email and name, and every reader except
// verification replaces those values on the way out.

// Pseudonym is the stable name an erased user is shown under: deleted-user-<12 hex of sha256(user id)>.
func Pseudonym(userID uuid.UUID) string {
	sum := sha256.Sum256([]byte(userID.String()))
	return "deleted-user-" + hex.EncodeToString(sum[:])[:12]
}

func valueHash(s string) [32]byte {
	return sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(s))))
}

type erased struct {
	pseudonym string
	name      *[32]byte
	values    [][32]byte // other values that name them: a directory's userName and externalId, other names
}

// redactor rewrites events and records that mention erased users. The zero value (nil maps) changes nothing.
type redactor struct {
	users  map[uuid.UUID]erased
	emails map[[32]byte]string
}

// loadRedactor knows every erased user, for a reader of whole records (the tenant export).
func loadRedactor(ctx context.Context, tx pgx.Tx) (*redactor, error) {
	return readRedactor(tx.Query(ctx, `SELECT user_id, pseudonym, email_hash, name_hash, value_hashes FROM audit_redaction`))
}

// redactorFor knows the erased users these events mention, and reads no others: the installation may have erased any
// number, and every page of every audit read and delivery asks. They are the ones a user id in the events names (the
// actor, or a part of the target or of the data) and the ones whose email address is a value in them, which is all
// that redactor.event can replace.
func redactorFor(ctx context.Context, tx pgx.Tx, events []AuditEvent) (*redactor, error) {
	ids := map[uuid.UUID]bool{}
	emails := map[[32]byte]bool{}
	note := func(s string) {
		if id, err := uuid.Parse(s); err == nil {
			ids[id] = true
		}
		if strings.Contains(s, "@") {
			emails[valueHash(s)] = true
		}
	}
	for _, e := range events {
		if e.Actor.ID != nil {
			ids[*e.Actor.ID] = true
		}
		note(e.Actor.Email)
		for _, seg := range strings.Split(e.Target, "/") {
			note(seg)
		}
		var data any
		if len(e.Data) > 0 && json.Unmarshal(e.Data, &data) == nil {
			walkStrings(data, func(s string) (string, bool) { note(s); return "", false })
		}
	}
	if len(ids) == 0 && len(emails) == 0 {
		return &redactor{}, nil
	}
	idList := make([]uuid.UUID, 0, len(ids))
	for id := range ids {
		idList = append(idList, id)
	}
	hashes := make([][]byte, 0, len(emails))
	for h := range emails {
		hashes = append(hashes, h[:])
	}
	return readRedactor(tx.Query(ctx, `SELECT user_id, pseudonym, email_hash, name_hash, value_hashes
		FROM audit_redaction WHERE user_id = ANY($1) OR email_hash = ANY($2)`, idList, hashes))
}

// erasedEmail says whether s is the email address of an erased user.
func erasedEmail(ctx context.Context, tx pgx.Tx, s string) (bool, error) {
	if !strings.Contains(s, "@") {
		return false, nil
	}
	h := valueHash(s)
	var found bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM audit_redaction WHERE email_hash = $1)`, h[:]).Scan(&found)
	return found, err
}

func readRedactor(rows pgx.Rows, err error) (*redactor, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	r := &redactor{users: map[uuid.UUID]erased{}, emails: map[[32]byte]string{}}
	for rows.Next() {
		var id uuid.UUID
		var p string
		var email, name []byte
		var values [][]byte
		if err := rows.Scan(&id, &p, &email, &name, &values); err != nil {
			return nil, err
		}
		e := erased{pseudonym: p}
		for _, v := range values {
			if len(v) == 32 {
				e.values = append(e.values, [32]byte(v))
			}
		}
		if len(name) == 32 {
			var h [32]byte
			copy(h[:], name)
			e.name = &h
		}
		r.users[id] = e
		if len(email) == 32 {
			var h [32]byte
			copy(h[:], email)
			r.emails[h] = p
		}
	}
	return r, rows.Err()
}

func (r *redactor) empty() bool { return r == nil || len(r.users) == 0 }

// email returns the pseudonym when s is an erased user's email address.
func (r *redactor) email(s string) (string, bool) {
	if r.empty() || s == "" || !strings.Contains(s, "@") {
		return "", false
	}
	p, ok := r.emails[valueHash(s)]
	return p, ok
}

// event replaces an erased user's email anywhere in the event, and their name and the other values that named them (a
// directory's userName and externalId) in events about them (they are the actor, or their id appears in the target or
// the data). It marks the event Redacted; its Hash is the stored one.
func (r *redactor) event(e *AuditEvent) {
	if r.empty() {
		return
	}
	names := map[[32]byte]string{}
	about := func(s string) {
		if id, err := uuid.Parse(s); err == nil {
			if u, ok := r.users[id]; ok {
				if u.name != nil {
					names[*u.name] = u.pseudonym
				}
				for _, v := range u.values {
					names[v] = u.pseudonym
				}
			}
		}
	}
	changed := false
	if e.Actor.ID != nil {
		if u, ok := r.users[*e.Actor.ID]; ok {
			about(e.Actor.ID.String())
			if e.Actor.Email != "" {
				e.Actor.Email, changed = u.pseudonym, true
			}
		}
	}
	if p, ok := r.email(e.Actor.Email); ok {
		e.Actor.Email, changed = p, true
	}
	for _, seg := range strings.Split(e.Target, "/") {
		about(seg)
	}
	var data any
	if len(e.Data) > 0 {
		dec := json.NewDecoder(bytes.NewReader(e.Data))
		dec.UseNumber()
		if dec.Decode(&data) == nil {
			walkStrings(data, func(s string) (string, bool) { about(s); return "", false })
			dataChanged := false
			data = rewriteStrings(data, func(s string) (string, bool) {
				if p, ok := r.email(s); ok {
					dataChanged = true
					return p, true
				}
				if len(names) > 0 && s != "" {
					if p, ok := names[valueHash(s)]; ok {
						dataChanged = true
						return p, true
					}
				}
				return "", false
			})
			if dataChanged {
				var b bytes.Buffer
				if writeCanonical(&b, data) == nil {
					e.Data, changed = b.Bytes(), true
				}
			}
		}
	}
	if changed {
		e.Redacted = true
	}
}

func walkStrings(v any, fn func(string) (string, bool)) { rewriteStrings(v, fn) }

func rewriteStrings(v any, fn func(string) (string, bool)) any {
	switch x := v.(type) {
	case string:
		if s, ok := fn(x); ok {
			return s
		}
	case []any:
		for i := range x {
			x[i] = rewriteStrings(x[i], fn)
		}
	case map[string]any:
		for k := range x {
			x[k] = rewriteStrings(x[k], fn)
		}
	}
	return v
}

// recordErasure remembers an erased user's email and name (as hashes) so readers can hide them, and the other values
// that name them in events about them (a directory's userName and externalId, other addresses and names).
func recordErasure(ctx context.Context, tx pgx.Tx, u User, values []string) error {
	var email, name []byte
	if u.Email != nil && *u.Email != "" {
		h := valueHash(*u.Email)
		email = h[:]
	}
	if u.DisplayName != nil && *u.DisplayName != "" {
		h := valueHash(*u.DisplayName)
		name = h[:]
	}
	seen := map[[32]byte]bool{}
	others := [][]byte{}
	for _, v := range values {
		if strings.TrimSpace(v) == "" {
			continue
		}
		if h := valueHash(v); !seen[h] {
			seen[h] = true
			others = append(others, h[:])
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO audit_redaction (user_id, pseudonym, email_hash, name_hash, value_hashes)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (user_id) DO UPDATE
		SET value_hashes = ARRAY(SELECT DISTINCT unnest(audit_redaction.value_hashes || excluded.value_hashes))`,
		u.ID, Pseudonym(u.ID), email, name, others)
	return err
}
