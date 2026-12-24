// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"
)

// matura import: people, their organisations and roles from another identity system (TS27, technical
// specification §5.4). Each source's export is converted to Matura's import format and sent to
// POST /admin/v1/users:import in batches, owners first so their organisations exist before others join.

// ImportUser is one person in Matura's import format.
type ImportUser struct {
	Email         string         `json:"email"`
	EmailVerified bool           `json:"email_verified"`
	FirstName     string         `json:"first_name,omitempty"`
	LastName      string         `json:"last_name,omitempty"`
	Disabled      bool           `json:"disabled,omitempty"`
	Source        string         `json:"source"`
	ExternalID    string         `json:"external_id,omitempty"`
	Tenants       []ImportTenant `json:"tenants,omitempty"`
}

// ImportTenant is a membership of an ImportUser.
type ImportTenant struct {
	Slug       string          `json:"slug"`
	Name       string          `json:"name,omitempty"`
	TenantRole string          `json:"tenant_role,omitempty"`
	AppRoles   []ImportAppRole `json:"app_roles,omitempty"`
}

// ImportAppRole is an app role in a membership.
type ImportAppRole struct {
	App  string `json:"app"`
	Role string `json:"role"`
}

// importOptions shape a conversion.
type importOptions struct {
	Tenant      string            // put everyone in this tenant (slug) when the export has no organisations
	TenantName  string            // its name
	Role        string            // tenant role for them (default member)
	Owners      map[string]bool   // emails made owners of --tenant
	RoleMap     map[string]string // source role → tenant role (owner, admin, billing, member)
	AppRole     string            // app:role given to everyone imported into a tenant
	GroupPrefix string            // keycloak: groups under this path become tenants (e.g. /orgs/)
	Warn        func(string)      // told what the export does not say, and what that means for the import
}

func (o importOptions) tenantRole(src string) string {
	if r, ok := o.RoleMap[strings.ToLower(src)]; ok {
		return r
	}
	switch strings.ToLower(strings.TrimPrefix(strings.ToLower(src), "org:")) {
	case "owner":
		return "owner"
	case "admin", "administrator":
		return "admin"
	case "billing":
		return "billing"
	}
	return "member"
}

func (o importOptions) single(u *ImportUser) {
	if o.Tenant == "" || len(u.Tenants) > 0 {
		return
	}
	role := o.Role
	if role == "" {
		role = "member"
	}
	if o.Owners[strings.ToLower(u.Email)] {
		role = "owner"
	}
	u.Tenants = []ImportTenant{{Slug: o.Tenant, Name: o.TenantName, TenantRole: role}}
}

func (o importOptions) appRoles(users []ImportUser) error {
	if o.AppRole == "" {
		return nil
	}
	app, role, ok := strings.Cut(o.AppRole, ":")
	if !ok || app == "" || role == "" {
		return errors.New("--app-role must be app:role")
	}
	for i := range users {
		for j := range users[i].Tenants {
			users[i].Tenants[j].AppRoles = append(users[i].Tenants[j].AppRoles, ImportAppRole{App: app, Role: role})
		}
	}
	return nil
}

// readRecords reads a JSON array, JSON lines (Auth0's bulk export) or a single object holding an array under key.
func readRecords(raw []byte, key string) ([]map[string]any, error) {
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\ufeff")))
	if len(raw) == 0 {
		return nil, errors.New("the file is empty")
	}
	var list []map[string]any
	switch raw[0] {
	case '[':
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		return list, nil
	case '{':
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err == nil && key != "" {
			if arr, ok := obj[key].([]any); ok {
				for _, it := range arr {
					if m, ok := it.(map[string]any); ok {
						list = append(list, m)
					}
				}
				return list, nil
			}
		}
		dec := json.NewDecoder(bytes.NewReader(raw)) // JSON lines
		for dec.More() {
			var m map[string]any
			if err := dec.Decode(&m); err != nil {
				return nil, err
			}
			list = append(list, m)
		}
		return list, nil
	}
	return nil, errors.New("expected JSON (an array, JSON lines or an object)")
}

func str(m map[string]any, path ...string) string {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[p]
	}
	s, _ := cur.(string)
	return s
}

