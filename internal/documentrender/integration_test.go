//go:build linux && amd64

package documentrender

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func localDocker(t *testing.T) Config {
	t.Helper()
	runtime, socket := os.Getenv("DOCUMENTRENDER_TEST_RUNTIME"), os.Getenv("DOCUMENTRENDER_TEST_SOCKET")
	if runtime == "" || socket == "" {
		t.Skip("local Docker integration requires explicit DOCUMENTRENDER_TEST_RUNTIME and DOCUMENTRENDER_TEST_SOCKET")
	}
	session := os.Getenv("AO_SESSION_ID")
	if session == "" {
		session = "documentrender-test"
	}
	c := Config{RuntimePath: runtime, SocketPath: socket, ImageID: "sha256:" + strings.Repeat("a", 64), ManifestSHA256: strings.Repeat("b", 64), SessionID: session}
	if _, err := New(c); err != nil {
		t.Skipf("local Docker runtime unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p := execute(ctx, runtime, []string{"--host=unix://" + socket, "--config=" + t.TempDir(), "info", "--format={{.ServerVersion}}"}, nil, 64*1024)
	if p.failure(ctx) != nil {
		t.Skip("local Docker daemon unavailable")
	}
	return c
}

func dockerTestCommand(t *testing.T, c Config, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	p := execute(ctx, c.RuntimePath, append([]string{"--host=unix://" + c.SocketPath, "--config=" + t.TempDir()}, args...), nil, 64*1024)
	if p.err != nil || p.stdoutOverflow || p.stderrOverflow {
		t.Fatalf("fixture Docker command %s failed: %v", args[0], p.err)
	}
	return p.stdout
}

func fixtureImage(t *testing.T, c Config) Config {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, "fixture"), "./testdata/fixture.go")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("fixture build: %v %s", err, output)
	}
	for name, data := range map[string]string{"manifest.json": fixtureManifest, "Dockerfile": "FROM scratch\nCOPY fixture /opt/renderer/venv/bin/python\nCOPY manifest.json /opt/renderer/src/lawyerbano_renderer/manifest.json\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	output := dockerTestCommand(t, c, "build", "--network=none", "--pull=false", "--quiet", "--label=ao.session="+c.SessionID, dir)
	c.ImageID = strings.TrimSpace(string(output))
	if !strings.HasPrefix(c.ImageID, "sha256:") {
		t.Fatal("fixture build did not return image ID")
	}
	t.Cleanup(func() { dockerTestCommand(t, c, "image", "rm", c.ImageID) })
	t.Cleanup(func() {
		ids := dockerTestCommand(t, c, "ps", "--all", "--quiet", "--filter=label=ao.session="+c.SessionID, "--filter=ancestor="+c.ImageID)
		for _, id := range strings.Fields(string(ids)) {
			dockerTestCommand(t, c, "rm", "--force", id)
		}
	})
	hash := sha256.Sum256([]byte(fixtureManifest))
	c.ManifestSHA256 = hex.EncodeToString(hash[:])
	return c
}

func assertNoOwnedContainers(t *testing.T, c Config) {
	t.Helper()
	data := dockerTestCommand(t, c, "ps", "--all", "--quiet", "--filter=label=ao.session="+c.SessionID, "--filter=name=^/documentrender-")
	if len(bytes.TrimSpace(data)) != 0 {
		t.Fatal("owned render containers remain")
	}
}

