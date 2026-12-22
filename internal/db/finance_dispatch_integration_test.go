package db_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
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
func (f financeFixture) editPublishedBatch(t *testing.T, staff identity.Session, id string, edit func(*catalog.StaffBatch)) {
	t.Helper()
	for _, step := range []struct {
		kind      string
		published bool
	}{{"batch_publication", false}, {"batch_edit", false}, {"batch_publication", true}} {
		batch, err := f.accounts.CatalogueBatch(f.ctx, staff, id)
		if err != nil {
			t.Fatal(err)
		}
		if step.kind == "batch_edit" {
			edit(&batch)
		}
		if _, err = f.accounts.CatalogueChange(f.ctx, staff, catalog.Change{OperationID: uuid.NewString(), Kind: step.kind, CourseID: batch.CourseID, BatchID: id, ExpectedRevision: batch.Revision, Batch: batch, Published: step.published, Reason: "Local offer revision"}); err != nil {
			t.Fatal("fixture batch revision", step.kind, err)
		}
	}
}

func financeCaptureCutoff(t *testing.T, f financeFixture, delay time.Duration) time.Time {
	t.Helper()
	staff := f.actor(t, "super_admin")
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	var cutoff time.Time
	f.editPublishedBatch(t, staff, f.request.BatchID, func(batch *catalog.StaffBatch) {
		cutoff = time.Now().UTC().Add(delay).Truncate(time.Microsecond)
		batch.SalesCloseAt = cutoff
	})
	return cutoff
}

func TestDisposableTimelyCaptureSurvivesNormalClassProgress(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
		held   bool
	}{{"class_started", time.Minute, false}, {"early_held_class", -time.Minute, true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinanceFixture(t)
			cutoff := financeCaptureCutoff(t, f, 3*time.Second)
			o := f.order(t)
			if !o.Order.Quote.ExpiresAt.Equal(cutoff) || !o.Order.Quote.SalesCloseAt.Equal(cutoff) {
				t.Fatal("quote did not retain capture cutoff")
			}
			f.associate(t, o)
			observation := capturedObservation(o)
			if !observation.CaptureTiming.CapturedBy.Before(cutoff) {
				t.Fatal("capture evidence was not before cutoff")
			}
			observation.RefundsComplete = false
			if err := f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
				t.Fatal(err)
			}
			first, err := f.store.Order(f.ctx, f.session, o.Order.ID)
			if err != nil || !first.State.Financial.Captured || first.State.Access.AdmissionHeld {
				t.Fatal("transient refund evidence latched", first.State, err)
			}
			timer := time.NewTimer(time.Until(cutoff.Add(20 * time.Millisecond)))
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-f.ctx.Done():
				t.Fatal(f.ctx.Err())
			}
			clock := db.NewPaymentObservationClockForTest(t, f.store)
			if err = clock.AdvanceTo(o.Order.Quote.FirstClassAt.Add(tc.offset)); err != nil {
				t.Fatal(err)
			}
			t.Log("controlled observation decision time", clock.Now())
			if _, err = f.owner.Exec(f.ctx, "UPDATE app.batches SET has_held_classes=true WHERE id=$1", f.request.BatchID); err != nil {
				t.Fatal(err)
			}
			observation.RefundsComplete = true
			observation.RefundsObservedAt = clock.Now()
			if err = f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
				t.Fatal(err)
			}
			last, err := f.store.Order(f.ctx, f.session, o.Order.ID)
			wantState := entitlements.Active
			if tc.held {
				wantState = entitlements.PendingAdmission
			}
			if err != nil || last.State.Access.EnrollmentState != wantState || last.State.Access.AdmissionHeld != tc.held || !first.State.Financial.PurchaseConfirmedAt.Equal(last.State.Financial.PurchaseConfirmedAt) {
				t.Fatal("class progress admission", last.State, err)
			}
			if !reflect.DeepEqual(first.Snapshot, last.Snapshot) || first.SnapshotHash != last.SnapshotHash {
				t.Fatal("class progress changed original quote")
			}
			rows, err := f.owner.Query(f.ctx, "SELECT observation FROM app.payment_observations WHERE order_id=$1", o.Order.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			count := 0
			for rows.Next() {
				var raw []byte
				if err = rows.Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var recorded payments.VerifiedObservation
				if err = json.Unmarshal(raw, &recorded); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(recorded.CaptureTiming, observation.CaptureTiming) || !recorded.Payment.CreatedAt.Equal(observation.Payment.CreatedAt) {
					t.Fatal("class progress changed original capture evidence")
				}
				count++
			}
			if err = rows.Err(); err != nil || count != 2 {
				t.Fatal("capture observation history", count, err)
			}
		})
	}
}

func TestDisposableLateCaptureHoldSurvivesImprovedEvidence(t *testing.T) {
	f := newFinanceFixture(t)
	cutoff := financeCaptureCutoff(t, f, 2*time.Second)
	o := f.order(t)
	if !o.Order.Quote.ExpiresAt.Equal(cutoff) || !o.Order.Quote.SalesCloseAt.Equal(cutoff) {
		t.Fatal("quote did not retain capture cutoff")
	}
	f.associate(t, o)
	earlier := time.Now().UTC()
	if !earlier.Before(cutoff) {
		t.Fatal("improved capture evidence was not before cutoff")
	}
	timer := time.NewTimer(time.Until(cutoff.Add(20 * time.Millisecond)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	observation := capturedObservation(o)
	if observation.CaptureTiming.CapturedBy.Before(cutoff) {
		t.Fatal("late capture evidence was before cutoff")
	}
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
