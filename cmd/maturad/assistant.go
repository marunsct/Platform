// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"regexp"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/assistant/provider/fake"
	"github.com/marunsct/Platform/internal/config"
	"github.com/marunsct/Platform/internal/version"
)

// startAssistant turns the in-product assistant's routes on, unless MATURA_ASSISTANT=off, and applies the stored model
// configuration (docs/review/2026-11-29-assistant.md §11.4). The configuration starts disabled, so no provider is
// built and no connection made until an operator turns it on in Installation › Assistant. Every replica reads the
// stored configuration's version every 10 seconds and follows a change. It must run before the handler is built.
func startAssistant(ctx context.Context, cfg config.Config, server *api.Server, log *slog.Logger) error {
	if cfg.AssistantOff {
		log.Info("MATURA_ASSISTANT=off: the in-product assistant does not exist on this installation")
		return nil
	}
	ac := api.AssistantConfig{Limits: cfg.AssistantLimits, Development: cfg.Env == "development",
		DocBase: docBase(version.Get().Version)}
	if cfg.AssistantFakeScript != "" { // Validate allows it in development only
		raw, err := os.ReadFile(cfg.AssistantFakeScript)
		if err != nil {
			return fmt.Errorf("MATURA_ASSISTANT_FAKE_SCRIPT: %w", err)
		}
		if ac.FakeScript, err = fake.ParseScript(raw); err != nil {
			return fmt.Errorf("MATURA_ASSISTANT_FAKE_SCRIPT: %w", err)
		}
	}
	if err := server.EnableAssistant(ctx, ac); err != nil {
		return fmt.Errorf("starting the assistant: %w", err)
	}
	go server.RunAssistant(ctx)
	return nil
}

var releaseRE = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// docBase is where the assistant's citations link: the documentation at this release's tag, or on the main branch
// for a build that is not a release.
func docBase(v string) string {
	ref := "main"
	if releaseRE.MatchString(v) {
		ref = "v" + v
	}
	return "https://github.com/marunsct/Platform/blob/" + ref + "/docs"
}
