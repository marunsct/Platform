// SPDX-License-Identifier: Apache-2.0

package store

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/secrets"
)

// Rotating or switching the installation's key-encryption key (technical specification §9.1): which keys the stored
// secrets need, and re-sealing them under the current one.

// sealedColumn is a column holding values sealed by the installation's key ring (or, for tenant secrets, under a
// tenant key). Every such column must be listed in sealedColumns: one that is not is neither rewrapped nor counted,
// and is lost when the earlier key is removed.
type sealedColumn struct {
	table, column string
	reported      string // the table's name in reports and errors, when not table
	id            string // SQL naming a row as text
	match         string // SQL finding the row so named ($1)
	order         string // the key the rows are read in the order of
	after         string // SQL finding the rows that follow the one so named ($1) in that order
	where         string // further condition on the rows to read, if any
	aad           string // the associated data is this followed by the row's name, and aadSuffix
	aadSuffix     string
}

func byColumn(table, key, column, aad, suffix string) sealedColumn {
	return sealedColumn{table: table, column: column, id: key + "::text", match: key + " = $1::uuid",
		order: key, after: key + " > $1::uuid", aad: aad, aadSuffix: suffix}
}

var sealedColumns = []sealedColumn{
	byColumn("service_instance", "id", "admin_secret", "db_server:", "").as("db_server"),
	// a value that moves to another column while the columns are read one after another must be read before it moves or
	// after: the column it comes from stands first
	byColumn("binding", "id", "pending_role_secret", "placement:", ":runtime").as("placement"),
	byColumn("binding", "id", "pending_owner_secret", "placement:", ":owner").as("placement"),
	byColumn("binding", "id", "role_secret", "placement:", ":runtime").as("placement"),
	byColumn("binding", "id", "owner_role_secret", "placement:", ":owner").as("placement"),
	byColumn("webhook_endpoint", "id", "secret", "webhook:", ""),
	// the secret a rotation replaced, while it still signs (it was moved from secret, so it has the same data)
	{table: "webhook_endpoint", column: "previous_secret", id: "id::text", match: "id = $1::uuid",
		order: "id", after: "id > $1::uuid", where: "previous_secret_expires_at > now()", aad: "webhook:"},
	byColumn("audit_sink", "id", "secret", "audit_sink:", ""),
	// the read-only (or delete) login an operator registered for an app's own database (ADR 0012 §7.1)
	byColumn("app_data_login", "id", "secret", "app_data_login:", ""),
	byColumn("tenant_sso", "tenant_id", "client_secret", "tenant_sso:", ""),
	byColumn("tenant_key_provider", "tenant_id", "config", "tenant_key_provider:", ""),
	byColumn("signup_link", "id", "sealed_code", "signup_link:", ""),
	// the keys launch tickets are signed with (launchchoice.go)
	byColumn("launch_key", "id", "secret", "launch_key:", ""),
	// the assistant's conversations, sealed under the organisation's key, or the installation's when tenant keys are
	// off (docs/review/2026-11-29-assistant.md §8.2)
	byColumn("assistant_conversation", "id", "title_sealed", "assistant_conversation:", ""),
	byColumn("assistant_message", "id", "content_sealed", "assistant_message:", ""),
	byColumn("assistant_message", "id", "choices_sealed", "assistant_message:", ":choices"),
	byColumn("assistant_action", "id", "body_sealed", "assistant_action:", ":body"),
	byColumn("assistant_action", "id", "card_sealed", "assistant_action:", ":card"),
	// the model provider's API key, under the installation's key only and bound to the endpoint it was entered for
	// (provider.KeyAAD): the row is named by that origin
	{table: "assistant_settings", column: "key_sealed", id: "key_origin", match: "id = 1 AND key_origin = $1",
		order: "key_origin", after: "key_origin > $1",
		aad: "assistant_settings:api_key:"},
	// tenant keys sealed by the tenant's own key (BYOK) are not the installation's to open
	{table: "tenant_key", column: "wrapped", id: "tenant_id::text || ':' || version",
		match: "tenant_id = split_part($1, ':', 1)::uuid AND version = split_part($1, ':', 2)::int",
		order: "tenant_id, version", after: "(tenant_id, version) > (split_part($1, ':', 1)::uuid, split_part($1, ':', 2)::int)",
		where: "sealed_by = 'installation' AND status <> 'destroyed'", aad: "tenant_key:"},
}

// as keeps the name a column was reported under before its table was renamed (ADR 0010); the associated data keeps
// the old name too, since stored values carry it.
func (c sealedColumn) as(name string) sealedColumn {
	c.reported = name
	return c
}

