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
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const fixtureManifest = "{\"fixture\":1}\n"
const fixturePDF = "%PDF-1.7\n1 0 obj\n<< /Type /Catalog >>\nendobj\nxref\n0 2\n0000000000 65535 f \n0000000009 00000 n \ntrailer\n<< /Size 2 /Root 1 0 R >>\nstartxref\n45\n%%EOF\n"

type invocation struct {
	Args, Env []string
	Input     string
}

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], "--host=") {
		syscall.Exit(fakeDocker())
	}
	os.Exit(m.Run())
}

func option(args []string, key string) string {
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, key+"="); ok {
			return value
		}
	}
	return ""
}

func fakeDocker() int {
	dir := filepath.Dir(os.Args[0])
	modeBytes, _ := os.ReadFile(filepath.Join(dir, "mode"))
	mode := string(modeBytes)
	args := os.Args[3:]
	input, _ := io.ReadAll(os.Stdin)
	entry, _ := json.Marshal(invocation{Args: os.Args[1:], Env: os.Environ(), Input: string(input)})
	f, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 3
	}
	_, _ = f.Write(append(entry, '\n'))
	_ = f.Close()
	switch args[0] {
	case "info":
		if mode == "unavailable" {
			fmt.Fprintln(os.Stderr, "private-runtime-detail")
			return 1
		}
		info := `{"OSType":"linux","Architecture":"x86_64","MemoryLimit":true,"SwapLimit":true,"CPUCfsQuota":true,"PidsLimit":true}`
		if mode == "limits" {
			info = strings.Replace(info, `"PidsLimit":true`, `"PidsLimit":false`, 1)
		}
		if mode == "architecture" {
			info = strings.Replace(info, "x86_64", "aarch64", 1)
		}
		fmt.Print(info)
	case "image":
		if mode == "missing-image" {
			return 1
		}
		volumes := "null"
		if mode == "volumes" {
			volumes = `{"/data":{}}`
		}
		fmt.Printf(`{"Id":%q,"Os":"linux","Architecture":"amd64","Config":{"Volumes":%s}}`, "sha256:"+strings.Repeat("a", 64), volumes)
	case "run":
		name := option(args, "--name")
		_ = os.WriteFile(filepath.Join(dir, name), nil, 0600)
		if bytes.Contains([]byte(strings.Join(args, " ")), []byte("-c ")) {
			switch mode {
			case "manifest-overflow":
				_, _ = os.Stdout.Write(bytes.Repeat([]byte("x"), 64*1024+1))
				return 0
			case "manifest-stderr":
				fmt.Fprintln(os.Stderr, "private-detail")
				return 0
			case "manifest-exit":
				fmt.Print(fixtureManifest)
				return 1
			}
			if mode == "manifest-mismatch" {
				fmt.Print("wrong")
			} else {
				fmt.Print(fixtureManifest)
			}
			return 0
		}
		switch mode {
		case "orphan":
			child := exec.Command(os.Args[0], os.Args[1], os.Args[2], "orphan")
			child.Stdout = os.Stdout
			child.Stderr = os.Stderr
			if child.Start() != nil {
				return 3
			}
			_ = os.WriteFile(filepath.Join(dir, "orphan-pid"), []byte(strconv.Itoa(child.Process.Pid)), 0600)
			io.WriteString(os.Stdout, fixturePDF)
		case "hang", "cleanup-hang", "cleanup-failure":
			for {
				time.Sleep(time.Second)
			}
		case "stdout-overflow":
			_, _ = os.Stdout.Write(bytes.Repeat([]byte("x"), 10*1024*1024+1))
		case "stderr-overflow":
			_, _ = os.Stderr.Write(bytes.Repeat([]byte("x"), 4097))
		case "nonzero":
			io.WriteString(os.Stdout, fixturePDF)
			fmt.Fprintln(os.Stderr, "private-snapshot-secret")
			return 1
		case "known-code":
			io.WriteString(os.Stdout, fixturePDF)
			fmt.Fprintln(os.Stderr, "E_TEXT_FIDELITY")
			return 1
		case "code-plus-secret":
			fmt.Fprintln(os.Stderr, "E_GLYPH\nprivate-snapshot-secret")
			return 1
		case "stderr":
			io.WriteString(os.Stdout, fixturePDF)
			fmt.Fprintln(os.Stderr, " ")
		case "malformed":
			io.WriteString(os.Stdout, "%PDF-1.7\n%%EOF")
		case "runtime-exit":
			return 125
		default:
			io.WriteString(os.Stdout, fixturePDF)
		}
	case "orphan":
		for {
			time.Sleep(time.Second)
		}
	case "rm":
		name := args[len(args)-1]
		if mode == "cleanup-hang" && strings.HasSuffix(name, "-render") {
			for {
				time.Sleep(time.Second)
			}
		}
		if mode == "cleanup-failure" && strings.HasSuffix(name, "-render") {
			return 1
		}
		_ = os.Remove(filepath.Join(dir, name))
		fmt.Println(name)
	case "ps":
		if mode == "cleanup-visible" {
			fmt.Println("still-present")
		}
	default:
		return 2
	}
	return 0
}

