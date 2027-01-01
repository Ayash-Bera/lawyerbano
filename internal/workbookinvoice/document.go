package workbookinvoice

import (
	"errors"
	"reflect"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/google/uuid"
)

var ErrValidation = finance.ErrValidation
var ErrProfileUnavailable = errors.New("invoice seller, tax treatment and numbering approval references are required")

const testNote = "TEST / NONPRODUCTION: synthetic billing profile, allocations and tax treatment; not a production tax invoice."

type PaidSnapshot struct {
	OrderID       string                  `json:"order_id"`
	AccountID     string                  `json:"account_id"`
	PaymentID     string                  `json:"payment_id"`
	CapturedAt    time.Time               `json:"captured_at"`
	Nonproduction bool                    `json:"nonproduction"`
	Content       finance.DocumentContent `json:"content"`
	TotalPaise    int64                   `json:"total_paise"`
	Currency      string                  `json:"currency"`
}

type Profile struct {
	ApprovalRef          string                `json:"approval_ref"`
	TaxTreatmentRef      string                `json:"tax_treatment_ref"`
	NumberingApprovalRef string                `json:"numbering_approval_ref"`
	Seller               finance.DocumentParty `json:"seller"`
	Nonproduction        bool                  `json:"nonproduction"`
}

type Identity struct {
	DocumentID      string    `json:"document_id"`
	Number          string    `json:"number"`
	FinancialPeriod string    `json:"financial_period"`
	IssuedAt        time.Time `json:"issued_at"`
}

// The repository supplies capture provenance and approval references from trusted persisted configuration.
func Build(paid PaidSnapshot, profile Profile, id Identity) (finance.DocumentSnapshot, error) {
	for _, ref := range []string{profile.ApprovalRef, profile.TaxTreatmentRef, profile.NumberingApprovalRef} {
		if !validText(ref, 200) || !profile.Nonproduction && strings.HasPrefix(strings.ToUpper(ref), "TEST") {
			return finance.DocumentSnapshot{}, ErrProfileUnavailable
		}
	}
	if !validID(paid.OrderID) || !validID(paid.AccountID) || !validText(paid.PaymentID, 200) ||
		paid.CapturedAt.IsZero() || paid.CapturedAt.Year() < 1 || paid.CapturedAt.Year() > 9999 ||
		id.IssuedAt.IsZero() || id.IssuedAt.Before(paid.CapturedAt) || !validText(id.Number, 80) || !validText(id.FinancialPeriod, 40) ||
		paid.Nonproduction != profile.Nonproduction || paid.Currency != "INR" || paid.Content.Currency != paid.Currency ||
		paid.TotalPaise <= 0 || paid.TotalPaise != paid.Content.TotalPaise ||
		!reflect.DeepEqual(paid.Content.Seller, profile.Seller) || !completeParty(paid.Content.Seller) ||
		!completeParty(paid.Content.Buyer) || finance.ValidateDocumentContent(paid.Content) != nil {
		return finance.DocumentSnapshot{}, ErrValidation
	}
	out := documentIdentity(id, "invoice")
	out.DocumentContent = cloneContent(paid.Content)
	if paid.Nonproduction {
		out.Notes = append([]string{testNote}, out.Notes...)
	}
	if err := finance.ValidateDocumentSnapshot(out); err != nil {
		return finance.DocumentSnapshot{}, err
	}
	return out, nil
}

// Refund confirmation and permission to issue a full correction belong to the repository.
func BuildCreditNote(original finance.DocumentSnapshot, id Identity, reason string) (finance.DocumentSnapshot, error) {
	if finance.ValidateDocumentSnapshot(original) != nil || original.Kind != "invoice" ||
		!validText(reason, 900) || !validText(id.Number, 80) || !validText(id.FinancialPeriod, 40) ||
		id.IssuedAt.IsZero() || id.DocumentID == original.DocumentID || id.Number == original.Number {
		return finance.DocumentSnapshot{}, ErrValidation
	}
	issued, err := time.Parse(time.RFC3339Nano, original.IssuedAt)
	if err != nil || id.IssuedAt.Before(issued) {
		return finance.DocumentSnapshot{}, ErrValidation
	}
	out := documentIdentity(id, "credit_note")
	out.DocumentContent = cloneContent(original.DocumentContent)
	out.OriginalDocument = &finance.DocumentOriginal{DocumentID: original.DocumentID, Number: original.Number, IssuedAt: original.IssuedAt}
	out.Notes = append(out.Notes, "Correction reason: "+reason)
	if err := finance.ValidateDocumentSnapshot(out); err != nil {
		return finance.DocumentSnapshot{}, err
	}
	return out, nil
}

func documentIdentity(id Identity, kind string) finance.DocumentSnapshot {
	return finance.DocumentSnapshot{
		SchemaVersion: 1, DocumentID: id.DocumentID, Kind: kind, Number: id.Number,
		FinancialPeriod: id.FinancialPeriod, IssuedAt: id.IssuedAt.UTC().Format(time.RFC3339Nano),
		TemplateID: "lawyerbano-finance-v1", TemplateVersion: 1, Locale: "en-IN",
	}
}

func cloneContent(in finance.DocumentContent) finance.DocumentContent {
	out := in
	out.Seller.AddressLines = append([]string{}, in.Seller.AddressLines...)
	out.Buyer.AddressLines = append([]string{}, in.Buyer.AddressLines...)
	out.Notes = append([]string{}, in.Notes...)
	out.TaxLines = append([]finance.DocumentTaxLine{}, in.TaxLines...)
	out.Lines = append([]finance.DocumentLine{}, in.Lines...)
	for i := range out.Lines {
		out.Lines[i].TaxLines = append([]finance.DocumentTaxLine{}, in.Lines[i].TaxLines...)
	}
	return out
}

func completeParty(p finance.DocumentParty) bool {
	if !validText(p.Name, 200) || len(p.AddressLines) == 0 {
		return false
	}
	for _, address := range p.AddressLines {
		if !validText(address, 300) {
			return false
		}
	}
	return true
}

func validID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}

func validText(s string, max int) bool {
	if !utf8.ValidString(s) || strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > max {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
