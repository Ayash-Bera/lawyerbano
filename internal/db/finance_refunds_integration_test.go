package db_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func (f financeFixture) captured(t *testing.T) checkout.StoredOrder {
	t.Helper()
	o := f.order(t)
	f.associate(t, o)
	if err := f.store.Observe(f.ctx, o.Order.ID, capturedObservation(o)); err != nil {
		t.Fatal(err)
	}
	return o
}

func (f financeFixture) actor(t *testing.T, role string) identity.Session {
	t.Helper()
	var fixtureHeld bool
	if err := f.owner.QueryRow(f.ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&fixtureHeld); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=$1 WHERE singleton", fixtureHeld); err != nil {
			t.Fatal(err)
		}
	}()
	now := time.Now().UTC()
	key := identity.Key{Issuer: "https://finance.auth0.com/", Subject: "auth0|" + uuid.NewString()}
	security, err := f.accounts.EnsureSecurity(f.ctx, key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
		return identity.SecurityState{Exists: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := f.accounts.CreateSession(f.ctx, identity.LoginSession{AccessIssuedAt: now, Profile: identity.Profile{Key: key, Email: uuid.NewString() + "@example.test", EmailVerified: true, Name: "Local refund account"}, SecurityRevision: security.Revision, Session: identity.Session{ID: uuid.NewString(), Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), RefreshCiphertext: []byte("local-only"), CSRFToken: "local", AccessExpiresAt: now.Add(15 * time.Minute), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(30 * time.Minute)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role=$2,name='Local refund account',phone='+919876543210' WHERE id=$1", v.Account.ID, role); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDisposableRefundRequestReceiptAndOwnership(t *testing.T) {
	f := newFinanceFixture(t)
	other := f.actor(t, "student")
	staff := f.actor(t, "admin")
	o := f.captured(t)
	id := uuid.NewString()
	input := finance.RequestRefund{Reason: "Please review the purchased policy."}
	for i := 0; i < 2; i++ {
		op, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, id, input)
		if err != nil || op.Status != "confirmed" || op.ResourceID == nil || *op.ResourceID != id || op.ResourceKind != "refund" {
			t.Fatal("request/replay", op, err)
		}
	}
	if _, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, id, finance.RequestRefund{Reason: "Changed meaning"}); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("same key changed payload", err)
	}
	if _, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, uuid.NewString(), input); !errors.Is(err, finance.ErrRefundState) {
		t.Fatal("second active request", err)
	}
	page, err := f.store.OrderRefunds(f.ctx, f.session, o.Order.ID, 20, "")
	if err != nil || len(page.Refunds) != 1 || page.CurrentRequestID == nil || *page.CurrentRequestID != id || page.AllowedActions.Request || page.Policy.Terms != o.Order.Quote.RefundTerms || page.Balance.CapturedPaise != o.Order.Quote.TotalPaise {
		t.Fatal("owned request projection", page, err)
	}
	if page.Refunds[0].ExecutionStatus != "not_submitted" || page.Refunds[0].EffectiveAccess != "unchanged" || page.Refunds[0].AllowedActions.Execute {
		t.Fatal("request treated as provider/access effect", page.Refunds[0])
	}
	for _, read := range []func() error{
		func() error { _, err := f.store.OrderRefunds(f.ctx, other, o.Order.ID, 20, ""); return err },
		func() error { _, err := f.store.Refund(f.ctx, other, id); return err },
		func() error { _, err := f.store.FinanceOperation(f.ctx, other, id); return err },
		func() error {
			_, err := f.store.RequestRefund(f.ctx, other, o.Order.ID, uuid.NewString(), input)
			return err
		},
	} {
		if err := read(); !errors.Is(err, checkout.ErrNotFound) {
			t.Fatal("foreign purchase visible", err)
		}
	}
	if _, err := f.store.OrderRefunds(f.ctx, staff, o.Order.ID, 20, ""); err != nil {
		t.Fatal("staff purchased policy unavailable", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='instructor' WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Refund(f.ctx, f.session, id); err != nil {
		t.Fatal("role change lost owned history", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Refund(f.ctx, f.session, id); err == nil {
		t.Fatal("blocked owner read allowed")
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations WHERE kind='refund_request'").Scan(&count); err != nil || count != 1 {
		t.Fatal("rejected preflight left operation", count, err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableRefundRequestDurablePendingAssociation(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newFinanceFixture(t)
			o := f.captured(t)
			id := uuid.NewString()
			f.journal.failStage = stage
			op, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, id, finance.RequestRefund{Reason: "Local pending request"})
			if !errors.Is(err, checkout.ErrPending) || op.OperationID != id || op.Status != "pending" {
				t.Fatal("missing recovery handle", op, err)
			}
			page, err := f.store.OrderRefunds(f.ctx, f.session, o.Order.ID, 1, uuid.NewString())
			if err != nil || page.CurrentRequestID == nil || *page.CurrentRequestID != id || page.AllowedActions.Request {
				t.Fatal("paged absence lost current request", page, err)
			}
			looked, err := f.store.FinanceOperation(f.ctx, f.session, id)
			if err != nil || looked.Status != "pending" || looked.ResourceID == nil || *looked.ResourceID != id {
				t.Fatal("pending lookup", looked, err)
			}
			if _, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, uuid.NewString(), finance.RequestRefund{Reason: "Replacement"}); err == nil {
				t.Fatal("new key bypassed unresolved request")
			}
			f.journal.failStage = ""
			if stage == "intent" {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", id); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.store.ReconcileFinancial(f.ctx); err != nil {
				t.Fatal(err)
			}
			looked, err = f.store.FinanceOperation(f.ctx, f.session, id)
			want := "confirmed"
			if stage == "intent" {
				want = "rejected"
				if _, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, uuid.NewString(), finance.RequestRefund{Reason: "Explicit new request after terminal abort"}); err != nil {
					t.Fatal("terminal abort poisoned order", err)
				}
			}
			if err != nil || looked.Status != want {
				t.Fatal("settled lookup", looked, err)
			}
		})
	}
}

