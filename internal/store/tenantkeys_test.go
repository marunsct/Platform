// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// kms is a tenant's own key service. It "wraps" by prefixing a name and a hash of the associated data.
type kms struct {
	mu      sync.Mutex
	name    string
	refuse  error  // answer to every call
	garble  bool   // unwrap returns something else
	onWrap  func() // runs before a wrap of a tenant key (not the probe)
	wraps   int
	unwraps int
}

func (k *kms) ID() string { return k.name }

func (k *kms) Wrap(_ context.Context, key, aad []byte) ([]byte, error) {
	k.mu.Lock()
	hook, refuse := k.onWrap, k.refuse
	k.wraps++
	k.mu.Unlock()
	if refuse != nil {
		return nil, refuse
	}
	if hook != nil && string(aad) != "probe" {
		hook()
	}
	sum := sha256.Sum256(aad)
	return slices.Concat([]byte(k.name), sum[:], key), nil
}

func (k *kms) Unwrap(_ context.Context, wrapped, aad []byte) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.unwraps++
	if k.refuse != nil {
		return nil, k.refuse
	}
	sum := sha256.Sum256(aad)
	rest, ok := bytes.CutPrefix(wrapped, slices.Concat([]byte(k.name), sum[:]))
	if !ok {
		return nil, errors.New("not wrapped by this key for this use")
	}
	if k.garble {
		return []byte("something else"), nil
	}
	return rest, nil
}

func (k *kms) set(f func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	f()
}

