package followup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/csvexport"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

var (
	ErrValidation  = errors.New("invalid followup request")
	ErrNotFound    = errors.New("followup resource not found")
	ErrConflict    = errors.New("followup revision or command conflict")
	ErrUnavailable = errors.New("followup proof unavailable")
	ErrLimit       = errors.New("followup result exceeds bounded query")
)

const ExportMaxRows = 500
const ScanMaxRows = 1000

type Scope struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
}
type Query struct {
	Scope    Scope  `json:"scope"`
	Q        string `json:"q,omitempty"`
	Source   string `json:"source,omitempty"`
	State    string `json:"state,omitempty"`
	Type     string `json:"type,omitempty"`
	Severity string `json:"severity,omitempty"`
	Unread   bool   `json:"unread,omitempty"`
	Limit    int    `json:"limit"`
	After    string `json:"after,omitempty"`
}
type Evidence struct{ Verified, Captured, Refunded, Pending, Unknown, Review bool }

func Classify(e Evidence) string {
	if !e.Verified {
		return "unknown"
	}
	if e.Captured {
		return "captured"
	}
	if e.Review {
		return "review_required"
	}
	if e.Unknown {
		return "unknown"
	}
	if e.Pending {
		return "pending"
	}
	return "no_captured_purchase"
}
func ID(s string) bool {
	v, err := uuid.Parse(s)
	return err == nil && v.String() == s && v != uuid.Nil
}
func SourceID(s string) bool {
	kind, id, ok := strings.Cut(s, ":")
	return ok && slices.Contains([]string{"callback", "account", "order", "intake", "finance", "security", "outbox"}, kind) && ID(id)
}
func ValidateScope(s Scope) error {
	if s.Kind == "platform" && s.ID == "" || (s.Kind == "course" || s.Kind == "batch") && ID(s.ID) {
		return nil
	}
	return ErrValidation
}
func ValidateQuery(q Query) error {
	if ValidateScope(q.Scope) != nil || q.Limit < 1 || q.Limit > 100 || utf8.RuneCountInString(q.Q) > 120 || !utf8.ValidString(q.Q) || strings.IndexFunc(q.Q, unicode.IsControl) >= 0 || q.After != "" && !SourceID(q.After) || !slices.Contains([]string{"", "callback", "account"}, q.Source) || !slices.Contains([]string{"", "no_captured_purchase", "pending", "unknown", "review_required", "captured", "callback_interest"}, q.State) || !slices.Contains([]string{"", "provider_intake", "financial_application", "security_application", "processing_failure", "outbox_intent"}, q.Type) || !slices.Contains([]string{"", "info", "warning", "error"}, q.Severity) {
		return ErrValidation
	}
	return nil
}

