package db_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	defaultProductBrowserOrigin = "http://127.0.0.1:3015"
	productBrowserOriginEnv     = "TEST_PRODUCT_BROWSER_FRONTEND_ORIGIN"
	productBrowserPortEnv       = "TEST_PRODUCT_BROWSER_LISTEN_PORT"
	productBrowserLifetimeEnv   = "TEST_PRODUCT_BROWSER_LIFETIME"
)

type productBrowserRuntimeConfig struct {
	origin   string
	port     string
	lifetime time.Duration
}

func loadProductBrowserRuntimeConfig(lookup func(string) (string, bool)) (productBrowserRuntimeConfig, error) {
	config := productBrowserRuntimeConfig{origin: defaultProductBrowserOrigin, port: "18115", lifetime: 4 * time.Minute}
	if value, set := lookup(productBrowserOriginEnv); set {
		if !validProductBrowserOrigin(value) {
			return productBrowserRuntimeConfig{}, fmt.Errorf("%s must be a canonical loopback HTTP or HTTPS origin without credentials, path, query or fragment", productBrowserOriginEnv)
		}
		config.origin = value
	}
	if value, set := lookup(productBrowserPortEnv); set {
		if !validProductBrowserPort(value) {
			return productBrowserRuntimeConfig{}, fmt.Errorf("%s must be a decimal port from 1 through 65535", productBrowserPortEnv)
		}
		config.port = value
	}
	if value, set := lookup(productBrowserLifetimeEnv); set {
		duration, err := time.ParseDuration(value)
		if err != nil || duration < time.Second || duration > 15*time.Minute {
			return productBrowserRuntimeConfig{}, fmt.Errorf("%s must be a duration from 1s through 15m", productBrowserLifetimeEnv)
		}
		config.lifetime = duration
	}
	return config, nil
}

func validProductBrowserPort(value string) bool {
	port, err := strconv.Atoi(value)
	return err == nil && port >= 1 && port <= 65535 && strconv.Itoa(port) == value
}

func validProductBrowserOrigin(value string) bool {
	origin, err := url.Parse(value)
	if err != nil || origin.User != nil || origin.Opaque != "" || origin.Path != "" || strings.ContainsAny(value, "?#") {
		return false
	}
	if origin.Scheme != "http" && origin.Scheme != "https" {
		return false
	}
	host := origin.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return false
	}
	canonicalHost := host
	if host == "::1" {
		canonicalHost = "[::1]"
	}
	if port := origin.Port(); port != "" {
		if !validProductBrowserPort(port) || origin.Scheme == "http" && port == "80" || origin.Scheme == "https" && port == "443" {
			return false
		}
		canonicalHost += ":" + port
	}
	return value == origin.Scheme+"://"+canonicalHost
}

func runProductBrowserRuntime(ctx context.Context, server *http.Server, listener net.Listener, stop <-chan struct{}) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server.BaseContext = func(net.Listener) context.Context { return ctx }
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	var result, serveErr error
	serveStopped := false
	select {
	case <-ctx.Done():
	case <-stop:
	case serveErr = <-done:
		serveStopped = true
		result = fmt.Errorf("browser runtime stopped early: %w", serveErr)
	}
	cancel()
	shutdown, finish := context.WithTimeout(context.Background(), 5*time.Second)
	defer finish()
	if err := server.Shutdown(shutdown); err != nil {
		result = errors.Join(result, fmt.Errorf("browser runtime shutdown: %w", err), server.Close())
	}
	if !serveStopped {
		select {
		case serveErr = <-done:
		case <-time.After(5 * time.Second):
			return errors.Join(result, errors.New("browser runtime did not settle after shutdown"))
		}
	}
	if serveErr != http.ErrServerClosed {
		result = errors.Join(result, fmt.Errorf("browser runtime serve: %w", serveErr))
	}
	return result
}

