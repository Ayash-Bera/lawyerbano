package attachments

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocalClamdCorpus(t *testing.T) {
	socket := os.Getenv("TEST_CLAMD_SOCKET")
	if socket == "" {
		t.Skip("explicit disposable scanner socket required")
	}
	if !filepath.IsAbs(socket) || !strings.HasPrefix(socket, os.TempDir()+"/") {
		t.Fatal("scanner corpus requires a local temporary socket")
	}
	config, err := os.ReadFile(filepath.Join(filepath.Dir(socket), "clamd.conf"))
	if err != nil {
		t.Fatal(err)
	}
	version := fmt.Sprintf("%x", sha256.Sum256(config))
	options := ScannerOptions{Network: "unix", Address: socket, ConfigVersion: version, ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 72 * time.Hour, Timeout: 10 * time.Second, MaxBytes: 2 << 20}
	scanner, err := NewClamdScanner(options)
	if err != nil {
		t.Fatal(err)
	}
	policy := ScanPolicy{ConfigVersion: version, ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 72 * time.Hour, Formats: []string{"text/plain"}}
	for _, tc := range []struct {
		name     string
		content  []byte
		state    State
		coverage string
	}{
		{"clean unverified runtime", []byte("Course notes: contract formation.\n"), InspectionRequired, "complete"},
		{"prose with number and hex word", []byte("The deed is recorded in 2026.\n"), InspectionRequired, "complete"},
		{"decimal bytes across chunk", []byte(strings.Repeat("Course notes\n", 1260) + "  67 111 117 114"), InspectionRequired, "unsupported"},
		{"hex words across chunk", []byte(strings.Repeat("Course notes\n", 1260) + "  de ad be ef"), InspectionRequired, "unsupported"},
		{"late armor", []byte(strings.Repeat("Course notes\n", 50) + "-----BEGIN PGP MESSAGE-----\nYWJjZA=="), InspectionRequired, "unsupported"},
		{"infected", []byte("X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*"), Blocked, "unsupported"},
		{"encrypted", encryptedCorpusZip(t), InspectionRequired, "encrypted"},
		{"unsupported", []byte{0, 1, 2, 3, 255, 128}, InspectionRequired, "unsupported"},
		{"members", memberCorpusZip(t, 12), InspectionRequired, "limit_exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			object := FrozenObject{SHA256: fmt.Sprintf("%x", sha256.Sum256(tc.content)), Bytes: int64(len(tc.content))}
			evidence, err := scanner.Scan(context.Background(), object, io.NopCloser(bytes.NewReader(tc.content)))
			if err != nil {
				t.Fatal(err)
			}
			if state := EvaluateScan(object, evidence, policy, time.Now().UTC()); state != tc.state {
				t.Fatalf("state %s, want %s; evidence %+v", state, tc.state, evidence)
			}
			if evidence.Coverage != tc.coverage || evidence.ConfigVersion != "" {
				t.Fatalf("coverage/config evidence %+v", evidence)
			}
			t.Logf("state=%s coverage=%s engine=%s signatures=%s signature_time=%s requested_config=%s observed_config=%q", tc.state, evidence.Coverage, evidence.EngineVersion, evidence.SignatureVersion, evidence.SignatureUpdatedAt.Format(time.RFC3339), version, evidence.ConfigVersion)
		})
	}
	object := FrozenObject{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("notes"))), Bytes: 5}
	options.MaxSignatureAge = time.Second
	stale, err := NewClamdScanner(options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = stale.Scan(context.Background(), object, io.NopCloser(strings.NewReader("notes"))); err == nil {
		t.Fatal("stale signatures accepted")
	}
	options.MaxSignatureAge = 72 * time.Hour
	options.Timeout = time.Nanosecond
	short, err := NewClamdScanner(options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = short.Scan(context.Background(), object, io.NopCloser(strings.NewReader("notes"))); err == nil {
		t.Fatal("expired scan deadline accepted")
	}
}

func encryptedCorpusZip(t *testing.T) []byte {
	t.Helper()
	body := []byte("Private course text\n")
	crc := crc32.ChecksumIEEE(body)
	clear := append(make([]byte, 11), byte(crc>>24))
	clear = append(clear, body...)
	keys := [3]uint32{0x12345678, 0x23456789, 0x34567890}
	update := func(c byte) {
		keys[0] = crc32.IEEETable[byte(keys[0])^c] ^ (keys[0] >> 8)
		keys[1] = (keys[1]+uint32(byte(keys[0])))*134775813 + 1
		keys[2] = crc32.IEEETable[byte(keys[2])^byte(keys[1]>>24)] ^ (keys[2] >> 8)
	}
	for _, c := range []byte("local-corpus-password") {
		update(c)
	}
	encoded := make([]byte, len(clear))
	for i, c := range clear {
		v := keys[2] | 2
		encoded[i] = c ^ byte((v*(v^1))>>8)
		update(c)
	}
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	file, err := writer.CreateRaw(&zip.FileHeader{Name: "notes.txt", Flags: 1, Method: zip.Store, CRC32: crc, CompressedSize64: uint64(len(encoded)), UncompressedSize64: uint64(len(body))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write(encoded); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}
func memberCorpusZip(t *testing.T, count int) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for i := range count {
		file, err := writer.Create(fmt.Sprintf("notes-%d.txt", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = file.Write([]byte("Course reading.\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}
