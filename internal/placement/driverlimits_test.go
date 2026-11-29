// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/store"
)

// sent records every statement and argument sent to registered servers, and the databases connected to.
type sent struct {
	mu         sync.Mutex
	statements []string
	connected  []string
}

func (s *sent) TraceQueryStart(c context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statements = append(s.statements, d.SQL+" "+fmt.Sprint(d.Args...))
	return c
}

func (s *sent) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *sent) TraceConnectStart(c context.Context, d pgx.TraceConnectStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connected = append(s.connected, d.ConnConfig.Database)
	return c
}

func (s *sent) TraceConnectEnd(context.Context, pgx.TraceConnectEndData) {}

func (e *env) traced() *sent {
	s := &sent{}
	pg := &placement.Postgres{Store: e.st, Keys: e.keys}
	placement.Traced(pg, s)
	e.prov.Drivers = map[string]placement.Driver{"postgres": pg}
	return s
}

// TestPasswordsNeverReachTheServerInClear: statements that set a role's password carry its SCRAM verifier, at
// provisioning and at rotation, and the password handed out connects.
func TestPasswordsNeverReachTheServerInClear(t *testing.T) {
	for _, admin := range []string{"superuser", "managed"} {
		t.Run(admin, func(t *testing.T) {
			e := newEnv(t, false)
			if admin == "managed" {
				e.managedServer()
			} else {
				e.server("")
			}
			s := e.traced()
			e.st.SetPasswordRotation(period)
			var tenants []uuid.UUID
			for name, plan := range map[string]string{"sh": "", "sa": "schema", "da": "database"} {
				tenants = append(tenants, e.tenant(name+"-"+e.sfx, plan))
			}
			e.round(3)
			var passwords []string
			check := func() {
				t.Helper()
				for _, tid := range tenants {
					for _, migrate := range []bool{false, true} {
						c := e.credentials(tid, migrate)
						passwords = append(passwords, c.Password)
						e.connect(c)
						var stored string
						if err := e.su.QueryRow(ctx, `SELECT rolpassword FROM pg_authid WHERE rolname = $1`, c.User).
							Scan(&stored); err != nil || !strings.HasPrefix(stored, "SCRAM-SHA-256$4096:") {
							t.Errorf("role %s stores %.20q (%v)", c.User, stored, err)
						}
					}
				}
				all := strings.Join(s.statements, "\n")
				if !strings.Contains(all, "PASSWORD 'SCRAM-SHA-256$") {
					t.Fatal("no statement carried a verifier: the trace sees nothing")
				}
				for _, p := range passwords {
					if strings.Contains(all, p) {
						t.Fatal("a statement sent to the server held a password in clear")
					}
				}
			}
			check()
			s.statements = nil
			e.age()
			e.round(3)
			check()
		})
	}
}

// TestALockedRoleDoesNotHoldTheProvisioner: another session's open transaction on a tenant's role makes the change to
// it fail on the lock timeout instead of waiting for that transaction.
func TestALockedRoleDoesNotHoldTheProvisioner(t *testing.T) {
	e := newEnv(t, false)
	server := e.server("")
	tid := e.tenant("held-"+e.sfx, "database")
	e.round(1)
	role := e.credentials(tid, false).User
	tx, err := e.su.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, "ALTER ROLE "+pgx.Identifier{role}.Sanitize()+" CONNECTION LIMIT 7"); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	pg := &placement.Postgres{Store: e.st, Keys: e.keys}
	err = pg.Suspend(bounded, store.RoleJob{DBServerID: server.ID, Role: role, Disabled: true})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("suspending a role that is locked: %v, want a lock timeout", err)
	}
}

// TestStatementTimeout: a statement on a registered server ends after the statement timeout.
func TestStatementTimeout(t *testing.T) {
	e := newEnv(t, false)
	server := e.server("")
	tid := e.tenant("slow-"+e.sfx, "database")
	e.round(1)
	role := e.credentials(tid, false).User
	tx, err := e.su.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, "ALTER ROLE "+pgx.Identifier{role}.Sanitize()+" CONNECTION LIMIT 7"); err != nil {
		t.Fatal(err)
	}
	pg := &placement.Postgres{Store: e.st, Keys: e.keys, StatementTimeout: time.Second}
	bounded, cancel := context.WithTimeout(ctx, 8*time.Second) // below the lock timeout
	defer cancel()
	err = pg.Suspend(bounded, store.RoleJob{DBServerID: server.ID, Role: role, Disabled: true})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("%v, want a statement timeout", err)
	}
}

// hanging is a driver whose instance stops answering once a role is to change.
type hanging struct {
	*fake
	at uuid.UUID
}

func (h *hanging) Suspend(c context.Context, j store.RoleJob) error {
	if j.DBServerID == h.at {
		<-c.Done()
		return c.Err()
	}
	return h.fake.Suspend(c, j)
}

// TestAJobThatHangsIsEnded: a change that never returns ends after the job timeout and is recorded as failed, and the
// work on other instances is done.
func TestAJobThatHangsIsEnded(t *testing.T) {
	e, f, at := fakeEnv(t, 2)
	stuck := e.fakeTenant("stuck")
	e.round(1)
	var instance uuid.UUID
	if err := e.su.QueryRow(ctx, `SELECT instance_id FROM binding WHERE tenant_id = $1`, stuck).Scan(&instance); err != nil {
		t.Fatal(err)
	}
	if instance != at[0] && instance != at[1] {
		t.Fatalf("placed on %s", instance)
	}
	e.prov.Drivers = map[string]placement.Driver{"valkey": &hanging{fake: f, at: instance}}
	e.prov.JobTimeout = 500 * time.Millisecond
	e.act(stuck, "suspend")
	other := e.fakeTenant("next")
	if _, err := e.su.Exec(ctx, `UPDATE service_instance SET status = 'draining' WHERE id = $1`, instance); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := e.prov.Round(bounded); err != nil || bounded.Err() != nil {
		t.Fatalf("round: %v %v", err, bounded.Err())
	}
	e.provisioned(other)
	var attempts int
	var message string
	if err := e.su.QueryRow(ctx, `SELECT attempts, coalesce(error, '') FROM binding WHERE tenant_id = $1`, stuck).
		Scan(&attempts, &message); err != nil || attempts != 1 || !strings.Contains(message, "deadline") {
		t.Fatalf("the hung change: %d attempts, %q (%v)", attempts, message, err)
	}
}

// TestDriftChecksShareAConnection: a round's drift checks of one instance look through one admin connection.
func TestDriftChecksShareAConnection(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	for _, name := range []string{"a", "b", "c", "d"} {
		e.tenant(name+"-"+e.sfx, "database")
	}
	e.round(4)
	s := e.traced()
	e.driftDue()
	e.round(4)
	if len(s.connected) != 1 || s.connected[0] != "postgres" {
		t.Fatalf("connections for four checks: %q", s.connected)
	}
	e.driftDue()
	e.round(4)
	if len(s.connected) != 2 { // the next round connects anew
		t.Fatalf("connections after a second round: %q", s.connected)
	}
}
