// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Builder makes a Provider from a configuration; providers.New is the one maturad uses.
type Builder func(Config) (Provider, error)

// Switch is the assistant's current provider, which the model configuration page changes at run time. A request
// uses the provider that was current when it started: changing the configuration never cuts a stream short.
// Until Set is called, or after Off, no provider exists and no connection is made (§11.3).
type Switch struct {
	build Builder
	opts  ValidateOptions
	cur   atomic.Pointer[active]
	mu    sync.Mutex // serialises Set and Off
}

type active struct {
	cfg Config
	p   Provider
}

// NewSwitch returns a switch that is off.
func NewSwitch(build Builder, o ValidateOptions) *Switch { return &Switch{build: build, opts: o} }

// Set validates c, builds its provider behind a breaker and makes it current.
func (s *Switch) Set(c Config) error {
	c = c.WithDefaults()
	if err := c.Validate(s.opts); err != nil {
		return err
	}
	p, err := s.build(c)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cur.Store(&active{cfg: c, p: NewBreaker(p, 3, time.Minute)})
	return nil
}

// Off removes the provider.
func (s *Switch) Off() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cur.Store(nil)
}

// Current returns the configuration in use; ok is false when off. The key in it prints as [redacted].
func (s *Switch) Current() (c Config, ok bool) {
	a := s.cur.Load()
	if a == nil {
		return Config{}, false
	}
	return a.cfg, true
}

// Provider returns the current provider, or nil when off.
func (s *Switch) Provider() Provider {
	if a := s.cur.Load(); a != nil {
		return a.p
	}
	return nil
}

// Stream sends req to the current provider.
func (s *Switch) Stream(ctx context.Context, req Request) (Stream, error) {
	p := s.Provider()
	if p == nil {
		return nil, &Error{Code: CodeUnavailable, Message: "the assistant has no model configured"}
	}
	return p.Stream(ctx, req)
}