func boolean(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

// fromAuth0 converts Auth0's user export (bulk export job, JSON or JSON lines). Organisations are not in it: use
// --tenant, or app_metadata.tenant (slug) and app_metadata.tenant_role when the app kept them there.
func fromAuth0(raw []byte, o importOptions) ([]ImportUser, error) {
	recs, err := readRecords(raw, "users")
	if err != nil {
		return nil, err
	}
	out := make([]ImportUser, 0, len(recs))
	for _, r := range recs {
		u := ImportUser{Email: str(r, "email"), EmailVerified: boolean(r, "email_verified"), FirstName: str(r, "given_name"),
			LastName: str(r, "family_name"), Disabled: boolean(r, "blocked"), Source: "auth0", ExternalID: str(r, "user_id")}
		if u.FirstName == "" && u.LastName == "" {
			u.FirstName = str(r, "name")
		}
		if slug := str(r, "app_metadata", "tenant"); slug != "" {
			u.Tenants = []ImportTenant{{Slug: slug, TenantRole: o.tenantRole(str(r, "app_metadata", "tenant_role"))}}
		}
		o.single(&u)
		out = append(out, u)
	}
	return out, o.appRoles(out)
}

// fromClerk converts Clerk's Backend API users (GET /v1/users, JSON) or the dashboard's CSV export, with the
// organisation memberships (GET /v1/organization_memberships, JSON) when given.
//
// An address counts as verified only where the export says so: in the CSV, by the column verified_email_addresses. o.Warn
// is told when that column is missing.
func fromClerk(raw, memberships []byte, o importOptions) ([]ImportUser, error) {
	var out []ImportUser
	byID := map[string]int{}
	if t := bytes.TrimSpace(raw); len(t) > 0 && t[0] != '[' && t[0] != '{' {
		rd := csv.NewReader(bytes.NewReader(t))
		rows, err := rd.ReadAll()
		if err != nil {
			return nil, err
		}
		if len(rows) < 1 {
			return nil, errors.New("empty CSV")
		}
		col := map[string]int{}
		for i, h := range rows[0] {
			col[strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\ufeff")))] = i
		}
		get := func(row []string, k string) string {
			if i, ok := col[k]; ok && i < len(row) {
				return strings.TrimSpace(row[i])
			}
			return ""
		}
		if _, ok := col["verified_email_addresses"]; !ok && len(rows) > 1 && o.Warn != nil {
			o.Warn("the CSV has no column verified_email_addresses: everyone is imported with an unverified address")
		}
		for _, row := range rows[1:] {
			email := get(row, "primary_email_address")
			verified := strings.FieldsFunc(get(row, "verified_email_addresses"),
				func(r rune) bool { return r == '|' || r == ',' })
			u := ImportUser{Email: email, FirstName: get(row, "first_name"), LastName: get(row, "last_name"),
				EmailVerified: email != "" && slices.ContainsFunc(verified,
					func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), email) }),
				Disabled: strings.EqualFold(get(row, "banned"), "true") || strings.EqualFold(get(row, "locked"), "true"),
				Source:   "clerk", ExternalID: get(row, "id")}
			byID[u.ExternalID] = len(out)
			out = append(out, u)
		}
	} else {
		recs, err := readRecords(raw, "data")
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			primary := str(r, "primary_email_address_id")
			u := ImportUser{FirstName: str(r, "first_name"), LastName: str(r, "last_name"), Disabled: boolean(r, "banned") ||
				boolean(r, "locked"), Source: "clerk", ExternalID: str(r, "id")}
			if list, ok := r["email_addresses"].([]any); ok {
				for _, e := range list {
					em, _ := e.(map[string]any)
					if em == nil || (primary != "" && str(em, "id") != primary) {
						continue
					}
					u.Email = str(em, "email_address")
					u.EmailVerified = str(em, "verification", "status") == "verified"
					break
				}
			}
			byID[u.ExternalID] = len(out)
			out = append(out, u)
		}
	}
	if len(memberships) > 0 {
		recs, err := readRecords(memberships, "data")
		if err != nil {
			return nil, fmt.Errorf("memberships: %w", err)
		}
		for _, m := range recs {
			i, ok := byID[str(m, "public_user_data", "user_id")]
			if !ok {
				continue
			}
			slug := str(m, "organization", "slug")
			if slug == "" {
				continue
			}
			out[i].Tenants = append(out[i].Tenants, ImportTenant{Slug: slug, Name: str(m, "organization", "name"),
				TenantRole: o.tenantRole(str(m, "role"))})
		}
	}
	for i := range out {
		o.single(&out[i])
	}
	return out, o.appRoles(out)
}

