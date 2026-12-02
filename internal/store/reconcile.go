// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/secrets"
)

// What `maturad reconcile` compares with Keycloak and the data servers, and the repairs it may make
// (internal/reconcile, docs/guide/backup.md, "Reconcile after a restore"). All of it is the installation's work, in
// operator scope.

// ReconcileUser is a user as Matura records it.
type ReconcileUser struct {
	ID     uuid.UUID
	Kind   string // human, service or agent
	Status string // active, deactivated or deleted (erased)
	// DeletionPending: the sign-in account is queued to be deleted in the identity provider.
	DeletionPending bool
}

// ReconcileClient is a Keycloak client that Matura records: an agent's, an app's or an organisation's portal's.
type ReconcileClient struct {
	ID           uuid.UUID // the agent's, the app's or the tenant's id
	TenantID     uuid.UUID // zero for an app
	Name         string    // the app's slug
	ClientID     string
	ClientUUID   string
	Status       string // the agent's status; the tenant's for a portal
	TenantStatus string
}

// ReconcileUsers lists every user.
func (s *Store) ReconcileUsers(ctx context.Context) ([]ReconcileUser, error) {
	var out []ReconcileUser
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT u.id, u.kind, u.status, d.user_id IS NOT NULL FROM app_user u
			LEFT JOIN directory_deletion d ON d.user_id = u.id ORDER BY u.id`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReconcileUser, error) {
			var u ReconcileUser
			return u, r.Scan(&u.ID, &u.Kind, &u.Status, &u.DeletionPending)
		})
		return err
	})
	return out, err
}

func (s *Store) reconcileClients(ctx context.Context, sql string) ([]ReconcileClient, error) {
	var out []ReconcileClient
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReconcileClient, error) {
			var c ReconcileClient
			return c, r.Scan(&c.ID, &c.TenantID, &c.Name, &c.ClientID, &c.ClientUUID, &c.Status, &c.TenantStatus)
		})
		return err
	})
	return out, err
}

// ReconcileAgents lists every agent and service account, the deleted ones too.
func (s *Store) ReconcileAgents(ctx context.Context) ([]ReconcileClient, error) {
	return s.reconcileClients(ctx, `SELECT a.id, a.tenant_id, '', a.client_id, a.client_uuid, a.status, t.status
		FROM agent a JOIN tenant t ON t.id = a.tenant_id ORDER BY a.tenant_id, a.id`)
}

// ReconcileAppClients lists the clients Matura made for apps.
func (s *Store) ReconcileAppClients(ctx context.Context) ([]ReconcileClient, error) {
	return s.reconcileClients(ctx, `SELECT c.app_id, '00000000-0000-0000-0000-000000000000'::uuid, a.slug, c.client_id,
			c.client_uuid, a.status, ''
		FROM app_client c JOIN app a ON a.id = c.app_id ORDER BY a.slug`)
}

// ReconcilePortalClients lists the clients Matura made for organisations' own portals.
func (s *Store) ReconcilePortalClients(ctx context.Context) ([]ReconcileClient, error) {
	return s.reconcileClients(ctx, `SELECT p.tenant_id, p.tenant_id, '', p.client_id, p.client_uuid, p.mode,
			t.status
		FROM tenant_portal p JOIN tenant t ON t.id = p.tenant_id WHERE p.client_id IS NOT NULL ORDER BY p.tenant_id`)
}

// RecordedClient is which table a client is recorded in.
type RecordedClient string

const (
	AgentClientRecord  RecordedClient = "agent"
	AppClientRecord    RecordedClient = "app_client"
	PortalClientRecord RecordedClient = "tenant_portal"
)

// SetClientUUID records Keycloak's internal id of a client Matura knows by its client id, which a restore of Keycloak
// to another point may have changed.
func (s *Store) SetClientUUID(ctx context.Context, kind RecordedClient, c ReconcileClient, uuidNow string) error {
	var sql string
	switch kind {
	case AgentClientRecord:
		sql = `UPDATE agent SET client_uuid = $2, updated_at = now() WHERE id = $1 AND client_uuid = $3`
	case AppClientRecord:
		sql = `UPDATE app_client SET client_uuid = $2, updated_at = now() WHERE app_id = $1 AND client_uuid = $3`
	case PortalClientRecord:
		sql = `UPDATE tenant_portal SET client_uuid = $2, updated_at = now() WHERE tenant_id = $1 AND client_uuid = $3`
	default:
		return invalid("unknown client record %q", kind)
	}
	return s.tx(ctx, Scope{TenantID: c.TenantID, Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql, c.ID, uuidNow, c.ClientUUID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return conflictf("the record changed meanwhile")
		}
		return audit(ctx, tx, c.TenantID, "reconcile.client_recorded", "clients/"+c.ClientID,
			map[string]any{"client_uuid": uuidNow, "previous": c.ClientUUID})
	})
}

// RecordReconcileRepair notes in an audit chain (the installation's for a zero tenant) a repair made outside the
// database.
func (s *Store) RecordReconcileRepair(ctx context.Context, tenantID uuid.UUID, action, target string) error {
	return s.tx(ctx, Scope{TenantID: tenantID, Operator: true}, func(tx pgx.Tx) error {
		if tenantID != uuid.Nil { // a client may name a tenant the database does not have
			var known bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant WHERE id = $1)`, tenantID).Scan(&known); err != nil {
				return err
			}
			if !known {
				tenantID = uuid.Nil
			}
		}
		return audit(ctx, tx, tenantID, "reconcile."+strings.TrimPrefix(action, "reconcile."), target, nil)
	})
}

