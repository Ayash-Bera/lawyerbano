//go:build linux

package attachments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

type ManagedScanner struct {
	options                                                            ScannerOptions
	config                                                             ManagedConfig
	daemon                                                             *ClamdScanner
	cmd                                                                *exec.Cmd
	done                                                               chan struct{}
	closeOnce                                                          sync.Once
	dir, configPath, configHash, runtimeHash, databaseHash, generation string
	version                                                            scannerVersion
	gate                                                               chan struct{}
	inputs                                                             map[string]os.FileInfo
}

func hashFile(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, contextReader{ctx, f}); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func immutableFile(path string) error {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&022 != 0 {
		return ErrUnavailable
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 {
		return ErrUnavailable
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(path, &fs) != nil || fs.Flags&1 == 0 {
		return ErrUnavailable
	}
	return nil
}

func verifyFiles(ctx context.Context, files map[string]string) (string, error) {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	h := sha256.New()
	for _, p := range paths {
		if err := immutableFile(p); err != nil {
			return "", fmt.Errorf("immutable input %s: %w", filepath.Base(p), err)
		}
		actual, err := hashFile(ctx, p)
		if err != nil || actual != files[p] {
			return "", fmt.Errorf("input digest %s: %w", filepath.Base(p), ErrUnavailable)
		}
		fmt.Fprintf(h, "%s\x00%s\n", p, actual)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func NewManagedScanner(ctx context.Context, options ScannerOptions) (scanner *ManagedScanner, err error) {
	stage := "configuration"
	defer func() {
		if err != nil {
			err = fmt.Errorf("initialize managed scanner (%s): %w", stage, err)
		}
	}()
	if os.Geteuid() == 0 {
		return nil, ErrUnavailable
	}
	if err = managedLimits(); err != nil {
		return nil, err
	}
	c, err := ReadManagedConfig(options)
	if err != nil {
		return nil, err
	}
	s := &ManagedScanner{options: options, config: c, gate: make(chan struct{}, 1)}
	defer func() {
		if err != nil {
			_ = s.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	stage = "runtime inventory"
	if s.runtimeHash, err = verifyFiles(ctx, c.RuntimeFiles); err != nil {
		return nil, err
	}
	if err = verifyExecutableClosure(c); err != nil {
		return nil, err
	}
	dbs := map[string]string{}
	for name, h := range c.Databases {
		dbs[filepath.Join(c.DatabaseDirectory, name)] = h
	}
	if s.databaseHash, err = verifyFiles(ctx, dbs); err != nil {
		return nil, err
	}
	s.inputs = map[string]os.FileInfo{}
	for p := range c.RuntimeFiles {
		s.inputs[p], err = os.Stat(p)
		if err != nil {
			return nil, err
		}
	}
	for p := range dbs {
		s.inputs[p], err = os.Stat(p)
		if err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(c.DatabaseDirectory)
	if err != nil || len(entries) != 3 {
		return nil, ErrUnavailable
	}
	for _, entry := range entries {
		if c.Databases[entry.Name()] == "" {
			return nil, ErrUnavailable
		}
	}
	for _, p := range []string{c.Clamd, c.Sigtool, c.QPDF, c.Limiter} {
		f, e := os.Open(p)
		if e != nil {
			return nil, ErrUnavailable
		}
		var magic [4]byte
		_, e = io.ReadFull(f, magic[:])
		_ = f.Close()
		if e != nil || string(magic[:]) != "\x7fELF" {
			return nil, ErrUnavailable
		}
	}
	for name := range c.Databases {
		stage = "official database verification"
		out, e := s.execute(ctx, c.Sigtool, []string{"--info=" + filepath.Join(c.DatabaseDirectory, name)}, 16384, 4<<30)
		if e != nil || !bytes.Contains(out, []byte("Verification OK.")) {
			return nil, ErrUnavailable
		}
		if strings.HasPrefix(name, "daily.") {
			s.version, err = dailyDatabaseVersion(filepath.Join(c.DatabaseDirectory, name), options.MaxSignatureAge, time.Now().UTC())
			if err != nil {
				return nil, err
			}
		}
	}
	stage = "PDF tool version"
	out, err := s.execute(ctx, c.QPDF, []string{"--version"}, 4096, 512<<20)
	if err != nil || !bytes.HasPrefix(out, []byte("qpdf version 12.4.2\n")) {
		return nil, ErrUnavailable
	}
	stage = "owned process startup"
	info, err := os.Stat(c.SpoolDirectory)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, fmt.Errorf("private spool directory required: %w", ErrUnavailable)
	}
	if s.dir, err = os.MkdirTemp(c.SpoolDirectory, "managed-scanner-"); err != nil {
		return nil, err
	}
	address := filepath.Join(s.dir, "engine.sock")
	config := fmt.Sprintf("Foreground yes\nLocalSocket %s\nLocalSocketMode 0600\nFixStaleSocket no\nDatabaseDirectory %s\nTemporaryDirectory %s\nOfficialDatabaseOnly yes\nScanPDF yes\nScanArchive yes\nHeuristicAlerts yes\nAlertEncryptedArchive yes\nAlertEncryptedDoc yes\nAlertExceedsMax yes\nStreamMaxLength %d\nMaxFileSize %d\nMaxScanSize %d\nMaxRecursion 4\nMaxFiles 256\nMaxScanTime 10000\nMaxThreads 1\nMaxQueue 2\nReadTimeout 15\nCommandReadTimeout 2\nSendBufTimeout 500\nSelfCheck 0\nConcurrentDatabaseReload no\nBytecode yes\nBytecodeSecurity TrustSigned\nBytecodeMode ForceInterpreter\nBytecodeTimeout 1000\nExitOnOOM yes\n", address, c.DatabaseDirectory, s.dir, options.MaxBytes, options.MaxBytes, 2*resourceMaxBytes)
	s.configPath = filepath.Join(s.dir, "clamd.conf")
	if err = os.WriteFile(s.configPath, []byte(config), 0400); err != nil {
		return nil, err
	}
	s.configHash = fmt.Sprintf("%x", sha256.Sum256([]byte(config)))
	s.cmd = exec.Command(c.Limiter, "--as=4294967296", "--nofile=128", "--", c.Clamd, "--config-file="+s.configPath)
	s.cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C"}
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	log := &cappedOutput{limit: 32768}
	s.cmd.Stdout, s.cmd.Stderr = log, log
	if err = s.cmd.Start(); err != nil {
		return nil, fmt.Errorf("start owned engine: %w", err)
	}
	s.done = make(chan struct{})
	go func() { _ = s.cmd.Wait(); close(s.done) }()
	legacy := options
	legacy.Network, legacy.Address, legacy.ParserPolicyVersion = "unix", address, "text-prose-v3"
	s.daemon, err = NewClamdScanner(legacy)
	if err != nil {
		return nil, err
	}
	s.daemon.peerPID = s.cmd.Process.Pid
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ErrUnavailable
		case <-s.done:
			return nil, fmt.Errorf("scanner startup rejected: %s: %w", strings.TrimSpace(log.buffer.String()), ErrUnavailable)
		case <-ticker.C:
		}
		probe, stop := context.WithTimeout(ctx, 250*time.Millisecond)
		v, e := s.daemon.version(probe)
		stop()
		if e != nil {
			continue
		}
		if v != s.version {
			return nil, fmt.Errorf("unexpected engine version: %w", ErrUnavailable)
		}
		break
	}
	stage = "process continuity"
	if err = s.verify(ctx); err != nil {
		return nil, err
	}
	for _, probe := range []struct{ body, want string }{{"Nonproduction scanner health check.\n", "clean"}, {"X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*", "infected"}} {
		stage = "real detection probes"
		obj := FrozenObject{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(probe.body))), Bytes: int64(len(probe.body))}
		e, e2 := s.daemon.Scan(ctx, obj, io.NopCloser(strings.NewReader(probe.body)))
		if e2 != nil || e.Malware != probe.want {
			return nil, ErrUnavailable
		}
	}
	if err = s.verify(ctx); err != nil {
		return nil, err
	}
	s.generation = uuid.NewString()
	return s, nil
}

func dailyDatabaseVersion(path string, maxAge time.Duration, now time.Time) (scannerVersion, error) {
	f, err := os.Open(path)
	if err != nil {
		return scannerVersion{}, ErrUnavailable
	}
	defer f.Close()
	var header [512]byte
	if _, err = io.ReadFull(f, header[:]); err != nil {
		return scannerVersion{}, ErrUnavailable
	}
	fields := strings.Split(strings.TrimSpace(string(header[:])), ":")
	if len(fields) != 9 || fields[0] != "ClamAV-VDB" {
		return scannerVersion{}, ErrUnavailable
	}
	version, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || version < 1 {
		return scannerVersion{}, ErrUnavailable
	}
	stamp, err := strconv.ParseInt(fields[8], 10, 64)
	if err != nil || stamp < 1 {
		return scannerVersion{}, ErrUnavailable
	}
	updated := time.Unix(stamp, 0).UTC()
	if updated.After(now) || !now.Before(updated.Add(maxAge)) {
		return scannerVersion{}, ErrUnavailable
	}
	return scannerVersion{engine: "ClamAV 1.4.7", signature: fields[2], updated: updated}, nil
}

func (s *ManagedScanner) verify(ctx context.Context) error {
	if err := managedLimits(); err != nil {
		return err
	}
	if s == nil || s.cmd == nil || s.done == nil {
		return ErrUnavailable
	}
	select {
	case <-s.done:
		return ErrUnavailable
	default:
	}
	actual, err := hashFile(ctx, s.configPath)
	if err != nil || actual != s.configHash {
		return ErrUnavailable
	}
	actual, err = verifyFiles(ctx, s.config.RuntimeFiles)
	if err != nil || actual != s.runtimeHash {
		return ErrUnavailable
	}
	dbs := map[string]string{}
	for name, h := range s.config.Databases {
		dbs[filepath.Join(s.config.DatabaseDirectory, name)] = h
	}
	actual, err = verifyFiles(ctx, dbs)
	if err != nil || actual != s.databaseHash {
		return ErrUnavailable
	}
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", s.cmd.Process.Pid))
	if err != nil || exe != s.config.Clamd {
		return ErrUnavailable
	}
	maps, err := os.ReadFile(fmt.Sprintf("/proc/%d/maps", s.cmd.Process.Pid))
	if err != nil {
		return ErrUnavailable
	}
	for _, line := range strings.Split(string(maps), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.Contains(fields[1], "x") {
			continue
		}
		if len(fields) == 6 && (fields[5] == "[vdso]" || fields[5] == "[vsyscall]") {
			continue
		}
		if len(fields) != 6 || s.config.RuntimeFiles[fields[5]] == "" {
			return ErrUnavailable
		}
	}
	v, err := s.daemon.version(ctx)
	if err != nil || v != s.version {
		return ErrUnavailable
	}
	return nil
}

func verifyExecutableClosure(c ManagedConfig) error {
	// The pinned musl runtime uses these defaults without loader override files.
	for _, p := range []string{"/etc/ld-musl-x86_64.path", "/etc/ld.so.preload"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			return ErrUnavailable
		}
	}
	seen := map[string]bool{}
	var visit func(string) error
	visit = func(path string) error {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || c.RuntimeFiles[resolved] == "" {
			return ErrUnavailable
		}
		if seen[resolved] {
			return nil
		}
		seen[resolved] = true
		f, err := elf.Open(resolved)
		if err != nil {
			return ErrUnavailable
		}
		defer f.Close()
		for _, program := range f.Progs {
			if program.Type == elf.PT_INTERP {
				body, err := io.ReadAll(io.LimitReader(program.Open(), 4097))
				if err != nil || string(body) != "/lib/ld-musl-x86_64.so.1\x00" {
					return ErrUnavailable
				}
				if err = visit(strings.TrimSuffix(string(body), "\x00")); err != nil {
					return err
				}
			}
		}
		dirs := []string{"/lib", "/usr/local/lib", "/usr/lib"}
		for _, tag := range []elf.DynTag{elf.DT_RPATH, elf.DT_RUNPATH} {
			entries, err := f.DynString(tag)
			if err != nil {
				return ErrUnavailable
			}
			for _, entry := range entries {
				for _, dir := range strings.Split(entry, ":") {
					dir = strings.ReplaceAll(dir, "$ORIGIN", filepath.Dir(resolved))
					if !filepath.IsAbs(dir) || strings.Contains(dir, "$") {
						return ErrUnavailable
					}
					dirs = append(dirs, filepath.Clean(dir))
				}
			}
		}
		needed, err := f.ImportedLibraries()
		if err != nil {
			return ErrUnavailable
		}
		for _, name := range needed {
			if filepath.Base(name) != name {
				return ErrUnavailable
			}
			found := false
			for _, dir := range dirs {
				candidate := filepath.Join(dir, name)
				if _, err := os.Stat(candidate); err == nil {
					if err = visit(candidate); err != nil {
						return err
					}
					found = true
				}
			}
			if !found {
				return ErrUnavailable
			}
		}
		return nil
	}
	for _, p := range []string{c.Clamd, c.Sigtool, c.QPDF, c.Limiter} {
		if err := visit(p); err != nil {
			return err
		}
	}
	return nil
}

func (s *ManagedScanner) ReleaseReady() bool {
	if s == nil || s.generation == "" {
		return false
	}
	if managedLimits() != nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	actual, err := hashFile(ctx, s.configPath)
	if err != nil || actual != s.configHash {
		return false
	}
	for p, prior := range s.inputs {
		info, err := os.Stat(p)
		if err != nil || immutableFile(p) != nil || !os.SameFile(prior, info) || info.Size() != prior.Size() || info.ModTime() != prior.ModTime() {
			return false
		}
	}
	v, err := s.daemon.version(ctx)
	return err == nil && v == s.version
}

func managedLimits() error {
	for name, maximum := range map[string]int64{"memory.max": 4 << 30, "pids.max": 128} {
		body, err := os.ReadFile("/sys/fs/cgroup/" + name)
		if err != nil {
			return ErrUnavailable
		}
		value, err := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64)
		if err != nil || value < 1 || value > maximum {
			return ErrUnavailable
		}
	}
	body, err := os.ReadFile("/sys/fs/cgroup/cpu.max")
	if err != nil {
		return ErrUnavailable
	}
	fields := strings.Fields(string(body))
	if len(fields) != 2 {
		return ErrUnavailable
	}
	quota, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return ErrUnavailable
	}
	period, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || period < 1000 || period > 1000000 || quota < 1 || quota > 2*period {
		return ErrUnavailable
	}
	return nil
}

