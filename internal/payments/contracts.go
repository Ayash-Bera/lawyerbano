// Package payments separates verified financial facts from proposed admission changes.
package payments

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
)

type Money struct {
	AmountPaise int64
	Currency    string
}

type Quote struct {
	LocalOrderID, QuoteID, StudentID, CourseID, BatchID                                 string
	PriceVersionID, PolicyVersionID, TaxProfileVersionID, SnapshotHash, MerchantContext string
	Total                                                                               Money
	CourseRevision, BatchRevision                                                       uint64
	IssuedAt, ExpiresAt, SalesCloseAt, FirstClassAt                                     time.Time
}

type OfferState struct {
	CourseID, BatchID, MerchantContext                        string
	PriceVersionID, PolicyVersionID, TaxProfileVersionID      string
	Total                                                     Money
	CourseRevision, BatchRevision                             uint64
	StartsAt, SalesOpenAt, SalesCloseAt                       time.Time
	CoursePublished, BatchPublished, Canceled, HasHeldClasses bool
	QuotedVersionsValid, MateriallyChanged                    bool
}

type QuoteDecision struct {
	Eligible bool
	Reasons  []ReviewReason
}

type FinancialState struct {
	ProviderOrderID, CapturedPaymentID string
	Captured                           bool
	CapturedTotal                      Money
	ProcessedRefundPaise               int64
	PurchaseConfirmedAt                time.Time
}

type RefundAccessDecision string

const (
	RefundUnreviewed RefundAccessDecision = "unreviewed"
	RefundRetain     RefundAccessDecision = "retain"
	RefundRevoke     RefundAccessDecision = "revoke"
)

type AccessState struct {
	EnrollmentState                  entitlements.State
	AdmissionHeld, AuditedSuspension bool
	DisputeSuspended                 bool
	DisputeResumeState               entitlements.State
	RefundAccess                     RefundAccessDecision
}

type PurchaseState struct {
	Financial FinancialState
	Access    AccessState
}

type CaptureEvidenceKind string

const (
	CaptureTimingUnknown CaptureEvidenceKind = "none"
	ServerObserved       CaptureEvidenceKind = "server_observed"
)

// CapturedBy is a verified upper bound, not an exact provider capture timestamp.
type CaptureEvidence struct {
	Kind       CaptureEvidenceKind
	CapturedBy time.Time
	Reference  string
}

type VerifiedObservation struct {
	Order                ProviderOrder
	Payment              ProviderPayment
	Refunds              []ProviderRefund
	RefundsComplete      bool
	ProcessedRefundPaise int64
	RefundsObservedAt    time.Time
	CaptureTiming        CaptureEvidence
}

type ExistingPurchase struct {
	LocalOrderID, PaymentID string
	PurchaseConfirmedAt     time.Time
}

type DecisionContext struct {
	CommitTime                   time.Time
	Offer                        OfferState
	ExistingStudentBatchPurchase *ExistingPurchase
}

// The caller persists this proposal under current locks and the financial recovery barrier.
type Transition struct {
	Financial                                   FinancialState
	Access                                      AccessState
	ReviewReasons                               []ReviewReason
	NewlyConfirmedCapture, FulfillmentRequested bool
}

type ReviewReason string

const (
	InvalidQuote           ReviewReason = "invalid_quote"
	OfferUnavailable       ReviewReason = "offer_unavailable"
	QuoteExpired           ReviewReason = "quote_expired"
	OfferChanged           ReviewReason = "offer_changed"
	IdentityMismatch       ReviewReason = "identity_mismatch"
	AmountMismatch         ReviewReason = "amount_mismatch"
	NotCaptured            ReviewReason = "not_captured"
	CaptureTimingUnproven  ReviewReason = "capture_timing_unknown"
	CaptureAfterCutoff     ReviewReason = "capture_after_cutoff"
	RefundsIncomplete      ReviewReason = "refunds_incomplete"
	RefundAccessUnreviewed ReviewReason = "refund_access_unreviewed"
	DuplicatePurchase      ReviewReason = "duplicate_purchase"
	AdmissionHeld          ReviewReason = "admission_held"
	Suspended              ReviewReason = "suspended"
	Revoked                ReviewReason = "revoked"
)

