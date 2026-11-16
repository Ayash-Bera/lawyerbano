package db_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
)

func TestDisposableDuplicateReviewSurvivesWinningPaymentReplay(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	f.associate(t, o)
	first := capturedObservation(o)
	duplicate := first
	duplicate.Payment.ID = "pay_duplicate"
	for _, observation := range []int{0, 1, 0, 1, 0} {
		v := first
		if observation == 1 {
			v = duplicate
		}
		if err := f.store.Observe(f.ctx, o.Order.ID, v); err != nil {
			t.Fatal(err)
		}
	}
	current, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(current.Order.ReviewReasons, "duplicate_purchase") || current.Order.ReconciliationState != "review_required" {
		t.Fatal("ordinary replay erased duplicate review", current.Order.ReviewReasons, current.Order.ReconciliationState)
	}
	if current.State.Financial.CapturedPaymentID != first.Payment.ID || current.State.Access.EnrollmentState != entitlements.Active {
		t.Fatal("duplicate changed canonical purchase", current.State)
	}
	var raw []byte
	if err = f.pool.QueryRow(f.ctx, `SELECT f.result_body FROM app.checkout_orders o JOIN app.financial_operations f ON f.id=o.change_operation_id WHERE o.id=$1`, o.Order.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Data struct {
			ReviewCases []struct {
				ID, PaymentID, WinningPaymentID, ObservationID string
				OpenedAt                                       time.Time
			} `json:"review_cases"`
		} `json:"data"`
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Data.ReviewCases) != 1 {
		t.Fatal("duplicate facts missing or duplicated in evidence", string(raw))
	}
	c := result.Data.ReviewCases[0]
	if c.PaymentID != duplicate.Payment.ID || c.WinningPaymentID != first.Payment.ID || c.ID == "" || c.ObservationID == "" || c.OpenedAt.IsZero() {
		t.Fatal("incomplete durable review facts", c)
	}
}

func TestDisposableOlderUncapturedAttemptsDoNotReplaceCanonicalReview(t *testing.T) {
	for _, status := range []string{"failed", "authorized"} {
		for _, capturedFirst := range []bool{false, true} {
			t.Run(status+"/"+map[bool]string{false: "before", true: "after"}[capturedFirst], func(t *testing.T) {
				f := newFinanceFixture(t)
				o := f.order(t)
				f.associate(t, o)
				captured := capturedObservation(o)
				older := captured
				older.Payment.ID, older.Payment.Status, older.Payment.Captured = "pay_older", status, false
				observations := []bool{false, true}
				if capturedFirst {
					observations = []bool{true, false}
				}
				for _, isCapture := range observations {
					v := older
					if isCapture {
						v = captured
					}
					if err := f.store.Observe(f.ctx, o.Order.ID, v); err != nil {
						t.Fatal(err)
					}
				}
				current, err := f.store.Order(f.ctx, f.session, o.Order.ID)
				if err != nil {
					t.Fatal(err)
				}
				if len(current.Order.ReviewReasons) != 0 || current.Order.Status != "paid" || current.Order.PaymentStatus != "captured" || current.State.Access.EnrollmentState != entitlements.Active {
					t.Fatal("attempt order changed canonical result", current.Order)
				}
			})
		}
	}
}

func TestDisposablePurchaseClockFollowsDatabaseLockWait(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	f.associate(t, o)
	lock, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(f.ctx)
	if _, err = lock.Exec(f.ctx, "SELECT id FROM app.checkout_orders WHERE id=$1 FOR UPDATE", o.Order.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	observation := capturedObservation(o)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	go func() { done <- f.store.Observe(ctx, o.Order.ID, observation) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var waiting bool
		if _, err = lock.Exec(f.ctx, "SELECT pg_stat_clear_snapshot()"); err != nil {
			t.Fatal(err)
		}
		if err = lock.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("observation never waited for resource lock")
		}
		select {
		case err := <-done:
			t.Fatal("observation completed while locked", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	var releasedAt time.Time
	if err = lock.QueryRow(f.ctx, "SELECT clock_timestamp()").Scan(&releasedAt); err != nil {
		t.Fatal(err)
	}
	if err = lock.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	var decisionAt, storedAt, enrollmentAt, effectAt time.Time
	err = f.pool.QueryRow(f.ctx, `SELECT (convert_from(f.result_body,'UTF8')::jsonb->'data'->>'decision_at')::timestamptz, (convert_from(o.purchase_state,'UTF8')::jsonb->'Financial'->>'PurchaseConfirmedAt')::timestamptz,e.purchase_confirmed_at,(convert_from(p.payload,'UTF8')::jsonb->'state'->'Financial'->>'PurchaseConfirmedAt')::timestamptz FROM app.checkout_orders o JOIN app.financial_operations f ON f.id=o.change_operation_id JOIN app.purchase_enrollments e ON e.order_id=o.id JOIN app.purchase_outbox p ON p.order_id=o.id AND p.kind='invoice' WHERE o.id=$1`, o.Order.ID).Scan(&decisionAt, &storedAt, &enrollmentAt, &effectAt)
	if err != nil {
		t.Fatal("database decision clock absent from committed evidence", err)
	}
	if decisionAt.Before(releasedAt) || !storedAt.Equal(decisionAt) || !enrollmentAt.Equal(decisionAt) || !effectAt.Equal(decisionAt) {
		t.Fatal("purchase clocks disagree or predate lock release", releasedAt, decisionAt, storedAt, enrollmentAt, effectAt)
	}
	if err = f.store.Observe(f.ctx, o.Order.ID, observation); err != nil {
		t.Fatal(err)
	}
	current, err := f.store.Order(f.ctx, f.session, o.Order.ID)
	if err != nil || !current.State.Financial.PurchaseConfirmedAt.Equal(storedAt) {
		t.Fatal("repeat changed first purchase time", err)
	}
}