// fromKeycloak converts a realm export (realm-export.json, its users) or a users export (*-users-*.json). Groups
// under --group-prefix become tenants (a group /orgs/acme makes tenant acme); a group /orgs/acme/admins makes its
// members admins of it.
func fromKeycloak(raw []byte, o importOptions) ([]ImportUser, error) {
	recs, err := readRecords(raw, "users")
	if err != nil {
		return nil, err
	}
	out := make([]ImportUser, 0, len(recs))
	for _, r := range recs {
		if str(r, "serviceAccountClientId") != "" {
			continue // service accounts become agents, not people
		}
		enabled := true
		if v, ok := r["enabled"].(bool); ok {
			enabled = v
		}
		email := str(r, "email")
		if email == "" && strings.Contains(str(r, "username"), "@") {
			email = str(r, "username")
		}
		u := ImportUser{Email: email, EmailVerified: boolean(r, "emailVerified"), FirstName: str(r, "firstName"),
			LastName: str(r, "lastName"), Disabled: !enabled, Source: "keycloak", ExternalID: str(r, "id")}
		if o.GroupPrefix != "" {
			roles := map[string]string{}
			var order []string
			groups, _ := r["groups"].([]any)
			for _, g := range groups {
				path, _ := g.(string)
				rest, ok := strings.CutPrefix(path, strings.TrimRight(o.GroupPrefix, "/")+"/")
				if !ok || rest == "" {
					continue
				}
				slug, sub, _ := strings.Cut(rest, "/")
				if _, seen := roles[slug]; !seen {
					order = append(order, slug)
					roles[slug] = "member"
				}
				if sub != "" {
					if role := o.tenantRole(strings.TrimSuffix(sub, "s")); role != "member" {
						roles[slug] = role
					}
				}
			}
			for _, slug := range order {
				u.Tenants = append(u.Tenants, ImportTenant{Slug: slug, TenantRole: roles[slug]})
			}
		}
		o.single(&u)
		out = append(out, u)
	}
	return out, o.appRoles(out)
}

