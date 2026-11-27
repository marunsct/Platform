// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// What the records say about a name on a server (technical specification §7.1). A server may be registered more than
// once, so records are matched by its address.

// Holder is an app's service whose platform-managed bindings in one mode record a name.
type Holder struct {
	AppID   uuid.UUID
	AppSlug string
	Service string
	Mode    string
	Live    bool // whether any of them has not been deleted
}

// sameAddress selects bindings p of the instances at the address of instance $1.
const sameAddress = `p.manager = 'platform' AND p.instance_id IN (SELECT o.id FROM service_instance o, service_instance i
	WHERE i.id = $1 AND o.kind = i.kind AND lower(o.host) = lower(i.host) AND o.port = i.port)`

func (s *Store) holders(ctx context.Context, where string, args ...any) ([]Holder, error) {
	var out []Holder
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT p.app_id, a.slug, p.service, p.mode, bool_or(p.state <> 'deleted')
			FROM binding p JOIN app a ON a.id = p.app_id WHERE `+sameAddress+` AND `+where+`
			GROUP BY p.app_id, a.slug, p.service, p.mode ORDER BY a.slug, p.service, p.mode`, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Holder, error) {
			var h Holder
			return h, r.Scan(&h.AppID, &h.AppSlug, &h.Service, &h.Mode, &h.Live)
		})
		return err
	})
	return out, err
}

// DatabaseHolders is who records a database of a server, leaving out the binding except (zero: none).
func (s *Store) DatabaseHolders(ctx context.Context, instance uuid.UUID, database string,
	except uuid.UUID) ([]Holder, error) {
	return s.holders(ctx, `p.database_name = $2 AND p.id <> $3`, instance, database, except)
}

// RoleHolders is who records a login of a server.
func (s *Store) RoleHolders(ctx context.Context, instance uuid.UUID, role string) ([]Holder, error) {
	return s.holders(ctx, `(p.role_name = $2 OR p.owner_role_name = $2)`, instance, role)
}

// DatabaseKept records, in the installation's log, that a deleted tenant's database was left in place because it holds
// other bindings' storage; only what the tenant's role owned was removed.
func (s *Store) DatabaseKept(ctx context.Context, instance uuid.UUID, database, role string, tenant uuid.UUID) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return audit(ctx, tx, uuid.Nil, "binding.database.kept", "tenants/"+tenant.String(),
			map[string]any{"database": database, "role": role, "instance_id": instance})
	})
}
