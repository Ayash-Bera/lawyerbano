package db_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func (f financeFixture) approvedRefund(t *testing.T, access payments.RefundAccessDecision) (identity.Session, checkout.StoredOrder, string, string) {
	t.Helper()
	sa, o := f.actor(t, "super_admin"), f.captured(t)
	id, approval, amount := uuid.NewString(), uuid.NewString(), int64(5000)
	if _, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, id, finance.RequestRefund{Reason: "Review purchase"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DecideRefund(f.ctx, sa, id, approval, finance.DecideRefund{ExpectedRevision: 1, Decision: "approve", Reason: "Approved partial refund", AmountPaise: &amount, AccessTreatment: &access}); err != nil {
		t.Fatal(err)
	}
	return sa, o, id, approval
}

func TestDisposableRefundResultExpiresDuringFinalWriteWait(t *testing.T) {
	f := newFinanceFixture(t)
	sa, _, id, _ := f.approvedRefund(t, payments.RefundRetain)
	op := uuid.NewString()
	if _, err := f.store.ClaimRefundDispatch(f.ctx, sa, id, op, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.refund_cases SET claim_expires_at=clock_timestamp()+interval '1 second' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	d, err := f.store.AuthorizeRefundDispatch(f.ctx, sa, id, op)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(f.ctx)
	if _, err = lock.Exec(f.ctx, "LOCK TABLE app.finance_operation_resources IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	v := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_local", PaymentID: d.Request.PaymentID, Status: "pending", Total: d.Request.Total}, Receipt: id, MerchantContext: d.MerchantContext}
	done := make(chan error, 1)
	go func() { done <- f.store.RecordRefundSubmission(f.ctx, id, op, v) }()
	waiting := false
	for i := 0; i < 100; i++ {
		if err = lock.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !waiting {
		t.Fatal("result did not reach blocked final write")
	}
	time.Sleep(time.Until(d.ExpiresAt) + 20*time.Millisecond)
	if err = lock.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err == nil {
		t.Fatal("expired claim committed result after final lock wait")
	}
	var count int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.refund_observations WHERE refund_id=$1", id).Scan(&count); err != nil || count != 0 {
		t.Fatal("expired result persisted", count, err)
	}
}

func TestDisposableRefundDispatchOneShotAndOriginalPayload(t *testing.T) {
	f := newFinanceFixture(t)
	sa, o, id, approval := f.approvedRefund(t, payments.RefundRetain)
	op := uuid.NewString()
	for i := 0; i < 2; i++ {
		result, err := f.store.ClaimRefundDispatch(f.ctx, sa, id, op, finance.RevisionRequest{ExpectedRevision: 2})
		if err != nil || result.Status != "confirmed" {
			t.Fatal(result, err)
		}
	}
	r, err := f.store.Refund(f.ctx, sa, id)
	if err != nil || r.ExecutionStatus != "unknown" || r.Revision != 3 {
		t.Fatal(r, err)
	}
	if _, err = f.store.CancelRefund(f.ctx, sa, id, uuid.NewString(), finance.ReasonRequest{ExpectedRevision: 3, Reason: "Cannot cancel uncertain dispatch"}); !errors.Is(err, finance.ErrRefundState) {
		t.Fatal("uncertain reservation released", err)
	}
	d, err := f.store.AuthorizeRefundDispatch(f.ctx, sa, id, op)
	if err != nil || d.Request.IdempotencyKey != approval || d.Request.Receipt != id || d.OrderID != o.Order.ID {
		t.Fatal(d, err)
	}
	want, _ := payments.RefundPayload(d.Request)
	if !bytes.Equal(want, d.Payload) {
		t.Fatal("approved payload changed")
	}
	if _, err = f.store.AuthorizeRefundDispatch(f.ctx, sa, id, op); !errors.Is(err, finance.ErrRefundState) {
		t.Fatal("claim consumed twice", err)
	}
	if _, err = f.store.ClaimRefundDispatch(f.ctx, sa, id, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: 3}); !errors.Is(err, finance.ErrRefundState) {
		t.Fatal("active claim replaced", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.refund_cases SET claim_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	next := uuid.NewString()
	if _, err = f.store.ClaimRefundDispatch(f.ctx, sa, id, next, finance.RevisionRequest{ExpectedRevision: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.AuthorizeRefundDispatch(f.ctx, sa, id, op); !errors.Is(err, finance.ErrRefundState) {
		t.Fatal("stale claim authorized", err)
	}
	d2, err := f.store.AuthorizeRefundDispatch(f.ctx, sa, id, next)
	if err != nil || d2.Request != d.Request || !bytes.Equal(d2.Payload, d.Payload) {
		t.Fatal("retry replaced key/body", d2, err)
	}
	result := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_local", PaymentID: d.Request.PaymentID, Status: "pending", Total: d.Request.Total}, Receipt: id, MerchantContext: d.MerchantContext}
	if err = f.store.RecordRefundSubmission(f.ctx, id, op, result); !errors.Is(err, finance.ErrRefundState) {
		t.Fatal("stale result accepted", err)
	}
	if err = f.store.RecordRefundSubmission(f.ctx, id, next, result); err != nil {
		t.Fatal(err)
	}
	r, err = f.store.Refund(f.ctx, sa, id)
	if err != nil || r.ExecutionStatus != "pending" || r.ProviderRefundID == nil || *r.ProviderRefundID != "rfnd_local" || r.EffectiveAccess != "unchanged" {
		t.Fatal(r, err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableRefundDispatchConfirmationAndAuthority(t *testing.T) {
	for _, scenario := range []string{"receipt", "role", "expiry", "binding"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFinanceFixture(t)
			sa, _, id, _ := f.approvedRefund(t, payments.RefundRevoke)
			op := uuid.NewString()
			if scenario == "receipt" {
				f.journal.failStage = "applied"
			}
			_, err := f.store.ClaimRefundDispatch(f.ctx, sa, id, op, finance.RevisionRequest{ExpectedRevision: 2})
			if scenario == "receipt" {
				if !errors.Is(err, checkout.ErrPending) {
					t.Fatal(err)
				}
				if _, err = f.store.AuthorizeRefundDispatch(f.ctx, sa, id, op); err == nil {
					t.Fatal("unconfirmed dispatch authorized")
				}
				f.journal.failStage = ""
				if err = f.store.ReconcileFinancial(f.ctx); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if scenario == "role" {
				_, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", sa.Account.ID)
			}
			if scenario == "expiry" {
				_, err = f.owner.Exec(f.ctx, "UPDATE app.refund_cases SET claim_expires_at=clock_timestamp() WHERE id=$1", id)
			}
			if err != nil {
				t.Fatal(err)
			}
			d, err := f.store.AuthorizeRefundDispatch(f.ctx, sa, id, op)
			if scenario == "role" || scenario == "expiry" {
				if err == nil {
					t.Fatal("lost authority accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "binding" {
				v := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_local", PaymentID: d.Request.PaymentID, Status: "processed", Total: d.Request.Total}, Receipt: uuid.NewString(), MerchantContext: d.MerchantContext}
				if err = f.store.RecordRefundSubmission(f.ctx, id, op, v); !errors.Is(err, checkout.ErrConflict) {
					t.Fatal("foreign receipt accepted", err)
				}
			}
		})
	}
}
