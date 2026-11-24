package attachments

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type SubmissionGrantOutcome struct {
	OperationID        string    `json:"operation_id"`
	SubmissionID       string    `json:"submission_id"`
	SubmissionRevision uint64    `json:"submission_revision"`
	ReceiptID          string    `json:"receipt_id"`
	IssuedAt           time.Time `json:"issued_at"`
	ExpiresAt          time.Time `json:"expires_at"`
	State              string    `json:"state"`
}

type SubmissionDownloadGrant struct {
	SubmissionGrantOutcome
	URL string `json:"url"`
}

type SubmissionDownloadRepository interface {
	IssueSubmissionDownload(context.Context, identity.Session, string, string, string, uint64, [32]byte, time.Duration) (SubmissionGrantOutcome, error)
	SubmissionDownloadOperation(context.Context, identity.Session, string, string) (SubmissionGrantOutcome, error)
}

func submissionDownloadToken(key []byte, session, submission, receipt, operation string, revision uint64) (string, [32]byte, error) {
	if len(key) != 32 || !validID(session) || !validID(submission) || !validID(receipt) || !validID(operation) || revision == 0 || revision >= 1<<53 {
		return "", [32]byte{}, ErrValidation
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(strings.Join([]string{"submission-download-v1", session, submission, receipt, operation, strconv.FormatUint(revision, 10)}, "\x00")))
	token := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return token, sha256.Sum256([]byte(token)), nil
}

func validSubmissionGrant(out SubmissionGrantOutcome, submission, operation string) bool {
	return out.OperationID == operation && out.SubmissionID == submission && validID(out.ReceiptID) && out.SubmissionRevision > 0 && out.SubmissionRevision < 1<<53 &&
		!out.IssuedAt.IsZero() && out.ExpiresAt.After(out.IssuedAt) && out.ExpiresAt.Sub(out.IssuedAt) <= time.Minute &&
		(out.State == "issued" || out.State == "consumed" || out.State == "expired")
}

func (s *Service) IssueSubmissionDownload(ctx context.Context, session identity.Session, submission, receipt, operation string, revision uint64) (SubmissionDownloadGrant, error) {
	if !s.DownloadAvailable() {
		return SubmissionDownloadGrant{}, ErrUnavailable
	}
	repository, ok := s.repository.(SubmissionDownloadRepository)
	if !ok || absent(repository) {
		return SubmissionDownloadGrant{}, ErrUnavailable
	}
	token, hash, err := submissionDownloadToken(s.options.GrantKey, session.ID, submission, receipt, operation, revision)
	if err != nil {
		return SubmissionDownloadGrant{}, err
	}
	out, err := repository.IssueSubmissionDownload(ctx, session, submission, receipt, operation, revision, hash, s.options.GrantTTL)
	if err != nil {
		return SubmissionDownloadGrant{}, err
	}
	if !validSubmissionGrant(out, submission, operation) || out.ReceiptID != receipt || out.SubmissionRevision != revision || out.State != "issued" {
		return SubmissionDownloadGrant{}, ErrIntegrity
	}
	if !out.ExpiresAt.After(time.Now()) {
		return SubmissionDownloadGrant{}, ErrConflict
	}
	return SubmissionDownloadGrant{SubmissionGrantOutcome: out, URL: s.options.FilesOrigin + "/v1/downloads/" + token}, nil
}

func (s *Service) SubmissionDownloadOperation(ctx context.Context, session identity.Session, submission, operation string) (SubmissionGrantOutcome, error) {
	if !s.Available() {
		return SubmissionGrantOutcome{}, ErrUnavailable
	}
	if !validID(submission) || !validID(operation) {
		return SubmissionGrantOutcome{}, ErrValidation
	}
	repository, ok := s.repository.(SubmissionDownloadRepository)
	if !ok || absent(repository) {
		return SubmissionGrantOutcome{}, ErrUnavailable
	}
	out, err := repository.SubmissionDownloadOperation(ctx, session, submission, operation)
	if err != nil {
		return SubmissionGrantOutcome{}, err
	}
	if !validSubmissionGrant(out, submission, operation) {
		return SubmissionGrantOutcome{}, ErrIntegrity
	}
	return out, nil
}