func (s *ManagedScanner) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		if s.cmd != nil && s.cmd.Process != nil {
			_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
			if s.done != nil {
				<-s.done
			}
		}
		if s.dir != "" {
			_ = os.RemoveAll(s.dir)
		}
	})
	return nil
}

func (s *ManagedScanner) Scan(ctx context.Context, object FrozenObject, source io.ReadCloser) (ScanEvidence, error) {
	if source == nil {
		return ScanEvidence{}, ErrUnavailable
	}
	source = &scanSource{ReadCloser: source}
	defer source.Close()
	ctx, cancel := context.WithTimeout(ctx, s.options.Timeout)
	defer cancel()
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return ScanEvidence{}, ctx.Err()
	}
	stop := context.AfterFunc(ctx, func() { _ = source.Close(); _ = s.Close() })
	defer stop()
	if !validHash(object.SHA256) || object.Bytes <= 0 || object.Bytes > s.options.MaxBytes {
		return ScanEvidence{}, ErrValidation
	}
	if err := s.verify(ctx); err != nil {
		return ScanEvidence{}, err
	}
	data, err := io.ReadAll(io.LimitReader(contextReader{ctx, source}, object.Bytes+1))
	if err != nil || int64(len(data)) != object.Bytes || fmt.Sprintf("%x", sha256.Sum256(data)) != object.SHA256 {
		return ScanEvidence{}, ErrIntegrity
	}
	e, err := s.daemon.Scan(ctx, object, io.NopCloser(bytes.NewReader(data)))
	if err != nil {
		return ScanEvidence{}, err
	}
	if e.Malware == "clean" {
		var scanErr error
		inspectContent := func(ctx context.Context, content []byte) error {
			part := FrozenObject{SHA256: fmt.Sprintf("%x", sha256.Sum256(content)), Bytes: int64(len(content))}
			observed, err := s.daemon.Scan(ctx, part, io.NopCloser(bytes.NewReader(content)))
			if err != nil {
				scanErr = err
				return err
			}
			if observed.Malware != "clean" {
				e.Malware, e.Coverage, e.Reason, e.Format = observed.Malware, observed.Coverage, observed.Reason, ""
				return ErrValidation
			}
			return nil
		}
		format, inspectErr := (formatInspector{pdf: s.pdf, scan: inspectContent}).inspect(ctx, data, true)
		if scanErr != nil {
			return ScanEvidence{}, scanErr
		}
		if e.Malware == "clean" && inspectErr != nil {
			e.Coverage, e.Format, e.Reason = "unsupported", "", "unsupported_resource_structure"
		} else if e.Malware == "clean" {
			e.Coverage, e.Format, e.Reason = "complete", format, ""
		}
	}
	if err = s.verify(ctx); err != nil {
		return ScanEvidence{}, err
	}
	if err = source.Close(); err != nil {
		return ScanEvidence{}, err
	}
	e.ConfigVersion = s.options.ConfigVersion
	e.ParserPolicyVersion = ResourceParserVersion
	e.RuntimeGeneration = s.generation
	e.RuntimeSHA256 = s.runtimeHash
	e.DatabaseSHA256 = s.databaseHash
	e.ObservedConfigSHA256 = s.configHash
	e.FinishedAt = time.Now().UTC()
	return e, nil
}

