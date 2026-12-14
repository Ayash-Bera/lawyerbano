package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

type localManagedTLS struct {
	server      *httptest.Server
	handlers    *localAccountHandlers
	cancel      context.CancelFunc
	stopOnce    sync.Once
	clientsDone chan struct{}
	serverDone  chan struct{}
}

func newLocalManagedTLS(handler http.Handler) *localManagedTLS {
	ctx, cancel := context.WithCancel(context.Background())
	handlers := &localAccountHandlers{done: make(chan struct{})}
	server := httptest.NewUnstartedServer(handlers.serve(handler))
	server.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	server.Config.ReadHeaderTimeout = 5 * time.Second
	server.Config.ReadTimeout = 20 * time.Second
	server.StartTLS()
	return &localManagedTLS{server: server, handlers: handlers, cancel: cancel, clientsDone: make(chan struct{}), serverDone: make(chan struct{})}
}

func (s *localManagedTLS) closeWithin(bound time.Duration) bool {
	if bound <= 0 {
		return false
	}
	s.stopOnce.Do(func() {
		s.handlers.stopAdmission()
		s.cancel()
		go func() { s.server.CloseClientConnections(); close(s.clientsDone) }()
		go func() { s.server.Close(); close(s.serverDone) }()
	})
	timer := time.NewTimer(bound)
	defer timer.Stop()
	for _, done := range []<-chan struct{}{s.clientsDone, s.serverDone, s.handlers.done} {
		select {
		case <-done:
		case <-timer.C:
			return false
		}
	}
	return true
}
