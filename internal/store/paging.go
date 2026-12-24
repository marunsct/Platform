// SPDX-License-Identifier: Apache-2.0

package store

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// The list convention of /v1 (docs/review/2026-11-29-backend.md A9, the one /admin/v1/tenants has): ?limit= rows
// (default 100, at most 1,000) after ?cursor=, the next_cursor of the previous page. A list answers next_cursor only
// when rows were left out, so nothing is cut without a sign. Pages are read in keyset order (after the last row's sort
// key, not at an offset): a row added or removed between two pages neither repeats another nor hides one.

const (
	DefaultPageLimit = 100
	MaxPageLimit     = 1000
)

// ErrBadCursor is a cursor this list did not return (the API answers 400).
var ErrBadCursor = errors.New("cursor is not one this list returned; start again without it")

// Page asks for one page of a list.
type Page struct {
	Limit  int    // 0 or less: DefaultPageLimit; above MaxPageLimit: MaxPageLimit
	Cursor string // the previous page's next cursor; "" for the first page
}

// Size is the number of rows the page holds at most.
func (p Page) Size() int {
	switch {
	case p.Limit <= 0:
		return DefaultPageLimit
	case p.Limit > MaxPageLimit:
		return MaxPageLimit
	}
	return p.Limit
}

// rowLimit is how many rows a read by id returns: DefaultPageLimit when not said, and at most one more than the
// largest page, by which its reader knows that there are more.
func rowLimit(limit int) int {
	if limit <= 0 {
		return DefaultPageLimit
	}
	return min(limit, MaxPageLimit+1)
}

// after returns the sort key the page starts after, nil for the first page. kinds has a letter per key: s text, u a
// UUID, t a time, b a boolean, i an integer. The cursor names its list, so one list's cursor given to another, or a
// key that is not of its kind, is refused rather than read wrongly.
func (p Page) after(list, kinds string) ([]string, error) {
	if p.Cursor == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(p.Cursor)
	if err != nil {
		return nil, ErrBadCursor
	}
	var keys []string
	if json.Unmarshal(raw, &keys) != nil || len(keys) != len(kinds)+1 || keys[0] != list {
		return nil, ErrBadCursor
	}
	keys = keys[1:]
	for i, k := range keys {
		ok := !strings.ContainsRune(k, 0)
		switch kinds[i] {
		case 'u':
			_, err := uuid.Parse(k)
			ok = ok && err == nil
		case 't':
			_, err := time.Parse(time.RFC3339Nano, k)
			ok = ok && err == nil
		case 'b':
			ok = k == "true" || k == "false"
		case 'i':
			_, err := strconv.ParseInt(k, 10, 64)
			ok = ok && err == nil
		}
		if !ok {
			return nil, ErrBadCursor
		}
	}
	return keys, nil
}

// uuidOr reads a UUID key that after checked; the zero UUID for the first page.
func uuidOr(k string) uuid.UUID {
	id, _ := uuid.Parse(k)
	return id
}

// timeOr reads a time key that after checked; the zero time for the first page.
func timeOr(k string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, k)
	return t
}

// timeKey is a time as a cursor key: PostgreSQL keeps microseconds, which RFC 3339 with nanoseconds carries exactly.
func timeKey(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// cursorOf is the cursor that continues a list after a row with this sort key.
func cursorOf(list string, keys ...string) string {
	raw, _ := json.Marshal(append([]string{list}, keys...))
	return base64.RawURLEncoding.EncodeToString(raw)
}

// TextAfter and TextCursor are after and cursorOf for lists by one text that are not read from the database.
func (p Page) TextAfter(list string) (string, error) {
	keys, err := p.after(list, "s")
	return keyAt(keys, 0), err
}

func TextCursor(list, key string) string { return cursorOf(list, key) }

// cut keeps the first p.Size() rows of a read of p.Size()+1 and, when the extra row came back, returns the cursor
// after the last row kept.
func cut[T any](rows []T, p Page, list string, key func(T) []string) ([]T, string) {
	if len(rows) <= p.Size() {
		return rows, ""
	}
	rows = rows[:p.Size()]
	return rows, cursorOf(list, key(rows[len(rows)-1])...)
}

// keyAt is the i-th key of a decoded cursor, or "" for the first page (whose condition the query skips).
func keyAt(keys []string, i int) string {
	if keys == nil {
		return ""
	}
	return keys[i]
}

// likePattern is a substring match for ILIKE that treats %, _ and \ in the text as themselves.
func likePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}
