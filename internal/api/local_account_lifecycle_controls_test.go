package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type localCountListener struct {
	net.Listener
	closes atomic.Int32
}

func (l *localCountListener) Close() error { l.closes.Add(1); return l.Listener.Close() }

func TestLocalAccountRuntimeLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		shutdownFails, ignoreCancellation bool
	}{
		{"normal cancellation", false, false},
		{"graceful shutdown failure forces close", true, false},
		{"unsettled handler records debt", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal("local lifecycle listener unavailable")
			}
			listener := &localCountListener{Listener: raw}
			defer listener.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			entered := make(chan struct{})
			cancelled := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			var handlerStarted atomic.Bool
			handlerDone := make(chan struct{})
			handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				handlerStarted.Store(true)
				defer close(handlerDone)
				close(entered)
				<-r.Context().Done()
				close(cancelled)
				if tc.ignoreCancellation {
					<-release
				}
			})
			server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
			var shutdown func(context.Context) error
			if tc.shutdownFails {
				shutdown = func(context.Context) error { return errors.New("synthetic graceful shutdown failure") }
			}
			type outcome struct {
				settled bool
				err     error
			}
			result := make(chan outcome, 1)
			runDone := make(chan struct{})
			clientDone := make(chan struct{})
			t.Cleanup(func() {
				cancel()
				releaseOnce.Do(func() { close(release) })
				closeDone := make(chan struct{})
				go func() { _ = server.Close(); close(closeDone) }()
				for _, ch := range []<-chan struct{}{runDone, clientDone, closeDone} {
					select {
					case <-ch:
					case <-time.After(3 * time.Second):
						t.Error("local lifecycle cleanup settlement debt")
					}
				}
				if handlerStarted.Load() {
					select {
					case <-handlerDone:
					case <-time.After(3 * time.Second):
						t.Error("local handler cleanup settlement debt")
					}
				}
			})
			go func() {
				defer close(runDone)
				ok, err := runLocalAccountServer(ctx, server, listener, 200*time.Millisecond, shutdown)
				result <- outcome{ok, err}
			}()
			client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 2 * time.Second}
			go func() {
				resp, err := client.Get("http://" + listener.Addr().String())
				if err == nil {
					resp.Body.Close()
				}
				close(clientDone)
			}()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				cancel()
				t.Fatal("request did not enter local handler")
			}
			cancel()
			select {
			case <-cancelled:
			case <-time.After(2 * time.Second):
				t.Fatal("request context was not canceled")
			}
			var out outcome
			select {
			case out = <-result:
			case <-time.After(3 * time.Second):
				t.Fatal("lifecycle did not return within bound")
			}
			releaseOnce.Do(func() { close(release) })
			if tc.ignoreCancellation && (out.settled || out.err == nil) {
				t.Fatal("unsettled handler did not report debt")
			}
			if !tc.ignoreCancellation && !out.settled {
				t.Fatal("settled handler reported debt")
			}
			if tc.shutdownFails && (out.err == nil || listener.closes.Load() == 0) {
				t.Fatal("shutdown failure was not preserved or listener was not force closed")
			}
			if !tc.shutdownFails && out.err != nil {
				t.Fatal("normal shutdown failed")
			}
			select {
			case <-clientDone:
			case <-time.After(2 * time.Second):
				t.Fatal("client did not settle")
			}
		})
	}
}
