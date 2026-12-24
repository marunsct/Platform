// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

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

// oneOf reads a filter that is one of a few words; "" when it is not given.
func oneOf(w http.ResponseWriter, r *http.Request, name string, words ...string) (string, bool) {
	v := r.URL.Query().Get(name)
	if v != "" && !slices.Contains(words, v) {
		problem(w, http.StatusBadRequest, "bad-request", name+" must be one of "+strings.Join(words, ", "))
		return "", false
	}
	return v, true
}

// maxUserIDs is how many people ?user_id= names at once: what a page shows, in an address proxies accept.
const maxUserIDs = 100

// userIDsOf reads ?user_id=, one id or several with commas between them; nil when it is not given.
func userIDsOf(w http.ResponseWriter, r *http.Request) ([]uuid.UUID, bool) {
	v := r.URL.Query().Get("user_id")
	if v == "" {
		return nil, true
	}
	var out []uuid.UUID
	for _, part := range strings.SplitN(v, ",", maxUserIDs+1) {
		id, err := uuid.Parse(part)
		if err != nil || len(out) == maxUserIDs {
			problem(w, http.StatusBadRequest, "bad-request", "user_id must be a UUID, or at most "+
				strconv.Itoa(maxUserIDs)+" with commas between them")
			return nil, false
		}
		out = append(out, id)
	}
	return out, true
}

// countOf reads ?count=true, which asks a list to say how many its filters match.
func countOf(w http.ResponseWriter, r *http.Request) (bool, bool) {
	v, ok := oneOf(w, r, "count", "true", "false")
	return v == "true", ok
}

// listPage is a page of a list as the API answers it: next_cursor only when there is more.
func listPage[T any](items []T, next string) map[string]any {
	out := map[string]any{"items": nonNil(items)}
	if next != "" {
		out["next_cursor"] = next
	}
	return out
}
