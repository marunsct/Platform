// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/store"
)

// SCIM Users: people provisioned into the tenant, backed by Keycloak accounts (created, or linked by email when the
// address is in one of the tenant's verified domains) and tenant memberships.

// scimUserExtra are the core User attributes kept as sent, besides the ones Matura models.
var scimUserExtra = map[string]string{}

func init() {
	for _, k := range []string{"name", "nickName", "profileUrl", "title", "userType", "preferredLanguage", "locale",
		"timezone", "phoneNumbers", "addresses", "ims", "photos", "roles", "entitlements", "x509Certificates"} {
		scimUserExtra[strings.ToLower(k)] = k
	}
}

var scimEnterpriseAttrs = []string{"employeeNumber", "costCenter", "organization", "division", "department", "manager"}

func scimString(v any, field string) (*string, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		if x = strings.TrimSpace(x); x == "" {
			return nil, nil
		}
		return &x, nil
	}
	return nil, scimErr(http.StatusBadRequest, "invalidValue", field+" must be a string")
}

func scimBool(v any, field string) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case string: // Entra ID has sent "True" and "False"
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, scimErr(http.StatusBadRequest, "invalidValue", field+" must be true or false")
}

func validEmail(s string) bool {
	at := strings.LastIndexByte(s, '@')
	return at > 0 && at < len(s)-1 && len(s) <= 320 && !strings.ContainsAny(s, " \t\r\n<>")
}

// parseSCIMUser reads a User resource. Read-only and unknown attributes (id, meta, groups, password, other
// extensions) are ignored.
func parseSCIMUser(res map[string]any) (store.SCIMUser, error) {
	u := store.SCIMUser{Active: true, Extra: map[string]any{}}
	if _, v, ok := getCI(res, "schemas"); ok {
		list, _ := v.([]any)
		found := false
		for _, s := range list {
			found = found || strings.EqualFold(fmt.Sprint(s), scimCoreUser)
		}
		if !found {
			return u, scimErr(http.StatusBadRequest, "invalidSyntax", "schemas must include "+scimCoreUser)
		}
	}
	for k, v := range res {
		lk := strings.ToLower(k)
		var err error
		switch {
		case lk == "username":
			var p *string
			if p, err = scimString(v, "userName"); err == nil && p != nil {
				u.UserName = *p
			}
		case lk == "externalid":
			u.ExternalID, err = scimString(v, "externalId")
		case lk == "active":
			if v != nil {
				u.Active, err = scimBool(v, "active")
			}
		case lk == "displayname":
			u.DisplayName, err = scimString(v, "displayName")
		case lk == "emails":
			u.Emails, err = parseEmails(v)
		case lk == strings.ToLower(scimEnterprise):
			u.Enterprise, err = parseEnterprise(v)
		case scimUserExtra[lk] != "":
			if v != nil {
				u.Extra[scimUserExtra[lk]] = v
			}
		}
		if err != nil {
			return u, err
		}
	}
	if u.UserName == "" || len(u.UserName) > 256 {
		return u, scimErr(http.StatusBadRequest, "invalidValue", "userName is required (at most 256 characters)")
	}
	if name, ok := u.Extra["name"].(map[string]any); ok {
		_, g, _ := getCI(name, "givenName")
		_, f, _ := getCI(name, "familyName")
		u.GivenName, _ = scimString(g, "name.givenName")
		u.FamilyName, _ = scimString(f, "name.familyName")
		if u.DisplayName == nil {
			_, formatted, _ := getCI(name, "formatted")
			u.DisplayName, _ = scimString(formatted, "name.formatted")
		}
	} else if u.Extra["name"] != nil {
		return u, scimErr(http.StatusBadRequest, "invalidValue", "name must be an object")
	}
	if u.DisplayName == nil {
		u.DisplayName, _ = scimString(strings.TrimSpace(deref(u.GivenName)+" "+deref(u.FamilyName)), "")
	}
	u.Email = primaryEmail(u.Emails)
	if u.Email == "" && strings.Contains(u.UserName, "@") {
		u.Email = u.UserName
		u.Emails = []map[string]any{{"value": u.UserName, "type": "work", "primary": true}}
	}
	if !validEmail(u.Email) {
		return u, scimErr(http.StatusBadRequest, "invalidValue", "an email address is required (emails, or a userName "+
			"that is one)")
	}
	return u, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func parseEmails(v any) ([]map[string]any, error) {
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, scimErr(http.StatusBadRequest, "invalidValue", "emails must be a list")
	}
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			return nil, scimErr(http.StatusBadRequest, "invalidValue", "each email must be an object")
		}
		_, val, _ := getCI(m, "value")
		s, err := scimString(val, "emails.value")
		if err != nil {
			return nil, err
		}
		if s == nil {
			continue
		}
		email := map[string]any{"value": *s}
		if _, t, ok := getCI(m, "type"); ok && t != nil {
			email["type"] = t
		}
		if _, p, ok := getCI(m, "primary"); ok && p != nil {
			b, err := scimBool(p, "emails.primary")
			if err != nil {
				return nil, err
			}
			email["primary"] = b
		}
		if _, d, ok := getCI(m, "display"); ok && d != nil {
			email["display"] = d
		}
		out = append(out, email)
	}
	return out, nil
}

