package db_test

import (
	"encoding/json"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func TestDisposableReportRequestMerchantBinding(t *testing.T) {
	f, sa := reportFixture(t)
	id := requestReport(t, f, sa)
	other := db.NewPaymentStore(f.pool, f.accounts, f.journal, db.PaymentOptions{MerchantContext: "acc_other:test", KeyID: "local", MaximumPaise: 1000000})
	if _, err := other.RequestReconciliation(f.ctx, sa, id, finance.ReconciliationRequest{Date: "2027-01-01"}); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("same key crossed merchant context", err)
	}
	var body []byte
	if err := f.pool.QueryRow(f.ctx, "SELECT intent_body FROM app.financial_operations WHERE id=$1", id).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var intent struct {
		Request struct {
			Merchant string `json:"merchant_context"`
		} `json:"request"`
	}
	if json.Unmarshal(body, &intent) != nil || intent.Request.Merchant != "acc_test:test" {
		t.Fatal("merchant absent from independent request")
	}
}

func TestDisposableReportConfirmedBindingInRecoveryReceipt(t *testing.T) {
	f, sa := reportFixture(t)
	order := f.captured(t)
	id := requestReport(t, f, sa)
	c := reportCollection()
	c.Disputes[0].PaymentID = "pay_local"
	c.Disputes[0].Total = payments.Money{AmountPaise: order.Order.Quote.TotalPaise, Currency: "INR"}
	if err := f.store.RecordReconciliation(f.ctx, id, c); err != nil {
		t.Fatal(err)
	}
	page, err := f.store.Disputes(f.ctx, sa, 10, "")
	if err != nil || len(page.Disputes) != 1 {
		t.Fatal(page, err)
	}
	d := page.Disputes[0]
	if d.OrderID == nil || *d.OrderID != order.Order.ID || !d.Evidence.PurchaseConsent {
		t.Fatal("confirmed binding/consent missing", d)
	}
	var body []byte
	if err = f.pool.QueryRow(f.ctx, "SELECT result_body FROM app.financial_operations WHERE kind='report_result'").Scan(&body); err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		Data struct {
			Bindings []struct {
				DisputeID       string  `json:"dispute_id"`
				OrderID         *string `json:"order_id"`
				PurchaseConsent bool    `json:"purchase_consent"`
			} `json:"bindings"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &receipt) != nil || len(receipt.Data.Bindings) != 1 || receipt.Data.Bindings[0].DisputeID != d.ID || receipt.Data.Bindings[0].OrderID == nil || *receipt.Data.Bindings[0].OrderID != order.Order.ID || !receipt.Data.Bindings[0].PurchaseConsent {
		t.Fatal("recovery lacks binding snapshot")
	}
}

func TestDisposableReportRequestAbortAndConcurrentKeys(t *testing.T) {
	f, sa := reportFixture(t)
	id := uuid.NewString()
	in := finance.ReconciliationRequest{Date: "2027-01-01"}
	f.journal.failStage = "intent"
	if _, err := f.store.RequestReconciliation(f.ctx, sa, id, in); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	f.journal.failStage = ""
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
	view, err := f.store.Reconciliation(f.ctx, sa, in.Date)
	if err != nil || !view.AllowedActions.Reconcile || view.Status != "held" {
		t.Fatal("abort cannot recover explicitly", view, err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() { _, err := f.store.RequestReconciliation(f.ctx, sa, uuid.NewString(), in); results <- err })
	}
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatal("concurrent reservation winners", success)
	}
	var n int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_reports").Scan(&n); err != nil || n != 1 {
		t.Fatal("multiple work rows", n, err)
	}
}

func TestDisposableReportResultRejectionAllowsExplicitRecovery(t *testing.T) {
	f, sa := reportFixture(t)
	id := requestReport(t, f, sa)
	f.journal.hook = func(e recovery.Evidence) {
		if e.Kind == "report_result" && e.Stage == "intent" {
			f.journal.hook = nil
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", sa.Account.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.store.RecordReconciliation(f.ctx, id, reportCollection()); err == nil {
		t.Fatal("authority change ignored")
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='super_admin' WHERE id=$1", sa.Account.ID); err != nil {
		t.Fatal(err)
	}
	view, err := f.store.Reconciliation(f.ctx, sa, "2027-01-01")
	if err != nil || !view.AllowedActions.Reconcile || view.Status != "held" || view.OperationStatus != "confirmed" {
		t.Fatal("terminal result looks in-flight", view, err)
	}
	if _, err = f.store.RequestReconciliation(f.ctx, sa, uuid.NewString(), finance.ReconciliationRequest{Date: view.Date}); err != nil {
		t.Fatal(err)
	}
}

func reportFixture(t *testing.T) (financeFixture, identity.Session) {
	t.Helper()
	f := newFinanceFixture(t)
	sa := f.actor(t, "super_admin")
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	return f, sa
}
func reportCollection() finance.ReportCollection {
	from, to, _ := finance.ReportBounds("2027-01-01")
	c := finance.ReportCollection{MerchantContext: "acc_test:test", Date: "2027-01-01", From: from, To: to, ObservedAt: time.Now().UTC(), Complete: true, Exceptions: []finance.ReportException{{Code: "provider_window_unverified"}}, Disputes: []payments.ProviderDispute{}, Settlements: []payments.ProviderSettlement{}, Rows: []payments.ProviderSettlementRecon{}}
	c.Disputes = append(c.Disputes, payments.ProviderDispute{ID: "disp_local", PaymentID: "pay_unbound", MerchantContext: c.MerchantContext, Status: "open", Phase: "chargeback", ReasonCode: "local", Total: payments.Money{AmountPaise: math.MaxInt64, Currency: "USD"}, CreatedAt: from})
	c.Settlements = append(c.Settlements, payments.ProviderSettlement{ID: "setl_local", MerchantContext: c.MerchantContext, Status: "processed", AmountPaise: math.MaxInt64, FeesPaise: 12, FeeTaxPaise: 3, CreatedAt: from})
	row := payments.ProviderSettlementRecon{MerchantContext: c.MerchantContext, EntityID: "pay_same", Type: "payment", Currency: "USD", AmountPaise: 7, CreditPaise: 7, CreatedAt: from, SourceSHA256: [32]byte{1}}
	c.Rows = []payments.ProviderSettlementRecon{row, row}
	return c
}
func requestReport(t *testing.T, f financeFixture, sa identity.Session) string {
	t.Helper()
	id := uuid.NewString()
	op, err := f.store.RequestReconciliation(f.ctx, sa, id, finance.ReconciliationRequest{Date: "2027-01-01"})
	if err != nil || op.Status != "confirmed" || op.ResourceID == nil || *op.ResourceID != id {
		t.Fatal("request", op, err)
	}
	return id
}
func TestDisposableReportRequestAndImmutableResult(t *testing.T) {
	f, sa := reportFixture(t)
	id := requestReport(t, f, sa)
	op, err := f.store.RequestReconciliation(f.ctx, sa, id, finance.ReconciliationRequest{Date: "2027-01-01"})
	if err != nil || op.Status != "confirmed" {
		t.Fatal("same-key replay", op, err)
	}
	if _, err = f.store.RequestReconciliation(f.ctx, sa, id, finance.ReconciliationRequest{Date: "2027-01-02"}); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("changed payload", err)
	}
	if _, err = f.store.RequestReconciliation(f.ctx, sa, uuid.NewString(), finance.ReconciliationRequest{Date: "2027-01-01"}); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("replacement pending request", err)
	}
	work, err := f.store.LoadReconciliationWork(f.ctx, id)
	if err != nil || work.ID != id || work.Date != "2027-01-01" {
		t.Fatal(work, err)
	}
	pending, err := f.store.PendingReconciliations(f.ctx, 10)
	if err != nil || len(pending) != 1 || pending[0] != id {
		t.Fatal(pending, err)
	}
	c := reportCollection()
	for range 2 {
		if err = f.store.RecordReconciliation(f.ctx, id, c); err != nil {
			t.Fatal("record/replay", err)
		}
	}
	view, err := f.store.Reconciliation(f.ctx, sa, c.Date)
	if err != nil || view.Status != "held" || view.OperationStatus != "confirmed" || view.ObservedAt == nil || !view.AllowedActions.Reconcile || len(view.Exceptions) < 1 {
		t.Fatal("held projection", view, err)
	}
	if pending, err = f.store.PendingReconciliations(f.ctx, 10); err != nil || len(pending) != 0 {
		t.Fatal("completed local work redispatched", pending, err)
	}
	c.ObservedAt = c.ObservedAt.Add(time.Second)
	if err = f.store.RecordReconciliation(f.ctx, id, c); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("different result replaced terminal request", err)
	}
	var n int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_report_observations").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_report_rows").Scan(&n); err != nil || n != 2 {
		t.Fatal("row identity lost", n, err)
	}
	for _, table := range []string{"finance_report_requests", "finance_report_observations", "finance_report_rows", "finance_dispute_reviews"} {
		if _, err = f.pool.Exec(f.ctx, "UPDATE app."+table+" SET created_at=created_at"); err == nil {
			t.Fatal("mutable raw evidence", table)
		}
		if _, err = f.pool.Exec(f.ctx, "DELETE FROM app."+table); err == nil {
			t.Fatal("deletable evidence", table)
		}
		var rls bool
		if err = f.owner.QueryRow(f.ctx, "SELECT relrowsecurity FROM pg_class WHERE oid=$1::regclass", "app."+table).Scan(&rls); err != nil || !rls {
			t.Fatal("missing RLS", table, err)
		}
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
}
func TestDisposableReportPendingReceipts(t *testing.T) {
	for _, phase := range []string{"request", "result"} {
		for _, stage := range []string{"intent", "applied"} {
			t.Run(phase+"_"+stage, func(t *testing.T) {
				f, sa := reportFixture(t)
				id := uuid.NewString()
				c := reportCollection()
				if phase == "result" {
					id = requestReport(t, f, sa)
				}
				f.journal.failStage = stage
				var err error
				if phase == "request" {
					_, err = f.store.RequestReconciliation(f.ctx, sa, id, finance.ReconciliationRequest{Date: c.Date})
				} else {
					err = f.store.RecordReconciliation(f.ctx, id, c)
				}
				if !errors.Is(err, checkout.ErrPending) {
					t.Fatal("receipt failure", err)
				}
				view, err := f.store.Reconciliation(f.ctx, sa, c.Date)
				if err != nil || view.LastOperationID == nil || view.OperationStatus != "pending" || view.Status != "pending" || view.AllowedActions.Reconcile {
					t.Fatal("pending association", view, err)
				}
				if _, err = f.store.RequestReconciliation(f.ctx, sa, uuid.NewString(), finance.ReconciliationRequest{Date: c.Date}); err == nil {
					t.Fatal("pending replacement")
				}
				if _, err = f.store.LoadReconciliationWork(f.ctx, id); err == nil {
					t.Fatal("pending history dispatched work")
				}
				f.journal.failStage = ""
				if phase == "request" {
					_, err = f.store.RequestReconciliation(f.ctx, sa, id, finance.ReconciliationRequest{Date: c.Date})
				} else {
					err = f.store.RecordReconciliation(f.ctx, id, c)
				}
				if err != nil {
					t.Fatal("original recovery", err)
				}
			})
		}
	}
}
func TestDisposableReportCurrentBackgroundAuthority(t *testing.T) {
	for _, mode := range []string{"role", "blocked", "provider_stale", "reset", "expired_browser"} {
		t.Run(mode, func(t *testing.T) {
			f, sa := reportFixture(t)
			id := requestReport(t, f, sa)
			var query string
			var args []any
			switch mode {
			case "role":
				query = "UPDATE app.accounts SET role='admin' WHERE id=$1"
				args = []any{sa.Account.ID}
			case "blocked":
				query = "UPDATE app.accounts SET blocked=true WHERE id=$1"
				args = []any{sa.Account.ID}
			case "provider_stale":
				query = "UPDATE app.identity_security SET checked_at=clock_timestamp()-interval '6 minutes' WHERE issuer=$1 AND subject=$2"
				args = []any{sa.Key.Issuer, sa.Key.Subject}
			case "reset":
				query = "UPDATE app.identity_security SET password_reset='changed' WHERE issuer=$1 AND subject=$2"
				args = []any{sa.Key.Issuer, sa.Key.Subject}
			case "expired_browser":
				query = "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1"
				args = []any{sa.ID}
			}
			if _, err := f.owner.Exec(f.ctx, query, args...); err != nil {
				t.Fatal(err)
			}
			_, loadErr := f.store.LoadReconciliationWork(f.ctx, id)
			recordErr := f.store.RecordReconciliation(f.ctx, id, reportCollection())
			if mode == "expired_browser" {
				if loadErr != nil || recordErr != nil {
					t.Fatal("job tied to browser expiry", loadErr, recordErr)
				}
			} else if loadErr == nil || recordErr == nil {
				t.Fatal("authority loss accepted", loadErr, recordErr)
			}
		})
	}
}
func TestDisposableReportAuthorityAfterJournalWait(t *testing.T) {
	f, sa := reportFixture(t)
	id := requestReport(t, f, sa)
	f.journal.hook = func(e recovery.Evidence) {
		if e.Kind == "report_result" && e.Stage == "intent" {
			f.journal.hook = nil
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", sa.Account.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.store.RecordReconciliation(f.ctx, id, reportCollection()); err == nil {
		t.Fatal("late role change ignored")
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_report_observations").Scan(&n); err != nil || n != 0 {
		t.Fatal("unauthorized result", n, err)
	}
}