// batches orders users so each tenant's owners come first, then splits into requests of at most size. The owners of
// a tenant go in one request, even if that makes it larger than size (never larger than maxBatch): once a tenant
// has an owner, a later request cannot give it another.
func batches(users []ImportUser, size int) [][]ImportUser {
	// group owners that share a tenant, directly or through other owners (union-find over users)
	parent := make([]int, len(users))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	ownerOf := map[string]int{} // slug → an owner of it
	owner := make([]bool, len(users))
	for i, u := range users {
		for _, t := range u.Tenants {
			if t.TenantRole != "owner" {
				continue
			}
			owner[i] = true
			if j, ok := ownerOf[t.Slug]; ok {
				parent[find(i)] = find(j)
			} else {
				ownerOf[t.Slug] = i
			}
		}
	}
	groups := map[int][]ImportUser{}
	var order []int
	var rest []ImportUser
	for i, u := range users {
		if !owner[i] {
			rest = append(rest, u)
			continue
		}
		root := find(i)
		if groups[root] == nil {
			order = append(order, root)
		}
		groups[root] = append(groups[root], u)
	}
	var out [][]ImportUser
	var cur []ImportUser
	add := func(group []ImportUser) {
		if len(cur) > 0 && len(cur)+len(group) > size {
			out, cur = append(out, cur), nil
		}
		for len(group) > maxBatch { // too many linked owners for one request: maturad reports those it refuses
			out, group = append(out, group[:maxBatch]), group[maxBatch:]
		}
		cur = append(cur, group...)
	}
	for _, root := range order {
		add(groups[root])
	}
	for _, u := range rest {
		add([]ImportUser{u})
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// maxBatch is the most people POST /admin/v1/users:import takes in one request.
const maxBatch = 1000

func importCmd(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("matura import", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprint(stderr, `usage: matura import <auth0|clerk|keycloak> --users FILE [flags]

Moves people, their organisations and roles into Matura (POST /admin/v1/users:import, each batch a job that maturad
runs and this command follows; a maturad without jobs answers each batch at once). Passwords are not moved:
people set a new one (--send-password-email mails them the link). An organisation that already has an owner gets
no further owner from an import. Run with --dry-run first.

Sign in first with "matura login": imports need your own sign-in, which is renewed while the import runs; an operator
token (mop_...) is refused. Without it, set MATURA_TOKEN_COMMAND to a command that prints a fresh access token: it is
run at the start, again before the token expires and when maturad answers 401. --state FILE records the batches that
were sent, so that running the same command again goes on after them.

exit status: 0 everyone imported, 1 some could not be, 2 the run failed (bad flags or file, maturad unreachable or
refusing), 3 signed out (sign in and run again)

`)
		flags.PrintDefaults()
	}
	source := ""
	if len(args) > 0 {
		source = args[0]
	}
	base := urlFlag(flags)
	usersFile := flags.String("users", "", "the export file")
	membersFile := flags.String("memberships", "", "clerk: organization memberships (GET /v1/organization_memberships)")
	tenant := flags.String("tenant", "", "put everyone without an organisation in the export into this tenant (slug)")
	tenantName := flags.String("tenant-name", "", "the name of --tenant when it is created")
	role := flags.String("role", "member", "tenant role for people put in --tenant")
	owners := flags.String("owners", "", "comma-separated emails made owners of --tenant (one is needed to create it)")
	roleMap := setFlags{}
	flags.Var(roleMap, "map-role", "map a source role to a tenant role, source=target (repeatable), e.g. org:lead=admin")
	appRole := flags.String("app-role", "", "app:role given to everyone in every tenant they join, e.g. devflow:viewer")
	groupPrefix := flags.String("group-prefix", "", "keycloak: groups under this path become tenants, e.g. /orgs")
	sendEmail := flags.Bool("send-password-email", false, "email new accounts a link to set their password")
	dryRun := flags.Bool("dry-run", false, "print what would be imported (JSON) and send nothing")
	size := flags.Int("batch", 500, "people per request (at most 1000; an organisation's owners are not split)")
	timeout := flags.Duration("timeout", 30*time.Minute, "how long to wait for each batch's result")
	stateFile := flags.String("state", "", "record the batches sent in this file, and skip them when run again")
	if source == "" || strings.HasPrefix(source, "-") || source == "help" {
		flags.Usage()
		if wantsHelp(args) {
			return 0
		}
		return 2
	}
	if err := flags.Parse(args[1:]); err != nil {
		return parseStatus(err)
	}
	if *usersFile == "" {
		fmt.Fprintln(stderr, "matura import: --users is required")
		return 2
	}
	raw, err := os.ReadFile(*usersFile)
	if err != nil {
		fmt.Fprintln(stderr, "matura import:", err)
		return 2
	}
	o := importOptions{Tenant: *tenant, TenantName: *tenantName, Role: *role, Owners: map[string]bool{}, RoleMap: map[string]string{},
		AppRole: *appRole, GroupPrefix: *groupPrefix,
		Warn: func(what string) { fmt.Fprintln(stderr, "matura import: warning:", what) }}
	for _, e := range strings.Split(*owners, ",") {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			o.Owners[e] = true
		}
	}
	for k, v := range roleMap {
		o.RoleMap[strings.ToLower(k)] = v
	}
	var users []ImportUser
	switch source {
	case "auth0":
		users, err = fromAuth0(raw, o)
	case "clerk":
		var members []byte
		if *membersFile != "" {
			if members, err = os.ReadFile(*membersFile); err != nil {
				break
			}
		}
		if err == nil {
			users, err = fromClerk(raw, members, o)
		}
	case "keycloak":
		users, err = fromKeycloak(raw, o)
	default:
		fmt.Fprintf(stderr, "matura import: unknown source %q (auth0, clerk or keycloak)\n", source)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "matura import:", err)
		return 2
	}
	if *dryRun {
		writeIndented(stdout, map[string]any{"users": users, "send_password_email": *sendEmail})
		return 0
	}
	if *size <= 0 || *size > maxBatch {
		*size = 500
	}
	tokens := tokenSource{command: os.Getenv("MATURA_TOKEN_COMMAND"), stderr: stderr}
	api := &apiClient{base: strings.TrimRight(*base, "/")}
	if tokens.command == "" { // else the command's token is used, whatever else is set
		if api, err = newAPIClient(*base); err != nil {
			fmt.Fprintln(stderr, "matura import:", err)
			return 2
		}
	}
	run := importRun{base: *base, api: api, sendEmail: *sendEmail, timeout: *timeout, stateFile: *stateFile, args: args,
		stdout: stdout, stderr: stderr, tokens: tokens}
	return run.send(users, batches(users, *size))
}

