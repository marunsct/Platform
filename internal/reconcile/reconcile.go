// SPDX-License-Identifier: Apache-2.0

// Package reconcile compares what Matura's database records with what Keycloak and the registered data servers hold,
// which part after a restore of dumps taken at different moments (`maturad reconcile`, docs/guide/backup.md). It
// changes nothing unless asked to, and then only what cannot lose anything: it records an id, takes access away from
// what Matura no longer records, queues the deletion of an erased person's account, asks for a new password and has
// the permissions written to OpenFGA again.
package reconcile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

// The kinds of finding.
const (
	UserWithoutAccount     = "user_without_account"     // a person whom Matura records and Keycloak does not
	ErasedUserWithAccount  = "erased_user_with_account" // an erased person whose sign-in account is back
	ImportedWithoutUser    = "imported_account_without_user"
	ClientMissing          = "client_missing"           // recorded, not in Keycloak
	ClientIDChanged        = "client_id_changed"        // Keycloak's internal id differs from the record
	ClientNotOurs          = "client_not_marked"        // a client with the recorded id that is not marked as this one's
	ClientUnrecorded       = "client_unrecorded"        // marked as Matura's, and not recorded
	ClientStillEnabled     = "client_still_enabled"     // of a deactivated or deleted agent
	ClientDisabled         = "client_disabled"          // of an active agent
	PasswordRefused        = "password_refused"         // the data server does not accept the recorded password
	PermissionsNotResynced = "permissions_not_resynced" // OpenFGA may hold what the restored database does not
)

// Finding is one difference.
type Finding struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Detail  string `json:"detail"`
	// Repair says what --repair does about it; empty: nothing, a person decides.
	Repair   string `json:"repair,omitempty"`
	Repaired bool   `json:"repaired,omitempty"`
	Error    string `json:"error,omitempty"` // why the repair failed
}

// Report is what a run compared and found.
type Report struct {
	Checked  map[string]int `json:"checked"`
	Findings []Finding      `json:"findings"`
	// Unchecked is what could not be compared, and why.
	Unchecked []string `json:"unchecked"`
	// FullSyncRequested: maturad writes every permission to OpenFGA again when it next runs.
	FullSyncRequested bool `json:"openfga_full_sync_requested"`
}

// Clean says whether everything was compared and nothing is left to do.
func (r Report) Clean() bool {
	return len(r.Unchecked) == 0 && !slices.ContainsFunc(r.Findings, func(f Finding) bool { return !f.Repaired })
}

// Options say what a run may do.
type Options struct {
	Repair bool
	// AfterRestore says that the databases were restored and no maturad is serving: it also reports, and with Repair
	// disables, agents' and portals' clients that Matura does not record, which on a serving installation may be ones
	// being made at that moment.
	AfterRestore bool
}

// Reconciler compares the installation's parts.
type Reconciler struct {
	Store    *store.Store
	Keys     secrets.KeyManager
	Keycloak *keycloak.Client // nil: accounts and clients are not compared
	// CheckLogin logs in to a data server; nil: placement.CheckLogin.
	CheckLogin func(context.Context, store.LoginCheck, string) error
	// PageSize is how many accounts or clients one call to Keycloak asks for; zero: 500.
	PageSize int
}

type run struct {
	*Reconciler
	opt    Options
	report Report
}

// Run compares and, as opt says, repairs. An error is a run that could not be made; what one part could not tell is
// in Report.Unchecked.
func (r *Reconciler) Run(ctx context.Context, opt Options) (Report, error) {
	x := &run{Reconciler: r, opt: opt, report: Report{Checked: map[string]int{}, Findings: []Finding{},
		Unchecked: []string{}}}
	if r.Keycloak == nil {
		x.unchecked("accounts and clients: Keycloak is not configured (MATURA_KEYCLOAK_CLIENT_SECRET)")
	} else {
		for _, part := range []struct {
			name string
			do   func(context.Context) error
		}{{"accounts", x.accounts}, {"clients", x.clients}} {
			if err := part.do(ctx); err != nil {
				if ctx.Err() != nil {
					return x.report, ctx.Err()
				}
				x.unchecked("%s: %v", part.name, err)
			}
		}
	}
	if err := x.passwords(ctx); err != nil {
		return x.report, fmt.Errorf("data servers' passwords: %w", err)
	}
	if err := x.permissions(ctx); err != nil {
		return x.report, fmt.Errorf("permissions: %w", err)
	}
	return x.report, nil
}