func kek(t *testing.T, b byte) *secrets.Local {
	t.Helper()
	l, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// keyed is a store with tenant keys on and two tenants; keys maps a provider's "name" setting to a fake key service.
type keyed struct {
	t         *testing.T
	st        *store.Store
	pool      *pgxpool.Pool
	ring      *secrets.Ring
	tk        *store.TenantKeys
	kms       map[string]*kms
	a, b      uuid.UUID
	owner     uuid.UUID
	opA       store.Scope
	customers store.CustomerWrapper
}

const cacheTTL = time.Hour // long, so only what the code forgets leaves the cache

func newKeyed(t *testing.T) *keyed {
	t.Helper()
	pool := testdb.New(t)
	k := &keyed{t: t, pool: pool, st: store.New(pool), ring: secrets.NewRing(kek(t, 1)),
		kms: map[string]*kms{"mine": {name: "mine"}, "next": {name: "next"}}}
	k.customers = func(_ string, cfg map[string]string) (secrets.Wrapper, error) {
		if w, ok := k.kms[cfg["name"]]; ok {
			return w, nil
		}
		return nil, errors.New("no such key")
	}
	k.tk = k.st.EnableTenantKeys(k.ring, k.customers, cacheTTL)
	k.owner = user(t, k.st, "a@acme.test")
	k.a = tenant(t, k.st, k.owner, "acme").ID
	k.b = tenant(t, k.st, k.owner, "globex").ID
	k.opA = store.Scope{Operator: true}
	return k
}

// replica is another maturad on the same database, with an empty cache.
func (k *keyed) replica(ring *secrets.Ring) (*store.Store, *store.TenantKeys) {
	st := store.New(k.pool)
	return st, st.EnableTenantKeys(ring, k.customers, cacheTTL)
}

func (k *keyed) seal(tid uuid.UUID, plain, aad string) []byte {
	k.t.Helper()
	ct, err := k.st.ForTenant(k.ring, tid).Seal([]byte(plain), aad)
	if err != nil {
		k.t.Fatal(err)
	}
	return ct
}

func (k *keyed) opens(ring *secrets.Ring, ct []byte, plain, aad string) {
	k.t.Helper()
	got, err := ring.Open(ct, aad)
	if err != nil || string(got) != plain {
		k.t.Fatalf("open %q: %q %v", aad, got, err)
	}
}

// versions are the tenant's keys, newest first, as version:status:sealed-by.
func (k *keyed) versions(tid uuid.UUID) string {
	k.t.Helper()
	info, err := k.tk.Info(ctx, k.opA, tid)
	if err != nil {
		k.t.Fatal(err)
	}
	var out []string
	for _, v := range info.Versions {
		out = append(out, strings.Join([]string{string(rune('0' + v.Version)), v.Status, v.SealedBy}, ":"))
	}
	return strings.Join(out, " ")
}

// TestTenantSealing: a tenant's secret is sealed under the tenant's own key, opens only for the row it was sealed
// for, and cannot be passed off as another tenant's.
func TestTenantSealing(t *testing.T) {
	k := newKeyed(t)
	if k.versions(k.a) != "" {
		t.Fatalf("a key before it is needed: %s", k.versions(k.a))
	}
	var wg sync.WaitGroup
	sealed := make([][]byte, 12)
	for i := range sealed {
		_, tk := k.st, k.tk
		if i%2 == 1 { // two replicas race to make the first key
			_, tk = k.replica(secrets.NewRing(kek(t, 1)))
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ct, err := tk.Seal(ctx, k.a, []byte("s3cret"), "row:1")
			if err != nil {
				t.Error(err)
			}
			sealed[i] = ct
		}()
	}
	wg.Wait()
	if v := k.versions(k.a); v != "1:active:installation" {
		t.Fatalf("keys after concurrent first use: %s", v)
	}
	for _, ct := range sealed {
		k.opens(k.ring, ct, "s3cret", "row:1")
		if tid, v, ok := store.TenantOf(ct); !ok || tid != k.a || v != 1 || bytes.Contains(ct, []byte("s3cret")) {
			t.Fatalf("ciphertext: %s %d %v", tid, v, ok)
		}
	}
	other := k.seal(k.b, "s3cret", "row:1")
	spliced := slices.Clone(sealed[0])
	copy(spliced[1:17], k.b[:]) // claim it is B's
	tampered := slices.Clone(sealed[0])
	tampered[len(tampered)-1] ^= 1
	unknown := slices.Clone(sealed[0])
	unknown[20] = 9 // a version that was never made
	for name, c := range map[string]struct {
		ct  []byte
		aad string
	}{"another row": {sealed[0], "row:2"}, "another tenant": {spliced, "row:1"}, "changed": {tampered, "row:1"},
		"unknown version": {unknown, "row:1"}, "short": {sealed[0][:40], "row:1"}} {
		if got, err := k.ring.Open(c.ct, c.aad); err == nil {
			t.Errorf("%s opened: %q", name, got)
		}
	}
	if _, err := k.tk.OpenTenant(ctx, []byte("not sealed"), "row:1"); err == nil {
		t.Error("opened something that is not a tenant secret")
	}
	k.opens(k.ring, other, "s3cret", "row:1")

	// without tenant keys, or without a tenant, the installation's key is used
	plain := store.New(k.pool)
	for _, ct := range [][]byte{
		func() []byte { c, _ := plain.ForTenant(k.ring, k.a).Seal([]byte("x"), "r"); return c }(),
		k.seal(uuid.Nil, "x", "r"),
	} {
		if _, _, ok := store.TenantOf(ct); ok || len(ct) == 0 {
			t.Fatalf("sealed under a tenant key: %x", ct)
		}
		k.opens(k.ring, ct, "x", "r")
	}
	if f := k.st.ForTenant(k.ring, k.a).Fingerprint([]byte("x")); f != k.ring.Fingerprint([]byte("x")) {
		t.Error("fingerprints differ")
	}
}

// TestTenantKeyRotation: a new version seals what comes next; what earlier versions sealed still opens, on every
// replica, and the other tenant is untouched.
func TestTenantKeyRotation(t *testing.T) {
	k := newKeyed(t)
	k.seal(k.b, "b", "r")
	v, err := k.tk.Rotate(ctx, k.opA, k.a) // rotating before the first use makes version 1
	if err != nil || v != 1 {
		t.Fatalf("first: %d %v", v, err)
	}
	old := k.seal(k.a, "old", "r")
	if v, err = k.tk.Rotate(ctx, k.opA, k.a); err != nil || v != 2 {
		t.Fatalf("second: %d %v", v, err)
	}
	newer := k.seal(k.a, "new", "r")
	if _, v, _ := store.TenantOf(newer); v != 2 {
		t.Fatalf("sealed under version %d", v)
	}
	if got := k.versions(k.a); got != "2:active:installation 1:retired:installation" || k.versions(k.b) != "1:active:installation" {
		t.Fatalf("a: %s, b: %s", got, k.versions(k.b))
	}
	ring := secrets.NewRing(kek(t, 1))
	k.replica(ring)
	k.opens(ring, old, "old", "r")
	k.opens(ring, newer, "new", "r")
}

// TestCustomerKey (BYOK): every live version moves under the tenant's own key; without that key nothing opens, and
// the caller is not told what the key service said; removing it moves the versions back.
func TestCustomerKey(t *testing.T) {
	k := newKeyed(t)
	mine := k.kms["mine"]
	first := k.seal(k.a, "first", "r")
	if _, err := k.tk.Rotate(ctx, k.opA, k.a); err != nil {
		t.Fatal(err)
	}
	set := func(name string) error {
		return k.tk.SetProvider(ctx, k.opA, k.a, "transit", "ref-"+name, map[string]string{"name": name, "token": "very-secret"})
	}
	if err := set("mine"); err != nil {
		t.Fatal(err)
	}
	if got := k.versions(k.a); got != "2:active:customer 1:retired:customer" {
		t.Fatalf("keys: %s", got)
	}
	info, err := k.tk.Info(ctx, k.opA, k.a)
	if err != nil || info.Provider == nil || info.Provider.KeyRef != "ref-mine" || info.Provider.Provider != "transit" {
		t.Fatalf("info: %+v %v", info, err)
	}
	var config []byte
	if err := operatorRow(k.pool, `SELECT config FROM tenant_key_provider`, &config); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(config, []byte("very-secret")) {
		t.Fatal("the key service's token is stored in clear text")
	}
	if v, err := k.tk.Rotate(ctx, k.opA, k.a); err != nil || v != 3 {
		t.Fatalf("rotate under the tenant's key: %d %v", v, err)
	}
	third := k.seal(k.a, "third", "r")
	if got := k.versions(k.a); !strings.HasPrefix(got, "3:active:customer") {
		t.Fatalf("keys: %s", got)
	}

	// the tenant revokes the key at its service: a replica that has to ask can open nothing of this tenant
	other := k.seal(k.b, "b", "r")
	mine.set(func() { mine.refuse = errors.New("403 from kms.internal: token revoked") })
	ring := secrets.NewRing(kek(t, 1))
	_, tk2 := k.replica(ring)
	for _, ct := range [][]byte{first, third} {
		_, err := ring.Open(ct, "r")
		var unavailable *store.TenantKeyUnavailableError
		if !errors.As(err, &unavailable) || strings.Contains(err.Error(), "kms.internal") ||
			!strings.Contains(unavailable.Unwrap().Error(), "kms.internal") {
			t.Fatalf("open with the key revoked: %v", err)
		}
	}
	k.opens(ring, other, "b", "r")
	// nor rotate it, or move it away from the revoked key
	if _, err := tk2.Rotate(ctx, k.opA, k.a); !errors.As(err, new(*store.TenantKeyUnavailableError)) {
		t.Fatalf("rotate: %v", err)
	}
	if err := tk2.ClearProvider(ctx, k.opA, k.a); !errors.As(err, new(*store.TenantKeyUnavailableError)) {
		t.Fatalf("clear: %v", err)
	}
	if got := k.versions(k.a); !strings.HasPrefix(got, "3:active:customer 2:retired:customer 1:retired:customer") {
		t.Fatalf("a failed change altered the keys: %s", got)
	}
	// an installation with customer keys turned off cannot use them either
	off := store.New(k.pool)
	offRing := secrets.NewRing(kek(t, 1))
	offKeys := off.EnableTenantKeys(offRing, nil, 0)
	if _, err := offRing.Open(first, "r"); !errors.As(err, new(*store.TenantKeyUnavailableError)) {
		t.Fatalf("customer keys off: %v", err)
	}
	if err := offKeys.SetProvider(ctx, k.opA, k.b, "transit", "x", nil); !isInvalid(err) {
		t.Fatalf("set with customer keys off: %v", err)
	}

	// the key is back; moving to another of the tenant's keys unwraps with the old one and wraps with the new
	mine.set(func() { mine.refuse = nil })
	if err := set("next"); err != nil {
		t.Fatal(err)
	}
	mine.set(func() { mine.refuse = errors.New("retired") })
	ring = secrets.NewRing(kek(t, 1))
	k.replica(ring)
	k.opens(ring, first, "first", "r")

	if err := k.tk.ClearProvider(ctx, k.opA, k.a); err != nil {
		t.Fatal(err)
	}
	if got := k.versions(k.a); got != "3:active:installation 2:retired:installation 1:retired:installation" {
		t.Fatalf("keys: %s", got)
	}
	k.kms["next"].set(func() { k.kms["next"].refuse = errors.New("gone") })
	ring = secrets.NewRing(kek(t, 1))
	k.replica(ring)
	k.opens(ring, first, "first", "r")
	k.opens(ring, third, "third", "r")
	if err := k.tk.ClearProvider(ctx, k.opA, k.a); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("clearing nothing: %v", err)
	}
}

