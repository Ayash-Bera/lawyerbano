package db_test

import (
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func TestAssessmentWithdrawnPurchasedMetadata(t *testing.T) {
	for _, end := range []string{"refund", "revoke"} {
		t.Run(end, func(t *testing.T) {
			f := newAssessmentFixture(t)
			offer := f.offers[0]
			if _, e := f.api.PurchasedOffer(f.ctx, f.session, offer.ID); !errors.Is(e, assessments.ErrAccess) {
				t.Fatal("unpaid metadata", e)
			}
			o, e := f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true})
			if e != nil {
				t.Fatal(e)
			}
			if _, e = f.api.PurchasedOffer(f.ctx, f.session, offer.ID); !errors.Is(e, assessments.ErrAccess) {
				t.Fatal("pending metadata", e)
			}
			o, v := f.capture(t, o)
			if e = f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: offer.ID, Published: false, ApprovalRef: "withdraw disposable fixture"}); e != nil {
				t.Fatal(e)
			}
			if _, e = f.api.Offer(f.ctx, offer.ID); !errors.Is(e, assessments.ErrNotFound) {
				t.Fatal("public withdrawn metadata", e)
			}
			other := f.actor(t, "student")
			if _, e = f.api.PurchasedOffer(f.ctx, other, offer.ID); !errors.Is(e, assessments.ErrAccess) {
				t.Fatal("foreign metadata", e)
			}
			if _, e = f.api.Prepare(f.ctx, other, uuid.NewString(), assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true}); !errors.Is(e, assessments.ErrNotFound) {
				t.Fatal("withdrawn new purchase", e)
			}
			got, e := f.api.PurchasedOffer(f.ctx, f.session, offer.ID)
			if e != nil || got != offer {
				t.Fatal("purchased immutable metadata", got, e)
			}
			a, e := f.api.Start(f.ctx, f.session, uuid.NewString(), assessments.Start{OfferID: got.ID, Name: "Paid owner"})
			if e != nil || a.OfferID != offer.ID || len(a.Questions) != offer.QuestionCount {
				t.Fatal("withdrawn purchased start", a, e)
			}
			if end == "refund" {
				v.Payment.AmountRefundedPaise, v.ProcessedRefundPaise = 100, 100
				v.Refunds = []payments.ProviderRefund{{ID: "metadata_refund", PaymentID: v.Payment.ID, Status: "processed", Total: payments.Money{AmountPaise: 100, Currency: "INR"}}}
				e = f.api.Observe(f.ctx, o.ID, v)
			} else {
				e = f.api.Revoke(f.ctx, f.staff, o.ID, uuid.NewString(), assessments.Revocation{Reason: "Disposable access revocation"})
			}
			if e != nil {
				t.Fatal(e)
			}
			if _, e = f.api.PurchasedOffer(f.ctx, f.session, offer.ID); !errors.Is(e, assessments.ErrAccess) {
				t.Fatal("inactive metadata", e)
			}
		})
	}
}

func TestAssessmentLegacyUsageAndExhaustedCheckout(t *testing.T) {
	f := newAssessmentFixture(t)
	_, o, e := db.SeedLegacyAssessmentForTest(f.ctx, f.api, f.session, f.offers[0].ID, f.choice.ID)
	if e != nil {
		t.Fatal(e)
	}
	_, captured := f.capture(t, o)
	for i := 0; i < 2; i++ {
		a, session := f.start(t, f.offers[0].ID)
		if _, e = f.api.Submit(f.ctx, session, a.ID, assessments.Submit{Revision: a.Revision}); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = f.api.Start(f.ctx, f.session, uuid.NewString(), assessments.Start{OfferID: f.offers[0].ID, Name: "Fourth including legacy"}); !errors.Is(e, assessments.ErrLimit) {
		t.Fatal("legacy allowance reset", e)
	}
	items, e := f.api.Entitlements(f.ctx, f.session)
	if e != nil || !items[0].Passed {
		t.Fatal("legacy paid pass lost", items, e)
	}
	cert, e := f.api.Issue(f.ctx, f.session, f.offers[0].ID, uuid.NewString())
	if e != nil || cert.Status != "valid" {
		t.Fatal("exhausted legacy paid learner lost certificate", cert, e)
	}
	newer := f.offers[0]
	newer.ID, newer.Version = uuid.NewString(), 2
	if e = f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Offer: &newer}); e != nil {
		t.Fatal(e)
	}
	if e = f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: newer.ID, Published: true, ApprovalRef: "disposable version"}); e != nil {
		t.Fatal(e)
	}
	choice := assessments.Choice{ID: uuid.NewString(), Version: 1, Title: "NONPRODUCTION later version", Kind: "single", Currency: "INR", TotalPaise: 300, Items: []assessments.Item{{OfferID: newer.ID, Title: newer.Title, AmountPaise: 300}}, Terms: "Disposable fixture", Nonproduction: true}
	if e = f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Choice: &choice}); e != nil {
		t.Fatal(e)
	}
	if e = f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: choice.ID, Published: true, ApprovalRef: "disposable version"}); e != nil {
		t.Fatal(e)
	}
	provider := &assessmentProvider{}
	if _, e = assessments.NewService(f.api, provider).Create(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: choice.ID, AcceptTerms: true}); !errors.Is(e, assessments.ErrLimit) || provider.calls != 0 {
		t.Fatal("exhausted subject charged", e, provider.calls)
	}
	orders, e := f.api.Orders(f.ctx, f.session)
	if e != nil || len(orders) != 1 {
		t.Fatal("exhausted subject created order", orders, e)
	}
	if reused, e := f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true}); e != nil || reused.ID != o.ID {
		t.Fatal("original paid order recovery", reused, e)
	}
	f.start(t, f.offers[1].ID)
	if e = f.api.Revoke(f.ctx, f.staff, o.ID, uuid.NewString(), assessments.Revocation{Reason: "Disposable revocation preserves consumed usage"}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: choice.ID, AcceptTerms: true}); !errors.Is(e, assessments.ErrLimit) {
		t.Fatal("revocation reset funded usage", e)
	}
	captured.Payment.AmountRefundedPaise, captured.ProcessedRefundPaise = 100, 100
	captured.Refunds = []payments.ProviderRefund{{ID: "legacy_usage_refund", PaymentID: captured.Payment.ID, Status: "processed", Total: payments.Money{AmountPaise: 100, Currency: "INR"}}}
	if e = f.api.Observe(f.ctx, o.ID, captured); e != nil {
		t.Fatal(e)
	}
	if _, e = f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: choice.ID, AcceptTerms: true}); !errors.Is(e, assessments.ErrLimit) {
		t.Fatal("refund reset funded usage", e)
	}
}

