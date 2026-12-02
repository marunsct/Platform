// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// shutdownTimeout is how long requests in progress get once maturad stops accepting connections.
const shutdownTimeout = 20 * time.Second

// listenMetrics serves metrics on their own address. A listener that cannot be opened is an error, and one that
// stops later arrives on failed: an installation must not run unmonitored without anyone noticing.
func listenMetrics(addr string, h http.Handler, log *slog.Logger) (stop func(), failed <-chan error, err error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("MATURA_METRICS_ADDR: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", h)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	errc := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			errc <- fmt.Errorf("metrics listener stopped: %w", err)
		}
	}()
	log.Info("metrics listening", "addr", ln.Addr().String())
	return func() { _ = srv.Close() }, errc, nil
}

// maxHeaderBytes bounds a request's line and headers (Go's default is 1 MB); an access token is a few KiB.
const maxHeaderBytes = 64 << 10

// apiServer is the HTTP server of a listener of the API.
func apiServer(h http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

// listenInternal serves the internal API on its own address. A listener that cannot be opened is an error, and one
// that stops later arrives on failed: Keycloak asks it on every sign-in. stop lets the requests in progress finish.
func listenInternal(addr string, srv *http.Server, log *slog.Logger) (stop func(), failed <-chan error, err error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("MATURA_INTERNAL_ADDR: %w", err)
	}
	errc := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			errc <- fmt.Errorf("internal listener stopped: %w", err)
		}
	}()
	log.Info("internal API listening", "addr", ln.Addr().String())
	return func() {
		ctx, done := context.WithTimeout(context.Background(), shutdownTimeout)
		defer done()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
	}, errc, nil
}

// either is the first error of two channels; a nil one never sends.
func either(a, b <-chan error) <-chan error {
	out := make(chan error, 1)
	go func() {
		select {
		case err := <-a:
			out <- err
		case err := <-b:
			out <- err
		}
	}()
	return out
}

// serve answers on ln until ctx ends or a listener fails. When ctx ends (SIGTERM) it first calls drain, which makes
// readiness fail, keeps accepting requests for delay while load balancers stop sending them, then closes the
// listener and waits for the requests in progress.
func serve(ctx context.Context, log *slog.Logger, srv *http.Server, ln net.Listener, failed <-chan error,
	drain func(), delay time.Duration) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Info("maturad listening", "addr", ln.Addr().String())
	select {
	case err := <-errc:
		return err
	case err := <-failed:
		_ = srv.Close()
		return err
	case <-ctx.Done():
	}
	drain()
	log.Info("shutting down: readiness fails, still serving", "delay", delay.String())
	select {
	case err := <-errc:
		return err
	case <-time.After(delay):
	}
	shutdown, done := context.WithTimeout(context.Background(), shutdownTimeout)
	defer done()
	return srv.Shutdown(shutdown)
}
