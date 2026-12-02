// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"context"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// Driver is the code that knows one engine (ADR 0010, technical specification §7.9.4). The provisioner decides what
// is due and records the outcome; a driver speaks the engine's own protocol to the instance. Every operation must be
// safe to repeat after any partial failure.
type Driver interface {
	// Check reports whether an instance is reachable and its admin credentials can do what provisioning needs.
	Check(ctx context.Context, instance uuid.UUID) (store.ServerCheck, error)
	// Admit refuses, before an instance is chosen or anything is created, a binding the driver cannot make.
	Admit(j store.PlacementJob) error
	// Ensure makes the binding's namespace and credentials exist on the instance, closed to others, with the logins
	// given, and says what it made.
	Ensure(ctx context.Context, instance uuid.UUID, j store.PlacementJob, login Login) (store.Provisioned, error)
	// Suspend stops a tenant's own credentials from working and ends its open connections; Resume reverses it. Both
	// also apply the tenant's limits when they changed (j.SetLimits). Shared namespaces are never given to them.
	Suspend(ctx context.Context, j store.RoleJob) error
	Resume(ctx context.Context, j store.RoleJob) error
	// Rotate connects to the instance and calls change with the function that tells it a binding's next passwords, in
	// place. change calls that function while the bindings concerned are locked.
	Rotate(ctx context.Context, instance uuid.UUID, change func(SetPasswords) error) error
	// Drop removes a retired binding's namespace and credentials. What the app's shared tenants use stays.
	Drop(ctx context.Context, j store.PlacementJob) error
	// Observe says whether what a binding names still exists and is still closed to others. It changes nothing a
	// binding or the app sees.
	Observe(ctx context.Context, j store.DriftJob) ([]Finding, error)
}

// Finding is one way an instance differs from what a binding says.
type Finding struct {
	What string
	// Repair puts it right without creating or removing data; nil when only the operator can.
	Repair func(context.Context) error
	// Access marks a tenant's role that may log in when it should not, or the reverse: the provisioner's role step
	// sets it again.
	Access bool
}

// Login is what a binding is to log in with. For a shared namespace that exists already they are the passwords its
// other tenants were given, which must not change.
type Login struct {
	Password string
	// OwnerPassword is the password of the login that owns what the app's shared tenants use, where the engine has one
	// besides the runtime login; empty for a tenant's own namespace.
	OwnerPassword string
}

// SetPasswords gives a binding's login, and where ownerRole is not empty its owner's, new passwords: both or neither.
type SetPasswords func(role, ownerRole, password, ownerPassword string) error
