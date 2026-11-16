package db_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func TestDisposableRefundApprovalFreezesReservation(t *testing.T) {
	f := newFinanceFixture(t)
	sa, admin := f.actor(t, "super_admin"), f.actor(t, "admin")
	o := f.captured(t)
	id, approval := uuid.NewString(), uuid.NewString()
	if _, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, id, finance.RequestRefund{Reason: "Manual policy review"}); err != nil {
		t.Fatal(err)
	}
	amount, access := int64(5000), payments.RefundRetain
	in := finance.DecideRefund{ExpectedRevision: 1, Decision: "approve", Reason: "Approved partial adjustment", AmountPaise: &amount, AccessTreatment: &access}
	for _, actor := range []identity.Session{f.session, admin} {
		if _, err := f.store.DecideRefund(f.ctx, actor, id, uuid.NewString(), in); !errors.Is(err, identity.ErrForbidden) {
			t.Fatal("non-SA approval", err)
		}
	}
	for i := 0; i < 2; i++ {
		op, err := f.store.DecideRefund(f.ctx, sa, id, approval, in)
		if err != nil || op.Status != "confirmed" {
			t.Fatal("approval/replay", op, err)
		}
	}
	view, err := f.store.Refund(f.ctx, sa, id)
	if err != nil || view.Revision != 2 || view.ApprovalStatus != "approved" || view.ExecutionStatus != "not_submitted" || view.EffectiveAccess != "unchanged" || view.Decision == nil || view.Decision.ActorID != sa.Account.ID {
		t.Fatal("approved decision projection", view, err)
	}
	var payload, hash []byte
	var key, receipt, decision string
	if err := f.pool.QueryRow(f.ctx, "SELECT payload,payload_hash,idempotency_key,receipt,approval_operation_id FROM app.refund_dispatches WHERE refund_id=$1", id).Scan(&payload, &hash, &key, &receipt, &decision); err != nil {
		t.Fatal(err)
	}
	want, err := payments.RefundPayload(payments.RefundRequest{PaymentID: "pay_local", IdempotencyKey: approval, Receipt: id, Total: payments.Money{AmountPaise: amount, Currency: "INR"}})
	digest := sha256.Sum256(want)
	if err != nil || !bytes.Equal(payload, want) || !bytes.Equal(hash, digest[:]) || key != approval || decision != approval || receipt != id {
		t.Fatal("frozen dispatch differs from approval", string(payload), key, receipt, err)
	}
	page, err := f.store.OrderRefunds(f.ctx, f.session, o.Order.ID, 20, "")
	if err != nil || page.Balance.ReservedPaise != amount || page.Balance.AvailablePaise != o.Order.Quote.TotalPaise-amount {
		t.Fatal("reservation missing", page.Balance, err)
	}
	before, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || before.State.Financial.ProcessedRefundPaise != 0 || string(before.State.Access.EnrollmentState) != "active" {
		t.Fatal("approval changed money or access", before.State, err)
	}
	if _, err := f.store.CancelRefund(f.ctx, sa, id, uuid.NewString(), finance.ReasonRequest{ExpectedRevision: 2, Reason: "Cancel before dispatch"}); err != nil {
		t.Fatal(err)
	}
	page, err = f.store.OrderRefunds(f.ctx, f.session, o.Order.ID, 20, "")
	if err != nil || page.Balance.ReservedPaise != 0 || !page.AllowedActions.Request {
		t.Fatal("undispatched reservation not released", page, err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
	second := uuid.NewString()
	if _, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, second, finance.RequestRefund{Reason: "New case after cancellation"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DecideRefund(f.ctx, sa, second, approval, in); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("old approval key accepted for another case", err)
	}
}

func TestDisposableRefundApprovalBudgetAndEvidence(t *testing.T) {
	for _, scenario := range []string{"external pending", "stale evidence", "full retain"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFinanceFixture(t)
			sa := f.actor(t, "super_admin")
			o := f.captured(t)
			observation := capturedObservation(o)
			amount, access, want := int64(8000), payments.RefundRetain, finance.ErrRefundBalance
			switch scenario {
			case "external pending":
				observation.Refunds = []payments.ProviderRefund{{ID: "rfnd_external", PaymentID: "pay_local", Status: "pending", Total: payments.Money{AmountPaise: 4000, Currency: "INR"}}}
			case "stale evidence":
				observation.RefundsObservedAt = time.Now().Add(-2 * time.Minute)
				want = finance.ErrRefundEvidence
			case "full retain":
				amount, want = o.Order.Quote.TotalPaise, finance.ErrValidation
			}
			if err := f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
				t.Fatal(err)
			}
			id := uuid.NewString()
			if _, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, id, finance.RequestRefund{Reason: "Budget review"}); err != nil {
				t.Fatal(err)
			}
			_, err := f.store.DecideRefund(f.ctx, sa, id, uuid.NewString(), finance.DecideRefund{ExpectedRevision: 1, Decision: "approve", Reason: "Local test", AmountPaise: &amount, AccessTreatment: &access})
			if !errors.Is(err, want) {
				t.Fatal("unsafe approval accepted", err, want)
			}
			var count int
			if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.refund_dispatches").Scan(&count); err != nil || count != 0 {
				t.Fatal("rejection reserved money", count, err)
			}
			if err := f.store.CheckHistory(f.ctx); err != nil {
				t.Fatal("expected rejection left history held", err)
			}
			if scenario == "full retain" {
				access = payments.RefundRevoke
				if _, err := f.store.DecideRefund(f.ctx, sa, id, uuid.NewString(), finance.DecideRefund{ExpectedRevision: 1, Decision: "approve", Reason: "Full refund with explicit revoke", AmountPaise: &amount, AccessTreatment: &access}); err != nil {
					t.Fatal("explicit full revoke rejected", err)
				}
				order, err := f.store.Order(f.ctx, f.session, o.Order.ID)
				if err != nil || string(order.State.Access.EnrollmentState) != "active" {
					t.Fatal("approval alone revoked access", order.State, err)
				}
			}
		})
	}
}

