// SPDX-License-Identifier: Apache-2.0

package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// SCIM Groups: the tenant's directory groups. Membership changes grant and revoke the app roles the tenant mapped
// to the group, by its name, externalId or id (POST /v1/tenants/{tid}/scim/group-mappings).

func parseSCIMGroup(res map[string]any) (store.SCIMGroup, error) {
	var g store.SCIMGroup
	if _, v, ok := getCI(res, "schemas"); ok {
		list, _ := v.([]any)
		found := false
		for _, s := range list {
			found = found || strings.EqualFold(fmt.Sprint(s), scimCoreGroup)
		}
		if !found {
			return g, scimErr(http.StatusBadRequest, "invalidSyntax", "schemas must include "+scimCoreGroup)
		}
	}
	_, name, _ := getCI(res, "displayName")
	p, err := scimString(name, "displayName")
	if err != nil {
		return g, err
	}
	if p == nil {
		return g, scimErr(http.StatusBadRequest, "invalidValue", "displayName is required")
	}
	g.DisplayName = *p
	_, ext, _ := getCI(res, "externalId")
	if g.ExternalID, err = scimString(ext, "externalId"); err != nil {
		return g, err
	}
	_, members, _ := getCI(res, "members")
	if members == nil {
		g.Members = []store.SCIMRef{}
		return g, nil
	}
	list, ok := members.([]any)
	if !ok {
		return g, scimErr(http.StatusBadRequest, "invalidValue", "members must be a list")
	}
	g.Members = make([]store.SCIMRef, 0, len(list))
	for _, m := range list {
		v, ok := elemValue(m)
		if !ok {
			return g, scimErr(http.StatusBadRequest, "invalidValue", "each member needs a value (a user id)")
		}
		id, err := uuid.Parse(v)
		if err != nil {
			return g, scimErr(http.StatusBadRequest, "invalidValue", fmt.Sprintf("member %q is not a user id of "+
				"this organisation", v))
		}
		g.Members = append(g.Members, store.SCIMRef{ID: id})
	}
	return g, nil
}

func (s *Server) scimGroupResource(base string, g store.SCIMGroup) map[string]any {
	res := map[string]any{"schemas": []string{scimCoreGroup}, "id": g.ID.String(), "displayName": g.DisplayName,
		"meta": map[string]any{"resourceType": "Group", "created": scimTime(g.CreatedAt),
			"lastModified": scimTime(g.UpdatedAt), "version": scimETag(g.Version),
			"location": base + "/Groups/" + g.ID.String()}}
	if g.ExternalID != nil {
		res["externalId"] = *g.ExternalID
	}
	if g.Members != nil {
		members := make([]map[string]any, 0, len(g.Members))
		for _, m := range g.Members {
			members = append(members, map[string]any{"value": m.ID.String(), "display": m.Display,
				"$ref": base + "/Users/" + m.ID.String(), "type": "User"})
		}
		res["members"] = members
	}
	return res
}

func (s *Server) writeSCIMGroup(w http.ResponseWriter, r *http.Request, tid uuid.UUID, status int, g store.SCIMGroup) {
	res := s.scimGroupResource(s.scimBase(r, tid), g)
	w.Header().Set("ETag", scimETag(g.Version))
	if status == http.StatusCreated {
		w.Header().Set("Location", res["meta"].(map[string]any)["location"].(string))
	}
	writeSCIM(w, status, projectSCIM(r, res))
}

func (s *Server) scimListGroups(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	conds, start, count, err := scimListParams(r)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	sc, err := toStoreConds(conds, true)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	list, total, err := s.store.ListSCIMGroups(r.Context(), tid, store.SCIMQuery{Conds: sc, Offset: start - 1,
		Limit: count}, wantsAttr(r, "members"))
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	base := s.scimBase(r, tid)
	res := make([]map[string]any, 0, len(list))
	for _, g := range list {
		res = append(res, s.scimGroupResource(base, g))
	}
	writeSCIM(w, http.StatusOK, scimListResponse(r, total, start, res))
}

func (s *Server) scimGetGroup(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	id, ok := scimUserID(w, r)
	if !ok {
		return
	}
	g, err := s.store.GetSCIMGroup(r.Context(), tid, id, wantsAttr(r, "members"))
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	if notModified(w, r, g.Version) {
		return
	}
	s.writeSCIMGroup(w, r, tid, http.StatusOK, g)
}

func (s *Server) scimCreateGroup(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	var res map[string]any
	if err := readSCIMBody(w, r, &res); err != nil {
		s.scimFail(w, r, err)
		return
	}
	in, err := parseSCIMGroup(res)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	in.TenantID = tid
	g, err := s.store.CreateSCIMGroup(r.Context(), in)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	s.writeSCIMGroup(w, r, tid, http.StatusCreated, g)
}

func (s *Server) scimReplaceGroup(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	id, ok := scimUserID(w, r)
	if !ok {
		return
	}
	ifv, err := scimIfMatch(r)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	var res map[string]any
	if err := readSCIMBody(w, r, &res); err != nil {
		s.scimFail(w, r, err)
		return
	}
	in, err := parseSCIMGroup(res)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	in.TenantID, in.ID = tid, id
	g, err := s.store.ReplaceSCIMGroup(r.Context(), in, ifv)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	s.writeSCIMGroup(w, r, tid, http.StatusOK, g)
}

