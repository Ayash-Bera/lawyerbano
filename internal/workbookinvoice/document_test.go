package workbookinvoice

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/finance"
)

func fixture() (PaidSnapshot, Profile, Identity) {
	content := finance.DocumentContent{
		Seller: finance.DocumentParty{Name: "TEST Seller", AddressLines: []string{"TEST seller address", "billing@seller.invalid"}},
		Buyer:  finance.DocumentParty{Name: "TEST Customer", AddressLines: []string{"TEST customer address", "customer@buyer.invalid"}},
		Lines: []finance.DocumentLine{
			{Description: "TEST assessment certificate allocation", QuantityDisplay: "1", UnitPricePaise: 29900, NetPaise: 29900, TaxLines: []finance.DocumentTaxLine{}, TotalPaise: 29900},
			{Description: "TEST workbook allocation", QuantityDisplay: "1", UnitPricePaise: 10000, NetPaise: 10000, TaxLines: []finance.DocumentTaxLine{}, TotalPaise: 10000},
		},
		SubtotalPaise: 39900, TaxLines: []finance.DocumentTaxLine{}, TotalPaise: 39900, Currency: "INR",
		Notes: []string{"TEST explicit unregistered profile. Production registration and tax treatment are unconfirmed."},
	}
	paid := PaidSnapshot{
		OrderID: "03d283d0-c306-4d30-8263-0836a81e7bdf", AccountID: "a1a55b9f-5aa0-4a04-8337-5c9cc648dbd6", PaymentID: "TEST-payment-1",
		CapturedAt: time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC), Nonproduction: true, Content: content, TotalPaise: 39900, Currency: "INR",
	}
	profile := Profile{ApprovalRef: "TEST-profile-1", TaxTreatmentRef: "TEST-explicit-unregistered-1", NumberingApprovalRef: "TEST-numbering-1", Seller: cloneContent(content).Seller, Nonproduction: true}
	id := Identity{DocumentID: "b7220acc-e5ad-4fee-bf8f-8d100de009ae", Number: "TEST-2027-0001", FinancialPeriod: "TEST-2026-2027", IssuedAt: paid.CapturedAt.Add(time.Minute)}
	return paid, profile, id
}

func TestBuildPreservesCapturedSnapshotAndIsolatesMemory(t *testing.T) {
	paid, profile, id := fixture()
	before, _ := json.Marshal(paid)
	got, err := Build(paid, profile, id)
	if err != nil || finance.ValidateDocumentSnapshot(got) != nil {
		t.Fatalf("existing finance contract refused snapshot: %v", err)
	}
	retry, err := Build(paid, profile, id)
	raw, _ := json.Marshal(got)
	repeated, _ := json.Marshal(retry)
	if err != nil || !bytes.Equal(raw, repeated) || got.DocumentID != id.DocumentID || got.Number != id.Number || got.TotalPaise != paid.TotalPaise {
		t.Fatalf("retry changed document identity or approved content: %v", err)
	}
	if got.Notes[0] != testNote || !reflect.DeepEqual(got.Lines, paid.Content.Lines) || !reflect.DeepEqual(got.Seller, profile.Seller) {
		t.Fatal("supplied allocations/profile changed or fixture marker absent")
	}
	got.Seller.AddressLines[0] = "mutated output"
	got.Buyer.AddressLines[0] = "mutated output"
	got.Lines[0].Description = "mutated output"
	got.Notes[1] = "mutated output"
	after, _ := json.Marshal(paid)
	if !bytes.Equal(before, after) {
		t.Fatal("builder output aliases the paid snapshot")
	}
	paid.Content.Buyer.Name = "changed current customer"
	if retry.Buyer.Name == paid.Content.Buyer.Name {
		t.Fatal("existing invoice follows later customer changes")
	}
}

