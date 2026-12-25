// SPDX-License-Identifier: Apache-2.0

// Package keycloaktest is an in-memory stand-in for the parts of Keycloak's admin REST API that maturad uses, for
// tests that should not need a running Keycloak.
package keycloaktest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	Realm        = "matura"
	ClientID     = "matura-admin"
	ClientSecret = "fake-secret"
)

// importFile answers import-config with a file. A file Keycloak cannot parse is an internal error there.
func (f *Server) importFile(w http.ResponseWriter, r *http.Request) {
	file, header, err := r.FormFile("file")
	if err != nil || r.FormValue("providerId") == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "HTTP 400 Bad Request"})
		return
	}
	defer file.Close()
	content, _ := io.ReadAll(file)
	f.ImportedFiles = append(f.ImportedFiles, ImportedFile{ProviderID: r.FormValue("providerId"), Name: header.Filename,
		ContentType: header.Header.Get("Content-Type"), Content: string(content)})
	cfg, ok := f.FileImports[string(content)]
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "unknown_error"})
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

// Session is a fake SSO session.
type Session struct {
	ID         string            `json:"id"`
	UserID     string            `json:"userId"`
	IPAddress  string            `json:"ipAddress"`
	Start      int64             `json:"start"`
	LastAccess int64             `json:"lastAccess"`
	RememberMe bool              `json:"rememberMe"`
	Clients    map[string]string `json:"clients"`
}

// Credential is a fake stored credential.
type Credential struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	UserLabel   string `json:"userLabel,omitempty"`
	CreatedDate int64  `json:"createdDate"`
}

// ImportedFile is a file import-config was sent.
type ImportedFile struct{ ProviderID, Name, ContentType, Content string }

// Server is a fake Keycloak. Its fields may be read under Lock/Unlock.
type Server struct {
	*httptest.Server
	sync.Mutex

	Sessions    map[string][]Session    // by user id
	Credentials map[string][]Credential // by user id
	RealmRoles  map[string][]string     // realm role names by user id
	Roles       []string                // the realm's roles that may be given to people (roleRep)
	RefuseRoles bool                    // answer 403 to role changes, as to a service account without manage-users
	RolesDown   bool                    // answer 503 to role-mapping reads only
	IdPs        map[string]map[string]any
	Mappers     map[string][]map[string]any
	Imports     map[string]map[string]string // import-config answers by fromUrl
	// FileImports are the answers to import-config with a file, by the file's content; ImportedFiles what it was sent
	FileImports   map[string]map[string]string
	ImportedFiles []ImportedFile
	TokenCalls    int
	Logouts       []string                       // user ids signed out everywhere
	Deleted       []string                       // user ids whose accounts were deleted
	ActionEmails  []string                       // "<user id>:<actions>" of execute-actions emails sent
	Accounts      map[string]map[string]any      // user representations by id
	Federated     map[string][]FederatedIdentity // links to identity providers by user id (federated.go)
	// FederatedDown answers 503 to federated-identity calls only
	FederatedDown bool
	Down          bool                      // answer 503 to every admin call, as if Keycloak were failing
	Clients       map[string]map[string]any // client representations by internal id
	Secrets       map[string]string         // client secrets by internal id
	ServiceUser   map[string]string         // service-account user id by client internal id
	Flows         []string                  // aliases of the realm's authentication flows
	MaskSecrets   bool                      // read identity providers back as Keycloak does: clientSecret masked
	IdPWrites     int                       // identity providers created or updated
	tokens        map[string]bool

	RefuseUpdates string          // when set, account updates answer 400 with this message
	DeletesFail   bool            // answer 503 to account deletions only
	OnUpdate      func(id string) // runs after an account update, with the server locked
}