// primaryEmail picks the account's address: the primary email, else the work one, else the first.
func primaryEmail(emails []map[string]any) string {
	for _, e := range emails {
		if e["primary"] == true {
			return e["value"].(string)
		}
	}
	for _, e := range emails {
		if t, _ := e["type"].(string); strings.EqualFold(t, "work") {
			return e["value"].(string)
		}
	}
	if len(emails) > 0 {
		return emails[0]["value"].(string)
	}
	return ""
}

func parseEnterprise(v any) (map[string]any, error) {
	if v == nil {
		return nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, scimErr(http.StatusBadRequest, "invalidValue", "the enterprise extension must be an object")
	}
	out := map[string]any{}
	for _, name := range scimEnterpriseAttrs {
		_, val, ok := getCI(m, name)
		if !ok || val == nil {
			continue
		}
		if name == "manager" {
			switch x := val.(type) {
			case string: // Entra ID sends the manager's id as a plain string
				if x != "" {
					out[name] = map[string]any{"value": x}
				}
			case map[string]any:
				if _, id, _ := getCI(x, "value"); id != nil && id != "" {
					out[name] = x
				}
			default:
				return nil, scimErr(http.StatusBadRequest, "invalidValue", "manager must be an object")
			}
			continue
		}
		s, err := scimString(val, name)
		if err != nil {
			return nil, err
		}
		if s != nil {
			out[name] = *s
		}
	}
	return out, nil
}

func scimTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (s *Server) scimUserResource(base string, u store.SCIMUser) map[string]any {
	res := map[string]any{}
	for k, v := range u.Extra {
		res[k] = v
	}
	schemas := []string{scimCoreUser}
	if len(u.Enterprise) > 0 {
		schemas = append(schemas, scimEnterprise)
		res[scimEnterprise] = u.Enterprise
	}
	res["schemas"] = schemas
	res["id"] = u.UserID.String()
	res["userName"] = u.UserName
	res["active"] = u.Active
	if u.ExternalID != nil {
		res["externalId"] = *u.ExternalID
	}
	if u.DisplayName != nil {
		res["displayName"] = *u.DisplayName
	}
	if len(u.Emails) > 0 {
		res["emails"] = u.Emails
	} else {
		res["emails"] = []map[string]any{{"value": u.Email, "type": "work", "primary": true}}
	}
	groups := make([]map[string]any, 0, len(u.Groups))
	for _, g := range u.Groups {
		groups = append(groups, map[string]any{"value": g.ID.String(), "display": g.Display,
			"$ref": base + "/Groups/" + g.ID.String(), "type": "direct"})
	}
	res["groups"] = groups
	res["meta"] = map[string]any{"resourceType": "User", "created": scimTime(u.CreatedAt),
		"lastModified": scimTime(u.UpdatedAt), "version": scimETag(u.Version),
		"location": base + "/Users/" + u.UserID.String()}
	return res
}

