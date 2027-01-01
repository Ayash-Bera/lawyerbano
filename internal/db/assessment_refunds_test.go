package db_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func capturedAssessmentTime(t *testing.T, f assessmentFixture, o assessments.Order, v payments.VerifiedObservation, at time.Time) {
	t.Helper()
	at = at.UTC().Truncate(time.Microsecond)
	v.Payment.CapturedAt = &at
	if err := f.api.Observe(f.ctx, o.ID, v); err != nil {
		t.Fatal("capture evidence", err)
	}
}
func TestAssessmentRefundStartRaceAndResources(t *testing.T) {
	f := newCommercialFixture(t)
	order, v := f.paid(t)
	capturedAssessmentTime(t, f, order, v, time.Now().Add(-time.Second))
	grant, err := f.api.GrantResource(f.ctx, f.session, order.ID, f.choice.Commercial.Resources[0].ID, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	// A download alone does not consume assessment eligibility.
	if _, err = f.api.RedeemResource(f.ctx, f.session, grant.ID); err != nil {
		t.Fatal(err)
	}
	eligibility, err := f.api.Refund(f.ctx, f.session, order.ID)
	if err != nil || !eligibility.Eligible {
		t.Fatal(eligibility, err)
	}
	grant, err = f.api.GrantResource(f.ctx, f.session, order.ID, f.choice.Commercial.Resources[0].ID, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	outcomes := make(chan error, 2)
	startKey, refundKey := uuid.NewString(), uuid.NewString()
	start := assessments.Start{OfferID: f.offers[0].ID, Name: "NONPRODUCTION race"}
	request := assessments.RefundInput{Reason: "change_of_mind", Details: "Original local refund race"}
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, e := f.api.Start(f.ctx, f.session, startKey, start)
		outcomes <- e
	}()
	go func() {
		defer wg.Done()
		_, e := f.api.RequestRefund(f.ctx, f.session, order.ID, refundKey, request)
		outcomes <- e
	}()
	wg.Wait()
	close(outcomes)
	for e := range outcomes {
		if e != nil && !errors.Is(e, assessments.ErrAccess) && !errors.Is(e, checkout.ErrRecovery) && !errors.Is(e, checkout.ErrPending) {
			t.Fatal(e)
		}
	}
	_, startErr := f.api.Start(f.ctx, f.session, startKey, start)
	_, refundErr := f.api.RequestRefund(f.ctx, f.session, order.ID, refundKey, request)
	success, denied := 0, 0
	for _, e := range []error{startErr, refundErr} {
		if e == nil {
			success++
		} else if errors.Is(e, assessments.ErrAccess) {
			denied++
		} else {
			t.Fatal("same-key race recovery", e)
		}
	}
	if success != 1 || denied != 1 {
		t.Fatal("refund/start race", success, denied)
	}
	current, err := f.api.Refund(f.ctx, f.session, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.State == "approved" {
		if _, err = f.api.RedeemResource(f.ctx, f.session, grant.ID); !errors.Is(err, assessments.ErrAccess) {
			t.Fatal("refund approved before grant redemption", err)
		}
	} else if current.Reason != "assessment_started" {
		t.Fatal(current)
	}
}

func TestAssessmentRefundMissingTimeAndManualReview(t *testing.T) {
	f := newAssessmentFixture(t)
	order, _ := f.paid(t)
	before, err := f.api.Refund(f.ctx, f.session, order.ID)
	if err != nil || before.Eligible || before.Reason != "capture_time_unavailable" {
		t.Fatal(before, err)
	}
	key := uuid.NewString()
	input := assessments.RefundInput{Reason: "change_of_mind", Details: "Historical payment requires staff capture evidence review"}
	r, err := f.api.RequestRefund(f.ctx, f.session, order.ID, key, input)
	if err != nil || r.State != "review" {
		t.Fatal(r, err)
	}
	if _, err = f.api.RequestRefund(f.ctx, f.session, order.ID, key, input); err != nil {
		t.Fatal("same request", err)
	}
	if _, err = f.api.RequestRefund(f.ctx, f.session, order.ID, uuid.NewString(), input); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("duplicate intent", err)
	}
	active, err := f.api.Order(f.ctx, f.session, order.ID)
	if err != nil || active.Status != "paid" {
		t.Fatal("review falsely completed refund", active, err)
	}
	if _, err = f.api.DecideRefund(f.ctx, f.session, order.ID, uuid.NewString(), assessments.RefundDecision{Approve: true, Reason: "Unauthorized"}); err == nil {
		t.Fatal("student approval")
	}
	decided, err := f.api.DecideRefund(f.ctx, f.staff, order.ID, uuid.NewString(), assessments.RefundDecision{Approve: true, Reason: "Explicit synthetic staff exception with reviewed payment"})
	if err != nil || decided.State != "approved" {
		t.Fatal(decided, err)
	}
	if _, err = f.api.Start(f.ctx, f.session, uuid.NewString(), assessments.Start{OfferID: f.offers[0].ID, Name: "Cannot start"}); !errors.Is(err, assessments.ErrAccess) {
		t.Fatal("start after approval", err)
	}
}

type commercialRefundProvider struct {
	*cashfreeFixtureProvider
	detail   *payments.RefundDetails
	requests []payments.RefundRequest
	lose     bool
}

func (p *commercialRefundProvider) CreateRefund(_ context.Context, r payments.RefundRequest) (payments.RefundDetails, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, r)
	if p.detail == nil {
		b := fixtureCashfreeBinding
		p.detail = &payments.RefundDetails{Receipt: r.Receipt, MerchantContext: b.MerchantContext, Refund: payments.ProviderRefund{ID: "original-refund", PaymentID: r.PaymentID, Status: "pending", Total: r.Total, Binding: &b}}
	}
	if p.lose {
		p.lose = false
		return payments.RefundDetails{}, &payments.ProviderError{Kind: payments.OutcomeUnknown}
	}
	return *p.detail, nil
}
func (p *commercialRefundProvider) FetchRefund(context.Context, string, string) (payments.RefundDetails, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.detail == nil {
		return payments.RefundDetails{}, payments.ErrInvalidProviderResponse
	}
	return *p.detail, nil
}
func (p *commercialRefundProvider) ListRefunds(context.Context, string, payments.PageQuery) (payments.RefundDetailPage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := payments.RefundDetailPage{Items: []payments.RefundDetails{}, Complete: true}
	if p.detail != nil {
		out.Items = append(out.Items, *p.detail)
	}
	return out, nil
}

