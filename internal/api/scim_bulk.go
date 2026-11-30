// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// SCIM bulk operations (RFC 7644 §3.7, technical specification §19.6). Each operation runs through the same handler
// as the single request would, in the order sent, with the caller's SCIM token as actor; there is no transaction
// across operations, exactly as the RFC allows. `bulkId:<id>` in a later operation is replaced by the id of the
// resource an earlier POST with that bulkId created, only where it stands for a resource: a whole segment of the
// operation's path, a quoted value in a PATCH path's filter (`members[value eq "bulkId:x"]`), and a string of the data
// that is exactly `bulkId:<id>` under `value` or `$ref`, or as a plain-string `manager`. Text that merely contains it,
// such as a display name, is left alone.

const (
	scimBulkRequestURN  = "urn:ietf:params:scim:api:messages:2.0:BulkRequest"
	scimBulkResponseURN = "urn:ietf:params:scim:api:messages:2.0:BulkResponse"
	scimBulkMaxOps      = 100
	scimBulkMaxPayload  = 1 << 20
)

// scimBulkBudget is how long after a bulk request arrived operations are still started. Identity providers give up on
// an answer that takes too long, and an operation that is under way needs time to finish.
var scimBulkBudget = 20 * time.Second

type scimBulkOp struct {
	Method  string          `json:"method"`
	BulkID  string          `json:"bulkId,omitempty"`
	Version string          `json:"version,omitempty"`
	Path    string          `json:"path"`
	Data    json.RawMessage `json:"data,omitempty"`
}

var (
	bulkRef       = regexp.MustCompile(`^bulkId:([A-Za-z0-9._~-]+)$`)
	bulkRefQuoted = regexp.MustCompile(`"bulkId:([A-Za-z0-9._~-]+)"`)
)

// bulkResolver replaces bulkId references with the ids of the resources created earlier in the request. missing is
// the first reference that names none.
type bulkResolver struct {
	created map[string]string
	missing string
}

func (b *bulkResolver) id(ref string) (string, bool) {
	if id, ok := b.created[ref]; ok {
		return id, true
	}
	if b.missing == "" {
		b.missing = ref
	}
	return "", false
}

// path resolves the segments of an operation's path that are a whole reference.
func (b *bulkResolver) path(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		if m := bulkRef.FindStringSubmatch(part); m != nil {
			if id, ok := b.id(m[1]); ok {
				parts[i] = id
			}
		}
	}
	return strings.Join(parts, "/")
}

// filter resolves the quoted references in a PATCH path, as in members[value eq "bulkId:x"].
func (b *bulkResolver) filter(p string) string {
	return bulkRefQuoted.ReplaceAllStringFunc(p, func(q string) string {
		if id, ok := b.id(bulkRefQuoted.FindStringSubmatch(q)[1]); ok {
			return strconv.Quote(id)
		}
		return q
	})
}