func TestLocalDockerFixtures(t *testing.T) {
	c := fixtureImage(t, localDocker(t))
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode, code string
		target     error
	}{
		{"success", "", nil}, {"profile", "", nil}, {"stdout-overflow", "E_OUTPUT_SIZE", ErrLimit}, {"stderr-overflow", "E_STDERR_SIZE", ErrLimit}, {"nonzero", "E_GLYPH", ErrRender}, {"nonzero-empty", "E_RENDER", ErrRender}, {"stderr", "E_STDERR", ErrRender}, {"malformed", "E_PDF", ErrRender},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			started := time.Now()
			input := []byte(fmt.Sprintf(`{"schema_version":1,"mode":%q}`, tc.mode))
			before := bytes.Clone(input)
			got, err := r.Render(context.Background(), input)
			if tc.target != nil {
				requireError(t, got, err, tc.target, tc.code)
			} else if err != nil || !bytes.Equal(got.PDF, []byte(fixturePDF)) || got.SHA256 != sha256.Sum256(got.PDF) {
				t.Fatalf("fixture success rejected: %v", err)
			}
			if !bytes.Equal(input, before) {
				t.Fatal("source changed")
			}
			assertNoOwnedContainers(t, c)
			if tc.mode == "nonzero" {
				data := dockerTestCommand(t, c, "events", "--since="+started.Format(time.RFC3339Nano), "--until="+time.Now().Format(time.RFC3339Nano), "--filter=type=container", "--filter=event=create", "--filter=label=ao.session="+c.SessionID, "--format={{json .}}")
				renders := 0
				for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
					var event struct {
						Actor struct{ Attributes map[string]string }
					}
					if err := json.Unmarshal(line, &event); err != nil {
						t.Fatal(err)
					}
					if strings.HasSuffix(event.Actor.Attributes["name"], "-render") {
						renders++
					}
				}
				if renders != 1 {
					t.Fatalf("actual render attempts=%d, want one", renders)
				}
			}
		})
	}
	t.Run("manifest-mismatch", func(t *testing.T) {
		bad := c
		bad.ManifestSHA256 = strings.Repeat("0", 64)
		runner, _ := New(bad)
		got, err := runner.Render(context.Background(), []byte(`{"schema_version":1}`))
		requireError(t, got, err, ErrUnavailable, "E_MANIFEST")
		assertNoOwnedContainers(t, c)
	})
	t.Run("cancellation", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		start := time.Now()
		got, err := r.Render(ctx, []byte(`{"schema_version":1,"mode":"hang"}`))
		requireError(t, got, err, context.DeadlineExceeded, "E_TIMEOUT")
		if time.Since(start) > 8*time.Second {
			t.Fatal("cancellation cleanup exceeded bound")
		}
		assertNoOwnedContainers(t, c)
	})
	t.Run("whole-render-deadline", func(t *testing.T) {
		start := time.Now()
		got, err := r.Render(context.Background(), []byte(`{"schema_version":1,"mode":"hang"}`))
		requireError(t, got, err, ErrLimit, "E_TIMEOUT")
		if time.Since(start) > 26*time.Second {
			t.Fatal("render plus cleanup exceeded bound")
		}
		assertNoOwnedContainers(t, c)
	})
	t.Run("already-canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		got, err := r.Render(ctx, []byte(`{"schema_version":1}`))
		requireError(t, got, err, context.Canceled, "E_CANCELED")
		assertNoOwnedContainers(t, c)
	})
	t.Run("image-unavailable", func(t *testing.T) {
		missing := c
		missing.ImageID = "sha256:" + strings.Repeat("0", 64)
		runner, _ := New(missing)
		got, err := runner.Render(context.Background(), []byte(`{"schema_version":1}`))
		requireError(t, got, err, ErrUnavailable, "E_UNAVAILABLE")
		assertNoOwnedContainers(t, c)
	})
}

func TestLocalRendererImage(t *testing.T) {
	c := localDocker(t)
	c.ImageID = os.Getenv("DOCUMENTRENDER_TEST_IMAGE")
	c.ManifestSHA256 = os.Getenv("DOCUMENTRENDER_TEST_MANIFEST")
	fixtureDir := os.Getenv("DOCUMENTRENDER_TEST_FIXTURES")
	if c.ImageID == "" || c.ManifestSHA256 == "" || fixtureDir == "" {
		t.Skip("saved renderer image, manifest pin and fixture directory are not configured")
	}
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"invoice", "credit_note", "multiscript"} {
		t.Run(name, func(t *testing.T) {
			input, err := os.ReadFile(filepath.Join(fixtureDir, name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			before := bytes.Clone(input)
			got, err := r.Render(context.Background(), input)
			if name == "multiscript" {
				requireError(t, got, err, ErrRender, "E_TEXT_FIDELITY")
			} else if err != nil || !validPDF(got.PDF) || got.SHA256 != sha256.Sum256(got.PDF) || got.ImageID != c.ImageID || got.ManifestSHA256 != c.ManifestSHA256 {
				t.Fatalf("actual renderer rejected %s: %v", name, err)
			}
			if !bytes.Equal(before, input) {
				t.Fatal("source changed")
			}
			assertNoOwnedContainers(t, c)
		})
	}
	t.Run("glyph-refusal", func(t *testing.T) {
		input, err := os.ReadFile(filepath.Join(fixtureDir, "invoice.json"))
		if err != nil {
			t.Fatal(err)
		}
		var snapshot map[string]any
		if err = json.Unmarshal(input, &snapshot); err != nil {
			t.Fatal(err)
		}
		snapshot["buyer"].(map[string]any)["name"] = "\U0010ffff"
		input, err = json.Marshal(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.Render(context.Background(), input)
		if !errors.Is(err, ErrRender) {
			t.Fatalf("glyph refusal: %v", err)
		}
		requireError(t, got, err, ErrRender, "E_GLYPH")
		assertNoOwnedContainers(t, c)
	})
}
