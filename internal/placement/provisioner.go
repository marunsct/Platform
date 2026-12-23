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

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/metrics/stats"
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
	// StatementTimeout is the Postgres driver's (MATURA_PROVISIONER_STATEMENT_TIMEOUT); default 2 minutes.
	StatementTimeout time.Duration
	// JobTimeout bounds one job on an instance, so that an instance that stops answering costs the others no more;
	// default 5 minutes, and a minute more than StatementTimeout when that is longer.
	JobTimeout time.Duration
	// DataTimeout bounds one count of an organisation's rows in an app's database (ADR 0012); default one minute.
	DataTimeout time.Duration
	// IsolationEvery is how often each app's data map is checked for the separation of organisations (ADR 0012 §8,
	// MATURA_ISOLATION_CHECK_EVERY); zero is a day, a negative value only runs checks an operator queued.
	IsolationEvery time.Duration
	// IsolationTimeout bounds one isolation check; default two minutes. Every statement of it has its own limits.
	IsolationTimeout time.Duration
	// DeleteBudget is how long one turn of a deletion by Matura (delete.by: matura, ADR 0012 §5.3) deletes before it
	// gives the loop back; default 30 seconds. The turn also counts before and after, each bounded by DataTimeout.
	DeleteBudget time.Duration
	// Drivers are the engines by kind; nil means Postgres and Valkey. Bindings of other kinds are left untouched.
	Drivers map[string]Driver

	// unreachable holds until when no password is changed on an instance that could not be connected to.
	unreachable map[uuid.UUID]time.Time
}

// roleShare is how many logins are changed for each password and each placement while all three wait.
const roleShare = 4

// unreachablePause is how long the other passwords due on an instance wait after it could not be connected to: each
// attempt on one that is down may take the whole connection timeout, which everything else would wait behind.
const unreachablePause = time.Minute

func (p *Provisioner) defaults() {
	if p.Interval == 0 {
		p.Interval = 2 * time.Second
	}
	if p.Log == nil {
		p.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if p.JobTimeout == 0 {
		p.JobTimeout = max(5*time.Minute, p.StatementTimeout+time.Minute)
	}
}

// job is the context one job on an instance runs in. Its outcome is recorded with the context it came from, which has
// not ended when the job ran out of time.
func (p *Provisioner) job(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, p.JobTimeout)
}

