// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/marunsct/Platform/internal/store"
)

// The list convention of /v1 (store/paging.go): ?limit= (default 100, at most 1,000) and ?cursor=, answering
// next_cursor only when rows were left out.

// pageOf reads ?limit= and ?cursor=; a limit that is not a whole number of at least 1 is refused (400), one above the
// most is the most.
func pageOf(w http.ResponseWriter, r *http.Request) (store.Page, bool) {
	q := r.URL.Query()
	p := store.Page{Cursor: q.Get("cursor")}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 {
			problem(w, http.StatusBadRequest, "bad-request", "limit must be a whole number from 1 to "+
				strconv.Itoa(store.MaxPageLimit))
			return p, false
		}
		p.Limit = n
	}
	return p, true
}

// searchOf reads ?q=, a text to match.
func searchOf(w http.ResponseWriter, r *http.Request) (string, bool) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if !utf8.ValidString(q) || strings.ContainsRune(q, 0) || utf8.RuneCountInString(q) > 200 {
		problem(w, http.StatusBadRequest, "bad-request", "q is text of at most 200 characters")
		return "", false
	}
	return q, true
}

// listPage is a page of a list as the API answers it: next_cursor only when there is more.
func listPage[T any](items []T, next string) map[string]any {
	out := map[string]any{"items": nonNil(items)}
	if next != "" {
		out["next_cursor"] = next
	}
	return out
}