// exitSignedOut is the exit status of a run that stopped for want of a token maturad takes.
const exitSignedOut = 3

// importRun sends the batches of one import.
type importRun struct {
	base      string
	api       *apiClient
	sendEmail bool
	timeout   time.Duration // of each request
	stateFile string
	args      []string // what followed "matura import", to say how to resume
	tokens    tokenSource
	stdout    io.Writer
	stderr    io.Writer
}

func (r *importRun) send(users []ImportUser, all [][]ImportUser) int {
	state := importState{Format: stateFormat}
	if r.stateFile != "" {
		var err error
		if state, err = readState(r.stateFile); err == nil {
			err = state.matches(r.base, r.sendEmail, all)
		}
		// written before anything is sent: a file that cannot be written is better found now
		if err == nil {
			err = state.write(r.stateFile)
		}
		if err != nil {
			fmt.Fprintf(r.stderr, "matura import: --state %s: %v\n", r.stateFile, err)
			return 2
		}
		if state.Completed > 0 {
			fmt.Fprintf(r.stdout, "resuming: %d of %d batches were sent before (%s)\n", state.Completed, len(all),
				r.stateFile)
		}
	}
	if state.Completed < len(all) && r.tokens.command != "" {
		if err := r.tokens.refresh(r.timeout); err != nil {
			return r.stop(exitSignedOut, err, state.Completed, len(all))
		}
	}
	for i := state.Completed; i < len(all); i++ {
		res, err := r.sendBatch(all[i])
		if err != nil {
			code := 2
			var signedOut signedOutError
			if errors.As(err, &signedOut) {
				code = exitSignedOut
			}
			return r.stop(code, err, i, len(all))
		}
		state.Created += res.counts["created"]
		state.Existing += res.counts["existing"]
		state.Failed += res.counts["failed"]
		for _, p := range res.Results {
			if p.Status == "error" {
				state.Problems = true
				fmt.Fprintf(r.stdout, "error    %s: %s\n", p.Email, p.Error)
			}
			for _, issue := range p.Issues {
				state.Problems = true
				fmt.Fprintf(r.stdout, "issue    %s: %s\n", p.Email, issue)
			}
		}
		state.Completed = i + 1
		if r.stateFile != "" {
			state.URL, state.Fingerprint = r.base, fingerprint(r.base, r.sendEmail, all[:state.Completed])
			if err := state.write(r.stateFile); err != nil {
				fmt.Fprintf(r.stderr, "matura import: batch %d of %d was sent, but --state %s could not be written: %v\n",
					i+1, len(all), r.stateFile, err)
				return 2
			}
		}
	}
	fmt.Fprintf(r.stdout, "imported %d people: %d created, %d already there, %d failed\n", len(users), state.Created,
		state.Existing, state.Failed)
	if state.Problems {
		if r.stateFile != "" {
			fmt.Fprintf(r.stdout, "the batches with problems count as sent in %s: to send everyone again, run without it\n",
				r.stateFile)
		}
		return 1
	}
	return 0
}

// stop reports why a run ended early, with sent of total batches done, and how to go on.
func (r *importRun) stop(code int, err error, sent, total int) int {
	fmt.Fprintln(r.stderr, "matura import:", err)
	what := "stopped"
	if code == exitSignedOut {
		what = "signed out"
	}
	fmt.Fprintf(r.stderr, "matura import: %s after %d of %d batches\n", what, sent, total)
	if code == exitSignedOut && r.tokens.command == "" {
		fmt.Fprintln(r.stderr, "Run `matura login`, or set MATURA_TOKEN_COMMAND to a command that prints a fresh token.")
	}
	command := "matura import"
	for _, a := range r.args {
		command += " " + shellQuote(a)
	}
	if r.stateFile != "" {
		fmt.Fprintf(r.stderr, "To resume:\n  %s\n", command)
	} else {
		fmt.Fprintf(r.stderr, "Nothing records what was sent, so a new run starts with the first person (that is safe). "+
			"To be able to resume:\n  %s --state matura-import.state\n", command)
	}
	return code
}

