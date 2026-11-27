package attachments

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

type submissionRevalidationFixture struct {
	*downloadRepository
	reached chan context.Context
}

func (r *submissionRevalidationFixture) RevalidateDownload(ctx context.Context, original DownloadSource) error {
	if original.Receipt.Binding.AssignmentRevision != 7 {
		return ErrIntegrity
	}
	r.reached <- ctx
	<-ctx.Done()
	return ctx.Err()
}

func TestSubmissionPinnedCurrentExpiredAndRestoredTransfer(t *testing.T) {
	objects := submissionDeadlineObjects{read: func(context.Context, ObjectRef) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("abc")), nil
	}}
	current := func() {
		t.Helper()
		s, r, token := submissionDeadlineFixture(t, objects)
		r.source.Receipt.Binding.AssignmentRevision = 7
		transfer, err := s.RedeemDownload(context.Background(), token)
		if err != nil {
			t.Fatal("current transfer refused", err)
		}
		defer transfer.Body.Close()
		body, err := io.ReadAll(transfer.Body)
		if err != nil || string(body) != "abc" {
			t.Fatal("original bytes changed", err)
		}
		if err = transfer.Revalidate(); err != nil {
			t.Fatal("current revalidation refused", err)
		}
		if err = transfer.Body.Close(); err != nil || len(s.slots) != 0 {
			t.Fatal("transfer did not release slot", err)
		}
	}
	current()
	s, r, token := submissionDeadlineFixture(t, objects)
	r.source.Receipt.Binding.AssignmentRevision = 7
	r.source.AuthorityUntil = time.Now().Add(100 * time.Millisecond)
	repo := &submissionRevalidationFixture{downloadRepository: r, reached: make(chan context.Context, 1)}
	s.repository = repo
	type outcome struct {
		transfer Download
		err      error
	}
	done := make(chan outcome, 1)
	go func() { v, err := s.RedeemDownload(context.Background(), token); done <- outcome{v, err} }()
	select {
	case ctx := <-repo.reached:
		end, ok := ctx.Deadline()
		if !ok || end.After(r.source.AuthorityUntil) {
			t.Fatal("revalidation lost original ceiling")
		}
		t.Log("reached object acquisition and revalidation with pinned revision")
	case <-time.After(time.Second):
		t.Fatal("revalidation boundary not reached")
	}
	select {
	case result := <-done:
		if !errors.Is(result.err, context.DeadlineExceeded) || result.transfer.Body != nil || result.transfer.Size != 0 || len(s.slots) != 0 {
			t.Fatal("expired revalidation returned transfer", result.err)
		}
	case <-time.After(time.Second):
		t.Fatal("revalidation outlived original authority")
	}
	current()
	t.Log("expired original refused; fresh current transfer restored")
}

func TestSubmissionBindingPinsOriginalRevision(t *testing.T) {
	id := "10000000-0000-4000-8000-000000000001"
	for _, revision := range []uint64{0, 1, 7, 1<<63 - 1} {
		binding := Binding{Purpose: Submission, OwnerID: id, BatchID: id, AssignmentID: id, AssignmentRevision: revision}
		valid := revision > 0 && revision < 1<<63-1
		if (binding.Validate() == nil) != valid {
			t.Fatal("incorrect pinned revision admission", revision)
		}
	}
	binding := Binding{Purpose: Material, OwnerID: id, BatchID: id, MaterialID: id}
	if binding.Validate() != nil {
		t.Fatal("material identity changed")
	}
	binding.AssignmentRevision = 1
	if binding.Validate() == nil {
		t.Fatal("mixed material/submission identity accepted")
	}
}
