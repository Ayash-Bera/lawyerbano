package payments

import (
	"context"
	"time"
)

// Bounds are immutable whole seconds; provider boundary semantics require hosted proof.
type ReportWindow struct {
	From, To time.Time
	Page     PageQuery
}

type SettlementReconQuery struct {
	Year, Month, Day int
	Page             PageQuery
}

type ProviderDispute struct {
	ID, PaymentID, MerchantContext, Status, Phase, ReasonCode string
	ReasonDescription                                         *string
	Total                                                     Money
	AmountDeductedPaise                                       *int64
	RespondBy                                                 *time.Time
	CreatedAt                                                 time.Time
	Evidence                                                  *DisputeEvidence
}

type DisputeEvidence struct {
	AmountPaise *int64
	Summary     *string
	Documents   []DisputeDocumentGroup
	SubmittedAt *time.Time
}

type DisputeDocumentGroup struct {
	Kind        string
	DocumentIDs []string
}

// Settlement headers supply neither currency nor a confirmed bank-credit timestamp.
type ProviderSettlement struct {
	ID, MerchantContext, Status         string
	AmountPaise, FeesPaise, FeeTaxPaise int64
	UTR                                 *string
	CreatedAt                           time.Time
}

type ProviderSettlementRecon struct {
	MerchantContext, EntityID, Type, Currency                   string
	AmountPaise, DebitPaise, CreditPaise, FeePaise, FeeTaxPaise int64
	OnHold, Settled                                             bool
	CreatedAt                                                   time.Time
	SettledAt                                                   *time.Time
	SettlementID, PaymentID, OrderID, DisputeID, SettlementUTR  *string
	SourceSHA256                                                [32]byte
}

// Complete identifies a terminal page, not snapshot consistency or complete traversal.
type DisputePage struct {
	Items             []ProviderDispute
	HasMore, Complete bool
	NextSkip          int
}

type SettlementPage struct {
	Items             []ProviderSettlement
	HasMore, Complete bool
	NextSkip          int
}

type SettlementReconPage struct {
	Items             []ProviderSettlementRecon
	HasMore, Complete bool
	NextSkip          int
}

type ReportingProvider interface {
	ListDisputes(context.Context, ReportWindow) (DisputePage, error)
	FetchDispute(context.Context, string) (ProviderDispute, error)
	ListSettlements(context.Context, ReportWindow) (SettlementPage, error)
	FetchSettlement(context.Context, string) (ProviderSettlement, error)
	ListSettlementRecon(context.Context, SettlementReconQuery) (SettlementReconPage, error)
}