// sendBatch sends one batch as an import job and waits for its result (maturad that does not run jobs answers at once).
// Each request is made with a token renewed when it is about to expire, and once more with a new one when maturad
// answers 401. --timeout bounds the whole batch, its wait included.
func (r *importRun) sendBatch(users []ImportUser) (importResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()
	var res importResponse
	var job string
	err := r.authorized(func() (err error) {
		res, job, err = sendImport(ctx, r.api, users, r.sendEmail)
		return err
	})
	for err == nil && job != "" {
		var done bool
		err = r.authorized(func() (err error) {
			res, done, err = pollImport(ctx, r.api, job)
			return err
		})
		if err != nil || done {
			break
		}
		select {
		case <-ctx.Done():
			err = fmt.Errorf("maturad's import job %s did not end within --timeout %s; it goes on, and a new run "+
				"finds what it made", job, r.timeout)
		case <-time.After(jobPoll):
		}
	}
	return res, err
}

// jobPoll is how often matura import asks how its job is doing.
var jobPoll = 2 * time.Second

// authorized makes a request with call, first renewing a token about to expire, and once more with a new one when
// maturad answers 401.
func (r *importRun) authorized(call func() error) error {
	if r.tokens.command != "" && expiresSoon(r.tokens.token, time.Now()) {
		if err := r.tokens.refresh(r.timeout); err != nil {
			// the token may still do: a 401 says when it does not
			fmt.Fprintln(r.stderr, "matura import:", err)
		}
	}
	if r.tokens.command != "" {
		r.api.creds.token = r.tokens.token
	}
	err := call()
	var signedOut signedOutError
	if r.tokens.command != "" && errors.As(err, &signedOut) {
		if err := r.tokens.refresh(r.timeout); err != nil {
			return signedOutError{err.Error()}
		}
		r.api.creds.token = r.tokens.token
		err = call()
	}
	return err
}

func shellQuote(s string) string {
	plain := func(c rune) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_./:=,@", c)
	}
	if s != "" && strings.IndexFunc(s, func(c rune) bool { return !plain(c) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ---- the token ----

// tokenSource is MATURA_TOKEN_COMMAND, when it is set, and the token it printed last.
type tokenSource struct {
	command string
	token   string
	stderr  io.Writer
}

// refresh runs the command for a new token. The command may ask for something (a one-time code) on the terminal. What
// it prints is never repeated in an error.
func (t *tokenSource) refresh(timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	shell, flag := "sh", "-c"
	if runtime.GOOS == "windows" {
		shell, flag = "cmd", "/C"
	}
	cmd := exec.CommandContext(ctx, shell, flag, t.command)
	var out bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, &out, t.stderr
	cmd.WaitDelay = 5 * time.Second // for what the shell started and left holding the output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("MATURA_TOKEN_COMMAND failed: %w", err)
	}
	token := strings.TrimSpace(out.String())
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return errors.New("MATURA_TOKEN_COMMAND must print the token and nothing else")
	}
	t.token = token
	return nil
}

// expiryMargin is how long before its exp a token is replaced.
const expiryMargin = time.Minute

// expiresSoon reads a JWT's exp, without verifying anything: maturad does that. A token it cannot read is not
// replaced before maturad refuses it.
func expiresSoon(token string, now time.Time) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims struct {
		Exp float64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp == 0 {
		return false
	}
	return time.Unix(int64(claims.Exp), 0).Sub(now) < expiryMargin
}

// ---- the state file ----

// stateFormat marks a state file, so that no other file is taken for one and overwritten.
const stateFormat = 1

// importState is what --state keeps: how far an import got. It names nobody.
type importState struct {
	Format      int    `json:"matura_import_state"`
	URL         string `json:"url,omitempty"`
	Completed   int    `json:"completed_batches"`
	Fingerprint string `json:"fingerprint,omitempty"` // of those batches
	Created     int    `json:"created"`
	Existing    int    `json:"existing"`
	Failed      int    `json:"failed"`
	Problems    bool   `json:"problems"`
}

// readState reads a state file; one that does not exist (or is empty) starts at the beginning.
func readState(path string) (importState, error) {
	fresh := importState{Format: stateFormat}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(raw) == 0 {
		return fresh, nil
	}
	if err != nil {
		return fresh, err
	}
	var s importState
	if json.Unmarshal(raw, &s) != nil || s.Format != stateFormat || s.Completed < 0 {
		return fresh, errors.New("this is not a state file of matura import; it is left as it is")
	}
	return s, nil
}

