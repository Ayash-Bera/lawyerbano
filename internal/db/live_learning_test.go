package db_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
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

func learningDisputedOrder(t *testing.T, release bool) (financeFixture, identity.Session, checkout.StoredOrder) {
	t.Helper()
	f, sa := reportFixture(t)
	o := f.captured(t)
	c := reportCollection()
	c.Disputes[0].PaymentID = "pay_local"
	c.Disputes[0].Total = payments.Money{AmountPaise: o.Order.Quote.TotalPaise, Currency: "INR"}
	if err := f.store.RecordReconciliation(f.ctx, requestReport(t, f, sa), c); err != nil {
		t.Fatal(err)
	}
	page, err := f.store.Disputes(f.ctx, sa, 10, "")
	if err != nil || len(page.Disputes) != 1 {
		t.Fatal("dispute fixture", err)
	}
	if _, err = f.store.ChangeDisputeAccess(f.ctx, sa, page.Disputes[0].ID, uuid.NewString(), finance.DisputeAccessRequest{ExpectedRevision: 1, Decision: "suspend", Reason: "Local entitlement review"}); err != nil {
		t.Fatal(err)
	}
	if release {
		if _, err = f.store.ChangeDisputeAccess(f.ctx, sa, page.Disputes[0].ID, uuid.NewString(), finance.DisputeAccessRequest{ExpectedRevision: 2, Decision: "release_suspension", Reason: "Local review complete"}); err != nil {
			t.Fatal(err)
		}
	}
	return f, sa, o
}

func TestDisposableLiveLearningExactVerifiedFinancialBytes(t *testing.T) {
	for _, drift := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged", true: "unchanged_stamp_drift"}[drift], func(t *testing.T) {
			f, _, o := learningDisputedOrder(t, !drift)
			j := &learningBlockedJournal{EvidenceJournal: f.journal, entered: make(chan struct{}), release: make(chan struct{})}
			p := db.NewPaymentStore(f.pool, f.accounts, j, db.PaymentOptions{MerchantContext: "acc_test:test"})
			s := db.NewLiveStore(f.pool, f.accounts, p, nil, db.LiveOptions{})
			type result struct {
				access live.LearningAccess
				err    error
			}
			done := make(chan result, 1)
			go func() { a, e := s.ResolveLearning(f.ctx, f.session, f.request.BatchID); done <- result{a, e} }()
			select {
			case <-j.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("verify not reached")
			}
			guard, err := f.pool.Begin(f.ctx)
			if err != nil {
				close(j.release)
				t.Fatal(err)
			}
			var epoch, revision int64
			if _, err = guard.Exec(f.ctx, "SET LOCAL lock_timeout='500ms'; SELECT singleton FROM app.security_guard FOR UPDATE; SELECT singleton FROM app.financial_guard FOR UPDATE"); err != nil {
				close(j.release)
				t.Fatal("verification held guard", err)
			}
			if err = guard.QueryRow(f.ctx, "SELECT epoch,(SELECT revision FROM app.financial_guard WHERE singleton) FROM app.recovery_barrier WHERE singleton").Scan(&epoch, &revision); err != nil {
				t.Fatal(err)
			}
			if drift {
				var stateBody, resultBody []byte
				var op string
				if err = guard.QueryRow(f.ctx, "SELECT c.purchase_state,c.change_operation_id,f.result_body FROM app.checkout_orders c JOIN app.financial_operations f ON f.id=c.change_operation_id WHERE c.id=$1", o.Order.ID).Scan(&stateBody, &op, &resultBody); err != nil {
					t.Fatal(err)
				}
				var state payments.PurchaseState
				if err = json.Unmarshal(stateBody, &state); err != nil {
					t.Fatal(err)
				}
				state.Access.EnrollmentState = entitlements.Active
				state.Access.DisputeSuspended = false
				state.Access.DisputeResumeState = entitlements.Active
				stateBody, err = json.Marshal(state)
				if err != nil {
					t.Fatal(err)
				}
				var receipt, data map[string]json.RawMessage
				if err = json.Unmarshal(resultBody, &receipt); err != nil {
					t.Fatal(err)
				}
				if err = json.Unmarshal(receipt["data"], &data); err != nil {
					t.Fatal(err)
				}
				data["state"] = stateBody
				receipt["data"], err = json.Marshal(data)
				if err != nil {
					t.Fatal(err)
				}
				resultBody, err = json.Marshal(receipt)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = guard.Exec(f.ctx, "UPDATE app.financial_operations SET result_body=$2 WHERE id=$1", op, resultBody); err != nil {
					t.Fatal(err)
				}
				if _, err = guard.Exec(f.ctx, "UPDATE app.checkout_orders SET purchase_state=$2 WHERE id=$1", o.Order.ID, stateBody); err != nil {
					t.Fatal(err)
				}
				if _, err = guard.Exec(f.ctx, "UPDATE app.purchase_enrollments SET state='active' WHERE order_id=$1", o.Order.ID); err != nil {
					t.Fatal(err)
				}
			}
			var afterEpoch, afterRevision int64
			if err = guard.QueryRow(f.ctx, "SELECT epoch,(SELECT revision FROM app.financial_guard WHERE singleton) FROM app.recovery_barrier WHERE singleton").Scan(&afterEpoch, &afterRevision); err != nil || epoch != afterEpoch || revision != afterRevision {
				t.Fatal("fixture changed proof stamp", err)
			}
			if err = guard.Commit(f.ctx); err != nil {
				close(j.release)
				t.Fatal(err)
			}
			close(j.release)
			out := <-done
			if drift {
				if !errors.Is(out.err, live.ErrRecovery) || out.access.OrderID != "" {
					t.Fatal("unverified changed bytes admitted", out.err)
				}
			} else if out.err != nil || out.access.OrderID != o.Order.ID {
				t.Fatal("unchanged evidence denied", out.err)
			}
		})
	}
}

