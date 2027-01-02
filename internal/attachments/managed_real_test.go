//go:build linux

package attachments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/Ayash-Bera/lawyerbano/internal/scannerfixture"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func realManagedOptions(t *testing.T) ScannerOptions {
	o := ScannerOptions{Network: "managed", Address: scannerfixture.Manifest(t), ParserPolicyVersion: ResourceParserVersion, MaxSignatureAge: 72 * time.Hour, Timeout: 20 * time.Second, MaxBytes: resourceMaxBytes}
	o.ConfigVersion = ManagedPolicyVersion(o)
	return o
}

func TestManagedScannerReal(t *testing.T) {
	o := realManagedOptions(t)
	s, err := NewManagedScanner(context.Background(), o)
	if err != nil {
		t.Fatal("start pinned scanner", err)
	}
	defer s.Close()
	if !s.ReleaseReady() {
		t.Fatal("verified real scanner unready")
	}
	policy := ScanPolicy{ConfigVersion: o.ConfigVersion, ParserPolicyVersion: ResourceParserVersion, MaxSignatureAge: o.MaxSignatureAge, Formats: []string{"text/plain", "application/pdf", "application/zip"}}
	prose := []byte("Nonproduction scanner fixture.\n")
	pdf := markedPDF("")
	eicar := []byte("X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*")
	input, encrypted := filepath.Join(s.dir, "encryption-source.pdf"), filepath.Join(s.dir, "encrypted.pdf")
	if err := os.WriteFile(input, pdf, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.execute(context.Background(), s.config.QPDF, []string{"--encrypt", "", "fixture-owner", "256", "--", input, encrypted}, 16384, 512<<20); err != nil {
		t.Fatal(err)
	}
	encryptedPDF, err := os.ReadFile(encrypted)
	if err != nil {
		t.Fatal(err)
	}
	escaped := strings.NewReplacer("\\", "\\\\", "(", "\\(", ")", "\\)").Replace(string(eicar))
	octal := ""
	for _, b := range eicar {
		octal += fmt.Sprintf("\\%03o", b)
	}
	encodedPDF := markedPDFContent("BT /F1 12 Tf 30 100 Td <"+hex.EncodeToString(eicar)+"> Tj ET\n", "")
	compressedSource, compressedTarget := filepath.Join(s.dir, "encoded.pdf"), filepath.Join(s.dir, "compressed.pdf")
	if err = os.WriteFile(compressedSource, encodedPDF, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.execute(context.Background(), s.config.QPDF, []string{"--object-streams=disable", "--stream-data=compress", compressedSource, compressedTarget}, 16384, 512<<20); err != nil {
		t.Fatal(err)
	}
	compressedPDF, err := os.ReadFile(compressedTarget)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		data   []byte
		want   State
		format string
	}{
		{"prose", prose, Released, "text/plain"},
		{"PDF", pdf, Released, "application/pdf"},
		{"ZIP", markedZIP(t, markedMember{"notes.txt", prose, 0}, markedMember{"document.pdf", pdf, 0}), Released, "application/zip"},
		{"EICAR", eicar, Blocked, ""},
		{"EICAR PDF", markedPDFContent("%"+string(eicar)+"\nBT /F1 12 Tf 30 100 Td (Nonproduction scanner fixture.) Tj ET\n", ""), Blocked, ""},
		{"EICAR PDF literal", markedPDFContent("BT /F1 12 Tf 30 100 Td ("+escaped+") Tj ET\n", ""), Blocked, ""},
		{"EICAR PDF hex", markedPDFContent("BT /F1 12 Tf 30 100 Td <"+hex.EncodeToString(eicar)+"> Tj ET\n", ""), Blocked, ""},
		{"EICAR PDF octal", markedPDFContent("BT /F1 12 Tf 30 100 Td ("+octal+") Tj ET\n", ""), Blocked, ""},
		{"EICAR PDF original outside stream comment", bytes.Replace(pdf, []byte("startxref\n"), []byte("%"+string(eicar)+"\nstartxref\n"), 1), Blocked, ""},
		{"EICAR PDF unreferenced text object", markedPDF("", "("+escaped+")"), Blocked, ""},
		{"EICAR PDF binary metadata", markedPDF("", "<"+hex.EncodeToString(eicar)+"ff>"), "not_released", ""},
		{"EICAR PDF Flate", compressedPDF, Blocked, ""},
		{"EICAR encoded PDF in ZIP", markedZIP(t, markedMember{"document.pdf", encodedPDF, 0}), Blocked, ""},
		{"encrypted PDF empty password", encryptedPDF, InspectionRequired, ""},
		{"EICAR ZIP", markedZIP(t, markedMember{"notes.txt", eicar, 0}), Blocked, ""},
		{"active PDF", markedPDF("/OpenAction 6 0 R", "<< /S /JavaScript /JS (app.alert) >>"), InspectionRequired, ""},
		{"orphaned active PDF", markedPDF("", "<< /S /JavaScript /JS (app.alert) >>"), InspectionRequired, ""},
		{"nested ZIP", markedZIP(t, markedMember{"nested.zip", markedZIP(t, markedMember{"notes.txt", prose, 0}), 0}), InspectionRequired, ""},
		{"traversal ZIP", markedZIP(t, markedMember{"../notes.txt", prose, 0}), InspectionRequired, ""},
		{"encrypted ZIP", encryptedCorpusZip(t), InspectionRequired, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			object := FrozenObject{Bytes: int64(len(tc.data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(tc.data))}
			e, err := s.Scan(context.Background(), object, io.NopCloser(bytes.NewReader(tc.data)))
			if err != nil {
				t.Fatal(err)
			}
			state := EvaluateScan(object, e, policy, time.Now().UTC())
			if (tc.want == "not_released" && state != Blocked && state != InspectionRequired) || (tc.want != "not_released" && state != tc.want) || (tc.format != "" && e.Format != tc.format) {
				t.Fatalf("state=%s expected=%s evidence=%+v", state, tc.want, e)
			}
			if !validID(e.RuntimeGeneration) || !validHash(e.ObservedConfigSHA256) || e.RuntimeSHA256 != s.runtimeHash || e.DatabaseSHA256 != s.databaseHash {
				t.Fatal("missing bound runtime evidence")
			}
			t.Logf("state=%s format=%s object=%s runtime=%s database=%s generation=%s engine=%s signatures=%s signature_time=%s", state, e.Format, e.SHA256, e.RuntimeSHA256, e.DatabaseSHA256, e.RuntimeGeneration, e.EngineVersion, e.SignatureVersion, e.SignatureUpdatedAt.Format(time.RFC3339))
		})
	}
	t.Run("object mismatch", func(t *testing.T) {
		if _, err := s.Scan(context.Background(), FrozenObject{SHA256: strings.Repeat("a", 64), Bytes: int64(len(prose))}, io.NopCloser(bytes.NewReader(prose))); err == nil {
			t.Fatal("tampered object released")
		}
	})
	t.Run("stale actual database", func(t *testing.T) {
		prior := s.daemon.options.MaxSignatureAge
		s.daemon.options.MaxSignatureAge = time.Nanosecond
		defer func() { s.daemon.options.MaxSignatureAge = prior }()
		if s.ReleaseReady() {
			t.Fatal("stale actual database ready")
		}
		object := FrozenObject{SHA256: fmt.Sprintf("%x", sha256.Sum256(prose)), Bytes: int64(len(prose))}
		if _, err := s.Scan(context.Background(), object, io.NopCloser(bytes.NewReader(prose))); err == nil {
			t.Fatal("stale actual database released")
		}
	})
	t.Run("config swap", func(t *testing.T) {
		original, err := os.ReadFile(s.configPath)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.Chmod(s.configPath, 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(s.configPath, []byte(strings.ReplaceAll(string(original), "ScanPDF yes", "ScanPDF no")), 0400); err != nil {
			t.Fatal(err)
		}
		object := FrozenObject{SHA256: fmt.Sprintf("%x", sha256.Sum256(prose)), Bytes: int64(len(prose))}
		if _, err := s.Scan(context.Background(), object, io.NopCloser(bytes.NewReader(prose))); err == nil {
			t.Fatal("config swap accepted")
		}
		if s.ReleaseReady() {
			t.Fatal("modified configuration remained ready")
		}
		if err = os.WriteFile(s.configPath, original, 0400); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("same VERSION different process refused", func(t *testing.T) {
		address := filepath.Join(s.dir, "replacement.sock")
		listener, err := net.Listen("unix", address)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		prior := s.daemon.options.Address
		s.daemon.options.Address = address
		defer func() { s.daemon.options.Address = prior }()
		done := make(chan struct{})
		go func() {
			defer close(done)
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = io.WriteString(conn, "ClamAV 1.4.7/"+s.version.signature+"/"+s.version.updated.Format("Mon Jan _2 15:04:05 2006")+"\x00")
		}()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := s.daemon.version(ctx); err == nil {
			t.Fatal("same VERSION foreign process accepted")
		}
		listener.Close()
		<-done
	})
	t.Run("frozen runtime and database reject writes", func(t *testing.T) {
		for _, path := range []string{s.config.Clamd, filepath.Join(s.config.DatabaseDirectory, "daily.cld")} {
			f, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err == nil {
				f.Close()
				t.Fatal("immutable input writable", filepath.Base(path))
			}
		}
	})
	t.Run("wrong full database pin", func(t *testing.T) {
		prior := s.config.Databases["main.cvd"]
		s.config.Databases["main.cvd"] = strings.Repeat("0", 64)
		defer func() { s.config.Databases["main.cvd"] = prior }()
		if err := s.verify(context.Background()); err == nil {
			t.Fatal("wrong database accepted")
		}
	})
	t.Run("parser output truncation and memory bounds", func(t *testing.T) {
		if _, err := s.execute(context.Background(), s.config.QPDF, []string{"--json=2", "--json-stream-data=inline", input}, 1, 512<<20); err == nil {
			t.Fatal("truncated parser accepted")
		}
		if _, err := s.execute(context.Background(), s.config.QPDF, []string{"--check", input}, 16384, 1); err == nil {
			t.Fatal("parser resource abort accepted")
		}
	})
	t.Run("stalled parser cancellation reaps child", func(t *testing.T) {
		fifo := filepath.Join(s.dir, "parser-input")
		if err := syscall.Mkfifo(fifo, 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		started := time.Now()
		if _, err := s.execute(ctx, s.config.QPDF, []string{"--check", fifo}, 16384, 512<<20); err == nil {
			t.Fatal("stalled parser accepted")
		}
		if time.Since(started) > time.Second {
			t.Fatal("parser cancellation unbounded")
		}
		children, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", os.Getpid(), os.Getpid()))
		if err != nil {
			t.Fatal(err)
		}
		for _, pid := range strings.Fields(string(children)) {
			if pid != fmt.Sprint(s.cmd.Process.Pid) {
				t.Fatal("parser child remains", pid)
			}
		}
	})
	t.Run("engine stopped", func(t *testing.T) {
		if err := syscall.Kill(s.cmd.Process.Pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.done:
		case <-time.After(time.Second):
			t.Fatal("engine not reaped")
		}
		if s.ReleaseReady() {
			t.Fatal("dead engine ready")
		}
	})
	t.Run("stalled source cancellation reaps engine", func(t *testing.T) {
		s, err := NewManagedScanner(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		source := &managedStalledSource{entered: make(chan struct{}), closed: make(chan struct{})}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		finished := make(chan error, 1)
		go func() {
			_, err := s.Scan(ctx, FrozenObject{SHA256: fmt.Sprintf("%x", sha256.Sum256(prose)), Bytes: int64(len(prose))}, source)
			finished <- err
		}()
		select {
		case <-source.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("source not read")
		}
		cancel()
		select {
		case err := <-finished:
			if err == nil {
				t.Fatal("cancelled scan succeeded")
			}
		case <-time.After(time.Second):
			t.Fatal("scan cancellation did not stop")
		}
		select {
		case <-s.done:
		case <-time.After(time.Second):
			t.Fatal("cancelled daemon not reaped")
		}
		if s.ReleaseReady() {
			t.Fatal("cancelled engine remained ready")
		}
	})
}

type managedStalledSource struct {
	entered, closed chan struct{}
	once            sync.Once
}

func (s *managedStalledSource) Read([]byte) (int, error) {
	s.once.Do(func() { close(s.entered) })
	<-s.closed
	return 0, io.ErrClosedPipe
}
func (s *managedStalledSource) Close() error {
	select {
	case <-s.closed:
	default:
		close(s.closed)
	}
	return nil
}
