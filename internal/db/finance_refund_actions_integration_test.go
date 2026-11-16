package db_test

import (
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func TestDisposableRefundActionsAndReconciliationReceipt(t *testing.T) {
	f := newFinanceFixture(t)
	sa, _, id, _ := f.approvedRefund(t, payments.RefundRetain)
	admin, instructor := f.actor(t, "admin"), f.actor(t, "instructor")
	view, err := f.store.Refund(f.ctx, sa, id)
	if err != nil || !view.AllowedActions.Execute || !view.AllowedActions.Cancel || !view.AllowedActions.Reconcile {
		t.Fatal(view, err)
	}
	for _, actor := range []identity.Session{admin, f.session} {
		view, err = f.store.Refund(f.ctx, actor, id)
		if err != nil || view.AllowedActions != (finance.RefundActions{}) {
			t.Fatal("non-SA actions", view, err)
		}
		if _, err = f.store.QueueRefundReconciliation(f.ctx, actor, id, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: 2}); !errors.Is(err, identity.ErrForbidden) {
			t.Fatal("non-SA reconciliation queued", err)
		}
	}
	if _, err = f.store.StaffRefunds(f.ctx, instructor, 20, "", ""); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("instructor platform finance list", err)
	}
	page, err := f.store.StaffRefunds(f.ctx, admin, 20, "", "approved")
	if err != nil || len(page.Refunds) != 1 || page.Refunds[0].AllowedActions != (finance.RefundActions{}) {
		t.Fatal(page, err)
	}
	key := uuid.NewString()
	f.journal.failStage = "applied"
	if _, err = f.store.QueueRefundReconciliation(f.ctx, sa, id, key, finance.RevisionRequest{ExpectedRevision: 2}); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	view, err = f.store.Refund(f.ctx, sa, id)
	if err != nil || view.OperationStatus != "pending" || view.AllowedActions != (finance.RefundActions{}) || view.LastOperationID == nil || *view.LastOperationID != key {
		t.Fatal("pending queue request exposed actions", view, err)
	}
	f.journal.failStage = ""
	if err = f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		op, err := f.store.QueueRefundReconciliation(f.ctx, sa, id, key, finance.RevisionRequest{ExpectedRevision: 2})
		if err != nil || op.Status != "confirmed" {
			t.Fatal(op, err)
		}
	}
	view, err = f.store.Refund(f.ctx, sa, id)
	if err != nil || view.Revision != 3 || view.ExecutionStatus != "not_submitted" || view.EffectiveAccess != "unchanged" {
		t.Fatal(view, err)
	}
	var count int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.audit_events WHERE operation_id=$1", key).Scan(&count); err != nil || count != 1 {
		t.Fatal("queue replay repeated effect", count, err)
	}
}