func operatorRow(pool *pgxpool.Pool, sql string, dest ...any) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		return err
	}
	return tx.QueryRow(ctx, sql).Scan(dest...)
}

// TestCustomerKeyThatDoesNotWork: settings that do not wrap and unwrap are refused and change nothing.
func TestCustomerKeyThatDoesNotWork(t *testing.T) {
	k := newKeyed(t)
	ct := k.seal(k.a, "x", "r")
	mine := k.kms["mine"]
	for name, c := range map[string]struct {
		prepare func()
		key     string
	}{
		"unknown settings": {func() {}, "nobody's"},
		"refuses":          {func() { mine.refuse = errors.New("denied by kms.internal") }, "mine"},
		"gives back other": {func() { mine.refuse, mine.garble = nil, true }, "mine"},
	} {
		mine.set(c.prepare)
		err := k.tk.SetProvider(ctx, k.opA, k.a, "transit", "ref", map[string]string{"name": c.key})
		if !isInvalid(err) || strings.Contains(err.Error(), "kms.internal") {
			t.Errorf("%s: %v", name, err)
		}
		if got := k.versions(k.a); got != "1:active:installation" {
			t.Fatalf("%s changed the keys: %s", name, got)
		}
	}
	k.opens(k.ring, ct, "x", "r")
}