type ProviderOrder struct {
	ID, Receipt, Status, MerchantContext      string
	Total                                     Money
	AmountPaidPaise, AmountDuePaise, Attempts int64
	PartialPayment                            bool
	CreatedAt                                 time.Time
	Binding                                   *GatewayBinding   `json:",omitempty"`
	PaymentSessionID                          string            `json:",omitempty"`
	CheckoutIdentity                          *CheckoutIdentity `json:",omitempty"`
}

type ProviderPayment struct {
	ID, OrderID, Status, MerchantContext, RefundStatus string
	Total                                              Money
	Captured                                           bool
	AmountRefundedPaise                                int64
	CreatedAt                                          time.Time
	Binding                                            *GatewayBinding `json:",omitempty"`
	CapturedAt                                         *time.Time      `json:",omitempty"`
}

type ProviderRefund struct {
	ID, PaymentID, Status string
	Total                 Money
	CreatedAt             time.Time
	Binding               *GatewayBinding `json:",omitempty"`
}

type PageQuery struct{ Count, Skip int }
type ReceiptQuery struct {
	Receipt string
	Page    PageQuery
}

// Complete marks a terminal page. Unique association requires every preceding page too.
type OrderPage struct {
	Items             []ProviderOrder
	HasMore, Complete bool
	NextSkip          int
}
type PaymentPage struct {
	Items             []ProviderPayment
	HasMore, Complete bool
	NextSkip          int
}
type RefundPage struct {
	Items             []ProviderRefund
	HasMore, Complete bool
	NextSkip          int
}

type CreateOrderRequest struct {
	Total                          Money
	Receipt, LocalOrderID, QuoteID string
	Customer                       *Customer `json:",omitempty"`
	ExpiresAt                      time.Time `json:",omitzero"`
	IdempotencyKey                 string    `json:",omitempty"`
}

type Provider interface {
	CreateOrder(context.Context, CreateOrderRequest) (ProviderOrder, error)
	FetchOrder(context.Context, string) (ProviderOrder, error)
	FindOrdersByReceipt(context.Context, ReceiptQuery) (OrderPage, error)
	FetchPayment(context.Context, string) (ProviderPayment, error)
	ListOrderPayments(context.Context, string, PageQuery) (PaymentPage, error)
	ListPaymentRefunds(context.Context, string, PageQuery) (RefundPage, error)
}

// CreatedAt is event creation time and supplies no trusted capture timing by itself.
type VerifiedWebhook struct {
	AccountID, Type string
	CreatedAt       time.Time
	BodySHA256      [32]byte
	Order           *ProviderOrder
	Payment         *ProviderPayment
	Refund          *ProviderRefund
	Binding         *GatewayBinding `json:",omitempty"`
	EventID         string          `json:",omitempty"`
	OrderID         string          `json:",omitempty"`
}

type ProviderErrorKind string

const (
	Unsent         ProviderErrorKind = "unsent"
	Rejected       ProviderErrorKind = "rejected"
	OutcomeUnknown ProviderErrorKind = "outcome_unknown"
)

type ProviderError struct {
	Kind          ProviderErrorKind
	HTTPStatus    int
	Code          string
	RetryableRead bool
	Cause         error
}

func (e *ProviderError) Error() string { return "payment provider request failed" }
func (e *ProviderError) Unwrap() error { return e.Cause }

var (
	ErrInvalidQuote            = errors.New("invalid purchase quote")
	ErrInvalidEvidence         = errors.New("invalid payment evidence")
	ErrProviderDisabled        = errors.New("payment provider disabled")
	ErrInvalidProviderConfig   = errors.New("invalid payment provider configuration")
	ErrInvalidProviderRequest  = errors.New("invalid payment provider request")
	ErrInvalidProviderResponse = errors.New("invalid payment provider response")
	ErrInvalidSignature        = errors.New("invalid payment signature")
	ErrUnsupportedWebhook      = errors.New("unsupported payment webhook")
)