type sealedItem struct {
	col *sealedColumn
	row string
	ct  []byte
}

func (it sealedItem) name() string {
	return cmp.Or(it.col.reported, it.col.table) + "." + it.col.column
}
func (it sealedItem) aad() string { return it.col.aad + it.row + it.col.aadSuffix }

// sealedPage is how many sealed values are read at a time.
const sealedPage = 1000

// underTenantKey is the condition of a value sealed under a tenant key: the installation's keys do not open it.
func (c sealedColumn) underTenantKey() string {
	return fmt.Sprintf(`substr(%s, 1, 1) = '\x%02x'::bytea`, c.column, secrets.TenantVersion)
}

// from is the table and the condition of the rows that hold a value.
func (c sealedColumn) from() string {
	q := fmt.Sprintf(`FROM %s WHERE %s IS NOT NULL`, c.table, c.column)
	if c.where != "" {
		q += " AND " + c.where
	}
	return q
}

// eachSealed calls fn with every stored value the installation's keys seal, until fn fails. It reads a page of rows at a
// time and has no transaction open meanwhile. A page counts the values under tenant keys too, though they stay in the
// database, so that none takes long to find.
func (s *Store) eachSealed(ctx context.Context, fn func(sealedItem) error) error {
	for i := range sealedColumns {
		c := &sealedColumns[i]
		for last, more := []any{}, true; more; {
			q := fmt.Sprintf(`SELECT %s AS sealed_row, CASE WHEN NOT %s THEN %s END %s`, c.id, c.underTenantKey(), c.column, c.from())
			if len(last) > 0 {
				q += " AND " + c.after
			}
			q += fmt.Sprintf(` ORDER BY %s LIMIT %d`, c.order, sealedPage)
			var page []sealedItem
			if err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
				if err := inKeyOrder(ctx, tx); err != nil {
					return err
				}
				rows, err := tx.Query(ctx, q, last...)
				if err != nil {
					return err
				}
				page, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (sealedItem, error) {
					it := sealedItem{col: c}
					err := r.Scan(&it.row, &it.ct)
					return it, err
				})
				return err
			}); err != nil {
				return err
			}
			for _, it := range page {
				if it.ct == nil {
					continue
				}
				if err := fn(it); err != nil {
					return err
				}
			}
			if more = len(page) == sealedPage; more {
				last = []any{page[len(page)-1].row}
			}
		}
	}
	return nil
}

