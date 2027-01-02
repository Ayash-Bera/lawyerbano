package attachmentruntime

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/google/uuid"
)

type constructionRepository struct{ attachments.Repository }
type downloadConstructionRepository struct {
	attachments.Repository
	attachments.DownloadRepository
}

func TestPrivateConstructionDoesNotAttestScanner(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	c := config.Attachments{Configured: true, Enabled: true, AccountID: strings.Repeat("a", 32), AccessKeyID: "private-test", SecretAccessKey: "private-test-secret", UploadAccessKeyID: "staging-test", UploadSecretAccessKey: "staging-test-secret",
		Storage: attachments.S3Options{StagingBucket: "staging-test", FrozenBucket: "frozen-test", PartSize: 8 << 20, PresignTTL: time.Minute},
		Scanner: attachments.ScannerOptions{Network: "unix", Address: dir + "/absent.sock", ConfigVersion: "desired-only", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: time.Hour, Timeout: time.Second, MaxBytes: 1 << 20},
		Options: attachments.Options{TempDir: dir, UploadTTL: time.Minute, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 1, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30, ScanPolicy: attachments.ScanPolicy{ConfigVersion: "desired-only", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: time.Hour, Formats: []string{"text/plain"}}}}
	service, err := New(constructionRepository{}, c)
	if err != nil || !service.Available() || service.ReleaseReady() {
		t.Fatal("configured processing incorrectly attested release", err)
	}
	if _, err = New(nil, c); !errors.Is(err, attachments.ErrUnavailable) {
		t.Fatal("missing repository accepted", err)
	}
	c.Configured = false
	if _, err = New(constructionRepository{}, c); !errors.Is(err, attachments.ErrUnavailable) {
		t.Fatal("unconfigured enabled runtime", err)
	}
	c.Enabled = false
	if service, err = New(nil, c); service != nil || err != nil {
		t.Fatal("disabled runtime constructed dependencies", err)
	}
}

func TestClosedAttachmentRoute(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	message := jobs.Message{ID: 72, ReadCount: 3, Kind: "prune_rate_windows", OperationKey: "daily"}
	called := false
	route := Route(nil, func(got context.Context, msg jobs.Message) error {
		if got != ctx || msg != message {
			t.Fatal("route discarded caller or delivery", msg)
		}
		called = true
		return nil
	})
	if err := route(ctx, message); err != nil || !called {
		t.Fatal("existing handler unavailable", err)
	}
	called = false
	for _, kind := range []string{"attachment_finalize", "attachment_scan", "attachment_cleanup"} {
		err := route(ctx, jobs.Message{ID: 73, ReadCount: 6, Kind: kind, OperationKey: uuid.NewString()})
		if err == nil || called {
			t.Fatal("unavailable attachment delegated to existing handler", kind, err)
		}
	}
}

func TestManagedDownloadOnlyDoesNotLaunchScanner(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	c := config.Attachments{Configured: true, AccountID: strings.Repeat("a", 32), AccessKeyID: "private-test", SecretAccessKey: "private-test-secret", UploadAccessKeyID: "staging-test", UploadSecretAccessKey: "staging-test-secret", Storage: attachments.S3Options{StagingBucket: "staging-test", FrozenBucket: "frozen-test", PartSize: 8 << 20, PresignTTL: time.Minute}, Scanner: attachments.ScannerOptions{Network: "managed", Address: "/absent/managed.json"}, Options: attachments.Options{DownloadsEnabled: true, GrantKey: []byte(strings.Repeat("k", 32)), FilesOrigin: "https://files.example.test", GrantTTL: time.Minute, TransferTimeout: time.Second, TempDir: dir, UploadTTL: time.Minute, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 1, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30, ScanPolicy: attachments.ScanPolicy{ConfigVersion: "retained-policy", ParserPolicyVersion: attachments.ResourceParserVersion, MaxSignatureAge: 72 * time.Hour, Formats: []string{"application/pdf"}}}}
	service, err := New(downloadConstructionRepository{}, c)
	if err != nil || service.Available() || service.ReleaseReady() || !service.DownloadAvailable() {
		t.Fatal("download-only configuration launched scanner or changed availability", err)
	}
	if err = service.Close(); err != nil {
		t.Fatal(err)
	}
	c.Enabled = true
	if _, err = New(constructionRepository{}, c); err == nil {
		t.Fatal("processing accepted absent managed runtime")
	}
}
