package attachments

import (
	"context"
	"time"
)

type Upload struct {
	ID            string    `json:"id"`
	OperationID   string    `json:"operation_id"`
	Binding       Binding   `json:"binding"`
	Filename      string    `json:"filename"`
	ExpectedBytes int64     `json:"expected_bytes"`
	State         State     `json:"state"`
	Revision      uint64    `json:"revision"`
	ExpiresAt     time.Time `json:"expires_at"`
	MultipartID   string    `json:"-"`
	Receipt       *Receipt  `json:"receipt"`
	Reason        string    `json:"reason"`
}
type Part struct {
	Number int    `json:"number"`
	Bytes  int64  `json:"bytes"`
	ETag   string `json:"etag"`
}
type SignedPart struct {
	Number    int               `json:"number"`
	Bytes     int64             `json:"bytes"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expires_at"`
}
type ObjectStore interface {
	FreezeStore
	Begin(context.Context, Upload) (string, error)
	PresignPart(context.Context, Upload, Part) (SignedPart, error)
	Complete(context.Context, Upload, []Part) (ObjectRef, error)
	Staging(context.Context, Upload) (ObjectRef, error)
	Abort(context.Context, Upload) error
}

type UploadInput struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	Filename         string `json:"filename"`
	Bytes            int64  `json:"bytes"`
}
type UploadLimits struct {
	TTL, WorkTimeout         time.Duration
	AccountBytes, BatchBytes int64
}

type PartInput struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	Number           int    `json:"number"`
}
type CompleteInput struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	Parts            []Part `json:"parts"`
}