// LoginCheck is a login a data server should accept: a platform-managed binding's, of one of its two roles.
type LoginCheck struct {
	// Job is the password change that gives the role a new password.
	Job     PasswordJob
	Binding uuid.UUID
	Tenant  uuid.UUID
	Server  string // the registered server's name
	Host    string
	Port    int
	SSLMode string
	// Database is empty for a Valkey login.
	Database        string
	Role            string
	Owner           bool // shared mode's role that owns the tables
	sealed, pending []byte
}

// Passwords opens the password Matura records for the login and, where a change is under way, the one it is getting.
func (s *Store) Passwords(km secrets.KeyManager, c LoginCheck) (current, pending string, err error) {
	purpose := "runtime"
	if c.Owner {
		purpose = "owner"
	}
	open := func(b []byte) (string, error) {
		if b == nil {
			return "", nil
		}
		p, err := km.Open(b, placementAAD(c.Binding, purpose))
		return string(p), err
	}
	if current, err = open(c.sealed); err != nil {
		return "", "", err
	}
	pending, err = open(c.pending)
	return current, pending, err
}

// LoginChecks lists the logins that should work now: those of platform-managed bindings that are provisioned, whose
// tenant is not suspended or being deleted. Shared mode's bindings hold copies of one login, so a role on a server
// comes once for each of them, in order.
func (s *Store) LoginChecks(ctx context.Context) ([]LoginCheck, error) {
	var out []LoginCheck
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT p.id, p.tenant_id, p.app_id, p.service, p.kind, p.mode, p.instance_id, i.name,
				i.host, i.port, i.sslmode, coalesce(p.database_name, ''), p.role_name, p.role_secret, p.pending_role_secret,
				p.owner_role_name, p.owner_role_secret, p.pending_owner_secret
			FROM binding p JOIN tenant t ON t.id = p.tenant_id JOIN service_instance i ON i.id = p.instance_id
			WHERE p.manager = 'platform' AND p.state IN ('provisioned', 'migrating', 'ready') AND p.role_name IS NOT NULL
				AND p.role_secret IS NOT NULL AND NOT p.login_disabled AND NOT p.access_pending AND NOT `+loginDisabled+`
				AND t.status NOT IN ('deleting', 'deleted')
			ORDER BY p.instance_id, p.role_name, p.id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c LoginCheck
			var mode string
			var owner *string
			var ownerSecret, ownerPending []byte
			if err := rows.Scan(&c.Binding, &c.Tenant, &c.Job.AppID, &c.Job.Service, &c.Job.Kind, &mode,
				&c.Job.DBServerID, &c.Server, &c.Host, &c.Port, &c.SSLMode, &c.Database, &c.Role, &c.sealed, &c.pending,
				&owner, &ownerSecret, &ownerPending); err != nil {
				return err
			}
			if mode == "shared" {
				c.Job.Shared = true
			} else {
				c.Job.PlacementID = c.Binding
			}
			out = append(out, c)
			if owner != nil && *owner != c.Role && ownerSecret != nil {
				c.Role, c.Owner, c.sealed, c.pending = *owner, true, ownerSecret, ownerPending
				out = append(out, c)
			}
		}
		return rows.Err()
	})
	return out, err
}

// RequestPasswordChange has the provisioner give a job's roles new passwords at once, whatever the rotation period:
// the passwords are stored as pending, as a scheduled change stores them, and a change already pending is kept and
// tried again now.
func (s *Store) RequestPasswordChange(ctx context.Context, km secrets.KeyManager, j PasswordJob, runtime,
	owner string) error {
	if err := s.PreparePasswords(ctx, km, j, runtime, owner); err != nil {
		return err
	}
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE binding p SET rotation_attempts = 0, rotation_attempt_at = now() WHERE `+members,
			j.PlacementID, j.AppID, j.DBServerID, j.Service); err != nil {
			return err
		}
		return audit(ctx, tx, uuid.Nil, "reconcile.password_change_requested",
			"instances/"+j.DBServerID.String()+"/apps/"+j.AppID.String()+"/"+j.Service,
			map[string]any{"shared": j.Shared, "binding": j.PlacementID})
	})
}