// New starts a fake Keycloak for the realm Realm, closed when the test ends.
func New(t testing.TB) *Server {
	f := &Server{Sessions: map[string][]Session{}, Credentials: map[string][]Credential{},
		RealmRoles: map[string][]string{}, Roles: []string{"matura-operator", "offline_access"},
		IdPs: map[string]map[string]any{}, Mappers: map[string][]map[string]any{},
		Imports: map[string]map[string]string{}, FileImports: map[string]map[string]string{},
		Clients: map[string]map[string]any{}, Secrets: map[string]string{},
		ServiceUser: map[string]string{}, Accounts: map[string]map[string]any{}, tokens: map[string]bool{},
		Federated: map[string][]FederatedIdentity{},
		Flows:     []string{"matura browser", "matura reset credentials"}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

// Issuer is the realm's issuer URL on the fake.
func (f *Server) Issuer() string { return f.URL + "/realms/" + Realm }

// ClientByClientID returns the representation of the client with that clientId, or nil.
func (f *Server) ClientByClientID(clientID string) map[string]any {
	f.Lock()
	defer f.Unlock()
	for _, c := range f.Clients {
		if c["clientId"] == clientID {
			return c
		}
	}
	return nil
}

// AddSession records a session for the user and returns its id.
func (f *Server) AddSession(userID, ip string, clients ...string) string {
	f.Lock()
	defer f.Unlock()
	cl := map[string]string{}
	for _, c := range clients {
		cl[randomID()] = c
	}
	now := time.Now().UnixMilli()
	s := Session{ID: randomID(), UserID: userID, IPAddress: ip, Start: now - 60000, LastAccess: now, Clients: cl}
	f.Sessions[userID] = append(f.Sessions[userID], s)
	return s.ID
}

// AddCredential records a credential of the given type for the user and returns its id.
func (f *Server) AddCredential(userID, typ, label string) string {
	f.Lock()
	defer f.Unlock()
	c := Credential{ID: randomID(), Type: typ, UserLabel: label, CreatedDate: time.Now().UnixMilli()}
	f.Credentials[userID] = append(f.Credentials[userID], c)
	return c.ID
}

// AddAccount records an account with this email (also its username) and returns its id.
func (f *Server) AddAccount(email, first, last string) string {
	f.Lock()
	defer f.Unlock()
	id := uuidLike()
	f.Accounts[id] = map[string]any{"id": id, "username": strings.ToLower(email), "email": email,
		"emailVerified": true, "enabled": true, "firstName": first, "lastName": last}
	return id
}

// GrantRealmRole gives the user the realm role.
func (f *Server) GrantRealmRole(userID, role string) {
	f.Lock()
	defer f.Unlock()
	f.RealmRoles[userID] = append(f.RealmRoles[userID], role)
}

// Account returns a copy of the account's representation, or nil.
func (f *Server) Account(id string) map[string]any {
	f.Lock()
	defer f.Unlock()
	a, ok := f.Accounts[id]
	if !ok {
		return nil
	}
	b, _ := json.Marshal(a)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

// ExpireTokens makes every issued access token invalid, as if Keycloak restarted with new keys.
func (f *Server) ExpireTokens() {
	f.Lock()
	defer f.Unlock()
	f.tokens = map[string]bool{}
}

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// secretMask is what Keycloak shows instead of a secret.
const secretMask = "**********"

// maskSecret is a copy of an identity provider with its client secret masked.
func maskSecret(idp map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range idp {
		out[k] = v
	}
	if cfg, ok := idp["config"].(map[string]any); ok {
		c := map[string]any{}
		for k, v := range cfg {
			c[k] = v
		}
		if _, ok := c["clientSecret"]; ok {
			c["clientSecret"] = secretMask
		}
		out["config"] = c
	}
	return out
}

// uuidLike returns a random version-4 UUID string, like the ids Keycloak assigns.
func uuidLike() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *Server) serve(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()
	if r.URL.Path == "/realms/"+Realm+"/protocol/openid-connect/token" {
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("client_id") != ClientID ||
			r.PostForm.Get("client_secret") != ClientSecret {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized_client"})
			return
		}
		f.TokenCalls++
		tok := randomID()
		f.tokens[tok] = true
		writeJSON(w, http.StatusOK, map[string]any{"access_token": tok, "expires_in": 300, "token_type": "Bearer"})
		return
	}
	prefix := "/admin/realms/" + Realm + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Realm not found."})
		return
	}
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); !ok || !f.tokens[tok] {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.Down {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, prefix), "/")
	route := r.Method + " " + strings.Join(pattern(parts), "/")
	switch route {
	case "GET authentication/flows":
		out := []map[string]any{}
		for _, a := range f.Flows {
			out = append(out, map[string]any{"alias": a})
		}
		writeJSON(w, http.StatusOK, out)
	case "GET users":
		email := strings.ToLower(r.URL.Query().Get("email"))
		out := []map[string]any{}
		for _, a := range f.Accounts {
			if e, _ := a["email"].(string); email == "" || strings.ToLower(e) == email {
				out = append(out, a)
			}
		}
		writeJSON(w, http.StatusOK, paged(r, out))
	case "POST users":
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		email, _ := in["email"].(string)
		for _, a := range f.Accounts {
			if e, _ := a["email"].(string); strings.EqualFold(e, email) {
				writeJSON(w, http.StatusConflict, map[string]string{"errorMessage": "User exists with same email"})
				return
			}
		}
		id := uuidLike()
		in["id"] = id
		if _, ok := in["username"]; !ok {
			in["username"] = strings.ToLower(email)
		}
		f.Accounts[id] = in
		w.Header().Set("Location", f.URL+prefix+"users/"+id)
		w.WriteHeader(http.StatusCreated)
	case "GET users/*":
		a, ok := f.Accounts[parts[1]]
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
			return
		}
		writeJSON(w, http.StatusOK, a)
	case "PUT users/*/execute-actions-email":
		if _, ok := f.Accounts[parts[1]]; !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
			return
		}
		var actions []string
		_ = json.NewDecoder(r.Body).Decode(&actions)
		f.ActionEmails = append(f.ActionEmails, parts[1]+":"+strings.Join(actions, ","))
		w.WriteHeader(http.StatusNoContent)
	case "PUT users/*":
		if _, ok := f.Accounts[parts[1]]; !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
			return
		}
		if f.RefuseUpdates != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"errorMessage": f.RefuseUpdates})
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		in["id"] = parts[1]
		f.Accounts[parts[1]] = in
		if f.OnUpdate != nil {
			f.OnUpdate(parts[1])
		}
		w.WriteHeader(http.StatusNoContent)
	case "GET users/*/role-mappings/realm/composite":
		if f.RolesDown {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
			return
		}
		if _, ok := f.Accounts[parts[1]]; !ok && f.RealmRoles[parts[1]] == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
			return
		}
		out := []map[string]any{}
		for _, name := range f.RealmRoles[parts[1]] {
			out = append(out, roleRep(name))
		}
		writeJSON(w, http.StatusOK, out)
	case "GET users/*/role-mappings/realm", "GET users/*/role-mappings/realm/available":
		if _, ok := f.Accounts[parts[1]]; !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
			return
		}
		out, held := []map[string]any{}, f.RealmRoles[parts[1]]
		if parts[len(parts)-1] == "available" {
			for _, name := range f.Roles {
				if !slices.Contains(held, name) {
					out = append(out, roleRep(name))
				}
			}
		} else {
			for _, name := range held {
				out = append(out, roleRep(name))
			}
		}
		writeJSON(w, http.StatusOK, out)
	case "POST users/*/role-mappings/realm", "DELETE users/*/role-mappings/realm":
		if _, ok := f.Accounts[parts[1]]; !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
			return
		}
		if f.RefuseRoles {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "HTTP 403 Forbidden"})
			return
		}
		var roles []struct{ ID, Name string }
		_ = json.NewDecoder(r.Body).Decode(&roles)
		for _, role := range roles {
			if !slices.Contains(f.Roles, role.Name) || roleRep(role.Name)["id"] != role.ID {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "Role not found"})
				return
			}
		}
		for _, role := range roles {
			held := slices.DeleteFunc(slices.Clone(f.RealmRoles[parts[1]]), func(n string) bool { return n == role.Name })
			if r.Method == http.MethodPost {
				held = append(held, role.Name)
			}
			f.RealmRoles[parts[1]] = held
		}
		w.WriteHeader(http.StatusNoContent)
	case "GET users/*/sessions":
		writeJSON(w, http.StatusOK, orEmpty(f.Sessions[parts[1]]))
	case "POST users/*/logout":
		delete(f.Sessions, parts[1])
		f.Logouts = append(f.Logouts, parts[1])
		w.WriteHeader(http.StatusNoContent)
	case "DELETE sessions/*":
		for uid, list := range f.Sessions {
			for i, s := range list {
				if s.ID == parts[1] {
					f.Sessions[uid] = append(list[:i:i], list[i+1:]...)
					w.WriteHeader(http.StatusNoContent)
					return
				}
			}
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Sesssion not found"})
	case "DELETE users/*":
		if f.DeletesFail {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
			return
		}
		f.Deleted = append(f.Deleted, parts[1])
		delete(f.Accounts, parts[1])
		delete(f.Sessions, parts[1])
		delete(f.Credentials, parts[1])
		delete(f.Federated, parts[1])
		w.WriteHeader(http.StatusNoContent)
	case "GET users/*/credentials":
		writeJSON(w, http.StatusOK, orEmpty(f.Credentials[parts[1]]))
	case "DELETE users/*/credentials/*":
		list := f.Credentials[parts[1]]
		for i, c := range list {
			if c.ID == parts[3] {
				f.Credentials[parts[1]] = append(list[:i:i], list[i+1:]...)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Credential not found"})
	case "POST identity-provider/import-config":
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			f.importFile(w, r)
			return
		}
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		cfg, ok := f.Imports[in["fromUrl"]]
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"errorMessage": "Could not import config"})
			return
		}
		writeJSON(w, http.StatusOK, cfg)
	case "POST identity-provider/instances":
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		alias, _ := in["alias"].(string)
		if _, ok := f.IdPs[alias]; ok {
			writeJSON(w, http.StatusConflict, map[string]string{"errorMessage": "Identity Provider " + alias + " already exists"})
			return
		}
		f.IdPs[alias] = in
		f.IdPWrites++
		w.WriteHeader(http.StatusCreated)
	case "GET identity-provider/instances/*":
		idp, ok := f.IdPs[parts[2]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if f.MaskSecrets {
			idp = maskSecret(idp)
		}
		writeJSON(w, http.StatusOK, idp)
	case "PUT identity-provider/instances/*":
		if _, ok := f.IdPs[parts[2]]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		if cfg, _ := in["config"].(map[string]any); cfg != nil && cfg["clientSecret"] == secretMask {
			old, _ := f.IdPs[parts[2]]["config"].(map[string]any)
			cfg["clientSecret"] = old["clientSecret"] // as Keycloak: the mask keeps the secret it holds
		}
		f.IdPs[parts[2]] = in
		f.IdPWrites++
		w.WriteHeader(http.StatusNoContent)
	case "DELETE identity-provider/instances/*":
		if _, ok := f.IdPs[parts[2]]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(f.IdPs, parts[2])
		delete(f.Mappers, parts[2])
		w.WriteHeader(http.StatusNoContent)
	case "GET identity-provider/instances/*/mappers":
		writeJSON(w, http.StatusOK, orEmpty(f.Mappers[parts[2]]))
	case "POST identity-provider/instances/*/mappers":
		if _, ok := f.IdPs[parts[2]]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		in["id"] = randomID()
		f.Mappers[parts[2]] = append(f.Mappers[parts[2]], in)
		w.WriteHeader(http.StatusCreated)
	case "DELETE identity-provider/instances/*/mappers/*":
		list := f.Mappers[parts[2]]
		for i, m := range list {
			if m["id"] == parts[4] {
				f.Mappers[parts[2]] = append(list[:i:i], list[i+1:]...)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case "POST clients":
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		mappers, _ := in["protocolMappers"].([]any)
		for _, m := range mappers {
			if !allowedMapper(m) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "HTTP 403 Forbidden"})
				return
			}
		}
		for _, c := range f.Clients {
			if c["clientId"] == in["clientId"] {
				writeJSON(w, http.StatusConflict, map[string]string{"errorMessage": "Client already exists"})
				return
			}
		}
		id := uuidLike()
		in["id"] = id
		f.Clients[id] = in
		f.Secrets[id] = randomID()
		f.ServiceUser[id] = uuidLike()
		w.WriteHeader(http.StatusCreated)
	case "GET clients":
		out := []map[string]any{}
		for _, c := range f.Clients {
			if q := r.URL.Query().Get("clientId"); q == "" || c["clientId"] == q {
				out = append(out, c)
			}
		}
		writeJSON(w, http.StatusOK, paged(r, out))
	case "PUT clients/*":
		c, ok := f.Clients[parts[1]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		for k, v := range in {
			// like Keycloak, attributes are merged into the client's, and an empty one is removed
			if attrs, ok := v.(map[string]any); ok && k == "attributes" {
				merged, _ := c[k].(map[string]any)
				if merged == nil {
					merged = map[string]any{}
				}
				for name, value := range attrs {
					if value == "" {
						delete(merged, name)
					} else {
						merged[name] = value
					}
				}
				v = merged
			}
			c[k] = v
		}
		w.WriteHeader(http.StatusNoContent)
	case "POST clients/*/protocol-mappers/models":
		c, ok := f.Clients[parts[1]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		if !allowedMapper(in) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "HTTP 403 Forbidden"})
			return
		}
		in["id"] = randomID()
		list, _ := c["protocolMappers"].([]any)
		c["protocolMappers"] = append(list, in)
		w.WriteHeader(http.StatusCreated)
	case "DELETE clients/*":
		if _, ok := f.Clients[parts[1]]; !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Could not find client"})
			return
		}
		delete(f.Clients, parts[1])
		delete(f.Secrets, parts[1])
		delete(f.ServiceUser, parts[1])
		w.WriteHeader(http.StatusNoContent)
	case "GET clients/*/service-account-user":
		if _, ok := f.Clients[parts[1]]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"id": f.ServiceUser[parts[1]],
			"username": "service-account-" + f.Clients[parts[1]]["clientId"].(string)})
	case "GET clients/*/client-secret", "POST clients/*/client-secret":
		if _, ok := f.Clients[parts[1]]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodPost {
			f.Secrets[parts[1]] = randomID()
		}
		writeJSON(w, http.StatusOK, map[string]string{"type": "secret", "value": f.Secrets[parts[1]]})
	default:
		if f.serveFederated(w, r, route, parts) {
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "fake keycloak does not serve " + route})
	}
}

