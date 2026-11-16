package db_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func TestDisposableRefundLostSubmissionReceiptRecovery(t *testing.T) {
	f := newFinanceFixture(t)
	sa, o, id, _ := f.approvedRefund(t, payments.RefundRevoke)
	claim := uuid.NewString()
	if _, err := f.store.ClaimRefundDispatch(f.ctx, sa, id, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
		t.Fatal(err)
	}
	d, err := f.store.AuthorizeRefundDispatch(f.ctx, sa, id, claim)
	if err != nil {
		t.Fatal(err)
	}
	detail := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_lost", PaymentID: d.Request.PaymentID, Status: "processed", Total: d.Request.Total}, Receipt: id, MerchantContext: d.MerchantContext}
	v := capturedObservation(o)
	v.Refunds = []payments.ProviderRefund{detail.Refund}
	v.ProcessedRefundPaise, v.Payment.AmountRefundedPaise = 5000, 5000
	// A captured refund without its original receipt does not bind the uncertain case.
	if err = f.store.Observe(f.ctx, o.Order.ID, v); err != nil {
		t.Fatal(err)
	}
	r, err := f.store.Refund(f.ctx, sa, id)
	if err != nil || r.ProviderRefundID != nil || r.ExecutionStatus != "unknown" || r.EffectiveAccess != "unchanged" {
		t.Fatal(r, err)
	}
	current, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || string(current.State.Access.EnrollmentState) != "active" || !slices.Contains(current.Order.ReviewReasons, "refund_access_unreviewed") {
		t.Fatal(current.State, current.Order.ReviewReasons, err)
	}
	wrong := detail
	wrong.MerchantContext = "acc_other:test"
	if err = f.store.ObserveRefunds(f.ctx, o.Order.ID, v, []payments.RefundDetails{wrong}); !errors.Is(err, finance.ErrRefundEvidence) {
		t.Fatal("foreign merchant evidence accepted", err)
	}
	if err = f.store.ObserveRefunds(f.ctx, o.Order.ID, v, []payments.RefundDetails{detail}); err != nil {
		t.Fatal(err)
	}
	r, err = f.store.Refund(f.ctx, sa, id)
	if err != nil || r.ProviderRefundID == nil || *r.ProviderRefundID != detail.Refund.ID || r.ExecutionStatus != "processed" || r.EffectiveAccess != "revoked" {
		t.Fatal(r, err)
	}
	current, err = f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || string(current.State.Access.EnrollmentState) != "revoked" {
		t.Fatal(current.State, err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableRefundApprovalDoesNotBorrowOlderProcessedEvidence(t *testing.T) {
	f := newFinanceFixture(t)
	sa, o, id, _ := f.approvedRefund(t, payments.RefundRevoke)
	claim := uuid.NewString()
	if _, err := f.store.ClaimRefundDispatch(f.ctx, sa, id, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
		t.Fatal(err)
	}
	d, err := f.store.AuthorizeRefundDispatch(f.ctx, sa, id, claim)
	if err != nil {
		t.Fatal(err)
	}
	detail := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_new", PaymentID: d.Request.PaymentID, Status: "pending", Total: d.Request.Total}, Receipt: id, MerchantContext: d.MerchantContext}
	if err = f.store.RecordRefundSubmission(f.ctx, id, claim, detail); err != nil {
		t.Fatal(err)
	}
	v := capturedObservation(o)
	old := payments.ProviderRefund{ID: "rfnd_old", PaymentID: d.Request.PaymentID, Status: "processed", Total: payments.Money{AmountPaise: 100, Currency: "INR"}}
	v.Refunds = []payments.ProviderRefund{old, detail.Refund}
	v.ProcessedRefundPaise, v.Payment.AmountRefundedPaise = 100, 100
	if err = f.store.Observe(f.ctx, o.Order.ID, v); err != nil {
		t.Fatal(err)
	}
	current, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || string(current.State.Access.EnrollmentState) != "active" || current.State.Access.RefundAccess == payments.RefundRevoke {
		t.Fatal("pending revoke borrowed old evidence", current.State, err)
	}
	r, err := f.store.Refund(f.ctx, sa, id)
	if err != nil || r.ExecutionStatus != "pending" || r.ProcessedAt != nil || r.EffectiveAccess != "unchanged" {
		t.Fatal(r, err)
	}
	v.Refunds[1].Status = "processed"
	v.ProcessedRefundPaise, v.Payment.AmountRefundedPaise = 5100, 5100
	f.journal.failStage = "applied"
	if err = f.store.Observe(f.ctx, o.Order.ID, v); !errors.Is(err, checkout.ErrPending) {
		t.Fatal("missing effect receipt was accepted", err)
	}
	if err = f.store.CheckHistory(f.ctx); err == nil {
		t.Fatal("effect receipt did not hold history")
	}
	r, err = f.store.Refund(f.ctx, sa, id)
	if err != nil || r.OperationStatus != "pending" {
		t.Fatal(r, err)
	}
	f.journal.failStage = ""
	if err = f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
	current, err = f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || string(current.State.Access.EnrollmentState) != "revoked" {
		t.Fatal(current.State, err)
	}
	// Older snapshots cannot reopen access or replace the processed case state.
	v.Refunds[1].Status = "pending"
	v.ProcessedRefundPaise, v.Payment.AmountRefundedPaise = 100, 100
	if err = f.store.Observe(f.ctx, o.Order.ID, v); err != nil {
		t.Fatal(err)
	}
	r, err = f.store.Refund(f.ctx, sa, id)
	current, readErr := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || readErr != nil || r.ExecutionStatus != "processed" || string(current.State.Access.EnrollmentState) != "revoked" || current.State.Financial.ProcessedRefundPaise != 5100 {
		t.Fatal(r, current.State, err, readErr)
	}
}

func TestDisposableExternalFullRefundRevokesWithoutInventedTreatment(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.captured(t)
	v := capturedObservation(o)
	v.Refunds = []payments.ProviderRefund{
		{ID: "rfnd_part_a", PaymentID: "pay_local", Status: "processed", Total: payments.Money{AmountPaise: 100, Currency: "INR"}},
		{ID: "rfnd_part_b", PaymentID: "pay_local", Status: "processed", Total: payments.Money{AmountPaise: o.Order.Quote.TotalPaise - 100, Currency: "INR"}},
	}
	v.ProcessedRefundPaise, v.Payment.AmountRefundedPaise = o.Order.Quote.TotalPaise, o.Order.Quote.TotalPaise
	if err := f.store.Observe(f.ctx, o.Order.ID, v); err != nil {
		t.Fatal(err)
	}
	current, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || string(current.State.Access.EnrollmentState) != "revoked" || current.State.Access.RefundAccess != payments.RefundRevoke {
		t.Fatal(current.State, err)
	}
	var count int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.refund_cases").Scan(&count); err != nil || count != 0 {
		t.Fatal("external refund invented approval", count, err)
	}
}

func TestDisposableBoundRefundRejectsContradictoryReceipt(t *testing.T) {
	f := newFinanceFixture(t)
	sa, o, id, _ := f.approvedRefund(t, payments.RefundRevoke)
	claim := uuid.NewString()
	if _, err := f.store.ClaimRefundDispatch(f.ctx, sa, id, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
		t.Fatal(err)
	}
	d, err := f.store.AuthorizeRefundDispatch(f.ctx, sa, id, claim)
	if err != nil {
		t.Fatal(err)
	}
	detail := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_bound", PaymentID: d.Request.PaymentID, Status: "pending", Total: d.Request.Total}, Receipt: id, MerchantContext: d.MerchantContext}
	if err = f.store.RecordRefundSubmission(f.ctx, id, claim, detail); err != nil {
		t.Fatal(err)
	}
	detail.Refund.Status = "processed"
	v := capturedObservation(o)
	v.Refunds = []payments.ProviderRefund{detail.Refund}
	v.ProcessedRefundPaise, v.Payment.AmountRefundedPaise = 5000, 5000
	wrong := detail
	wrong.Receipt = uuid.NewString()
	if err = f.store.ObserveRefunds(f.ctx, o.Order.ID, v, []payments.RefundDetails{wrong}); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("contradictory current receipt accepted", err)
	}
	r, err := f.store.Refund(f.ctx, sa, id)
	if err != nil || r.ExecutionStatus != "pending" || r.EffectiveAccess != "unchanged" || r.ProcessedAt != nil {
		t.Fatal("contradiction changed case", r, err)
	}
	current, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || string(current.State.Access.EnrollmentState) != "active" || current.State.Financial.ProcessedRefundPaise != 0 {
		t.Fatal("contradiction changed access/money", current.State, err)
	}
	var count int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.refund_outbox").Scan(&count); err != nil || count != 0 {
		t.Fatal("contradiction emitted effects", count, err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = f.store.ObserveRefunds(f.ctx, o.Order.ID, v, []payments.RefundDetails{detail}); err != nil {
		t.Fatal(err)
	}
	r, err = f.store.Refund(f.ctx, sa, id)
	if err != nil || r.ExecutionStatus != "processed" || r.EffectiveAccess != "revoked" {
		t.Fatal("matching receipt rejected", r, err)
	}
}

func TestDisposableRefundProcessedTreatmentAndImmutablePurchase(t *testing.T) {
	for _, access := range []payments.RefundAccessDecision{payments.RefundRetain, payments.RefundRevoke} {
		t.Run(string(access), func(t *testing.T) {
			f := newFinanceFixture(t)
			sa, o, id, _ := f.approvedRefund(t, access)
			before, err := f.store.Order(f.ctx, f.session, o.Order.ID)
			if err != nil {
				t.Fatal(err)
			}
			claim := uuid.NewString()
			if _, err = f.store.ClaimRefundDispatch(f.ctx, sa, id, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
				t.Fatal(err)
			}
			d, err := f.store.AuthorizeRefundDispatch(f.ctx, sa, id, claim)
			if err != nil {
				t.Fatal(err)
			}
			refund := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_local", PaymentID: d.Request.PaymentID, Status: "pending", Total: d.Request.Total}, Receipt: id, MerchantContext: d.MerchantContext}
			if err = f.store.RecordRefundSubmission(f.ctx, id, claim, refund); err != nil {
				t.Fatal(err)
			}
			v := capturedObservation(o)
			v.Refunds = []payments.ProviderRefund{refund.Refund}
			if err = f.store.Observe(f.ctx, o.Order.ID, v); err != nil {
				t.Fatal(err)
			}
			pending, err := f.store.Order(f.ctx, f.session, o.Order.ID)
			if err != nil || string(pending.State.Access.EnrollmentState) != "active" {
				t.Fatal("pending approval changed access", pending.State, err)
			}
			v.Refunds[0].Status = "processed"
			v.Payment.AmountRefundedPaise = 5000
			v.ProcessedRefundPaise = 5000
			for i := 0; i < 2; i++ {
				if err = f.store.Observe(f.ctx, o.Order.ID, v); err != nil {
					t.Fatal(err)
				}
			}
			current, err := f.store.Order(f.ctx, f.session, o.Order.ID)
			want := "active"
			effective := "retained"
			if access == payments.RefundRevoke {
				want = "revoked"
				effective = "revoked"
			}
			if err != nil || string(current.State.Access.EnrollmentState) != want || current.State.Access.RefundAccess != access || current.State.Financial.ProcessedRefundPaise != 5000 || !current.State.Financial.PurchaseConfirmedAt.Equal(before.State.Financial.PurchaseConfirmedAt) {
				t.Fatal("processed treatment/clock", current.State, err)
			}
			r, err := f.store.Refund(f.ctx, sa, id)
			if err != nil || r.ExecutionStatus != "processed" || r.EffectiveAccess != effective || r.ProcessedAt == nil {
				t.Fatal("processed case", r, err)
			}
			var count int
			var effectAt time.Time
			if err = f.pool.QueryRow(f.ctx, "SELECT count(*),min((convert_from(payload,'UTF8')::jsonb->>'purchase_confirmed_at')::timestamptz) FROM app.refund_outbox WHERE refund_id=$1", id).Scan(&count, &effectAt); err != nil || count != 2 || !effectAt.Equal(before.State.Financial.PurchaseConfirmedAt) {
				t.Fatal("refund outbox identity", count, effectAt, err)
			}
			if err = f.store.CheckHistory(f.ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
