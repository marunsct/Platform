// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Settings is the assistant's model configuration as maturad stores it: one row for the installation, set on the
// model configuration page (Installation › Assistant, §11.4). The API key is stored only sealed, with the
// installation's key, and bound to the endpoint it was entered for; it is never returned, logged or shown again.
type Settings struct {
	Enabled bool `json:"enabled"`
	Kind    Kind `json:"provider"`
	// BaseURL as the operator typed it; empty for the provider's public endpoint.
	BaseURL         string `json:"base_url"`
	Model           string `json:"model"`
	Effort          string `json:"effort"`
	MaxOutputTokens int    `json:"max_output_tokens"`
	RefusalFallback *bool  `json:"refusal_fallback"`
	// Label is the sentence users see about where answers come from ("Model: Llama, running on this
	// installation"); required to turn the assistant on.
	Label string `json:"label"`
	// Level is answers, read or all (section 5.2).
	Level string `json:"level"`
	// TenantDefault is on, off, or empty: on for a model on a non-public address, off otherwise (owner decision A2).
	TenantDefault string `json:"tenant_default"`

	// KeySealed is the API key sealed with the installation's key under KeyAAD(KeyOrigin). Never serialised.
	KeySealed []byte `json:"-"`
	// KeyFingerprint identifies the key on the page without revealing it.
	KeyFingerprint string `json:"key_fingerprint,omitempty"`
	// KeyOrigin is the endpoint origin the key was entered for (scheme://host:port).
	KeyOrigin string    `json:"-"`
	KeySetAt  time.Time `json:"key_set_at,omitzero"`

	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
	UpdatedBy string    `json:"updated_by,omitempty"`
}

// Levels of the assistant.
var Levels = []string{"answers", "read", "all"}

// Sealer seals the key with the installation's key; *secrets.Ring and secrets.KeyManager are Sealers.
type Sealer interface {
	Seal(plaintext []byte, aad string) ([]byte, error)
	Open(ciphertext []byte, aad string) ([]byte, error)
	Fingerprint(plaintext []byte) string
}

// KeyAAD binds a sealed key to the row and to the endpoint origin it was entered for: a key sealed for one origin
// does not open for another, even if the stored base URL were changed behind maturad's back.
func KeyAAD(origin string) string { return "assistant_settings:api_key:" + origin }

// ErrKeyElsewhere: the stored key was entered for another endpoint.
var ErrKeyElsewhere = errors.New("the stored API key was entered for another address: enter it again")

func (s Settings) endpoint() string {
	return Config{Kind: s.Kind, BaseURL: s.BaseURL}.Endpoint()
}

// Config opens the key and builds the adapters' configuration. A key bound to another origin is not used.
func (s Settings) Config(sealer Sealer) (Config, error) {
	c := Config{Kind: s.Kind, BaseURL: s.BaseURL, Model: s.Model, Effort: s.Effort, MaxOutputTokens: s.MaxOutputTokens,
		RefusalFallback: s.RefusalFallback}
	if len(s.KeySealed) > 0 {
		origin := Origin(s.endpoint())
		if s.KeyOrigin != origin {
			return Config{}, ErrKeyElsewhere
		}
		key, err := sealer.Open(s.KeySealed, KeyAAD(origin))
		if err != nil {
			return Config{}, fmt.Errorf("opening the assistant's API key: %w", err)
		}
		c.APIKey = NewSecret(string(key))
	}
	return c.WithDefaults(), nil
}

// Update is a change from the model configuration page: nil fields stay as they are. APIKey is write-only.
type Update struct {
	Enabled         *bool   `json:"enabled"`
	Kind            *Kind   `json:"provider"`
	BaseURL         *string `json:"base_url"`
	Model           *string `json:"model"`
	Effort          *string `json:"effort"`
	MaxOutputTokens *int    `json:"max_output_tokens"`
	RefusalFallback *bool   `json:"refusal_fallback"`
	Label           *string `json:"label"`
	Level           *string `json:"level"`
	TenantDefault   *string `json:"tenant_default"`
	// APIKey replaces the key. It is never returned.
	APIKey *Secret `json:"-"`
	// RemoveKey removes the stored key.
	RemoveKey bool `json:"remove_api_key"`
}

// Changes says what an Apply changed, for the audit event: field names, and what happened to the key, never a
// value of it.
type Changes struct {
	Fields []string `json:"fields"`
	// Key is "", "set", "replaced", "removed" or "dropped" (the provider or address changed and no new key came).
	Key string `json:"key,omitempty"`
}