// paged is the part of a list that first and max ask for, in the order of the ids; without max, all of it.
func paged(r *http.Request, list []map[string]any) []map[string]any {
	slices.SortFunc(list, func(a, b map[string]any) int {
		x, _ := a["id"].(string)
		y, _ := b["id"].(string)
		return strings.Compare(x, y)
	})
	max, err := strconv.Atoi(r.URL.Query().Get("max"))
	if err != nil {
		return list
	}
	first, _ := strconv.Atoi(r.URL.Query().Get("first"))
	first = min(first, len(list))
	return list[first:min(first+max, len(list))]
}

// pattern replaces ids in an admin path with *, keeping the fixed words.
func pattern(parts []string) []string {
	fixed := map[string]bool{"users": true, "sessions": true, "logout": true, "credentials": true,
		"identity-provider": true, "instances": true, "mappers": true, "import-config": true, "clients": true,
		"service-account-user": true, "client-secret": true, "protocol-mappers": true, "models": true, "execute-actions-email": true,
		"authentication": true, "flows": true, "role-mappings": true, "realm": true, "composite": true,
		"available":          true,
		"federated-identity": true}
	out := make([]string, len(parts))
	for i, p := range parts {
		if fixed[p] {
			out[i] = p
		} else {
			out[i] = "*"
		}
	}
	return out
}

// roleRep is a realm role as the role-mapping calls show it. Its id is not its name, as in Keycloak.
func roleRep(name string) map[string]any { return map[string]any{"id": "role-" + name, "name": name} }

func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

// allowedMapper says whether maturad's service account may give a client this protocol mapper: under the shipped
// realm's allowedProtocolMapperTypesForClientAdministrators, Matura's token mapper only (as Keycloak 26.8 answers).
func allowedMapper(m any) bool {
	rep, _ := m.(map[string]any)
	return rep["protocolMapper"] == "matura-token-mapper"
}
