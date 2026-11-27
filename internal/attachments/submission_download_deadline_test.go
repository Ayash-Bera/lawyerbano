package attachments

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type submissionDeadlineObjects struct {
	ObjectStore
	read func(context.Context, ObjectRef) (io.ReadCloser, error)
}

func (o submissionDeadlineObjects) Read(ctx context.Context, ref ObjectRef) (io.ReadCloser, error) {
	return o.read(ctx, ref)
}

func submissionDeadlineFixture(t *testing.T, objects ObjectStore) (*Service, *downloadRepository, string) {
	t.Helper()
	id := "10000000-0000-4000-8000-000000000001"
	receipt := "10000000-0000-4000-8000-000000000002"
	r := &downloadRepository{serviceRepository: &serviceRepository{}}
	base := testAttachmentService(t, r.serviceRepository, &serviceObjects{})
	options := base.options
	options.FilesOrigin, options.GrantKey = "https://files.example.test", bytes.Repeat([]byte{21}, 32)
	options.GrantTTL, options.TransferTimeout = time.Minute, time.Second
	options.MaxConcurrentJobs = 1
	s, err := NewService(r, objects, downloadScannerFixture{}, options)
	if err != nil {
		t.Fatal(err)
	}
	token, hash, err := submissionDownloadToken(options.GrantKey, id, id, receipt, id, 1)
	if err != nil {
		t.Fatal(err)
	}
	r.hash = hash
	r.source = DownloadSource{
		Filename: "answer.txt", SubmissionID: id, SubmissionRevision: 1, AuthorityUntil: time.Now().Add(5 * time.Second),
		Receipt: Receipt{ID: receipt, UploadID: receipt, Binding: Binding{Purpose: Submission, OwnerID: id, BatchID: id, AssignmentID: id, AssignmentRevision: 1},
			ReceivedAt: time.Now().Add(-time.Minute), Object: FrozenObject{Key: "frozen/" + receipt + "/" + id, ETag: "original", Version: "v1", SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", Bytes: 3}},
	}
	return s, r, token
}

func TestSubmissionDownloadDeadlineCancelsObjectAcquisition(t *testing.T) {
	entered := make(chan context.Context, 1)
	objects := submissionDeadlineObjects{read: func(ctx context.Context, _ ObjectRef) (io.ReadCloser, error) {
		entered <- ctx
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	s, r, token := submissionDeadlineFixture(t, objects)
	r.source.AuthorityUntil = time.Now().Add(300 * time.Millisecond)
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		value Download
		err   error
	}
	done := make(chan result, 1)
	go func() { value, err := s.RedeemDownload(parent, token); done <- result{value, err} }()
	settled := false
	defer func() {
		cancel()
		if !settled {
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("owned object acquisition did not settle")
			}
		}
	}()
	select {
	case ctx := <-entered:
		deadline, ok := ctx.Deadline()
		if !ok || deadline.After(r.source.AuthorityUntil) || !time.Now().Before(deadline) {
			t.Fatal("object acquisition did not retain current authority ceiling", deadline, r.source.AuthorityUntil)
		}
	case <-time.After(time.Second):
		t.Fatal("object acquisition not reached")
	}
	select {
	case got := <-done:
		settled = true
		if !errors.Is(got.err, context.DeadlineExceeded) || got.value.Body != nil || got.value.Size != 0 || !got.value.Deadline.IsZero() || parent.Err() != nil || len(s.slots) != 0 {
			t.Fatal("authority expiry returned transfer or retained slot", got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("object acquisition outlived authority")
	}
}

func TestSubmissionDownloadRejectsMissingAuthorityBeforeStorage(t *testing.T) {
	for _, name := range []string{"submission", "revision", "missing ceiling", "expired ceiling"} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			s, r, token := submissionDeadlineFixture(t, submissionDeadlineObjects{read: func(context.Context, ObjectRef) (io.ReadCloser, error) {
				reads++
				return io.NopCloser(strings.NewReader("abc")), nil
			}})
			switch name {
			case "submission":
				r.source.SubmissionID = ""
			case "revision":
				r.source.SubmissionRevision = 0
			case "missing ceiling":
				r.source.AuthorityUntil = time.Time{}
			case "expired ceiling":
				r.source.AuthorityUntil = time.Now().Add(-time.Second)
			}
			got, err := s.RedeemDownload(context.Background(), token)
			if !errors.Is(err, ErrIntegrity) || reads != 0 || got.Body != nil || len(s.slots) != 0 {
				t.Fatal("invalid authority reached storage or returned transfer", err, reads)
			}
		})
	}
}

func TestSubmissionDownloadPreservesEarlierTransferLimit(t *testing.T) {
	var actual context.Context
	s, r, token := submissionDeadlineFixture(t, submissionDeadlineObjects{read: func(ctx context.Context, _ ObjectRef) (io.ReadCloser, error) {
		actual = ctx
		return io.NopCloser(strings.NewReader("abc")), nil
	}})
	parentEnd := time.Now().Add(500 * time.Millisecond)
	ctx, cancel := context.WithDeadline(context.Background(), parentEnd)
	defer cancel()
	got, err := s.RedeemDownload(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Body.Close()
	deadline, ok := actual.Deadline()
	if !ok || deadline != parentEnd || got.Deadline != parentEnd || !deadline.Before(r.source.AuthorityUntil) {
		t.Fatal("submission ceiling extended earlier parent deadline")
	}
	body, err := io.ReadAll(got.Body)
	if err != nil || string(body) != "abc" {
		t.Fatal("current transfer refused", err)
	}
	if err = got.Body.Close(); err != nil || len(s.slots) != 0 {
		t.Fatal("current transfer slot not released", err)
	}
}

func TestSubmissionGrantMissingRepositoryRemainsUnavailable(t *testing.T) {
	s, r, _ := submissionDeadlineFixture(t, &downloadObjects{})
	id := r.source.SubmissionID
	session := identity.Session{ID: id}
	if _, err := s.IssueSubmissionDownload(context.Background(), session, id, r.source.Receipt.ID, id, 1); !errors.Is(err, ErrUnavailable) || r.issues != 0 {
		t.Fatal("missing submission repository enabled issue", err)
	}
	if _, err := s.SubmissionDownloadOperation(context.Background(), session, id, id); !errors.Is(err, ErrUnavailable) || r.redemptions != 0 {
		t.Fatal("missing submission repository enabled recovery", err)
	}
}