func fakeRunner(t *testing.T, mode string) (*Runner, string) {
	t.Helper()
	c := testConfig(t)
	dir := t.TempDir()
	if err := os.Symlink(c.RuntimePath, filepath.Join(dir, "docker")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte(mode), 0600); err != nil {
		t.Fatal(err)
	}
	c.RuntimePath = filepath.Join(dir, "docker")
	digest := sha256.Sum256([]byte(fixtureManifest))
	c.ManifestSHA256 = hex.EncodeToString(digest[:])
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return r, dir
}

func calls(t *testing.T, dir string) []invocation {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var result []invocation
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var call invocation
		if err := json.Unmarshal(line, &call); err != nil {
			t.Fatal(err)
		}
		result = append(result, call)
	}
	return result
}

func TestProcessSuccessAndIsolation(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://untrusted:2375")
	t.Setenv("DOCKER_CONTEXT", "untrusted")
	t.Setenv("PRIVATE_SECRET", "never forward")
	r, dir := fakeRunner(t, "")
	input := []byte(" \n{\"schema_version\":1,\"text\":\"$(touch /bad); --privileged\"}\t")
	before := bytes.Clone(input)
	got, err := r.Render(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(input, before) || string(got.PDF) != fixturePDF || got.SHA256 != sha256.Sum256([]byte(fixturePDF)) || got.ImageID != r.config.ImageID || got.ManifestSHA256 != r.config.ManifestSHA256 {
		t.Fatal("result identity or input changed")
	}
	runs := 0
	names := map[string]bool{}
	for _, call := range calls(t, dir) {
		if call.Args[0] != "--host=unix://"+r.config.SocketPath || !strings.HasPrefix(call.Args[1], "--config=") {
			t.Fatal("daemon or config is ambient")
		}
		for _, v := range call.Env {
			if strings.HasPrefix(v, "DOCKER_") || strings.HasPrefix(v, "PRIVATE_SECRET=") {
				t.Fatal("inherited environment exposed")
			}
		}
		if call.Args[2] != "run" {
			continue
		}
		runs++
		joined := strings.Join(call.Args, " ")
		for _, required := range []string{"--pull=never", "--no-healthcheck", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges:true", "--cpus=1", "--memory=512m", "--memory-swap=512m", "--pids-limit=32", "--user=65532:65532", "--log-driver=none", "--ipc=none", "--label=ao.session=documentrender-test", "--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=64m,uid=65532,gid=65532", "--entrypoint=/opt/renderer/venv/bin/python", r.config.ImageID} {
			if !strings.Contains(joined, required) {
				t.Errorf("missing constraint %s", required)
			}
		}
		name := option(call.Args, "--name")
		if name == "" || names[name] {
			t.Fatal("container name reused")
		}
		names[name] = true
		if strings.Contains(joined, "touch /bad") {
			t.Fatal("payload interpolated")
		}
		if strings.HasSuffix(name, "-render") && call.Input != string(input) {
			t.Fatal("stdin changed")
		}
		if strings.HasSuffix(name, "-manifest") && call.Input != "" {
			t.Fatal("snapshot sent to manifest probe")
		}
	}
	if runs != 2 {
		t.Fatalf("runs=%d, want manifest and render once", runs)
	}
}

func TestProcessFailuresDiscardOutput(t *testing.T) {
	for _, tc := range []struct {
		mode, code string
		target     error
		runs       int
	}{
		{"unavailable", "E_UNAVAILABLE", ErrUnavailable, 0}, {"limits", "E_UNAVAILABLE", ErrUnavailable, 0}, {"architecture", "E_UNAVAILABLE", ErrUnavailable, 0}, {"missing-image", "E_UNAVAILABLE", ErrUnavailable, 0}, {"volumes", "E_UNAVAILABLE", ErrUnavailable, 0},
		{"manifest-mismatch", "E_MANIFEST", ErrUnavailable, 1}, {"manifest-overflow", "E_OUTPUT_SIZE", ErrLimit, 1}, {"manifest-stderr", "E_STDERR", ErrRender, 1}, {"manifest-exit", "E_RENDER", ErrRender, 1}, {"stdout-overflow", "E_OUTPUT_SIZE", ErrLimit, 2}, {"stderr-overflow", "E_STDERR_SIZE", ErrLimit, 2}, {"nonzero", "E_RENDER", ErrRender, 2}, {"known-code", "E_TEXT_FIDELITY", ErrRender, 2}, {"code-plus-secret", "E_RENDER", ErrRender, 2}, {"stderr", "E_STDERR", ErrRender, 2}, {"malformed", "E_PDF", ErrRender, 2}, {"runtime-exit", "E_UNAVAILABLE", ErrUnavailable, 2}, {"cleanup-visible", "E_CLEANUP_UNCONFIRMED", ErrUnavailable, 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			r, dir := fakeRunner(t, tc.mode)
			input := []byte(`{"schema_version":1,"secret":"private-snapshot-secret"}`)
			before := bytes.Clone(input)
			got, err := r.Render(context.Background(), input)
			requireError(t, got, err, tc.target, tc.code)
			if !bytes.Equal(input, before) {
				t.Fatal("input mutated")
			}
			n := 0
			for _, call := range calls(t, dir) {
				if call.Args[2] == "run" {
					n++
				}
			}
			if n != tc.runs {
				t.Fatalf("run attempts=%d want %d", n, tc.runs)
			}
		})
	}
}

