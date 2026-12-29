package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

type assessmentProvider struct {
	checkout.Provider
	order     payments.ProviderOrder
	payment   payments.ProviderPayment
	calls     int
	unsent    bool
	badRefund bool
}

func (p *assessmentProvider) CreateOrder(_ context.Context, in payments.CreateOrderRequest) (payments.ProviderOrder, error) {
	p.calls++
	if p.unsent {
		p.unsent = false
		return payments.ProviderOrder{}, &payments.ProviderError{Kind: payments.Unsent}
	}
	p.order = payments.ProviderOrder{ID: "order_fixture_service", Receipt: in.Receipt, MerchantContext: "acc_test:test", Total: in.Total}
	return payments.ProviderOrder{}, &payments.ProviderError{Kind: payments.OutcomeUnknown}
}
func (p *assessmentProvider) FindOrdersByReceipt(context.Context, payments.ReceiptQuery) (payments.OrderPage, error) {
	return payments.OrderPage{Items: []payments.ProviderOrder{p.order}, Complete: true}, nil
}
func (p *assessmentProvider) VerifyCheckout(_, _, signature string) error {
	if signature != "fixture-valid" {
		return payments.ErrInvalidSignature
	}
	return nil
}
func (p *assessmentProvider) FetchOrder(context.Context, string) (payments.ProviderOrder, error) {
	return p.order, nil
}
func (p *assessmentProvider) FetchPayment(context.Context, string) (payments.ProviderPayment, error) {
	return p.payment, nil
}
func (p *assessmentProvider) ListPaymentRefunds(context.Context, string, payments.PageQuery) (payments.RefundPage, error) {
	if p.badRefund {
		return payments.RefundPage{Items: []payments.ProviderRefund{{ID: "invalid-refund", PaymentID: "different-payment", Status: "processed", Total: payments.Money{AmountPaise: 100, Currency: "INR"}}}, Complete: true}, nil
	}
	return payments.RefundPage{Items: []payments.ProviderRefund{}, Complete: true}, nil
}
func (p *assessmentProvider) ListOrderPayments(context.Context, string, payments.PageQuery) (payments.PaymentPage, error) {
	return payments.PaymentPage{Items: []payments.ProviderPayment{p.payment}, Complete: true}, nil
}

func TestAssessmentProviderRecoveryAndVerification(t *testing.T) {
	f := newAssessmentFixture(t)
	a := f.pass(t, f.offers[0].ID)
	provider := &assessmentProvider{}
	service := assessments.NewService(f.api, provider)
	id := uuid.NewString()
	in := assessments.CreateOrder{ChoiceID: f.choice.ID, AttemptID: a.ID, AcceptTerms: true}
	o, e := service.Create(f.ctx, f.session, id, in)
	if e != nil || o.Checkout == nil || provider.calls != 1 {
		t.Fatal("recover created order after transport ambiguity", o, e)
	}
	if _, e = service.Create(f.ctx, f.session, id, in); e != nil || provider.calls != 1 {
		t.Fatal("duplicate provider create", e, provider.calls)
	}
	provider.payment = payments.ProviderPayment{ID: "payment_fixture_service", OrderID: provider.order.ID, MerchantContext: provider.order.MerchantContext, Total: provider.order.Total, Captured: true, Status: "captured"}
	verify := checkout.Verification{OrderID: provider.order.ID, PaymentID: provider.payment.ID, Signature: "tampered"}
	if _, e = service.Verify(f.ctx, f.session, id, verify); !errors.Is(e, assessments.ErrValidation) {
		t.Fatal("tampered signature", e)
	}
	verify.Signature = "fixture-valid"
	provider.payment.Total.AmountPaise++
	if _, e = service.Verify(f.ctx, f.session, id, verify); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("tampered amount", e)
	}
	provider.payment.Total.AmountPaise--
	o, e = service.Verify(f.ctx, f.session, id, verify)
	if e != nil || o.Status != "paid" {
		t.Fatal("provider confirmed capture", o, e)
	}
	if e = service.Reconcile(f.ctx, id); e != nil {
		t.Fatal("duplicate reconciliation", e)
	}
	provider.badRefund = true
	if e = service.Reconcile(f.ctx, id); !errors.Is(e, checkout.ErrPaymentUnavailable) {
		t.Fatal("malformed refund read", e)
	}
	held, e := f.api.Order(f.ctx, f.session, id)
	if e != nil || held.Status != "held" {
		t.Fatal("malformed refund evidence retained eligibility", held, e)
	}
}