func (x *run) unchecked(format string, a ...any) {
	x.report.Unchecked = append(x.report.Unchecked, fmt.Sprintf(format, a...))
}

// found records a difference and, when the run repairs and repair is not nil, repairs it.
func (x *run) found(f Finding, repair func() error) {
	if repair == nil {
		f.Repair = ""
	} else if x.opt.Repair {
		if err := repair(); err != nil {
			f.Error = err.Error()
		} else {
			f.Repaired = true
		}
	}
	x.report.Findings = append(x.report.Findings, f)
}

func (x *run) pageSize() int {
	if x.PageSize > 0 {
		return x.PageSize
	}
	return 500
}

// all reads a list of Keycloak's page by page.
func all[T any](size int, id func(T) string, read func(first, max int) ([]T, error)) ([]T, error) {
	var out []T
	seen := map[string]bool{}
	for first := 0; ; {
		list, err := read(first, size)
		if err != nil {
			return nil, err
		}
		added := 0
		for _, v := range list {
			if !seen[id(v)] {
				seen[id(v)] = true
				out = append(out, v)
				added++
			}
		}
		if added == 0 {
			return out, nil
		}
		first += len(list)
	}
}

// accounts compares people with Keycloak's accounts. Keycloak is read first: whoever is added while this runs is then
// in the database's answer, and asked for by id before being called missing.
func (x *run) accounts(ctx context.Context) error {
	list, err := all(x.pageSize(), func(a keycloak.Account) string { return a.ID },
		func(first, max int) ([]keycloak.Account, error) { return x.Keycloak.ListAccounts(ctx, first, max) })
	if err != nil {
		return err
	}
	users, err := x.Store.ReconcileUsers(ctx)
	if err != nil {
		return err
	}
	accounts := map[string]keycloak.Account{}
	for _, a := range list {
		accounts[a.ID] = a
	}
	known := map[string]bool{}
	for _, u := range users {
		id := u.ID.String()
		known[id] = true
		if u.Kind != "human" { // an agent's account is its client's: compared with the clients
			continue
		}
		x.report.Checked["people"]++
		_, present := accounts[id]
		if !present && u.Status != "deleted" && !u.DeletionPending {
			_, err := x.Keycloak.Account(ctx, id)
			switch {
			case errors.Is(err, keycloak.ErrNotFound):
				x.found(Finding{Kind: UserWithoutAccount, Subject: "users/" + id,
					Detail: "Matura has this " + u.Status + " person and Keycloak has no account with the id: they cannot " +
						"sign in, and their address is taken. Erase them, or restore the account"}, nil)
			case err != nil:
				return err
			}
		}
		if present && u.Status == "deleted" && !u.DeletionPending {
			x.found(Finding{Kind: ErasedUserWithAccount, Subject: "users/" + id,
				Detail: "this person was erased and their sign-in account exists",
				Repair: "queue the account's deletion"}, func() error {
				queued, err := x.Store.QueueDirectoryDeletion(ctx, u.ID)
				if err == nil && !queued {
					err = errors.New("a user holds the account again")
				}
				return err
			})
		}
	}
	for _, a := range list {
		if known[a.ID] {
			continue
		}
		if a.Attribute("matura_import_source") != "" || a.Attribute("matura_import_id") != "" {
			x.found(Finding{Kind: ImportedWithoutUser, Subject: "accounts/" + a.ID,
				Detail: "an imported account that Matura has no user for: run the import again, or delete the account " +
					"in Keycloak"}, nil)
		}
	}
	return nil
}

// The marks maturad puts on the clients it makes.
const agentTenantAttribute = "matura.tenant_id"

