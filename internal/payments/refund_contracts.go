package payments

import "context"

type RefundRequest struct {
	PaymentID, IdempotencyKey, Receipt string
	Total                              Money
}

type RefundDetails struct {
	Refund                   ProviderRefund
	Receipt, MerchantContext string
}

// Complete identifies a terminal page, not a complete traversal from Skip zero.
type RefundDetailPage struct {
	Items             []RefundDetails
	HasMore, Complete bool
	NextSkip          int
}

// CreateRefund dispatches once. Its caller persists the exact key and payload first.
type RefundProvider interface {
	CreateRefund(context.Context, RefundRequest) (RefundDetails, error)
	FetchRefund(context.Context, string, string) (RefundDetails, error)
	ListRefunds(context.Context, string, PageQuery) (RefundDetailPage, error)
}

type RefundExecutionState string

const (
	RefundApproved   RefundExecutionState = "approved"
	RefundSubmitting RefundExecutionState = "submitting"
	RefundPending    RefundExecutionState = "pending"
	RefundUnknown    RefundExecutionState = "unknown"
	RefundProcessed  RefundExecutionState = "processed"
	RefundFailed     RefundExecutionState = "failed"
	RefundCanceled   RefundExecutionState = "canceled"
)

// Failed and canceled require definitive caller-owned evidence, never lease expiry.
type RefundReservation struct {
	OperationID, PaymentID, ProviderRefundID string
	Total                                    Money
	State                                    RefundExecutionState
}

// Facts must be current under the caller's payment lock and recovery barrier.
type RefundBudgetInput struct {
	PaymentID       string
	Captured        Money
	Refunds         []ProviderRefund
	RefundsComplete bool
	Reservations    []RefundReservation
}

type RefundBudget struct {
	CapturedPaise, ProcessedPaise, ReservedPaise, AvailablePaise int64
}

// Access is approved treatment for this binding, not an already effective decision.
type RefundTreatment struct {
	OperationID, ProviderRefundID, PaymentID string
	Total                                    Money
	Access                                   RefundAccessDecision
}

type RefundAccessResult struct {
	State          AccessState
	ReviewRequired bool
}