func TestAssessmentCashfreeRefundUnknownAndProcessed(t *testing.T) {
	f := cashfreeFixtureStore(newAssessmentFixture(t))
	p := &commercialRefundProvider{cashfreeFixtureProvider: newCashfreeFixtureProvider(), lose: true}
	registry, err := payments.NewGatewayRegistry(payments.GatewayEntry{Binding: fixtureCashfreeBinding, Provider: p})
	if err != nil {
		t.Fatal(err)
	}
	service := assessments.NewGatewayService(f.api, registry)
	order, err := service.Create(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true, CustomerPhone: "9876543210"})
	if err != nil {
		t.Fatal(err)
	}
	if err = p.setState(order.ID, "success"); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	at := time.Now().UTC().Add(-time.Second).Truncate(time.Microsecond)
	for _, record := range p.orders {
		record.payment.CapturedAt = &at
	}
	p.mu.Unlock()
	if err = service.Reconcile(f.ctx, order.ID); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	input := assessments.RefundInput{Reason: "change_of_mind", Details: "NONPRODUCTION lost response"}
	r, err := service.RequestRefund(f.ctx, f.session, order.ID, key, input)
	if err != nil || r.State != "pending" {
		t.Fatal("unknown remains pending", r, err)
	}
	if len(p.requests) != 1 || p.requests[0].IdempotencyKey != key || p.requests[0].Receipt != key || p.requests[0].Total.AmountPaise != order.Choice.TotalPaise {
		t.Fatal("immutable refund request", p.requests)
	}
	foreign := f.actor(t, "student")
	if _, err = service.ReconcileRefund(f.ctx, foreign, order.ID); !errors.Is(err, assessments.ErrNotFound) {
		t.Fatal("foreign reconcile", err)
	}
	r, err = service.ReconcileRefund(f.ctx, f.session, order.ID)
	if err != nil || r.State != "pending" || len(p.requests) != 1 {
		t.Fatal("uncertain duplicate dispatched", r, err)
	}
	forged := *p.detail
	forged.Refund.Total.AmountPaise--
	if err = f.api.RecordAssessmentRefund(f.ctx, f.session, order.ID, forged); !errors.Is(err, assessments.ErrConflict) {
		t.Fatal("price tampering", err)
	}
	p.mu.Lock()
	p.detail.Refund.Status = "processed"
	for _, record := range p.orders {
		record.refunds = []payments.ProviderRefund{p.detail.Refund}
		record.payment.AmountRefundedPaise = p.detail.Refund.Total.AmountPaise
	}
	p.mu.Unlock()
	r, err = service.ReconcileRefund(f.ctx, f.session, order.ID)
	if err != nil || r.State != "processed" {
		t.Fatal("processed", r, err)
	}
	revoked, err := f.api.Order(f.ctx, f.session, order.ID)
	if err != nil || revoked.Status != "revoked" {
		t.Fatal("refund access", revoked, err)
	}
	r, err = service.RequestRefund(f.ctx, f.session, order.ID, key, input)
	if err != nil || r.State != "processed" || len(p.requests) != 1 {
		t.Fatal("original intent retry", r, err)
	}
}
