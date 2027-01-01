package attachments

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestAuthorizedMaterialDownloadDeadlineAndRevalidation(t *testing.T) {
	for _, scenario := range []string{"expired", "revoked", "valid"} {
		t.Run(scenario, func(t *testing.T) {
			reads := 0
			objects := submissionDeadlineObjects{read: func(context.Context, ObjectRef) (io.ReadCloser, error) {
				reads++
				return io.NopCloser(strings.NewReader("abc")), nil
			}}
			service, repo, _ := submissionDeadlineFixture(t, objects)
			source := repo.source
			source.Receipt.Binding = Binding{Purpose: Material, OwnerID: source.Receipt.Binding.OwnerID, BatchID: source.Receipt.Binding.BatchID, MaterialID: source.Receipt.Binding.AssignmentID}
			source.SubmissionID = ""
			source.SubmissionRevision = 0
			source.AuthorityUntil = time.Now().Add(400 * time.Millisecond)
			if scenario == "expired" {
				source.AuthorityUntil = time.Now().Add(-time.Second)
			}
			checks := 0
			transfer, err := service.OpenAuthorizedDownload(context.Background(), func(context.Context) (DownloadSource, error) { return source, nil }, func(context.Context, DownloadSource) error {
				checks++
				if scenario == "revoked" {
					return ErrUnavailable
				}
				return nil
			})
			switch scenario {
			case "expired":
				if !errors.Is(err, ErrIntegrity) || reads != 0 {
					t.Fatal("expired acquisition", err, reads)
				}
			case "revoked":
				if !errors.Is(err, ErrUnavailable) || reads != 1 || checks != 1 {
					t.Fatal("revoked bytes", err, reads, checks)
				}
			case "valid":
				if err != nil {
					t.Fatal(err)
				}
				defer transfer.Body.Close()
				if transfer.Deadline.After(source.AuthorityUntil) {
					t.Fatal("extended authority deadline")
				}
				if err = transfer.Revalidate(); err != nil || checks != 2 {
					t.Fatal("response-time authority", err)
				}
			}
			if scenario != "valid" && len(service.slots) != 0 {
				t.Fatal("failed transfer retained slot")
			}
		})
	}
}