func TestCancellationAndIndependentCleanup(t *testing.T) {
	for _, mode := range []string{"hang", "cleanup-failure", "cleanup-hang"} {
		t.Run(mode, func(t *testing.T) {
			r, dir := fakeRunner(t, mode)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			type outcome struct {
				result Result
				err    error
			}
			done := make(chan outcome, 1)
			go func() { result, err := r.Render(ctx, []byte(`{"schema_version":1}`)); done <- outcome{result, err} }()
			deadline := time.After(8 * time.Second)
			for {
				found := false
				for _, call := range calls(t, dir) {
					if call.Args[2] == "run" && strings.HasSuffix(option(call.Args, "--name"), "-render") {
						found = true
					}
				}
				if found {
					break
				}
				select {
				case <-deadline:
					t.Fatal("render never started")
				case <-time.After(10 * time.Millisecond):
				}
			}
			started := time.Now()
			cancel()
			var got outcome
			select {
			case got = <-done:
			case <-time.After(7 * time.Second):
				t.Fatal("cleanup exceeded independent bound")
			}
			code := "E_CANCELED"
			if mode != "hang" {
				code = "E_CLEANUP_UNCONFIRMED"
			}
			requireError(t, got.result, got.err, context.Canceled, code)
			if time.Since(started) > 6*time.Second {
				t.Fatal("cleanup bound exceeded")
			}
			removals := 0
			for _, call := range calls(t, dir) {
				if call.Args[2] == "rm" {
					removals++
				}
			}
			if removals != 2 {
				t.Fatalf("cleanup attempts=%d", removals)
			}
		})
	}
}

func TestNoDispatchForCanceledOrInvalid(t *testing.T) {
	r, dir := fakeRunner(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = r.Render(ctx, []byte(`{"schema_version":1}`))
	_, _ = r.Render(context.Background(), []byte("{}"))
	if len(calls(t, dir)) != 0 {
		t.Fatal("dispatched rejected request")
	}
}

func TestExpiredDeadlineBeforeDispatch(t *testing.T) {
	r, dir := fakeRunner(t, "")
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	got, err := r.Render(ctx, []byte(`{"schema_version":1}`))
	requireError(t, got, err, ErrLimit, "E_TIMEOUT")
	if !errors.Is(err, context.DeadlineExceeded) || len(calls(t, dir)) != 0 {
		t.Fatal("deadline lost or request dispatched")
	}
}

func TestMaximumInputPassesThroughUnchanged(t *testing.T) {
	r, dir := fakeRunner(t, "")
	input := []byte(`{"schema_version":1}`)
	input = append(input, bytes.Repeat([]byte(" "), 256*1024-len(input))...)
	_, err := r.Render(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range calls(t, dir) {
		if strings.HasSuffix(option(call.Args, "--name"), "-render") && call.Input != string(input) {
			t.Fatal("boundary input changed")
		}
	}
}

func TestExitedClientCannotLeaveRunningChild(t *testing.T) {
	r, dir := fakeRunner(t, "orphan")
	got, err := r.Render(context.Background(), []byte(`{"schema_version":1}`))
	requireError(t, got, err, ErrUnavailable, "E_UNAVAILABLE")
	data, err := os.ReadFile(filepath.Join(dir, "orphan-pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		status, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if errors.Is(err, os.ErrNotExist) || bytes.Contains(status, []byte(") Z ")) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("client child still running after bounded pipe close")
}

func TestPDFFraming(t *testing.T) {
	for _, tc := range []struct {
		data  string
		valid bool
	}{
		{fixturePDF, true}, {strings.TrimRight(fixturePDF, "\n") + "\r\n", true}, {"", false}, {"junk" + fixturePDF, false}, {strings.Replace(fixturePDF, "45\n%%EOF", "99999\n%%EOF", 1), false}, {strings.Replace(fixturePDF, "45\n%%EOF", "-1\n%%EOF", 1), false}, {fixturePDF + "junk", false}, {"%PDF-1.7\n%%EOF\n", false}, {strings.Replace(fixturePDF, "1.7", "9.9", 1), false},
	} {
		if got := validPDF([]byte(tc.data)); got != tc.valid {
			t.Errorf("framing=%v want %v for length %s", got, tc.valid, strconv.Itoa(len(tc.data)))
		}
	}
}
