package db_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func TestDisposableLiveLearningCurrentPurchase(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.captured(t)
	s := db.NewLiveStore(f.pool, f.accounts, f.store, nil, db.LiveOptions{})
	access, err := s.ResolveLearning(f.ctx, f.session, f.request.BatchID)
	if err != nil || access.OrderID != o.Order.ID || access.AccountID != f.session.Account.ID || access.BatchID != f.request.BatchID || access.OperationID == "" || access.Authority.AccountID != f.session.Account.ID || access.ExpiresAt.IsZero() {
		t.Fatal("confirmed purchased batch denied", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.batches SET sales_close_at=clock_timestamp()-interval '1 minute',starts_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	if current, err := s.ResolveLearning(f.ctx, f.session, f.request.BatchID); err != nil || !current.PurchaseConfirmedAt.Equal(access.PurchaseConfirmedAt) || !current.ExpiresAt.Equal(access.ExpiresAt) {
		t.Fatal("sales closing changed learning term", err)
	}
	other := f.actor(t, "student")
	if _, err = s.ResolveLearning(f.ctx, other, f.request.BatchID); !errors.Is(err, live.ErrNotFound) {
		t.Fatal("foreign purchase disclosed", err)
	}
	if _, err = s.ResolveLearning(f.ctx, f.session, uuid.NewString()); !errors.Is(err, live.ErrNotFound) {
		t.Fatal("unowned batch admitted", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE id=$1", f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ResolveLearning(f.ctx, f.session, f.request.BatchID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("hidden resource admitted", err)
	}
}

func TestDisposableLiveLearningEvidenceAndBindings(t *testing.T) {
	for _, scenario := range []string{"missing_receipt", "enrollment_clock", "state_without_receipt", "wrong_change_operation", "blocked", "expired_session"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFinanceFixture(t)
			o := f.captured(t)
			s := db.NewLiveStore(f.pool, f.accounts, f.store, nil, db.LiveOptions{})
			want := live.ErrRecovery
			var err error
			switch scenario {
			case "missing_receipt":
				f.journal.mu.Lock()
				for key := range f.journal.records {
					delete(f.journal.records, key)
					break
				}
				f.journal.mu.Unlock()
			case "enrollment_clock":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET access_expires_at=access_expires_at+interval '1 second' WHERE order_id=$1", o.Order.ID)
			case "state_without_receipt":
				_, err = f.owner.Exec(f.ctx, `UPDATE app.checkout_orders SET purchase_state=convert_to(jsonb_set(convert_from(purchase_state,'UTF8')::jsonb,'{Access,AuditedSuspension}','true')::text,'UTF8') WHERE id=$1`, o.Order.ID)
			case "wrong_change_operation":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET change_operation_id=$1 WHERE order_id=$1", o.Order.ID)
			case "blocked":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID)
				want = identity.ErrSessionStale
			case "expired_session":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.session.ID)
				want = identity.ErrSessionStale
			}
			if err != nil {
				t.Fatal(err)
			}
			out, err := s.ResolveLearning(f.ctx, f.session, f.request.BatchID)
			if !errors.Is(err, want) || out.AccountID != "" {
				t.Fatal("invalid current access returned", scenario, err)
			}
		})
	}
}

func TestDisposableLiveLearningRefundTreatment(t *testing.T) {
	for _, treatment := range []payments.RefundAccessDecision{payments.RefundRetain, payments.RefundRevoke} {
		t.Run(string(treatment), func(t *testing.T) {
			f := newFinanceFixture(t)
			sa, o, id, _ := f.approvedRefund(t, treatment)
			s := db.NewLiveStore(f.pool, f.accounts, f.store, nil, db.LiveOptions{})
			before, err := s.ResolveLearning(f.ctx, f.session, f.request.BatchID)
			if err != nil {
				t.Fatal("pending request revoked access", err)
			}
			claim := uuid.NewString()
			if _, err = f.store.ClaimRefundDispatch(f.ctx, sa, id, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
				t.Fatal(err)
			}
			dispatch, err := f.store.AuthorizeRefundDispatch(f.ctx, sa, id, claim)
			if err != nil {
				t.Fatal(err)
			}
			refund := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_learning", PaymentID: dispatch.Request.PaymentID, Status: "processed", Total: dispatch.Request.Total}, Receipt: id, MerchantContext: dispatch.MerchantContext}
			if err = f.store.RecordRefundSubmission(f.ctx, id, claim, refund); err != nil {
				t.Fatal(err)
			}
			observation := capturedObservation(o)
			observation.Refunds = []payments.ProviderRefund{refund.Refund}
			observation.Payment.AmountRefundedPaise, observation.ProcessedRefundPaise = 5000, 5000
			if err = f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
				t.Fatal(err)
			}
			after, err := s.ResolveLearning(f.ctx, f.session, f.request.BatchID)
			if treatment == payments.RefundRevoke {
				if !errors.Is(err, identity.ErrForbidden) || after.OrderID != "" {
					t.Fatal("processed revoke admitted", err)
				}
			} else if err != nil || !before.PurchaseConfirmedAt.Equal(after.PurchaseConfirmedAt) || !before.ExpiresAt.Equal(after.ExpiresAt) {
				t.Fatal("retain changed term or denied access", err)
			}
		})
	}
}

type learningBlockedJournal struct {
	recovery.EvidenceJournal
	once             sync.Once
	entered, release chan struct{}
}

func (j *learningBlockedJournal) Verify(ctx context.Context, epoch int64, records []recovery.Evidence) error {
	j.once.Do(func() {
		close(j.entered)
		select {
		case <-j.release:
		case <-ctx.Done():
		}
	})
	return j.EvidenceJournal.Verify(ctx, epoch, records)
}