// scimMemberChange reads operations that do nothing but add and remove members they name, as identity providers send
// them: `add` of members (by path, or in a value without one), `remove` of members with a list, and `remove` of
// members[value eq "<id>"]. A person named by several operations ends as the last one says. ok is false for anything
// else (a rename, a replacement, all members removed, a value that is not a user id), which needs the whole group.
func scimMemberChange(ops []scimPatchOperation) (add, remove []uuid.UUID, ok bool) {
	last := map[uuid.UUID]bool{} // whether the person is a member afterwards
	var order []uuid.UUID
	note := func(value string, member bool) bool {
		id, err := uuid.Parse(value)
		if err != nil || len(value) != 36 {
			return false
		}
		if _, seen := last[id]; !seen {
			order = append(order, id)
		}
		last[id] = member
		return true
	}
	for _, op := range ops {
		kind, path, value := strings.ToLower(op.Op), op.Path, op.Value
		if kind != "add" && kind != "remove" {
			return nil, nil, false
		}
		if path == "" {
			obj, isObj := value.(map[string]any)
			if kind != "add" || !isObj || len(obj) != 1 {
				return nil, nil, false
			}
			for k, v := range obj {
				path, value = k, v
			}
		}
		p, err := parseSCIMPath(path)
		if err != nil || !strings.EqualFold(p.Attr, "members") || len(p.Rest) > 0 {
			return nil, nil, false
		}
		if p.Filter != nil {
			c := p.Filter[0]
			id, isText := c.Value.(string)
			if kind != "remove" || len(p.Filter) != 1 || !strings.EqualFold(c.Attr, "value") || c.Bracket != nil ||
				!isText || !note(id, false) {
				return nil, nil, false
			}
			continue
		}
		list, isList := value.([]any)
		if _, one := elemValue(value); one {
			list, isList = []any{value}, true
		}
		if !isList {
			return nil, nil, false
		}
		for _, e := range list {
			if id, has := elemValue(e); !has || !note(id, kind == "add") {
				return nil, nil, false
			}
		}
	}
	for _, id := range order {
		if last[id] {
			add = append(add, id)
		} else {
			remove = append(remove, id)
		}
	}
	return add, remove, len(ops) > 0
}

// scimPatchGroup applies the operations (rename, add and remove members) and answers 204, as Okta and Entra ID
// expect; the response would otherwise carry every member. Operations that only name members to add and remove change
// those and read no others (scimMemberChange). For the rest the result is saved at the version read; when the group
// changed in between, a request without If-Match is applied again (retryConcurrent).
func (s *Server) scimPatchGroup(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	id, ok := scimUserID(w, r)
	if !ok {
		return
	}
	ifv, err := scimIfMatch(r)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	raw, err := readSCIMPatch(w, r)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	req, err := scimPatchOps(raw)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	answersGroup := len(splitAttrs(r.URL.Query().Get("attributes"))) > 0
	if add, remove, ok := scimMemberChange(req.Operations); ok {
		g, err := s.store.ChangeSCIMGroupMembers(r.Context(), tid, id, add, remove, ifv)
		if err == nil && answersGroup {
			g, err = s.store.GetSCIMGroup(r.Context(), tid, id, wantsAttr(r, "members"))
		}
		if err != nil {
			s.scimFail(w, r, err)
			return
		}
		s.scimGroupPatched(w, r, tid, g, answersGroup)
		return
	}
	var g store.SCIMGroup
	err = retryConcurrent(ifv, func() error {
		req, err := scimPatchOps(raw)
		if err != nil {
			return err
		}
		cur, err := s.store.GetSCIMGroup(r.Context(), tid, id, true)
		if err != nil {
			return err
		}
		if ifv != 0 && ifv != cur.Version {
			return store.ErrVersion
		}
		res, err := asJSONMap(s.scimGroupResource(s.scimBase(r, tid), cur))
		if err != nil {
			return err
		}
		if err := applySCIMPatch(res, req.Operations); err != nil {
			return err
		}
		in, err := parseSCIMGroup(res)
		if err != nil {
			return err
		}
		in.TenantID, in.ID = tid, id
		if scimReadHook != nil {
			scimReadHook()
		}
		g, err = s.store.ReplaceSCIMGroup(r.Context(), in, cur.Version)
		return err
	})
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	s.scimGroupPatched(w, r, tid, g, answersGroup)
}

// scimGroupPatched answers a PATCH of a group: 204 with the new ETag, or the group when attributes were asked for.
func (s *Server) scimGroupPatched(w http.ResponseWriter, r *http.Request, tid uuid.UUID, g store.SCIMGroup, answersGroup bool) {
	if answersGroup {
		s.writeSCIMGroup(w, r, tid, http.StatusOK, g)
		return
	}
	w.Header().Set("ETag", scimETag(g.Version))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) scimDeleteGroup(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	id, ok := scimUserID(w, r)
	if !ok {
		return
	}
	ifv, err := scimIfMatch(r)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	if err := s.store.DeleteSCIMGroup(r.Context(), tid, id, ifv); err != nil {
		s.scimFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