// asJSONMap gives a resource the shape decoded JSON has, for PATCH.
func asJSONMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(b, &out)
}

func (s *Server) writeSCIMUser(w http.ResponseWriter, r *http.Request, tid uuid.UUID, status int, u store.SCIMUser) {
	res := s.scimUserResource(s.scimBase(r, tid), u)
	w.Header().Set("ETag", scimETag(u.Version))
	if status == http.StatusCreated {
		w.Header().Set("Location", res["meta"].(map[string]any)["location"].(string))
	}
	writeSCIM(w, status, projectSCIM(r, res))
}

var errSCIMNoKeycloak = scimErr(http.StatusServiceUnavailable, "", "this installation has not configured "+
	"Keycloak's admin API, which provisioning needs")

func (s *Server) scimNeedKeycloak(w http.ResponseWriter) bool {
	if s.kc == nil {
		writeSCIMError(w, errSCIMNoKeycloak)
		return false
	}
	return true
}

func scimUserID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeSCIMError(w, scimErr(http.StatusNotFound, "", "resource not found"))
		return id, false
	}
	return id, true
}

func (s *Server) scimListUsers(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	conds, start, count, err := scimListParams(r)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	sc, err := toStoreConds(conds, false)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	list, total, err := s.store.ListSCIMUsers(r.Context(), tid, store.SCIMQuery{Conds: sc, Offset: start - 1, Limit: count})
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	base := s.scimBase(r, tid)
	res := make([]map[string]any, 0, len(list))
	for _, u := range list {
		res = append(res, s.scimUserResource(base, u))
	}
	writeSCIM(w, http.StatusOK, scimListResponse(r, total, start, res))
}

func (s *Server) scimGetUser(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	uid, ok := scimUserID(w, r)
	if !ok {
		return
	}
	u, err := s.store.GetSCIMUser(r.Context(), tid, uid)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	if notModified(w, r, u.Version) {
		return
	}
	s.writeSCIMUser(w, r, tid, http.StatusOK, u)
}

var errNotVerifiedDomain = scimErr(http.StatusBadRequest, "invalidValue",
	"the email address is not in one of this organisation's verified domains")

// checkSCIMDomain refuses addresses outside the tenant's verified domains.
func (s *Server) checkSCIMDomain(ctx context.Context, tid uuid.UUID, email string) error {
	ok, err := s.store.IsVerifiedDomain(ctx, tid, email)
	if err == nil && !ok {
		err = errNotVerifiedDomain
	}
	return err
}

// accountChange is what a SCIM user sets on the Keycloak account: email, names, employee number and department.
func accountChange(u store.SCIMUser) keycloak.AccountChange {
	email, first, last := u.Email, deref(u.GivenName), deref(u.FamilyName)
	attr := func(name string) string { s, _ := u.Enterprise[name].(string); return s }
	return keycloak.AccountChange{Email: &email, FirstName: &first, LastName: &last,
		Attributes: map[string]string{"employeeNumber": attr("employeeNumber"), "department": attr("department")}}
}

func accountFieldsChanged(a, b store.SCIMUser) bool {
	x, y := accountChange(a), accountChange(b)
	return !strings.EqualFold(*x.Email, *y.Email) || *x.FirstName != *y.FirstName || *x.LastName != *y.LastName ||
		x.Attributes["employeeNumber"] != y.Attributes["employeeNumber"] ||
		x.Attributes["department"] != y.Attributes["department"]
}

