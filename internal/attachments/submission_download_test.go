package attachments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

func TestSubmissionDownloadTokenBindsManifest(t *testing.T) {
	key := bytes.Repeat([]byte{33}, 32)
	ids := []string{"10000000-0000-4000-8000-000000000001", "10000000-0000-4000-8000-000000000002", "10000000-0000-4000-8000-000000000003", "10000000-0000-4000-8000-000000000004"}
	token, hash, err := submissionDownloadToken(key, ids[0], ids[1], ids[2], ids[3], 2)
	if err != nil || len(token) != 43 {
		t.Fatal("original manifest token", err)
	}
	again, same, err := submissionDownloadToken(key, ids[0], ids[1], ids[2], ids[3], 2)
	if err != nil || token != again || hash != same {
		t.Fatal("same original intent changed token", err)
	}
	material, _, err := downloadToken(key, ids[0], ids[2], ids[3], 2)
	if err != nil || material == token {
		t.Fatal("submission token shares material domain", err)
	}
	for index := range ids {
		changed := append([]string(nil), ids...)
		changed[index] = "10000000-0000-4000-8000-000000000099"
		other, _, err := submissionDownloadToken(key, changed[0], changed[1], changed[2], changed[3], 2)
		if err != nil || other == token {
			t.Fatal("manifest token did not bind field", index, err)
		}
	}
	other, _, err := submissionDownloadToken(key, ids[0], ids[1], ids[2], ids[3], 3)
	if err != nil || other == token {
		t.Fatal("manifest revision was not bound", err)
	}
}

type submissionDownloadRepository struct {
	*downloadRepository
	outcome       SubmissionGrantOutcome
	reads, writes int
}

func (r *submissionDownloadRepository) IssueSubmissionDownload(context.Context, identity.Session, string, string, string, uint64, [32]byte, time.Duration) (SubmissionGrantOutcome, error) {
	r.writes++
	return r.outcome, nil
}
func (r *submissionDownloadRepository) SubmissionDownloadOperation(context.Context, identity.Session, string, string) (SubmissionGrantOutcome, error) {
	r.reads++
	return r.outcome, nil
}

func TestSubmissionGrantRecoveryNeverIssuesTransfer(t *testing.T) {
	session := identity.Session{ID: "10000000-0000-4000-8000-000000000001"}
	submission, receipt, operation := "10000000-0000-4000-8000-000000000002", "10000000-0000-4000-8000-000000000003", "10000000-0000-4000-8000-000000000004"
	at := time.Now().UTC().Truncate(time.Microsecond)
	r := &submissionDownloadRepository{downloadRepository: &downloadRepository{serviceRepository: &serviceRepository{}}, outcome: SubmissionGrantOutcome{OperationID: operation, SubmissionID: submission, SubmissionRevision: 2, ReceiptID: receipt, IssuedAt: at, ExpiresAt: at.Add(time.Minute), State: "consumed"}}
	base := testAttachmentService(t, r.serviceRepository, &serviceObjects{})
	options := base.options
	options.GrantKey = bytes.Repeat([]byte{33}, 32)
	options.GrantTTL, options.TransferTimeout, options.FilesOrigin = time.Minute, time.Second, "https://files.example.test"
	service, err := NewService(r, &serviceObjects{}, unavailableScanner{}, options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.IssueSubmissionDownload(context.Background(), session, submission, receipt, operation, 2); !errors.Is(err, ErrUnavailable) || r.writes != 0 {
		t.Fatal("unproved scanner issued grant", err)
	}
	for _, state := range []string{"issued", "consumed", "expired"} {
		r.outcome.State = state
		if state == "expired" {
			r.outcome.IssuedAt, r.outcome.ExpiresAt = at.Add(-2*time.Minute), at.Add(-time.Minute)
		}
		got, err := service.SubmissionDownloadOperation(context.Background(), session, submission, operation)
		if err != nil || got != r.outcome || r.writes != 0 || r.redemptions != 0 {
			t.Fatal("recovery changed original transfer", got, err)
		}
		encoded, err := json.Marshal(got)
		if err != nil || len(encoded) > 512 || strings.Contains(string(encoded), "url") || strings.Contains(string(encoded), "token") {
			t.Fatal("unbounded or credential-bearing recovery metadata", err)
		}
	}
	r.outcome.State, r.outcome.IssuedAt, r.outcome.ExpiresAt = "issued", at, at.Add(time.Minute)
	service, err = NewService(r, &serviceObjects{}, downloadScannerFixture{}, options)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := service.IssueSubmissionDownload(context.Background(), session, submission, receipt, operation, 2)
	if err != nil || grant.SubmissionGrantOutcome != r.outcome || !strings.HasPrefix(grant.URL, options.FilesOrigin+"/v1/downloads/") {
		t.Fatal("bound configured grant", err)
	}
	r.outcome.SubmissionRevision++
	if _, err = service.IssueSubmissionDownload(context.Background(), session, submission, receipt, operation, 2); !errors.Is(err, ErrIntegrity) {
		t.Fatal("foreign manifest response accepted", err)
	}
}
