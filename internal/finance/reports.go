package finance

import (
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type ReconciliationRequest struct {
	Date string `json:"date"`
}

type ReportException struct {
	Code       string  `json:"code"`
	OrderID    *string `json:"order_id"`
	ProviderID *string `json:"provider_id"`
}

type Reconciliation struct {
	ID              *string           `json:"id"`
	Revision        uint64            `json:"revision"`
	Date            string            `json:"date"`
	Timezone        string            `json:"timezone"`
	Status          string            `json:"status"`
	ObservedAt      *time.Time        `json:"observed_at"`
	Exceptions      []ReportException `json:"exceptions"`
	LastOperationID *string           `json:"last_operation_id"`
	OperationStatus string            `json:"operation_status"`
	AllowedActions  ReportActions     `json:"allowed_actions"`
}

type ReportActions struct {
	Reconcile bool `json:"reconcile"`
}

type Settlement struct {
	ID                   string     `json:"id"`
	ProviderSettlementID string     `json:"provider_settlement_id"`
	Status               string     `json:"status"`
	Currency             *string    `json:"currency"`
	GrossPaise           *string    `json:"gross_paise"`
	FeesPaise            *string    `json:"fees_paise"`
	FeeTaxPaise          *string    `json:"fee_tax_paise"`
	NetPaise             *string    `json:"net_paise"`
	BankReference        *string    `json:"bank_reference"`
	SettledAt            *time.Time `json:"settled_at"`
	ObservedAt           time.Time  `json:"observed_at"`
	ReconciliationStatus string     `json:"reconciliation_status"`
}

type DisputeEvidence struct {
	PurchaseConsent bool     `json:"purchase_consent"`
	DeliverySummary string   `json:"delivery_summary"`
	DocumentIDs     []string `json:"document_ids"`
}

type DisputeActions struct {
	Review            bool `json:"review"`
	Suspend           bool `json:"suspend"`
	ReleaseSuspension bool `json:"release_suspension"`
	Reconcile         bool `json:"reconcile"`
}

type Dispute struct {
	ID                string          `json:"id"`
	OrderID           *string         `json:"order_id"`
	ProviderDisputeID string          `json:"provider_dispute_id"`
	ProviderPaymentID string          `json:"provider_payment_id"`
	ProviderStatus    string          `json:"provider_status"`
	ReasonCode        string          `json:"reason_code"`
	AmountPaise       string          `json:"amount_paise"`
	Currency          string          `json:"currency"`
	RespondBy         *time.Time      `json:"respond_by"`
	CreatedAt         time.Time       `json:"created_at"`
	ObservedAt        time.Time       `json:"observed_at"`
	Revision          uint64          `json:"revision"`
	ReviewStatus      string          `json:"review_status"`
	ReviewReason      *string         `json:"review_reason"`
	AccessSuspended   bool            `json:"access_suspended"`
	Evidence          DisputeEvidence `json:"evidence"`
	LastOperationID   *string         `json:"last_operation_id"`
	OperationStatus   string          `json:"operation_status"`
	AllowedActions    DisputeActions  `json:"allowed_actions"`
}

type SettlementPage struct {
	Settlements []Settlement `json:"settlements"`
	NextCursor  *string      `json:"next_cursor"`
}

type DisputePage struct {
	Disputes   []Dispute `json:"disputes"`
	NextCursor *string   `json:"next_cursor"`
}

type ReportWork struct {
	ID, Date, MerchantContext string
}

// Complete proves bounded local traversal only, not a consistent provider snapshot.
type ReportCollection struct {
	MerchantContext, Date string
	From, To, ObservedAt  time.Time
	Disputes              []payments.ProviderDispute
	Settlements           []payments.ProviderSettlement
	Rows                  []payments.ProviderSettlementRecon
	Complete              bool
	Exceptions            []ReportException
}
