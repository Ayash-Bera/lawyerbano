package attachments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"io"
	"strings"
	"testing"
	"time"
)

func TestDownloadTokenBindsOriginalIntent(t *testing.T) {
	key := bytes.Repeat([]byte{17}, 32)
	session, receipt, operation := "10000000-0000-4000-8000-000000000001", "10000000-0000-4000-8000-000000000002", "10000000-0000-4000-8000-000000000003"
	token, digest, err := downloadToken(key, session, receipt, operation, 2)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != 32 || digest != sha256.Sum256([]byte(token)) {
		t.Fatal("opaque hash-only grant", token, err)
	}
	again, repeated, err := downloadToken(key, session, receipt, operation, 2)
	if err != nil || again != token || repeated != digest {
		t.Fatal("retry changed original grant", err)
	}
	for _, fields := range [][3]string{{receipt, receipt, operation}, {session, session, operation}, {session, receipt, receipt}} {
		changed, _, err := downloadToken(key, fields[0], fields[1], fields[2], 2)
		if err != nil || changed == token {
			t.Fatal("grant reused across intent", fields, err)
		}
	}
	changed, _, err := downloadToken(key, session, receipt, operation, 3)
	if err != nil || changed == token {
		t.Fatal("revision not bound", err)
	}
	changed, _, err = downloadToken(bytes.Repeat([]byte{18}, 32), session, receipt, operation, 2)
	if err != nil || changed == token {
		t.Fatal("key rotation not bound", err)
	}
	for _, bad := range []string{"", token + "=", token + "/", token[:42], "?" + token[1:]} {
		if _, err := downloadTokenHash(bad); err == nil {
			t.Fatal("malformed credential accepted")
		}
	}
	if _, _, err = downloadToken(key[:31], session, receipt, operation, 2); err == nil {
		t.Fatal("invalid key accepted")
	}
	if _, _, err = downloadToken(key, session, receipt, operation, 0); err == nil {
		t.Fatal("unversioned grant accepted")
	}
}

// These fixtures exercise transfer authorization, not scanner configuration proof.
type downloadRepository struct {
	*serviceRepository
	source              DownloadSource
	hash                [32]byte
	issues, redemptions int
}

func (r *downloadRepository) IssueDownload(_ context.Context, _ identity.Session, receipt, operation string, revision uint64, hash [32]byte, ttl time.Duration) (DownloadGrant, error) {
	r.issues++
	r.hash = hash
	return DownloadGrant{ReceiptID: receipt, ExpiresAt: time.Now().Add(ttl)}, nil
}
func (r *downloadRepository) RedeemDownload(_ context.Context, hash [32]byte) (DownloadSource, error) {
	r.redemptions++
	if hash != r.hash || r.redemptions > 1 {
		return DownloadSource{}, ErrNotFound
	}
	return r.source, nil
}
func (r *downloadRepository) RevalidateDownload(context.Context, DownloadSource) error { return nil }

type downloadScannerFixture struct{ unavailableScanner }

func (downloadScannerFixture) ReleaseReady() bool { return true }

type downloadObjects struct {
	ObjectStore
	body io.ReadCloser
	ref  ObjectRef
}

func (o *downloadObjects) Read(_ context.Context, ref ObjectRef) (io.ReadCloser, error) {
	o.ref = ref
	return o.body, nil
}

