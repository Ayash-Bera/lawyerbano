package documentrender

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testConfig(t *testing.T) Config {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	return Config{RuntimePath: executable, SocketPath: socket, ImageID: "sha256:" + strings.Repeat("a", 64), ManifestSHA256: strings.Repeat("b", 64), SessionID: "documentrender-test"}
}

func requireError(t *testing.T, got Result, err, target error, code string) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
	var safe *Error
	if !errors.As(err, &safe) || safe.Code != code || err.Error() != code {
		t.Fatalf("unsafe or wrong error: %v", err)
	}
	if got.PDF != nil || got.SHA256 != [32]byte{} || got.ImageID != "" || got.ManifestSHA256 != "" {
		t.Fatal("failure returned result data")
	}
}

func TestConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Config)
	}{
		{"runtime empty", func(c *Config) { c.RuntimePath = "" }},
		{"runtime relative", func(c *Config) { c.RuntimePath = "docker" }},
		{"runtime nul", func(c *Config) { c.RuntimePath = "/tmp/runtime\x00" }},
		{"socket relative", func(c *Config) { c.SocketPath = "docker.sock" }},
		{"socket remote", func(c *Config) { c.SocketPath = "tcp://example:1234" }},
		{"image tag", func(c *Config) { c.ImageID = "renderer:latest" }},
		{"image uppercase", func(c *Config) { c.ImageID = "sha256:" + strings.Repeat("A", 64) }},
		{"image short", func(c *Config) { c.ImageID = "sha256:abc" }},
		{"manifest prefix", func(c *Config) { c.ManifestSHA256 = c.ImageID }},
		{"manifest uppercase", func(c *Config) { c.ManifestSHA256 = strings.Repeat("B", 64) }},
		{"session empty", func(c *Config) { c.SessionID = "" }},
		{"session newline", func(c *Config) { c.SessionID = "a\nb" }},
		{"session too long", func(c *Config) { c.SessionID = strings.Repeat("s", 129) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testConfig(t)
			tc.change(&c)
			r, err := New(c)
			if r != nil {
				t.Fatal("invalid config accepted")
			}
			requireError(t, Result{}, err, ErrInvalid, "E_INVALID")
		})
	}
	for _, path := range []string{filepath.Join(t.TempDir(), "missing"), t.TempDir()} {
		c := testConfig(t)
		c.RuntimePath = path
		_, err := New(c)
		requireError(t, Result{}, err, ErrUnavailable, "E_UNAVAILABLE")
	}
	p := filepath.Join(t.TempDir(), "not-executable")
	if err := os.WriteFile(p, []byte("no"), 0600); err != nil {
		t.Fatal(err)
	}
	c := testConfig(t)
	c.RuntimePath = p
	_, err := New(c)
	requireError(t, Result{}, err, ErrUnavailable, "E_UNAVAILABLE")
	for _, socket := range []string{"", filepath.Join(t.TempDir(), "missing"), p, t.TempDir()} {
		c := testConfig(t)
		c.SocketPath = socket
		_, err := New(c)
		requireError(t, Result{}, err, ErrUnavailable, "E_UNAVAILABLE")
	}
}

func TestInvalidInputBeforeDispatch(t *testing.T) {
	r, err := New(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"", " ", "null", "[]", "{}", "{", `{"schema_version":2}`, `{"schema_version":"1"}`, `{"schema_version":true}`, `{"schema_version":1.0}`, `{"schema_version":1} {}`, `{"schema_version":1,"schema_version":2}`, "{\"schema_version\":1,\"text\":\"\xff\"}"} {
		t.Run(input, func(t *testing.T) {
			got, err := r.Render(context.Background(), []byte(input))
			requireError(t, got, err, ErrInvalid, "E_INVALID")
		})
	}
	got, err := r.Render(context.Background(), bytes.Repeat([]byte(" "), 256*1024+1))
	requireError(t, got, err, ErrLimit, "E_INPUT_SIZE")
	got, err = r.Render(nil, []byte(`{"schema_version":1}`))
	requireError(t, got, err, ErrInvalid, "E_INVALID")
}

func TestCanceledBeforeDispatch(t *testing.T) {
	r, err := New(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := r.Render(ctx, []byte(`{"schema_version":1}`))
	requireError(t, got, err, context.Canceled, "E_CANCELED")
}
