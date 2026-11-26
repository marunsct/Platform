// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
)

// PostgresLimits bound a tenant's own database role, in schema and database mode (technical specification §7.7). A
// missing value, or a negative number, means no limit, and so does a timeout of 0.
type PostgresLimits struct {
	ConnectionLimit                 *int `json:"connection_limit,omitempty"`
	StatementTimeoutMS              *int `json:"statement_timeout_ms,omitempty"`
	IdleInTransactionSessionTimeout *int `json:"idle_in_transaction_session_timeout_ms,omitempty"`
}

// UnmarshalJSON refuses keys it does not know: a misspelt limit would otherwise be no limit.
func (l *PostgresLimits) UnmarshalJSON(raw []byte) error {
	type plain PostgresLimits
	var p plain
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return err
	}
	*l = PostgresLimits(p)
	return nil
}

func (l *PostgresLimits) validate() error {
	if l == nil {
		return nil
	}
	if n := l.ConnectionLimit; n != nil && (*n == 0 || *n > math.MaxInt32) {
		return invalid("postgres.connection_limit must be at least 1, or negative for no limit")
	}
	for _, n := range []*int{l.StatementTimeoutMS, l.IdleInTransactionSessionTimeout} {
		if n != nil && *n > math.MaxInt32 {
			return invalid("postgres timeouts are at most %d milliseconds", math.MaxInt32)
		}
	}
	return nil
}

// merge returns the limits with the overrides applied, key by key.
func (l *PostgresLimits) merge(o *PostgresLimits) *PostgresLimits {
	if l == nil || o == nil {
		if o != nil {
			return o
		}
		return l
	}
	out := *l
	if o.ConnectionLimit != nil {
		out.ConnectionLimit = o.ConnectionLimit
	}
	if o.StatementTimeoutMS != nil {
		out.StatementTimeoutMS = o.StatementTimeoutMS
	}
	if o.IdleInTransactionSessionTimeout != nil {
		out.IdleInTransactionSessionTimeout = o.IdleInTransactionSessionTimeout
	}
	return &out
}

// roleLimits is what a tenant's plan and overrides ask of its own role, as stored in binding.role_limits once
// applied: only postgres bindings have limits. It needs the binding as p, the tenant as t and its plan, if any, as pl.
const roleLimits = `(CASE WHEN p.kind <> 'postgres' THEN '{}'::jsonb ELSE
	CASE WHEN jsonb_typeof(pl.limits->'postgres') = 'object' THEN pl.limits->'postgres'
		ELSE '{}'::jsonb END ||
	CASE WHEN jsonb_typeof(t.entitlement_overrides->'postgres') = 'object'
		THEN jsonb_strip_nulls(t.entitlement_overrides->'postgres') ELSE '{}'::jsonb END END)`

// ofKinds restricts the provisioner's work to the engines it has a driver for ($1; null: any), so that during an
// upgrade a replica leaves the bindings of an engine it does not know to one that does.
const ofKinds = `($1::text[] IS NULL OR p.kind = ANY ($1))`

var extensionNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// ValidExtensionName says whether a name can be a Postgres extension's, as an app lists it and an operator allows it.
func ValidExtensionName(name string) bool { return extensionNameRE.MatchString(name) }
