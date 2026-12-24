// SPDX-License-Identifier: Apache-2.0

package maturapg

import (
	"context"
	"sync"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

// rolesTTL is how long RolePermissions answers from memory.
const rolesTTL = time.Minute

// RolePermissions reads the permissions of the app's roles from matura_app_role, for tokens that carry perms_ref
// instead of perms (matura.VerifierOptions.RolePermissions). It keeps the table in memory for 60 seconds. Roles are the
// app's, not a tenant's: with contract tables in every tenant's storage, any one that is kept current will do.
func RolePermissions(db Executor) matura.RolePermissions {
	return rolePermissions(db, time.Now)
}

func rolePermissions(db Executor, now func() time.Time) matura.RolePermissions {
	var mu sync.Mutex // held while the table is read: the others wait for the answer instead of asking too
	var held map[string][]string
	var readAt time.Time
	return func(ctx context.Context, roles []string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		if held == nil || now().Sub(readAt) >= rolesTTL {
			var table map[string][]string
			err := db.QueryRow(ctx, `SELECT coalesce(json_object_agg(name, permissions), '{}') FROM matura_app_role
				WHERE status = 'active'`).Scan(&table)
			if err != nil {
				return nil, err
			}
			held, readAt = table, now()
		}
		var perms []string
		for _, r := range roles {
			perms = append(perms, held[r]...)
		}
		return perms, nil
	}
}