// TestKeysChangedWhileCallingTheKeyService: a rotation that lands while the tenant's key service is being called is
// not lost: the change starts again, and gives up with a conflict if the keys will not hold still.
func TestKeysChangedWhileCallingTheKeyService(t *testing.T) {
	k := newKeyed(t)
	old := k.seal(k.a, "x", "r")
	_, other := k.replica(secrets.NewRing(kek(t, 1)))
	mine := k.kms["mine"]
	rotate := func() {
		if _, err := other.Rotate(ctx, k.opA, k.a); err != nil {
			t.Error(err)
		}
	}
	var once sync.Once
	mine.set(func() { mine.onWrap = func() { once.Do(rotate) } })
	if err := k.tk.SetProvider(ctx, k.opA, k.a, "transit", "ref", map[string]string{"name": "mine"}); err != nil {
		t.Fatal(err)
	}
	if got := k.versions(k.a); got != "2:active:customer 1:retired:customer" {
		t.Fatalf("the version made meanwhile was left behind: %s", got)
	}
	k.opens(k.ring, old, "x", "r")

	// every attempt overtaken: a conflict, with the keys whole
	moves := 0
	mine.set(func() { mine.onWrap = nil })
	next := k.kms["next"]
	next.set(func() {
		next.onWrap = func() {
			moves++
			mine.set(func() { mine.onWrap = nil })
			rotate()
		}
	})
	err := k.tk.SetProvider(ctx, k.opA, k.a, "transit", "ref", map[string]string{"name": "next"})
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("always overtaken: %v after %d", err, moves)
	}
	info, err := k.tk.Info(ctx, k.opA, k.a)
	if err != nil || info.Provider.KeyRef != "ref" {
		t.Fatalf("info: %+v %v", info, err)
	}
	ring := secrets.NewRing(kek(t, 1))
	k.replica(ring)
	k.opens(ring, old, "x", "r")
}

func (k *keyed) enableDevflow(tid uuid.UUID) store.App {
	k.t.Helper()
	app, _, err := k.st.ApplyApp(ctx, operator, devflow)
	if err != nil {
		k.t.Fatal(err)
	}
	if _, err := k.st.EnableApp(ctx, operator, tid, app.Slug); err != nil {
		k.t.Fatal(err)
	}
	return app
}

