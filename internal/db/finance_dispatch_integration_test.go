package db_test

import (
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"testing"
	"time"
)

func TestDisposableDispatchReceiptAndRecovery(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	f.journal.failStage = "applied"
	claimed, err := f.store.ClaimDispatch(f.ctx, f.session, o.Order.ID)
	if claimed || !errors.Is(err, checkout.ErrPending) {
		t.Fatal("unconfirmed claim usable", claimed, err)
	}
	if _, err = f.store.AuthorizeDispatch(f.ctx, f.session, o.Order.ID); err == nil {
		t.Fatal("unconfirmed dispatch authorized")
	}
	f.journal.failStage = ""
	if err = f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
	claimed, err = f.store.ClaimDispatch(f.ctx, f.session, o.Order.ID)
	if err != nil || claimed {
		t.Fatal("recovered ambiguous claim redispatched", claimed, err)
	}
	provider := payments.ProviderOrder{ID: "order_local", Receipt: o.Receipt, Status: "created", MerchantContext: o.Snapshot.MerchantContext, Total: payments.Money{AmountPaise: o.Order.Quote.TotalPaise, Currency: "INR"}}
	if err = f.store.Associate(f.ctx, o.Order.ID, provider); err != nil {
		t.Fatal(err)
	}
	current, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || current.Order.ProviderOrderID == nil || *current.Order.ProviderOrderID != provider.ID || current.State.Financial.ProviderOrderID != provider.ID {
		t.Fatal("association missing", err)
	}
	provider.ID = "order_conflict"
	if err = f.store.Associate(f.ctx, o.Order.ID, provider); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("association replaced", err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("canonical rejection left history held", err)
	}
}

func capturedObservation(o checkout.StoredOrder) payments.VerifiedObservation {
	now := time.Now().UTC()
	money := payments.Money{AmountPaise: o.Order.Quote.TotalPaise, Currency: "INR"}
	return payments.VerifiedObservation{
		Order:         payments.ProviderOrder{ID: "order_local", Receipt: o.Receipt, Status: "paid", MerchantContext: o.Snapshot.MerchantContext, Total: money, AmountPaidPaise: money.AmountPaise},
		Payment:       payments.ProviderPayment{ID: "pay_local", OrderID: "order_local", Status: "captured", MerchantContext: o.Snapshot.MerchantContext, Total: money, Captured: true, CreatedAt: now},
		CaptureTiming: payments.CaptureEvidence{Kind: payments.ServerObserved, CapturedBy: now, Reference: "local verified fetch"},
		Refunds:       []payments.ProviderRefund{}, RefundsComplete: true, RefundsObservedAt: now,
	}
}
func (f financeFixture) associate(t *testing.T, o checkout.StoredOrder) {
	t.Helper()
	if ok, err := f.store.ClaimDispatch(f.ctx, f.session, o.Order.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	v := capturedObservation(o)
	if err := f.store.Associate(f.ctx, o.Order.ID, v.Order); err != nil {
		t.Fatal(err)
	}
}
func TestDisposableCapturedPurchaseAndDuplicate(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	f.associate(t, o)
	observation := capturedObservation(o)
	if err := f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
		t.Fatal(err)
	}
	first, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || first.State.Access.EnrollmentState != entitlements.Active || first.Order.EnrollmentState == nil {
		t.Fatal("verified purchase inactive", first.State, err)
	}
	if err = f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
		t.Fatal(err)
	}
	observation.Payment.ID = "pay_second"
	if err = f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
		t.Fatal(err)
	}
	last, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || last.State.Financial.CapturedPaymentID != "pay_local" || !last.State.Financial.PurchaseConfirmedAt.Equal(first.State.Financial.PurchaseConfirmedAt) {
		t.Fatal("duplicate changed purchase", last.State, err)
	}
	var observations, outbox, enrollments int
	if err = f.pool.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.payment_observations),(SELECT count(*) FROM app.purchase_outbox),(SELECT count(*) FROM app.purchase_enrollments)").Scan(&observations, &outbox, &enrollments); err != nil || observations != 3 || outbox != 2 || enrollments != 1 {
		t.Fatal("non-atomic purchase effects", observations, outbox, enrollments, err)
	}
}
func TestDisposableCaptureReceiptBlocksAccessAndSuccessor(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	f.associate(t, o)
	f.journal.failStage = "applied"
	if err := f.store.Observe(f.ctx, o.Order.ID, capturedObservation(o)); !errors.Is(err, checkout.ErrPending) {
		t.Fatal("unconfirmed capture acknowledged", err)
	}
	current, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || current.Order.EnrollmentState != nil || current.Confirmed {
		t.Fatal("unconfirmed access exposed", current.Order, err)
	}
	if err = f.store.Observe(f.ctx, o.Order.ID, capturedObservation(o)); err == nil {
		t.Fatal("successor consumed pending facts")
	}
	f.journal.failStage = ""
	if err = f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
	current, err = f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || current.Order.EnrollmentState == nil || *current.Order.EnrollmentState != "active" {
		t.Fatal("confirmed purchase absent", err)
	}
}
func TestDisposableTimelyCaptureSurvivesNormalClassProgress(t *testing.T) {
	f := newFinanceFixture(t)
	start := time.Now().UTC().Add(3 * time.Second)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.batches SET starts_at=$2,sales_close_at=$2 WHERE id=$1", f.request.BatchID, start); err != nil {
		t.Fatal(err)
	}
	o := f.order(t)
	f.associate(t, o)
	observation := capturedObservation(o)
	observation.RefundsComplete = false
	if err := f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
		t.Fatal(err)
	}
	first, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || !first.State.Financial.Captured || first.State.Access.AdmissionHeld {
		t.Fatal("transient refund evidence latched", first.State, err)
	}
	timer := time.NewTimer(time.Until(start.Add(20 * time.Millisecond)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.batches SET has_held_classes=true WHERE id=$1", f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	observation = capturedObservation(o)
	if err = f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
		t.Fatal(err)
	}
	last, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || last.State.Access.EnrollmentState != entitlements.Active || last.State.Access.AdmissionHeld || !first.State.Financial.PurchaseConfirmedAt.Equal(last.State.Financial.PurchaseConfirmedAt) {
		t.Fatal("normal progress changed admission", last.State, err)
	}
}