// scimCreateUser provisions a person: their Keycloak account is linked by email or created (email verified, no
// password: they sign in through the tenant's SSO), and they join the tenant. A userName or externalId that is
// already provisioned answers 409 uniqueness.
func (s *Server) scimCreateUser(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	var res map[string]any
	if err := readSCIMBody(w, r, &res); err != nil {
		s.scimFail(w, r, err)
		return
	}
	in, err := parseSCIMUser(res)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	in.TenantID = tid
	if !s.scimNeedKeycloak(w) {
		return
	}
	ctx := r.Context()
	if err := s.checkSCIMDomain(ctx, tid, in.Email); err != nil {
		s.scimFail(w, r, err)
		return
	}
	if _, err := s.store.FindSCIMUser(ctx, tid, in.UserName, deref(in.ExternalID)); err == nil {
		writeSCIMError(w, scimErr(http.StatusConflict, "uniqueness", "a user with this userName or externalId is "+
			"already provisioned"))
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		s.scimFail(w, r, err)
		return
	}
	var linked *keycloak.Account // the account that exists already, which the change below may have to put back
	acct, err := s.kc.AccountByEmail(ctx, in.Email)
	switch {
	case err == nil:
		if !acct.EmailVerified {
			// whoever made it has not shown they hold the address, and may know its password: linking it would hand
			// them the person's account
			s.scimFail(w, r, scimErr(http.StatusConflict, "", "an account with this address exists but has not "+
				"verified it; the address's owner must verify it (or an operator delete the account) before it can be "+
				"provisioned"))
			return
		}
		id, err := uuid.Parse(acct.ID)
		if err != nil {
			s.scimFail(w, r, fmt.Errorf("keycloak account id %q is not a UUID", acct.ID))
			return
		}
		operators, err := s.installationAccount(ctx, id)
		if err != nil {
			s.scimFail(w, r, err)
			return
		}
		if operators {
			s.scimFail(w, r, scimErr(http.StatusConflict, "", "an account with this address exists and cannot be "+
				"provisioned: accounts that run this installation are managed by its operators"))
			return
		}
		found := acct
		linked = &found
	case errors.Is(err, keycloak.ErrNotFound):
		ch := accountChange(in)
		attrs := map[string][]string{}
		for k, v := range ch.Attributes {
			if v != "" {
				attrs[k] = []string{v}
			}
		}
		acct = keycloak.Account{Username: strings.ToLower(in.Email), Email: in.Email, EmailVerified: true,
			Enabled: true, FirstName: *ch.FirstName, LastName: *ch.LastName, Attributes: attrs}
		if acct.ID, err = s.kc.CreateAccount(ctx, acct); err != nil {
			s.scimFail(w, r, err)
			return
		}
		in.CreatedAccount = true
	default:
		s.scimFail(w, r, err)
		return
	}
	if in.UserID, err = uuid.Parse(acct.ID); err != nil {
		s.scimFail(w, r, fmt.Errorf("keycloak account id %q is not a UUID", acct.ID))
		return
	}
	// fail answers with err, first removing the account made for this request
	fail := func(err error) {
		if in.CreatedAccount {
			s.discardAccount(ctx, in.UserID)
		}
		s.scimFail(w, r, err)
	}
	u, err := s.store.GetUser(ctx, in.UserID)
	switch {
	case err == nil && u.Kind != "human":
		fail(scimErr(http.StatusConflict, "uniqueness", "this address belongs to an agent or service account, which "+
			"SCIM does not manage"))
		return
	case err == nil && u.Status == "deleted":
		// the person was erased and their account is still there: have it deleted; the retry then makes a new one
		if _, err := s.store.QueueDirectoryDeletion(ctx, in.UserID); err != nil {
			fail(err)
			return
		}
		fail(scimErr(http.StatusServiceUnavailable, "", "an account with this address is being erased; retry"))
		return
	case err != nil && !errors.Is(err, store.ErrNotFound):
		fail(err)
		return
	}
	in.Account = &store.UserProfile{ID: in.UserID, Email: in.Email, EmailVerified: true,
		DisplayName: deref(in.DisplayName)}
	if linked != nil {
		// everything the database would refuse is found before the account changes
		if err := s.store.CheckSCIMProvision(ctx, in); err != nil {
			fail(err)
			return
		}
		// an account maturad made and discarded may still be waiting to be deleted: it is in use again, as one made
		// for this request
		kept, err := s.store.KeepDirectoryAccount(ctx, in.UserID)
		if err != nil {
			fail(err)
			return
		}
		in.CreatedAccount = kept
		if err := s.kc.UpdateAccount(ctx, linked.ID, accountChange(in)); err != nil {
			fail(err)
			return
		}
	}
	out, err := s.store.ProvisionSCIMUser(ctx, in)
	if err != nil {
		if linked != nil {
			s.restoreSCIMAccount(ctx, store.SCIMUser{TenantID: tid, UserID: in.UserID}, *linked)
		}
		fail(err)
		return
	}
	if !out.Active {
		if err := s.scimSignOut(r, tid, out.UserID); err != nil {
			s.scimFail(w, r, err)
			return
		}
	}
	s.writeSCIMUser(w, r, tid, http.StatusCreated, out)
}