// Apply returns prev with u applied, the key sealed, and the rules of §11.4 enforced: a key goes with the endpoint
// it was entered for, so changing the provider or the base URL's origin without a new key drops the stored key; an
// enabled configuration must validate in full. Apply does not touch the network.
func Apply(prev Settings, u Update, sealer Sealer, o ValidateOptions, now time.Time, by string) (Settings, Changes, error) {
	next := prev
	var ch Changes
	set := func(name string, changed bool) {
		if changed {
			ch.Fields = append(ch.Fields, name)
		}
	}
	if u.Enabled != nil {
		set("enabled", next.Enabled != *u.Enabled)
		next.Enabled = *u.Enabled
	}
	if u.Kind != nil {
		k := Kind(strings.TrimSpace(string(*u.Kind)))
		set("provider", next.Kind != k)
		next.Kind = k
	}
	if u.BaseURL != nil {
		v := strings.TrimSpace(*u.BaseURL)
		set("base_url", next.BaseURL != v)
		next.BaseURL = v
	}
	if u.Model != nil {
		v := strings.TrimSpace(*u.Model)
		set("model", next.Model != v)
		next.Model = v
	}
	if u.Effort != nil {
		v := strings.TrimSpace(*u.Effort)
		set("effort", next.Effort != v)
		next.Effort = v
	}
	if u.MaxOutputTokens != nil {
		set("max_output_tokens", next.MaxOutputTokens != *u.MaxOutputTokens)
		next.MaxOutputTokens = *u.MaxOutputTokens
	}
	if u.RefusalFallback != nil {
		set("refusal_fallback", next.RefusalFallback == nil || *next.RefusalFallback != *u.RefusalFallback)
		v := *u.RefusalFallback
		next.RefusalFallback = &v
	}
	if u.Label != nil {
		v := strings.TrimSpace(*u.Label)
		set("label", next.Label != v)
		next.Label = v
	}
	if u.Level != nil {
		v := strings.TrimSpace(*u.Level)
		set("level", next.Level != v)
		next.Level = v
	}
	if u.TenantDefault != nil {
		v := strings.TrimSpace(*u.TenantDefault)
		set("tenant_default", next.TenantDefault != v)
		next.TenantDefault = v
	}

	origin := Origin(next.endpoint())
	switch {
	case u.APIKey != nil && u.APIKey.Set():
		sealed, err := sealer.Seal([]byte(u.APIKey.Reveal()), KeyAAD(origin))
		if err != nil {
			return prev, Changes{}, fmt.Errorf("sealing the assistant's API key: %w", err)
		}
		ch.Key = "set"
		if len(prev.KeySealed) > 0 {
			ch.Key = "replaced"
		}
		next.KeySealed, next.KeyOrigin = sealed, origin
		next.KeyFingerprint = sealer.Fingerprint([]byte(u.APIKey.Reveal()))
		next.KeySetAt = now
	case u.RemoveKey && len(prev.KeySealed) > 0:
		ch.Key = "removed"
		next.KeySealed, next.KeyOrigin, next.KeyFingerprint, next.KeySetAt = nil, "", "", time.Time{}
	case len(prev.KeySealed) > 0 && (next.Kind != prev.Kind || prev.KeyOrigin != origin):
		ch.Key = "dropped"
		next.KeySealed, next.KeyOrigin, next.KeyFingerprint, next.KeySetAt = nil, "", "", time.Time{}
	}

	if err := next.check(o); err != nil {
		return prev, Changes{}, err
	}
	if len(ch.Fields) == 0 && ch.Key == "" {
		return prev, ch, nil
	}
	next.Version = prev.Version + 1
	next.UpdatedAt, next.UpdatedBy = now, by
	return next, ch, nil
}

// check validates what is stored. A disabled configuration may be incomplete (an operator fills the form in steps);
// an enabled one must be complete, with a label.
func (s Settings) check(o ValidateOptions) error {
	if s.Level != "" && !slices.Contains(Levels, s.Level) {
		return &ConfigError{"level", fmt.Sprintf("%q is not answers, read or all", s.Level)}
	}
	if s.TenantDefault != "" && s.TenantDefault != "on" && s.TenantDefault != "off" {
		return &ConfigError{"tenant_default", "on, off, or empty for the default"}
	}
	if len(s.Label) > 300 {
		return &ConfigError{"label", "at most 300 characters"}
	}
	if s.Kind != "" && s.Kind != Fake && !slices.Contains(Kinds, s.Kind) {
		return &ConfigError{"provider", fmt.Sprintf("%q is not anthropic, openai or openai-compatible", s.Kind)}
	}
	if s.BaseURL != "" {
		if err := CheckBaseURL(s.Kind, s.BaseURL); err != nil {
			return err
		}
	}
	if !s.Enabled {
		return nil
	}
	if s.Label == "" {
		return &ConfigError{"label", "say where answers come from, such as \"Model: Claude, at Anthropic\""}
	}
	c := Config{Kind: s.Kind, BaseURL: s.BaseURL, Model: s.Model, Effort: s.Effort, MaxOutputTokens: s.MaxOutputTokens}
	if len(s.KeySealed) > 0 {
		c.APIKey = NewSecret("sealed") // present; Validate checks only that there is one
	}
	return c.Validate(o)
}

// Public is the settings without anything about the key but whether there is one: what GET /admin/v1/assistant
// returns.
type Public struct {
	Settings
	KeySet bool `json:"api_key_set"`
}

// Public returns the settings for the page.
func (s Settings) Public() Public {
	s.KeySealed, s.KeyOrigin = nil, ""
	return Public{Settings: s, KeySet: s.KeyFingerprint != ""}
}