type cappedOutput struct {
	sync.Mutex
	buffer   bytes.Buffer
	limit    int
	overflow bool
	cancel   context.CancelFunc
}

func (w *cappedOutput) Write(p []byte) (int, error) {
	w.Lock()
	defer w.Unlock()
	n := len(p)
	if n > w.limit-w.buffer.Len() {
		w.overflow = true
		if w.cancel != nil {
			w.cancel()
		}
		return n, ErrUnavailable
	}
	return w.buffer.Write(p)
}

func (s *ManagedScanner) execute(ctx context.Context, tool string, args []string, limit int, memory int64) ([]byte, error) {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &cappedOutput{limit: limit, cancel: cancel}
	stderr := &cappedOutput{limit: 16384, cancel: cancel}
	args = append([]string{"--as=" + strconv.FormatInt(memory, 10), "--cpu=10", "--fsize=67108864", "--nofile=64", "--", tool}, args...)
	cmd := exec.CommandContext(child, s.config.Limiter, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C"}
	cmd.Stdout, cmd.Stderr = out, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 200 * time.Millisecond
	err := cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if err != nil || out.overflow || stderr.overflow || stderr.buffer.Len() != 0 {
		return nil, ErrUnavailable
	}
	return out.buffer.Bytes(), nil
}

func (s *ManagedScanner) pdf(ctx context.Context, data []byte) ([]byte, error) {
	f, err := os.CreateTemp(s.dir, "original-*.pdf")
	if err != nil {
		return nil, err
	}
	path := f.Name()
	defer os.Remove(path)
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return nil, ErrUnavailable
	}
	if _, err = s.execute(ctx, s.config.QPDF, []string{"--check", path}, 16384, 512<<20); err != nil {
		return nil, err
	}
	return s.execute(ctx, s.config.QPDF, []string{"--json=2", "--json-stream-data=inline", "--decode-level=all", path}, 32<<20, 512<<20)
}

func verifyScannerPeer(conn net.Conn, pid int) error {
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		return ErrUnavailable
	}
	raw, err := unix.SyscallConn()
	if err != nil {
		return err
	}
	var credential *syscall.Ucred
	var credentialErr error
	err = raw.Control(func(fd uintptr) {
		credential, credentialErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if err != nil || credentialErr != nil || credential == nil || int(credential.Pid) != pid || int(credential.Uid) != os.Geteuid() {
		return ErrUnavailable
	}
	return nil
}