func (s *Server) scimReplaceUser(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	uid, ok := scimUserID(w, r)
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
	in, err := parseSCIMUser(res)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	cur, err := s.store.GetSCIMUser(r.Context(), tid, uid)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	out, err := s.scimSaveUser(r, cur, in, ifv, !in.Active)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	s.writeSCIMUser(w, r, tid, http.StatusOK, out)
}

// scimPatchUser applies the operations to the current resource and saves the result like a PUT, at the version read
// here. When the resource changed in between, a request without If-Match is applied again (retryConcurrent); one with
// it answers 412.
func (s *Server) scimPatchUser(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	uid, ok := scimUserID(w, r)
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
	var out store.SCIMUser
	err = retryConcurrent(ifv, func() error {
		req, err := scimPatchOps(raw)
		if err != nil {
			return err
		}
		cur, err := s.store.GetSCIMUser(r.Context(), tid, uid)
		if err != nil {
			return err
		}
		if ifv != 0 && ifv != cur.Version {
			return store.ErrVersion
		}
		res, err := asJSONMap(s.scimUserResource(s.scimBase(r, tid), cur))
		if err != nil {
			return err
		}
		if err := applySCIMPatch(res, req.Operations); err != nil {
			return err
		}
		in, err := parseSCIMUser(res)
		if err != nil {
			return err
		}
		if scimReadHook != nil {
			scimReadHook()
		}
		out, err = s.scimSaveUser(r, cur, in, cur.Version, !in.Active && patchTouches(req.Operations, "active"))
		return err
	})
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	s.writeSCIMUser(w, r, tid, http.StatusOK, out)
}

// patchTouches says whether an operation names the attribute, by path or as a key of a path-less value.
func patchTouches(ops []scimPatchOperation, attr string) bool {
	for _, op := range ops {
		if strings.EqualFold(stripCoreURN(op.Path), attr) {
			return true
		}
		if m, ok := op.Value.(map[string]any); ok && op.Path == "" {
			if _, _, found := getCI(m, attr); found {
				return true
			}
		}
	}
	return false
}

// controlsSCIMAccount says whether the tenant may act on the account of a user it provisions: it verified the domain
// of the account's email or created it (store.ControlsAccount), and the account does not run the installation.
func (s *Server) controlsSCIMAccount(ctx context.Context, tid, uid uuid.UUID) (bool, error) {
	controls, err := s.store.ControlsAccount(ctx, tid, uid)
	if err != nil || !controls {
		return false, err
	}
	operators, err := s.installationAccount(ctx, uid)
	return err == nil && !operators, err
}