func TestBuildRequiresApprovedProfileAndCapturedBinding(t *testing.T) {
	cases := []struct {
		name string
		edit func(*PaidSnapshot, *Profile, *Identity)
		want error
	}{
		{"missing seller approval", func(_ *PaidSnapshot, p *Profile, _ *Identity) { p.ApprovalRef = "" }, ErrProfileUnavailable},
		{"missing tax treatment", func(_ *PaidSnapshot, p *Profile, _ *Identity) { p.TaxTreatmentRef = "" }, ErrProfileUnavailable},
		{"missing numbering approval", func(_ *PaidSnapshot, p *Profile, _ *Identity) { p.NumberingApprovalRef = "" }, ErrProfileUnavailable},
		{"test approvals in production", func(s *PaidSnapshot, p *Profile, _ *Identity) { s.Nonproduction, p.Nonproduction = false, false }, ErrProfileUnavailable},
		{"mixed production mode", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.Nonproduction = false }, ErrValidation},
		{"unbound seller", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.Content.Seller.Name = "Different seller" }, ErrValidation},
		{"missing customer billing address", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.Content.Buyer.AddressLines = []string{} }, ErrValidation},
		{"missing capture", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.PaymentID = "" }, ErrValidation},
		{"missing capture time", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.CapturedAt = time.Time{} }, ErrValidation},
		{"issue before capture", func(s *PaidSnapshot, _ *Profile, i *Identity) { i.IssuedAt = s.CapturedAt.Add(-time.Second) }, ErrValidation},
		{"missing owner", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.AccountID = "" }, ErrValidation},
		{"invalid order", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.OrderID = "not-an-order" }, ErrValidation},
		{"zero captured total", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.TotalPaise = 0 }, ErrValidation},
		{"changed captured total", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.TotalPaise++ }, ErrValidation},
		{"changed captured currency", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.Currency = "USD" }, ErrValidation},
		{"missing explicit taxes", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.Content.TaxLines = nil }, ErrValidation},
		{"changed approved allocation", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.Content.Lines[0].NetPaise++ }, ErrValidation},
		{"noncanonical document identity", func(_ *PaidSnapshot, _ *Profile, i *Identity) { i.DocumentID = strings.ToUpper(i.DocumentID) }, ErrValidation},
		{"blank document number", func(_ *PaidSnapshot, _ *Profile, i *Identity) { i.Number = " " }, ErrValidation},
		{"control in financial period", func(_ *PaidSnapshot, _ *Profile, i *Identity) { i.FinancialPeriod = "TEST\n2027" }, ErrValidation},
		{"unissued", func(_ *PaidSnapshot, _ *Profile, i *Identity) { i.IssuedAt = time.Time{} }, ErrValidation},
		{"no room for required fixture mark", func(s *PaidSnapshot, _ *Profile, _ *Identity) { s.Content.Notes = make([]string, 10) }, ErrValidation},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, p, i := fixture()
			tc.edit(&s, &p, &i)
			got, err := Build(s, p, i)
			if !errors.Is(err, tc.want) || got.DocumentID != "" || got.Lines != nil {
				t.Fatalf("invalid snapshot emitted a partial document: %v", err)
			}
		})
	}
}

func TestExplicitTaxAmountsAndIdentifierAreNeverInferred(t *testing.T) {
	s, p, i := fixture()
	p.Seller.TaxIdentifier, s.Content.Seller.TaxIdentifier = "TEST-UNVERIFIED-O0", "TEST-UNVERIFIED-O0"
	tax := finance.DocumentTaxLine{Label: "TEST synthetic levy", RateDisplay: "TEST supplied allocation", AmountPaise: 1000}
	s.Content.Lines[0].UnitPricePaise, s.Content.Lines[0].NetPaise = 28900, 28900
	s.Content.Lines[0].TaxLines = []finance.DocumentTaxLine{tax}
	s.Content.SubtotalPaise, s.Content.TaxLines = 38900, []finance.DocumentTaxLine{tax}
	got, err := Build(s, p, i)
	if err != nil || got.Seller.TaxIdentifier != "TEST-UNVERIFIED-O0" || !reflect.DeepEqual(got.TaxLines, []finance.DocumentTaxLine{tax}) {
		t.Fatalf("supplied tax/identifier changed: %v", err)
	}
	got.TaxLines[0].AmountPaise++
	got.Lines[0].TaxLines[0].Label = "mutated output"
	if s.Content.TaxLines[0] != tax || s.Content.Lines[0].TaxLines[0] != tax {
		t.Fatal("tax arrays alias immutable input")
	}
}

func TestFullCreditNotePreservesOriginalInvoice(t *testing.T) {
	s, p, i := fixture()
	original, err := Build(s, p, i)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(original)
	i.DocumentID, i.Number, i.IssuedAt = "c35c8c7a-d602-477c-a2f4-15551a068c28", "TEST-CREDIT-0001", i.IssuedAt.Add(24*time.Hour)
	credit, err := BuildCreditNote(original, i, "TEST confirmed full-refund fixture")
	if err != nil || finance.ValidateDocumentSnapshot(credit) != nil || credit.OriginalDocument.DocumentID != original.DocumentID ||
		credit.OriginalDocument.Number != original.Number || credit.OriginalDocument.IssuedAt != original.IssuedAt || credit.TotalPaise != original.TotalPaise {
		t.Fatalf("separate correction lost original identity/amount: %v", err)
	}
	credit.Buyer.AddressLines[0] = "mutated correction"
	credit.Notes[0] = "mutated correction"
	credit.Lines[0].Description = "mutated correction"
	after, _ := json.Marshal(original)
	if !bytes.Equal(before, after) {
		t.Fatal("credit note rewrote original invoice")
	}
	for _, edit := range []func(*finance.DocumentSnapshot, *Identity, *string){
		func(_ *finance.DocumentSnapshot, id *Identity, _ *string) { id.DocumentID = original.DocumentID },
		func(_ *finance.DocumentSnapshot, id *Identity, _ *string) { id.Number = original.Number },
		func(_ *finance.DocumentSnapshot, id *Identity, _ *string) { id.IssuedAt = s.CapturedAt },
		func(_ *finance.DocumentSnapshot, _ *Identity, r *string) { *r = "" },
		func(o *finance.DocumentSnapshot, _ *Identity, _ *string) { o.Kind = "credit_note" },
	} {
		o, id, reason := original, i, "TEST reason"
		edit(&o, &id, &reason)
		if _, err := BuildCreditNote(o, id, reason); !errors.Is(err, ErrValidation) {
			t.Fatal("invalid correction accepted")
		}
	}
}

func TestConcurrentBuildIsDeterministic(t *testing.T) {
	s, p, i := fixture()
	want, _ := Build(s, p, i)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			got, err := Build(s, p, i)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("concurrent build changed: %v", err)
			}
		})
	}
	wg.Wait()
}