// matches refuses to skip batches that are not the ones that were sent: another file, other flags that change who is
// in them, or another installation.
func (s importState) matches(base string, sendEmail bool, all [][]ImportUser) error {
	if s.Completed == 0 || s.Completed <= len(all) && s.Fingerprint == fingerprint(base, sendEmail, all[:s.Completed]) {
		return nil
	}
	return fmt.Errorf("its %d batches sent to %s are not the first ones of this run: the export file, --url, --batch, "+
		"--send-password-email or a flag that shapes the people differs. Run it as before, or delete the file to send "+
		"everyone again", s.Completed, s.URL)
}

func fingerprint(base string, sendEmail bool, sent [][]ImportUser) string {
	h := sha256.New()
	_ = json.NewEncoder(h).Encode([]any{strings.TrimRight(base, "/"), sendEmail, sent})
	return hex.EncodeToString(h.Sum(nil))
}

// write replaces the file in one step, so that an interrupted run leaves the old state or the new.
func (s importState) write(path string) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(path, append(raw, '\n'))
}

// signedOutError is maturad's 401, or no token to send.
type signedOutError struct{ msg string }

func (e signedOutError) Error() string { return e.msg }

type importResponse struct {
	Results []struct {
		Email  string   `json:"email"`
		Status string   `json:"status"`
		Error  string   `json:"error"`
		Issues []string `json:"issues"`
	} `json:"results"`
	counts map[string]int
}

// sendImport posts a batch asking for a job (Prefer: respond-async): it returns the job's id, or, from a maturad that
// answered at once (one from before jobs), the result.
func sendImport(ctx context.Context, api *apiClient, users []ImportUser, sendEmail bool) (importResponse, string, error) {
	body, _ := json.Marshal(map[string]any{"users": users, "send_password_email": sendEmail})
	status, raw, err := importCall(ctx, api, http.MethodPost, "/admin/v1/users:import", body)
	if err != nil {
		return importResponse{}, "", err
	}
	if status == http.StatusAccepted {
		var j struct{ ID string }
		if err := json.Unmarshal(raw, &j); err != nil || j.ID == "" {
			return importResponse{}, "", fmt.Errorf("maturad answered 202 without a job")
		}
		return importResponse{}, j.ID, nil
	}
	out, err := readImportResponse(raw)
	return out, "", err
}

// pollImport asks how an import job is doing: done, with its result, once it succeeded; an error once it failed.
func pollImport(ctx context.Context, api *apiClient, job string) (importResponse, bool, error) {
	_, raw, err := importCall(ctx, api, http.MethodGet, "/admin/v1/jobs/"+url.PathEscape(job), nil)
	if err != nil {
		return importResponse{}, false, err
	}
	var j struct {
		State  string          `json:"state"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.Unmarshal(raw, &j); err != nil {
		return importResponse{}, false, err
	}
	switch j.State {
	case "succeeded":
		out, err := readImportResponse(j.Result)
		return out, true, err
	case "failed":
		return importResponse{}, true, fmt.Errorf("maturad's import job %s failed: %s", job, j.Error)
	}
	return importResponse{}, false, nil
}

// importCall makes one request to maturad and returns a success's status and body; an error status is an error (401 a
// signedOutError).
func importCall(ctx context.Context, api *apiClient, method, path string, body []byte) (int, []byte, error) {
	var header []string
	if body != nil {
		header = []string{"Prefer", "respond-async"}
	}
	status, raw, err := api.do(ctx, method, path, body, header...)
	var e *apiError
	if errors.As(err, &e) {
		if e.Type == "operator-token-scope" {
			e.Hint = "imports need your own access token (matura login); an operator token (mop_...) is refused"
		}
		if e.Status == http.StatusUnauthorized {
			return status, nil, signedOutError{e.Error()}
		}
	}
	return status, raw, err
}

func readImportResponse(raw []byte) (importResponse, error) {
	var out importResponse
	var counts map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, err
	}
	_ = json.Unmarshal(raw, &counts)
	out.counts = map[string]int{}
	for _, k := range []string{"created", "existing", "failed"} {
		if f, ok := counts[k].(float64); ok {
			out.counts[k] = int(f)
		}
	}
	return out, nil
}