// clients compares agents', apps' and portals' clients. Keycloak is read first, as for accounts.
func (x *run) clients(ctx context.Context) error {
	list, err := all(x.pageSize(), func(c keycloak.ListedClient) string { return c.UUID },
		func(first, max int) ([]keycloak.ListedClient, error) { return x.Keycloak.ListClients(ctx, first, max) })
	if err != nil {
		return err
	}
	byClientID := map[string]keycloak.ListedClient{}
	for _, c := range list {
		byClientID[c.ClientID] = c
	}
	recorded := map[string]bool{}
	for _, kind := range []struct {
		record store.RecordedClient
		read   func(context.Context) ([]store.ReconcileClient, error)
		// mark is the attribute that says whose the client is
		mark, noun string
	}{
		{store.AgentClientRecord, x.Store.ReconcileAgents, agentTenantAttribute, "agents"},
		{store.AppClientRecord, x.Store.ReconcileAppClients, keycloak.AppOwnerAttribute, "apps"},
		{store.PortalClientRecord, x.Store.ReconcilePortalClients, keycloak.PortalOwnerAttribute, "portals"},
	} {
		rows, err := kind.read(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			recorded[row.ClientID] = true
			x.report.Checked[kind.noun]++
			if err := x.client(ctx, kind.record, kind.mark, row, byClientID); err != nil {
				return err
			}
		}
	}
	for _, c := range list {
		if recorded[c.ClientID] {
			continue
		}
		var tenant string
		disable := false
		switch {
		case c.Attributes[keycloak.AppOwnerAttribute] != "":
			// disabling it would end sign-ins to an app: a person decides
			x.found(Finding{Kind: ClientUnrecorded, Subject: "clients/" + c.ClientID,
				Detail: "Matura made this client for an app and does not record it: apply the app's manifest again, " +
					"or delete the client"}, nil)
			continue
		case c.Attributes[keycloak.PortalOwnerAttribute] != "":
			tenant, disable = c.Attributes[keycloak.PortalOwnerAttribute], true
		case c.Attributes["matura.kind"] != "" && c.Attributes[agentTenantAttribute] != "":
			tenant, disable = c.Attributes[agentTenantAttribute], true
		}
		if !disable || !x.opt.AfterRestore || !c.Enabled {
			continue
		}
		tid, _ := uuid.Parse(tenant)
		x.found(Finding{Kind: ClientUnrecorded, Subject: "clients/" + c.ClientID,
			Detail: "Matura made this client for the organisation " + tenant + " and does not record it, and it can " +
				"still get tokens", Repair: "disable the client"}, func() error {
			if err := x.Keycloak.DisableClient(ctx, c.UUID, c.ClientID); err != nil {
				return err
			}
			return x.Store.RecordReconcileRepair(ctx, tid, "client_disabled", "clients/"+c.ClientID)
		})
	}
	return nil
}

// client compares one recorded client with the realm's.
func (x *run) client(ctx context.Context, record store.RecordedClient, mark string, row store.ReconcileClient,
	realm map[string]keycloak.ListedClient) error {
	subject := "clients/" + row.ClientID
	agent := record == store.AgentClientRecord
	gone := agent && row.Status == "deleted" || row.TenantStatus == "deleted"
	c, ok := realm[row.ClientID]
	if !ok {
		if gone || record == store.PortalClientRecord && row.TenantStatus == "deleting" {
			return nil
		}
		found, err := x.Keycloak.FindClient(ctx, row.ClientID) // made since the list was read
		switch {
		case err == nil:
			c = keycloak.ListedClient{UUID: found.UUID, ClientID: found.ClientID, Enabled: true,
				Attributes: found.Attributes}
			if agent && row.Status != "active" {
				return nil // just made, or just changed: the next run looks
			}
		case errors.Is(err, keycloak.ErrNotFound):
			detail := map[store.RecordedClient]string{
				store.AgentClientRecord: "the agent " + row.ID.String() + " has no client: delete it and make it again",
				store.AppClientRecord:   "the app " + row.Name + " has no client: apply its manifest again",
				store.PortalClientRecord: "the portal of the organisation " + row.ID.String() +
					" has no client: its owner saves the portal settings again",
			}[record]
			x.found(Finding{Kind: ClientMissing, Subject: subject, Detail: detail}, nil)
			return nil
		default:
			return err
		}
	}
	// an agent's client is marked with its tenant, an app's with the app, a portal's with the tenant
	owner := row.ID.String()
	if agent {
		owner = row.TenantID.String()
	}
	if c.Attributes[mark] != owner {
		x.found(Finding{Kind: ClientNotOurs, Subject: subject, Detail: "the client with this id is not marked as " +
			"the one Matura made (attribute " + mark + "): look at it in Keycloak"}, nil)
		return nil
	}
	if agent && row.Status != "active" && c.Enabled {
		x.found(Finding{Kind: ClientStillEnabled, Subject: subject, Detail: "the agent " + row.ID.String() + " is " +
			row.Status + " and its client can still get tokens", Repair: "disable the client"}, func() error {
			if err := x.Keycloak.DisableClient(ctx, c.UUID, c.ClientID); err != nil {
				return err
			}
			return x.Store.RecordReconcileRepair(ctx, row.TenantID, "client_disabled", subject)
		})
	}
	if gone {
		return nil
	}
	if agent && row.Status == "active" && !c.Enabled {
		x.found(Finding{Kind: ClientDisabled, Subject: subject, Detail: "the agent " + row.ID.String() +
			" is active and its client is disabled: deactivate and activate it, if it should work"}, nil)
	}
	if c.UUID != row.ClientUUID {
		x.found(Finding{Kind: ClientIDChanged, Subject: subject,
			Detail: "Keycloak's internal id is " + c.UUID + ", Matura records " + row.ClientUUID,
			Repair: "record Keycloak's id"}, func() error { return x.Store.SetClientUUID(ctx, record, row, c.UUID) })
	}
	return nil
}

