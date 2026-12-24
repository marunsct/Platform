// SPDX-License-Identifier: Apache-2.0

// Package redact decides what of an API response the in-product assistant's model may see
// (docs/review/2026-11-29-assistant.md §6 and §8). It never lets a secret through and it marks a result that
// carries text a tenant wrote:
//
//   - A response that holds a one-time value (Cache-Control: no-store, or an operation the catalogue marks once) is
//     withheld: the model gets the status, a note and only the fields the catalogue lists as safe.
//   - Otherwise every field marked secret (x-matura-secret in api/openapi.yaml, or secret-fields.yaml), every field
//     the catalogue redacts, every privacy field (IP addresses, user agents) and every field whose name looks like a
//     secret is removed. Safe fields escape only the name net, never a mark.
//   - Free text (strings a person may have typed) is cut to 300 characters, stripped of control and invisible
//     characters, and makes the result tainted.
//   - Lists are cut to the catalogue's max_items.
//
// The redactor holds no state and is safe for concurrent use.
package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/marunsct/Platform/internal/assistant/catalogue"
)

// MaxText is the longest free-text value the model receives, in characters.
const MaxText = 300

// MaxResult is the most of one response the model receives, in bytes.
const MaxResult = 16 << 10

// ErrNotAllowed: the operation is not one the assistant may call, so there is nothing to give the model.
var ErrNotAllowed = errors.New("the assistant may not call this operation")

// Result is what the model may see of one response.
type Result struct {
	// Body is the JSON the model may see.
	Body json.RawMessage
	// Withheld: the response carried a one-time value, and Body holds only the status, a note and the safe fields.
	Withheld bool
	// Tainted: Body holds text that someone other than the user may have written (section 6).
	Tainted bool
	// Truncated: a list was longer than the catalogue's max_items, or the whole was larger than MaxResult, and was cut.
	Truncated bool
	// Removed lists the paths of the fields that were removed, without their values, for tests and logs.
	Removed []string
}

// Redactor applies the catalogue's rules to responses.
type Redactor struct {
	cat     *catalogue.Catalogue
	problem *catalogue.Shape
}

// New returns a redactor for a catalogue.
func New(c *catalogue.Catalogue) *Redactor {
	return &Redactor{cat: c, problem: c.Component("Problem")}
}

// OneTime says whether a response carries a value shown only once: maturad sends those with Cache-Control:
// no-store.
func OneTime(h http.Header) bool {
	for _, v := range h.Values("Cache-Control") {
		for _, d := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(d), "no-store") {
				return true
			}
		}
	}
	return false
}

// Response returns what the model may see of the response to one call of operation id.
func (r *Redactor) Response(id string, status int, header http.Header, body []byte) (Result, error) {
	e, ok := r.cat.Get(id)
	if !ok || !e.Class.Visible() || e.Class == catalogue.Handoff {
		return Result{}, fmt.Errorf("%w: %s", ErrNotAllowed, id)
	}
	ok2xx := status >= 200 && status < 300
	w := &walker{r: r, e: e, res: &Result{}}
	if ok2xx && (e.Once || OneTime(header)) {
		return w.withheld(status, body), nil
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return w.done(map[string]any{"status": status}), nil
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil || dec.More() {
		// not one JSON value (a download, a stream): nothing of it is shown
		return w.done(map[string]any{"status": status, "note": "the response is not JSON and is not shown"}), nil
	}
	shape := e.Response()
	if !ok2xx {
		shape = r.problem
	}
	v = w.value(v, shape, "", false)
	if !ok2xx {
		return w.done(map[string]any{"status": status, "problem": v}), nil
	}
	return w.done(v), nil
}

type walker struct {
	r   *Redactor
	e   *catalogue.Entry
	res *Result
}

func (w *walker) done(v any) Result {
	raw, cut := fit(v)
	w.res.Truncated = w.res.Truncated || cut
	w.res.Body = raw
	slices.Sort(w.res.Removed)
	w.res.Removed = slices.Compact(w.res.Removed)
	return *w.res
}

// withheld keeps only the safe fields of a response that carries a one-time value.
func (w *walker) withheld(status int, body []byte) Result {
	w.res.Withheld = true
	out := map[string]any{"status": status,
		"note": "done; the response held a value shown only once, which went to the user's screen and not to you"}
	var v any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if len(w.e.Safe) > 0 && dec.Decode(&v) == nil {
		if kept := w.keepSafe(v, w.e.Response(), ""); kept != nil {
			out["result"] = kept
		}
	}
	return w.done(out)
}

// keepSafe returns v with only the catalogue's safe fields, and nothing a mark makes secret.
func (w *walker) keepSafe(v any, sh *catalogue.Shape, path string) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			p := join(path, k)
			f := field(sh, k)
			if f != nil && f.Secret {
				w.res.Removed = append(w.res.Removed, p)
				continue
			}
			var sub *catalogue.Shape
			if f != nil {
				sub = f.Shape
			}
			if w.safe(p) {
				out[k] = w.value(val, sub, p, true)
				continue
			}
			if w.safePrefix(p) {
				if kept := w.keepSafe(val, sub, p); kept != nil {
					out[k] = kept
				}
				continue
			}
			w.res.Removed = append(w.res.Removed, p)
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case []any:
		var out []any
		for i, item := range x {
			if i >= w.r.cat.MaxItems {
				w.res.Truncated = true
				break
			}
			if kept := w.keepSafe(item, items(sh), path); kept != nil {
				out = append(out, kept)
			}
		}
		return out
	}
	return nil
}

