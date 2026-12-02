// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
)

// A name is not proof of ownership: an operator, another app or another installation may have made what carries it.
// Names that hold a tenant's id are the tenant's. The bridge database and shared mode's roles have names without one,
// so Matura marks them with a comment and takes over only what carries its mark or what its records name as the app's
// (releases before the mark made none).

// mark is the comment on a database or role made for an app's service.
func mark(kind string, j store.PlacementJob) string {
	return "matura " + kind + " app=" + j.AppID.String() + " service=" + serviceOf(j.Service)
}

func serviceOf(s string) string {
	if s == "" {
		return store.MainService
	}
	return s
}

// own says whether a holder is the job's app and service in this mode.
func own(j store.PlacementJob, mode string) func(store.Holder) bool {
	return func(h store.Holder) bool {
		return h.AppID == j.AppID && h.Service == serviceOf(j.Service) && h.Mode == mode
	}
}

// ensureSharedRole is ensureRole for one of shared mode's two roles, which is refused when it exists and is not the
// app's.
func (p *Postgres) ensureSharedRole(ctx context.Context, c *pgx.Conn, server uuid.UUID, j store.PlacementJob, role,
	pw string) error {
	want := mark("role", j)
	var comment string
	err := c.QueryRow(ctx, `SELECT coalesce(shobj_description(oid, 'pg_authid'), '') FROM pg_roles WHERE rolname = $1`,
		role).Scan(&comment)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ensureRole(ctx, c, role, pw, want)
	case err != nil:
		return err
	case comment == want:
		return ensureRole(ctx, c, role, pw, "")
	}
	holders, err := p.Store.RoleHolders(ctx, server, role)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(holders, own(j, "shared")) {
		return fmt.Errorf("role %q already exists and Matura did not make it for this app: it is left as it is. If it "+
			"is this app's, run COMMENT ON ROLE %s IS %s", role, q(role), lit(want))
	}
	if err := ensureRole(ctx, c, role, pw, ""); err != nil {
		return err
	}
	if comment != "" { // an operator's own note stays
		return nil
	}
	_, err = c.Exec(ctx, "COMMENT ON ROLE "+q(role)+" IS "+lit(want))
	return err
}

// ensureBridge creates the database an app's schema tenants on a server share, or takes over the one that is the
// app's, and closes it to PUBLIC.
func (p *Postgres) ensureBridge(ctx context.Context, c *pgx.Conn, server uuid.UUID, j store.PlacementJob,
	db string) error {
	want := mark("bridge", j)
	var owner, comment, admin string
	err := c.QueryRow(ctx, `SELECT pg_get_userbyid(datdba)::text, coalesce(shobj_description(oid, 'pg_database'), ''),
		current_user::text FROM pg_database WHERE datname = $1`, db).Scan(&owner, &comment, &admin)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := c.Exec(ctx, "CREATE DATABASE "+q(db)); err != nil {
			return err
		}
		if _, err := c.Exec(ctx, "COMMENT ON DATABASE "+q(db)+" IS "+lit(want)); err != nil {
			return err
		}
	case err != nil:
		return err
	case comment != want:
		holders, err := p.Store.DatabaseHolders(ctx, server, db, uuid.Nil)
		if err != nil {
			return err
		}
		ours := own(j, "schema")
		for _, h := range holders {
			if h.Live && !ours(h) {
				return fmt.Errorf("database %q holds the storage of a %s-mode binding of app %q (service %q), so no "+
					"schema is added to it; assign this placement another server (upgrade guide: names on data servers)",
					db, h.Mode, h.AppSlug, h.Service)
			}
		}
		if !slices.ContainsFunc(holders, ours) {
			// nothing on record: only what an attempt that stopped between creating and marking it left is taken over
			empty := comment == "" && owner == admin
			if empty {
				if empty, err = p.emptyDatabase(ctx, server, db); err != nil {
					return err
				}
			}
			if !empty {
				return fmt.Errorf("database %q already exists (owner %q) and Matura did not make it for this app: it is "+
					"left as it is. If it is this app's, run COMMENT ON DATABASE %s IS %s", db, owner, q(db), lit(want))
			}
		}
		if comment == "" && owner == admin {
			if _, err := c.Exec(ctx, "COMMENT ON DATABASE "+q(db)+" IS "+lit(want)); err != nil {
				return err
			}
		}
	}
	// every time: an earlier attempt may have stopped between creating the database and this
	_, err = c.Exec(ctx, "REVOKE ALL ON DATABASE "+q(db)+" FROM PUBLIC")
	return err
}

// emptyDatabase says whether a database holds no schema but public and nothing in it.
func (p *Postgres) emptyDatabase(ctx context.Context, server uuid.UUID, db string) (bool, error) {
	c, err := p.connect(ctx, server, db)
	if err != nil {
		return false, err
	}
	defer c.Close(context.WithoutCancel(ctx))
	var empty bool
	err = c.QueryRow(ctx, `WITH theirs AS (SELECT oid, nspname FROM pg_namespace
			WHERE nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema')
		SELECT NOT EXISTS (SELECT 1 FROM theirs WHERE nspname <> 'public')
			AND NOT EXISTS (SELECT 1 FROM pg_class WHERE relnamespace IN (SELECT oid FROM theirs))
			AND NOT EXISTS (SELECT 1 FROM pg_proc WHERE pronamespace IN (SELECT oid FROM theirs))
			AND NOT EXISTS (SELECT 1 FROM pg_type WHERE typnamespace IN (SELECT oid FROM theirs))`).Scan(&empty)
	return empty, err
}

// keepSharedDatabase removes what a retiring database-mode tenant's role owns from a database that also holds other
// bindings' storage (an earlier release let that happen), and leaves the database, now the administrator's.
func (p *Postgres) keepSharedDatabase(ctx context.Context, c *pgx.Conn, j store.PlacementJob, db string) error {
	server, role := *j.DBServerID, *j.RoleName
	ok, err := exists(ctx, c, `SELECT 1 FROM pg_roles WHERE rolname = $1`, role)
	if err != nil || !ok { // already done
		return err
	}
	if err := endSessions(ctx, c, role); err != nil { // which also gives the admin the role's privileges
		return err
	}
	owns, err := exists(ctx, c, `SELECT 1 FROM pg_database WHERE datname = $1 AND pg_get_userbyid(datdba) = $2`, db, role)
	if err != nil {
		return err
	}
	if owns {
		if _, err := c.Exec(ctx, "ALTER DATABASE "+q(db)+" OWNER TO CURRENT_USER"); err != nil {
			return err
		}
	}
	in, err := p.connect(ctx, server, db)
	if err != nil {
		return err
	}
	defer in.Close(context.WithoutCancel(ctx))
	if _, err := in.Exec(ctx, "DROP OWNED BY "+q(role)); err != nil {
		return err
	}
	return p.Store.DatabaseKept(ctx, server, db, role, j.TenantID)
}
