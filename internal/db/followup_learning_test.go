package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func TestDisposableFollowupRecordedEnrollmentIsNotCurrentLearning(t *testing.T) {
	for _, condition := range []string{"blocked", "unpublished", "expired"} {
		t.Run(condition, func(t *testing.T) {
			f := newCapacityFixture(t)
			o := f.purchase(t, f.student)
			learning := NewLiveStore(f.store.pool, f.store.accounts, f.pay, nil, LiveOptions{})
			if _, err := learning.ResolveLearning(f.ctx, f.student, f.batch); err != nil {
				t.Fatal("current learning positive", err)
			}
			refund, claim, amount, access := uuid.NewString(), uuid.NewString(), int64(5000), payments.RefundRetain
			if _, err := f.pay.RequestRefund(f.ctx, f.student, o.Order.ID, refund, finance.RequestRefund{Reason: "Recorded partial refund"}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pay.DecideRefund(f.ctx, f.session, refund, uuid.NewString(), finance.DecideRefund{ExpectedRevision: 1, Decision: "approve", Reason: "Keep recorded enrollment", AmountPaise: &amount, AccessTreatment: &access}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pay.ClaimRefundDispatch(f.ctx, f.session, refund, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
				t.Fatal(err)
			}
			dispatch, err := f.pay.AuthorizeRefundDispatch(f.ctx, f.session, refund, claim)
			if err != nil {
				t.Fatal(err)
			}
			var raw []byte
			if err = f.store.pool.QueryRow(f.ctx, "SELECT observation FROM app.payment_observations WHERE order_id=$1", o.Order.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var observation payments.VerifiedObservation
			if err = json.Unmarshal(raw, &observation); err != nil {
				t.Fatal(err)
			}
			detail := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_followup_learning", PaymentID: dispatch.Request.PaymentID, Status: "processed", Total: dispatch.Request.Total}, Receipt: refund, MerchantContext: dispatch.MerchantContext}
			observation.Refunds = []payments.ProviderRefund{detail.Refund}
			observation.ProcessedRefundPaise, observation.Payment.AmountRefundedPaise = amount, amount
			observation.RefundsObservedAt = time.Now().UTC()
			if err = f.pay.ObserveRefunds(f.ctx, o.Order.ID, observation, []payments.RefundDetails{detail}); err != nil {
				t.Fatal(err)
			}
			if _, err = learning.ResolveLearning(f.ctx, f.student, f.batch); err != nil {
				t.Fatal("partial retained refund learning positive", err)
			}
			wantDenial := identity.ErrForbidden
			switch condition {
			case "blocked":
				wantDenial = identity.ErrSessionStale
				_, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.student.Account.ID)
			case "unpublished":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE id=$1", f.batch)
			case "expired":
				f.historicalPurchase(t, o.Order.ID, time.Now().UTC().AddDate(-6, 0, 0).Truncate(time.Microsecond))
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = learning.ResolveLearning(f.ctx, f.student, f.batch); !errors.Is(err, wantDenial) {
				t.Fatal("current learning denial missing", condition, err)
			}
			s := NewFollowupStore(f.store.pool, f.store.accounts, f.pay)
			page, err := s.Purchases(f.ctx, f.session, followup.Query{Scope: followup.Scope{Kind: "platform"}, Limit: 25})
			if err != nil || len(page.Purchases) != 1 || page.FinanceProof != "verified" {
				t.Fatal("purchase history unavailable", page, err)
			}
			p := page.Purchases[0]
			if p.State != "captured" || p.EnrollmentState != "active" || p.CapturedPaise == nil || *p.CapturedPaise != 11800 || p.RefundedPaise == nil || *p.RefundedPaise != amount {
				t.Fatal("learning denial changed recorded financial facts", p)
			}
		})
	}
}
