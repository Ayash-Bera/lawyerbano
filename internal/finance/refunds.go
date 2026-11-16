package finance

import (
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

var ErrValidation = checkout.ErrValidation
var ErrRefundState = errors.New("refund state conflict")
var ErrRefundBalance = errors.New("insufficient refund balance")
var ErrRefundEvidence = errors.New("refund evidence unavailable")

type Operation struct {
	OperationID  string  `json:"operation_id"`
	Status       string  `json:"status"`
	ResourceKind string  `json:"resource_kind"`
	ResourceID   *string `json:"resource_id"`
	ErrorCode    *string `json:"error_code"`
}

type RefundActions struct {
	Approve   bool `json:"approve"`
	Reject    bool `json:"reject"`
	Cancel    bool `json:"cancel"`
	Execute   bool `json:"execute"`
	Reconcile bool `json:"reconcile"`
}

type RefundDecision struct {
	ActorID   string    `json:"actor_id"`
	Reason    string    `json:"reason"`
	DecidedAt time.Time `json:"decided_at"`
}

type Refund struct {
	ID               string                         `json:"id"`
	OrderID          string                         `json:"order_id"`
	PolicyVersionID  string                         `json:"policy_version_id"`
	Reason           string                         `json:"reason"`
	Revision         uint64                         `json:"revision"`
	ApprovalStatus   string                         `json:"approval_status"`
	ExecutionStatus  string                         `json:"execution_status"`
	AmountPaise      *int64                         `json:"amount_paise"`
	Currency         string                         `json:"currency"`
	AccessTreatment  *payments.RefundAccessDecision `json:"access_treatment"`
	EffectiveAccess  string                         `json:"effective_access"`
	Decision         *RefundDecision                `json:"decision"`
	ProviderRefundID *string                        `json:"provider_refund_id"`
	CreatedAt        time.Time                      `json:"created_at"`
	UpdatedAt        time.Time                      `json:"updated_at"`
	ProcessedAt      *time.Time                     `json:"processed_at"`
	LastOperationID  *string                        `json:"last_operation_id"`
	OperationStatus  string                         `json:"operation_status"`
	AllowedActions   RefundActions                  `json:"allowed_actions"`
}

type RefundPolicy struct {
	VersionID string `json:"version_id"`
	Terms     string `json:"terms"`
}

type RefundBalance struct {
	CapturedPaise  int64  `json:"captured_paise"`
	ProcessedPaise int64  `json:"processed_paise"`
	ReservedPaise  int64  `json:"reserved_paise"`
	AvailablePaise int64  `json:"available_paise"`
	Currency       string `json:"currency"`
}

type RequestActions struct {
	Request bool `json:"request"`
}

type RefundPage struct {
	OrderID          string         `json:"order_id"`
	Policy           RefundPolicy   `json:"policy"`
	Balance          RefundBalance  `json:"balance"`
	Refunds          []Refund       `json:"refunds"`
	NextCursor       *string        `json:"next_cursor"`
	CurrentRequestID *string        `json:"current_request_id"`
	AllowedActions   RequestActions `json:"allowed_actions"`
	ReviewReasons    []string       `json:"review_reasons"`
}

type StaffRefundPage struct {
	Refunds    []Refund `json:"refunds"`
	NextCursor *string  `json:"next_cursor"`
}

type RequestRefund struct {
	Reason string `json:"reason"`
}

type DecideRefund struct {
	ExpectedRevision uint64                         `json:"expected_revision"`
	Decision         string                         `json:"decision"`
	Reason           string                         `json:"reason"`
	AmountPaise      *int64                         `json:"amount_paise,omitempty"`
	AccessTreatment  *payments.RefundAccessDecision `json:"access_treatment,omitempty"`
}

type RevisionRequest struct {
	ExpectedRevision uint64 `json:"expected_revision"`
}
type ReasonRequest struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	Reason           string `json:"reason"`
}
