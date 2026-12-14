package api

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalManagedTLSLifecycle(t *testing.T) {
	t.Run("partial token request settles", func(t *testing.T) {
		entered := make(chan struct{})
		handlerDone := make(chan struct{})
		fixture := newLocalManagedTLS(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			close(entered)
			_ = r.ParseForm()
		}))
		var connection net.Conn
		t.Cleanup(func() {
			if connection != nil {
				_ = connection.Close()
			}
			if !fixture.closeWithin(3 * time.Second) {
				t.Error("TLS fixture cleanup settlement debt")
			}
		})
		transport, ok := fixture.server.Client().Transport.(*http.Transport)
		if !ok || transport.TLSClientConfig == nil {
			t.Fatal("fixture trust unavailable")
		}
		connection, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", fixture.server.Listener.Addr().String(), transport.TLSClientConfig.Clone())
		if err != nil {
			t.Fatal("fixture TLS connection unavailable")
		}
		if _, err = fmt.Fprint(connection, "POST /oauth/token HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 40\r\n\r\na="); err != nil {
			t.Fatal("partial request unavailable")
		}
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("partial request did not enter handler")
		}
		if !fixture.closeWithin(2 * time.Second) {
			t.Fatal("partial TLS request did not settle")
		}
		select {
		case <-handlerDone:
		case <-time.After(2 * time.Second):
			t.Fatal("partial TLS handler did not return")
		}
	})
	t.Run("held handler reports debt then settles", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		handlerDone := make(chan struct{})
		clientDone := make(chan struct{})
		var releaseOnce sync.Once
		var handlerStarted atomic.Bool
		fixture := newLocalManagedTLS(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
			handlerStarted.Store(true)
			close(entered)
			defer close(handlerDone)
			<-release
		}))
		t.Cleanup(func() {
			releaseOnce.Do(func() { close(release) })
			if !fixture.closeWithin(3 * time.Second) {
				t.Error("TLS fixture cleanup settlement debt")
			}
			select {
			case <-clientDone:
			case <-time.After(3 * time.Second):
				t.Error("TLS client settlement debt")
			}
			if handlerStarted.Load() {
				select {
				case <-handlerDone:
				case <-time.After(3 * time.Second):
					t.Error("TLS handler settlement debt")
				}
			}
		})
		client := fixture.server.Client()
		client.Timeout = 2 * time.Second
		go func() {
			defer close(clientDone)
			resp, err := client.Get(fixture.server.URL)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("TLS handler did not start")
		}
		if fixture.closeWithin(200 * time.Millisecond) {
			t.Fatal("held TLS handler was reported settled")
		}
		releaseOnce.Do(func() { close(release) })
		if !fixture.closeWithin(2 * time.Second) {
			t.Fatal("released TLS fixture did not settle")
		}
		select {
		case <-handlerDone:
		case <-time.After(2 * time.Second):
			t.Fatal("released TLS handler did not return")
		}
	})
}