// passwords tries the login of every platform-managed binding.
func (x *run) passwords(ctx context.Context) error {
	checks, err := x.Store.LoginChecks(ctx)
	if err != nil {
		return err
	}
	try := x.CheckLogin
	if try == nil {
		try = placement.CheckLogin
	}
	type login struct {
		server uuid.UUID
		role   string
	}
	done := map[login]bool{}
	failed := map[login]error{}
	unreachable := map[uuid.UUID]bool{} // not asked again
	asked := map[store.PasswordJob]bool{}
	for _, c := range checks {
		key := login{c.Job.DBServerID, c.Role}
		if done[key] || unreachable[key.server] {
			continue
		}
		current, pending, err := x.Store.Passwords(x.Keys, c)
		if err != nil {
			failed[key] = err // another binding may hold a copy that opens
			continue
		}
		done[key] = true
		x.report.Checked["logins"]++
		err = try(ctx, c, current)
		if errors.Is(err, placement.ErrPasswordRefused) && pending != "" {
			// a change under way: the server may have the next one already
			err = try(ctx, c, pending)
		}
		switch {
		case err == nil:
		case errors.Is(err, placement.ErrPasswordRefused):
			job := c.Job
			subject := fmt.Sprintf("instances/%s/roles/%s", c.Server, c.Role)
			x.found(Finding{Kind: PasswordRefused, Subject: subject,
				Detail: "the server does not accept the password Matura records, so the app cannot connect",
				Repair: "have the provisioner set a new password (it needs maturad serving)"}, func() error {
				if asked[job] {
					return nil
				}
				asked[job] = true
				return x.Store.RequestPasswordChange(ctx, x.Keys, job, placement.NewPassword(), placement.NewPassword())
			})
		case ctx.Err() != nil:
			return ctx.Err()
		default:
			var network interface{ Timeout() bool }
			if errors.As(err, &network) {
				unreachable[key.server] = true
			}
			x.unchecked("login %s on %s: %v", c.Role, c.Server, shorten(err.Error()))
		}
	}
	for key, err := range failed {
		if !done[key] && !unreachable[key.server] {
			x.unchecked("login %s on the instance %s: its password cannot be opened: %v", key.role, key.server, err)
		}
	}
	return nil
}

func shorten(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

// permissions has OpenFGA written again from the restored records: the mirror may hold grants the database no longer
// has, which the sync never looks for on its own.
func (x *run) permissions(ctx context.Context) error {
	st, err := x.Store.FGAState(ctx)
	if err != nil {
		return err
	}
	if st.Cursor == nil { // never synced, or a full sync is already due
		x.report.FullSyncRequested = st.StoreID != ""
		return nil
	}
	if x.opt.Repair {
		if err := x.Store.SetFGACursor(ctx, nil); err != nil {
			return err
		}
		x.report.FullSyncRequested = true
		return nil
	}
	if x.opt.AfterRestore {
		x.found(Finding{Kind: PermissionsNotResynced, Subject: "openfga", Detail: "OpenFGA may hold permissions that " +
			"the restored database does not record, such as a grant made after its dump", Repair: "make the next sync " +
			"write everything again and remove what Matura does not hold"}, func() error { return nil })
	}
	return nil
}
