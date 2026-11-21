package attachments

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stalledScanSource struct {
	closed chan struct{}
	once   sync.Once
}

func (s *stalledScanSource) Read([]byte) (int, error) { <-s.closed; return 0, io.ErrClosedPipe }
func (s *stalledScanSource) Close() error             { s.once.Do(func() { close(s.closed) }); return nil }
func TestClamdDeadlineClosesStalledObject(t *testing.T) {
	path := scannerProtocolServer(t, "stream: OK", 0, false)
	s, err := NewClamdScanner(ScannerOptions{Network: "unix", Address: path, ConfigVersion: "test", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 48 * time.Hour, Timeout: 30 * time.Millisecond, MaxBytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	source := &stalledScanSource{closed: make(chan struct{})}
	defer source.Close()
	done := make(chan error, 1)
	go func() {
		_, err := s.Scan(context.Background(), FrozenObject{SHA256: strings.Repeat("0", 64), Bytes: 5}, source)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stalled read accepted")
		}
	case <-time.After(200 * time.Millisecond):
		_ = source.Close()
		<-done
		t.Fatal("scan deadline left object read blocked")
	}
}

func TestClamdProtocolRequiresExactBytesAndCoverage(t *testing.T) {
	for _, tc := range []struct {
		name, content, reply, coverage, malware string
		wrongHash                               bool
	}{
		{"text", "Current course notes\n", "stream: OK", "complete", "clean", false},
		{"prose with number and hex word", "The deed is recorded in 2026.\n", "stream: OK", "complete", "clean", false},
		{"decimal byte run", "Course notes\n67 111 117 114 115 101", "stream: OK", "unsupported", "clean", false},
		{"lowercase hex run", "Course notes\nde ad be ef", "stream: OK", "unsupported", "clean", false},
		{"decimal run across separators", "Course notes\n67,\n111; 117", "stream: OK", "unsupported", "clean", false},
		{"hex run across separators", "Course notes\nde,\nad; be", "stream: OK", "unsupported", "clean", false},
		{"decimal bytes across chunk", strings.Repeat("Course notes\n", 1260) + "  67 111 117 114", "stream: OK", "unsupported", "clean", false},
		{"hex words across chunk", strings.Repeat("Course notes\n", 1260) + "  de ad be ef", "stream: OK", "unsupported", "clean", false},
		{"infected", "test marker", "stream: TestSignature FOUND", "complete", "infected", false},
		{"encrypted alert", "test marker", "stream: Heuristics.Encrypted.Zip FOUND", "encrypted", "incomplete", false},
		{"limit alert", "test marker", "stream: Heuristics.Limits.Exceeded.MaxScanSize FOUND", "limit_exceeded", "incomplete", false},
		{"binary", "PK\x03\x04\x00encrypted", "stream: OK", "unsupported", "clean", false},
		{"markup", "<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>", "stream: OK", "unsupported", "clean", false},
		{"embedded armor", "Course notes\n-----BEGIN PGP MESSAGE-----\nYWJjZA==\n-----END PGP MESSAGE-----", "stream: OK", "unsupported", "clean", false},
		{"late armor", strings.Repeat("Course notes\n", 50) + "-----BEGIN PGP MESSAGE-----\nYWJjZA==", "stream: OK", "unsupported", "clean", false},
		{"armor after stream chunk", strings.Repeat("Course notes\n", 1500) + "-----BEGIN PGP MESSAGE-----\nYWJjZA==", "stream: OK", "unsupported", "clean", false},
		{"late markup", strings.Repeat("Course notes\n", 50) + "<svg></svg>", "stream: OK", "unsupported", "clean", false},
		{"encoded payload", "Course notes\nVGhpcyBpcyBhbiBlbmNvZGVkIHBheWxvYWQ", "stream: OK", "unsupported", "clean", false},
		{"wrapped encoding", "Course notes\nVGhpcyBp\ncyBhbiBl\nbmNvZGVk\nIHBheWxv\nYWQ=", "stream: OK", "unsupported", "clean", false},
		{"hex encoding", "Course notes\n48656c6c6f20776f726c64", "stream: OK", "unsupported", "clean", false},
		{"bad utf8", "abc\xff", "stream: OK", "unsupported", "clean", false},
		{"invalid response", "notes", "OK", "", "", false},
		{"wrong bytes", "notes", "stream: OK", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := scannerProtocolServer(t, tc.reply, 0, false)
			scanner, err := NewClamdScanner(ScannerOptions{Network: "unix", Address: path, ConfigVersion: "test-config", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 48 * time.Hour, Timeout: time.Second, MaxBytes: 64 << 10})
			if err != nil {
				t.Fatal(err)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256([]byte(tc.content)))
			if tc.wrongHash {
				digest = strings.Repeat("0", 64)
			}
			evidence, err := scanner.Scan(context.Background(), FrozenObject{SHA256: digest, Bytes: int64(len(tc.content))}, io.NopCloser(strings.NewReader(tc.content)))
			if tc.coverage == "" {
				if err == nil {
					t.Fatalf("accepted invalid stream: %+v", evidence)
				}
				return
			}
			if err != nil || evidence.Coverage != tc.coverage || evidence.Malware != tc.malware || evidence.SHA256 != digest || evidence.Bytes != int64(len(tc.content)) {
				t.Fatalf("scan %+v: %v", evidence, err)
			}
			if tc.coverage == "unsupported" {
				policy := ScanPolicy{ConfigVersion: "test-config", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 48 * time.Hour, Formats: []string{"text/plain"}}
				if state := EvaluateScan(FrozenObject{SHA256: digest, Bytes: int64(len(tc.content))}, evidence, policy, time.Now().UTC()); state != InspectionRequired {
					t.Fatal("unsupported content released", state)
				}
			}
		})
	}
}

func TestClamdDoesNotAttestCallerConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, configured string
		changed          bool
	}{{"unattested match", "approved-config", false}, {"unattested mismatch", "mismatched-config", false}, {"change with stable VERSION", "approved-config", true}} {
		t.Run(tc.name, func(t *testing.T) {
			configured := tc.configured
			var streamSeen atomic.Bool
			var runtimeConfig atomic.Value
			runtimeConfig.Store("approved-config")
			path := scannerProtocolServer(t, "stream: OK", 0, false, func() {
				streamSeen.Store(true)
				if tc.changed {
					runtimeConfig.Store("parsers-disabled")
				}
			})
			scanner, err := NewClamdScanner(ScannerOptions{Network: "unix", Address: path, ConfigVersion: configured, ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 48 * time.Hour, Timeout: time.Second, MaxBytes: 1024})
			if err != nil {
				t.Fatal(err)
			}
			content := "Course notes: contract formation.\n"
			object := FrozenObject{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(content))), Bytes: int64(len(content))}
			evidence, err := scanner.Scan(context.Background(), object, io.NopCloser(strings.NewReader(content)))
			if err != nil {
				t.Fatal(err)
			}
			if evidence.ConfigVersion != "" || evidence.Reason != "runtime_configuration_unverified" {
				t.Fatalf("caller configuration attested: %+v", evidence)
			}
			if !streamSeen.Load() || tc.changed && runtimeConfig.Load() != "parsers-disabled" {
				t.Fatal("configuration-change fixture did not run")
			}
			if scanner.ReleaseReady() {
				t.Fatal("unverified runtime advertised release")
			}
			policy := ScanPolicy{ConfigVersion: configured, ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 48 * time.Hour, Formats: []string{"text/plain"}}
			if got := EvaluateScan(object, evidence, policy, time.Now().UTC()); got != InspectionRequired {
				t.Fatal("unproved daemon released", got)
			}
		})
	}
}

func TestClamdRefusesStaleTimeoutChangedSignaturesAndLimits(t *testing.T) {
	for _, tc := range []struct {
		name          string
		delay         time.Duration
		stale, change bool
		size          int64
	}{
		{name: "stale", stale: true, size: 5}, {name: "timeout", delay: 200 * time.Millisecond, size: 5}, {name: "reload", change: true, size: 5}, {name: "size mismatch", size: 4}, {name: "limit", size: 1025},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := scannerProtocolServer(t, "stream: OK", tc.delay, tc.change)
			age := 48 * time.Hour
			if tc.stale {
				age = time.Nanosecond
			}
			s, err := NewClamdScanner(ScannerOptions{Network: "unix", Address: path, ConfigVersion: "test", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: age, Timeout: 50 * time.Millisecond, MaxBytes: 1024})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Scan(context.Background(), FrozenObject{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("notes"))), Bytes: tc.size}, io.NopCloser(strings.NewReader("notes")))
			if err == nil {
				t.Fatal("unsafe scan accepted")
			}
		})
	}
}

func scannerProtocolServer(t *testing.T, reply string, delay time.Duration, change bool, onStream ...func()) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clamd.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { _ = listener.Close(); <-done })
	go func() {
		defer close(done)
		versions := 0
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				reader := bufio.NewReader(conn)
				command, err := reader.ReadString(0)
				if err != nil {
					return
				}
				if delay > 0 {
					time.Sleep(delay)
				}
				if command == "zVERSION\x00" {
					versions++
					signature := 100
					if change && versions > 1 {
						signature++
					}
					_, _ = fmt.Fprintf(conn, "ClamAV 1.4.3/%d/%s\x00", signature, time.Now().UTC().Add(-time.Hour).Format("Mon Jan _2 15:04:05 2006"))
					return
				}
				if command != "zINSTREAM\x00" {
					return
				}
				for _, action := range onStream {
					action()
				}
				for {
					var size uint32
					if binary.Read(reader, binary.BigEndian, &size) != nil {
						return
					}
					if size == 0 {
						break
					}
					if size > 16384 {
						return
					}
					if _, err := io.CopyN(io.Discard, reader, int64(size)); err != nil {
						return
					}
				}
				_, _ = io.WriteString(conn, reply+"\x00")
			}()
		}
	}()
	return path
}