// scimSaveUser stores a replacement and returns the user as stored. The account, in Keycloak and in Matura, follows
// only when the tenant controls it (controlsSCIMAccount); otherwise only the tenant's SCIM record changes. Keycloak is
// changed only once the database would take the change, and is put back if saving it fails all the same. Deactivation
// signs the person out everywhere; so does a repeated request to deactivate (deactivating), so a retry after a failed
// sign-out completes it. When Keycloak cannot say whose account it is, a change to the account answers 503 with
// nothing saved; a deactivation that changes nothing of the account is saved first, and the 503 asks for the retry
// that signs out.
func (s *Server) scimSaveUser(r *http.Request, cur, in store.SCIMUser, ifv int64, deactivating bool) (store.SCIMUser, error) {
	ctx := r.Context()
	in.TenantID, in.UserID, in.CreatedAccount = cur.TenantID, cur.UserID, cur.CreatedAccount
	var none store.SCIMUser
	if ifv != 0 && ifv != cur.Version {
		return none, store.ErrVersion
	}
	if !strings.EqualFold(cur.Email, in.Email) {
		if err := s.checkSCIMDomain(ctx, cur.TenantID, in.Email); err != nil {
			return none, err
		}
	}
	changesKeycloak := accountFieldsChanged(cur, in)
	// Matura's own record of the person follows the email and the display name
	changesAccount := changesKeycloak || deref(cur.DisplayName) != deref(in.DisplayName)
	governed := false
	if changesAccount {
		var err error
		if governed, err = s.controlsSCIMAccount(ctx, cur.TenantID, cur.UserID); err != nil {
			return none, err
		}
	}
	var previous *keycloak.Account // the account as it was, once changed
	if governed && changesKeycloak {
		if s.kc == nil {
			return none, errSCIMNoKeycloak
		}
		if err := s.store.CheckSCIMReplacement(ctx, in, ifv, governed); err != nil {
			return none, err
		}
		acct, err := s.kc.Account(ctx, cur.UserID.String())
		if err != nil {
			return none, err
		}
		if err := s.kc.UpdateAccount(ctx, cur.UserID.String(), accountChange(in)); err != nil {
			return none, err
		}
		previous = &acct
	}
	before, out, err := s.store.ReplaceSCIMUser(ctx, in, ifv, governed)
	if err != nil {
		if previous != nil {
			s.restoreSCIMAccount(ctx, cur, *previous)
		}
		return none, err
	}
	s.seen.Delete(out.UserID)
	if !out.Active && (before.Active || deactivating) {
		if !changesAccount {
			if governed, err = s.controlsSCIMAccount(ctx, cur.TenantID, out.UserID); err != nil {
				return none, err
			}
		}
		if governed {
			if err := s.scimSignOut(r, cur.TenantID, out.UserID); err != nil {
				return none, err
			}
		}
	}
	return out, nil
}

// restoreSCIMAccount puts back what a change that Matura then did not save did to the Keycloak account: prev, the
// account as it was, or, when someone else has saved the user since cur was read, what that save holds. It runs even
// if the request has been cancelled. A failure leaves the two apart until the directory's next change; it is logged
// and audited.
func (s *Server) restoreSCIMAccount(ctx context.Context, cur store.SCIMUser, prev keycloak.Account) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), directoryTimeout)
	defer cancel()
	change := keycloak.AccountChange{FirstName: &prev.FirstName, LastName: &prev.LastName,
		Attributes: map[string]string{"employeeNumber": prev.Attribute("employeeNumber"),
			"department": prev.Attribute("department")}}
	if prev.Email != "" {
		change.Email, change.EmailVerified = &prev.Email, &prev.EmailVerified
	}
	if latest, err := s.store.GetSCIMUser(ctx, cur.TenantID, cur.UserID); err == nil && latest.Version != cur.Version {
		change = accountChange(latest)
	}
	if err := s.kc.UpdateAccount(ctx, cur.UserID.String(), change); err != nil {
		s.log.ErrorContext(ctx, "putting a Keycloak account back after a failed SCIM change", "user", cur.UserID,
			"err", err)
		if err := s.store.RecordAudit(ctx, store.Scope{TenantID: cur.TenantID}, cur.TenantID,
			"scim.account_restore_failed", "tenants/"+cur.TenantID.String()+"/members/"+cur.UserID.String(),
			map[string]any{"user_id": cur.UserID}); err != nil {
			s.log.ErrorContext(ctx, "recording a failed restore", "err", err)
		}
	}
}

// scimSignOut ends every Keycloak session of a deprovisioned person (refresh tokens stop at once).
func (s *Server) scimSignOut(r *http.Request, tid, uid uuid.UUID) error {
	if s.kc == nil {
		return nil
	}
	if err := s.kc.LogoutUser(r.Context(), uid.String()); err != nil && !errors.Is(err, keycloak.ErrNotFound) {
		return err
	}
	ctx := context.WithoutCancel(r.Context())
	if err := s.store.RecordAudit(ctx, store.Scope{TenantID: tid}, tid, "member.signed_out",
		"tenants/"+tid.String()+"/members/"+uid.String(), map[string]any{"by": "scim"}); err != nil {
		s.log.ErrorContext(ctx, "recording a SCIM sign-out", "err", err)
	}
	return nil
}