func TestAssessmentRefundReadRecoveryPreservesCapture(t *testing.T) {
	f := newAssessmentFixture(t)
	o, v := f.paid(t)
	v.RefundsComplete = false
	if e := f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal(e)
	}
	held, e := f.api.Order(f.ctx, f.session, o.ID)
	if e != nil || held.Status != "held" {
		t.Fatal("incomplete refunds allowed", held, e)
	}
	v.RefundsComplete = true
	v.CaptureTiming.CapturedBy = o.ExpiresAt.Add(time.Hour)
	if e = f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal(e)
	}
	recovered, e := f.api.Order(f.ctx, f.session, o.ID)
	if e != nil || recovered.Status != "paid" {
		t.Fatal("lost original on-time capture", recovered, e)
	}
	v.Payment.ID = "second_capture"
	if e = f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal(e)
	}
	v.Payment.ID = "pay_" + o.ID
	if e = f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal(e)
	}
	ambiguous, e := f.api.Order(f.ctx, f.session, o.ID)
	if e != nil || ambiguous.Status != "held" {
		t.Fatal("duplicate captured payment cleared", ambiguous, e)
	}
}

func TestAssessmentUnsentRetryAndWithdrawnDispatch(t *testing.T) {
	t.Run("profile", func(t *testing.T) {
		f := newAssessmentFixture(t)
		a := f.pass(t, f.offers[0].ID)
		if _, e := f.owner.Exec(f.ctx, "UPDATE app.accounts SET phone='' WHERE id=$1", f.session.Account.ID); e != nil {
			t.Fatal(e)
		}
		_, e := f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: f.choice.ID, AttemptID: a.ID, AcceptTerms: true})
		if !errors.Is(e, identity.ErrForbidden) {
			t.Fatal("incomplete account profile reached checkout", e)
		}
	})
	t.Run("unsent", func(t *testing.T) {
		f := newAssessmentFixture(t)
		a := f.pass(t, f.offers[0].ID)
		provider := &assessmentProvider{unsent: true}
		service := assessments.NewService(f.api, provider)
		id := uuid.NewString()
		in := assessments.CreateOrder{ChoiceID: f.choice.ID, AttemptID: a.ID, AcceptTerms: true}
		if _, e := service.Create(f.ctx, f.session, id, in); !errors.Is(e, checkout.ErrPaymentUnavailable) {
			t.Fatal("unsent", e)
		}
		work, e := f.api.Work(f.ctx, id)
		if e != nil || work.Dispatch != "prepared" {
			t.Fatal("unsent did not permit original retry", work, e)
		}
		if _, e = service.Create(f.ctx, f.session, id, in); e != nil || provider.calls != 2 {
			t.Fatal("original retry", e, provider.calls)
		}
	})
	t.Run("withdrawn", func(t *testing.T) {
		f2 := newAssessmentFixture(t)
		a := f2.pass(t, f2.offers[0].ID)
		id := uuid.NewString()
		in := assessments.CreateOrder{ChoiceID: f2.choice.ID, AttemptID: a.ID, AcceptTerms: true}
		var e error
		if _, e = f2.api.Prepare(f2.ctx, f2.session, id, in); e != nil {
			t.Fatal(e)
		}
		if e = f2.api.Publish(f2.ctx, f2.staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: f2.choice.ID, Published: false, ApprovalRef: "withdraw fixture"}); e != nil {
			t.Fatal(e)
		}
		if _, claimed, e := f2.api.Claim(f2.ctx, f2.session, id); e == nil || claimed {
			t.Fatal("withdrawn choice dispatched", e)
		}
	})
}
