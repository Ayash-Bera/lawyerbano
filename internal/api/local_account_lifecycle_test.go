package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

type localAccountHandlers struct {
	mu      sync.Mutex
	active  int
	closing bool
	done    chan struct{}
}

func (h *localAccountHandlers) serve(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		if h.closing {
			h.mu.Unlock()
			http.Error(w, "Local fixture stopping", http.StatusServiceUnavailable)
			return
		}
		h.active++
		h.mu.Unlock()
		defer func() {
			h.mu.Lock()
			h.active--
			if h.closing && h.active == 0 {
				close(h.done)
			}
			h.mu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

func (h *localAccountHandlers) stopAdmission() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closing = true
	if h.active == 0 {
		close(h.done)
	}
}

// A false settlement result means the caller must retain dependent fixture resources.
func runLocalAccountServer(ctx context.Context, server *http.Server, listener net.Listener, grace time.Duration, shutdown func(context.Context) error) (bool, error) {
	if grace <= 0 || server.Handler == nil {
		return false, errors.New("invalid local runtime lifecycle")
	}
	requests, cancel := context.WithCancel(ctx)
	defer cancel()
	handlers := &localAccountHandlers{done: make(chan struct{})}
	server.Handler = handlers.serve(server.Handler)
	server.BaseContext = func(net.Listener) context.Context { return requests }
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	var serveErr error
	var observed bool
	select {
	case <-ctx.Done():
	case serveErr = <-served:
		observed = true
	}
	handlers.stopAdmission()
	cancel()
	if shutdown == nil {
		shutdown = server.Shutdown
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), grace)
	shutdownResult := make(chan error, 1)
	go func() { shutdownResult <- shutdown(shutdownCtx) }()
	var shutdownErr error
	shutdownObserved := false
	select {
	case shutdownErr = <-shutdownResult:
		shutdownObserved = true
	case <-shutdownCtx.Done():
		shutdownErr = shutdownCtx.Err()
	}
	shutdownCancel()
	if shutdownErr != nil {
		forced := make(chan error, 1)
		go func() { forced <- server.Close() }()
		select {
		case err := <-forced:
			if err != nil {
				shutdownErr = fmt.Errorf("graceful shutdown and force close failed: %w", err)
			}
		case <-time.After(grace):
			return false, errors.New("local fixture force close settlement debt")
		}
	}
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	if !shutdownObserved {
		select {
		case <-shutdownResult:
		case <-deadline.C:
			return false, errors.New("local fixture shutdown settlement debt")
		}
	}
	if !observed {
		select {
		case serveErr = <-served:
			observed = true
		case <-deadline.C:
			return false, errors.New("local fixture server settlement debt")
		}
	}
	select {
	case <-handlers.done:
	case <-deadline.C:
		return false, errors.New("local fixture handler settlement debt")
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return true, errors.New("local fixture server stopped unexpectedly")
	}
	if shutdownErr != nil {
		return true, fmt.Errorf("local fixture graceful shutdown failed: %w", shutdownErr)
	}
	return true, nil
}