func TestDownloadServiceReadinessAndOwnedStream(t *testing.T) {
	session := identity.Session{ID: "10000000-0000-4000-8000-000000000001"}
	receipt, operation := "10000000-0000-4000-8000-000000000002", "10000000-0000-4000-8000-000000000003"
	r := &downloadRepository{serviceRepository: &serviceRepository{}}
	objects := &downloadObjects{body: io.NopCloser(strings.NewReader("abc"))}
	base := testAttachmentService(t, r.serviceRepository, &serviceObjects{})
	options := base.options
	options.FilesOrigin = "https://files.example.test"
	options.GrantTTL = time.Minute
	options.TransferTimeout = time.Second
	key := bytes.Repeat([]byte{17}, 32)
	options.GrantKey = key
	service, err := NewService(r, objects, unavailableScanner{}, options)
	if err != nil {
		t.Fatal(err)
	}
	if service.DownloadAvailable() {
		t.Fatal("unproved scanner enabled download")
	}
	if _, err = service.IssueDownload(context.Background(), session, receipt, operation, 2); !errors.Is(err, ErrUnavailable) || r.issues != 0 {
		t.Fatal("unready service issued grant", err)
	}
	options.DownloadsEnabled, options.ProcessingDisabled = true, true
	service, err = NewService(r, objects, unavailableScanner{}, options)
	if err != nil || !service.DownloadAvailable() || service.Available() || service.ReleaseReady() {
		t.Fatal("download release changed processing readiness", err)
	}
	options.DownloadsEnabled, options.ProcessingDisabled = false, false
	service, err = NewService(r, objects, downloadScannerFixture{}, options)
	if err != nil {
		t.Fatal(err)
	}
	key[0] = 99
	grant, err := service.IssueDownload(context.Background(), session, receipt, operation, 2)
	if err != nil || !strings.HasPrefix(grant.URL, options.FilesOrigin+"/v1/downloads/") {
		t.Fatal("grant URL", err)
	}
	token := strings.TrimPrefix(grant.URL, options.FilesOrigin+"/v1/downloads/")
	expected, _, _ := downloadToken(bytes.Repeat([]byte{17}, 32), session.ID, receipt, operation, 2)
	if token != expected {
		t.Fatal("constructor retained caller key storage")
	}
	binding := Binding{OwnerID: session.ID, BatchID: operation, MaterialID: operation, Purpose: Material}
	r.source = DownloadSource{Filename: "notes.txt", Receipt: Receipt{ID: receipt, UploadID: receipt, Binding: binding, ReceivedAt: time.Now().Add(-time.Minute), Object: FrozenObject{Key: "frozen/" + receipt + "/" + operation, ETag: "selected", Version: "v1", SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", Bytes: 3}}}
	stream, err := service.RedeemDownload(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(stream.Body)
	if err != nil || string(body) != "abc" || stream.Size != 3 || stream.Filename != "notes.txt" || objects.ref.Version != "v1" || objects.ref.ETag != "selected" {
		t.Fatal("immutable object stream", stream, err)
	}
	if err = stream.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = service.RedeemDownload(context.Background(), token); !errors.Is(err, ErrNotFound) {
		t.Fatal("grant replay", err)
	}
}

func TestDownloadStreamCancellationClosesBlockedRead(t *testing.T) {
	source := &blockedFreezeReader{stalledScanSource: stalledScanSource{closed: make(chan struct{})}, entered: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	stream := newDownloadBody(ctx, cancel, source, 3, func() {})
	done := make(chan error, 1)
	go func() { _, err := stream.Read(make([]byte, 3)); done <- err }()
	select {
	case <-source.entered:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("download did not enter source read")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled read succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("download read outlived cancellation")
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
}

type finalEOFReader struct{ io.Reader }

func (r finalEOFReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 && err == nil {
		err = io.EOF
	}
	return n, err
}
func (finalEOFReader) Close() error { return nil }
func TestDownloadBodyExactLengthAndDeadline(t *testing.T) {
	for _, tc := range []struct {
		name string
		body io.ReadCloser
		size int64
		want error
	}{
		{"final EOF", finalEOFReader{strings.NewReader("abc")}, 3, nil},
		{"short", io.NopCloser(strings.NewReader("ab")), 3, io.ErrUnexpectedEOF},
		{"bounded", io.NopCloser(strings.NewReader("abcd")), 3, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			released := 0
			stream := newDownloadBody(ctx, cancel, tc.body, tc.size, func() { released++ })
			bytes, err := io.ReadAll(stream)
			if !errors.Is(err, tc.want) || len(bytes) > int(tc.size) {
				t.Fatal("length/error", len(bytes), err)
			}
			if err := stream.Close(); err != nil {
				t.Fatal(err)
			}
			if err := stream.Close(); err != nil || released != 1 {
				t.Fatal("slot cleanup", released, err)
			}
		})
	}
}

func TestDownloadOptionsRequireIsolatedOriginAndBounds(t *testing.T) {
	good := Options{GrantKey: bytes.Repeat([]byte{1}, 32), FilesOrigin: "https://files.example.test", GrantTTL: time.Minute, TransferTimeout: time.Second}
	if err := validateDownloadOptions(good); err != nil {
		t.Fatal(err)
	}
	for _, origin := range []string{"http://files.example.test", "https://files.example.test/", "https://files.example.test?", "https://files.example.test#", "https://user:pass@files.example.test", "https://files.example.test/path", "https://files.example.test?token=value"} {
		candidate := good
		candidate.FilesOrigin = origin
		if err := validateDownloadOptions(candidate); err == nil {
			t.Fatal("invalid files origin accepted", origin)
		}
	}
	for _, change := range []func(*Options){
		func(o *Options) { o.GrantKey = o.GrantKey[:31] },
		func(o *Options) { o.GrantTTL = 61 * time.Second },
		func(o *Options) { o.TransferTimeout = 31 * time.Second },
	} {
		candidate := good
		change(&candidate)
		if err := validateDownloadOptions(candidate); err == nil {
			t.Fatal("unbounded grant configuration")
		}
	}
}