// data resolves the references in an operation's data. Data that is not JSON is passed on as it is, for the handler
// to refuse.
func (b *bulkResolver) data(raw json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	changed := false
	v = b.walk("", v, &changed)
	if !changed {
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}

func (b *bulkResolver) walk(key string, v any, changed *bool) any {
	switch v := v.(type) {
	case map[string]any:
		for k, child := range v {
			v[k] = b.walk(k, child, changed)
		}
	case []any:
		for i, child := range v {
			v[i] = b.walk(key, child, changed)
		}
	case string:
		switch {
		case strings.EqualFold(key, "value"), key == "$ref", strings.EqualFold(key, "manager"):
			if m := bulkRef.FindStringSubmatch(v); m != nil {
				if id, ok := b.id(m[1]); ok {
					*changed = true
					return id
				}
			}
		case strings.EqualFold(key, "path"):
			if r := b.filter(v); r != v {
				*changed = true
				return r
			}
		}
	}
	return v
}

// scimBulkPath checks an operation path: /Users, /Groups, /Users/{id} or /Groups/{id}.
func scimBulkPath(method, path string) (resource, id string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || (parts[0] != "Users" && parts[0] != "Groups") || len(parts) > 2 {
		return "", "", false
	}
	if method == http.MethodPost {
		return parts[0], "", len(parts) == 1
	}
	if len(parts) != 2 || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func (s *Server) scimBulk(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	start := time.Now()
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, scimBulkMaxPayload))
	if err != nil {
		writeSCIMError(w, scimErr(http.StatusRequestEntityTooLarge, "", "the bulk request is over "+
			strconv.Itoa(scimBulkMaxPayload)+" bytes"))
		return
	}
	var req struct {
		Schemas      []string     `json:"schemas"`
		FailOnErrors int          `json:"failOnErrors"`
		Operations   []scimBulkOp `json:"Operations"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeSCIMError(w, scimErr(http.StatusBadRequest, "invalidSyntax", "the body is not a BulkRequest: "+err.Error()))
		return
	}
	if !containsFold(req.Schemas, scimBulkRequestURN) {
		writeSCIMError(w, scimErr(http.StatusBadRequest, "invalidSyntax", "schemas must include "+scimBulkRequestURN))
		return
	}
	if len(req.Operations) > scimBulkMaxOps {
		writeSCIMError(w, scimErr(http.StatusRequestEntityTooLarge, "tooMany", "at most "+
			strconv.Itoa(scimBulkMaxOps)+" operations per request"))
		return
	}
	created := map[string]string{} // bulkId -> resource id
	seen := map[string]bool{}
	results := make([]map[string]any, 0, len(req.Operations))
	errorsSoFar := 0
	for _, op := range req.Operations {
		if req.FailOnErrors > 0 && errorsSoFar >= req.FailOnErrors {
			break
		}
		if time.Since(start) >= scimBulkBudget {
			// every one that is left is listed, so that the sender knows what to send again
			results = append(results, scimBulkNotStarted(op))
			continue
		}
		res := s.scimBulkOne(r, tid, op, created, seen)
		if st, _ := strconv.Atoi(res["status"].(string)); st >= 400 {
			errorsSoFar++
		}
		results = append(results, res)
	}
	writeSCIM(w, http.StatusOK, map[string]any{"schemas": []string{scimBulkResponseURN}, "Operations": results})
}

func containsFold(list []string, v string) bool {
	for _, s := range list {
		if strings.EqualFold(s, v) {
			return true
		}
	}
	return false
}

// scimBulkNotStarted is the BulkResponse entry of an operation that there was no time left for: nothing of it was done.
func scimBulkNotStarted(op scimBulkOp) map[string]any {
	status := strconv.Itoa(http.StatusServiceUnavailable)
	out := map[string]any{"method": strings.ToUpper(op.Method), "status": status, "response": map[string]any{
		"schemas": []string{scimErrorURN}, "status": status,
		"detail": "not started: the bulk request ran out of time; send this operation again"}}
	if op.BulkID != "" {
		out["bulkId"] = op.BulkID
	}
	return out
}

// scimBulkOne runs one operation and returns its BulkResponse entry.
func (s *Server) scimBulkOne(r *http.Request, tid uuid.UUID, op scimBulkOp, created map[string]string, seen map[string]bool) map[string]any {
	method := strings.ToUpper(op.Method)
	out := map[string]any{"method": method}
	if op.BulkID != "" {
		out["bulkId"] = op.BulkID
	}
	fail := func(status int, scimType, detail string) map[string]any {
		body := map[string]any{"schemas": []string{scimErrorURN}, "status": strconv.Itoa(status), "detail": detail}
		if scimType != "" {
			body["scimType"] = scimType
		}
		out["status"] = strconv.Itoa(status)
		out["response"] = body
		return out
	}
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return fail(http.StatusBadRequest, "invalidSyntax", "method must be POST, PUT, PATCH or DELETE")
	}
	if method == http.MethodPost {
		if op.BulkID == "" {
			return fail(http.StatusBadRequest, "invalidSyntax", "a POST operation needs a bulkId")
		}
		if seen[op.BulkID] {
			return fail(http.StatusBadRequest, "uniqueness", "bulkId "+op.BulkID+" is used twice")
		}
		seen[op.BulkID] = true
	}
	// Resolve bulkId references in the path and the data; one that names no earlier successful POST fails.
	res := bulkResolver{created: created}
	path := res.path(op.Path)
	data := res.data(op.Data)
	if res.missing != "" {
		return fail(http.StatusConflict, "invalidValue", "bulkId:"+res.missing+" names no resource created earlier in this request")
	}
	resource, id, ok := scimBulkPath(method, path)
	if !ok {
		return fail(http.StatusBadRequest, "invalidPath", "path must be /Users, /Groups, /Users/{id} or /Groups/{id}")
	}
	if method != http.MethodDelete && len(bytes.TrimSpace(data)) == 0 {
		return fail(http.StatusBadRequest, "invalidSyntax", "data is required for "+method)
	}

	var body io.Reader
	if method != http.MethodDelete {
		body = bytes.NewReader(data)
	}
	sub, err := http.NewRequestWithContext(r.Context(), method, "/scim/v2/tenants/"+tid.String()+"/"+strings.TrimPrefix(path, "/"), body)
	if err != nil {
		return fail(http.StatusBadRequest, "invalidPath", err.Error())
	}
	sub.Host, sub.TLS, sub.RemoteAddr = r.Host, r.TLS, r.RemoteAddr
	for _, h := range []string{"X-Forwarded-Proto", "X-Forwarded-For", "User-Agent", "X-Request-Id"} {
		if v := r.Header.Get(h); v != "" {
			sub.Header.Set(h, v)
		}
	}
	sub.Header.Set("Content-Type", scimContentType)
	if op.Version != "" {
		sub.Header.Set("If-Match", op.Version)
	}
	sub.SetPathValue("tid", tid.String())
	if id != "" {
		sub.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()
	s.scimBulkHandler(method, resource)(rec, sub, tid)

	out["status"] = strconv.Itoa(rec.Code)
	if loc := rec.Header().Get("Location"); loc != "" {
		out["location"] = loc
	}
	if et := rec.Header().Get("ETag"); et != "" {
		out["version"] = et
	}
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if rec.Code >= 400 {
		out["response"] = resp
		return out
	}
	if method == http.MethodPost {
		if newID, _ := resp["id"].(string); newID != "" {
			created[op.BulkID] = newID
			if _, ok := out["location"]; !ok {
				out["location"] = s.scimBase(r, tid) + "/" + resource + "/" + newID
			}
		}
	}
	if _, ok := out["location"]; !ok && id != "" {
		out["location"] = s.scimBase(r, tid) + "/" + resource + "/" + id
	}
	return out
}

func (s *Server) scimBulkHandler(method, resource string) func(http.ResponseWriter, *http.Request, uuid.UUID) {
	users := map[string]func(http.ResponseWriter, *http.Request, uuid.UUID){
		http.MethodPost: s.scimCreateUser, http.MethodPut: s.scimReplaceUser,
		http.MethodPatch: s.scimPatchUser, http.MethodDelete: s.scimDeleteUser}
	groups := map[string]func(http.ResponseWriter, *http.Request, uuid.UUID){
		http.MethodPost: s.scimCreateGroup, http.MethodPut: s.scimReplaceGroup,
		http.MethodPatch: s.scimPatchGroup, http.MethodDelete: s.scimDeleteGroup}
	if resource == "Users" {
		return users[method]
	}
	return groups[method]
}
