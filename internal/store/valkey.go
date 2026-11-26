// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/secrets"
)

// What the store knows of Valkey bindings (technical specification §7.9.3): the names of their namespaces, and what
// the driver needs of the instance and of a binding.

// ValkeyModes are the modes of a valkey service: one user for the app's shared tenants, or a user per tenant.
var ValkeyModes = []string{"shared", "tenant"}

// ValkeyNamespace is what every key and channel of a (app, service) in one mode starts with. An app user is limited to
// the shared mode's; a tenant's own user to its ValkeyKeyPrefix. The two modes differ in the first separator, so that
// the app's shared user, whose pattern ends in "*", reaches no key of a tenant that has a user of its own. "$" and ":"
// are in no slug or service name, so no two (app, service) pairs share a namespace. On a cluster the namespace opens a
// hash tag, which ValkeyKeyPrefix closes after the tenant.
func ValkeyNamespace(app, service, mode string, cluster bool) string {
	sep := ":"
	if mode == "tenant" {
		sep = "$"
	}
	ns := app + sep + service + ":"
	if cluster {
		ns = "{" + ns
	}
	return ns
}

// ValkeyKeyPrefix is what every key and channel of one tenant starts with.
func ValkeyKeyPrefix(app, service, mode string, tenant uuid.UUID, cluster bool) string {
	prefix := ValkeyNamespace(app, service, mode, cluster) + tenant.String()
	if cluster {
		prefix += "}"
	}
	return prefix + ":"
}

// InstanceAdmin is how maturad logs in to a registered instance as its administrator.
type InstanceAdmin struct {
	Kind     string
	Name     string
	Host     string
	Port     int
	User     string
	Password string
	SSLMode  string
}

// Address is the instance's host:port.
func (a InstanceAdmin) Address() string {
	h := strings.Trim(a.Host, "[]")
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	return h + ":" + strconv.Itoa(a.Port)
}

// InstanceAdmin opens an instance's sealed password. Only drivers and connection tests use it; it is never sent to a
// client.
func (s *Store) InstanceAdmin(ctx context.Context, sc Scope, km secrets.KeyManager, id uuid.UUID) (InstanceAdmin, error) {
	var a InstanceAdmin
	var sealed []byte
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT kind, name, host, port, admin_user, admin_secret, sslmode
			FROM service_instance WHERE id = $1`, id).
			Scan(&a.Kind, &a.Name, &a.Host, &a.Port, &a.User, &sealed, &a.SSLMode))
	})
	if err != nil {
		return a, err
	}
	pw, err := km.Open(sealed, dbServerAAD(id))
	if err != nil {
		return a, err
	}
	a.Password = string(pw)
	return a, nil
}

// BindingPasswords opens the password a binding's login has and, where a change is under way, the one it is getting.
// A driver needs them to make a login again that its instance lost.
func (s *Store) BindingPasswords(ctx context.Context, km secrets.KeyManager, binding uuid.UUID) (current, pending string,
	err error) {
	var sealed, next []byte
	if err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT role_secret, pending_role_secret FROM binding WHERE id = $1`, binding).
			Scan(&sealed, &next))
	}); err != nil {
		return "", "", err
	}
	if sealed == nil {
		return "", "", conflictf("the binding's password is being restored")
	}
	open := func(b []byte) (string, error) {
		p, err := km.Open(b, placementAAD(binding, "runtime"))
		return string(p), err
	}
	if current, err = open(sealed); err != nil || next == nil {
		return current, "", err
	}
	pending, err = open(next)
	return current, pending, err
}

// BindingPrefix is the key prefix recorded for a binding, "" for one that has none.
func (s *Store) BindingPrefix(ctx context.Context, binding uuid.UUID) (string, error) {
	var prefix *string
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT key_prefix FROM binding WHERE id = $1`, binding).Scan(&prefix))
	})
	if prefix == nil {
		return "", err
	}
	return *prefix, err
}