func TestDisposableLiveLearningProofWaitRechecksAuthority(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "blocked"}[change], func(t *testing.T) {
			f := newFinanceFixture(t)
			f.captured(t)
			journal := &learningBlockedJournal{EvidenceJournal: f.journal, entered: make(chan struct{}), release: make(chan struct{})}
			paymentsStore := db.NewPaymentStore(f.pool, f.accounts, journal, db.PaymentOptions{MerchantContext: "acc_test:test"})
			s := db.NewLiveStore(f.pool, f.accounts, paymentsStore, nil, db.LiveOptions{})
			done := make(chan error, 1)
			go func() { _, err := s.ResolveLearning(f.ctx, f.session, f.request.BatchID); done <- err }()
			select {
			case <-journal.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("verification not reached")
			}
			guard, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = guard.Exec(f.ctx, "SET LOCAL lock_timeout='500ms'; SELECT singleton FROM app.security_guard FOR UPDATE; SELECT singleton FROM app.financial_guard FOR UPDATE"); err != nil {
				close(journal.release)
				t.Fatal("verification retained guards", err)
			}
			if change {
				_, err = guard.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID)
			}
			if err == nil {
				err = guard.Commit(f.ctx)
			} else {
				_ = guard.Rollback(f.ctx)
			}
			close(journal.release)
			if err != nil {
				t.Fatal(err)
			}
			err = <-done
			if change && !errors.Is(err, identity.ErrSessionStale) || !change && err != nil {
				t.Fatal("post-proof authority", err)
			}
		})
	}
}

func TestDisposableLiveLearningDisputeReceiptAndRefresh(t *testing.T) {
	f, sa := reportFixture(t)
	o := f.captured(t)
	s := db.NewLiveStore(f.pool, f.accounts, f.store, nil, db.LiveOptions{})
	before, err := s.ResolveLearning(f.ctx, f.session, f.request.BatchID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.accounts.EnsureSecurity(f.ctx, f.session.Key, time.Now(), 0, func(context.Context) (identity.SecurityState, error) {
		return identity.SecurityState{Exists: true}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ResolveLearning(f.ctx, f.session, f.request.BatchID); err != nil {
		t.Fatal("identical confirmed refresh revoked learning", err)
	}
	collection := reportCollection()
	collection.Disputes[0].PaymentID = "pay_local"
	collection.Disputes[0].Total = payments.Money{AmountPaise: o.Order.Quote.TotalPaise, Currency: "INR"}
	if err = f.store.RecordReconciliation(f.ctx, requestReport(t, f, sa), collection); err != nil {
		t.Fatal(err)
	}
	page, err := f.store.Disputes(f.ctx, sa, 10, "")
	if err != nil || len(page.Disputes) != 1 {
		t.Fatal("dispute fixture", err)
	}
	if _, err = f.store.ChangeDisputeAccess(f.ctx, sa, page.Disputes[0].ID, uuid.NewString(), finance.DisputeAccessRequest{ExpectedRevision: 1, Decision: "suspend", Reason: "Local access review"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ResolveLearning(f.ctx, f.session, f.request.BatchID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("confirmed suspension admitted", err)
	}
	if _, err = f.store.ChangeDisputeAccess(f.ctx, sa, page.Disputes[0].ID, uuid.NewString(), finance.DisputeAccessRequest{ExpectedRevision: 2, Decision: "release_suspension", Reason: "Local review resolved"}); err != nil {
		t.Fatal(err)
	}
	after, err := s.ResolveLearning(f.ctx, f.session, f.request.BatchID)
	if err != nil || !after.PurchaseConfirmedAt.Equal(before.PurchaseConfirmedAt) || !after.ExpiresAt.Equal(before.ExpiresAt) {
		t.Fatal("valid release did not retain term", err)
	}
}

func TestDisposableLiveLearningSessionExpiryAfterRowWait(t *testing.T) {
	for _, expire := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "expired"}[expire], func(t *testing.T) {
			f := newFinanceFixture(t)
			f.captured(t)
			s := db.NewLiveStore(f.pool, f.accounts, f.store, nil, db.LiveOptions{})
			if expire {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()+interval '1 second' WHERE id=$1", f.session.ID); err != nil {
					t.Fatal(err)
				}
			}
			blocker, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Rollback(f.ctx)
			var pid int
			if err = blocker.QueryRow(f.ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			if _, err = blocker.Exec(f.ctx, "SELECT id FROM app.batches WHERE id=$1 FOR UPDATE", f.request.BatchID); err != nil {
				t.Fatal(err)
			}
			type result struct {
				value live.LearningAccess
				err   error
			}
			done := make(chan result, 1)
			go func() { v, e := s.ResolveLearning(f.ctx, f.session, f.request.BatchID); done <- result{v, e} }()
			waiting := false
			until := time.Now().Add(3 * time.Second)
			for !waiting && time.Now().Before(until) {
				if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))", pid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if !waiting {
					time.Sleep(10 * time.Millisecond)
				}
			}
			if !waiting {
				t.Fatal("resource row wait not reached")
			}
			if expire {
				time.Sleep(1100 * time.Millisecond)
			}
			if err = blocker.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}
			out := <-done
			if expire {
				if !errors.Is(out.err, identity.ErrSessionStale) || out.value.OrderID != "" {
					t.Fatal("expired final authority", out.err)
				}
			} else if out.err != nil || out.value.OrderID == "" {
				t.Fatal("current control", out.err)
			}
		})
	}
}
