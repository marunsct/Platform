// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/assistant/provider"
)

// The assistant's model configuration (docs/review/2026-11-29-assistant.md §11.4): one row for the installation,
// which only operator scope reads or writes. provider.Apply computes a change; PutAssistantSettings stores it with
// its audit event. The API key in it is sealed with the installation's key ring by provider.Apply and is never read
// back here but as sealed bytes.

const assistantSettingsCols = `enabled, provider, base_url, model, effort, max_output_tokens, refusal_fallback, label,
	level, tenant_default, key_sealed, coalesce(key_fingerprint, ''), coalesce(key_origin, ''), key_set_at, version,
	updated_at, updated_by`

func scanAssistantSettings(row pgx.Row) (provider.Settings, error) {
	var s provider.Settings
	var kind string
	var keySetAt, updatedAt *time.Time
	var updatedBy *uuid.UUID
	err := row.Scan(&s.Enabled, &kind, &s.BaseURL, &s.Model, &s.Effort, &s.MaxOutputTokens, &s.RefusalFallback, &s.Label,
		&s.Level, &s.TenantDefault, &s.KeySealed, &s.KeyFingerprint, &s.KeyOrigin, &keySetAt, &s.Version, &updatedAt,
		&updatedBy)
	s.Kind = provider.Kind(kind)
	if keySetAt != nil {
		s.KeySetAt = keySetAt.UTC()
	}
	if updatedAt != nil {
		s.UpdatedAt = updatedAt.UTC()
	}
	if updatedBy != nil {
		s.UpdatedBy = updatedBy.String()
	}
	return s, mapErr(err)
}

// AssistantSettings returns the stored model configuration. A new installation has one, disabled and empty.
func (s *Store) AssistantSettings(ctx context.Context) (provider.Settings, error) {
	var out provider.Settings
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var err error
		out, err = scanAssistantSettings(tx.QueryRow(ctx, `SELECT `+assistantSettingsCols+` FROM assistant_settings WHERE id = 1`))
		return err
	})
	return out, err
}

// AssistantSettingsVersion is the stored configuration's version, which replicas poll to notice a change.
func (s *Store) AssistantSettingsVersion(ctx context.Context) (int, error) {
	var v int
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT version FROM assistant_settings WHERE id = 1`).Scan(&v))
	})
	return v, err
}

// PutAssistantSettings stores next, which provider.Apply made from the configuration at version prevVersion, and
// records assistant.settings.updated on the installation chain with the changed fields and what happened to the key,
// never a value of it. ErrVersion when the stored configuration is no longer at prevVersion. Changes with no field
// and no key are not stored.
func (s *Store) PutAssistantSettings(ctx context.Context, sc Scope, prevVersion int, next provider.Settings,
	ch provider.Changes) (provider.Settings, error) {
	if len(ch.Fields) == 0 && ch.Key == "" {
		cur, err := s.AssistantSettings(ctx)
		if err == nil && cur.Version != prevVersion {
			return cur, ErrVersion
		}
		return cur, err
	}
	if next.Version <= prevVersion {
		return provider.Settings{}, invalid("the new configuration's version must be after %d", prevVersion)
	}
	if (len(next.KeySealed) == 0) != (next.KeyOrigin == "") {
		return provider.Settings{}, invalid("a sealed key needs the origin it was entered for")
	}
	sc.Operator = true
	var out provider.Settings
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		var updatedBy any
		if next.UpdatedBy != "" {
			updatedBy = next.UpdatedBy
		}
		var keySetAt, updatedAt any
		if !next.KeySetAt.IsZero() {
			keySetAt = next.KeySetAt
		}
		if !next.UpdatedAt.IsZero() {
			updatedAt = next.UpdatedAt
		}
		var err error
		out, err = scanAssistantSettings(tx.QueryRow(ctx, `UPDATE assistant_settings SET enabled = $2, provider = $3,
			base_url = $4, model = $5, effort = $6, max_output_tokens = $7, refusal_fallback = $8, label = $9, level = $10,
			tenant_default = $11, key_sealed = $12, key_fingerprint = nullif($13, ''), key_origin = nullif($14, ''),
			key_set_at = $15, updated_at = coalesce($16, now()), updated_by = $17::uuid, version = $18
			WHERE id = 1 AND version = $1 RETURNING `+assistantSettingsCols,
			prevVersion, next.Enabled, string(next.Kind), next.BaseURL, next.Model, next.Effort, next.MaxOutputTokens,
			next.RefusalFallback, next.Label, next.Level, next.TenantDefault, next.KeySealed, next.KeyFingerprint,
			next.KeyOrigin, keySetAt, updatedAt, updatedBy, next.Version))
		if errors.Is(err, ErrNotFound) {
			return ErrVersion
		}
		if err != nil {
			return err
		}
		data := map[string]any{"fields": nonNilSlice(ch.Fields), "version": out.Version}
		if ch.Key != "" {
			data["key"] = ch.Key
		}
		return audit(ctx, tx, uuid.Nil, "assistant.settings.updated", "installation/assistant", data)
	})
	return out, err
}
