// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

func inScope(t *testing.T, pool *pgxpool.Pool, scope string, fn func(pgx.Tx) error) error {
	t.Helper()
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', $1, true)`, scope); err != nil {
			return err
		}
		return fn(tx)
	})
}

// launchSeed makes a person and an organisation, in operator scope.
func launchSeed(t *testing.T, pool *pgxpool.Pool) (user, tenant uuid.UUID) {
	t.Helper()
	user, tenant = ids.New(), ids.New()
	if err := inScope(t, pool, "operator", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO app_user (id, kind, status, version) VALUES ($1, 'human', 'active', 1)`,
			user); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO tenant (id, slug, name, kind, status, version)
			VALUES ($1, $2, 'T', 'company', 'active', 1)`, tenant, "t-"+tenant.String()[24:])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return user, tenant
}

// TestLaunchRowSecurity: what launches record, the used tickets and the signing keys are maturad's own; a tenant's
// scope neither reads nor writes them.
func TestLaunchRowSecurity(t *testing.T) {
	st, pool := setup(t)
	user, tenant := launchSeed(t, pool)
	if r, err := st.RecordLaunch(ctx, store.LaunchRecord{UserID: user, SessionID: "sid", ClientID: "notes",
		TenantID: tenant, Nonce: "nonce-0123456789ab", Expires: time.Now().Add(time.Minute)}); err != nil || r != "" {
		t.Fatalf("record: %q %v", r, err)
	}
	local, _ := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if _, err := st.LaunchKeys(ctx, secrets.NewRing(local)); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"launch_choice", "launch_ticket", "launch_key"} {
		for scope, want := range map[string]int{"tenant": 0, "operator": 1} {
			var n int
			if err := inScope(t, pool, scope, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true)`, tenant.String()); err != nil {
					return err
				}
				return tx.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n)
			}); err != nil {
				t.Fatal(err)
			}
			if n != want {
				t.Errorf("%s scope sees %d rows of %s, want %d", scope, n, table, want)
			}
		}
	}
	if err := inScope(t, pool, "tenant", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true)`, tenant.String()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO launch_choice (user_id, session_id, client_id, tenant_id)
			VALUES ($1, 'other', 'notes', $2)`, user, tenant)
		return err
	}); err == nil {
		t.Error("a tenant's scope recorded a launch")
	}
}

// TestLaunchRecords: a ticket is used once; a new launch replaces the record of the same session and client; ending
// the session, erasing the person or deleting the organisation removes it; the purger removes old ones.
func TestLaunchRecords(t *testing.T) {
	st, pool := setup(t)
	user, acme := launchSeed(t, pool)
	_, beta := launchSeed(t, pool)
	rec := func(nonce, session string, tenant uuid.UUID) string {
		t.Helper()
		r, err := st.RecordLaunch(ctx, store.LaunchRecord{UserID: user, SessionID: session, ClientID: "notes",
			TenantID: tenant, Nonce: nonce, Expires: time.Now().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	rows := func() (out []string) {
		t.Helper()
		if err := inScope(t, pool, "operator", func(tx pgx.Tx) error {
			r, err := tx.Query(ctx, `SELECT session_id || ':' || CASE tenant_id WHEN $1 THEN 'acme' ELSE 'beta' END
				FROM launch_choice WHERE user_id = $2 ORDER BY session_id`, acme, user)
			if err != nil {
				return err
			}
			out, err = pgx.CollectRows(r, pgx.RowTo[string])
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if rec("ticket-one-0000001", "s1", acme) != "" || rec("ticket-two-0000002", "s1", beta) != "" ||
		rec("ticket-thr-0000003", "s2", acme) != "" {
		t.Fatal("first uses refused")
	}
	if r := rec("ticket-one-0000001", "s1", acme); r != store.LaunchUsed {
		t.Fatalf("a ticket used twice: %q", r)
	}
	if got := rows(); len(got) != 2 || got[0] != "s1:beta" || got[1] != "s2:acme" {
		t.Fatalf("records: %v", got)
	}
	if err := st.ForgetLaunchChoices(ctx, user, "s1"); err != nil {
		t.Fatal(err)
	}
	if got := rows(); len(got) != 1 || got[0] != "s2:acme" {
		t.Fatalf("after the session ended: %v", got)
	}
	if err := st.ForgetLaunchChoices(ctx, user, ""); err != nil {
		t.Fatal(err)
	}
	if got := rows(); len(got) != 0 {
		t.Fatalf("after every session ended: %v", got)
	}

	// the organisation deleted, the person deleted: the rows go with them
	rec("ticket-fou-0000004", "s1", beta)
	rec("ticket-fiv-0000005", "s2", acme)
	if err := inScope(t, pool, "operator", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM tenant WHERE id = $1`, beta)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := rows(); len(got) != 1 || got[0] != "s2:acme" {
		t.Fatalf("after the organisation was deleted: %v", got)
	}

	// old records and used tickets an hour past their expiry are pruned
	if err := inScope(t, pool, "operator", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE launch_choice SET chosen_at = now() - interval '13 hours'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE launch_ticket SET expires_at = now() - interval '2 hours'
			WHERE nonce = 'ticket-one-0000001'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := st.PruneLaunchChoices(ctx); err != nil || n != 2 {
		t.Fatalf("prune: %d %v", n, err)
	}
	if got := rows(); len(got) != 0 {
		t.Fatalf("after pruning: %v", got)
	}
	// a pruned ticket would be accepted again, but it has long expired and maturad refuses it before asking
}

// TestLaunchKeys: the first ask makes a key and every later one returns it; after LaunchKeyRotation a new one signs and
// the old one is still accepted, for a day; the keys are sealed, never stored as they are.
func TestLaunchKeys(t *testing.T) {
	st, pool := setup(t)
	local, _ := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	km := secrets.NewRing(local)
	first, err := st.LaunchKeys(ctx, km)
	if err != nil || len(first) != 1 || len(first[0].Secret) != 32 {
		t.Fatalf("first: %v %v", first, err)
	}
	again, err := st.LaunchKeys(ctx, km)
	if err != nil || len(again) != 1 || again[0].ID != first[0].ID || !bytes.Equal(again[0].Secret, first[0].Secret) {
		t.Fatalf("again: %v %v", again, err)
	}
	var stored []byte
	if err := inScope(t, pool, "operator", func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT secret FROM launch_key`).Scan(&stored)
	}); err != nil || bytes.Contains(stored, first[0].Secret) {
		t.Fatalf("the key is stored as it is: %v", err)
	}
	age := func(id uuid.UUID, d time.Duration) {
		t.Helper()
		if err := inScope(t, pool, "operator", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE launch_key SET created_at = now() - make_interval(secs => $2) WHERE id = $1`,
				id, d.Seconds())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	age(first[0].ID, store.LaunchKeyRotation+time.Hour)
	rotated, err := st.LaunchKeys(ctx, km)
	if err != nil || len(rotated) != 2 || rotated[0].ID == first[0].ID || rotated[1].ID != first[0].ID {
		t.Fatalf("rotated: %v %v", rotated, err)
	}
	age(rotated[0].ID, 25*time.Hour) // the new key is a day old: the old one is no longer accepted
	left, err := st.LaunchKeys(ctx, km)
	if err != nil || len(left) != 1 || left[0].ID != rotated[0].ID {
		t.Fatalf("after a day: %v %v", left, err)
	}
}

// TestLaunchURLWarning: an oidc-profile app whose launch url is a bare home page is warned about, not refused (the
// launch-with-organisation review §3.5); the other forms of launch url, and the other profiles, are not.
func TestLaunchURLWarning(t *testing.T) {
	manifest := func(profile, launch string) store.Manifest {
		m := store.Manifest{Slug: "notes", Name: "Notes", DefaultRole: "viewer",
			Auth:  store.ManifestAuth{RedirectURIs: []string{"https://notes.example.com/cb"}},
			Roles: []store.RoleDef{{Name: "viewer", Permissions: []string{"note.read"}}},
		}
		if profile != "" {
			m.Integration = &store.Integration{Profile: profile}
		}
		if launch != "" {
			m.Launch = &store.Launch{URL: launch}
		}
		if err := m.Normalize(); err != nil {
			t.Fatalf("%s %s refused: %v", profile, launch, err)
		}
		return m
	}
	for _, url := range []string{"https://notes.example.com", "https://notes.example.com/", "https://notes.example.com/?x=1"} {
		if w := manifest(store.ProfileOIDC, url).Warnings(); len(w) != 1 || !strings.Contains(w[0], "start sign-in") {
			t.Errorf("%s: %v", url, w)
		}
	}
	for _, c := range [][2]string{
		{store.ProfileOIDC, "https://notes.example.com/oauth2/authorization/matura"},
		{store.ProfileOIDC, "https://notes.example.com/?org={tenant}"},
		{store.ProfileOIDC, "https://notes.example.com/{tenant_id}"},
		{store.ProfileOIDC, ""},
		{store.ProfileDirectory, "https://notes.example.com/"},
		{"", "https://notes.example.com/"},
	} {
		if w := manifest(c[0], c[1]).Warnings(); len(w) != 0 {
			t.Errorf("%v: %v", c, w)
		}
	}
}