func TestProductBrowserRuntimeConfig(t *testing.T) {
	defaults := productBrowserRuntimeConfig{origin: "http://127.0.0.1:3015", port: "18115", lifetime: 4 * time.Minute}
	for _, test := range []struct {
		name string
		env  map[string]string
		want productBrowserRuntimeConfig
	}{
		{name: "defaults", want: defaults},
		{name: "local app", env: map[string]string{productBrowserOriginEnv: "http://127.0.0.1:3187", productBrowserPortEnv: "48187", productBrowserLifetimeEnv: "15m"}, want: productBrowserRuntimeConfig{origin: "http://127.0.0.1:3187", port: "48187", lifetime: 15 * time.Minute}},
		{name: "localhost", env: map[string]string{productBrowserOriginEnv: "http://localhost:3187"}, want: productBrowserRuntimeConfig{origin: "http://localhost:3187", port: "18115", lifetime: 4 * time.Minute}},
		{name: "IPv6", env: map[string]string{productBrowserOriginEnv: "http://[::1]:3187"}, want: productBrowserRuntimeConfig{origin: "http://[::1]:3187", port: "18115", lifetime: 4 * time.Minute}},
		{name: "HTTPS", env: map[string]string{productBrowserOriginEnv: "https://127.0.0.1"}, want: productBrowserRuntimeConfig{origin: "https://127.0.0.1", port: "18115", lifetime: 4 * time.Minute}},
		{name: "HTTP default port", env: map[string]string{productBrowserOriginEnv: "http://localhost"}, want: productBrowserRuntimeConfig{origin: "http://localhost", port: "18115", lifetime: 4 * time.Minute}},
		{name: "minimum lifetime", env: map[string]string{productBrowserLifetimeEnv: "1s"}, want: productBrowserRuntimeConfig{origin: defaults.origin, port: defaults.port, lifetime: time.Second}},
		{name: "maximum port", env: map[string]string{productBrowserPortEnv: "65535"}, want: productBrowserRuntimeConfig{origin: defaults.origin, port: "65535", lifetime: defaults.lifetime}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := loadProductBrowserRuntimeConfig(func(key string) (string, bool) { value, ok := test.env[key]; return value, ok })
			if err != nil || got != test.want {
				t.Fatalf("configuration = %#v, %v; want %#v", got, err, test.want)
			}
		})
	}

	for _, test := range []struct {
		name string
		key  string
		bad  []string
	}{
		{name: "origin", key: productBrowserOriginEnv, bad: []string{
			"", " https://127.0.0.1", "http://127.0.0.1 ", "//127.0.0.1:3187", "ftp://127.0.0.1", "HTTP://127.0.0.1",
			"http://example.test", "http://192.168.1.2:3187", "http://0.0.0.0:3187", "http://[::]:3187", "http://localhost.example.test", "http://localhost.", "http://LOCALHOST",
			"http://127.1", "http://2130706433", "http://0177.0.0.1", "http://127.0.0.1.example.test", "http://[0:0:0:0:0:0:0:1]", "http://[::1%25lo]",
			"http://user@127.0.0.1", "http://user:password@127.0.0.1", "http://127.0.0.1/", "http://127.0.0.1/path", "http://127.0.0.1/%2f", "http://127.0.0.1?", "http://127.0.0.1?q=1", "http://127.0.0.1#", "http://127.0.0.1#fragment",
			"http://127.0.0.1:", "http://127.0.0.1:0", "http://127.0.0.1:65536", "http://127.0.0.1:03187", "http://127.0.0.1:80", "https://127.0.0.1:443", "http://127.0.0.1:+3187",
		}},
		{name: "port", key: productBrowserPortEnv, bad: []string{"", "0", "-1", "65536", "+3187", "03187", " 3187", "3187 ", "3187.0", "127.0.0.1:3187", "999999999999999999999999"}},
		{name: "lifetime", key: productBrowserLifetimeEnv, bad: []string{"", "0", "0s", "-1s", "999ms", "15m1s", "16m", "1h", "forever", "60", " 4m", "4m ", "999999999999999999999999h"}},
	} {
		for i, value := range test.bad {
			t.Run(fmt.Sprintf("invalid %s/%d", test.name, i), func(t *testing.T) {
				got, err := loadProductBrowserRuntimeConfig(func(key string) (string, bool) { return value, key == test.key })
				if err == nil || !strings.Contains(err.Error(), test.key) || got != (productBrowserRuntimeConfig{}) {
					t.Fatalf("invalid configuration accepted: %#v, %v", got, err)
				}
			})
		}
	}
}

func TestProductBrowserRuntimeCancellation(t *testing.T) {
	for _, reason := range []string{"stop", "parent"} {
		t.Run(reason, func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			entered, canceled := make(chan struct{}), make(chan struct{})
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				<-r.Context().Done()
				close(canceled)
				w.WriteHeader(http.StatusNoContent)
			})}
			defer server.Close()
			stop, done := make(chan struct{}), make(chan error, 1)
			go func() { done <- runProductBrowserRuntime(ctx, server, listener, stop) }()
			transport := &http.Transport{Proxy: nil}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
			requestDone := make(chan error, 1)
			go func() {
				response, err := client.Get("http://" + listener.Addr().String())
				if err == nil {
					err = response.Body.Close()
					if response.StatusCode != http.StatusNoContent {
						err = errors.Join(err, fmt.Errorf("request status = %d", response.StatusCode))
					}
				}
				requestDone <- err
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("request did not reach runtime")
			}
			if reason == "stop" {
				close(stop)
			} else {
				cancel()
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("runtime did not settle")
			}
			select {
			case <-canceled:
			default:
				t.Fatal("runtime returned before canceling the request")
			}
			select {
			case err := <-requestDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("request did not settle")
			}
		})
	}

	t.Run("expired lifetime", func(t *testing.T) {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		if err := runProductBrowserRuntime(ctx, &http.Server{}, listener, nil); err != nil {
			t.Fatal(err)
		}
		_ = listener.(*net.TCPListener).SetDeadline(time.Now())
		if connection, err := listener.Accept(); !errors.Is(err, net.ErrClosed) {
			if connection != nil {
				connection.Close()
			}
			t.Fatal("expired runtime retained its listener", err)
		}
	})

	t.Run("serve failure", func(t *testing.T) {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		if err := runProductBrowserRuntime(t.Context(), &http.Server{}, listener, nil); err == nil {
			t.Fatal("closed listener reported successful runtime")
		}
	})
}
