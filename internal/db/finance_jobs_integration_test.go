package db_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func TestDisposableStaleDeliveryCannotArchiveReplacement(t *testing.T) {
	f := newFinanceFixture(t)
	queue := db.NewStore(f.pool, nil)
	if err := queue.EnqueueCleanup(f.ctx); err != nil {
		t.Fatal(err)
	}
	old, err := queue.Next(f.ctx)
	if err != nil || old == nil {
		t.Fatal(old, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", old.ID); err != nil {
		t.Fatal(err)
	}
	current, err := queue.Next(f.ctx)
	if err != nil || current == nil || current.ID != old.ID || current.ReadCount != old.ReadCount+1 {
		t.Fatal("redelivery missing", current, err)
	}
	if err = queue.Archive(f.ctx, *old); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("old delivery archived new owner", err)
	}
}

func TestDisposableDeliveryExpiryDuringResultLockWaitRollsBack(t *testing.T) {
	f := newFinanceFixture(t)
	v := payments.VerifiedWebhook{AccountID: "acc_test", Type: "payment.captured", BodySHA256: sha256.Sum256([]byte("lock wait"))}
	if _, err := f.store.Intake(f.ctx, "evt_wait", v); err != nil {
		t.Fatal(err)
	}
	queue := db.NewStore(f.pool, nil)
	msg, err := queue.Next(f.ctx)
	if err != nil || msg == nil {
		t.Fatal(msg, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()+interval '2 seconds' WHERE msg_id=$1", msg.ID); err != nil {
		t.Fatal(err)
	}
	deliveryCtx, err := f.store.BeginPaymentDelivery(f.ctx, *msg)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(f.ctx)
	if _, err = lock.Exec(f.ctx, "SELECT id FROM app.payment_events WHERE id=$1 FOR UPDATE", msg.OperationKey); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(deliveryCtx)
	defer cancel()
	go func() { done <- f.store.CompleteEvent(ctx, msg.OperationKey) }()
	deadline := time.Now().Add(time.Second)
	for {
		if _, err = lock.Exec(f.ctx, "SELECT pg_stat_clear_snapshot()"); err != nil {
			t.Fatal(err)
		}
		var waiting bool
		if err = lock.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("completion did not reach the result lock")
		}
		select {
		case err := <-done:
			t.Fatal("completion ended before lock release", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err = lock.Exec(f.ctx, "SELECT pg_sleep(2.05)"); err != nil {
		t.Fatal(err)
	}
	if err = lock.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("expired delivery committed after lock wait", err)
	}
	var processed bool
	if err = f.pool.QueryRow(f.ctx, "SELECT processed_at IS NOT NULL FROM app.payment_events WHERE id=$1", msg.OperationKey).Scan(&processed); err != nil || processed {
		t.Fatal("expired completion persisted", processed, err)
	}
	if err = queue.Archive(f.ctx, *msg); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("expired delivery archived", err)
	}
	current, err := queue.Next(f.ctx)
	if err != nil || current == nil || current.ReadCount != msg.ReadCount+1 {
		t.Fatal(current, err)
	}
	currentCtx, err := f.store.BeginPaymentDelivery(f.ctx, *current)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.CompleteEvent(currentCtx, current.OperationKey); err != nil {
		t.Fatal(err)
	}
	if err = f.store.CompletePaymentDelivery(currentCtx); err != nil {
		t.Fatal(err)
	}
	if err = queue.Archive(f.ctx, *current); err != nil {
		t.Fatal(err)
	}
}

type refundReadProvider struct {
	checkout.Provider
	observation payments.VerifiedObservation
	refund      payments.ProviderRefund
	reads       int
}

func (p *refundReadProvider) FetchOrder(context.Context, string) (payments.ProviderOrder, error) {
	p.reads++
	return p.observation.Order, nil
}
func (p *refundReadProvider) ListOrderPayments(context.Context, string, payments.PageQuery) (payments.PaymentPage, error) {
	return payments.PaymentPage{Items: []payments.ProviderPayment{p.observation.Payment}, Complete: true}, nil
}
func (p *refundReadProvider) ListPaymentRefunds(context.Context, string, payments.PageQuery) (payments.RefundPage, error) {
	items := []payments.ProviderRefund{}
	if p.refund.ID != "" {
		items = append(items, p.refund)
	}
	return payments.RefundPage{Items: items, Complete: true}, nil
}

func TestDisposablePaymentDeliveryFencesResultsAndCompletion(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	f.associate(t, o)
	observation := capturedObservation(o)
	v := payments.VerifiedWebhook{AccountID: "acc_test", Type: "payment.captured", Payment: &observation.Payment, BodySHA256: sha256.Sum256([]byte("delivery fixture"))}
	if _, err := f.store.Intake(f.ctx, "evt_delivery", v); err != nil {
		t.Fatal(err)
	}
	queue := db.NewStore(f.pool, nil)
	old, err := queue.Next(f.ctx)
	if err != nil || old == nil {
		t.Fatal(old, err)
	}
	oldCtx, err := f.store.BeginPaymentDelivery(f.ctx, *old)
	if err != nil {
		t.Fatal(err)
	}
	var currentCtx context.Context
	var current *jobs.Message
	f.journal.hook = func(e recovery.Evidence) {
		if e.Stage != "intent" || e.Kind != "payment_observe" {
			return
		}
		if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", old.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.BeginPaymentDelivery(f.ctx, *old); !errors.Is(err, db.ErrStaleAttempt) {
			t.Fatal("expired delivery reclaimed before redelivery", err)
		}
		current, err = queue.Next(f.ctx)
		if err != nil || current == nil || current.ID != old.ID || current.ReadCount != old.ReadCount+1 {
			t.Fatal(current, err)
		}
		currentCtx, err = f.store.BeginPaymentDelivery(f.ctx, *current)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err = f.store.Observe(oldCtx, o.Order.ID, observation); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("old delivery committed financial result", err)
	}
	f.journal.hook = nil
	if currentCtx == nil {
		t.Fatal("replacement delivery missing")
	}
	if _, err = f.store.BeginPaymentDelivery(f.ctx, *old); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("paused old worker claimed new lease", err)
	}
	if err = f.store.CompleteEvent(oldCtx, old.OperationKey); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("old delivery completed event", err)
	}
	if err = f.store.CompletePaymentDelivery(oldCtx); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("old delivery completed attempt", err)
	}
	if err = queue.Archive(f.ctx, *old); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("old delivery archived current job", err)
	}
	if err = queue.Fail(f.ctx, *old, "handler_failed", true); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("old delivery exhausted current job", err)
	}
	var observations, outbox int
	var processed bool
	if err = f.pool.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.payment_observations),(SELECT count(*) FROM app.purchase_outbox),(SELECT processed_at IS NOT NULL FROM app.payment_events WHERE id=$1)", old.OperationKey).Scan(&observations, &outbox, &processed); err != nil || observations != 0 || outbox != 0 || processed {
		t.Fatal("stale result persisted", observations, outbox, processed, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE state='prepared'"); err != nil {
		t.Fatal(err)
	}
	if err = f.store.ReconcileFinancial(currentCtx); err != nil {
		t.Fatal("unapplied stale intent not settled", err)
	}
	id, err := f.store.EventOrder(currentCtx, current.OperationKey)
	if err != nil || id != o.Order.ID {
		t.Fatal(id, err)
	}
	provider := &refundReadProvider{observation: observation}
	if err = checkout.NewService(f.store, provider).Reconcile(currentCtx, id); err != nil {
		t.Fatal("current delivery denied", err)
	}
	if err = f.store.CompleteEvent(currentCtx, current.OperationKey); err != nil {
		t.Fatal(err)
	}
	if err = queue.Archive(f.ctx, *current); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("unfinished attempt archived", err)
	}
	if err = f.store.CompletePaymentDelivery(currentCtx); err != nil {
		t.Fatal(err)
	}
	if err = queue.Archive(f.ctx, *current); err != nil {
		t.Fatal(err)
	}
	if err = f.store.QueueReconciliation(f.ctx, f.session, id, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	next, err := queue.Next(f.ctx)
	if err != nil || next == nil || next.ID == current.ID {
		t.Fatal("later reconciliation missing", next, err)
	}
	nextCtx, err := f.store.BeginPaymentDelivery(f.ctx, *next)
	if err != nil {
		t.Fatal("completed old attempt blocked later reconciliation", err)
	}
	if err = checkout.NewService(f.store, provider).Reconcile(nextCtx, id); err != nil {
		t.Fatal(err)
	}
	if err = f.store.CompletePaymentDelivery(nextCtx); err != nil {
		t.Fatal(err)
	}
	if err = queue.Archive(f.ctx, *next); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableRefundOnlyEventUsesConfirmedPaymentBinding(t *testing.T) {
	for _, name := range []string{"processed", "unknown payment", "unconfirmed payment", "wrong order", "wrong merchant"} {
		t.Run(name, func(t *testing.T) {
			f := newFinanceFixture(t)
			o := f.order(t)
			f.associate(t, o)
			observation := capturedObservation(o)
			if name == "unconfirmed payment" {
				f.journal.failStage = "applied"
			}
			err := f.store.Observe(f.ctx, o.Order.ID, observation)
			if err != nil && !(name == "unconfirmed payment" && errors.Is(err, checkout.ErrPending)) {
				t.Fatal(err)
			}
			refund := payments.ProviderRefund{ID: "rfnd_local", PaymentID: observation.Payment.ID, Status: "processed", Total: observation.Payment.Total}
			v := payments.VerifiedWebhook{AccountID: "acc_test", Type: "refund.processed", Refund: &refund, BodySHA256: sha256.Sum256([]byte(name))}
			if name == "unknown payment" {
				refund.PaymentID = "pay_unknown"
			}
			if name == "wrong order" {
				v.Order = &payments.ProviderOrder{ID: "order_other"}
			}
			if name == "wrong merchant" {
				v.AccountID = "acc_other"
			}
			key := uuid.NewString()
			_, err = f.store.Intake(f.ctx, key, v)
			if name == "wrong merchant" {
				if !errors.Is(err, checkout.ErrValidation) {
					t.Fatal("cross-merchant intake", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var eventID string
			if err = f.pool.QueryRow(f.ctx, "SELECT id FROM app.payment_events WHERE event_id=$1", key).Scan(&eventID); err != nil {
				t.Fatal(err)
			}
			id, err := f.store.EventOrder(f.ctx, eventID)
			if name != "processed" {
				want := checkout.ErrPending
				if name == "wrong order" {
					want = checkout.ErrConflict
				}
				if !errors.Is(err, want) || id != "" {
					t.Fatal("untrusted refund association", id, err)
				}
				return
			}
			if err != nil || id != o.Order.ID {
				t.Fatal("refund event not routed", id, err)
			}
			before, err := f.store.Order(f.ctx, f.session, id)
			if err != nil || before.State.Access.EnrollmentState != entitlements.Active {
				t.Fatal("event directly changed access", err)
			}
			observation.Payment.AmountRefundedPaise = refund.Total.AmountPaise
			provider := &refundReadProvider{observation: observation, refund: refund}
			if err = checkout.NewService(f.store, provider).Reconcile(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			if err = f.store.CompleteEvent(f.ctx, eventID); err != nil {
				t.Fatal(err)
			}
			after, err := f.store.Order(f.ctx, f.session, id)
			if err != nil || provider.reads != 1 || after.State.Access.EnrollmentState != entitlements.Revoked || after.State.Financial.ProcessedRefundPaise != refund.Total.AmountPaise {
				t.Fatal("authoritative refund reconciliation missing", after.State, provider.reads, err)
			}
			var complete bool
			if err = f.pool.QueryRow(f.ctx, "SELECT processed_at IS NOT NULL FROM app.payment_events WHERE id=$1", eventID).Scan(&complete); err != nil || !complete {
				t.Fatal("refund event remained pending", err)
			}
		})
	}
}

func TestDisposableWebhookDurableIntakeAndConflict(t *testing.T) {
	f := newFinanceFixture(t)
	v := payments.VerifiedWebhook{AccountID: "acc_test", Type: "payment.captured", BodySHA256: sha256.Sum256([]byte("first verified body"))}
	key := uuid.NewString()
	duplicate, err := f.store.Intake(f.ctx, key, v)
	if err != nil || duplicate {
		t.Fatal("held recovery prevented durable intake", duplicate, err)
	}
	duplicate, err = f.store.Intake(f.ctx, key, v)
	if err != nil || !duplicate {
		t.Fatal("duplicate not recognized", duplicate, err)
	}
	var count, jobs int
	if err = f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.payment_events WHERE event_id=$1),(SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE message->>'kind'='payment_event' AND message->>'operation_key'=(SELECT id::text FROM app.payment_events WHERE event_id=$1))`, key).Scan(&count, &jobs); err != nil || count != 1 || jobs != 1 {
		t.Fatal("intake not atomic", count, jobs, err)
	}
	v.BodySHA256 = sha256.Sum256([]byte("changed verified body"))
	if _, err = f.store.Intake(f.ctx, key, v); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("collision acknowledged", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	if err = f.store.CheckHistory(f.ctx); !errors.Is(err, checkout.ErrRecovery) {
		t.Fatal("collision did not hold effects", err)
	}
}

func TestDisposablePaymentSchedulingIsBoundedAndFair(t *testing.T) {
	f := newFinanceFixture(t)
	if _, err := f.owner.Exec(f.ctx, `INSERT INTO app.payment_events(id,merchant_context,event_id,body_hash,verified_event) SELECT gen_random_uuid(),'acc_test:test','evt_'||n,decode(repeat('00',32),'hex'),'{}' FROM generate_series(1,101) AS n`); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{100, 101, 101} {
		if err := f.store.EnqueueReconciliation(f.ctx); err != nil {
			t.Fatal(err)
		}
		var count, distinct int
		if err := f.owner.QueryRow(f.ctx, `SELECT count(*),count(DISTINCT message->>'operation_key') FROM pgmq.q_lawyerbano_jobs WHERE message->>'kind'='payment_event'`).Scan(&count, &distinct); err != nil || count != want || distinct != want {
			t.Fatal("scheduler repeated first page or starved later events", count, distinct, want, err)
		}
	}
	if _, err := f.pool.Exec(f.ctx, "SELECT app.enqueue_payment_job('arbitrary_effect',$1)", uuid.NewString()); err == nil {
		t.Fatal("queue adapter accepted arbitrary effect")
	}
}

func TestDisposableCollisionFencesAlreadyPreparedDispatch(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	v := payments.VerifiedWebhook{AccountID: "acc_test", Type: "payment.captured", BodySHA256: sha256.Sum256([]byte("first"))}
	if _, err := f.store.Intake(f.ctx, "evt_collision", v); err != nil {
		t.Fatal(err)
	}
	f.journal.hook = func(e recovery.Evidence) {
		if e.Kind != "order_dispatch" || e.Stage != "intent" {
			return
		}
		v.BodySHA256 = sha256.Sum256([]byte("conflicting"))
		if _, err := f.store.Intake(f.ctx, "evt_collision", v); !errors.Is(err, checkout.ErrConflict) {
			t.Error("collision not held", err)
		}
	}
	if claimed, err := f.store.ClaimDispatch(f.ctx, f.session, o.Order.ID); err == nil || claimed {
		t.Fatal("prepared dispatch crossed collision hold", claimed, err)
	}
	var state string
	if err := f.pool.QueryRow(f.ctx, "SELECT dispatch_state FROM app.checkout_orders WHERE id=$1", o.Order.ID).Scan(&state); err != nil || state != "prepared" {
		t.Fatal("blocked dispatch applied", state, err)
	}
}

func TestDisposableForeignAccountCannotReadPurchase(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	now := time.Now().UTC()
	key := identity.Key{Issuer: "https://finance.auth0.com/", Subject: "auth0|" + uuid.NewString()}
	security, err := f.accounts.EnsureSecurity(f.ctx, key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
		return identity.SecurityState{Exists: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.accounts.CreateSession(f.ctx, identity.LoginSession{AccessIssuedAt: now, Profile: identity.Profile{Key: key, Email: uuid.NewString() + "@example.test", EmailVerified: true}, SecurityRevision: security.Revision, Session: identity.Session{ID: uuid.NewString(), Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), RefreshCiphertext: []byte("local-only"), CSRFToken: "other", AccessExpiresAt: now.Add(time.Minute), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(30 * time.Minute)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Order(f.ctx, other, o.Order.ID); !errors.Is(err, checkout.ErrNotFound) {
		t.Fatal("foreign order read", err)
	}
	if _, err = f.store.Operation(f.ctx, other, o.Order.ID); !errors.Is(err, checkout.ErrNotFound) {
		t.Fatal("foreign operation read", err)
	}
	if err = f.store.QueueReconciliation(f.ctx, other, o.Order.ID, uuid.NewString()); !errors.Is(err, checkout.ErrNotFound) {
		t.Fatal("foreign reconcile queued", err)
	}
}

func TestDisposableOwnedReconciliationKey(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	key := uuid.NewString()
	for range 2 {
		if err := f.store.QueueReconciliation(f.ctx, f.session, o.Order.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.payment_reconcile_requests WHERE id=$1", key).Scan(&n); err != nil || n != 1 {
		t.Fatal("request duplicated", n, err)
	}
	foreign := f.session
	foreign.Account.ID = uuid.NewString()
	if err := f.store.QueueReconciliation(f.ctx, foreign, o.Order.ID, uuid.NewString()); err == nil {
		t.Fatal("foreign reconcile queued")
	}
}