// scimDeleteUser deprovisions a person: they leave the tenant (grants revoked) and are signed out. Their account is
// erased only when SCIM created it, its address is in a verified domain and they belong to no other tenant (personal
// ones included); otherwise it stays for their other organisations. An operator's account is neither signed out nor
// erased; when Keycloak cannot say whose it is, the request answers 503 and removes nothing.
func (s *Server) scimDeleteUser(w http.ResponseWriter, r *http.Request, tid uuid.UUID) {
	uid, ok := scimUserID(w, r)
	if !ok {
		return
	}
	ifv, err := scimIfMatch(r)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	ctx := r.Context()
	cur, err := s.store.GetSCIMUser(ctx, tid, uid)
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	governed, err := s.controlsSCIMAccount(ctx, tid, uid) // before the SCIM record, which may say we made it, goes
	if err != nil {
		s.scimFail(w, r, err)
		return
	}
	erasable := false
	if governed && cur.CreatedAccount {
		if erasable, err = s.accountInVerifiedDomain(ctx, tid, uid); err != nil {
			s.scimFail(w, r, err)
			return
		}
	}
	if _, err := s.store.DeleteSCIMUser(ctx, tid, uid, ifv); err != nil {
		s.scimFail(w, r, err)
		return
	}
	s.seen.Delete(uid)
	if governed {
		if err := s.scimSignOut(r, tid, uid); err != nil {
			// the membership is gone either way; a retry would only find 404, so record the failure
			s.log.ErrorContext(ctx, "signing out a deprovisioned user failed", "user", uid, "err", err)
			_ = s.store.RecordAudit(context.WithoutCancel(ctx), store.Scope{TenantID: tid}, tid,
				"scim.sign_out_failed", "tenants/"+tid.String()+"/members/"+uid.String(),
				map[string]any{"error": err.Error()})
		}
	}
	if erasable {
		s.scimEraseIfAlone(r, tid, uid, cur)
	}
	w.WriteHeader(http.StatusNoContent)
}

// accountInVerifiedDomain says whether the account's address (not the one in the SCIM record) is in a domain the
// tenant verified; an account that has moved elsewhere is never erased by SCIM.
func (s *Server) accountInVerifiedDomain(ctx context.Context, tid, uid uuid.UUID) (bool, error) {
	u, err := s.store.GetUser(ctx, uid)
	if errors.Is(err, store.ErrNotFound) || (err == nil && u.Email == nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return s.store.IsVerifiedDomain(ctx, tid, *u.Email)
}

// scimEraseIfAlone erases a deprovisioned person who belongs nowhere else. rec is the SCIM record just deleted: its
// userName, externalId and names are pseudonymised in the audit log with the rest.
func (s *Server) scimEraseIfAlone(r *http.Request, tid, uid uuid.UUID, rec store.SCIMUser) {
	ctx := context.WithoutCancel(r.Context())
	n, err := s.store.OtherMemberships(ctx, tid, uid)
	if err != nil || n > 0 {
		return
	}
	known := []string{rec.UserName, rec.Email, deref(rec.ExternalID), deref(rec.GivenName), deref(rec.FamilyName),
		deref(rec.DisplayName)}
	for _, e := range rec.Emails {
		if v, ok := e["value"].(string); ok {
			known = append(known, v)
		}
	}
	if err := s.store.DeleteUser(ctx, store.Scope{Operator: true}, uid, known...); err != nil {
		s.log.ErrorContext(ctx, "erasing a deprovisioned user", "user", uid, "err", err)
		return
	}
	if s.kc != nil { // otherwise the queued deletion waits
		s.deleteDirectoryAccount(ctx, s.kc, store.Scope{Operator: true}, uid)
	}
}
