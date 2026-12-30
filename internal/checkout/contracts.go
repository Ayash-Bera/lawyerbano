package checkout

import (
	"context"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"time"
)

var (
	ErrUnavailable        = errors.New("checkout unavailable")
	ErrPaymentUnavailable = errors.New("payment reconciliation unavailable")
	ErrRecovery           = errors.New("financial recovery unavailable")
	ErrNotFound           = errors.New("purchase resource not found")
	ErrConflict           = errors.New("purchase operation conflict")
	ErrQuoteExpired       = errors.New("quote expired")
	ErrOfferChanged       = errors.New("offer changed")
	ErrPurchaseExists     = errors.New("purchase already exists")
	ErrPending            = errors.New("purchase operation pending")
	ErrValidation         = errors.New("invalid purchase input")
)

type TaxComponent struct {
	Label       string `json:"label"`
	AmountPaise int64  `json:"amount_paise"`
}
type TaxBreakdown struct {
	BasePaise     int64          `json:"base_paise"`
	TotalTaxPaise int64          `json:"total_tax_paise"`
	Components    []TaxComponent `json:"components"`
}
type Quote struct {
	ID                        string       `json:"id"`
	StudentID                 string       `json:"student_id"`
	CourseID                  string       `json:"course_id"`
	BatchID                   string       `json:"batch_id"`
	CourseTitle               string       `json:"course_title"`
	BatchTitle                string       `json:"batch_title"`
	PriceVersionID            string       `json:"price_version_id"`
	PolicyVersionID           string       `json:"policy_version_id"`
	TaxProfileVersionID       string       `json:"tax_profile_version_id"`
	CourseRevision            uint64       `json:"course_revision"`
	BatchRevision             uint64       `json:"batch_revision"`
	TotalPaise                int64        `json:"total_paise"`
	Currency                  string       `json:"currency"`
	TaxInclusive              bool         `json:"tax_inclusive"`
	TaxBreakdown              TaxBreakdown `json:"tax_breakdown"`
	RefundTerms               string       `json:"refund_terms"`
	ScheduleDisclosure        string       `json:"schedule_disclosure"`
	Timezone                  string       `json:"timezone"`
	FirstClassAt              time.Time    `json:"first_class_at"`
	SalesCloseAt              time.Time    `json:"sales_close_at"`
	IssuedAt                  time.Time    `json:"issued_at"`
	ExpiresAt                 time.Time    `json:"expires_at"`
	ServerNow                 time.Time    `json:"server_now"`
	AccessYears               int          `json:"access_years"`
	ClassAttendancePercent    int          `json:"class_attendance_percent"`
	CertificateClassesPercent int          `json:"certificate_classes_percent"`
}
type QuoteSnapshot struct {
	Quote               Quote      `json:"quote"`
	MerchantContext     string     `json:"merchant_context"`
	TaxApprovalRef      string     `json:"tax_approval_ref"`
	TaxApplicabilityRef string     `json:"tax_applicability_ref"`
	LastClassAt         *time.Time `json:"last_class_at"`
}
type QuoteRequest struct {
	BatchID         string `json:"batch_id"`
	PriceVersionID  string `json:"price_version_id"`
	PolicyVersionID string `json:"policy_version_id"`
}
type CreateRequest struct {
	QuoteID     string `json:"quote_id"`
	AcceptTerms bool   `json:"accept_terms"`
}
type Verification struct {
	OrderID   string `json:"razorpay_order_id"`
	PaymentID string `json:"razorpay_payment_id"`
	Signature string `json:"razorpay_signature"`
}
type AllowedActions struct {
	OpenCheckout bool `json:"open_checkout"`
	Verify       bool `json:"verify"`
	Reconcile    bool `json:"reconcile"`
}
type CheckoutParameters struct {
	KeyID            string    `json:"key_id,omitempty"`
	ProviderOrderID  string    `json:"provider_order_id"`
	AmountPaise      int64     `json:"amount_paise"`
	Currency         string    `json:"currency"`
	ExpiresAt        time.Time `json:"expires_at"`
	Provider         string    `json:"provider,omitempty"`
	APIVersion       string    `json:"api_version,omitempty"`
	Environment      string    `json:"environment,omitempty"`
	PaymentSessionID string    `json:"payment_session_id,omitempty"`
}
type Order struct {
	ID                  string              `json:"id"`
	Quote               Quote               `json:"quote"`
	Status              string              `json:"status"`
	PaymentStatus       string              `json:"payment_status"`
	EnrollmentState     *string             `json:"enrollment_state"`
	ReconciliationState string              `json:"reconciliation_state"`
	ReviewReasons       []string            `json:"review_reasons"`
	PurchaseConfirmedAt *time.Time          `json:"purchase_confirmed_at"`
	AccessExpiresAt     *time.Time          `json:"access_expires_at"`
	ProviderOrderID     *string             `json:"provider_order_id"`
	Revision            uint64              `json:"revision"`
	CreatedAt           time.Time           `json:"created_at"`
	UpdatedAt           time.Time           `json:"updated_at"`
	AllowedActions      AllowedActions      `json:"allowed_actions"`
	Checkout            *CheckoutParameters `json:"checkout"`
}
type OrderPage struct {
	Orders     []Order `json:"orders"`
	NextCursor *string `json:"next_cursor"`
}
type Operation struct {
	OperationID string  `json:"operation_id"`
	Status      string  `json:"status"`
	OrderID     *string `json:"order_id"`
	ErrorCode   *string `json:"error_code"`
}
type AttemptActions struct {
	CreateNew bool `json:"create_new"`
}
type Attempt struct {
	Operation      *Operation     `json:"attempt"`
	AllowedActions AttemptActions `json:"allowed_actions"`
	ReviewReasons  []string       `json:"review_reasons"`
}
type StoredOrder struct {
	Order                  Order
	Snapshot               QuoteSnapshot
	SnapshotHash           string
	State                  payments.PurchaseState
	Receipt, DispatchState string
	Epoch                  int64
	Confirmed              bool
}
type Repository interface {
	CheckHistory(context.Context) error
	CreateQuote(context.Context, identity.Session, string, QuoteRequest) (Quote, error)
	Quote(context.Context, identity.Session, string) (Quote, error)
	PrepareOrder(context.Context, identity.Session, string, CreateRequest) (StoredOrder, bool, error)
	Order(context.Context, identity.Session, string) (StoredOrder, error)
	LoadForReconciliation(context.Context, string) (StoredOrder, error)
	Orders(context.Context, identity.Session, int, string) (OrderPage, error)
	Operation(context.Context, identity.Session, string) (Operation, error)
	CurrentAttempt(context.Context, identity.Session, string) (Attempt, error)
	ClaimDispatch(context.Context, identity.Session, string) (bool, error)
	AuthorizeDispatch(context.Context, identity.Session, string) (StoredOrder, error)
	AuthorizeCheckout(context.Context, identity.Session, string) (CheckoutParameters, error)
	Associate(context.Context, string, payments.ProviderOrder) error
	RecordDispatchFailure(context.Context, string, bool) error
	Observe(context.Context, string, payments.VerifiedObservation) error
	QueueReconciliation(context.Context, identity.Session, string, string) error
	Intake(context.Context, string, payments.VerifiedWebhook) (bool, error)
}
type Provider interface {
	payments.Provider
	VerifyCheckout(string, string, string) error
	VerifyWebhook([]byte, string) (payments.VerifiedWebhook, error)
}