// Run loops until ctx ends, taking over when the active replica goes away.
func (p *Provisioner) Run(ctx context.Context) {
	p.defaults()
	stats.Standing(stats.Provisioner)
	for ctx.Err() == nil {
		lctx, release, ok, err := p.Store.TryLeader(ctx, provisionerLock)
		if err != nil && ctx.Err() == nil {
			p.Log.Warn("provisioner: leader check failed", "err", err)
		}
		if ok {
			done := stats.Leading(stats.Provisioner)
			for lctx.Err() == nil {
				_, err := p.Round(lctx)
				if lctx.Err() == nil {
					stats.Round(stats.Provisioner, err)
					if err != nil {
						p.Log.Warn("provisioner round failed", "err", err)
					}
				}
				select {
				case <-lctx.Done():
				case <-time.After(p.Interval):
				}
			}
			done()
			release()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// Round handles the roles, passwords and placements that are due, up to about a hundred, and returns how many it
// handled (tests call it directly). Each kind takes its turn, so that a backlog of one does not hold the others back:
// up to roleShare logins first, since a suspension should not wait behind storage being created, then a password, so
// that shared mode's next tenant is given the password its roles have, then a placement, then a count of an app's
// rows, and once a round a turn of a deletion by Matura, a turn of an erasure of a person by Matura and an isolation
// check. The drift pass comes last: nothing waits for it.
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
	ctx, closeConns := sharingDriftConns(ctx)
	defer closeConns()
	const limit = 100
	done := 0
	// once no password change is due none is looked for again this round: finding that out is the dearest question
	passwords := true
	// at most one isolation check a round: it reads many tables, and the roles and passwords wait behind it
	isolation := true
	// at most one turn of a deletion by Matura a round: a long deletion takes turns with everything else, and the
	// round ends, as it does when the rest is done, so that reconciling and the drift pass are not held up either
	deleting := true
	// and at most one turn of an erasure of a person in an app (W11), for the same reason
	erasing := true
	for done < limit {
		before := done
		for range roleShare {
			handled, err := p.nextRole(ctx, kinds)
			if err != nil {
				return done, err
			}
			if !handled {
				break
			}
			done++
		}
		if passwords {
			handled, err := p.nextPassword(ctx, kinds)
			if err != nil {
				return done, err
			}
			if passwords = handled; handled {
				done++
			}
		}
		handled, err := p.nextPlacement(ctx, kinds)
		if err != nil {
			return done, err
		}
		if handled {
			done++
		}
		// one count of an app's rows per turn, after the work that waits for people: it may be slow, and bounded
		if data, err := p.nextData(ctx); err != nil {
			return done, err
		} else if data {
			done++
		}
		if deleting {
			handled, err := p.nextDelete(ctx)
			if err != nil {
				return done, err
			}
			if deleting = false; handled {
				done++
			}
		}
		if erasing {
			handled, err := p.nextErase(ctx)
			if err != nil {
				return done, err
			}
			if erasing = false; handled {
				done++
			}
		}
		if isolation {
			handled, err := p.nextIsolation(ctx)
			if err != nil {
				return done, err
			}
			if isolation = false; handled {
				done++
			}
		}
		if done == before {
			checked, err := p.checkDrift(ctx, kinds)
			if err != nil || !checked {
				return done, err
			}
			done++
		}
	}
	return done, nil
}

// nextRole changes the next login that is due, and says whether there was one.
func (p *Provisioner) nextRole(ctx context.Context, kinds []string) (bool, error) {
	r, err := p.Store.NextRoleJob(ctx, kinds...)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	jctx, cancel := p.job(ctx)
	defer cancel()
	if err := p.changeRole(jctx, r); err != nil {
		p.Log.Warn("changing a placement's role failed", "placement", r.PlacementID, "disable", r.Disabled, "err", err)
		return true, p.Store.RoleFailed(ctx, r, err)
	}
	return true, nil
}

// nextPassword changes the next password that is due, and says whether there was one.
func (p *Provisioner) nextPassword(ctx context.Context, kinds []string) (bool, error) {
	var paused []uuid.UUID
	for instance, until := range p.unreachable {
		if time.Now().Before(until) {
			paused = append(paused, instance)
		} else {
			delete(p.unreachable, instance)
		}
	}
	w, err := p.Store.NextPasswordJobElsewhere(ctx, paused, kinds...)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := p.changePassword(ctx, w); err != nil {
		p.Log.Warn("changing a database password failed", "app", w.AppID, "server", w.DBServerID,
			"shared", w.Shared, "err", err)
		return true, p.Store.PasswordFailed(ctx, w, err)
	}
	return true, nil
}

// nextPlacement creates or drops the storage of the next placement that is due, and says whether there was one.
func (p *Provisioner) nextPlacement(ctx context.Context, kinds []string) (bool, error) {
	j, err := p.Store.NextPlacementJob(ctx, kinds...)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	jctx, cancel := p.job(ctx)
	defer cancel()
	if j.Retire {
		err = p.drop(jctx, j)
	} else {
		err = p.provision(jctx, j)
	}
	if err != nil {
		p.Log.Warn("placement step failed", "placement", j.ID, "mode", j.Mode, "retire", j.Retire, "err", err)
		return true, p.Store.PlacementFailed(ctx, j, err)
	}
	return true, nil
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
	return map[string]Driver{"postgres": &Postgres{Store: p.Store, Keys: p.Keys, Extensions: p.Extensions,
		StatementTimeout: p.StatementTimeout},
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
	connected := false
	jctx, cancel := p.job(ctx)
	defer cancel()
	err = d.Rotate(jctx, j.DBServerID, func(set SetPasswords) error {
		connected = true
		if !j.Pending {
			if err := p.Store.PreparePasswords(jctx, p.Keys, j, password(), password()); err != nil {
				return err
			}
		}
		return p.Store.ApplyPasswords(jctx, p.Keys, j, set)
	})
	if err != nil && !connected && ctx.Err() == nil {
		if p.unreachable == nil {
			p.unreachable = map[uuid.UUID]time.Time{}
		}
		p.unreachable[j.DBServerID] = time.Now().Add(unreachablePause)
	}
	return err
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
	jctx, cancel := p.job(ctx)
	defer cancel()
	var findings []Finding
	if err == nil {
		findings, err = d.Observe(jctx, j)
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
			if err := f.Repair(jctx); err != nil {
				seen.Found = append(seen.Found, f.What+" (the repair failed: "+err.Error()+")")
				continue
			}
			seen.Repaired = append(seen.Repaired, f.What)
		}
		p.Log.Warn("drift", "binding", j.BindingID, "app", j.AppSlug, "service", j.Service, "found", f.What)
	}
	return true, p.Store.DriftChecked(ctx, j, seen)
}