// TestDataKeys: an app gets a data key only for a tenant that enabled it, and only that app, for that tenant, opens
// it again.
func TestDataKeys(t *testing.T) {
	k := newKeyed(t)
	app := k.enableDevflow(k.a)
	manifest := devflow
	manifest.Slug, manifest.Name, manifest.Auth.PublicClient = "notes", "Notes", true
	notes, _, err := k.st.ApplyApp(ctx, operator, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.tk.NewDataKey(ctx, app, k.b); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("not enabled: %v", err)
	}
	d, err := k.tk.NewDataKey(ctx, app, k.a)
	if err != nil || len(d.Plaintext) != 32 || d.Version != 1 || bytes.Contains(d.Wrapped, d.Plaintext) {
		t.Fatalf("%+v %v", d, err)
	}
	got, err := k.tk.UnwrapDataKey(ctx, app, k.a, d.Wrapped)
	if err != nil || !bytes.Equal(got, d.Plaintext) {
		t.Fatalf("unwrap: %v", err)
	}
	second, err := k.tk.NewDataKey(ctx, app, k.a)
	if err != nil || bytes.Equal(second.Plaintext, d.Plaintext) {
		t.Fatalf("data keys repeat: %v", err)
	}
	if _, err := k.st.EnableApp(ctx, operator, k.a, "notes"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.st.EnableApp(ctx, operator, k.b, app.Slug); err != nil {
		t.Fatal(err)
	}
	if _, err := k.tk.UnwrapDataKey(ctx, notes, k.a, d.Wrapped); !isInvalid(err) {
		t.Errorf("another app: %v", err)
	}
	if _, err := k.tk.UnwrapDataKey(ctx, app, k.b, d.Wrapped); !isInvalid(err) {
		t.Errorf("another tenant: %v", err)
	}
	if _, err := k.tk.UnwrapDataKey(ctx, app, k.a, []byte("junk")); !isInvalid(err) {
		t.Errorf("junk: %v", err)
	}
	// a data key is not a tenant secret of another purpose
	if _, err := k.tk.UnwrapDataKey(ctx, app, k.a, k.seal(k.a, "webhook secret", "webhook:1")); !isInvalid(err) {
		t.Errorf("another secret of the tenant: %v", err)
	}
	if err := k.st.DisableApp(ctx, operator, k.a, app.Slug); err != nil {
		t.Fatal(err)
	}
	if _, err := k.tk.UnwrapDataKey(ctx, app, k.a, d.Wrapped); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("disabled: %v", err)
	}
}

