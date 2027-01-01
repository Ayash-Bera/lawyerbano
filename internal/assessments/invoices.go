package assessments

import (
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/workbookinvoice"
)

type BillingApproval struct {
	Profile         workbookinvoice.Profile `json:"profile"`
	Content         finance.DocumentContent `json:"content"`
	InvoiceSeriesID string                  `json:"invoice_series_id"`
	CreditSeriesID  string                  `json:"credit_series_id"`
}
type InvoiceFile struct {
	Invoice  Invoice
	Artifact finance.Artifact
}
type InvoiceRepository interface {
	ApproveBilling(context.Context, identity.Session, string, string, BillingApproval) error
	Invoices(context.Context, identity.Session, string) ([]Invoice, error)
	InvoiceFile(context.Context, identity.Session, string) (InvoiceFile, error)
	RequestInvoiceDelivery(context.Context, identity.Session, string, string) (Invoice, error)
}