// countSealed counts the stored sealed values, and those of them under tenant keys.
func (s *Store) countSealed(ctx context.Context) (all, tenants int, err error) {
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		all, tenants = 0, 0
		for _, c := range sealedColumns {
			var n, under int
			if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*), count(*) FILTER (WHERE %s) %s`, c.underTenantKey(),
				c.from())).Scan(&n, &under); err != nil {
				return err
			}
			all, tenants = all+n, tenants+under
		}
		return nil
	})
	return all, tenants, err
}

// The roles a key has in KeyStatus.
const (
	KeyCurrent       = "current"
	KeyPrevious      = "previous"
	KeyNotConfigured = "not-configured"
)

// KeyStatus says which of the installation's keys the stored secrets need.
type KeyStatus struct {
	CurrentKey       string   `json:"current_key"`
	Keys             []KeyUse `json:"keys"`
	PreviousKeyItems int      `json:"previous_key_items"` // stored items that still need a previous key
	UnopenableItems  int      `json:"unopenable_items"`   // stored items naming a key that is not configured
}

// KeyUse is one key and the stored items sealed under it.
type KeyUse struct {
	KeyID   string         `json:"key_id"`
	Role    string         `json:"role"`
	Items   int            `json:"items"`
	Columns map[string]int `json:"columns"`
	// Removable: a previous key that no stored item needs.
	Removable bool `json:"removable"`
	// Error is why a stored item sealed under this configured key did not open (one per column is tried).
	Error string `json:"error,omitempty"`
}

// KeyStatus counts the stored items by the key that sealed them and tries to open one of each column under each
// configured key, so that a key that is configured but does not work is reported too. Secrets sealed under tenant keys
// need no installation key of their own (their tenant keys are counted), nor do tenant keys sealed by a tenant's own
// key. The previous keys listed are those the ring holds.
func (s *Store) KeyStatus(ctx context.Context, ring *secrets.Ring) (KeyStatus, error) {
	current := ring.Primary().ID()
	out := KeyStatus{CurrentKey: current, Keys: []KeyUse{}}
	type use struct{ id, role string }
	at := map[use]int{}
	entry := func(id, role string) *KeyUse {
		i, ok := at[use{id, role}]
		if !ok {
			i = len(out.Keys)
			at[use{id, role}] = i
			out.Keys = append(out.Keys, KeyUse{KeyID: id, Role: role, Columns: map[string]int{}})
		}
		return &out.Keys[i]
	}
	entry(current, KeyCurrent)
	for _, id := range ring.KeyIDs() {
		if id != current || ring.Shared() {
			entry(id, KeyPrevious)
		}
	}
	tried := map[string]bool{}
	err := s.eachSealed(ctx, func(it sealedItem) error {
		id := secrets.KeyID(it.ct)
		role := KeyPrevious
		if _, ok := ring.Wrapper(id); !ok {
			role = KeyNotConfigured
		} else if id == current && (!ring.Shared() || underPrimary(ctx, ring, it)) {
			role = KeyCurrent
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		k := entry(id, role)
		k.Items++
		k.Columns[it.name()]++
		switch role {
		case KeyNotConfigured:
			out.UnopenableItems++
			return nil
		case KeyPrevious:
			out.PreviousKeyItems++
		}
		// a key that failed once is not tried again: an unreachable key service would cost its time-out every time
		if sample := role + " " + id + " " + it.name(); k.Error == "" && !tried[sample] {
			tried[sample] = true
			if _, err := ring.OpenContext(ctx, it.ct, it.aad()); err != nil {
				k.Error = it.name() + " " + it.row + ": " + err.Error()
			}
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	for i := range out.Keys {
		out.Keys[i].Removable = out.Keys[i].Role == KeyPrevious && out.Keys[i].Items == 0
	}
	return out, ctx.Err()
}

func underPrimary(ctx context.Context, ring *secrets.Ring, it sealedItem) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return ring.UnderPrimary(ctx, it.ct, it.aad())
}

// RewrapResult counts what RewrapSecrets changed.
type RewrapResult struct {
	Rewrapped int            `json:"rewrapped"`
	Unchanged int            `json:"unchanged"`
	Failed    map[string]int `json:"failed"`
	// Errors says why the first few failures happened, for the log.
	Errors []string `json:"-"`
}

// RewrapSecrets re-seals every stored secret and installation-sealed tenant key under the ring's primary key, so
// earlier key-encryption keys can be removed from the configuration. Secrets sealed under tenant keys are left as
// they are (their tenant keys are rewrapped). Key services are called with no transaction open and each row is saved on
// its own, only if it still holds what was read: a run that is cut short keeps its progress and can be repeated, and a
// row changed meanwhile (a new password, a destroyed or moved tenant key) is left as it now is. progress, when given and
// not nil, is told how many of the secrets are done before each one and at the end.
func (s *Store) RewrapSecrets(ctx context.Context, ring *secrets.Ring, progress ...func(done, total int)) (RewrapResult, error) {
	res := RewrapResult{Failed: map[string]int{}}
	ctx = LongWork(ctx)
	total, tenants, err := s.countSealed(ctx)
	if err != nil {
		return res, err
	}
	tell := func(done int) {
		for _, p := range progress {
			if p != nil {
				p(done, max(done, total)) // values stored since the count
			}
		}
	}
	handled := tenants // what is sealed under tenant keys needs nothing
	res.Unchanged = tenants
	defer func() { tell(handled) }()
	err = s.eachSealed(ctx, func(it sealedItem) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		tell(handled)
		out, changed, rerr := ring.Rewrap(it.ct, it.aad())
		switch {
		case rerr != nil:
			res.Failed[it.name()]++
			if len(res.Errors) < 20 {
				res.Errors = append(res.Errors, it.name()+" "+it.row+": "+rerr.Error())
			}
		case !changed:
			res.Unchanged++
		default:
			c := it.col
			var saved int64
			if err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = $2 WHERE %s AND %s = $3`, c.table, c.column,
					c.match, c.column), it.row, out, it.ct)
				saved = tag.RowsAffected()
				return err
			}); err != nil {
				return err
			}
			res.Rewrapped += int(saved)
		}
		handled++
		return nil
	})
	// recorded even when the run was cut short: what it saved stays saved
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	aerr := s.tx(actx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return audit(actx, tx, uuid.Nil, "keys.rewrapped", "installation/keys",
			map[string]any{"rewrapped": res.Rewrapped, "unchanged": res.Unchanged, "failed": res.Failed,
				"key": ring.Primary().ID(), "complete": err == nil})
	})
	if err == nil {
		err = aerr
	}
	return res, err
}
