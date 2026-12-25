// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

// switched is an installation whose stored secrets were sealed under one key service's key before another became the
// current one.
type switched struct {
	*keyed
	was, now *kms
}

// stored is how many values the installation's key seals in a switched installation: a webhook secret, a database
// server password, tenant b's own key settings and tenant a's two key versions.
const stored = 5

func newSwitched(t *testing.T) *switched {
	t.Helper()
	k := newKeyed(t)
	was, now := &kms{name: "awskms:was"}, &kms{name: "azurekv:now"}
	k.ring = secrets.NewRing(was)
	k.st, k.tk = k.replica(k.ring)
	store.AllowHTTPWebhooks = true
	t.Cleanup(func() { store.AllowHTTPWebhooks = false })
	k.enableDevflow(k.a)
	k.seal(k.a, "tenant secret", "r")
	if _, err := k.tk.Rotate(ctx, k.opA, k.a); err != nil {
		t.Fatal(err)
	}
	k.seal(k.b, "b secret", "r")
	if err := k.tk.SetProvider(ctx, k.opA, k.b, "transit", "ref", map[string]string{"name": "mine"}); err != nil {
		t.Fatal(err)
	}
	if _, err := k.st.CreateWebhook(ctx, operator, k.ring, "devflow", "http://hooks.example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.st.CreateDBServer(ctx, operator, k.ring, store.NewDBServer{Name: "pg", Host: "db.example.test",
		Port: 5432, AdminUser: "admin", AdminPassword: "pw", SSLMode: "disable"}); err != nil {
		t.Fatal(err)
	}
	return &switched{keyed: k, was: was, now: now}
}

