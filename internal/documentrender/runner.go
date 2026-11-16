package documentrender

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Config selects an existing local worker runtime. Pins identify supplied content;
// they do not attest its provenance or approve a financial document.
type Config struct{ RuntimePath, SocketPath, ImageID, ManifestSHA256, SessionID string }
type Result struct {
	PDF                     []byte
	SHA256                  [32]byte
	ImageID, ManifestSHA256 string
}

// Error exposes only a safe code. Cause contains classification and cancellation
// sentinels, never runtime diagnostics or document text.
type Error struct {
	Code  string
	Cause error
}

func (e *Error) Error() string { return e.Code }
func (e *Error) Unwrap() error { return e.Cause }

var (
	ErrInvalid     = errors.New("invalid render request")
	ErrUnavailable = errors.New("render runtime unavailable")
	ErrLimit       = errors.New("render limit exceeded")
	ErrRender      = errors.New("render rejected")
)

type Runner struct{ config Config }

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var sessionPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

func fault(code string, cause error) error { return &Error{Code: code, Cause: cause} }

func New(c Config) (*Runner, error) {
	if !filepath.IsAbs(c.RuntimePath) || strings.ContainsRune(c.RuntimePath, 0) ||
		!strings.HasPrefix(c.ImageID, "sha256:") || !digestPattern.MatchString(strings.TrimPrefix(c.ImageID, "sha256:")) ||
		!digestPattern.MatchString(c.ManifestSHA256) || !sessionPattern.MatchString(c.SessionID) ||
		(c.SocketPath != "" && (!filepath.IsAbs(c.SocketPath) || strings.ContainsRune(c.SocketPath, 0))) {
		return nil, fault("E_INVALID", ErrInvalid)
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return nil, fault("E_UNAVAILABLE", ErrUnavailable)
	}
	executable, err := os.Stat(c.RuntimePath)
	if err != nil || !executable.Mode().IsRegular() || executable.Mode()&0111 == 0 {
		return nil, fault("E_UNAVAILABLE", ErrUnavailable)
	}
	socket, err := os.Stat(c.SocketPath)
	if err != nil || socket.Mode()&os.ModeSocket == 0 {
		return nil, fault("E_UNAVAILABLE", ErrUnavailable)
	}
	return &Runner{config: c}, nil
}

func validateInput(snapshot []byte) error {
	if len(snapshot) > 256*1024 {
		return fault("E_INPUT_SIZE", ErrLimit)
	}
	if !utf8.Valid(snapshot) || !json.Valid(snapshot) {
		return fault("E_INVALID", ErrInvalid)
	}
	d := json.NewDecoder(bytes.NewReader(snapshot))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return fault("E_INVALID", ErrInvalid)
	}
	seen := make(map[string]bool)
	version := false
	for d.More() {
		token, err = d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return fault("E_INVALID", ErrInvalid)
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return fault("E_INVALID", ErrInvalid)
		}
		if key == "schema_version" {
			version = bytes.Equal(bytes.TrimSpace(value), []byte("1"))
		}
	}
	if _, err = d.Token(); err != nil || !version {
		return fault("E_INVALID", ErrInvalid)
	}
	if _, err = d.Token(); err != io.EOF {
		return fault("E_INVALID", ErrInvalid)
	}
	return nil
}

func (r *Runner) Render(ctx context.Context, snapshot []byte) (Result, error) {
	if ctx == nil || r == nil {
		return Result{}, fault("E_INVALID", ErrInvalid)
	}
	if err := contextFailure(ctx); err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := validateInput(snapshot); err != nil {
		return Result{}, err
	}
	configDir, err := os.MkdirTemp("", "documentrender-config-")
	if err != nil {
		return Result{}, fault("E_UNAVAILABLE", ErrUnavailable)
	}
	defer os.RemoveAll(configDir)
	d := dockerClient{config: r.config, configDir: configDir}
	if err = d.preflight(ctx); err != nil {
		return Result{}, err
	}
	manifest, err := d.container(ctx, "manifest", nil, 64*1024, []string{"-c", manifestCommand})
	if err != nil {
		return Result{}, err
	}
	digest := sha256.Sum256(manifest)
	if hex.EncodeToString(digest[:]) != r.config.ManifestSHA256 {
		return Result{}, fault("E_MANIFEST", ErrUnavailable)
	}
	pdf, err := d.container(ctx, "render", snapshot, 10*1024*1024, []string{"-m", "lawyerbano_renderer"})
	if err != nil {
		return Result{}, err
	}
	if !validPDF(pdf) {
		return Result{}, fault("E_PDF", ErrRender)
	}
	result := Result{PDF: pdf, SHA256: sha256.Sum256(pdf), ImageID: r.config.ImageID, ManifestSHA256: r.config.ManifestSHA256}
	if err := contextFailure(ctx); err != nil {
		return Result{}, err
	}
	return result, nil
}

const manifestCommand = `import pathlib,sys; sys.stdout.buffer.write(pathlib.Path("/opt/renderer/src/lawyerbano_renderer/manifest.json").read_bytes())`

type dockerClient struct {
	config    Config
	configDir string
}

func (d dockerClient) args(args ...string) []string {
	return append([]string{"--host=unix://" + d.config.SocketPath, "--config=" + d.configDir}, args...)
}

