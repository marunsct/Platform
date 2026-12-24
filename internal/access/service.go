// SPDX-License-Identifier: Apache-2.0

// Package access connects maturad to OpenFGA (TS11, ADR 0005, technical specification §18): it keeps the
// installation's store and models, mirrors Matura's own facts into it (Syncer), and serves apps' checks.
package access

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/marunsct/Platform/internal/fga"
	"github.com/marunsct/Platform/internal/store"
)

// ErrNoModel is an app whose manifest declares no authorization model.
var ErrNoModel = errors.New("the app's manifest declares no authorization model")

// Service holds the installation's OpenFGA store and the model ids of Matura and each app. maturad has one; the API
// and the Syncer share it.
type Service struct {
	Client    *fga.Client
	Store     *store.Store
	StoreName string // OpenFGA store name; default "matura"
	Log       *slog.Logger

	// known is what set-up found or made, read by every check without waiting; nil until then. mu is held to replace it,
	// never while OpenFGA or the database is asked.
	known  atomic.Pointer[known]
	mu     sync.Mutex
	flight singleflight.Group // set-up in progress, shared by everyone waiting for it
}

// known is replaced, never changed.
type known struct {
	base   *baseStore
	models map[uuid.UUID]appModel
}

// baseStore is one set-up of the store: a later one, after the store or its models were forgotten, is another pointer.
type baseStore struct{ id, model string }

type appModel struct {
	hash, id string
	types    []string
}

// setUpTime bounds one set-up, which goes on when the call that began it gives up: others may wait for it.
const setUpTime = time.Minute

// once runs fn for everyone who asks for key at the same time. Each waits no longer than its own ctx.
func once[T any](ctx context.Context, s *Service, key string, fn func(context.Context) (T, error)) (T, error) {
	done := s.flight.DoChan(key, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), setUpTime)
		defer cancel()
		return fn(ctx)
	})
	var none T
	select {
	case <-ctx.Done():
		return none, ctx.Err()
	case r := <-done:
		if r.Err != nil {
			return none, r.Err
		}
		return r.Val.(T), nil
	}
}

// Ready returns the store and Matura's base model, creating them on first use. A store id recorded earlier is
// checked once per process; when OpenFGA no longer has it, the store is found by name or created again, and a new
// store makes the Syncer write every fact again.
func (s *Service) Ready(ctx context.Context) (storeID, baseModel string, err error) {
	b, err := s.ready(ctx)
	if err != nil {
		return "", "", err
	}
	return b.id, b.model, nil
}

func (s *Service) ready(ctx context.Context) (*baseStore, error) {
	if k := s.known.Load(); k != nil {
		return k.base, nil
	}
	return once(ctx, s, "store", func(ctx context.Context) (*baseStore, error) {
		if k := s.known.Load(); k != nil { // set up since
			return k.base, nil
		}
		b, err := s.setUp(ctx)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.known.Store(&known{base: b})
		return b, nil
	})
}

func (s *Service) setUp(ctx context.Context) (*baseStore, error) {
	st, err := s.Store.FGAState(ctx)
	if err != nil {
		return nil, err
	}
	id := st.StoreID
	if id != "" {
		ok, err := s.Client.StoreExists(ctx, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			id = ""
		}
	}
	if id == "" {
		name := s.StoreName
		if name == "" {
			name = "matura"
		}
		if id, err = s.Client.FindStore(ctx, name); err != nil {
			return nil, err
		}
		if id == "" {
			if id, err = s.Client.CreateStore(ctx, name); err != nil {
				return nil, err
			}
		}
		if err := s.Store.SetFGAStore(ctx, id); err != nil {
			return nil, err
		}
		if id != st.StoreID {
			st = store.FGAState{StoreID: id}
		}
	}
	base := fga.Base()
	if st.BaseModelID == "" || st.BaseHash != base.Hash() {
		mid, err := s.Client.WriteModel(ctx, id, base)
		if err != nil {
			return nil, err
		}
		if err := s.Store.SetFGABaseModel(ctx, mid, base.Hash()); err != nil {
			return nil, err
		}
		st.BaseModelID = mid
	}
	return &baseStore{id: id, model: st.BaseModelID}, nil
}

// AppModel returns the store and the model to use for the app, writing the app's model when it changed. A model that
// is slow to write holds up that app's checks only.
func (s *Service) AppModel(ctx context.Context, app store.App) (storeID, modelID string, types []string, err error) {
	own, ok := app.Manifest.FGAModel()
	if !ok {
		return "", "", nil, ErrNoModel
	}
	m := fga.ForApp(app.Slug, own)
	h := m.Hash()
	if k := s.known.Load(); k != nil {
		if c, ok := k.models[app.ID]; ok && c.hash == h {
			return k.base.id, c.id, c.types, nil
		}
	}
	type written struct {
		base  *baseStore
		model appModel
	}
	w, err := once(ctx, s, app.ID.String()+" "+h, func(ctx context.Context) (written, error) {
		b, err := s.ready(ctx)
		if err != nil {
			return written{}, err
		}
		id, err := s.Store.FGAAppModel(ctx, app.ID, h)
		if err != nil {
			return written{}, err
		}
		if id == "" {
			if id, err = s.Client.WriteModel(ctx, b.id, m); err != nil {
				return written{}, err
			}
			if err := s.Store.SetFGAAppModel(ctx, app.ID, h, id); err != nil {
				return written{}, err
			}
			s.log().Info("authorization model written", "app", app.Slug, "model", id)
		}
		out := written{base: b, model: appModel{hash: h, id: id, types: own.TypeNames()}}
		s.keep(b, app.ID, out.model)
		return out, nil
	})
	if err != nil {
		return "", "", nil, err
	}
	return w.base.id, w.model.id, w.model.types, nil
}

// keep remembers an app's model, unless the store it was written to was forgotten meanwhile.
func (s *Service) keep(b *baseStore, appID uuid.UUID, m appModel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.known.Load()
	if k == nil || k.base != b {
		return
	}
	models := maps.Clone(k.models)
	if models == nil {
		models = map[uuid.UUID]appModel{}
	}
	models[appID] = m
	s.known.Store(&known{base: b, models: models})
}

// Checked passes err on, first forgetting the store and models when OpenFGA no longer knows them, so the next call
// sets them up again.
func (s *Service) Checked(ctx context.Context, err error) error {
	var e *fga.Error
	if errors.As(err, &e) && e.Stale() {
		// the record first: a set-up that begins once they are forgotten here must not read them there
		if ferr := s.Store.ForgetFGAModels(ctx); ferr != nil {
			s.log().Warn("forgetting OpenFGA models failed", "err", ferr)
		}
		s.mu.Lock()
		s.known.Store(nil)
		s.mu.Unlock()
	}
	return err
}

func (s *Service) log() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}