func TestDisposableLiveLearningOriginalQuoteAfterDispute(t *testing.T) {
	f, sa, o := learningDisputedOrder(t, true)
	s := db.NewLiveStore(f.pool, f.accounts, f.store, nil, db.LiveOptions{})
	before, err := s.ResolveLearning(f.ctx, f.session, f.request.BatchID)
	if err != nil {
		t.Fatal("original binding", err)
	}
	batch := uuid.NewString()
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.batches(id,course_id,title,starts_at,sales_open_at,sales_close_at,published,schedule_disclosure,schedule_approval_ref,policy_version_id) SELECT $1,course_id,'Unpaid second batch',starts_at,sales_open_at,sales_close_at,true,schedule_disclosure,schedule_approval_ref,policy_version_id FROM app.batches WHERE id=$2`, batch, f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	price, err := f.accounts.CatalogueChange(f.ctx, sa, catalog.Change{OperationID: uuid.NewString(), Kind: "price_create", BatchID: batch, ExpectedRevision: 1, Reason: "Local second batch price", Price: catalog.PriceVersion{TotalPaise: 11800, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "local-test"}})
	if err != nil {
		t.Fatal("confirmed price", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.batches SET price_version_id=$2 WHERE id=$1", batch, price.ResourceID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.tax_profile_versions(id,price_version_id,approval_ref,applicability_ref,total_paise,base_paise,total_tax_paise,components) SELECT $1,$2,approval_ref,applicability_ref,total_paise,base_paise,total_tax_paise,components FROM app.tax_profile_versions WHERE price_version_id=$3`, uuid.NewString(), price.ResourceID, f.request.PriceVersionID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.instructor_assignments(id,course_id,batch_id,account_id,grantor_id,starts_at,operation_id) SELECT $1,course_id,$2,account_id,grantor_id,starts_at,operation_id FROM app.instructor_assignments WHERE batch_id=$3 LIMIT 1`, uuid.NewString(), batch, f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	quote, err := f.store.CreateQuote(f.ctx, f.session, uuid.NewString(), checkout.QuoteRequest{BatchID: batch, PriceVersionID: price.ResourceID, PolicyVersionID: f.request.PolicyVersionID})
	if err != nil {
		t.Fatal("valid unpaid quote", err)
	}
	if _, err = f.pool.Exec(f.ctx, "UPDATE app.checkout_orders SET quote_id=$2,batch_id=$3 WHERE id=$1", o.Order.ID, quote.ID, batch); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(f.ctx, "UPDATE app.purchase_enrollments SET batch_id=$2 WHERE order_id=$1", o.Order.ID, batch); err != nil {
		t.Fatal(err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("pointer change altered independent journal", err)
	}
	out, err := s.ResolveLearning(f.ctx, f.session, batch)
	if !errors.Is(err, live.ErrRecovery) || out.OrderID != "" {
		t.Fatal("unpaid quote transplant admitted", err)
	}
	if _, err = f.pool.Exec(f.ctx, "UPDATE app.checkout_orders SET quote_id=$2,batch_id=$3 WHERE id=$1", o.Order.ID, o.Order.Quote.ID, f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(f.ctx, "UPDATE app.purchase_enrollments SET batch_id=$2 WHERE order_id=$1", o.Order.ID, f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	after, err := s.ResolveLearning(f.ctx, f.session, f.request.BatchID)
	if err != nil || !after.PurchaseConfirmedAt.Equal(before.PurchaseConfirmedAt) || !after.ExpiresAt.Equal(before.ExpiresAt) {
		t.Fatal("original restored binding", err)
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