// TestDeletedTenantKeysAreDestroyed: once a tenant is deleted nothing sealed under its keys opens, no key is made for
// it again, and a replica still holding a cached key hands out no data with it.
func TestDeletedTenantKeysAreDestroyed(t *testing.T) {
	for _, used := range []bool{true, false} { // a tenant that never needed a key is shredded too
		k := newKeyed(t)
		app := k.enableDevflow(k.a)
		var d store.DataKey
		var ct []byte
		var err error
		otherRing := secrets.NewRing(kek(t, 1))
		_, other := k.replica(otherRing)
		keep := k.seal(k.b, "b", "r")
		if used {
			if d, err = k.tk.NewDataKey(ctx, app, k.a); err != nil {
				t.Fatal(err)
			}
			ct = k.seal(k.a, "x", "r")
			if _, err := other.UnwrapDataKey(ctx, app, k.a, d.Wrapped); err != nil { // cached there
				t.Fatal(err)
			}
			if err := k.tk.SetProvider(ctx, k.opA, k.a, "transit", "ref", map[string]string{"name": "mine"}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := k.st.ChangeTenantStatus(ctx, operator, k.a, store.TenantAction{Do: "delete"}); err != nil {
			t.Fatal(err)
		}
		if _, err := k.st.PurgeDueTenants(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := k.st.PlacementDataDeleted(ctx, app, k.a); err != nil {
			t.Fatal(err)
		}
		job, err := k.st.NextPlacementJob(ctx)
		if err == nil {
			err = k.st.PlacementDropped(ctx, job)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) { // app-managed storage is already gone
			t.Fatal(err)
		}
		if n, err := k.st.FinishDeletedTenants(ctx); err != nil || n != 1 {
			t.Fatalf("finish: %d %v", n, err)
		}
		var left, providers int
		if err := operatorRow(k.pool, `SELECT (SELECT count(*) FROM tenant_key WHERE tenant_id = '`+k.a.String()+`'
			AND (wrapped IS NOT NULL OR status <> 'destroyed')), (SELECT count(*) FROM tenant_key_provider)`,
			&left, &providers); err != nil || left != 0 || providers != 0 {
			t.Fatalf("used %v: %d keys and %d providers left (%v)", used, left, providers, err)
		}
		if got := k.versions(k.a); !strings.HasPrefix(got, "1:destroyed:") {
			t.Fatalf("used %v: %s", used, got)
		}
		destroyed := func(what string, err error) {
			t.Helper()
			if !errors.Is(err, store.ErrTenantKeyDestroyed) {
				t.Errorf("used %v: %s: %v", used, what, err)
			}
		}
		_, err = k.tk.Seal(ctx, k.a, []byte("x"), "r")
		destroyed("seal", err)
		_, err = k.tk.Rotate(ctx, k.opA, k.a)
		destroyed("rotate", err)
		destroyed("set a key", k.tk.SetProvider(ctx, k.opA, k.a, "transit", "ref", map[string]string{"name": "mine"}))
		if used {
			_, err = k.ring.Open(ct, "r")
			destroyed("open", err)
			_, err = other.NewDataKey(ctx, app, k.a)
			if err == nil {
				t.Error("a data key for a deleted tenant")
			}
			// the other replica still has the key cached: handing data out rechecks
			_, err = other.UnwrapDataKey(ctx, app, k.a, d.Wrapped)
			destroyed("unwrap on the other replica", err)
		}
		k.opens(k.ring, keep, "b", "r")
	}
}

// TestRewrapSecrets: after the installation's key is replaced and secrets are rewrapped, the old key is not needed
// for anything.
func TestRewrapSecrets(t *testing.T) {
	k := newKeyed(t)
	store.AllowHTTPWebhooks = true
	t.Cleanup(func() { store.AllowHTTPWebhooks = false })
	k.enableDevflow(k.a)
	underTenant := k.seal(k.a, "tenant secret", "r")
	if _, err := k.tk.Rotate(ctx, k.opA, k.a); err != nil {
		t.Fatal(err)
	}
	if _, err := k.tk.Rotate(ctx, k.opA, k.b); err != nil {
		t.Fatal(err)
	}
	if err := k.tk.SetProvider(ctx, k.opA, k.b, "transit", "ref", map[string]string{"name": "mine"}); err != nil {
		t.Fatal(err)
	}
	underCustomer := k.seal(k.b, "b secret", "r")
	hook, err := k.st.CreateWebhook(ctx, operator, k.ring, "devflow", "http://hooks.example.test")
	if err != nil {
		t.Fatal(err)
	}
	server, err := k.st.CreateDBServer(ctx, operator, k.ring, store.NewDBServer{Name: "pg", Host: "db.example.test",
		Port: 5432, AdminUser: "admin", AdminPassword: "pw", SSLMode: "disable"})
	if err != nil {
		t.Fatal(err)
	}

	rotated := secrets.NewRing(kek(t, 2), kek(t, 1))
	st, _ := k.replica(rotated)
	res, err := st.RewrapSecrets(ctx, rotated)
	// the webhook secret, the server password, B's key settings and A's two key versions; B's keys are under its own
	if err != nil || res.Rewrapped != 5 || len(res.Failed) != 0 {
		t.Fatalf("rewrap: %+v %v", res, err)
	}
	if res, err = st.RewrapSecrets(ctx, rotated); err != nil || res.Rewrapped != 0 || res.Unchanged != 5 {
		t.Fatalf("again: %+v %v", res, err)
	}
	only := secrets.NewRing(kek(t, 2))
	st, _ = k.replica(only)
	k.opens(only, underTenant, "tenant secret", "r")
	k.opens(only, underCustomer, "b secret", "r")
	if key, err := st.WebhookKey(ctx, only, hook.ID); err != nil || string(key) != hook.Secret {
		t.Fatalf("webhook secret: %v", err)
	}
	if dsn, err := st.DBServerAdminURL(ctx, operator, only, server.ID); err != nil || !strings.Contains(dsn, "admin:pw@") {
		t.Fatalf("server password: %v", err)
	}

	// a ring without the key that sealed them says what it could not rewrap, and leaves it
	wrong := secrets.NewRing(kek(t, 3))
	st, _ = k.replica(wrong)
	res, err = st.RewrapSecrets(ctx, wrong)
	if err != nil || res.Rewrapped != 0 || res.Failed["webhook_endpoint.secret"] != 1 || res.Failed["db_server.admin_secret"] != 1 ||
		res.Failed["tenant_key.wrapped"] != 2 || res.Failed["tenant_key_provider.config"] != 1 {
		t.Fatalf("without the old key: %+v %v", res, err)
	}
	ring := secrets.NewRing(kek(t, 2))
	k.replica(ring)
	k.opens(ring, underTenant, "tenant secret", "r")
}
