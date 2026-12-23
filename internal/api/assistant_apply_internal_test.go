// SPDX-License-Identifier: Apache-2.0

package api

import (
	"io"
	"log/slog"
	"testing"

	"github.com/marunsct/Platform/internal/assistant/provider"
)

// TestApplyAssistantOnce: the poll and an operator's change can both bring the same version of the configuration. It
// is applied once, so the provider in use and what its breaker has counted stay.
func TestApplyAssistantOnce(t *testing.T) {
	builds := 0
	opts := provider.ValidateOptions{Development: true}
	a := &assistantState{opts: opts, sw: provider.NewSwitch(func(provider.Config) (provider.Provider, error) {
		builds++
		return nil, nil
	}, opts)}
	a.settings.Store(&provider.Settings{})
	s := &Server{assistant: a, log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	st := provider.Settings{Enabled: true, Kind: provider.Fake, Model: "m", Label: "Model: m", Version: 3}
	s.applyAssistant(st)
	s.applyAssistant(st)
	if builds != 1 {
		t.Fatalf("one version built %d providers", builds)
	}
	st.Version = 2
	s.applyAssistant(st)
	if builds != 1 || a.settings.Load().Version != 3 {
		t.Fatalf("an older version was applied: %d builds, version %d", builds, a.settings.Load().Version)
	}
	st.Version = 4
	s.applyAssistant(st)
	if builds != 2 {
		t.Fatalf("a newer version was not applied: %d builds", builds)
	}
}
