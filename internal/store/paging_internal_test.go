// SPDX-License-Identifier: Apache-2.0

package store

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestPageCursor: a cursor comes back as the keys it was made of, for its own list only, and keys not of their kind
// are refused.
func TestPageCursor(t *testing.T) {
	id := uuid.New()
	at := time.Date(2026, 12, 1, 10, 0, 0, 123456000, time.UTC)
	c := cursorOf("invitations", timeKey(at), id.String())
	keys, err := Page{Cursor: c}.after("invitations", "tu")
	if err != nil || timeOr(keys[0]) != at || uuidOr(keys[1]) != id {
		t.Fatalf("%v %v", keys, err)
	}
	for _, bad := range []struct{ cursor, list, kinds string }{
		{c, "members", "tu"},                   // another list's
		{c, "invitations", "tuu"},              // too few keys
		{cursorOf("x", "yesterday"), "x", "t"}, // not a time
		{cursorOf("x", "abc"), "x", "u"},       // not a UUID
		{cursorOf("x", "maybe"), "x", "b"},     // not a boolean
		{cursorOf("x", "a\x00b"), "x", "s"},    // a NUL
		{"%%%", "x", "s"},                      // not base64
		{"WyJ4Il0", "x", "s"},                  // ["x"]: no key
	} {
		if _, err := (Page{Cursor: bad.cursor}).after(bad.list, bad.kinds); !errors.Is(err, ErrBadCursor) {
			t.Errorf("%q for %s: %v", bad.cursor, bad.list, err)
		}
	}
	if keys, err := (Page{}).after("x", "s"); keys != nil || err != nil {
		t.Fatal("the first page has no key")
	}
	for limit, want := range map[int]int{0: DefaultPageLimit, -3: DefaultPageLimit, 7: 7, 5000: MaxPageLimit} {
		if got := (Page{Limit: limit}).Size(); got != want {
			t.Errorf("limit %d: size %d", limit, got)
		}
	}
	rows, next := cut([]int{1, 2, 3}, Page{Limit: 2}, "n", func(i int) []string { return []string{string(rune('0' + i))} })
	if len(rows) != 2 || next != cursorOf("n", "2") {
		t.Fatalf("cut: %v %q", rows, next)
	}
	if rows, next := cut([]int{1, 2}, Page{Limit: 2}, "n", nil); len(rows) != 2 || next != "" {
		t.Fatalf("a short page: %v %q", rows, next)
	}
	if likePattern(`50%_off\`) != `%50\%\_off\\%` {
		t.Fatal(likePattern(`50%_off\`))
	}
}
