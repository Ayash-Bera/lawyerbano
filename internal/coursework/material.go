package coursework

import (
	"context"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"time"
)

var (
	ErrValidation  = errors.New("invalid coursework request")
	ErrConflict    = errors.New("coursework revision or operation conflict")
	ErrNotFound    = errors.New("coursework resource not found")
	ErrUnavailable = errors.New("coursework unavailable")
	ErrHeld        = errors.New("coursework file inspection incomplete")
)

type MaterialInput struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	Title            string `json:"title"`
	Description      string `json:"description"`
}
type Material struct {
	ID          string         `json:"id"`
	CourseID    string         `json:"course_id"`
	BatchID     string         `json:"batch_id"`
	Revision    uint64         `json:"revision"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Published   bool           `json:"published"`
	CreatedAt   time.Time      `json:"created_at"`
	Files       []MaterialFile `json:"files"`
}
type MaterialFile struct {
	ReceiptID string `json:"receipt_id"`
	Filename  string `json:"filename"`
	Bytes     int64  `json:"bytes"`
	SHA256    string `json:"sha256"`
	State     string `json:"state"`
}
type PublishInput struct {
	ExpectedRevision uint64   `json:"expected_revision"`
	ReceiptIDs       []string `json:"receipt_ids"`
}
type MaterialPage struct {
	Materials  []Material `json:"materials"`
	NextCursor *string    `json:"next_cursor"`
}
type Batch struct {
	ID          string `json:"id"`
	CourseID    string `json:"course_id"`
	Title       string `json:"title"`
	CourseTitle string `json:"course_title"`
	AccessState string `json:"access_state"`
	CanUpload   bool   `json:"can_upload"`
}
type BatchPage struct {
	Batches    []Batch `json:"batches"`
	NextCursor *string `json:"next_cursor"`
}
type Repository interface {
	CheckHistory(context.Context) error
	Batches(context.Context, identity.Session, string, int) (BatchPage, error)
	Materials(context.Context, identity.Session, string, string, int) (MaterialPage, error)
	Material(context.Context, identity.Session, string) (Material, error)
	CreateMaterial(context.Context, identity.Session, string, string, MaterialInput) (Operation, error)
	EditMaterial(context.Context, identity.Session, string, string, MaterialInput) (Operation, error)
	PublishMaterial(context.Context, identity.Session, string, string, PublishInput) (Operation, error)
	Operation(context.Context, identity.Session, string) (Operation, error)
}
type Operation struct {
	ID         string `json:"operation_id"`
	Status     string `json:"status"`
	BatchID    string `json:"batch_id"`
	MaterialID string `json:"material_id"`
	UploadID   string `json:"upload_id,omitempty"`
	Revision   uint64 `json:"revision"`
}