func TestAssessmentUnfundedLegacyAllowance(t *testing.T) {
	for _, pending := range []bool{false, true} {
		name := "unpaid bound"
		if pending {
			name = "pending legacy order"
		}
		t.Run(name, func(t *testing.T) {
			f := newAssessmentFixture(t)
			for i := 0; i < 3; i++ {
				if i == 0 && pending {
					if _, _, e := db.SeedLegacyAssessmentForTest(f.ctx, f.api, f.session, f.offers[0].ID, f.choice.ID); e != nil {
						t.Fatal(e)
					}
				} else if _, e := db.SeedLegacyBoundAssessmentForTest(f.ctx, f.api, f.session, f.offers[0].ID); e != nil {
					t.Fatal(e)
				}
			}
			offer := f.offers[0]
			if pending {
				offer.ID, offer.Version = uuid.NewString(), 2
				if e := f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Offer: &offer}); e != nil {
					t.Fatal(e)
				}
				if e := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: offer.ID, Published: true, ApprovalRef: "disposable later version"}); e != nil {
					t.Fatal(e)
				}
			}
			choice := assessments.Choice{ID: uuid.NewString(), Version: 1, Title: "NONPRODUCTION unpaid history", Kind: "single", Currency: "INR", TotalPaise: 300, Items: []assessments.Item{{OfferID: offer.ID, Title: offer.Title, AmountPaise: 300}}, Terms: "Disposable fixture", Nonproduction: true}
			if e := f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Choice: &choice}); e != nil {
				t.Fatal(e)
			}
			if e := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: choice.ID, Published: true, ApprovalRef: "disposable later version"}); e != nil {
				t.Fatal(e)
			}
			o, e := f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: choice.ID, AcceptTerms: true})
			if e != nil {
				t.Fatal("unfunded legacy blocked purchase", e)
			}
			f.capture(t, o)
			for i := 0; i < 3; i++ {
				a, session := f.start(t, offer.ID)
				if _, e := f.api.Submit(f.ctx, session, a.ID, assessments.Submit{Revision: a.Revision}); e != nil {
					t.Fatal(e)
				}
			}
			if _, e = f.api.Start(f.ctx, f.session, uuid.NewString(), assessments.Start{OfferID: offer.ID, Name: "Fourth paid attempt"}); !errors.Is(e, assessments.ErrLimit) {
				t.Fatal("paid allowance not bounded", e)
			}
		})
	}
}

func TestAssessmentNewOrderRequiresPaidAttemptPass(t *testing.T) {
	f := newAssessmentFixture(t)
	f.paid(t)
	if _, e := db.SeedLegacyBoundAssessmentForTest(f.ctx, f.api, f.session, f.offers[0].ID); e != nil {
		t.Fatal(e)
	}
	items, e := f.api.Entitlements(f.ctx, f.session)
	if e != nil || items[0].Passed || items[0].AttemptID != nil {
		t.Fatal("new order used legacy pass", items, e)
	}
	if _, e = f.api.Issue(f.ctx, f.session, f.offers[0].ID, uuid.NewString()); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("new certificate used legacy pass", e)
	}
	f.pass(t, f.offers[0].ID)
	if c, e := f.api.Issue(f.ctx, f.session, f.offers[0].ID, uuid.NewString()); e != nil || c.Status != "valid" {
		t.Fatal("paid attempt not eligible", c, e)
	}
}