// fit encodes v in at most MaxResult bytes, and says whether it had to cut: the longest list first, to the items there
// is room for but at least one, then the next longest. What is still too large is the first part of its JSON, as text.
func fit(v any) ([]byte, bool) {
	raw, _ := json.Marshal(v)
	if len(raw) <= MaxResult {
		return raw, false
	}
	for len(raw) > MaxResult {
		list, size, put := longest(v, func(n any) { v = n })
		if list == nil {
			break
		}
		room := max(0, MaxResult-(len(raw)-size))
		put(list[:min(len(list)-1, max(1, len(list)*room/size))])
		raw, _ = json.Marshal(v)
	}
	for text := raw; len(raw) > MaxResult; {
		text = text[:len(text)-max(1, (len(raw)-MaxResult)/2)]
		raw, _ = json.Marshal(strings.ToValidUTF8(string(text), ""))
	}
	return raw, true
}

// longest finds the list in v with the longest encoding among those of two items or more, its size, and how to put
// another in its place; put replaces v itself. A nil list: there is none.
func longest(v any, put func(any)) (list []any, size int, replace func([]any)) {
	try := func(item any, put func(any)) {
		if l, n, r := longest(item, put); n > size {
			list, size, replace = l, n, r
		}
	}
	switch x := v.(type) {
	case map[string]any:
		for k, item := range x {
			try(item, func(n any) { x[k] = n })
		}
	case []any:
		if len(x) > 1 { // longer than any list inside it
			raw, _ := json.Marshal(x)
			return x, len(raw), func(n []any) { put(n) }
		}
		for i, item := range x {
			try(item, func(n any) { x[i] = n })
		}
	}
	return list, size, replace
}

// value redacts one value; path is its dotted path, arrays being transparent. underSafe: an ancestor is listed as
// safe, which lets its fields escape the name net.
func (w *walker) value(v any, sh *catalogue.Shape, path string, underSafe bool) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			p := join(path, k)
			f := field(sh, k)
			if w.remove(p, k, f, underSafe) {
				w.res.Removed = append(w.res.Removed, p)
				continue
			}
			var sub *catalogue.Shape
			if f != nil {
				sub = f.Shape
			}
			out[k] = w.value(val, sub, p, underSafe || w.safe(p))
		}
		return out
	case []any:
		n := len(x)
		if n > w.r.cat.MaxItems {
			n = w.r.cat.MaxItems
			w.res.Truncated = true
		}
		out := make([]any, 0, n)
		for _, item := range x[:n] {
			out = append(out, w.value(item, items(sh), path, underSafe))
		}
		return out
	case string:
		if sh == nil || sh.FreeText || !sh.String {
			clean := Text(x)
			if strings.TrimSpace(clean) != "" {
				w.res.Tainted = true
			}
			return clean
		}
		return x
	}
	return v
}

// remove says whether a field is removed before the model sees it.
func (w *walker) remove(path, name string, f *catalogue.Field, underSafe bool) bool {
	switch {
	case f != nil && f.Secret:
		return true
	case slices.Contains(w.r.cat.PrivacyFields, name):
		return true
	case slices.Contains(w.e.Redact, path):
		return true
	case catalogue.NameLooksSecret(name) && !underSafe && !w.safe(path):
		return true
	}
	return false
}

func (w *walker) safe(path string) bool { return slices.Contains(w.e.Safe, path) }

func (w *walker) safePrefix(path string) bool {
	return slices.ContainsFunc(w.e.Safe, func(s string) bool { return strings.HasPrefix(s, path+".") })
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

// field finds a property of an object shape, looking through arrays and additionalProperties.
func field(sh *catalogue.Shape, name string) *catalogue.Field {
	for sh != nil && sh.Fields == nil && sh.Items != nil {
		sh = sh.Items
	}
	if sh == nil {
		return nil
	}
	if f := sh.Fields[name]; f != nil {
		return f
	}
	if sh.Additional != nil {
		return &catalogue.Field{Shape: sh.Additional}
	}
	return nil
}

func items(sh *catalogue.Shape) *catalogue.Shape {
	if sh == nil {
		return nil
	}
	if sh.Items != nil {
		return sh.Items
	}
	return sh
}

// Text makes free text safe to show a model: control characters other than line breaks and tabs, format
// characters (zero-width, bidirectional overrides, Unicode tags) and private-use characters are removed, and the
// rest is cut to MaxText characters.
func Text(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r == '\n' || r == '\t' {
			// kept
		} else if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Co, r) ||
			(r >= 0xFFF0 && r <= 0xFFFF) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			continue
		}
		if n == MaxText {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}
