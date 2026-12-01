// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/marunsct/Platform/internal/store"
)

// schemaCheckInterval is how often a serving maturad asks whether it may still work on the database.
const schemaCheckInterval = 30 * time.Second

// schemaWatch notices that a newer maturad has migrated the database past what this one can work beside: an upgrade
// whose rollout stalled, or one that is still under way (technical specification §10). It is not undone while the
// process lives.
type schemaWatch struct {
	check        func(context.Context) error // store.CheckCompatible
	incompatible func()                      // called once
	log          *slog.Logger
	ahead        atomic.Bool
}

// Compatible is the gauge matura_schema_compatible.
func (w *schemaWatch) Compatible() bool { return !w.ahead.Load() }

// run asks every interval until ctx ends or the answer is that this build is too old. A check that fails for another
// reason, as while the database is away, says nothing and is asked again.
func (w *schemaWatch) run(ctx context.Context, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		c, done := context.WithTimeout(ctx, 10*time.Second)
		err := w.check(c)
		done()
		switch {
		case errors.Is(err, store.ErrSchemaAhead):
			w.ahead.Store(true)
			w.incompatible()
			w.log.Error("a newer maturad has migrated the database: this one stops its background work and fails "+
				"readiness; finish the upgrade, or restore the database from before it (docs/guide/upgrade.md, "+
				"\"Rolling back\")", "err", err)
			return
		case err != nil && ctx.Err() == nil:
			w.log.Debug("the schema compatibility could not be checked", "err", err)
		}
	}
}
