// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The store of the README ("Sessions on the server"), as it stands there. Change both.

const sessionTable = `
create table if not exists app_session (
  id text primary key, sid text not null, contents bytea not null, expires_at timestamptz not null);
create index if not exists app_session_sid on app_session (sid);
create index if not exists app_session_expires on app_session (expires_at)`

// sessionStore implements maturasignin.Store. locks is a pool of its own: whoever holds a lock needs db as well.
type sessionStore struct{ db, locks *pgxpool.Pool }

func (s sessionStore) Get(ctx context.Context, id string) (contents []byte, err error) {
	err = s.db.QueryRow(ctx, `select contents from app_session where id = $1 and expires_at > now()`, id).Scan(&contents)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return contents, err
}

func (s sessionStore) Set(ctx context.Context, id, sid string, contents []byte, ttl time.Duration) error {
	_, err := s.db.Exec(ctx, `insert into app_session values ($1, $2, $3, $4)
		on conflict (id) do update set sid = excluded.sid, contents = excluded.contents, expires_at = excluded.expires_at`,
		id, sid, contents, time.Now().Add(ttl))
	return err
}

func (s sessionStore) Delete(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, `delete from app_session where id = $1 or expires_at < now()`, id)
	return err
}

func (s sessionStore) DeleteBySID(ctx context.Context, sid string) error {
	_, err := s.db.Exec(ctx, `delete from app_session where sid = $1`, sid)
	return err
}

func (s sessionStore) Lock(ctx context.Context, id string) (func(), error) {
	tx, err := s.locks.Begin(ctx)
	if err != nil {
		return nil, err
	}
	unlock := func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, id); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func TestPostgresStore(t *testing.T) {
	dsn := os.Getenv("MATURA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	schema := fmt.Sprintf("signin_%d", time.Now().UnixNano())
	pool := func() *pgxpool.Pool {
		c, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		c.MaxConns = 4
		c.ConnConfig.RuntimeParams["search_path"] = schema
		p, err := pgxpool.NewWithConfig(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	s := sessionStore{pool(), pool()}
	if _, err := s.db.Exec(ctx, "create schema "+schema+";"+sessionTable); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = s.db.Exec(ctx, "drop schema "+schema+" cascade") }()

	// two processes of one app
	f := newRealm(t)
	one := newAppAt(t, f, func(o *Options) { o.Store = s })
	two := newAppAt(t, f, func(o *Options) { o.Store, o.AppURL = s, one.URL })
	f.next(plan{})
	b := one.signedIn(plan{life: ending, claims: map[string]any{"sid": "one"}, atRefresh: func(string) { time.Sleep(50 * time.Millisecond) }})
	done := make(chan answer)
	const requests = 12
	for i := range requests {
		at := []*testApp{one, two}[i%2].URL + "/notes"
		c := b.copied()
		go func() { done <- c.get(at) }()
	}
	for range requests {
		(<-done).wantBody(t, inAcme)
	}
	if n := f.count(&f.refreshes); n != 1 {
		t.Errorf("%d refreshes, want 1\n%s%s", n, one.errs(), two.errs())
	}
	two.browser().do("POST", "/auth/backchannel-logout", logoutToken(t, two, "one", nil)).want(t, 200, "")
	b.json("/notes").want(t, 401, "signed_out")
	b = one.signedIn(plan{})
	b.post("/auth/sign-out", nil, page).wantTo(t, "/")
	var left int
	if err := s.db.QueryRow(ctx, "select count(*) from app_session").Scan(&left); err != nil || left != 0 {
		t.Errorf("%d sessions left, %v", left, err)
	}
}