func (s *switched) status(ring *secrets.Ring) store.KeyStatus {
	s.t.Helper()
	st, _ := s.replica(ring)
	out, err := st.KeyStatus(ctx, ring)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

func keyUse(t *testing.T, st store.KeyStatus, id string) store.KeyUse {
	t.Helper()
	i := slices.IndexFunc(st.Keys, func(k store.KeyUse) bool { return k.KeyID == id })
	if i < 0 {
		t.Fatalf("no key %s in %+v", id, st)
	}
	return st.Keys[i]
}

// TestKeyStatus: operators can tell what still needs a previous key, and what no configured key opens.
func TestKeyStatus(t *testing.T) {
	s := newSwitched(t)
	both := secrets.NewRing(s.now, s.was)

	st := s.status(both)
	was := keyUse(t, st, "awskms:was")
	if st.CurrentKey != "azurekv:now" || st.PreviousKeyItems != stored || st.UnopenableItems != 0 ||
		was.Role != store.KeyPrevious || was.Items != stored || was.Removable || was.Error != "" ||
		was.Columns["tenant_key.wrapped"] != 2 || was.Columns["tenant_key_provider.config"] != 1 {
		t.Fatalf("after the switch: %+v", st)
	}

	// the previous key was left out
	st = s.status(secrets.NewRing(s.now))
	if was = keyUse(t, st, "awskms:was"); st.UnopenableItems != stored || was.Role != store.KeyNotConfigured || was.Removable {
		t.Fatalf("without the previous key: %+v", st)
	}

	// configured, but the key service refuses; it is asked once, not once per item
	s.was.set(func() { s.was.refuse = errors.New("access denied"); s.was.unwraps = 0 })
	st = s.status(both)
	if was = keyUse(t, st, "awskms:was"); was.Error == "" || was.Removable || s.was.unwraps != 1 {
		t.Fatalf("refused: %+v after %d calls", st, s.was.unwraps)
	}
	s.was.set(func() { s.was.refuse = nil })

	r, _ := s.replica(both)
	if res, err := r.RewrapSecrets(ctx, both); err != nil || res.Rewrapped != stored || len(res.Failed) != 0 {
		t.Fatalf("rewrap: %+v %v", res, err)
	}
	st = s.status(both)
	was = keyUse(t, st, "awskms:was")
	now := keyUse(t, st, "azurekv:now")
	if st.PreviousKeyItems != 0 || was.Items != 0 || !was.Removable || now.Items != stored || now.Removable || now.Error != "" {
		t.Fatalf("after the rewrap: %+v", st)
	}
	if st = s.status(secrets.NewRing(s.now)); st.UnopenableItems != 0 || len(st.Keys) != 1 {
		t.Fatalf("previous key removed: %+v", st)
	}
}

// TestRewrapKeepsProgress: a run that is cut short keeps what it saved, so a large installation behind slow key
// services still gets there.
func TestRewrapKeepsProgress(t *testing.T) {
	s := newSwitched(t)
	both := secrets.NewRing(s.now, s.was)
	r, _ := s.replica(both)
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	wraps := 0
	s.now.onWrap = func() {
		if wraps++; wraps == 3 {
			cancel()
		}
	}
	res, err := r.RewrapSecrets(run, both)
	if err == nil || res.Rewrapped != 2 {
		t.Fatalf("cut short: %+v %v", res, err)
	}
	if st := s.status(both); st.PreviousKeyItems != stored-2 {
		t.Fatalf("progress lost: %+v", st)
	}
	var audited bool
	if err := operatorRow(s.pool, `SELECT EXISTS (SELECT 1 FROM audit_event WHERE action = 'keys.rewrapped'
		AND data->>'complete' = 'false')`, &audited); err != nil || !audited {
		t.Fatalf("the cut-short run is not audited: %v %v", audited, err)
	}
	if res, err = r.RewrapSecrets(ctx, both); err != nil || res.Rewrapped != stored-2 {
		t.Fatalf("again: %+v %v", res, err)
	}
}

// TestRewrapLeavesRowsChangedMeanwhile: a value replaced while its key service was being called is not overwritten
// with the old one.
func TestRewrapLeavesRowsChangedMeanwhile(t *testing.T) {
	s := newSwitched(t)
	both := secrets.NewRing(s.now, s.was)
	r, _ := s.replica(both)
	replacement := []byte{9, 9, 9}
	done := false
	s.now.onWrap = func() { // the first row wrapped is the database server's password
		if done {
			return
		}
		done = true
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE db_server SET admin_secret = $1`, replacement)
			return err
		})
		if err != nil {
			t.Error(err)
		}
	}
	res, err := r.RewrapSecrets(ctx, both)
	if err != nil || res.Rewrapped != stored-1 {
		t.Fatalf("rewrap: %+v %v", res, err)
	}
	var got []byte
	if err := operatorRow(s.pool, `SELECT admin_secret FROM db_server`, &got); err != nil || !slices.Equal(got, replacement) {
		t.Fatalf("overwritten: %v %v", got, err)
	}
}

// TestEverySealedColumnIsRewrapped: a new column of sealed values must be added to the rewrap, or removing a previous
// key would lose it. A new bytea column goes in one of the two lists.
func TestEverySealedColumnIsRewrapped(t *testing.T) {
	k := newKeyed(t)
	notSealed := []string{
		"app_secret.secret_hash", "invitation.token_hash", "signup_link.token_hash", "idempotency_key.request_hash", "idempotency_key.response",
		"audit_event.prev_hash", "audit_event.hash", "audit_chain.hash", "audit_chain.anchor_hash",
		"audit_redaction.email_hash", "audit_redaction.name_hash", "scim_token.hash", "assistant_action.call_sha256",
		"operator_token.token_hash", "api_key.key_hash",
		// sealed under the tenant's key only (or a plain zip file), never under the installation's
		"tenant_export.bundle", "tenant_export.sha256",
	}
	// views store nothing (the db_server and placement views show service_instance and binding)
	rows, err := k.pool.Query(ctx, `SELECT c.table_name || '.' || c.column_name FROM information_schema.columns c
		JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = 'public' AND c.data_type = 'bytea' AND t.table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(columns) == 0 {
		t.Fatalf("columns: %v %v", columns, err)
	}
	for _, c := range columns {
		if !slices.Contains(store.SealedColumnNames(), c) && !slices.Contains(notSealed, c) {
			t.Errorf("%s: add it to sealedColumns (keyrotation.go) if the key ring seals it", c)
		}
	}
}