func (d dockerClient) preflight(ctx context.Context) error {
	info := execute(ctx, d.config.RuntimePath, d.args("info", "--format={{json .}}"), nil, 64*1024)
	if err := info.failure(ctx); err != nil {
		return preflightError(err)
	}
	var host struct {
		OSType, Architecture                           string
		MemoryLimit, SwapLimit, CPUCfsQuota, PidsLimit bool
	}
	if json.Unmarshal(info.stdout, &host) != nil || host.OSType != "linux" || (host.Architecture != "x86_64" && host.Architecture != "amd64") || !host.MemoryLimit || !host.SwapLimit || !host.CPUCfsQuota || !host.PidsLimit {
		return fault("E_UNAVAILABLE", ErrUnavailable)
	}
	image := execute(ctx, d.config.RuntimePath, d.args("image", "inspect", "--format={{json .}}", d.config.ImageID), nil, 64*1024)
	if err := image.failure(ctx); err != nil {
		return preflightError(err)
	}
	var metadata struct {
		ID           string `json:"Id"`
		OS           string `json:"Os"`
		Architecture string
		Config       struct{ Volumes map[string]json.RawMessage }
	}
	if json.Unmarshal(image.stdout, &metadata) != nil || metadata.ID != d.config.ImageID || metadata.OS != "linux" || metadata.Architecture != "amd64" || len(metadata.Config.Volumes) != 0 {
		return fault("E_UNAVAILABLE", ErrUnavailable)
	}
	return nil
}

func preflightError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fault("E_UNAVAILABLE", ErrUnavailable)
}

func (d dockerClient) container(ctx context.Context, phase string, input []byte, maxOutput int, command []string) ([]byte, error) {
	if err := contextFailure(ctx); err != nil {
		return nil, err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, fault("E_UNAVAILABLE", ErrUnavailable)
	}
	name := "documentrender-" + hex.EncodeToString(nonce[:]) + "-" + phase
	args := []string{
		"run", "--pull=never", "--no-healthcheck", "--name=" + name,
		"--label=ao.session=" + d.config.SessionID, "--network=none", "--read-only",
		"--cap-drop=ALL", "--security-opt=no-new-privileges:true", "--cpus=1",
		"--memory=512m", "--memory-swap=512m", "--pids-limit=32",
		"--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=64m,uid=65532,gid=65532",
		"--user=65532:65532", "--log-driver=none", "--ipc=none", "--ulimit=core=0",
		"--interactive", "--entrypoint=/opt/renderer/venv/bin/python", d.config.ImageID,
	}
	args = append(args, command...)
	result := execute(ctx, d.config.RuntimePath, d.args(args...), input, maxOutput)
	err := result.failure(ctx)
	if result.started {
		// The client may have been killed while the daemon still owns the container.
		// A failed removal is uncertain even when a subsequent listing looks empty.
		if cleanupErr := d.cleanup(name); cleanupErr != nil {
			return nil, fault("E_CLEANUP_UNCONFIRMED", errors.Join(ErrUnavailable, err))
		}
	}
	if err != nil {
		return nil, err
	}
	if err = contextFailure(ctx); err != nil {
		return nil, err
	}
	return result.stdout, nil
}

func (d dockerClient) cleanup(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	removed := execute(ctx, d.config.RuntimePath, d.args("rm", "--force", "--", name), nil, 4096)
	if removed.failure(ctx) != nil {
		return ErrUnavailable
	}
	listed := execute(ctx, d.config.RuntimePath, d.args("ps", "--all", "--quiet", "--no-trunc", "--filter=name=^/"+name+"$", "--filter=label=ao.session="+d.config.SessionID), nil, 4096)
	if listed.failure(ctx) != nil || len(bytes.TrimSpace(listed.stdout)) != 0 {
		return ErrUnavailable
	}
	return nil
}

func contextFailure(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fault("E_TIMEOUT", errors.Join(ErrLimit, context.DeadlineExceeded))
	}
	if err := ctx.Err(); err != nil {
		return fault("E_CANCELED", err)
	}
	return nil
}

var pdfHeader = regexp.MustCompile(`^%PDF-(1\.[0-7]|2\.0)(\r\n|\n|\r)`)
var xrefObject = regexp.MustCompile(`^[0-9]+ [0-9]+ obj[\r\n ]`)

// Framing is a transport check; the renderer owns PDF structure and fidelity.
func validPDF(data []byte) bool {
	if len(data) > 10*1024*1024 || !pdfHeader.Match(data) {
		return false
	}
	start := bytes.LastIndex(data, []byte("\nstartxref"))
	if start < 0 {
		return false
	}
	tail := strings.Fields(string(data[start:]))
	if len(tail) != 3 || tail[0] != "startxref" || tail[2] != "%%EOF" {
		return false
	}
	offset, err := strconv.ParseUint(tail[1], 10, 64)
	if err != nil || offset == 0 || offset >= uint64(start) {
		return false
	}
	xref := data[int(offset):start]
	return bytes.HasPrefix(xref, []byte("xref\n")) || bytes.HasPrefix(xref, []byte("xref\r")) || xrefObject.Match(xref)
}