type Contact struct {
	SourceID string `json:"source_id"`
	Name     string `json:"name"`
	Phone    string `json:"phone"`
	Email    string `json:"email"`
	Purpose  string `json:"contact_purpose"`
}
type Lead struct {
	Contact
	Source    string    `json:"source"`
	CourseID  string    `json:"course_id,omitempty"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	Related   []string  `json:"related_sources"`
}
type LeadPage struct {
	Leads        []Lead    `json:"leads"`
	NextCursor   string    `json:"next_cursor,omitempty"`
	AsOf         time.Time `json:"as_of"`
	FinanceProof string    `json:"finance_proof"`
}
type Purchase struct {
	ID                  string     `json:"id"`
	AccountID           string     `json:"account_id"`
	AccountName         string     `json:"account_name"`
	CourseID            string     `json:"course_id"`
	CourseTitle         string     `json:"course_title"`
	BatchID             string     `json:"batch_id"`
	BatchTitle          string     `json:"batch_title"`
	State               string     `json:"state"`
	OrderState          string     `json:"order_state"`
	PaymentState        string     `json:"payment_state"`
	ReconciliationState string     `json:"reconciliation_state"`
	CapturedAt          *time.Time `json:"captured_at,omitempty"`
	CapturedPaise       *int64     `json:"captured_paise,omitempty"`
	RefundedPaise       *int64     `json:"refunded_paise,omitempty"`
	EnrollmentState     string     `json:"enrollment_state,omitempty"`
	ReviewReasons       []string   `json:"review_reasons"`
	Revision            uint64     `json:"revision"`
	CreatedAt           time.Time  `json:"created_at"`
}
type PurchasePage struct {
	Purchases    []Purchase `json:"purchases"`
	NextCursor   string     `json:"next_cursor,omitempty"`
	AsOf         time.Time  `json:"as_of"`
	FinanceProof string     `json:"finance_proof"`
}
type Scopes struct {
	Read          []Scope           `json:"read"`
	Export        []Scope           `json:"export"`
	Events        bool              `json:"events"`
	ExportMaxRows int               `json:"export_max_rows"`
	ExportCheck   *ExportScopeCheck `json:"export_check,omitempty"`
}
type ExportScopeCheck struct {
	Scope   Scope `json:"scope"`
	Allowed bool  `json:"allowed"`
}
type ScopeChoice struct {
	Scope Scope  `json:"scope"`
	Label string `json:"label"`
}
type ExportRequest struct {
	Query            Query  `json:"query"`
	ExpectedRevision uint64 `json:"expected_revision"`
}
type Export struct {
	ID        string    `json:"id"`
	Query     Query     `json:"query"`
	AsOf      time.Time `json:"as_of"`
	RowCount  int       `json:"row_count"`
	SourceIDs []string  `json:"source_ids"`
	SHA256    string    `json:"sha256"`
	Revision  uint64    `json:"revision"`
	ExpiresAt time.Time `json:"expires_at"`
}
type Download struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Content     string `json:"content"`
}
type Event struct {
	ID       string    `json:"id"`
	Type     string    `json:"type"`
	Severity string    `json:"severity"`
	State    string    `json:"state"`
	Summary  string    `json:"summary"`
	CourseID string    `json:"course_id,omitempty"`
	BatchID  string    `json:"batch_id,omitempty"`
	At       time.Time `json:"at"`
	Version  string    `json:"version"`
	Read     bool      `json:"read"`
	Revision uint64    `json:"revision"`
}
type EventPage struct {
	Events     []Event   `json:"events"`
	NextCursor string    `json:"next_cursor,omitempty"`
	Unread     int       `json:"unread"`
	AsOf       time.Time `json:"as_of"`
}
type ReadRequest struct {
	Query            Query  `json:"query"`
	EventID          string `json:"event_id"`
	Version          string `json:"version"`
	ExpectedRevision uint64 `json:"expected_revision"`
	Read             bool   `json:"read"`
}
type Repository interface {
	Scopes(context.Context, identity.Session, ...Scope) (Scopes, error)
	Choices(context.Context, identity.Session, string, string, discussions.Query) (discussions.Page[ScopeChoice], error)
	Leads(context.Context, identity.Session, Query) (LeadPage, error)
	Purchases(context.Context, identity.Session, Query) (PurchasePage, error)
	CreateExport(context.Context, identity.Session, string, ExportRequest) (Export, error)
	Export(context.Context, identity.Session, string) (Export, error)
	Download(context.Context, identity.Session, string) (Download, error)
	Events(context.Context, identity.Session, Query) (EventPage, error)
	MarkRead(context.Context, identity.Session, string, ReadRequest) (Event, error)
}
type contactsSource struct {
	rows []Contact
	i    int
}

func (s *contactsSource) Next(context.Context) ([]csvexport.Cell, error) {
	if s.i >= len(s.rows) {
		return nil, io.EOF
	}
	r := s.rows[s.i]
	s.i++
	out := []csvexport.Cell{}
	for _, v := range []string{r.SourceID, r.Name, r.Phone, r.Email, r.Purpose} {
		out = append(out, csvexport.Cell{Kind: csvexport.Text, Value: v})
	}
	return out, nil
}
func ContactCSV(ctx context.Context, rows []Contact) ([]byte, error) {
	var b bytes.Buffer
	_, err := csvexport.Write(ctx, &b, []string{"source_id", "name", "phone", "email", "contact_purpose"}, &contactsSource{rows: rows}, csvexport.Limits{MaxRows: ExportMaxRows, MaxColumns: 5, MaxCellBytes: 1024, MaxBytes: 1 << 20})
	if err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
