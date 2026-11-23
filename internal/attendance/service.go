package attendance

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

const MaxCommandBodyBytes = 16 << 10

func commandBodyFits(value any) bool {
	var raw bytes.Buffer
	encoder := json.NewEncoder(&raw)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value) == nil && raw.Len()-1 <= MaxCommandBodyBytes
}

type Query struct {
	Limit int
	After string
}

func (q Query) Validate() error {
	if q.Limit < 1 || q.Limit > 100 || q.After != "" && !validID(q.After) {
		return ErrValidation
	}
	return nil
}

type Actions struct {
	RequestReview bool `json:"request_review"`
	Correct       bool `json:"correct"`
}
type Row struct {
	EvaluationID         *string  `json:"evaluation_id"`
	BatchID              string   `json:"batch_id"`
	ClassID              string   `json:"class_id"`
	LogicalClassID       string   `json:"logical_class_id"`
	EnrollmentID         string   `json:"enrollment_id"`
	StudentID            string   `json:"student_id"`
	Title                string   `json:"title"`
	StudentName          string   `json:"student_name"`
	Revision             uint64   `json:"revision"`
	ReviewRevision       uint64   `json:"review_revision"`
	SourceManifestSHA256 string   `json:"source_manifest_sha256"`
	Status               Status   `json:"status"`
	Final                bool     `json:"final"`
	PendingReview        bool     `json:"pending_review"`
	AttendedMS           int64    `json:"attended_ms"`
	TeachingMS           int64    `json:"teaching_ms"`
	RequiredMS           int64    `json:"required_ms"`
	Reasons              []string `json:"reasons"`
	EvidenceAvailable    bool     `json:"evidence_available"`
	AllowedActions       Actions  `json:"allowed_actions"`
}
type Page struct {
	Items      []Row   `json:"items"`
	NextCursor *string `json:"next_cursor"`
}
type HistoricalBatch struct {
	BatchID     string `json:"batch_id"`
	CourseTitle string `json:"course_title"`
	BatchTitle  string `json:"batch_title"`
}
type HistoricalBatches struct {
	Items      []HistoricalBatch `json:"items"`
	NextCursor *string           `json:"next_cursor"`
}
type HistoryEntry struct {
	ID           string `json:"id"`
	EvaluationID string `json:"evaluation_id"`
	Revision     uint64 `json:"revision"`
	Kind         string `json:"kind"`
	Reason       string `json:"reason"`
	SourceRef    string `json:"source_ref"`
}
type HistoryPage struct {
	Items      []HistoryEntry `json:"items"`
	NextCursor *string        `json:"next_cursor"`
}
type Expected struct {
	Revision             uint64 `json:"expected_revision"`
	ReviewRevision       uint64 `json:"expected_review_revision"`
	SourceManifestSHA256 string `json:"expected_source_sha256"`
}
type ReviewRequest struct {
	Expected
	Reason string `json:"reason"`
}
type ReconcileRequest struct {
	ExpectedClassRevision uint64 `json:"expected_class_revision"`
	Reason                string `json:"reason"`
}

func (r ReconcileRequest) Validate() error {
	if r.ExpectedClassRevision == 0 || r.ExpectedClassRevision > 1<<53-1 || !PlainText(r.Reason, 1000) || !commandBodyFits(r) {
		return ErrValidation
	}
	return nil
}

type RowBindingCorrection struct {
	Page            int      `json:"page"`
	Row             int      `json:"row"`
	EventReceiptIDs []string `json:"event_receipt_ids"`
}
type CorrectionChange struct {
	Kind     string                 `json:"kind"`
	Teaching []Interval             `json:"teaching,omitempty"`
	Rows     []RowBindingCorrection `json:"rows,omitempty"`
}
type Correction struct {
	Expected
	EnrollmentID string           `json:"enrollment_id"`
	Reason       string           `json:"reason"`
	SourceRef    string           `json:"source_ref"`
	Change       CorrectionChange `json:"change"`
}
type Receipt struct {
	OperationID    string  `json:"operation_id"`
	State          string  `json:"state"`
	Revision       uint64  `json:"revision"`
	ReviewRevision uint64  `json:"review_revision"`
	WorkID         *string `json:"work_id,omitempty"`
}

func (e Expected) Validate() error {
	if e.Revision == 0 || e.Revision > 1<<53-1 || e.ReviewRevision > 1<<53-1 || !validDigest(e.SourceManifestSHA256) {
		return ErrValidation
	}
	return nil
}
func PlainText(value string, limit int) bool {
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > limit || strings.TrimSpace(value) == "" {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return false
		}
	}
	return true
}
func (r ReviewRequest) Validate() error {
	if r.Expected.Validate() != nil || !PlainText(r.Reason, 1000) || !commandBodyFits(r) {
		return ErrValidation
	}
	return nil
}
func (c Correction) Validate() error {
	if c.Expected.Validate() != nil || !validID(c.EnrollmentID) || !PlainText(c.Reason, 1000) || !validID(c.SourceRef) || !commandBodyFits(c) {
		return ErrValidation
	}
	return c.Change.Validate()
}
func (c CorrectionChange) Validate() error {
	switch c.Kind {
	case "teaching":
		if len(c.Teaching) == 0 || len(c.Teaching) > 100 || len(c.Rows) > 0 {
			return ErrValidation
		}
		if _, ok := union(c.Teaching); !ok {
			return ErrValidation
		}
	case "participant_binding":
		if len(c.Rows) == 0 || len(c.Rows) > 5000 || len(c.Teaching) > 0 {
			return ErrValidation
		}
		seen := map[[2]int]bool{}
		for _, r := range c.Rows {
			key := [2]int{r.Page, r.Row}
			if r.Page < 1 || r.Page > MaxReportPages || r.Row < 0 || r.Row >= 100 || seen[key] || len(r.EventReceiptIDs) > 100 {
				return ErrValidation
			}
			seenIDs := map[string]bool{}
			for _, id := range r.EventReceiptIDs {
				if !validID(id) || seenIDs[id] {
					return ErrValidation
				}
				seenIDs[id] = true
			}
			seen[key] = true
		}
	case "confirm_source":
		if len(c.Rows) > 0 || len(c.Teaching) > 0 {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return nil
}

type Repository interface {
	GetOwnBatches(context.Context, identity.Session, Query) (HistoricalBatches, error)
	GetOwnBatch(context.Context, identity.Session, string, Query) (Page, error)
	GetOwnClass(context.Context, identity.Session, string) (Row, error)
	GetStaffClass(context.Context, identity.Session, string, Query) (Page, error)
	GetHistory(context.Context, identity.Session, string, string, Query) (HistoryPage, error)
	RequestReview(context.Context, identity.Session, string, string, ReviewRequest) (Receipt, error)
	Correct(context.Context, identity.Session, string, string, Correction) (Receipt, error)
	Reconcile(context.Context, identity.Session, string, string, ReconcileRequest) (Receipt, error)
}
