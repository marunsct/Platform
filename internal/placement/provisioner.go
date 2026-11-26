// SPDX-License-Identifier: Apache-2.0

// Package placement creates, suspends, rotates and drops what platform-managed bindings name (technical specification
// §7) on the instances operators registered: a loop decides what is due, and a driver per engine does it.
package placement

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

const provisionerLock = 7351004

// Provisioner works through placements that need storage created or dropped. Every maturad replica runs one; an
// advisory lock makes exactly one of them active.
type Provisioner struct {
	Store    *store.Store
	Keys     secrets.KeyManager
	Log      *slog.Logger
	Interval time.Duration // between rounds; default 2 s
	// Extensions is the operator's allow-list of Postgres extensions (MATURA_POSTGRES_EXTENSIONS), for the Postgres
	// driver.
	Extensions []string
	// Drivers are the engines by kind; nil means Postgres and Valkey. Bindings of other kinds are left untouched.
	Drivers map[string]Driver
}

func (p *Provisioner) defaults() {
	if p.Interval == 0 {
		p.Interval = 2 * time.Second
	}
	if p.Log == nil {
		p.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
}

// Run loops until ctx ends, taking over when the active replica goes away.
func (p *Provisioner) Run(ctx context.Context) {
	p.defaults()
	for ctx.Err() == nil {
		lctx, release, ok, err := p.Store.TryLeader(ctx, provisionerLock)
		if err != nil && ctx.Err() == nil {
			p.Log.Warn("provisioner: leader check failed", "err", err)
		}
		if ok {
			for lctx.Err() == nil {
				if _, err := p.Round(lctx); err != nil && lctx.Err() == nil {
					p.Log.Warn("provisioner round failed", "err", err)
				}
				select {
				case <-lctx.Done():
				case <-time.After(p.Interval):
				}
			}
			release()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// Round handles every role, password and placement that is due and returns how many it handled (tests call it
// directly). Roles come first each time: a suspension does not wait behind storage being created. Passwords come
// next, so that shared mode's next tenant is given the password its roles have.
func (p *Provisioner) Round(ctx context.Context) (int, error) {
	p.defaults()
	kinds := slices.Sorted(maps.Keys(p.drivers()))
	if len(kinds) == 0 {
		return 0, errors.New("the provisioner has no driver")
	}
	// bindings the loop owes: a service added to an app, or a deletion an older replica started. They are requested
	// here and provisioned below, so they are not counted.
	if _, err := p.Store.ReconcileBindings(ctx); err != nil {
		p.Log.Warn("reconciling bindings failed", "err", err) // nothing else waits behind it
	}
	done := 0
	for done < 100 {
		r, err := p.Store.NextRoleJob(ctx, kinds...)
		if err == nil {
			if err := p.changeRole(ctx, r); err != nil {
				p.Log.Warn("changing a placement's role failed", "placement", r.PlacementID, "disable", r.Disabled, "err", err)
				if ferr := p.Store.RoleFailed(ctx, r, err); ferr != nil {
					return done, ferr
				}
			}
			done++
			continue
		}
		if !errors.Is(err, store.ErrNotFound) {
			return done, err
		}
		w, err := p.Store.NextPasswordJob(ctx, kinds...)
		if err == nil {
			if err := p.changePassword(ctx, w); err != nil {
				p.Log.Warn("changing a database password failed", "app", w.AppID, "server", w.DBServerID,
					"shared", w.Shared, "err", err)
				if ferr := p.Store.PasswordFailed(ctx, w, err); ferr != nil {
					return done, ferr
				}
			}
			done++
			continue
		}
		if !errors.Is(err, store.ErrNotFound) {
			return done, err
		}
		j, err := p.Store.NextPlacementJob(ctx, kinds...)
		if errors.Is(err, store.ErrNotFound) {
			// the drift pass comes last: nothing waits for it
			checked, err := p.checkDrift(ctx, kinds)
			if err != nil || !checked {
				return done, err
			}
			done++
			continue
		}
		if err != nil {
			return done, err
		}
		if j.Retire {
			err = p.drop(ctx, j)
		} else {
			err = p.provision(ctx, j)
		}
		if err != nil {
			p.Log.Warn("placement step failed", "placement", j.ID, "mode", j.Mode, "retire", j.Retire, "err", err)
			if ferr := p.Store.PlacementFailed(ctx, j, err); ferr != nil {
				return done, ferr
			}
		}
		done++
	}
	return done, nil
}

func password() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// drivers are Drivers, or by default the Postgres driver with the provisioner's settings.
func (p *Provisioner) drivers() map[string]Driver {
	if p.Drivers != nil {
		return p.Drivers
	}
	return map[string]Driver{"postgres": &Postgres{Store: p.Store, Keys: p.Keys, Extensions: p.Extensions},
		"valkey": &Valkey{Store: p.Store, Keys: p.Keys}}
}

// driver is the driver of an engine; the loop is only given work for engines it has one for.
func (p *Provisioner) driver(kind string) (Driver, error) {
	d, ok := p.drivers()[kind]
	if !ok {
		return nil, fmt.Errorf("no driver for %q", kind)
	}
	return d, nil
}

// changePassword gives a binding's login (shared mode: the app's logins) a new password in place.
func (p *Provisioner) changePassword(ctx context.Context, j store.PasswordJob) error {
	if !j.Due && !j.Pending {
		return p.Store.RepairPasswords(ctx, p.Keys, j)
	}
	d, err := p.driver(j.Kind)
	if err != nil {
		return err
	}
	// the driver connects first: the bindings are locked only while the instance is told
	return d.Rotate(ctx, j.DBServerID, func(set SetPasswords) error {
		if !j.Pending {
			if err := p.Store.PreparePasswords(ctx, p.Keys, j, password(), password()); err != nil {
				return err
			}
		}
		return p.Store.ApplyPasswords(ctx, p.Keys, j, set)
	})
}

// changeRole disables a tenant's own login and ends its sessions, or enables it again.
func (p *Provisioner) changeRole(ctx context.Context, j store.RoleJob) error {
	d, err := p.driver(j.Kind)
	if err != nil {
		return err
	}
	if err := p.Store.RoleChanging(ctx, j); err != nil {
		return err
	}
	change := d.Resume
	if j.Disabled {
		change = d.Suspend
	}
	if err := change(ctx, j); err != nil {
		return err
	}
	return p.Store.RoleApplied(ctx, j)
}

func (p *Provisioner) provision(ctx context.Context, j store.PlacementJob) error {
	d, err := p.driver(j.Kind)
	if err != nil {
		return err
	}
	if err := d.Admit(j); err != nil {
		return err
	}
	instance, err := p.Store.PlacementServer(ctx, j)
	if err != nil {
		return err
	}
	login := Login{Password: password()}
	if j.Mode == "shared" {
		// tenants in this mode share the logins: keep the passwords the others were given
		runtime, owner, found, err := p.Store.SharedRolePasswords(ctx, p.Keys, j.AppID, instance, j.Service)
		if err != nil {
			return err
		}
		if found {
			login.Password, login.OwnerPassword = runtime, owner
		} else {
			login.OwnerPassword = password()
		}
	}
	out, err := d.Ensure(ctx, instance, j, login)
	if err != nil {
		return err
	}
	out.DBServerID = instance
	return p.Store.PlacementProvisioned(ctx, p.Keys, j, out)
}

// drop removes what a retired binding names.
func (p *Provisioner) drop(ctx context.Context, j store.PlacementJob) error {
	d, err := p.driver(j.Kind)
	if err != nil {
		return err
	}
	if err := d.Drop(ctx, j); err != nil {
		return err
	}
	return p.Store.PlacementDropped(ctx, j)
}

// checkDrift makes the next drift check that is due, repairs what it can and records it, and says whether there was
// one.
func (p *Provisioner) checkDrift(ctx context.Context, kinds []string) (bool, error) {
	j, err := p.Store.NextDriftJob(ctx, kinds...)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	d, err := p.driver(j.Kind)
	var findings []Finding
	if err == nil {
		findings, err = d.Observe(ctx, j)
	}
	if err != nil {
		p.Log.Warn("drift check failed", "binding", j.BindingID, "instance", j.Instance, "err", err)
		return true, p.Store.DriftFailed(ctx, j)
	}
	var seen store.Drift
	for _, f := range findings {
		switch {
		case f.Access:
			seen.ReapplyAccess = true
			seen.Repaired = append(seen.Repaired, f.What)
		case f.Repair == nil:
			seen.Found = append(seen.Found, f.What)
		default:
			if err := f.Repair(ctx); err != nil {
				seen.Found = append(seen.Found, f.What+" (the repair failed: "+err.Error()+")")
				continue
			}
			seen.Repaired = append(seen.Repaired, f.What)
		}
		p.Log.Warn("drift", "binding", j.BindingID, "app", j.AppSlug, "service", j.Service, "found", f.What)
	}
	return true, p.Store.DriftChecked(ctx, j, seen)
}
