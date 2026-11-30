// SPDX-License-Identifier: Apache-2.0

// Package providers builds a provider.Provider from a provider.Config, with the dedicated HTTP client that keeps to
// the base URL rules. maturad passes New to provider.NewSwitch.
package providers

import (
	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/provider/anthropic"
	"github.com/marunsct/Platform/internal/assistant/provider/fake"
	"github.com/marunsct/Platform/internal/assistant/provider/openai"
)

// New builds the adapter for c. It does not connect: the first request does.
func New(c provider.Config) (provider.Provider, error) {
	c = c.WithDefaults()
	if c.Kind == provider.Fake {
		return fake.FromScript(c.Script), nil
	}
	hc, err := provider.HTTPClient(c, nil)
	if err != nil {
		return nil, err
	}
	switch c.Kind {
	case provider.Anthropic:
		return anthropic.New(c, hc), nil
	case provider.OpenAI, provider.Local:
		return openai.New(c, hc), nil
	}
	return nil, &provider.ConfigError{Field: "provider", Message: "unknown provider " + string(c.Kind)}
}