func TestDisposableRefundRequestRechecksAuthorityAfterReceipt(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.captured(t)
	id := uuid.NewString()
	f.journal.hook = func(e recovery.Evidence) {
		if e.OperationID == id && e.Stage == "intent" {
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.session.ID); err != nil {
				t.Error(err)
			}
		}
	}
	if _, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, id, finance.RequestRefund{Reason: "Receipt-delayed request"}); !errors.Is(err, identity.ErrSessionStale) {
		t.Fatal("expired caller mutation", err)
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.refund_cases WHERE id=$1", id).Scan(&count); err != nil || count != 0 {
		t.Fatal("stale caller created case", count, err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("business rejection left history held", err)
	}
}

func TestDisposableRefundConcurrentRequestCannotReplacePending(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.captured(t)
	id, replacement := uuid.NewString(), uuid.NewString()
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(f.ctx)
	var once, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	f.journal.hook = func(e recovery.Evidence) {
		if e.OperationID == id && e.Stage == "intent" {
			once.Do(func() {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
		}
	}
	done := make(chan error, 1)
	joined := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		unblock()
		select {
		case <-joined:
		case <-time.After(5 * time.Second):
			t.Error("refund worker did not settle after cancellation")
		}
	})
	go func() {
		defer close(joined)
		_, err := f.store.RequestRefund(ctx, f.session, o.Order.ID, id, finance.RequestRefund{Reason: "First durable request"})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("receipt pause not reached")
	}
	_, err := f.store.RequestRefund(f.ctx, f.session, o.Order.ID, replacement, finance.RequestRefund{Reason: "Concurrent replacement"})
	unblock()
	if firstErr := <-done; firstErr != nil {
		t.Fatal("first request", firstErr)
	}
	if !errors.Is(err, finance.ErrRefundState) {
		t.Fatal("replacement passed pending guard", err)
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations WHERE id=$1", replacement).Scan(&count); err != nil || count != 0 {
		t.Fatal("replacement left pending intent", count, err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
}