func TestDisposableRefundDecisionReceiptAndCurrentRole(t *testing.T) {
	f := newFinanceFixture(t)
	sa := f.actor(t, "super_admin")
	o := f.captured(t)
	id, op := uuid.NewString(), uuid.NewString()
	if _, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, id, finance.RequestRefund{Reason: "Role change review"}); err != nil {
		t.Fatal(err)
	}
	f.journal.hook = func(e recovery.Evidence) {
		if e.OperationID == op && e.Stage == "intent" {
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", sa.Account.ID); err != nil {
				t.Error(err)
			}
		}
	}
	if _, err := f.store.DecideRefund(f.ctx, sa, id, op, finance.DecideRefund{ExpectedRevision: 1, Decision: "reject", Reason: "Manual rejection"}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("stale role accepted", err)
	}
	view, err := f.store.Refund(f.ctx, sa, id)
	if err != nil || view.ApprovalStatus != "requested" || view.Revision != 1 || view.LastOperationID == nil || *view.LastOperationID != op || view.OperationStatus != "confirmed" {
		t.Fatal("rejected authority lost operation association", view, err)
	}
	status, err := f.store.FinanceOperation(f.ctx, sa, op)
	if err != nil || status.Status != "rejected" {
		t.Fatal(status, err)
	}
	f.journal.hook = nil
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='super_admin' WHERE id=$1", sa.Account.ID); err != nil {
		t.Fatal(err)
	}
	f.journal.failStage = "applied"
	amount, access := int64(100), payments.RefundRetain
	_, err = f.store.DecideRefund(f.ctx, sa, id, uuid.NewString(), finance.DecideRefund{ExpectedRevision: 1, Decision: "approve", Reason: "Receipt hold", AmountPaise: &amount, AccessTreatment: &access})
	if !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	view, err = f.store.Refund(f.ctx, sa, id)
	if err != nil || view.OperationStatus != "pending" || view.AllowedActions.Execute {
		t.Fatal("unconfirmed approval actionable", view, err)
	}
	f.journal.failStage = ""
	if err := f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
}