func TestDisposableLateCaptureHoldSurvivesImprovedEvidence(t *testing.T) {
	f := newFinanceFixture(t)
	start := time.Now().UTC().Add(2 * time.Second)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.batches SET starts_at=$2,sales_close_at=$2 WHERE id=$1", f.request.BatchID, start); err != nil {
		t.Fatal(err)
	}
	o := f.order(t)
	f.associate(t, o)
	earlier := time.Now().UTC()
	timer := time.NewTimer(time.Until(start.Add(20 * time.Millisecond)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	observation := capturedObservation(o)
	if err := f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
		t.Fatal(err)
	}
	first, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || !first.State.Access.AdmissionHeld || first.State.Access.EnrollmentState != entitlements.PendingAdmission {
		t.Fatal("late capture not held", first.State, err)
	}
	observation.CaptureTiming.CapturedBy = earlier
	if err = f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
		t.Fatal(err)
	}
	last, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || !last.State.Access.AdmissionHeld || last.State.Access.EnrollmentState != entitlements.PendingAdmission || !last.State.Financial.PurchaseConfirmedAt.Equal(first.State.Financial.PurchaseConfirmedAt) {
		t.Fatal("ordinary reconciliation released hold", last.State, err)
	}
}
func TestDisposableDispatchRequiresFreshAuthority(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	claimed, err := f.store.ClaimDispatch(f.ctx, f.session, o.Order.ID)
	if err != nil || !claimed {
		t.Fatal("live claim", claimed, err)
	}
	if _, err = f.store.AuthorizeDispatch(f.ctx, f.session, o.Order.ID); err != nil {
		t.Fatal("live authorization", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.AuthorizeDispatch(f.ctx, f.session, o.Order.ID); err == nil {
		t.Fatal("blocked account dispatched")
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=false WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET epoch=epoch+1"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.AuthorizeDispatch(f.ctx, f.session, o.Order.ID); err == nil {
		t.Fatal("restored epoch dispatched")
	}
}
