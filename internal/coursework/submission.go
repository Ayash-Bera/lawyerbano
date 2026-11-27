package coursework

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

type SubmissionInput struct {
	ExpectedRevision   uint64   `json:"expected_revision"`
	AssignmentRevision uint64   `json:"assignment_revision"`
	Receipts           []string `json:"receipts"`
}

func (v SubmissionInput) Valid() bool {
	if v.ExpectedRevision >= 1<<63-1 || v.AssignmentRevision == 0 || v.AssignmentRevision >= 1<<63-1 || len(v.Receipts) < 1 || len(v.Receipts) > 20 {
		return false
	}
	seen := map[string]bool{}
	for _, id := range v.Receipts {
		parsed, err := uuid.Parse(id)
		if err != nil || parsed == uuid.Nil || parsed.String() != id || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

type SubmissionFile struct {
	ReceiptID  string            `json:"receipt_id"`
	Filename   string            `json:"filename"`
	SHA256     string            `json:"sha256"`
	Bytes      int64             `json:"bytes"`
	ReceivedAt time.Time         `json:"received_at"`
	State      attachments.State `json:"state"`
}

func SubmissionStatus(files []SubmissionFile) string {
	if len(files) == 0 {
		return "pending"
	}
	pending := false
	for _, f := range files {
		switch f.State {
		case attachments.Released:
		case attachments.Blocked, attachments.InspectionRequired, attachments.ScanError:
			return "held"
		default:
			pending = true
		}
	}
	if pending {
		return "pending"
	}
	return "ready"
}

type Submission struct {
	ID                 string           `json:"id"`
	AssignmentID       string           `json:"assignment_id"`
	BatchID            string           `json:"batch_id"`
	OwnerID            string           `json:"owner_id"`
	Revision           uint64           `json:"revision"`
	AssignmentRevision uint64           `json:"assignment_revision"`
	Current            bool             `json:"current"`
	ReceivedAt         time.Time        `json:"received_at"`
	Title              string           `json:"title"`
	Instructions       string           `json:"instructions"`
	MaximumMarks       string           `json:"maximum_marks"`
	OpensAt            time.Time        `json:"opens_at"`
	DueAt              time.Time        `json:"due_at"`
	Status             string           `json:"status"`
	Files              []SubmissionFile `json:"files"`
}

type SubmissionOperation struct {
	ID                 string `json:"operation_id"`
	Status             string `json:"status"`
	SubmissionID       string `json:"submission_id"`
	AssignmentID       string `json:"assignment_id"`
	BatchID            string `json:"batch_id"`
	Revision           uint64 `json:"revision"`
	AssignmentRevision uint64 `json:"assignment_revision"`
}

type SubmissionPage struct {
	Submissions []Submission `json:"submissions"`
	NextCursor  *string      `json:"next_cursor"`
}
type SubmissionHistory struct {
	Revisions    []Submission `json:"revisions"`
	NextRevision *uint64      `json:"next_revision"`
}
type SubmissionRepository interface {
	CommitSubmission(context.Context, identity.Session, string, string, SubmissionInput) (SubmissionOperation, error)
	Submission(context.Context, identity.Session, string) (Submission, error)
	OwnSubmission(context.Context, identity.Session, string) (Submission, error)
	SubmissionHistory(context.Context, identity.Session, string, uint64, int) (SubmissionHistory, error)
	Submissions(context.Context, identity.Session, string, string, int) (SubmissionPage, error)
	SubmissionOperation(context.Context, identity.Session, string) (SubmissionOperation, error)
}
